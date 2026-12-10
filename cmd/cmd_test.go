package cmd

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cesto93/go-asr-bot/config"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()

	fn()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestHumanSize(t *testing.T) {
	tests := []struct {
		bytes int64
		want  string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1023, "1023 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1024 * 1024, "1.0 MB"},
		{3 * 1024 * 1024, "3.0 MB"},
		{1024 * 1024 * 1024, "1.0 GB"},
	}

	for _, tt := range tests {
		if got := humanSize(tt.bytes); got != tt.want {
			t.Errorf("humanSize(%d) = %q, want %q", tt.bytes, got, tt.want)
		}
	}
}

func TestFindGGUF(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.gguf":                                 "model",
		"mmproj-a.gguf":                          "projector",
		"notes.txt":                              "text",
		filepath.Join("nested", "b.gguf"):        "model",
		filepath.Join("nested", "mmproj-b.gguf"): "projector",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	models, mmprojs := findGGUF(dir)
	sort.Strings(models)
	sort.Strings(mmprojs)

	wantModels := []string{
		filepath.Join(dir, "a.gguf"),
		filepath.Join(dir, "nested", "b.gguf"),
	}
	wantMMProjs := []string{
		filepath.Join(dir, "mmproj-a.gguf"),
		filepath.Join(dir, "nested", "mmproj-b.gguf"),
	}
	if strings.Join(models, ",") != strings.Join(wantModels, ",") {
		t.Fatalf("models = %v, want %v", models, wantModels)
	}
	if strings.Join(mmprojs, ",") != strings.Join(wantMMProjs, ",") {
		t.Fatalf("mmprojs = %v, want %v", mmprojs, wantMMProjs)
	}
}

func TestModelVariantName(t *testing.T) {
	const variant = "parakeet-tdt-0.6b-v3-q8_0"
	v, _ := config.ModelVariantFor(variant)
	if got := modelVariantName(v.ModelFile); got != variant {
		t.Fatalf("modelVariantName() = %q, want %q", got, variant)
	}
	if got := modelVariantName("unknown.gguf"); got != "unknown.gguf" {
		t.Fatalf("modelVariantName(unknown) = %q, want the filename", got)
	}
}

func TestDetermineBackend(t *testing.T) {
	const variant = "test-backend"
	config.RegisterModelVariant(variant, config.ModelVariant{ModelFile: "test-backend.gguf", Backend: "custom"})
	defer config.UnregisterModelVariant(variant)

	if got := determineBackend("test-backend.gguf"); got != "custom" {
		t.Fatalf("determineBackend() = %q, want custom", got)
	}
	if got := determineBackend("unknown.gguf"); got != "crispasr" {
		t.Fatalf("determineBackend(unknown) = %q, want crispasr", got)
	}
}

func TestListModels(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing", "models")

	const variant = "parakeet-tdt-0.6b-v3-q4_k"
	v, _ := config.ModelVariantFor(variant)
	modelDir := filepath.Join(dir, v.ModelFile)
	if err := os.MkdirAll(modelDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, v.ModelFile), []byte("model"), 0644); err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		if err := listModels(dir); err != nil {
			t.Errorf("listModels: %v", err)
		}
	})

	for _, want := range []string{dir, variant, "crispasr", "5 B"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestListModelsEmpty(t *testing.T) {
	dir := t.TempDir()
	out := captureStdout(t, func() {
		if err := listModels(dir); err != nil {
			t.Errorf("listModels: %v", err)
		}
	})
	if !strings.Contains(out, "no models found") {
		t.Fatalf("output does not report empty directory:\n%s", out)
	}
}
