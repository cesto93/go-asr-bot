package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveModelPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MODELS_DIR", root)

	v := ModelVariant{ModelFile: "model.gguf"}

	t.Run("plain layout", func(t *testing.T) {
		want := filepath.Join(root, "model.gguf", "model.gguf")
		if got := ResolveModelPath(v, v.ModelFile); got != want {
			t.Fatalf("ResolveModelPath() = %q, want %q", got, want)
		}
	})

	t.Run("directory nested once", func(t *testing.T) {
		dir := filepath.Join(root, "model.gguf")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, "model.gguf")
		if got := ResolveModelPath(v, v.ModelFile); got != want {
			t.Fatalf("ResolveModelPath() = %q, want %q", got, want)
		}
	})

	t.Run("legacy nested directory", func(t *testing.T) {
		inner := filepath.Join(root, "model.gguf", "model.gguf")
		if err := os.MkdirAll(inner, 0755); err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(inner, "model.gguf")
		if got := ResolveModelPath(v, v.ModelFile); got != want {
			t.Fatalf("ResolveModelPath() = %q, want %q", got, want)
		}
	})
}

func TestModelVariantsAreConsistent(t *testing.T) {
	if len(ModelVariantsSnapshot()) == 0 {
		t.Fatal("no model variants defined")
	}
	if _, ok := ModelVariantFor(defaultModelVariant); !ok {
		t.Errorf("default model variant %q is not registered", defaultModelVariant)
	}
	for name, v := range ModelVariantsSnapshot() {
		if v.ModelFile == "" {
			t.Errorf("%s: empty ModelFile", name)
		}
		if v.BaseURL == "" {
			t.Errorf("%s: empty BaseURL", name)
		}
		if v.Backend == "" {
			t.Errorf("%s: empty Backend", name)
		}
		if filepath.Ext(v.ModelFile) != ".gguf" {
			t.Errorf("%s: ModelFile %q is not a .gguf file", name, v.ModelFile)
		}
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_PATH", path)
	return path
}

func TestLoadModelsFromConfig(t *testing.T) {
	const name = "test-config-model"
	t.Cleanup(func() { UnregisterModelVariant(name) })

	before := ModelVariantsSnapshot()
	if len(before) == 0 {
		t.Fatal("no model variants defined before loading config")
	}

	writeConfig(t, `
models:
  test-config-model:
    model_file: custom.gguf
    base_url: https://example.com/models/
    backend: crispasr
`)

	LoadModels()

	v, ok := ModelVariantFor(name)
	if !ok {
		t.Fatal("model from config was not registered")
	}
	if v.ModelFile != "custom.gguf" {
		t.Fatalf("ModelFile = %q", v.ModelFile)
	}
	if v.BaseURL != "https://example.com/models" {
		t.Fatalf("BaseURL = %q", v.BaseURL)
	}
	if v.Backend != "crispasr" {
		t.Fatalf("Backend = %q", v.Backend)
	}
	for name := range before {
		if _, ok := ModelVariantFor(name); !ok {
			t.Fatalf("variant %q disappeared after loading config", name)
		}
	}

	writeConfig(t, `
models:
  test-config-model:
    base_url: https://example.com/updated
`)

	LoadModels()

	v, ok = ModelVariantFor(name)
	if !ok {
		t.Fatal("model disappeared after a partial override")
	}
	if v.ModelFile != "custom.gguf" {
		t.Fatalf("partial override reset ModelFile to %q", v.ModelFile)
	}
	if v.BaseURL != "https://example.com/updated" {
		t.Fatalf("partial override BaseURL = %q", v.BaseURL)
	}
}

func TestLoadModelsIgnoresIncompleteDefinition(t *testing.T) {
	const name = "test-config-incomplete"

	writeConfig(t, `
models:
  test-config-incomplete:
    model_file: incomplete.gguf
`)

	LoadModels()

	if _, ok := ModelVariantFor(name); ok {
		t.Fatal("incomplete model definition was registered")
	}
}

func TestSaveDynamicDoesNotWriteModels(t *testing.T) {
	const name = "test-config-saved"
	UnregisterModelVariant(name)

	dir := t.TempDir()
	staticPath := filepath.Join(dir, "config.yaml")
	dynamicPath := filepath.Join(dir, "state.yaml")
	t.Setenv("CONFIG_PATH", staticPath)
	t.Setenv("DYNAMIC_CONFIG_PATH", dynamicPath)

	if err := SaveDynamic("it", name); err != nil {
		t.Fatalf("SaveDynamic: %v", err)
	}

	if _, err := os.Stat(staticPath); !os.IsNotExist(err) {
		t.Fatalf("static file must not be created by SaveDynamic, stat err = %v", err)
	}

	data, err := os.ReadFile(dynamicPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "models") || strings.Contains(string(data), "saved.gguf") {
		t.Fatalf("state file must not contain model definitions:\n%s", data)
	}

	LoadModels()
	if _, ok := ModelVariantFor(name); ok {
		t.Fatal("model from state file must not be registered; models come from the static file")
	}
}
