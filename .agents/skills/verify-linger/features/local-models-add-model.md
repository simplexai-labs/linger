# Add Model (Hugging Face, ModelScope & Local GGUF Import)

Verify Linger's unified **Add model** workflow under **Settings › Models** (`Local model` tab): online Hugging Face and ModelScope search, direct URL/shorthand zero-download probing, raw non-GGUF rescue, hardware fit guardrails, gated/private token unlocking, custom model downloads, **From this computer** zero-copy local GGUF discovery and import, saved scan roots, Desktop native file/folder pickers, external file **Relink…**, Standby-First restart semantics, and non-owner / token redaction boundaries across `Web`, `Linux x64`, `macOS arm64`, and `Windows x64`.

Every test case below carries a permanent Case ID (`ADD-HUB-01..07`, `ADD-LOCAL-01..06`, `ADD-SEC-01..02`) registered in `scripts/verify-models-setup-live.mjs` (`--cases add-model`).

Use the [shared execution and evidence rules](README.md).
Curated catalog management, Self-hosted servers, BYOK, download interruption/resume, and quit/sleep recovery live in [Local Models and BYOK](local-models-and-byok.md).
Cold-start onboarding (`SETUP-01`..`SETUP-12`) lives in [First-Run Local Model Setup](first-run-local-model-setup.md).
Independent `localmodels` kit hot-swaps and in-place engine upgrades live in [Decoupled Local Models Kit & In-Place Engine Upgrades](local-models-decoupled-upgrade.md).

Authoritative references:

- [Local Models contract](../../../../contracts/openapi/components/local-models.yaml)
- [Local Models Import contract](../../../../contracts/openapi/components/local-models-import.yaml)
- [Web Add model, local import & relink UI](../../../../apps/web/src/features/local-models/)
- [TeamHub local models & import handlers](../../../../apps/teamhub/internal/app/handlers_local_models.go) and [handlers_local_models_import.go](../../../../apps/teamhub/internal/app/handlers_local_models_import.go)
- [Agent Service runner gateway](../../../../apps/node-services/src/agent/runner-gateway/runner-local-models.ts) and [runner-local-models-import.ts](../../../../apps/node-services/src/agent/runner-gateway/runner-local-models-import.ts)
- [Go Daemon hub search, custom probe & local import](../../../../apps/computer/local-daemon/internal/localmodels/)
- [Desktop native pickers](../../../../apps/desktop/src/main/local-models-storage.ts)

## Architecture, capability gating, and security invariants

1. **Unified two-tab modal (`add-model-modal.tsx`, `React.lazy`-loaded):**
   - Triggered from `[data-add-model-trigger]` (`+ Add model` in the `My Models` header, or primary `Add model` in the `"No models yet"` empty state). Hidden when offline, read-only (non-owner), or blocked by a host blocker (`canAddModel = !offline && !readOnly && !blocker`).
   - `SegmentedTabs` (`role="tablist" aria-label="Add model source"`) exposes **`Download`** and **`From this computer`**. The tab switcher hides automatically when `view.local_import_supported` is false (or viewer is not owner) or while inside a `Download` probe detail or gated-token view.
2. **Dynamic positive-acknowledgement capability gating (no static semver floor constants):**
   - Agent Service advertises `"local_models_custom"` and `"local_models_import"` in `runner.welcome.service_features` for Computers `>= 0.52.0`.
   - **Custom hub models:** Daemon sets `snapshot.custom_models_supported: true` when welcomed with `local_models_custom`. Agent Service gates `search`, `probe`, and `custom_download` on `snapshot.custom_models_supported === true`, returning `409 LOCAL_MODELS_CUSTOM_UNSUPPORTED` otherwise.
   - **Local GGUF import:** Daemon sets `snapshot.local_import_supported` from `tool.SupportsLocalImport()` (presence of `library_local_cli.py` inside the active verified `localmodels` kit). Agent Service returns `409 LOCAL_IMPORT_UNSUPPORTED` whenever `local_import_supported` is absent or `false`.
3. **Public HTTP endpoints & timeouts:**
   - Custom hub: `POST .../local-models/custom/search` (`200`, 45 s RPC), `POST .../local-models/custom/probe` (`200` even for gated 401/403 repos so browser sessions never confuse hub auth with session expiry, 45 s RPC), `POST .../local-models/custom/download` (`202`, 30 s ack).
   - Local import: `POST .../local-models/local-import/discover` (`200`, 30 s RPC), `POST .../local-models/local-import/import` (`200`, 45 s RPC), `POST .../local-models/local-import/relink` (`200`, 45 s RPC), `POST .../local-models/local-import/roots` (`200`, 15 s RPC).
4. **In-process Go search, stdin-only tokens & redaction:**
   - `SearchCustomHub` (`hub_search.go`) queries Hugging Face (with CN `hf-mirror.com` fallback) and ModelScope concurrently in-process in Go (6 s per-hub timeout, 1 MiB body limit, max 5 redirects, strips `Authorization` on cross-origin redirect, rejects plain HTTP).
   - Hub access tokens stay strictly in memory scoped to `{ hub, target }`, clear on target change/back/close/unmount, pass to the Python kit exclusively over `--config-stdin` (buffer zeroed via `defer clear(stdin)`), are never persisted, and are scrubbed from logs/errors (`hf_[A-Za-z0-9]{16,}`, `ms_[A-Za-z0-9]{16,}`, `ms-<uuid>`, `ms-[A-Za-z0-9]{20,}` with digit check so benign strings like `ms-playwright-mcp-browser-cache` remain intact).
5. **Zero-copy local import & Standby-First restart invariants:**
   - Imported models carry `local_import.reference_mode === "external_readonly"` and `"Files stay where they are. Linger never copies or deletes them."`
   - Both custom hub models (`origin: "custom"`, `custom.standby_on_restart`) and locally imported models (`local_import.standby_on_restart`) are excluded from `resume-models.json` on quit/stop and skipped by `StartStartupRestore` so they do not auto-reload on Desktop restart.
   - Non-owners receive `403 LOCAL_MODEL_ACTION_FORBIDDEN` on all 7 endpoints, and `GET .../local-models` strips `local_import.primary_path`, `local_import.mmproj_path`, `storage`, and `host.models_dir*` while forcing `local_import_supported: false`.

## Add model master test matrix (permanent Case IDs)

| Case ID        | Group        | Scenario                                                                                                                                      | Web      | Linux x64 | macOS arm64 | Windows x64 | Primary automation / helper                                                      |
| -------------- | ------------ | --------------------------------------------------------------------------------------------------------------------------------------------- | -------- | --------- | ----------- | ----------- | -------------------------------------------------------------------------------- |
| `ADD-HUB-01`   | Online Hub   | `+ Add model` entry, tab visibility, empty `"Popular from community"` & keyword search (`POST .../custom/search`, Go HF/ModelScope + warning) | Required | Required  | Required    | Required    | `add-model-modal.test.tsx`, `hub_search_test.go`, `verify-models-setup-live.mjs` |
| `ADD-HUB-02`   | Online Hub   | Direct HF/ModelScope URL & `<owner>/<repo>` shorthand parsing, zero-download `probe`, `ProbeGuardrailCard`, auto-download on `"good"` row     | Required | Required  | Required    | Required    | `add-model-modal.test.tsx`, `custom-model-fit.test.ts`, `custom_test.go`         |
| `ADD-HUB-03`   | Online Hub   | Raw non-GGUF repo rescue (`raw_safetensors` / `no_runnable_files` / `mlx_unsupported` -> `"Looking for a ready-to-run version…"` -> rescued)  | Required | Required  | Required    | Required    | `add-model-modal.test.tsx`, `custom-model-fit.test.ts`                           |
| `ADD-HUB-04`   | Online Hub   | Quant/size listbox (`role="listbox"`), `selectBestQuantVariant`, `tight` (`Download anyway`), `blocked` (`Too large`/`Not enough disk`), disk | Required | Required  | Required    | Required    | `add-model-modal.test.tsx`, `custom-model-fit.test.ts`                           |
| `ADD-HUB-05`   | Online Hub   | Gated & private HF/ModelScope repo unlocking (HTTP `200` `outcome: "gated"`, `access_reason`, ModelScope hub resolution, memory-only token)   | Partial  | Required  | Required    | Required    | `add-model-modal.test.tsx`, `custom_test.go`, `sanitize_test.go`                 |
| `ADD-HUB-06`   | Online Hub   | Custom download (`202`), `My Models` placement, multi-shard progress (`shard_index`/`shard_count`), `Cancel`, `Discard download`, `Retry`     | Partial  | Required  | Required    | Required    | `add-model-modal.test.tsx`, `local-models-page.test.tsx`                         |
| `ADD-HUB-07`   | Online Hub   | Custom model load (`force: true` on `accepted_risk`), Room chat + `· Custom` picker cue, Standby-First quit/reopen & `Remove from computer`   | Partial  | Required  | Required    | Required    | `direct-agent-model-switch.test.tsx`, `local_models_test.go`                     |
| `ADD-LOCAL-01` | Local Import | `From this computer` auto-discovery (`POST .../local-import/discover`), Tier 1 caches + saved roots, `Rescan` & unimportable reason handling  | Partial  | Required  | Required    | Required    | `local-import.test.tsx`, `local_import_test.go`                                  |
| `ADD-LOCAL-02` | Local Import | Zero-copy import (`POST .../local-import/import`), multi-shard & companion `mmproj`, `Add`->`Added`->`Done`, copyable `[data-external-path]`  | Partial  | Required  | Required    | Required    | `local-import.test.tsx`, `local_import_test.go`                                  |
| `ADD-LOCAL-03` | Local Import | Saved scan roots (`POST .../local-import/roots` `list`/`add`/`remove`, removable pills) & Desktop-only `Choose file…` / `Choose folder…` IPC  | Partial  | Required  | Required    | Required    | `local-import.test.tsx`, `local-models-storage.test.ts`, `desktop-ipc.test.ts`   |
| `ADD-LOCAL-04` | Local Import | Missing external file (`MODEL_FILES_MISSING` / `"File missing"`) & `Relink…` (`relink-local-model-dialog.tsx`, projector auto-clear / remove) | Partial  | Required  | Required    | Required    | `local-import.test.tsx`, `local_import_test.go`                                  |
| `ADD-LOCAL-05` | Local Import | Zero-copy `Remove from Linger` (original external `.gguf` untouched on disk) & Standby-First exclusion from `resume-models.json`              | Partial  | Required  | Required    | Required    | `local-import.test.tsx`, `local_models_import_test.go`                           |
| `ADD-LOCAL-06` | Local Import | Imported GGUF load, real Room inference (`local_import.reference_mode: "external_readonly"`), and `· Custom` cue in Agent pickers             | Partial  | Required  | Required    | Required    | `local_model_run_test.go`, `direct-agent-model-switch.test.tsx`                  |
| `ADD-SEC-01`   | Security/API | Isolated real-TeamHub API validation & envelopes (`400 INVALID_REQUEST`, `404 LOCAL_COMPUTER_NOT_FOUND`, `409` capability, `422` path/format) | Required | Required  | Required    | Required    | `VERIFY_MODELS_SETUP=1 verify.sh`, `handlers_local_models*_test.go`              |
| `ADD-SEC-02`   | Security/API | Non-owner `403 LOCAL_MODEL_ACTION_FORBIDDEN`, path/storage redaction, `local_import_supported: false` & hub token log/error scrubbing         | Required | Required  | Required    | Required    | `handlers_local_models*_test.go`, `sanitize_test.go`, `localmodels-failure.test` |

## Detailed test cases

### Online Hugging Face & ModelScope (`ADD-HUB-01` .. `ADD-HUB-07`)

#### `ADD-HUB-01` — Modal entry, tab visibility, popular & keyword search

- **Selectors / APIs:** `[data-add-model-trigger]`, native `<dialog open>` titled `"Add model"`, `role="tablist" aria-label="Add model source"` (`Download`, `From this computer`), `input[aria-label="Search models or paste a model link"]`, `button[aria-label="Clear search"]`, `[data-add-model-results]`, `POST .../local-models/custom/search`.
- **Procedure:** Click `+ Add model` (or `Add model` in empty `My Models`). Confirm empty input loads `"Popular from community"`. Type a keyword query (e.g., `Qwen3 0.6B GGUF`) and verify 260 ms debounced search returns `"Results"` filtered to `compatible && !incompatibility_code` and sorted by downloads with reputable-quantizer tie-break. Click `Clear search` and verify reset. Verify tab switcher hides if `local_import_supported` is false.
- **Expected:** Go in-process search completes within bounded 6 s per-hub timeout, falls back to `hf-mirror.com` when applicable, and surfaces partial-outage warnings without failing the entire list when one hub is unreachable.

#### `ADD-HUB-02` — Direct URL/shorthand parsing, zero-download probe & auto-download

- **Selectors / APIs:** `POST .../local-models/custom/probe`, `[data-probe-verdict="good|tight|blocked"]`, row button `aria-label="Download {displayName}"`.
- **Procedure:**
  1. Paste a full Hugging Face URL (`https://huggingface.co/<owner>/<repo>[/blob/<rev>/<file>.gguf]`) or ModelScope URL (`https://modelscope.cn/models/<owner>/<repo>[/file/view/<rev>/<file>.gguf]`) -> confirm auto-probe runs with zero weight download and renders `ProbeGuardrailCard`.
  2. Type shorthand `<owner>/<repo>` -> confirm it stays in search mode until submitted with Enter (IME composition guarded), then probes.
  3. Click `Download` on a search result whose best quant fits comfortably (`good`) -> confirm probe runs with `autoDownloadIfGood` and starts downloading immediately while closing the modal.
- **Expected:** Direct URL/shorthand probes always show `ProbeGuardrailCard` before downloading; search-row `Download` starts directly only when the best quant verdict is `"good"`.

#### `ADD-HUB-03` — Raw non-GGUF repo rescue

- **Selectors / APIs:** `[data-probe-verdict][data-rescued="true"]`, status copy `"Looking for a ready-to-run version…"` and `"GGUF build for {original}"`.
- **Procedure:** Paste a raw non-GGUF repository URL whose probe returns `incompatible` (`raw_safetensors`, `no_runnable_files`, `mlx_unsupported`, or zero quant variants).
- **Expected:** Modal automatically searches for an exact normalized model-stem GGUF candidate, probes it, and renders `ProbeGuardrailCard` with `data-rescued="true"` attributing `"GGUF build for {original}"` (or an actionable incompatible error when no compatible GGUF match exists).

#### `ADD-HUB-04` — Quant selection & fit guardrails

- **Selectors / APIs:** Expandable `Size` picker (`role="listbox"` / `role="option"` sorted smallest first with `Recommended`, `May be slow`, `Too large`, `Not enough disk`), primary CTA (`Download` / `Download anyway` / disabled `Too large` / `Not enough disk` / `Not supported`).
- **Procedure:** On `ProbeGuardrailCard`, confirm default selection honors matched URL filename -> `selected_quant_id` -> Kit `recommended_variant_id` (when comfortable + disk ok) -> largest comfortable quantized build (deprioritizing F16/BF16/F32) -> largest tight -> smallest. Expand `Size` and pick a `tight` quant -> confirm subtle `Download anyway` (`force_memory: true`, `accepted_risk: true`). Pick an `exceeds` or disk-short quant -> confirm button disables with `Too large` or `Not enough disk`. Confirm first custom download accounts for `host.engine_download_bytes`.
- **Expected:** Guardrails prevent starting blocked weights while allowing explicit opt-in on `tight` builds.

#### `ADD-HUB-05` — Gated & private HF / ModelScope repo unlocking

- **Selectors / APIs:** `[data-probe-gated][data-probe-access-reason="gated|not_found_or_private"]`, `input[aria-label="Access token"]`, `Show token` / `Hide token`, `Continue`, opt-in `Enter access token`.
- **Procedure:**
  1. Probe a gated Hugging Face repo and a gated ModelScope repo (including shorthand `owner/repo` on ModelScope) -> verify HTTP `200` with `outcome: "gated"` (never 401/403) and hub resolved from `response.repo?.hub ?? response.hub`.
  2. For `access_reason: "gated"`, confirm the token input renders immediately; for `access_reason: "not_found_or_private"`, confirm `"Repository not found or private"` shows `"Enter access token"` before revealing the token form.
  3. Submit an invalid token -> verify hub rejection error without logging the token; submit a valid read-only token -> confirm probe succeeds and download starts. Navigate back or close the modal and confirm the token is cleared from memory.
- **Expected:** Token is never written to disk, `byok.json`, TeamHub, or logs, and passes to the Python kit exclusively over `--config-stdin`.

#### `ADD-HUB-06` — Custom download lifecycle, multi-shard progress, cancel & retry

- **Selectors / APIs:** `POST .../local-models/custom/download` (`202`), `My Models` section, `[data-status-line]`, `Cancel`, `Retry`, expanded `Discard download`.
- **Procedure:** Start a custom download -> confirm modal closes and row appears directly in `My Models` (never in `Model Market`). Observe live progress (including `shard_index`/`shard_count` for sharded GGUFs and `engine_done_bytes`/`engine_total_bytes` when staging an engine). Test `Cancel` + `Discard download` on one download, and verify `Retry` on a failed download (confirming `HUB_AUTH_REQUIRED`/`HUB_FORBIDDEN` failures reopen `Add model` prefilled with `custom.url || custom.repo_id` so the owner can re-enter a transient token).
- **Expected:** Clean download progression to `idle`, clean cancel/discard, and auth-failure retry handoff back into `Add model`.

#### `ADD-HUB-07` — Custom model load, Room chat, Standby-First & removal

- **Procedure:** Start a downloaded custom model (verifying `force: true` when `accepted_risk` is set, and `MakeRoomDialog` `Start anyway` when tight). Verify `DirectAgentModelSwitch` and `RuntimeSettingRows` append the quiet `· Custom` cue. Send a Room prompt and verify persisted reply on reload. Quit and reopen Desktop -> confirm custom model is **absent from `resume-models.json`** and stays `idle` (Standby-First). Expand row and click `Remove from computer` -> confirm weights deleted and row removed.
- **Expected:** Full custom inference lifecycle with Standby-First restart safety and complete cleanup on removal.

### Zero-Copy Local GGUF Import (`ADD-LOCAL-01` .. `ADD-LOCAL-06`)

#### `ADD-LOCAL-01` — Auto-discovery, Tier 1 caches, saved roots & unimportable reasons

- **Selectors / APIs:** `From this computer` tab, `[data-import-local-modal]`, `[data-import-candidate="<id>"]`, `button[aria-label="Rescan"]`, `POST .../local-import/discover`.
- **Procedure:** Open `Add model` -> `From this computer`. Confirm auto-discovery runs (`mode: "auto", include_tier1: true, include_saved_roots: true`) and lists candidates from Ollama, LM Studio, HF/ModelScope caches, and saved folders. Click `Rescan` to refresh. Verify unimportable files render clear reasons (`incomplete_shards` -> `"Missing {missing} of {total} files"`, `extensionless_split_unsupported`, `lora_adapter`, `mmproj_only`, `invalid_gguf`, `cloud_placeholder`, `permission_denied`) with no `Add` button.
- **Expected:** Valid GGUFs show `Source · Size` + `Add`; invalid/incomplete/adapter/projector-only files are blocked cleanly with truthful labels.

#### `ADD-LOCAL-02` — Zero-copy import, multi-shard & `mmproj`, copyable path

- **Selectors / APIs:** `POST .../local-import/import`, candidate `Add` -> `Added` pill, footer `Done`, footer notice `"Files stay where they are. Linger never copies or deletes them."`, expanded `[data-external-path-row]` (`Local file` and optional `Vision projector`).
- **Procedure:** Click `Add` on a discovered single or multi-shard GGUF (with companion `mmproj` when testing vision). Verify button flips to `Added` and `Done` appears. Close modal and inspect the new `Local · {source} · {size}` row in `My Models`. Expand the row and verify copyable `Local file` (and `Vision projector`) path matches the external path on disk with `local_import.reference_mode === "external_readonly"`. Confirm original file inode, mtime, and directory were not copied or modified.
- **Expected:** Zero-copy registration completes cleanly without duplicating gigabytes of weights.

#### `ADD-LOCAL-03` — Saved scan roots & Desktop native file/folder pickers

- **Selectors / APIs:** `POST .../local-import/roots` (`op: "list" | "add" | "remove"`), removable pill `button[aria-label="Remove saved folder {path}"]`; Desktop-only buttons `Choose file…` (`local-models-storage.pick-model-file`) and `Choose folder…` (`local-models-storage.pick-directory`).
- **Procedure:**
  1. On **Desktop** (with GUI display): click `Choose folder…` and pick a temp directory holding a `.gguf` -> confirm saved root pill appears and rescan discovers the model. Click `Choose file…` on a `.gguf` -> confirm immediate import with `sourceTool: "manual"`. Remove the saved root via `Remove saved folder {path}` and confirm `roots` `op: "remove"`.
  2. On **standalone browser Web UI**: confirm `Choose file…` and `Choose folder…` are omitted while `Rescan`, discovered candidates, and saved root removal remain functional.
  3. Confirm Desktop `sanitizePickedPath` rejects UNC/network/device paths and control bytes, and headless Linux returns `NOT_AVAILABLE`.
- **Expected:** Saved roots persist across modal reopen and Desktop native pickers respect platform safety guards.

#### `ADD-LOCAL-04` — Missing external file & `Relink…`

- **Selectors / APIs:** Row status `"File missing"` (`local_import.missing === true` or `MODEL_FILES_MISSING`), action `Relink…`, native `<dialog open>` titled `"Relink {name}"`, `form[data-relink-dialog]`, inputs `"New GGUF file path"` & `"Vision projector path (optional)"`, checkbox `"Remove vision projector (mmproj)"`, submit `"Relink model"`, `POST .../local-import/relink`.
- **Procedure:** Move or rename an imported `.gguf` on disk, then refresh Settings › Models. Verify row shows `"File missing"` and primary action `Relink…`. Open `Relink…`, enter or pick the moved primary path: confirm changing the primary path auto-clears the stale projector input so the Kit auto-rediscovers a sibling `mmproj` rather than stripping vision support. Submit `Relink model` -> confirm state returns to `idle` while preserving `model_id` and existing Agent bindings. Separately test `"Remove vision projector (mmproj)"` (`clear_mmproj: true`).
- **Expected:** Seamless relink with preserved `model_id` and Agent assignments.

#### `ADD-LOCAL-05` — Zero-copy `Remove from Linger` & Standby-First restart

- **Procedure:** Confirm an imported model is excluded from `resume-models.json` on Desktop Quit -> Reopen (Standby-First). Then expand the row, click `Remove from Linger` -> confirm dialog copy `"Removes this model from Linger. The original file on disk will not be deleted."` -> confirm removal. Verify the row disappears from `My Models` and the original external `.gguf` file on disk is completely intact (same inode and size).
- **Expected:** Zero data loss on external user files and no auto-reload on restart.

#### `ADD-LOCAL-06` — Imported model load & real Room inference

- **Procedure:** Start a locally imported GGUF (`idle` -> `Running`), verify `· Custom` cue in `DirectAgentModelSwitch` and `RuntimeSettingRows`, send a Room prompt with a unique marker, and verify persisted reply in a fresh browser context.
- **Expected:** Locally imported GGUF executes through Direct Pi identically to managed local models.

### Security, API Validation & Redaction (`ADD-SEC-01` .. `ADD-SEC-02`)

#### `ADD-SEC-01` — Real-TeamHub API validation & error envelopes

- **Automation:** `VERIFY_MODELS_SETUP=1 .agents/skills/verify-linger/scripts/verify.sh` (`models-setup.spec.ts`) plus TeamHub & Node Services tests.
- **Procedure:** Against real TeamHub + Postgres, send invalid and missing-Computer requests across all 7 Add model endpoints:
  - `custom/search`: `limit: 99` -> `400 INVALID_REQUEST`; valid payload on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `custom/probe`: empty `target` / `file_name: "../escape.gguf"` / `token` > 4096 chars -> `400 INVALID_REQUEST`; valid target on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `custom/download`: `files: ["../escape.gguf"]` or invalid `repo_id` -> `400 INVALID_REQUEST`; valid payload on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `local-import/discover`: `max_depth: 99` -> `400 INVALID_REQUEST`; valid payload on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `local-import/import`: missing `primary_path` -> `400 INVALID_REQUEST`; valid payload on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `local-import/relink`: missing `model_id`/`primary_path` -> `400 INVALID_REQUEST`; valid payload on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
  - `local-import/roots`: `op: "add"` without `path` or invalid `op` -> `400 INVALID_REQUEST`; valid `op: "list"` on missing Computer -> `404 LOCAL_COMPUTER_NOT_FOUND`.
- **Expected:** Exact structured error envelopes on every boundary; capability mismatch returns `409 LOCAL_MODELS_CUSTOM_UNSUPPORTED` / `409 LOCAL_IMPORT_UNSUPPORTED`; offline Computer returns `503 LOCAL_COMPUTER_OFFLINE`; Daemon path/format failures (`LOCAL_PATH_INVALID`, `LOCAL_PATH_FORBIDDEN`, `LOCAL_PATH_NOT_FOUND`, `DATALESS_CLOUD_FILE`, `NOT_A_GGUF_FILE`, `SHARDS_INCOMPLETE`) return `422`.

#### `ADD-SEC-02` — Non-owner boundary & hub token redaction

- **Procedure:** As a non-owner Tenant member, call any of the 7 endpoints against an owned Computer -> confirm `403 LOCAL_MODEL_ACTION_FORBIDDEN`, and confirm `GET .../local-models` returns `local_import_supported: false` with `local_import.{primary_path,mmproj_path}`, `storage`, and `host.models_dir*` stripped. Audit Daemon/TeamHub/Node logs after a gated probe with a canary `hf_...` and `ms-...` token to confirm full scrubbing while benign identifiers like `ms-playwright-mcp-browser-cache` stay unredacted.
- **Expected:** Zero cross-user path disclosure and zero leaked hub tokens.

## Automated checks to reuse

```bash
# Isolated real-TeamHub + Postgres Web API validation & Models baseline (covers ADD-SEC-01)
VERIFY_MODELS_SETUP=1 .agents/skills/verify-linger/scripts/verify.sh

# List Add model permanent cases from the live helper
node .agents/skills/verify-linger/scripts/verify-models-setup-live.mjs --mode list-cases --cases add-model --json
```

Focused unit and integration suites:

| Scope                                                  | Focused command                                                                                                                                                                                                                                                                                                                                           |
| ------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Web Add model, fit guardrails, local import & pickers  | `pnpm --filter @linger/web test src/features/local-models/add-model-modal.test.tsx src/features/local-models/custom-model-fit.test.ts src/features/local-models/local-import.test.tsx src/features/local-models/local-models-page.test.tsx src/features/local-models/local-model-row.test.tsx src/features/rooms/chat/direct-agent-model-switch.test.tsx` |
| Agent Service custom & local-import gateway/HTTP       | `pnpm --filter @linger/node-services exec vitest run --project agent tests/agent/executor/http/local-computer-models-http.test.ts tests/agent/runner-gateway/runner-gateway-local-models.test.ts tests/agent/runner-gateway/runner-gateway-local-models-import.test.ts`                                                                                   |
| TeamHub custom, local-import, relink & redaction       | `(cd apps/teamhub && go test -count=1 ./internal/app -run 'Test.*(LocalComputerModels\|LocalModels\|Custom\|LocalImport\|Relink\|ScanRoots\|ScrubComputerMessage)')`                                                                                                                                                                                      |
| Go Daemon hub search, custom probe, import & redaction | `(cd apps/computer/local-daemon && go test -count=1 ./internal/localmodels -run 'Test.*(Custom\|SearchCustomHub\|LocalImport\|Import\|Relink\|ScanRoots\|Standby)' && go test -count=1 ./internal/daemon -run 'Test.*(LocalModels\|LocalImport\|Custom)' && go test -count=1 ./internal/provider/redact ./internal/linger/transport)`                     |
| Desktop native pickers, IPC & failure redaction        | `pnpm --filter @linger/desktop exec vitest run src/main/local-models-storage.test.ts src/main/desktop-ipc.test.ts src/preload/index.test.ts && pnpm --filter @linger/local-installation exec vitest run src/localmodels-failure.test.ts`                                                                                                                  |
| Wire contract tests                                    | `pnpm --filter @linger/computer test tests/runner-wire-contract.test.ts`                                                                                                                                                                                                                                                                                  |

## Live prerequisites & `verified-unreachable` boundaries

- **`ADD-HUB-01..07`, `ADD-LOCAL-01..06`, `ADD-SEC-02` live UI execution** require an online enrolled Local Computer (`>= 0.83.0`) running a verified `localmodels` kit containing `library_local_cli.py` (`custom_models_supported: true`, `local_import_supported: true`). Without an enrolled online Computer, mark live execution branches `verified-unreachable` with this prerequisite and verify `ADD-SEC-01` via `VERIFY_MODELS_SETUP=1 verify.sh` plus the focused suites above.
- **Live online search, rescue & gated tokens (`ADD-HUB-01..05`)** additionally require outbound network reachability to Hugging Face / ModelScope and real read-only gated tokens for gated-repo unlocking.
- **Desktop native pickers (`ADD-LOCAL-03`)** additionally require a live Electron Desktop shell with a GUI display session (`DISPLAY`/`WAYLAND_DISPLAY` on Linux, macOS/Windows desktop).
- **Real load/inference & external file relink (`ADD-HUB-07`, `ADD-LOCAL-02/04/05/06`)** additionally require a supported GPU/unified memory host and real `.gguf` (+ optional multi-shard / `mmproj`) test weights.
