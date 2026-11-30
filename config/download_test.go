package config

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadModelTo(t *testing.T) {
	const body = "fake gguf data"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer srv.Close()

	const variant = "test-download"
	ModelVariants[variant] = ModelVariant{ModelFile: "test.gguf", BaseURL: srv.URL}
	defer delete(ModelVariants, variant)

	destDir := filepath.Join(t.TempDir(), "nested", "models")
	if err := DownloadModelTo(variant, destDir); err != nil {
		t.Fatalf("DownloadModelTo: %v", err)
	}

	dest := filepath.Join(destDir, "test.gguf", "test.gguf")
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if string(got) != body {
		t.Fatalf("downloaded content = %q, want %q", got, body)
	}

	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatalf("temporary file was not removed: %v", err)
	}
}

func TestDownloadFileAbortsWhenStalled(t *testing.T) {
	oldTimeout := downloadIdleTimeout
	downloadIdleTimeout = 200 * time.Millisecond
	defer func() { downloadIdleTimeout = oldTimeout }()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.Write([]byte("01234"))
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	dest := filepath.Join(t.TempDir(), "stalled.gguf")

	start := time.Now()
	err := downloadFile(srv.URL, dest)
	if err == nil {
		t.Fatal("expected stalled download to fail")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stalled download took %v, expected it to abort after %v", elapsed, downloadIdleTimeout)
	}
	if _, statErr := os.Stat(dest + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("partial file was not removed: %v", statErr)
	}
}

func TestEnsureModelsDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing", "models")
	t.Setenv("MODELS_DIR", dir)

	if err := EnsureModelsDir(); err != nil {
		t.Fatalf("EnsureModelsDir: %v", err)
	}

	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat models dir: %v", err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
}
