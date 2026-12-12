package config

import (
	"context"
	"fmt"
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
	RegisterModelVariant(variant, ModelVariant{ModelFile: "test.gguf", BaseURL: srv.URL})
	defer UnregisterModelVariant(variant)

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
	err := downloadFileWithProgressCtx(context.Background(), srv.URL, dest, nil)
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

func TestDownloadModelWithCancelledContext(t *testing.T) {
	const variant = "test-cancel"
	RegisterModelVariant(variant, ModelVariant{ModelFile: "cancel.gguf", BaseURL: "http://127.0.0.1:1"})
	defer UnregisterModelVariant(variant)
	t.Setenv("MODELS_DIR", t.TempDir())

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := DownloadModelWithProgressCtx(ctx, variant, nil); err == nil {
		t.Fatal("expected cancelled download to fail")
	}
}

func TestDownloadModelToUnknownVariant(t *testing.T) {
	if err := DownloadModelTo("does-not-exist", t.TempDir()); err == nil {
		t.Fatal("expected error for unknown variant")
	}
}

func TestDownloadModelToSkipsExistingFiles(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	const variant = "test-existing"
	RegisterModelVariant(variant, ModelVariant{ModelFile: "existing.gguf", BaseURL: srv.URL})
	defer UnregisterModelVariant(variant)

	destDir := t.TempDir()
	dest := filepath.Join(destDir, "existing.gguf", "existing.gguf")
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("already here"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := DownloadModelTo(variant, destDir); err != nil {
		t.Fatalf("DownloadModelTo: %v", err)
	}
	if requests != 0 {
		t.Fatalf("server received %d requests, want 0", requests)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "already here" {
		t.Fatalf("existing file was modified: %q, %v", got, err)
	}
}

func TestDownloadModelWithProgressCtx(t *testing.T) {
	const body = "progress-body"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "13")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	const variant = "test-progress"
	RegisterModelVariant(variant, ModelVariant{ModelFile: "progress.gguf", BaseURL: srv.URL})
	defer UnregisterModelVariant(variant)
	t.Setenv("MODELS_DIR", t.TempDir())

	var total int64
	var last int64
	err := DownloadModelWithProgressCtx(context.Background(), variant, func(written, size int64) {
		last = written
		total = size
	})
	if err != nil {
		t.Fatalf("DownloadModelWithProgressCtx: %v", err)
	}
	if total != int64(len(body)) {
		t.Fatalf("reported total = %d, want %d", total, len(body))
	}
	if last != int64(len(body)) {
		t.Fatalf("reported written = %d, want %d", last, len(body))
	}
}

func TestRepairModelCtx(t *testing.T) {
	const body = "complete-model"
	const variant = "test-repair"
	const file = "repair.gguf"

	var downloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method == http.MethodHead {
			return
		}
		downloads++
		w.Write([]byte(body))
	}))
	defer srv.Close()

	RegisterModelVariant(variant, ModelVariant{ModelFile: file, BaseURL: srv.URL})
	defer UnregisterModelVariant(variant)

	dir := t.TempDir()
	t.Setenv("MODELS_DIR", dir)

	path := filepath.Join(dir, file, file)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}

	t.Run("complete file is left alone", func(t *testing.T) {
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		repaired, err := RepairModelCtx(context.Background(), variant, nil)
		if err != nil {
			t.Fatalf("RepairModelCtx: %v", err)
		}
		if repaired {
			t.Fatal("RepairModel re-downloaded a complete model")
		}
	})

	t.Run("truncated file is downloaded again", func(t *testing.T) {
		if err := os.WriteFile(path, []byte("trunc"), 0644); err != nil {
			t.Fatal(err)
		}
		repaired, err := RepairModelCtx(context.Background(), variant, nil)
		if err != nil {
			t.Fatalf("RepairModelCtx: %v", err)
		}
		if !repaired {
			t.Fatal("RepairModel did not repair a truncated model")
		}
		if downloads != 1 {
			t.Fatalf("downloads = %d, want 1", downloads)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != body {
			t.Fatalf("model content = %q, %v", got, err)
		}
	})

	t.Run("unreachable host keeps the local file", func(t *testing.T) {
		srv.Close()
		if err := os.WriteFile(path, []byte("offline"), 0644); err != nil {
			t.Fatal(err)
		}
		repaired, err := RepairModelCtx(context.Background(), variant, nil)
		if err != nil {
			t.Fatalf("RepairModelCtx: %v", err)
		}
		if repaired {
			t.Fatal("RepairModel re-downloaded while offline")
		}
		if got, _ := os.ReadFile(path); string(got) != "offline" {
			t.Fatalf("offline file was modified: %q", got)
		}
	})
}

func TestModelFileExists(t *testing.T) {
	const variant = "test-exists"
	RegisterModelVariant(variant, ModelVariant{ModelFile: "exists.gguf", BaseURL: "http://example.invalid"})
	defer UnregisterModelVariant(variant)

	dir := t.TempDir()
	t.Setenv("MODELS_DIR", dir)

	if ModelFileExists(variant) {
		t.Fatal("missing model reported as present")
	}

	path := filepath.Join(dir, "exists.gguf", "exists.gguf")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if ModelFileExists(variant) {
		t.Fatal("empty model reported as present")
	}

	if err := os.WriteFile(path, []byte("GGUF"), 0644); err != nil {
		t.Fatal(err)
	}
	if !ModelFileExists(variant) {
		t.Fatal("present model reported as missing")
	}
}

func TestDownloadModelToWithMMProj(t *testing.T) {
	const modelBody = "model"
	const mmprojBody = "mmproj"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "m.gguf":
			w.Write([]byte(modelBody))
		case "mmproj-m.gguf":
			w.Write([]byte(mmprojBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	const variant = "test-mmproj"
	RegisterModelVariant(variant, ModelVariant{
		ModelFile:  "m.gguf",
		MMProjFile: "mmproj-m.gguf",
		BaseURL:    srv.URL,
	})
	defer UnregisterModelVariant(variant)

	destDir := t.TempDir()
	if err := DownloadModelTo(variant, destDir); err != nil {
		t.Fatalf("DownloadModelTo: %v", err)
	}

	for file, want := range map[string]string{
		"m.gguf":        modelBody,
		"mmproj-m.gguf": mmprojBody,
	} {
		got, err := os.ReadFile(filepath.Join(destDir, "m.gguf", file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", file, got, want)
		}
	}
}

func TestDownloadFileRejectsBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "missing.gguf")
	err := downloadFileWithProgressCtx(context.Background(), srv.URL, dest, nil)
	if err == nil {
		t.Fatal("expected error for non-200 response")
	}
	if _, statErr := os.Stat(dest + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("partial file was not removed: %v", statErr)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("destination file should not exist: %v", statErr)
	}
}

func TestDownloadFileRejectsIncompleteBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		w.Write([]byte("short"))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "short.gguf")
	if err := downloadFileWithProgressCtx(context.Background(), srv.URL, dest, nil); err == nil {
		t.Fatal("expected error for incomplete body")
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatalf("partial file was not removed: %v", err)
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
