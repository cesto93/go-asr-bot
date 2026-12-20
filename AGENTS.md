# go-asr-bot

Telegram bot (Go 1.26, `telegram-bot-api/v5`) transcribing voice via the CrispASR C library (CGO). Entry: `main.go` -> `cmd/root.go` (cobra, **no config flags**) -> `config.Load`, `bot.New`, `config.Watch`/`Bot.Reload` in `Bot.Run`.

Packages: `config/` (files, model registry, downloads), `internal/asr/` (`Engine` interface + CGO bridge; only `crispasr` backend, registered only under `//go:build cgo`), `internal/bot/` (lifecycle, `SetModel`), `internal/handlers/` (commands/voice/menu, via `Server` interface).

## Commands

```bash
CGO_ENABLED=0 go test ./...                                   # CI command; do not use bare `make test` (no CGO_ENABLED=0, may link the C bridge)
CGO_ENABLED=0 go test -run TestName ./internal/bot            # single test/package — also use to check isolation (see Tests)
CGO_ENABLED=0 go test -covermode=atomic -coverprofile=coverage.out ./...
CGO_ENABLED=1 go generate ./internal/asr/ && CGO_ENABLED=1 go build .
TELEGRAM_BOT_TOKEN=... CGO_ENABLED=1 go run .                 # requires the generated lib first; token has no file fallback
make docker-build                                             # VERSION from `git describe`; make docker-build-arm64 for arm64
```

No lint/typecheck config in repo; CI is `go test` + Docker build only.

## Configuration — traps

Split config, precedence **defaults < static < dynamic**; legacy env vars are ignored (one warning/process):

- **Static** `config.yaml` (`CONFIG_PATH`, default `/opt/go-asr-bot/config.yaml`): `log_level=info`, `user_id=0` (allow all), `crispasr_threads=4`, `models`. **Never written by the bot.**
- **Dynamic** `state.yaml` (`DYNAMIC_CONFIG_PATH`, default beside the static file): `language`, `default_model` (default `cohere-transcribe-2-q4_k`). Written **only** by `config.SaveDynamic` (atomic, 0600) on `/setlang` and model switch.
- **Env only**: `TELEGRAM_BOT_TOKEN` (required; a `telegram_token` key in the static file is ignored+warned), `MODELS_DIR`, `CONFIG_PATH`, `DYNAMIC_CONFIG_PATH`. Ignored legacy env: `LOG_LEVEL`, `USER_ID`, `CRISPASR_THREADS`, `ASR_LANGUAGE`, `ASR_DEFAULT_MODEL`, `DEBUG`.

Legacy fallback is presence-aware: a dynamic key absent from `state.yaml` falls back to static `language`/`default_model`, but explicit `language: ""` in state wins (pointer fields in `config/config.go` — preserve).

Both files are watched via parent dirs (fsnotify), but only some keys hot-reload: `language`, `user_id`, model definitions reload; hand-edited `default_model` and `log_level` need restart, `crispasr_threads` applies at next model switch. Startup falls back to a no-ASR bot if the initial model download/load fails (`cmd/root.go`).

## Models

- Effective registry = `LoadModels` merging static `models:` over the 4 built-in `cohere-transcribe-2*` variants (`config/models.go:defaultModelVariants`) — new models need no rebuild. Omitted fields fall back to the built-in of the same name; `backend` defaults to `crispasr`; trailing `/` on `base_url` trimmed; entries lacking `model_file`/`base_url` are skipped with a warning. Reloading merges again; **removing/renaming an entry needs a restart**. Never persisted back; `SaveDynamic` writes only `language`/`default_model`.
- Access only via `ModelVariantFor`, `ModelVariantNames`, `ModelVariantsSnapshot` (mutex-guarded). `RegisterModelVariant`/`UnregisterModelVariant` are for tests/runtime. Do not read `modelVariants`/`defaultModelVariants` directly outside `config`.
- `default_model` is a **variant name, not a path**. Files live at `MODELS_DIR/<model_file>/<model_file>` (+ optional `mmproj_file` sidecar, currently unused by CrispASR). `ResolveModelPath` drills one level deeper if the expected file path is a directory (legacy layout).
- Downloads (`config/download.go`): written to `<file>.part` then renamed, size mismatch aborts, 2-min idle watchdog cancels. Existing files are **skipped** — so repair of truncated files relies on `RepairModelCtx` (HEAD + size compare + re-download; keeps local file when offline), not on `ModelFileExists` (stat-only, used by startup/menu to decide to download).

## Native build (CrispASR/ggml)

- `go generate ./internal/asr/` runs `scripts/build-crispasr.sh` (see `generate.go`); the script uses `../../` paths, so generate from the package — don't run it from repo root. The pre-built tarball must already be in `lib-imported/` (gitignored cache); script aborts with the exact release URL if missing. No CMake/submodule needed for extraction.
- **Version bump = 3 things in one commit**: `scripts/crispasr-version.sh`, Dockerfile `ARG CRISPASR_VERSION`, and replace `lib-imported/libcrispasr-linux-<arch>.tar.gz` (script does **not** check tarball version — stale tarball silently links old libs). Verify: `strings lib/crispasr/build/src/libcrispasr.so | grep -m1 -E '0\.8\.[0-9]+'`.
- ggml is rebuilt with `GGML_NATIVE=OFF` (`scripts/build-ggml.sh`, commit resolved via CrispASR GitHub API) to avoid AVX-512/SVE SIGILL from pre-built libs. If cmake/curl missing or rebuild fails, `build-crispasr.sh` **silently falls back to pre-built ggml** (SIGILL risk). Docker avoids this via its own cacheable `ggml-build` stage + `GGML_PREBUILT_DIR=/ggml`. On arm64 `build-ggml.sh` must keep `-march=armv8.2-a+dotprod+fp16` — without it, repack of Q4_K/Q5_K/cohere models segfaults (`ggml_repack_get_optimal_repack_type` null). Workaround for published images: `CRISPASR_GGUF_REPACK=0`.
- `TARGETARCH` (default `amd64`) selects tarball/arch for native builds: `TARGETARCH=arm64 go generate ./internal/asr/`.
- Session prototypes are declared inline in `internal/asr/crispasr_cgo.go` even though the tarball ships `crispasr_session.h`; copying headers is not part of the flow. `crispasr_audio_load` resampling is miniaudio linear (polyphase is CLI-only upstream).

## Docker / CI / release

- Compose: only bind mount is `./config.yaml:/opt/go-asr-bot/config.yaml:ro` over named volumes `asr-data` (`/opt/go-asr-bot`, holds bot-written `state.yaml`) and `asr-models`. **Never bind-mount the repo** at `/opt/go-asr-bot` (orphaned mount -> `ENOENT` on delete/re-clone, needs `--force-recreate`). `state.yaml` must not be GitOps-delivered.
- `config.yaml` must exist before first `docker compose up` (else Docker creates a directory there): `cp config.example.yaml config.yaml`. Single-file mount follows the inode — if GitOps/editor replaces it by rename, `docker compose up -d --force-recreate`. There is no `scripts/install.sh`; use `docker compose pull && docker compose up -d` (requires `.env` with `TELEGRAM_BOT_TOKEN` — don't read/print it).
- `.github/workflows/master.yml`: `CGO_ENABLED=0` tests + build-only multi-arch Docker on **native** runners (`ubuntu-latest` amd64, `ubuntu-24.04-arm` arm64), no QEMU, no publish. `release.yml` alone publishes to GHCR (tag minus `v`, plus SHA; `latest` only for non-prereleases).
- Image version must come as build-arg `VERSION` (`.dockerignore` excludes `.git`): release passes the tag, `make docker-build` derives `git describe`. It is compiled into `internal/version.Version` for `/status`/startup log.

## Model switching & concurrency invariants

- `Bot.Run` handles each update in its own goroutine. Guarded state: `Bot.mu` (engine/model/cfg/user), `Handler.mu` (engine), `crispasrEngine.mu` (serializes C session calls), `Bot.stateMu` (switch phase). **Never call back into `Bot` while holding `Handler.mu`.**
- `Bot.SetModel` is single-flight (`switchMu.TryLock`); a concurrent click is refused with the running `model (stage, elapsed)`. It **closes the old engine before loading the new one** (OOM otherwise), restores the previous model on load failure, and every long step is bounded (download/repair ctx, `loadWithTimeout`, `closeWithTimeout` in `internal/bot/bot.go`) so a hung C call frees `switchMu` instead of wedging forever.
- Before loading, `SetModel` runs `RepairModelCtx`, and `retryBrokenModel` re-repairs+retries once after a failed load — a truncated GGUF can **hang** `crispasr_session_open`, not just error. Don't remove these.
- Telegram client timeout (90s) must stay above the 60s long-poll (`internal/bot/bot.go`).
- Menu UI (`internal/handlers/menu.go`): callback data `mdl:menu|close|set:<variant>` (64-byte limit — keep prefix short). During a switch the keyboard **stays** and the menu is re-edited with live `SwitchStatus()` (~10s); final edit retries then falls back to a fresh menu message (`editMenuWithFallback`). Don't blank the keyboard mid-switch. Callbacks get the same `user_id` authorization as messages.

## Tests

- Always `CGO_ENABLED=0` (bridge excluded; CI does the same). Injectables exist so no CGO needed: `Bot.newEngine`, `crispASRLoad`, fake Telegram via `httptest` + `tgbotapi.NewBotAPIWithAPIEndpoint`.
- **Don't hardcode built-in variant names**: derive the default (config tests: `defaultModelVariant`; consistency: `TestModelVariantsAreConsistent`) and register synthetic variants (`registerVariant` in `internal/bot`, `registerTestModel` in `internal/handlers`).
- Registry is global and `Load` merges host config — a test passing only in the full suite is a leak bug; reproduce with `go test -run ...` in isolation.

## Conventions

No emojis in code/commits. Imports grouped stdlib / third-party / internal. Return errors up, log at call site. Concise why-comments only for non-obvious traps (native/concurrency above). New handlers in `internal/handlers/`, bot lifecycle in `internal/bot/bot.go`.
