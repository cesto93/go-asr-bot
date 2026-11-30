package config

import (
	"os"
	"path/filepath"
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
	if len(ModelVariants) == 0 {
		t.Fatal("no model variants defined")
	}
	for name, v := range ModelVariants {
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
