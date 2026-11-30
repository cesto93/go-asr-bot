package asr

import (
	"strings"
	"testing"

	"github.com/cesto93/go-asr-bot/config"
)

type stubEngine struct {
	lang string
}

func (e *stubEngine) Init() error                                      { return nil }
func (e *stubEngine) Close()                                           {}
func (e *stubEngine) Transcribe([]float32) (string, error)             { return "", nil }
func (e *stubEngine) TranscribeLang([]float32, string) (string, error) { return "", nil }
func (e *stubEngine) SampleRate() int                                  { return 16000 }
func (e *stubEngine) SetLanguage(lang string)                          { e.lang = lang }

func TestNewFromConfigUnknownBackend(t *testing.T) {
	_, err := NewFromConfig(&config.Config{}, "/models/m.gguf", "", "nope")
	if err == nil || !strings.Contains(err.Error(), "unknown backend") {
		t.Fatalf("NewFromConfig() error = %v", err)
	}
}

func TestNewFromConfig(t *testing.T) {
	orig, had := backends["crispasr"]
	t.Cleanup(func() {
		if had {
			backends["crispasr"] = orig
		} else {
			delete(backends, "crispasr")
		}
	})
	delete(backends, "crispasr")

	_, err := NewFromConfig(&config.Config{}, "/models/m.gguf", "", "crispasr")
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("NewFromConfig() without backend error = %v", err)
	}

	var gotPath, gotLang string
	var gotThreads int
	want := &stubEngine{}
	backends["crispasr"] = func(modelPath string, threads int, lang string) (Engine, error) {
		gotPath, gotThreads, gotLang = modelPath, threads, lang
		return want, nil
	}

	cfg := &config.Config{CrispasrThreads: 7, Language: "it"}
	engine, err := NewFromConfig(cfg, "/models/m.gguf", "", "crispasr")
	if err != nil {
		t.Fatalf("NewFromConfig: %v", err)
	}
	if engine != want {
		t.Fatal("NewFromConfig did not return the backend engine")
	}
	if gotPath != "/models/m.gguf" || gotThreads != 7 || gotLang != "it" {
		t.Fatalf("backend called with (%q, %d, %q)", gotPath, gotThreads, gotLang)
	}
}
