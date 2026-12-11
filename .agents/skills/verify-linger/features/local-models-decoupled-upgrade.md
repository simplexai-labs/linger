# Decoupled Local Models Kit & In-Place Engine Upgrades

Verify independent `localmodels` kit updates (hot-swapping the pinned Python kit without a Linger Desktop Shell release) and in-place inference engine upgrades (upgrading `llama.cpp` / `polystrata` binaries for already-downloaded models without re-downloading weights or restarting Linger) across Go Daemon, Local Installation, Desktop, TeamHub, Agent Service, and Web **Settings › Models**.

Every permanent case below carries a stable Case ID (`UPG-SHELL-*`, `UPG-V2-*`, `UPG-FEED-*`, `UPG-COMPAT-*`, `UPG-UI-*`, `UPG-BYOK-*`) so coverage and regressions can be tracked release-over-release alongside Suites A and B.

Use the [shared execution and evidence rules](README.md).
General Local Models setup, model downloads, BYOK switching, and sleep/quit behavior live in [Local Models and BYOK](local-models-and-byok.md).
Desktop Shell and V2 split-bundle updates live in [Desktop Client and Local Installer](desktop-and-installer.md#auto-updater-v2-split-bundle-updates-and-in-place-upgrade).

Authoritative references:

- [Local Inference](../../../../docs/local-inference.md)
- [Local Models contract](../../../../contracts/openapi/components/local-models.yaml)
- [Shared manifest test vectors](../../../../contracts/fixtures/localmodels-manifest-vectors.json)
- [Go Daemon kit & engine upgrade implementation](../../../../apps/computer/local-daemon/internal/localmodels/)
- [TypeScript active-kit resolver](../../../../packages/local-installation/src/localmodels-active.ts)
- [Web kit update & engine upgrade UI](../../../../apps/web/src/features/local-models/)

## Architecture, feature gates, and security invariants

Decoupled upgrades split Linger's release cadence from `simplex-localmodels` and its inference engines:

1. **Two-tier kit resolution (`bundled` vs `active`):**
   - Linger ships a bundled `localmodels` kit pinned in `apps/desktop/distribution/*.json` (`0.2.0` at baseline), recorded in `<home>/tools/localmodels/bundled.json`.
   - Independent kit updates download, verify, unpack, smoke-test, migrate, and atomically activate a newer signed kit into `<home>/tools/localmodels/active.json` (`0600` POSIX / owner+SYSTEM ACL Windows) and update `computer/config.json` (`local_models.python`, `local_models.module_directory`).
   - Both Go (`internal/localmodels/kit_active.go`, `tool_handle.go`) and TypeScript (`packages/local-installation/src/localmodels-active.ts`) resolve the effective kit via `ResolveEffectiveKit` / `resolveEffectiveToolSource`:
     - If `active.json` exists, parses cleanly, matches the current platform, passes Ed25519 signature verification against the embedded public key, passes host compatibility (`minLingerVersion`, `maxLingerVersion`, `minDaemonVersion`, `cliContract`, `diskSchemas`, `httpContracts`, `runtimeBaselines`), satisfies `bundled_version < active_version`, and passes binary SHA-256 verification, `active` wins (`origin: "active"`).
     - If `active.json` is missing, corrupt, tampered, incompatible, or superseded by a Desktop Shell upgrade where `bundled_version >= active_version` (both `new_bundled > active` and `new_bundled == active`), resolution fails closed to `bundled`, retires obsolete `active.json`, and refreshes `bundled.json`.
     - When `active > new_bundled` and remains compatible after a Shell upgrade, `active` is preserved without downgrading **and** `bundled.json` is refreshed to `new_bundled` so any subsequent rollback lands on the current Shell's bundled kit instead of an older Shell's baseline.
   - `ToolHandle` (`internal/localmodels/tool_handle.go`) reference-counts live kit invocations so an active `Swap()` switches subsequent calls to the new kit immediately while in-flight commands drain safely on the previous kit without restarting the Go Computer Daemon or killing running `llama-server` / `polystrata` inference processes.
   - `LastAppliedAt` lifecycle: `Bundled` kits report an empty `last_applied_at` in `GET .../kit-update` and CLI `--status --json`; `Apply` writes the same RFC3339 timestamp to `active.json`'s `updatedAt` and `status.last_applied_at`; Daemon restart hydrates `last_applied_at` from `active.json`'s `updatedAt`; rollback to a prior `active` kit restores `previous.UpdatedAt`; rollback to `bundled` clears `last_applied_at`.
2. **Protocol negotiation & version floors:**
   - Agent Service enforces Computer version `>= 0.76.0` for `local_models_engine_upgrade` (`apps/node-services/src/agent/runner-gateway/local-computer-management.ts`), and `runner.welcome` negotiates `service_features`: `local_models_kit_update`, `local_models_engine_upgrade`, and `local_models_kit_current_engines`. Older Agent Services that do not announce those features never receive `engine_update` fields, kit-update payloads, or `current_engines` (preventing WebSocket `1002` disconnects on mixed-version deploys).
   - Public Web APIs (owner-only mutations; non-owner Tenant members get read-only redacted status and `403`):
     - `GET /v0/tenants/{tenantId}/local-computers/{computerId}/local-models/kit-update`
     - `POST /v0/tenants/{tenantId}/local-computers/{computerId}/local-models/kit-update/actions` (`action`: `check`, `apply`, `rollback`, `dismiss`; optional `channel` and `force_retry` on `check`/`apply`)
     - `POST /v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions` with `action: "upgrade_engine"` (optional `defer_until_idle: true` or `force_terminate: true`) and `action: "cancel"` (cancels `waiting_for_idle` or staging)
   - Local Daemon CLI (`linger-computer-daemon localmodels update`):
     - Flags: `--status`, `--check`, `--apply`, `--rollback`, `--dismiss`, `--channel next|stable`, `--feed-url <https://...>`, `--force-retry`, `--offline`, `--config <path>`, `--json` (plus `--timeout`, `--daemon-state-dir`, `--tools-root`, `--state-dir`, `--base-dir`, `--python`, `--module-dir`).
     - Exit codes: `0` success, `1` runtime/verification/policy error, `2` invalid flags/usage.
     - When the Daemon is running, the CLI delegates through the local control socket (`delegated: true`) so daemon state, SSE invalidations, and CLI output remain coherent; when the Daemon is stopped, it runs standalone against `--config`.
3. **Fail-closed cryptographic, compatibility, and network security invariants:**
   - **Hardcoded Ed25519 trust anchor:** Manifest signatures verify exclusively against the compiled-in public key (`localmodels-ed25519-2026-01`, Schema v2, canonical JSON matching `contracts/fixtures/localmodels-manifest-vectors.json`). Production binaries expose **zero** environment-variable overrides for public keys, signature bypass, or loopback feed URLs.
   - **Strict feed URL guard:** `--feed-url` and manifest download URLs require HTTPS (`http://` is rejected with exit code `2` on CLI flags or `invalid_feed_url` at fetch time) and block loopback, link-local, metadata, multicast, and private RFC 1918/ULA addresses (`internal/localmodels/kit_manifest.go`, `kit_updater.go`).
   - **Feed resolution order (v-major pre-wired + concurrent npm mirrors):**
     1. Versioned CloudFront channel pointer (`https://releases.heylinger.com/cli/localmodels/channels/v4/<channel>/manifest.json`).
     2. On HTTP `403`/`404`, automatic fallback to the legacy channel pointer (`https://releases.heylinger.com/cli/localmodels/channels/<channel>/manifest.json`).
     3. On channel pointer failure, concurrent npm registry dist-tag lookup across all configured registries (`@simplexai/localmodels/<channel>`, e.g. `registry.npmmirror.com` and `registry.npmjs.org`) picking the highest valid PEP 440 / SemVer candidate (including `alpha`/`beta`/`rc` and 4-part hotfixes) so a lagging mirror never masks a newer release; then fetch the direct signed release manifest (`https://releases.heylinger.com/cli/localmodels/<version>/manifest.json`).
     4. Channel policy: an active `stable` release stays pinned to `stable` and is never pulled back into `next`; lagging `npm` `latest` tags that point to `.dev` builds older than an active `stable` release are ignored rather than surfaced as false failures.
   - **Compatibility & rejection guards (fail-closed):**
     - `minDaemonVersion` strictly tracks the `@linger/computer` version namespace (`0.76.0`+), while `minLingerVersion`/`maxLingerVersion` track the Linger App/Desktop release namespace (`0.2.x`).
     - Missing or non-SemVer (`"dev"`) `LingerVersion` or `DaemonVersion` fails closed (`incompatible_linger_version` / `incompatible_daemon_version`) instead of skipping bounds. Standalone headless Daemons and offline CLI runs (`localmodels stop`, `model-source`, `setup-*`) without a Desktop `LINGER_APP_VERSION` pass `AllowMissingLingerVersion` (`allowMissingLingerVersion` in TypeScript) and still evaluate `minDaemonVersion` against the Daemon's own `transport.ReleaseVersion`. TypeScript kit resolution never observes the running Daemon, so it passes `allowMissingDaemonVersion` and defers `minDaemonVersion` to that boundary instead of retiring `active.json` on a guessed version.
     - Incompatible manifests report `state: "incompatible"` with structured `incompatible_reason` (which Web UI maps to reason-specific copy instead of unconditionally telling users to upgrade Linger) and refuse `--apply` (exit `1`).
     - Manual rollback writes `<home>/tools/localmodels/rejected.json` (`<version>:<sha256>:manual_rollback`) so normal checks suppress re-offering that exact build until `--force-retry` or a newer version arrives.
   - **Error & path redaction:** Non-owner `GET .../kit-update` sets `viewer_is_owner: false` and omits `status.error_message` and host paths; non-owner `POST .../kit-update/actions` returns `403 LOCAL_MODELS_KIT_ACTION_FORBIDDEN`, and non-owner `upgrade_engine` returns `403 LOCAL_MODEL_ACTION_FORBIDDEN`.

## Automated checks to reuse first

Run the cross-platform helper (`node .agents/skills/verify-linger/scripts/verify-local-client.mjs`) or run the focused unit and integration suites directly:

| Scope                                                   | Focused command                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| ------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Go Daemon kit manifest, active resolver, updater & CLI  | `(cd apps/computer/local-daemon && go test -count=1 ./internal/localmodels -run 'Test.*(Kit\|Active\|Manifest\|Smoke\|Unpack\|ToolHandle\|EngineUpgrade)' && go test -count=1 ./cmd/linger-computer-daemon ./internal/linger/control -run 'Test(RunLocalModels\|ResolveStartupLocalModels\|ReconcileStartupLocalModels\|BuildDaemonKitUpdater\|ServerLocalModels)' && go test -count=1 ./internal/daemon ./internal/computerconfig -run 'Test.*(LocalModelsKit\|EngineUpdate\|UpgradeEngine\|UpdateLocalModelsTool)')` |
| TypeScript active-kit resolver & shared vectors         | `pnpm --filter @linger/local-installation exec vitest run src/localmodels-active.test.ts src/localmodels-computer.test.ts`                                                                                                                                                                                                                                                                                                                                                                                             |
| Desktop V2 split-bundle version & baseline helpers      | `pnpm --filter @linger/desktop exec vitest run src/main/v2-runtime-helpers.test.ts src/main/v2-shell-baseline.test.ts`                                                                                                                                                                                                                                                                                                                                                                                                 |
| Agent Service kit-update & engine-upgrade gateway/HTTP  | `pnpm --filter @linger/node-services exec vitest run --project agent tests/agent/runner-gateway/runner-local-models-kit.test.ts tests/agent/runner-gateway/runner-gateway-local-models.test.ts tests/agent/executor/http/local-computer-models-http.test.ts`                                                                                                                                                                                                                                                           |
| TeamHub kit-update & engine-upgrade handlers            | `make -C apps/teamhub test` (`internal/app/handlers_local_models_kit_test.go`, `internal/app/handlers_local_models_test.go`)                                                                                                                                                                                                                                                                                                                                                                                           |
| Web kit banner, Details modal & engine upgrade UI       | `pnpm --filter @linger/web test src/features/local-models/local-models-kit-update.test.tsx src/features/local-models/local-model-engine-upgrade.test.tsx src/features/local-models/local-models-page.test.tsx`                                                                                                                                                                                                                                                                                                         |
| Web isolated-stack Settings › Models & kit-update probe | `VERIFY_MODELS_SETUP=1 .agents/skills/verify-linger/scripts/verify.sh`                                                                                                                                                                                                                                                                                                                                                                                                                                                 |

## Permanent Case Matrix (`UPG-*`)

| Case ID         | Theme                                 | Primary surfaces / scripts                                                                               | Required checks                                                                                                                                                                                                            |
| --------------- | ------------------------------------- | -------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `UPG-SHELL-01`  | Shell upgrade quadrant 1 (bundled)    | `verify-desktop-upgrade.mjs`, Desktop Shell upgrade                                                      | Pure `bundled` (`dev113` → `dev115`): `Origin=Bundled`, `bundled.json=dev115`, running model PID preserved with `engine_update.available=true`, in-place upgrade reuses weights                                            |
| `UPG-SHELL-02`  | Shell upgrade quadrant 2 (retire)     | `active_kit_startup_test.go`, `localmodels-active.test.ts`, live Daemon startup                          | Both `new_bundled > active` and `new_bundled == active` retire `active.json`, resolve `Origin=Bundled`, refresh `bundled.json`, clear `last_applied_at`, and reject `rollback` (`409 LOCAL_MODELS_KIT_NO_ROLLBACK_TARGET`) |
| `UPG-SHELL-03`  | Shell upgrade quadrant 3 (keep newer) | `active_kit_startup_test.go`, `localmodels-active.test.ts`, live Daemon startup                          | `active > new_bundled` (compatible) keeps `Origin=Active` without downgrading **and** refreshes `bundled.json` to `new_bundled` so later rollback lands on `new_bundled`                                                   |
| `UPG-SHELL-04`  | Shell upgrade quadrant 4 (incompat)   | `active_kit_startup_test.go`, `localmodels-active.test.ts`, live Daemon startup                          | `active > new_bundled` incompatible with upgraded Linger (`maxLingerVersion` / `MinimumVersions` / `cliContract`) auto-retires `active.json`, falls back to `new_bundled`                                                  |
| `UPG-V2-01`     | V2 2+1 split-bundle & version sync    | `v2-runtime-helpers.test.ts`, `desktop-and-installer.md`                                                 | `backend` 2+1 update leaves `localmodels` kit untouched and passes new `appVersion` to Daemon; `web`-only 2+1 update + cold restart keeps `LINGER_APP_VERSION` aligned across procs                                        |
| `UPG-FEED-01`   | v4 channel + concurrent npm fallback  | `kit_updater_test.go`, live HTTPS feed harness                                                           | `channels/v4/<ch>` attempted first → `403`/`404` fallback to `channels/<ch>` → concurrent npm scan finds `dev116` even when `npmmirror` lags at `dev115`; `stable` stays isolated                                          |
| `UPG-COMPAT-01` | Version namespaces & fail-closed UI   | `kit_manifest_test.go`, `localmodels_update_cli_test.go`, `local-models-kit-update.test.tsx`, real stack | `minDaemonVersion <= DaemonVersion` accepted vs `> DaemonVersion` blocked (e.g. `0.78.0` vs `0.79.0`); missing/`"dev"` host versions fail closed; Web UI renders `incompatible_reason`-specific copy                       |
| `UPG-UI-01`     | Update banner, Details check & retry  | `local-models-kit-update.test.tsx`, `models-setup.spec.ts`, real Web + Daemon                            | Single-row `available` banner (no raw hashes or Details toggle); Details settles on `observed_at` (`Check for updates` → `Update` / `Up to date`), no rollback; `failed` banner **Retry** dispatches `check` vs `apply`    |
| `UPG-UI-02`     | `last_applied_at` full lifecycle      | `kit_updater_test.go`, `GET .../kit-update`, CLI `--status --json`, real Daemon                          | Empty on fresh `Bundled` → set after `Apply` matching `active.json.updatedAt` → survives Daemon restart → restores `previous.UpdatedAt` on prior-active rollback → cleared on `Bundled` rollback & check                   |
| `UPG-BYOK-01`   | BYOK/Subscription deferred kit setup  | `first-run-local-model-setup.md` (`SETUP-09`), Desktop `local-server.ts`                                 | First-run BYOK/Subscription does not block Ready on kit download; background `local_server.background_tool_ready` hydrates kit & unlocks Models/Voice; manual Shell overwrite syncs                                        |

### `UPG-SHELL-01` — Shell upgrade quadrant 1: pure `bundled` (`dev113 → dev115`), engine drift & new model

1. Start from an older Desktop Shell running a pure `bundled` kit (`0.1.0.dev113`, no `active.json`) with a local model loaded and answering. Record engine PID and weight file paths/inodes/mtimes.
2. Upgrade the Shell to a build pinning `0.1.0.dev115` via `verify-desktop-upgrade.mjs`.
3. Verify:
   - `GET .../kit-update` reports `current_origin: "bundled"`, `current_version: "0.1.0.dev115"`, and empty `last_applied_at`; `tools/localmodels/bundled.json` records `0.1.0.dev115` and `active.json` remains absent.
   - The running model's engine PID stays unchanged while `GET .../local-models` surfaces `engine_update.available: true` (`reuses_weights: true`).
   - Triggering in-place engine upgrade preserves model weight inodes/mtimes; downloading a brand-new model immediately uses the new kit's engine version.

### `UPG-SHELL-02` — Shell upgrade quadrant 2: `new_bundled > active` and `new_bundled == active` retirement

1. Exercise both subcases against the compiled Go Daemon (`reconcileStartupLocalModelsConfig` / `ResolveEffectiveKit`) and TS resolver (`resolveEffectiveToolSource` / `installedPinnedTool`):
   - **Subcase A (`new_bundled > active`):** prior `active.json` at `0.1.0.dev114`, Shell upgraded to `new_bundled = 0.1.0.dev115`.
   - **Subcase B (`new_bundled == active`):** prior `active.json` hot-updated to `0.1.0.dev115` (with `bundled.json` still at `0.1.0.dev113`), Shell then upgraded to `new_bundled = 0.1.0.dev115`.
2. In **both** subcases, verify:
   - `active.json` is deleted automatically on startup/reconciliation.
   - Effective resolution returns `origin: "bundled"` at `0.1.0.dev115`, `computer/config.json` points to the `0.1.0.dev115` kit directory, and `bundled.json` is refreshed to `0.1.0.dev115`.
   - `GET .../kit-update` reports `current_origin: "bundled"` with empty `last_applied_at`, `POST .../kit-update/actions` (`{"action":"rollback"}`) returns `409 LOCAL_MODELS_KIT_NO_ROLLBACK_TARGET`, and Computer **Details** offers only **Check for updates** with no rollback control.

### `UPG-SHELL-03` — Shell upgrade quadrant 3: `active > new_bundled` retention with `bundled.json` sync

1. Start from Shell `0.2.1` (`bundled = 0.1.0.dev113`) hot-updated to signed compatible `active = 0.1.0.dev116` (`bundled.json` points to `dev113`).
2. Upgrade Shell to `0.2.2` (`new_bundled = 0.1.0.dev115`, where `dev116 > dev115` and `dev116` remains compatible with `0.2.2`).
3. Verify:
   - Startup reconciliation retains `active = 0.1.0.dev116` (`origin: "active"`, zero downgrade).
   - `tools/localmodels/bundled.json` is **synchronously refreshed** from `dev113` to `dev115`.
   - A subsequent manual rollback from `dev116` lands on `dev115` (current Shell baseline), never skipping back two generations to `dev113`.

### `UPG-SHELL-04` — Shell upgrade quadrant 4: `active > new_bundled` incompatible with upgraded Linger

1. Seed `active.json` at `0.1.0.dev116` whose signed manifest fails compatibility against the upgraded Shell (for example `maxLingerVersion` exceeded, `runtimeBaselines` below the new `MinimumVersions`, or unsupported `cliContract`).
2. Start the upgraded Shell / Go Daemon with `new_bundled = 0.1.0.dev115` and valid `LINGER_APP_VERSION` / `DaemonVersion`.
3. Verify:
   - Startup reconciliation logs `localmodels.active_kit_retired` (`reason=active_incompatible`), deletes the incompatible `active.json`, reverts `computer/config.json` to `new_bundled`, and refreshes `bundled.json` to `0.1.0.dev115`.
   - Local models and Room chat continue working cleanly on `new_bundled`.

### `UPG-V2-01` — V2 2+1 split-bundle updates (`backend` & `web`-only) and `LINGER_APP_VERSION` coherence

1. **`backend` 2+1 update:** Apply a Schema 3 `backend` update (`appVersion` advancing without a Shell swap). Confirm `localmodels` kits and `distribution.json` are never overwritten, existing `active`/`bundled` resolution persists, and `ComputerDaemon` restarts with the new `release.appVersion` as `LINGER_APP_VERSION` to revalidate `active.json`.
2. **`web`-only 2+1 update + cold restart:** Apply a Schema 3 `web`-only update (where `release.modules.backend.source === "shell"`). After cold restart, confirm `resolveColdStartDaemonLaunch` preserves `appVersion: release.appVersion` so `ComputerDaemon` and `LocalServer`/Installer both observe the exact same `LINGER_APP_VERSION`.

### `UPG-FEED-01` — `channels/v4/` priority, `403`/`404` fallback, concurrent npm mirror scan, and `stable` isolation

1. Configure an HTTPS test feed serving `channels/v4/{next,stable}/manifest.json` and verify `channels/v4/<channel>` is requested first when present.
2. Return HTTP `403` (and separately `404`) from `channels/v4/<channel>/manifest.json` and confirm automatic fallback to legacy `channels/<channel>/manifest.json`.
3. Simulate China region (`region=cn`) where both CloudFront channel pointers return HTTP `403`, primary mirror (`registry.npmmirror.com`) lags at `0.1.0-dev.115` (`== currentVersion`), and upstream (`registry.npmjs.org`) serves `0.1.0-dev.116`:
   - Confirm concurrent npm probing does **not** stop early on `cmp >= 0`, discovers `0.1.0.dev116`, fetches its signed manifest, and enters `state: "available"` (never falsely reporting `Up to date`).
4. Verify `stable` channel hygiene: when running an active `stable` kit (`0.1.0`), `resolveCheckChannels` queries only `["stable"]` (never pulled back to `next`), and if CloudFront `channels/stable` returns `403` while npm `latest` still points to an older `.dev` build, the check logs `localmodels.kit_update.lagging_mirror_ignored` and remains `up_to_date` instead of failing.

### `UPG-COMPAT-01` — Real `minDaemonVersion` namespace (`0.78.0`), fail-closed CLI/headless mode, and `incompatible_reason` UI

1. Run the compiled `linger-computer-daemon localmodels update --offline --check --json` binary across:
   - Missing `LINGER_APP_VERSION` in non-headless mode / non-SemVer `"dev"` `DaemonVersion` → fail-closed `incompatible_linger_version` / `incompatible_daemon_version` (never fail-open).
   - Standalone headless Daemon (`LINGER_APP_VERSION` unset, valid `DaemonVersion`, e.g. `"0.78.0"` on current `HEAD`) → `minDaemonVersion` at or below the built `DaemonVersion` (`"0.78.0"`) accepted; `minDaemonVersion` above it (`"0.79.0"`) rejected (`incompatible_daemon_version`).
   - Explicit `LINGER_APP_VERSION: "0.2.2"` against `minLingerVersion: "0.3.0"` → `incompatible_linger_version`; against `cliContract: "5.0"` → `incompatible_cli_contract`.
2. In Web **Settings › Models**, verify distinct `incompatible_reason` values render accurate reason-specific copy (for example `incompatible_linger_version` displays `"Update Linger to {minVersion} or newer to install this update."`, whereas `incompatible_cli_contract`, `incompatible_daemon_version`, and `maxLingerVersion` ceilings display their own accurate explanation without telling a `0.2.2` user to "update Linger to `0.2.2`").

### `UPG-UI-01` — Single-row update banner, `observed_at`-settled Details check, and stage-aware `failed` retry

1. With an available update (`0.1.0.dev115 → 0.1.0.dev116`):
   - Confirm `<section aria-label="Local models engine update" data-kit-update-banner="available">` renders the compact single-row layout (heading **New update available**, download size, truncated first release-note summary, **Update**, **Dismiss** — without exposing raw build strings, engine hashes, or a **Details** disclosure button).
2. Open Computer **Details** (`"{Computer Name} details"`):
   - Confirm `<section data-kit-details-section>` initially offers only **Check for updates** (no version, origin badge, rollback control, or **Update** before checking).
   - Click **Check for updates** and verify it stays **Checking…** until a snapshot with a newer `observed_at` arrives, then offers **Update** (if `available`) or renders the status line (**Up to date** or structured `incompatible_reason` summary).
   - Confirm zero manual download-source controls exist (`[data-download-source-split]` count `0`).
3. On `state: "failed"`: confirm **Details** displays localized failure feedback (`kitFailureBodyCopy`) and hides it while re-checking, while the `data-kit-update-banner="failed"` banner renders localized failure copy and a **Retry** button that dispatches `action: "check"` for check failures and `action: "apply"` for download/apply failures (`failedRetryActionFor`).
4. On protocol downgrade (older Agent Service omitting `local_models_kit_current_engines` from `runner.welcome`), confirm Daemon omits `current_engines` without disconnecting.

### `UPG-UI-02` — `last_applied_at` full lifecycle (`Bundled` → `Apply` → restart → rollback → `Check`)

1. Fresh `Bundled` (`0.1.0.dev115`): verify `GET .../kit-update` and CLI `--status --json` report `current_origin: "bundled"` with empty `last_applied_at`.
2. Click **Update** (or run `--apply`) to hot-swap to `0.1.0.dev116` → assert `current_origin: "active"` and `status.last_applied_at` matches `active.json`'s `updatedAt` exactly.
3. **Restart the Go Computer Daemon** → assert `GET .../kit-update` and CLI `--status --json` retain `current_origin: "active"` and hydrate `status.last_applied_at` from `active.json`'s `updatedAt`.
4. If rolling back from `v2` active to `v1` active via API/CLI, assert `active.json`'s `updatedAt` and `status.last_applied_at` restore `v1`'s original `previous.UpdatedAt`.
5. Roll back via `POST .../kit-update/actions` (`{"action":"rollback"}`) or CLI (`--rollback`) back to `Bundled` (`0.1.0.dev115`), then run a check → assert `current_origin: "bundled"` and `last_applied_at` is empty (no stale ghost timestamp on `Bundled`).

### `UPG-BYOK-01` — PR `#1225` BYOK / Subscription deferred kit install & manual Shell overwrite sync

1. Complete first-run **BYOK** or **Subscription** setup (`SETUP-09` in [First-Run Local Model Setup](first-run-local-model-setup.md)) in a fresh sandbox and verify Ready is reached without blocking on downloading the `localmodels` kit.
2. Observe Desktop main logs emitting `local_server.background_tool_ready` once background kit hydration completes, and confirm **Settings › Models** and Voice become usable automatically without manual restart.
3. Perform a manual Shell overwrite upgrade on a BYOK install that previously held an `active.json` and confirm background hydration reconciles `active.json` / `bundled.json` cleanly (retiring superseded or incompatible `active.json`).

## Suite A: Independent `localmodels` kit update, hot-swap, rollback, and security

**Setup:** An isolated real Linger stack (PostgreSQL, TeamHub, Node Services, production Web, and Go Computer Daemon with a local model loaded and answering in a Room), an owner account plus a second non-owner Tenant member account, and a signed newer `localmodels` release reachable over HTTPS (e.g. `0.1.0.dev116` vs bundled `0.1.0.dev115`). Do not touch `~/.linger`, `~/.simplexai`, or public release pointers.

### A1 — Update discovery, single-row banner, Details check, and delegated CLI

1. Open **Settings › Models** as the owner and click **Details** to open `"{Computer Name} details"`. Confirm `<section data-kit-details-section>` offers only **Check for updates** (no version, origin badge, rollback control, or **Update** before a check) and confirm `[data-download-source-split]` is absent.
2. Trigger a check (UI **Check for updates**, which stays **Checking…** until the Daemon reports a newer `observed_at` snapshot and then offers **Update**, `POST .../kit-update/actions` `{"action":"check"}`, or `linger-computer-daemon localmodels update --check --json`). Confirm zero kit tarball download occurs during check and `<section aria-label="Local models engine update" data-kit-update-banner="available">` appears in single-row layout (title **New update available**, download size, truncated first summary note, **Update**, **Dismiss** — without raw build strings or a **Details** disclosure button).
3. Run `linger-computer-daemon localmodels update --status --json` against the running Daemon's `--config` and confirm `delegated: true`, `state: "available"`, and matching target version (`available_version`).

### A2 — Zero-restart hot-swap while a model is loaded and answering

1. Record the running Go Computer Daemon PID and the active inference engine (`llama-server` / `polystrata`) PID before updating.
2. Click **Update** on the kit update banner (or run `--apply`). Observe monotonic state transitions (`available` → `downloading` → `verifying` → `activating` → `up_to_date`) via `data-kit-update-banner` and `GET .../kit-update`.
3. Immediately after reaching `up_to_date`, verify:
   - The Go Computer Daemon PID and loaded `llama-server` PID are **unchanged** (zero restart, zero model reload interruption).
   - `<home>/tools/localmodels/active.json` exists with mode `0600` (POSIX) / owner+SYSTEM ACL (Windows), `bundled.json` records the original bundled kit, and `computer/config.json` updates `local_models.python` and `local_models.module_directory` to the newly verified kit SHA-256 directory.
   - `GET .../kit-update` reports `current_origin: "active"`, the new `current_version`, and `last_applied_at` matching `active.json`'s `updatedAt`; **Details** offers **Check for updates** again and no rollback control, and a fresh check reports **Up to date**.
   - Sending a new Room prompt to the Agent on the loaded local model succeeds immediately on the still-running engine.
   - Inspect `computer-daemon.log` for `localmodels.kit_migrate` outcomes (record any `kit_migrate.failed` warning honestly as a defect rather than ignoring it).

### A3 — Restart persistence, API/CLI rollback, `last_applied_at` clearing, `rejected.json`, and `--force-retry`

1. Restart only the Go Computer Daemon (`active` kit must persist across restart: `current_origin: "active"`, updated version retained, and `last_applied_at` hydrated from `active.json`'s `updatedAt`).
2. Roll back through the API (`POST .../kit-update/actions` `{"action":"rollback"}`) or CLI (`linger-computer-daemon localmodels update --rollback`); Web offers no rollback control.
3. Verify:
   - The active kit reverts to `origin: "bundled"`, `active.json` is deleted, `rejected.json` records `<version>:<sha256>:manual_rollback`, the banner enters `data-kit-update-banner="rolled_back"`, `last_applied_at` clears in `GET .../kit-update`, and the loaded local model stays `loaded`.
   - A subsequent normal `--check` returns `state: "up_to_date"` (suppressed by `rejected.json`) without re-offering the rejected build and with `last_applied_at` still empty (`UPG-UI-02`).
   - Running `--apply --force-retry` (or `POST .../kit-update/actions` with `force_retry: true`) clears the suppression and re-activates the signed kit cleanly.

### A4 — Security, incompatibility, non-owner auth, corruption, and Shell retirement

1. **Non-owner boundary:** As a non-owner Tenant member, verify `GET .../kit-update` returns `200` with `viewer_is_owner: false` and no raw error detail, the kit update banner is hidden in Web UI, `POST .../kit-update/actions` returns `403 LOCAL_MODELS_KIT_ACTION_FORBIDDEN`, and `POST .../local-models/{modelId}/actions` with `upgrade_engine` returns `403 LOCAL_MODEL_ACTION_FORBIDDEN`.
2. **Feed URL & signature guards:** Confirm `--feed-url http://127.0.0.1:8080/manifest.json` exits `2`, `--feed-url https://127.0.0.1:8443/manifest.json` fails closed (`invalid_feed_url`, exit `1`), and a tampered `active.json` (1-byte flip in signature or digest) fails closed to `bundled` on resolution without executing the tampered kit.
3. **Incompatible host versions & reason-specific UI (`UPG-COMPAT-01`):** Verify `minDaemonVersion <= DaemonVersion` vs `> DaemonVersion` (e.g. `"0.78.0"` vs `"0.79.0"` on a `0.78.0` build), missing/`"dev"` host version fail-closed behavior, `LINGER_APP_VERSION` below `minLingerVersion` (`state: "incompatible"`, `incompatible_linger_version`, `--apply` exits `1`), and distinct UI copy across `incompatible_reason` variants.
4. **Shell upgrade retirement (`UPG-SHELL-02`, `UPG-SHELL-03`, `UPG-SHELL-04`):** Exercise both `new_bundled > active` and `new_bundled == active` (confirming `active.json` is deleted, `origin: "bundled"`, and `bundled.json` refreshes to `new_bundled`), plus `active > new_bundled` compatible retention (refreshing `bundled.json`) and incompatible retirement.

## Suite B: In-place inference engine upgrade, busy handling, rollback, and prune

**Setup:** Continue from Suite A with the updated kit active (providing a newer engine build such as `llama.cpp b12977` while a downloaded/loaded model currently runs on an older build such as `b11370`), on a GPU/unified pool with enough free memory for the target engine build. Record the exact model weight file paths, inodes, sizes, and `mtime` before upgrading, plus the running engine's port and API key hash.

### B1 — Drift detection and Web UI affordances

1. Run `localmodels library upgrade-check --json` and `GET .../local-models`: confirm `engine_update.available: true`, `upgradeable: true`, `reuses_weights: true`, current vs target engine versions (`b11370` → `b12977`), and accurate `download_bytes`.
2. In **Settings › Models**, confirm the collapsed model row shows `<span data-engine-upgrade-dot="true">` and expanding the row renders `[data-engine-upgrade-available="true"]` with **Engine update**, version delta (`b11370 → b12977`), `"Model weights are preserved (no re-download)."`, and CTA **Upgrade to `<version>`** (when `download_bytes > 0`, showing download size) or **Restart to update** (when `download_bytes === 0`, engine already cached).

### B2 — Active-inference busy modal, `defer_until_idle`, cancel, auto-resume, and zero weight re-download

1. Start a long Room generation on the loaded model, then click **Upgrade to `<version>`** / **Restart to update** while the Run is active.
2. Confirm `UpgradeEngineDialog` opens (`"{Model} is answering a reply"`) listing the active Agent and offering **Stop active tasks & upgrade now** (`force_terminate: true`) and **Upgrade after current reply** (`defer_until_idle: true`).
3. Choose **Upgrade after current reply** → confirm `[data-engine-upgrade-state="waiting_for_idle"]` appears with **Cancel**. Click **Cancel** before the reply finishes and confirm `waiting_for_idle` clears cleanly while the active Run completes undisturbed.
4. Start a second Run and choose **Upgrade after current reply** again without canceling. Confirm:
   - The active Run finishes undisturbed first.
   - Immediately on idle, the upgrade advances automatically through `[data-engine-upgrade-state="staging"]` (downloading/extracting the engine if uncached) and `[data-engine-upgrade-state="restarting"]`, then reaches `loaded` on the new engine version (`llama.cpp b12977 · CUDA` / `Metal`).
   - Model weight files keep identical paths, inodes, byte sizes, and modification timestamps (zero weight re-download).
   - Engine loopback port and API key hash remain unchanged.
   - A fresh Room prompt after the upgrade delivers a real reply on the new engine build (record measured `tokens_per_second` before/after).

### B3 & B4 — `force_terminate`, `engine override`, and Phase 3 auto-rollback

1. Use `localmodels engine override set llama.cpp --version b99999 --archive <bad-stub.tar.gz>` (which writes `<home>/runtime/localmodels/engine-overrides.json` with mode `0600`) to register a broken engine build that exits non-zero during Phase 3 startup health verification. Confirm `engine_update` surfaces `b99999`.
2. Start an active Room Run on the loaded model, click **Upgrade**, and in `UpgradeEngineDialog` choose **Stop active tasks & upgrade now** (`force_terminate: true`).
3. Verify:
   - The active Run terminates immediately and the upgrade proceeds to stage `b99999`.
   - When `b99999` fails Phase 3 health verification (or on real VRAM OOM on a tighter GPU), `localmodels` automatically rolls back to the previous healthy engine (`b12977`), leaving the model `loaded` and answering.
   - Web UI renders `[data-engine-upgrade-state="rolled_back"]` (e.g. `"Couldn't start b99999; reverted to b12977. The model started but didn't answer."` with **Retry**).
   - A fresh Room prompt succeeds on the restored engine without reloading weights.
   - Run `localmodels engine override clear llama.cpp` and verify override cleanup.

### B5 — Old engine cache pruning (`library prune`)

1. Run `localmodels library prune --dry-run --json` after completing an engine upgrade (optionally seeding a sentinel `.rollback` marker and an unreferenced dummy directory to confirm retention rules).
2. Verify `reclaimed_bytes > 0`, obsolete engine versions and archives (e.g. `b11370` and failed `b99999` stub) appear in `deleted`, while the active engine (`b12977`), its archives, any `.rollback` marker, and frontends actively referenced in state remain in `kept`. Run without `--dry-run` only when reclaiming scratch space after capturing evidence.

## Evidence

Retain per suite and `UPG-*` case in the run's evidence directory:

- Redacted `GET .../kit-update`, `GET .../local-models`, and `linger-computer-daemon localmodels update --status --json` responses before/after every transition.
- Daemon PID and inference engine PID before/after kit hot-swap (Suite A2 / `UPG-SHELL-01`).
- Model weight inode/size/mtime table, loopback port, API key hash (never raw key), and `tokens_per_second` before/after engine upgrade (Suite B2).
- File mode/ACL listings and redacted summaries for `active.json`, `bundled.json`, `rejected.json`, `engine-overrides.json`, and `config.json`.
- Screenshots of: Computer **Details** before and after checking (`Check for updates` → `Update` / `Up to date` / structured `incompatible_reason` / localized `failed` feedback), single-row `available` banner, `incompatible` reason-specific banners, `downloading`/`rolled_back`/`failed` banners, engine upgrade available strip (download size vs cached `Restart to update`), `UpgradeEngineDialog` busy modal, `waiting_for_idle`/`staging`/`restarting` strips, `rolled_back` recovery strip, and post-upgrade Room replies.
- Redacted `computer-daemon.log` excerpts covering `localmodels.kit_*`, `localmodels.active_kit_*`, and `localmodels.engine_upgrade_*` events (confirming zero leaked tokens or unredacted secrets).
