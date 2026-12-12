package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

const defaultBackend = "crispasr"

// ModelVariant describes a downloadable model: the GGUF file, its optional
// mmproj sidecar, the base URL the files are published under and the backend
// that loads it.
type ModelVariant struct {
	ModelFile  string `yaml:"model_file" mapstructure:"model_file"`
	MMProjFile string `yaml:"mmproj_file,omitempty" mapstructure:"mmproj_file"`
	BaseURL    string `yaml:"base_url" mapstructure:"base_url"`
	Backend    string `yaml:"backend" mapstructure:"backend"`
}

// defaultModelVariants are the variants compiled into the binary. Entries
// under "models" in config.yaml are merged on top of them, so a model listed
// only in the config file is available without rebuilding the bot.
var defaultModelVariants = map[string]ModelVariant{
	"cohere-transcribe-f16": {
		ModelFile: "cohere-transcribe.gguf",
		BaseURL:   "https://huggingface.co/cstr/cohere-transcribe-03-2026-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"cohere-transcribe-q8_0": {
		ModelFile: "cohere-transcribe-q8_0.gguf",
		BaseURL:   "https://huggingface.co/cstr/cohere-transcribe-03-2026-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"cohere-transcribe-q4_k": {
		ModelFile: "cohere-transcribe-q4_k.gguf",
		BaseURL:   "https://huggingface.co/cstr/cohere-transcribe-03-2026-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"parakeet-tdt-0.6b-v3": {
		ModelFile: "parakeet-tdt-0.6b-v3.gguf",
		BaseURL:   "https://huggingface.co/cstr/parakeet-tdt-0.6b-v3-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"parakeet-tdt-0.6b-v3-q8_0": {
		ModelFile: "parakeet-tdt-0.6b-v3-q8_0.gguf",
		BaseURL:   "https://huggingface.co/cstr/parakeet-tdt-0.6b-v3-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"parakeet-tdt-0.6b-v3-q5_0": {
		ModelFile: "parakeet-tdt-0.6b-v3-q5_0.gguf",
		BaseURL:   "https://huggingface.co/cstr/parakeet-tdt-0.6b-v3-GGUF/resolve/main",
		Backend:   "crispasr",
	},
	"parakeet-tdt-0.6b-v3-q4_k": {
		ModelFile: "parakeet-tdt-0.6b-v3-q4_k.gguf",
		BaseURL:   "https://huggingface.co/cstr/parakeet-tdt-0.6b-v3-GGUF/resolve/main",
		Backend:   "crispasr",
	},
}

var (
	modelMu       sync.RWMutex
	modelVariants = cloneModelVariants(defaultModelVariants)
)

// ModelVariantFor returns the effective definition of a model variant.
func ModelVariantFor(name string) (ModelVariant, bool) {
	modelMu.RLock()
	defer modelMu.RUnlock()

	v, ok := modelVariants[name]
	return v, ok
}

// ModelVariantNames returns the sorted names of every known variant.
func ModelVariantNames() []string {
	modelMu.RLock()
	defer modelMu.RUnlock()

	names := make([]string, 0, len(modelVariants))
	for name := range modelVariants {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ModelVariantsSnapshot returns a copy of the effective variant registry.
func ModelVariantsSnapshot() map[string]ModelVariant {
	modelMu.RLock()
	defer modelMu.RUnlock()

	return cloneModelVariants(modelVariants)
}

// RegisterModelVariant adds or replaces a variant at runtime.
func RegisterModelVariant(name string, v ModelVariant) {
	modelMu.Lock()
	defer modelMu.Unlock()

	modelVariants[name] = normalizeModelVariant(v)
}

// UnregisterModelVariant removes a variant from the registry.
func UnregisterModelVariant(name string) {
	modelMu.Lock()
	defer modelMu.Unlock()

	delete(modelVariants, name)
}

// LoadModels merges the "models" section of the static config file into the
// model registry, on top of the built-in variants. A missing config file
// leaves the registry untouched. Reloading merges again, so editing a
// definition takes effect without a restart; removing a name from the file
// needs a restart.
func LoadModels() {
	overrides, err := readModelConfig(StaticConfigPath())
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("failed to read model definitions from config", "path", StaticConfigPath(), "err", err)
		}
		overrides = nil
	}

	mergeModelVariants(overrides)
}

func readModelConfig(path string) (map[string]ModelVariant, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cfg struct {
		Models map[string]ModelVariant `yaml:"models"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return cfg.Models, nil
}

func mergeModelVariants(overrides map[string]ModelVariant) {
	modelMu.Lock()
	defer modelMu.Unlock()

	merged := cloneModelVariants(modelVariants)

	for name, override := range overrides {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}

		base := merged[name]
		if override.ModelFile != "" {
			base.ModelFile = override.ModelFile
		}
		if override.MMProjFile != "" {
			base.MMProjFile = override.MMProjFile
		}
		if override.BaseURL != "" {
			base.BaseURL = override.BaseURL
		}
		if override.Backend != "" {
			base.Backend = override.Backend
		}
		base = normalizeModelVariant(base)

		if base.ModelFile == "" || base.BaseURL == "" {
			slog.Warn("ignoring incomplete model definition in config",
				"model", name,
				"model_file", base.ModelFile,
				"base_url", base.BaseURL)
			continue
		}
		if filepath.Ext(base.ModelFile) != ".gguf" {
			slog.Warn("model file does not end with .gguf", "model", name, "model_file", base.ModelFile)
		}

		merged[name] = base
	}

	modelVariants = merged
}

func normalizeModelVariant(v ModelVariant) ModelVariant {
	v.ModelFile = strings.TrimSpace(v.ModelFile)
	v.MMProjFile = strings.TrimSpace(v.MMProjFile)
	v.BaseURL = strings.TrimRight(strings.TrimSpace(v.BaseURL), "/")
	v.Backend = strings.TrimSpace(v.Backend)
	if v.Backend == "" {
		v.Backend = defaultBackend
	}
	return v
}

func cloneModelVariants(in map[string]ModelVariant) map[string]ModelVariant {
	out := make(map[string]ModelVariant, len(in))
	for name, v := range in {
		out[name] = v
	}
	return out
}

func ResolveModelPath(v ModelVariant, filename string) string {
	path := filepath.Join(ModelsDir(), v.ModelFile, filename)
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		path = filepath.Join(path, filename)
	}
	return path
}

// ModelFileExists reports whether the variant's model file is present and not
// empty. It does not touch the network, so it is cheap enough for the model
// menu and for startup.
func ModelFileExists(variant string) bool {
	v, ok := ModelVariantFor(variant)
	if !ok {
		return false
	}

	fi, err := os.Stat(ResolveModelPath(v, v.ModelFile))
	return err == nil && !fi.IsDir() && fi.Size() > 0
}
