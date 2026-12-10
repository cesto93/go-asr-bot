# go-asr-bot

Go-based Telegram bot for ASR transcription via **[CrispASR](https://github.com/CrispStrobe/CrispASR)** — a C library wrapping 26+ ASR backends (parakeet, canary, whisper, cohere-transcribe, etc.).

Built with `github.com/go-telegram-bot-api/telegram-bot-api/v5`.

## Prerequisites

- Go 1.26+
- CGO (`CGO_ENABLED=1`)
- A Telegram bot token from [@BotFather](https://t.me/BotFather)

## Quick start

```bash
TELEGRAM_BOT_TOKEN=your_token CGO_ENABLED=1 go run .
```

## Configuration

Config is loaded from YAML (`/opt/go-asr-bot/config.yaml`), `.env`, and environment variables (env takes precedence).

| Variable             | Description                   | Default |
| -------------------- | ----------------------------- | ------- |
| `TELEGRAM_BOT_TOKEN` | Bot token from BotFather     | (required) |
| `DEBUG`              | Enable debug logging          | `false` |
| `USER_ID`            | Restrict to single user       | `0` (all) |
| `ASR_DEFAULT_MODEL`  | Default model variant         | `parakeet-tdt-0.6b-v3-q4_k` |
| `ASR_LANGUAGE`       | Source language (ISO 639-1)   | (none) |
| `CRISPASR_THREADS`   | CPU threads for CrispASR      | `4` |
| `MODELS_DIR`         | Model storage directory       | `/opt/go-asr-bot/models` |
| `CONFIG_PATH`        | Path to YAML config file      | `/opt/go-asr-bot/config.yaml` |

Model paths are inferred from the variant name. `Language`, `UserID` and model definitions hot-reload via fsnotify; other changes require restart.

### Model definitions

The available models are defined under `models` in `config.yaml`. The built-in
variants are merged with the file, so a new model only needs an entry here:

```yaml
models:
  my-model:
    model_file: my-model.gguf
    base_url: https://huggingface.co/my/repo/resolve/main
    backend: crispasr
    # mmproj_file: mmproj-my-model.gguf   # optional sidecar
```

Fields left out fall back to the built-in definition with the same name, so an
entry can also just override `base_url` or `model_file` of an existing variant.
`backend` defaults to `crispasr`. The file is stored in
`MODELS_DIR/<model_file>/<model_file>` and the model appears in `/models`,
`/status` and `list --available`. Changes are picked up by the config watcher;
removing or renaming an entry needs a restart. Saving the config (for example
after a model switch) writes the effective mapping back to `config.yaml`.

## CLI commands

| Command | Description |
| ------- | ----------- |
| `go run . [--model <name>] [--lang <code>]` | Run the bot (long-polling) |
| `go run . pull --model <name> [--upgrade] [--model-path <dir>]` | Download a model |
| `go run . list [--model-path <dir>]` | List downloaded models |
| `go run . list --available` | Show models available for download |
| `go run . rm <name> [--model-path <dir>]` | Delete a downloaded model |
| `go run . run <audio-file> [--model <name>] [--lang <code>]` | Transcribe a single file |

## Telegram bot commands

| Command | Description |
| ------- | ----------- |
| `/start` | Start the bot |
| `/help` | Show available commands |
| `/status` | Show current model, language, and downloaded models (with a "Change model" button) |
| `/models` | Choose the ASR model from an inline keyboard (no typing needed) |
| `/setlang <code>` | Set language (ISO 639-1, empty to clear) |

A model switch runs in the background of the update loop while the menu keeps its
buttons: the menu and `/status` show which model is being switched to, the stage
(downloading, loading, ...) and how long it has been running. A model whose file
is truncated is downloaded again automatically before the load is retried.

## Available models

```bash
# cohere-transcribe
go run . pull --model cohere-transcribe-q8_0
go run . pull --model cohere-transcribe-q4_k
go run . pull --model cohere-transcribe-f16

# parakeet-tdt-0.6b-v3
go run . pull --model parakeet-tdt-0.6b-v3-q4_k  # default
go run . pull --model parakeet-tdt-0.6b-v3-q8_0
go run . pull --model parakeet-tdt-0.6b-v3-q5_0
go run . pull --model parakeet-tdt-0.6b-v3
```

## Docker

```bash
docker compose up -d
```

Requires a `.env` file with `TELEGRAM_BOT_TOKEN`.

The compose file leaves `ASR_DEFAULT_MODEL` and `ASR_LANGUAGE` unset, so the model
and language picked from Telegram (`/models`, `/setlang`) are written to
`config.yaml` and survive a restart. Set those variables only to force a value
that must override the saved one.

Config and models are kept in the named volumes `asr-data` (`/opt/go-asr-bot`) and `asr-models` (`/opt/go-asr-bot/models`). The repository is not bind-mounted into the container, so deleting or moving the project directory cannot break a running container. If you change the compose file or move the project, recreate the container with `docker compose up -d --force-recreate`.

The Dockerfile rebuilds ggml from source without AVX-512 to avoid SIGILL on CPUs lacking AVX-512 support (e.g. Intel i7-1355U).

ARM64 builds are supported via `TARGETARCH=arm64`:

```bash
make docker-build-arm64
# or
docker build --build-arg TARGETARCH=arm64 -t go-asr-bot:latest-arm64 .
```

## Build

```bash
CGO_ENABLED=1 go generate ./internal/asr/
CGO_ENABLED=1 go build .
```

The pre-built CrispASR tarball is downloaded by `go generate` and cached in `lib-imported/`.

The build script handles both amd64 and arm64 via the `TARGETARCH` environment variable (defaults to `amd64`).

## Project structure

```
main.go              # entry point, graceful shutdown
cmd/                 # cobra commands (root, pull, list, rm, run)
config/              # env/file config, ModelVariant definitions, HTTP download
internal/asr/        # Engine interface + CrispASR CGO bridge
internal/bot/        # bot struct, long-polling updates, hot-reload
internal/handlers/   # message & command handlers
scripts/             # build scripts, docker-entrypoint, install/uninstall
Makefile             # docker-build, docker-build-arm64, test targets
data/                # test audio files
lib-imported/        # Pre-built CrispASR tarball (generated by go generate)
.github/workflows/   # CI/CD (docker.yml — multi-arch)
```
