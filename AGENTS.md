# go-asr-bot

Go-based Telegram bot using `github.com/go-telegram-bot-api/telegram-bot-api/v5`.

ASR transcription via **CrispASR**: CrispASR C library wrapping 26+ ASR backends (parakeet, canary, whisper, cohere-transcribe, etc.)

## Run

```bash
TELEGRAM_BOT_TOKEN=your_token CGO_ENABLED=1 go run .
```

## Configuration

Config is split into a static file delivered via GitOps, a dynamic state file written by the bot, and environment-only settings:

- **Static** (`config.yaml`, `CONFIG_PATH`, default `/opt/go-asr-bot/config.yaml`): `log_level` (default `info`), `user_id` (default `0` = all), `crispasr_threads` (default `4`), `models`. Never written by the bot; mounted read-only in Docker.
- **Dynamic** (`state.yaml`, `DYNAMIC_CONFIG_PATH`, default next to the static file, else `/opt/go-asr-bot/state.yaml`): `language` (default none), `default_model` (default `cohere-transcribe-2-q4_k`). Written only by `config.SaveDynamic` on `/setlang` and model switches.
- **Environment only**: `TELEGRAM_BOT_TOKEN` (required, never read from or written to any file), `MODELS_DIR` (default `/opt/go-asr-bot/models`), `CONFIG_PATH`, `DYNAMIC_CONFIG_PATH`.

Precedence: defaults < static < dynamic. There are no config CLI flags (`cmd/root.go` defines none); the files plus the token env var are the only configuration source. The legacy env vars `LOG_LEVEL`, `USER_ID`, `CRISPASR_THREADS`, `ASR_LANGUAGE`, `ASR_DEFAULT_MODEL` and `DEBUG` are ignored for these keys (one warning per process if set). Legacy fallback: a dynamic key absent from `state.yaml` falls back to `language`/`default_model` in the static file (presence-aware: an explicit `language: ""` in state wins); a `telegram_token` key in the static file is ignored with a warning. Both files are watched (parent dirs via fsnotify): `language`, `user_id` and model definitions hot-reload; a hand-edited `default_model` applies at restart, `crispasr_threads` at the next model switch, `log_level` at restart.

Model paths are always inferred from the selected model variant (`default_model` from `state.yaml`).

### Model definitions

Model variants are no longer only the compiled-in map: `LoadModels` (`config/models.go`) merges the `models` section of the static `config.yaml` over `defaultModelVariants`, so a new model can be added without rebuilding:

```yaml
models:
  my-model:
    model_file: my-model.gguf
    base_url: https://huggingface.co/my/repo/resolve/main
    backend: crispasr
    # mmproj_file: optional sidecar
```

Omitted fields fall back to the built-in entry with the same name, `backend` defaults to `crispasr`, trailing slashes on `base_url` are trimmed, and an entry without `model_file` or `base_url` is ignored with a warning. `Load`/`LoadModels` run at startup and on the config watcher; reloading merges again, removing an entry needs a restart. The effective registry is never written back anywhere: `SaveDynamic` persists only `language`/`default_model` to `state.yaml`. Read the registry through `ModelVariantFor`, `ModelVariantNames`, `ModelVariantsSnapshot` (mutex-guarded); `RegisterModelVariant`/`UnregisterModelVariant` exist for tests and runtime additions. Do not reintroduce direct reads of a package-level map.

`Language` and `UserID` changes hot-reload via fsnotify (both files watched).

## Telegram bot commands

| Command | Description |
| ------- | ----------- |
| `/start` | Start the bot |
| `/help` | Show available commands |
| `/status` | Show bot version, current model, language, and downloaded models (with "Change model" button) |
| `/models` | Choose ASR model from an inline keyboard |
| `/setlang <code>` | Set language (ISO 639-1, empty to clear) |

## Build CrispASR C library

The CrispASR C library is pulled as a pre-built binary from GitHub releases. `go generate` extracts it and rebuilds ggml:

```bash
CGO_ENABLED=1 go generate ./internal/asr/
go build .
```

The pre-built tarball is cached in `lib-imported/` — no CMake or submodule needed. Download it first (`libcrispasr-linux-x86_64.tar.gz` or `libcrispasr-linux-arm64.tar.gz`) and place it in `lib-imported/`; the script aborts with the exact URL if it is missing.

The CrispASR version is defined in `scripts/crispasr-version.sh`, which `scripts/build-crispasr.sh` sources. The Dockerfile also has its own default (`ARG CRISPASR_VERSION`) and must be bumped in the same commit.

`build-crispasr.sh` does not check the tarball's version, so after bumping `CRISPASR_VERSION` delete and re-download `lib-imported/libcrispasr-linux-<arch>.tar.gz`; otherwise `go generate` silently links the old libraries. `strings lib/crispasr/build/src/libcrispasr.so | grep -m1 -E '0\\.8\\.[0-9]+'` shows which version is actually linked.

Since v0.8.44 the release tarball ships `crispasr_session.h` alongside `crispasr.h`. The CGO bridge still declares the session prototypes inline (`internal/asr/crispasr_cgo.go`), so copying headers is not part of the flow.

Note: `crispasr_audio_load` (the C ABI path used by the bot) still resamples with miniaudio's linear interpolator. The polyphase resampler added in v0.8.30 is only wired into the CLI's `read_audio_data()`; `crispasr_audio_resample()` is available to callers that need it.

The build script handles both amd64 and arm64 via the `TARGETARCH` environment variable (defaults to `amd64`).

The ggml submodule commit is resolved automatically at build time from the CrispASR GitHub API (`/git/trees/{tag}`), so updating `CRISPASR_VERSION` alone is sufficient. If the API call fails, the script falls back to the pre-built ggml libraries from the CrispASR tarball (skipping the SIGILL-safe rebuild).

The ggml rebuild itself lives in `scripts/build-ggml.sh` (usage: `build-ggml.sh <output-dir>`; `CRISPASR_VERSION` is taken from the environment when set, otherwise from `scripts/crispasr-version.sh`). `build-crispasr.sh` calls it unless `GGML_PREBUILT_DIR` points to an existing sanitized build, in which case those libraries are used verbatim (the Docker build relies on this).

## Docker

### AVX-512 SIGILL fix

The pre-built `libggml*.so*` files bundled with CrispASR contain AVX-512 instructions that cause SIGILL on CPUs without AVX-512 support (e.g. Intel i7-1355U).

The build script (`scripts/build-crispasr.sh`) works around this by rebuilding ggml from the CrispASR vendored source with `-DGGML_NATIVE=OFF` (AVX-512 defaults to OFF). The resulting .so files replace the pre-built ones before the Go binary is linked.

In the Dockerfile the rebuild happens in its own `ggml-build` stage, which only depends on `scripts/build-ggml.sh`, `scripts/crispasr-version.sh` and `ARG CRISPASR_VERSION`. Go source changes therefore never invalidate the cmake layer. The `build` stage consumes it through `GGML_PREBUILT_DIR=/ggml` and no longer installs cmake.

On ARM64 the rebuild must also pass `-march=armv8.2-a+dotprod+fp16` (`build-ggml.sh` adds it when `uname -m` is aarch64). With plain `GGML_NATIVE=OFF`, `__ARM_FEATURE_DOTPROD` stays undefined and `ggml_cpu_has_dotprod()` compiles to constant 0, while the prebuilt `libcrispasr` still decides from its own native macros to repack Q4_K/Q5_K/Q6_K tensors at session open; the rebuilt ggml has no tensor traits for them (`ggml_repack_get_optimal_repack_type` returns nullptr) and `crispasr_session_open` segfaults on a null deref (observed with `cohere-transcribe-2-q4_k` on arm64: SIGSEGV addr=0x0 during model switch; parakeet is unaffected because its loader does not use the generic repack path). The flags pin the same baseline the release tarball ships (dotprod=1, fp16_va=1, sve=0, matmul_int8=0 — these `ggml_cpu_has_*` symbols are compile-time constants in the ARM build, not runtime probes). When bumping `CRISPASR_VERSION`, re-check the tarball's `libggml-cpu.so` constants against the rebuilt one (`nm -D` + disassemble the stubs, or simply open a cohere-transcribe-2 model on arm64). Workaround for already-published images: `CRISPASR_GGUF_REPACK=0` in the container environment disables the repack path and the models load (slower decode).

### Multi-arch CI

A single workflow (`.github/workflows/master.yml`) runs the unit tests (`CGO_ENABLED=0 go test ./...` on `ubuntu-latest`, with a coverage profile printed to the step summary) and builds both `linux/amd64` and `linux/arm64` platforms as a build-only check (`push: false`). It does not log in to the registry, tag or publish anything; publishing is done exclusively by the release workflow. Buildx cache (`type=gha`) is still written so the release build reuses the layers.

Each platform runs on a native runner (`ubuntu-latest` for amd64, `ubuntu-24.04-arm` for arm64, free for public repos), so no QEMU emulation is involved. The matrix carries `platform`/`runner`/`arch` per entry; cache scopes are per arch. Do not reintroduce `docker/setup-qemu-action` unless a runner is switched back to an x86 host.

### Release images

`.github/workflows/release.yml` publishes versioned images when a GitHub release is published (also runnable via `workflow_dispatch` with a `tag` input). The image is tagged with the release tag minus the leading `v` (e.g. release `v1.2.3` → `ghcr.io/<owner>/<repo>:1.2.3`) plus the release commit SHA; `latest` is only moved for non-prerelease releases. Per-arch staging tags are `<arch>-<version>` and are merged into a multi-arch manifest.

The same tag is compiled into the binary with `-X github.com/cesto93/go-asr-bot/internal/version.Version` (build-arg `VERSION`, default `dev`), so `/status` and the startup log report it. `release.yml` passes `needs.meta.outputs.tag`; `make docker-build` derives it from `git describe --tags --always --dirty`. The Docker context excludes `.git`, so the version cannot be resolved inside the image — it must arrive as a build-arg.

### ARM64

The build script supports `TARGETARCH=arm64` for ARM64 builds. Pre-built ARM64 binaries are downloaded from a separate CrispASR release URL. Build with:

```bash
make docker-build-arm64
# or
docker build --build-arg TARGETARCH=arm64 -t go-asr-bot:latest-arm64 .
```

For native ARM64 builds outside Docker, set `TARGETARCH=arm64`:

```bash
TARGETARCH=arm64 go generate ./internal/asr/
go build .
```

### Docker Compose

```bash
./scripts/install.sh
```

Or manually:

```bash
docker compose pull
docker compose up -d
```

Requires a `.env` file with `TELEGRAM_BOT_TOKEN` set.

Data lives in named volumes, never in the project directory: `asr-data` is mounted at `/opt/go-asr-bot` (dynamic `state.yaml`) and `asr-models` at `/opt/go-asr-bot/models`. Do not bind-mount the repository at `/opt/go-asr-bot`: if that host directory is deleted or replaced (e.g. `rm -rf` + re-clone) while the container keeps running, the bind mount is orphaned and every path below it fails with `ENOENT` (`mkdir /opt/go-asr-bot/models: no such file or directory`). The container then has to be recreated with `docker compose up -d --force-recreate`.

The only bind mount is a single read-only file: `./config.yaml:/opt/go-asr-bot/config.yaml:ro`, layered on top of the `asr-data` volume. This static file is delivered via GitOps; the bot never writes it, so it stays user-owned on the host (no more root-owned rewrites). It must exist before the first `docker compose up` (otherwise Docker creates a directory at that path); `scripts/install.sh` copies `config.example.yaml` to `config.yaml` when missing. The dynamic `state.yaml` is deliberately not bind-mounted: `config.SaveDynamic` writes it atomically inside the `asr-data` volume, so Telegram choices survive restarts and GitOps syncs alike. One caveat remains for the static file: the single-file mount follows the inode, so a GitOps sync or editor that replaces the host file by rename leaves the container on the old inode — recreate the container afterwards (`docker compose up -d --force-recreate`). `docker-compose.yml` sets no config env vars anymore (files win over the legacy env names); `.env` only carries `TELEGRAM_BOT_TOKEN` (and optionally the path vars).

`scripts/install.sh` pulls the published multi-arch image from GHCR (it does not build locally).

## Runtime dependencies

- **libcrispasr.so**, **libggml*.so**, **libopenblas.so.0** — handled by `go generate` or Docker

## Project structure

```
main.go              # entry point, graceful shutdown
cmd/                 # cobra root command (bot entrypoint)
config/              # static/dynamic/env config, ModelVariant definitions, HTTP download
internal/asr/        # Engine interface + CrispASR CGO bridge
internal/bot/        # bot struct, long-polling updates, hot-reload
internal/handlers/   # message & command handlers
scripts/             # build scripts, docker-entrypoint, install/uninstall
Makefile             # docker-build, docker-build-arm64, test, coverage targets
data/                # test audio files
lib-imported/        # Pre-built CrispASR tarball (generated by go generate)
.github/workflows/   # CI/CD (master.yml — unit tests + multi-arch build check, release.yml — publish)
```

## Models directory

Each model variant lives in its own subdirectory named after the model `.gguf` file:

```
/opt/go-asr-bot/models/
├── cohere-transcribe-2-q4_k.gguf/
│   └── cohere-transcribe-2-q4_k.gguf
├── cohere-transcribe-2-q8_0.gguf/
│   └── cohere-transcribe-2-q8_0.gguf
├── cohere-transcribe-2-nano-q4_k.gguf/
│   └── cohere-transcribe-2-nano-q4_k.gguf
├── cohere-transcribe-2-nano-q8_0.gguf/
│   └── cohere-transcribe-2-nano-q8_0.gguf
├── cohere-transcribe-q8_0.gguf/
│   └── cohere-transcribe-q8_0.gguf
├── cohere-transcribe-q4_k.gguf/
│   └── cohere-transcribe-q4_k.gguf
├── parakeet-tdt-0.6b-v3-q4_k.gguf/
│   └── parakeet-tdt-0.6b-v3-q4_k.gguf
├── parakeet-tdt-0.6b-v3-q8_0.gguf/
│   └── parakeet-tdt-0.6b-v3-q8_0.gguf
├── parakeet-tdt-0.6b-v3-q5_0.gguf/
│   └── parakeet-tdt-0.6b-v3-q5_0.gguf
└── parakeet-tdt-0.6b-v3.gguf/
    └── parakeet-tdt-0.6b-v3.gguf
```

## Notes

- Model download uses `net/http` directly, writing files to `MODELS_DIR/<model-file>/<model-file>`. The file is written to `<name>.part` and renamed on success, so an interrupted download is never mistaken for a complete model.
- Downloads use a dedicated client (`downloadClient` in `config/download.go`) with dial/TLS/response-header timeouts and a 2 minute idle watchdog: if no bytes arrive for that long the request is cancelled and the download fails instead of hanging. Progress is logged every 15s, and a `Content-Length` mismatch aborts the download.
- `DownloadModelTo(variant, dir)` backs `DownloadModel` (uses `MODELS_DIR`). `DownloadModelWithProgressCtx` adds a byte-progress callback used by the bot menu.
- If a model directory contains a subdirectory instead of the expected file (e.g. from an older download), `ResolveModelPath` in `config/models.go` drills one level deeper automatically.
- `ModelFileExists` (stat only, no network) is what the bot and startup use to decide whether to download; `RepairModelCtx` is the heavier variant: it HEADs the published file, compares `Content-Length` with the local size, and re-downloads when they differ. This exists because a model left truncated by an interrupted download of an older release was never picked up again (the file already existed) and failed to load on every selection.
- Model paths also support an `mmproj-*` sidecar file (not currently used by CrispASR, but kept for potential future mmproj support).
- `default_model` accepts variant names (e.g. `cohere-transcribe-2-q8_0`), not raw file paths.
- `Bot.Run` handles every update in its own goroutine, so a long model download/load or a transcription never blocks the rest of the bot. Because of that, shared state is guarded: `Bot.mu` (engine, model name, cfg, authorized user), `Handler.mu` (current `asr.Engine`) and `crispasrEngine.mu` (serializes all calls into a CrispASR session). Keep that ordering — never call back into `Bot` while holding `Handler.mu`.
- `Bot.SetModel` is single-flight (`switchMu` with `TryLock`): a second click while a switch is running is refused instead of starting another download. The refusal names what is running (`model (stage, elapsed)`), because a slow download/load used to be indistinguishable from a wedged one. It downloads if needed, closes the old engine **before** loading the new one (two models in memory can OOM the container), restores the previous model if loading fails, and logs every step (download, close, load, switch) with timings.
- The switch state lives in `Bot.switching` (`stateMu`), exposed through `SwitchStatus()`. `SetModel` sets a stage (`preparing`, `downloading`, `closing previous model`, `loading`, `restoring previous model`, `saving config`) and a heartbeat goroutine logs `model switch still running` every 20s plus a WARN after 10 minutes, so a C-level hang in `crispasr_session_open` is visible in the logs even though it cannot be interrupted. Every long step is also bounded: the download/repair runs under `switchDownloadTimeout` (20min, `context.WithTimeout` + `DownloadModelWithProgressCtx`), the C load under `switchLoadTimeout` (90s, `loadWithTimeout` abandons and closes a late engine) and the close under `switchCloseTimeout` (30s, `closeWithTimeout`), so a stuck step frees `switchMu` instead of blocking every later click behind "Already switching" forever. The Telegram client (`api.Client`, 90s, above the 60s long-poll) means `answerCallbackQuery`/edits cannot hang the callback spinner indefinitely.
- `/status` and the model menu render `SwitchStatus()`. The menu keeps its keyboard during a switch and is re-edited every `menuRefreshInterval` (10s in `internal/handlers/menu.go`) so progress is visible; the refresher is stopped before the final edit. Do not go back to blanking the keyboard while a switch runs: with a multi-GB download that is indistinguishable from a frozen bot. The final edit retries once and falls back to a fresh menu message (`editMenuWithFallback`) when the original message can no longer be edited, so the user never ends up with an orphaned "Switching..." message and no working keyboard.
- Before the first load `SetModel` also runs `RepairModelCtx` (pre-load repair) so a truncated GGUF — which can hang `crispasr_session_open` instead of erroring — is re-downloaded before it is ever loaded. If loading still fails, `retryBrokenModel` calls `config.RepairModelCtx` and retries the load once after a re-download (`preRepaired` tracks that the pre-load repair already fired). A model file that exists but is truncated otherwise fails on every attempt with a menu that keeps advertising it as `(download)`/ready.

## Tests

Run the suite without CGO so the CrispASR bridge is not linked (CI uses the same command):

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go test -covermode=atomic -coverprofile=coverage.out ./...
```

- `config/`: config precedence (defaults < static < dynamic, legacy env ignored, token env-only), legacy fallback from the static file, `SaveDynamic` round trip (state-only, atomic, permissions, static untouched), `ResolveModelPath` layouts, `ModelFileExists`, and the download pipeline (skip existing files, progress callback, context-cancelled downloads, mmproj sidecars, bad status, incomplete body, idle watchdog, `RepairModelCtx` for truncated files and offline hosts).
- `internal/handlers/`: command and callback routing against a fake Telegram API (`httptest` + `tgbotapi.NewBotAPIWithAPIEndpoint`), model menu labels and switch-status rendering, the keyboard surviving a switch edit, the fresh-message fallback when an edit fails, `findGGUF`, `downloadedModels`, `HelpText`.
- `internal/bot/`: authorization, message classification, `SetModel` switch state/single-flight/pre-load repair/restore/re-download, `loadWithTimeout` freeing the switch after a hung load, language persistence and `Reload`. The engine factory is injectable (`Bot.newEngine`) so switches are tested without CGO.
- `internal/asr/`: backend factory wiring and `AudioToPCMBytes` temp-file handling via an injected `crispASRLoad`.

Tests must not hardcode a built-in model variant name: changing the default model or removing a variant should not break the suite. Derive the expected default from `defaultModelVariant` (config tests) or assert it is registered (`TestModelVariantsAreConsistent`), and register synthetic variants (`registerVariant` in `internal/bot`, `registerTestModel` in `internal/handlers`) for tests that need a known model. The registry is global and `Load`/`LoadModels` merge into it, so a test that passes only in the full suite (e.g. leaked from a host `/opt/go-asr-bot/config.yaml`) is a bug — check with `-run` in isolation.

## Conventions

- **No comments** in code unless necessary for non-obvious logic
- **No emojis** in code or commit messages
- Imports grouped: stdlib first, then third-party, then internal
- Error handling: return errors up, log at call site
- Handlers go in `internal/handlers/`, one file per concern if they grow
- Bot lifecycle managed in `internal/bot/bot.go`

## Telegram UI

- Model selection is graphical: `/models` and the "Change model" button in `/status` all send an inline keyboard built in `internal/handlers/menu.go`.
- Buttons use callback data prefixed with `mdl:` (`mdl:menu`, `mdl:close`, `mdl:set:<variant>`). Inline keyboards are limited to 64 bytes per callback payload, so keep the prefix short.
- Labels mark the active model with `(active)` and models not stored locally with `(download)`; selecting one triggers the download in `Bot.SetModel`.
- Callback queries are dispatched in `Bot.Run` (`internal/bot/bot.go`) with the same `USER_ID` authorization as messages, then handled by `Handler.HandleCallback` in a separate goroutine. The callback is answered immediately, then the menu message is edited to "Switching to ..." **with the keyboard kept**, refreshed with the live switch status while `Bot.SetModel` runs, and edited again with the final menu (or the failure) when it returns. A click that arrives while a switch is running is answered with `Already switching: <status>` and leaves the menu untouched.
