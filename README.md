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

Configuration is split into two YAML files plus environment variables:

- **Static** (`config.yaml`, default `/opt/go-asr-bot/config.yaml`, `CONFIG_PATH`): delivered via GitOps and never written by the bot. Holds `log_level` (default `info`), `user_id` (default `0` = allow all), `crispasr_threads` (default `4`) and the `models` registry.
- **Dynamic** (`state.yaml`, default next to the static file, `DYNAMIC_CONFIG_PATH`): written by the bot when the language or model is changed from Telegram. Holds `language` (default none) and `default_model` (default `parakeet-tdt-0.6b-v3-q4_k`). Do not deliver it via GitOps.
- **Environment only**: `TELEGRAM_BOT_TOKEN` (required; never read from or written to any file), `MODELS_DIR` (default `/opt/go-asr-bot/models`) and the two path variables above.

Precedence is built-in defaults < static file < dynamic file. There are no config CLI flags; the two files (plus the token env var) are the only configuration source. The legacy env vars `LOG_LEVEL`, `USER_ID`, `CRISPASR_THREADS`, `ASR_LANGUAGE` and `ASR_DEFAULT_MODEL` no longer override file values (a warning is logged if they are set).

Model paths are inferred from the variant name. Both files are watched: `language`, `user_id` and model definitions hot-reload via fsnotify. A hand-edited `default_model` applies at the next restart, `crispasr_threads` at the next model switch, and `log_level` after a restart.

Upgrading from a single `config.yaml`: keys absent from `state.yaml` fall back to the legacy `language`/`default_model` in the static file until the bot saves dynamic state for the first time. A `telegram_token` in the static file is ignored (with a warning) — make sure `TELEGRAM_BOT_TOKEN` is set in `.env` before upgrading.

### Model definitions

The available models are defined under `models` in the static `config.yaml`. The built-in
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
`MODELS_DIR/<model_file>/<model_file>` and the model appears in `/models` and
`/status`. Changes are picked up by the config watcher;
removing or renaming an entry needs a restart. The bot never writes the
static file, so the effective mapping is not persisted back; a model switch
only updates `default_model` in the dynamic `state.yaml`.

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

## Built-in models

The built-in variants (all can be overridden or extended from `config.yaml`):

- `cohere-transcribe-f16`
- `cohere-transcribe-q8_0`
- `cohere-transcribe-q4_k`
- `parakeet-tdt-0.6b-v3`
- `parakeet-tdt-0.6b-v3-q8_0`
- `parakeet-tdt-0.6b-v3-q5_0`
- `parakeet-tdt-0.6b-v3-q4_k` (default)

Models are downloaded on demand when selected in `/models`; the default model is
downloaded at startup when missing.

## Docker

```bash
docker compose up -d
```

Requires a `.env` file with `TELEGRAM_BOT_TOKEN`.

The static `config.yaml` is bind-mounted read-only over the copy inside the `asr-data` volume — deliver it (and only it) via GitOps. Create it first (`cp config.example.yaml config.yaml`); a missing file is created as a directory by Docker, so `scripts/install.sh` copies the example for you. The dynamic `state.yaml` is deliberately not bind-mounted: the bot writes it inside the `asr-data` volume, so model/language choices made from Telegram survive restarts and GitOps syncs, and no host file becomes root-owned. Because the static mount is a single file, it follows the inode — if your GitOps tooling replaces the host file by rename, recreate the container (`docker compose up -d --force-recreate`) afterwards to pick up the new file.

Config and models are kept in the named volumes `asr-data` (`/opt/go-asr-bot`, including dynamic `state.yaml`) and `asr-models` (`/opt/go-asr-bot/models`). The repository is not bind-mounted into the container, so deleting or moving the project directory cannot break a running container. If you change the compose file or move the project, recreate the container with `docker compose up -d --force-recreate`.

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
cmd/                 # cobra root command (bot entrypoint)
config/              # static/dynamic/env config, ModelVariant definitions, HTTP download
internal/asr/        # Engine interface + CrispASR CGO bridge
internal/bot/        # bot struct, long-polling updates, hot-reload
internal/handlers/   # message & command handlers
scripts/             # build scripts, docker-entrypoint, install/uninstall
Makefile             # docker-build, docker-build-arm64, test targets
data/                # test audio files
lib-imported/        # Pre-built CrispASR tarball (generated by go generate)
.github/workflows/   # CI/CD (docker.yml — multi-arch)
```
