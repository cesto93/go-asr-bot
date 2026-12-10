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
	if _, ok := ModelVariantFor("parakeet-tdt-0.6b-v3-q4_k"); !ok {
		t.Fatal("built-in variant disappeared after loading config")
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

func TestSaveWritesModels(t *testing.T) {
	const name = "test-config-saved"
	t.Cleanup(func() { UnregisterModelVariant(name) })

	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("CONFIG_PATH", path)

	cfg := &Config{
		LogLevel:     "info",
		DefaultModel: name,
		Models: map[string]ModelVariant{
			name: {
				ModelFile: "saved.gguf",
				BaseURL:   "https://example.com/saved",
				Backend:   "crispasr",
			},
		},
	}
	if err := Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"models:", name + ":", "model_file: saved.gguf", "base_url: https://example.com/saved"} {
		if !strings.Contains(text, want) {
			t.Fatalf("saved config does not contain %q:\n%s", want, text)
		}
	}

	LoadModels()
	got, ok := ModelVariantFor(name)
	if !ok {
		t.Fatal("saved model was not loaded again")
	}
	if got.ModelFile != "saved.gguf" || got.BaseURL != "https://example.com/saved" {
		t.Fatalf("loaded model = %+v", got)
	}
}
