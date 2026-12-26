# Skydive (Desktop Thin-Host & Host Linkage Test Map)

Verify Linger Desktop's Skydive thin-host integration: subprocess supervision, bundle integrity, host model and voice linkage (`Settings › Models` / `Settings › Voice` ↔ `Settings › Skydive`), preferences and hotkey hot-updates, live floating capsule main flow, OS permissions (`macOS` 3-TCC vs `Windows` zero-TCC native runtime vs `Linux`/`Web` guards), crash/sleep/quit recovery, V2 `BundleStore` hot-swap & rollback, upgrade regression prevention, and credential secrecy.

Every test case below carries a permanent, stable Case ID (`SKY-BOOT-*`, `SKY-MODEL-*`, `SKY-VOICE-*`, `SKY-PREF-*`, `SKY-CAPSULE-*`, `SKY-PERM-*`, `SKY-UPG-*`) so results can be compared cell-by-cell across releases and refactors.

> **Strict scope boundary (no model benchmarks in `linger`):** This map verifies **Linger Desktop thin-host integration, main user flows, host linkage, OS permissions, and upgrade regressions ONLY**. Model grounding, desktop-control accuracy, and multi-step agentic benchmark suites (`OSWorld-G`, `ScreenSpot-Pro`, `Skydive-Arena`, `SkydiveCapBench`) do **not** run in `simplexai-labs/linger`; they live exclusively in `simplexai-labs/linger-skydive` (`benchmarks/README.md` and `benchmarks/suites.json`).

Use the [shared execution and evidence rules](README.md).
Desktop packaging, updater lifecycle, and macOS LaunchServices relaunch live in [Desktop Client and Local Installer](desktop-and-installer.md).
Local model lifecycle and BYOK storage live in [Local Models and BYOK](local-models-and-byok.md).
Local STT/TTS sidecars, Cloud Voice keys, and microphone binding live in [Voice, speech recognition, and recording](voice.md).

Authoritative code paths in `linger`:

- [Skydive Host Supervisor](../../../../apps/desktop/src/main/skydive-host-supervisor.ts) (`SkydiveHostSupervisorModule`, `resolveSkydiveBundlePaths`)
- [Skydive Model & Voice Provisioner](../../../../apps/desktop/src/main/skydive-model-provisioner.ts) (`discoverLocalModelsInventory`, `resolveSkydiveProvision`)
- [Desktop main composition](../../../../apps/desktop/src/main/index.ts) (`localmodelsStateDirectory`, `bundleStore.activeSkydiveBundleDir`, `applySkydive`)
- [Desktop preload bridge](../../../../apps/desktop/src/preload/index.ts) (`window.lingerDesktop.skydive`)
- [Settings › Skydive page](../../../../apps/web/src/features/skydive/skydive-settings-page.tsx) (`/t/:tenantId/settings/skydive`)
- [Space Rail launcher entry](../../../../apps/web/src/features/skydive/skydive-launcher-entry.tsx) (`[data-skydive-launcher]`)

## Architecture and thin-host seams

1. **Bundle resolution & subprocess supervision:** `SkydiveHostSupervisorModule` depends on `["Config", "ComputerDaemon", "BundleStore"]`. It resolves the active bundle in priority order: explicit `bundleDirOverride` option → V2 `BundleStore` active artifact (`<home>/store/skydive/<artifactId>/`, `bundleSource: "store"`) → `LINGER_SKYDIVE_BUNDLE_DIR` env override → packaged shell baseline (`Resources/skydive/`, `bundleSource: "shell"`). On Linux, `#isBundleAvailable()` requires an explicit `bundleDirOverride` option (returning `available: false` in normal packaged runs). It spawns `runtime/linger-skydive.mjs serve --provision-stdin --host-ipc` under `ELECTRON_RUN_AS_NODE=1` alongside the native companion (`--launch .../native/LingerSkydive.app` on macOS, `--launch-win .../native/skydive-helper.exe` on Windows).
2. **Private provisioning & live host linkage:** Initial provision JSON is piped once over private `stdin` (never `argv` or logs). Subsequent updates flow over the authenticated Host IPC socket via serialized `host.update_provision` RPC (`#syncProvisionSerialized`). The provisioner reads Linger's shared state directory (`computerDaemon.localmodelsStateDirectory() ?? <lingerHome>/runtime/localmodels/state`): `byok.json`, `model-source.json`, `runtime-index.json`, `library/models/*.json`, `speech/{runtime,config}.json`, `speech/run/*.json`, `tts/{runtime,config}.json`, `tts/run/*.json`, and Silero VAD native bindings. Live changes trigger via `computer.runtime` bus events and debounced `fs.watch` watchers (`180 ms`).
3. **Preferences & task storage:** Host preferences persist in `<userData>/skydive-host-prefs.json` (`0600` on POSIX). Skydive runtime state and encrypted SQLite stores persist in `<lingerHome>/skydive/` (hardened via `privateDirectory` for POSIX `0700` and Windows Owner+`SYSTEM` DACL): `skydive.sqlite3`, `skydive.sqlite3.key`, `episodic-timeline.sqlite3`, and `episodic-timeline.sqlite3.key`.
4. **Native global hotkeys & OS permissions:** Both macOS (`LingerSkydive.app` Carbon `HotKeyManager`) and Windows (`skydive-helper.exe` `RegisterHotKey`) register and hot-update `launcherShortcut` natively; Electron skips `globalShortcut` on `darwin` and `win32` to avoid self-conflicts. macOS enforces conditional 3-TCC guidance (`screen_recording`, `accessibility`, `microphone`) and relaunch; Windows requires zero TCC prompts (WGC + `WDA_EXCLUDEFROMCAPTURE` + Win32/UIA + WASAPI) and allowlists only `ms-settings:privacy-microphone` and `ms-settings:sound`.

## Cross-platform matrix (Web, Linux, macOS, Windows)

| Dimension                 | Web (browser)                                                         | Linux x64                                                                        | macOS arm64 / x64                                                                                                                             | Windows x64                                                                                                                                              |
| ------------------------- | --------------------------------------------------------------------- | -------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| UI availability           | `/settings/skydive` shows Desktop-only notice; Space Rail hides entry | Space Rail hides entry; `available: false` unless `bundleDirOverride` option set | Space Rail bottom icon + `Settings › Skydive` at bottom of `AI & Voice`                                                                       | Space Rail bottom icon + `Settings › Skydive` at bottom of `AI & Voice`                                                                                  |
| Packaged native companion | N/A                                                                   | None shipped                                                                     | `Resources/skydive/native/LingerSkydive.app/Contents/MacOS/linger-skydive`                                                                    | `Resources/skydive/native/skydive-helper.exe`                                                                                                            |
| Default global hotkey     | N/A                                                                   | `Ctrl+Shift+Space` (if overridden)                                               | `Command+Shift+Space` (`⌘ ⇧ Space`), presets include `⌥ Space`, `⌃ Space`, `⌘ Space`, `⌃ ⌥ Space`, `None`                                     | `Ctrl+Shift+Space` (`Ctrl + Shift + Space`), presets include `Alt + Space`, `Ctrl + Space`, `Ctrl + Alt + Space`, `Alt + Shift + Space`, `None`          |
| OS permission surface     | N/A                                                                   | N/A                                                                              | Conditional macOS Permissions card (hidden when all 3 TCC granted; shows ONLY missing rows + `Allow` / `System Settings` / `Relaunch Linger`) | Hidden (zero TCC card); `screen_recording` & `accessibility` default `granted`; mic links only to `ms-settings:privacy-microphone` / `ms-settings:sound` |
| Secret file permissions   | N/A                                                                   | POSIX `0600` (`byok.json`, prefs, SQLite keys)                                   | POSIX `0600` (`byok.json`, `skydive-host-prefs.json`, `skydive.sqlite3.key`, `episodic-timeline.sqlite3.key`)                                 | Owner + `SYSTEM` DACL (`windowsPrivatePath` / `privateDirectory` on `byok.json` & `<home>/skydive/`)                                                     |

## Skydive master test matrix (permanent Case IDs)

| Case ID          | Group      | Scenario                                                                                                                                                        | Web      | Linux x64 | macOS arm64/x64 | Windows x64 | Primary automation / helper                                                              |
| ---------------- | ---------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------- | --------- | --------------- | ----------- | ---------------------------------------------------------------------------------------- |
| `SKY-BOOT-01`    | Boot       | Surface availability & packaged/store bundle integrity (`manifest.json` `schemaVersion: 1`, target arch, `linger-skydive.mjs` SHA-256, executable companion)    | Required | Required  | Required        | Required    | `verify-skydive-live.mjs`, `skydive-thin-host.test.ts`                                   |
| `SKY-BOOT-02`    | Boot       | Post-`ComputerDaemon` `computer.runtime` (>20 s) provision stability (`localmodelsStateDirectory()` vs legacy `models/state`, zero `HTTP 401` wipe)             | N/A      | N/A       | Required        | Required    | `verify-skydive-live.mjs`, `computer-daemon.test.ts`, `skydive-thin-host.test.ts`        |
| `SKY-BOOT-03`    | Boot       | Space Rail bottom launcher (`[data-skydive-launcher]`) state badges (`idle`/`visible`/`working`/`lastError`), click toggle & Settings sidebar bottom position   | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`                                                         |
| `SKY-BOOT-04`    | Boot       | Mid-session `ComputerDaemon` restart / binary reload re-provisioning updated sidecar loopback ports & `subscription` model-source fail-closed guard             | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `verify-skydive-live.mjs`                                   |
| `SKY-BOOT-05`    | Boot       | Custom installation home (`local-server.json` / `LINGER_HOME` / secondary drive) & non-ASCII + space user paths across `storageDir`, state & companion launch   | N/A      | N/A       | Required        | Required    | `verify-skydive-live.mjs`, `skydive-thin-host.test.ts`                                   |
| `SKY-MODEL-01`   | Models     | BYOK linkage & click-to-expand row (`openai-chat`, `openai-responses`, custom-URL `anthropic` `/messages`), source switch & zero raw key exposure               | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`, `verify-skydive-live.mjs` |
| `SKY-MODEL-02`   | Models     | Local vision model discovery (`runtime-index.json` + `library/models/*.json`), multi-quant selection, `Ready` vs `Not loaded` & unloaded `base_url` guard       | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`                            |
| `SKY-MODEL-03`   | Models     | Live `fs.watch` hot-sync from `Settings › Models` (BYOK edit / local model load-unload) & window focus convergence without Desktop restart                      | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`                            |
| `SKY-MODEL-04`   | Models     | Unconfigured model guidance (`MODEL_NOT_CONFIGURED`), stale adapter-error suppression & fail-closed BYOK removal (zero stale URL / `HTTP 401`)                  | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`                            |
| `SKY-MODEL-05`   | Models     | Serialized `host.update_provision` concurrency (latest-wins queue) & `model-source.json` priority when legacy `modelSource: "auto"` is stored                   | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`                                                              |
| `SKY-MODEL-06`   | Models     | `Model Settings >` deep link (`/t/:tenantId/settings/models`), preference preservation & live state convergence on return                                       | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`                                                         |
| `SKY-MODEL-07`   | Models     | System proxy inheritance vs loopback bypass (`127.0.0.1` local vision/voice) & offline local turn under fault proxy (`verify-network-faults.mjs --mode proxy`)  | N/A      | N/A       | Required        | Required    | `verify-network-faults.mjs`, live host verification                                      |
| `SKY-VOICE-01`   | Voice      | Local STT & TTS discovery precedence (`speech/runtime.json` & `tts/config.json` overriding stale `runtime-index.json` `sidecars: null`) & summary rendering     | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`, `verify-skydive-live.mjs` |
| `SKY-VOICE-02`   | Voice      | Voice `Ready` vs `Standby` badge & suppression of stale `"Local SenseVoice STT sidecar is not running."` banner when STT is stopped                             | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`, `verify-skydive-live.mjs` |
| `SKY-VOICE-03`   | Voice      | Live `fs.watch` Voice sidecar start/stop sync from `Settings › Voice` pushing updated STT/TTS loopback endpoints without restart                                | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`                                                              |
| `SKY-VOICE-04`   | Voice      | Cloud Voice (`xAI`/`OpenAI`/`Soniox`), explicit `cloud`/`local` `speech_provider`, `LINGER_LOCAL_SPEECH=off` & `tts_engine: "system"` summary fidelity          | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`                                                         |
| `SKY-VOICE-05`   | Voice      | Microphone selector parity with Live Call / Meeting (`deviceStorageKey`), ungranted mic permission flow & Settings › Voice synchronization                      | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`                                                         |
| `SKY-VOICE-06`   | Voice      | Concurrent microphone coexistence (`Live Call` / `Meeting Recording` + Skydive voice on macOS CoreAudio & Windows WASAPI) with clean release                    | N/A      | N/A       | Required        | Required    | Physical macOS / Windows audio verification                                              |
| `SKY-PREF-01`    | Prefs      | Platform Hotkey preset dropdown (`⌘ ⇧ Space`..`None` / `Ctrl + Shift + Space`..`None`), custom-value retention, native hot-update & Windows conflict badge      | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`, `skydive-thin-host.test.ts`                            |
| `SKY-PREF-02`    | Prefs      | Mouse Speed selector (`deliberate`/`balanced`/`fast`) persistence in `skydive-host-prefs.json` and live `host.update_provision` propagation                     | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`, `skydive-thin-host.test.ts`                            |
| `SKY-PREF-03`    | Prefs      | Custom Instructions modal (save/edit/clear, trim & 8,000-char limit), row preview truncation, persistence across restart & child propagation                    | N/A      | N/A       | Required        | Required    | `skydive-settings-page.test.tsx`, `skydive-thin-host.test.ts`                            |
| `SKY-PREF-04`    | Prefs      | Clear Task Memory (`session.clear_memory` RPC when running; offline `skydive.sqlite3*` + `episodic-timeline.sqlite3*` unlink when stopped)                      | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx`                            |
| `SKY-CAPSULE-01` | Capsule    | Floating capsule invoke & hide via native global hotkey and Space Rail launcher across foreground apps; `None` hotkey disables global trigger                   | N/A      | N/A       | Required        | Required    | Manual / live host verification                                                          |
| `SKY-CAPSULE-02` | Capsule    | Real end-to-end text turn in live capsule: HTTP `200`, `skydive.live.task_finished` `status: "completed"`, non-zero tokens, visible reply & zero `401`          | N/A      | N/A       | Required        | Required    | `verify-skydive-live.mjs --require-completed-turn` + live capsule turn                   |
| `SKY-CAPSULE-03` | Capsule    | Non-ASCII / CJK & IME composition safety in floating capsule (no premature Enter submit during IME composition; exact UTF-8 prompt delivery)                    | N/A      | N/A       | Required        | Required    | Manual / live host verification                                                          |
| `SKY-CAPSULE-04` | Capsule    | Safety confirmation (`confirm.respond` approve/deny) & password/protected-app pause (`skydive.live.input_nack` `secure_input` / `protected_app`)                | N/A      | N/A       | Required        | Required    | `verify-skydive-live.mjs` (log inspection) + live capsule verification                   |
| `SKY-CAPSULE-05` | Capsule    | Mid-turn interruption (`Esc` / launcher Stop) & human takeover yield returning to `idle` cleanly and accepting the next turn without wedging                    | N/A      | N/A       | Required        | Required    | Manual / live host verification                                                          |
| `SKY-CAPSULE-06` | Capsule    | Multi-display mixed-DPI / negative-origin coordinate alignment, `Esc × 2` emergency modifier/mouse release & hot-unplug off-screen bounds recovery              | N/A      | N/A       | Required        | Required    | Physical multi-display verification                                                      |
| `SKY-PERM-01`    | Permission | macOS 3-TCC conditional card (hidden when all 3 granted; shows ONLY missing rows; `Allow`, `System Settings`, `Relaunch Linger`; 5 s `permission_blocked` gate) | N/A      | N/A       | Required        | N/A         | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx` + physical macOS           |
| `SKY-PERM-02`    | Permission | Windows zero-TCC native runtime (hides permissions card; WGC + `WDA_EXCLUDEFROMCAPTURE` + Win32/UIA + WASAPI; allowlisted `ms-settings:` URIs; UIPI safe)       | N/A      | N/A       | N/A             | Required    | `skydive-thin-host.test.ts`, `skydive-settings-page.test.tsx` + physical Windows         |
| `SKY-PERM-03`    | Permission | Web plain-browser Desktop-only notice & Linux hidden launcher / `available: false` boundary without uncaught console/page errors                                | Required | Required  | N/A             | N/A         | `skydive-settings-page.test.tsx`, `skydive-thin-host.test.ts`                            |
| `SKY-UPG-01`     | Upgrade    | Child crash exponential-backoff auto-restart (`1 s`..`15 s`, 30 s uptime reset) & explicit Desktop Quit leaving zero zombie `linger-skydive` / companion procs  | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `verify-skydive-live.mjs`                                   |
| `SKY-UPG-02`     | Upgrade    | Host sleep/wake (macOS lid sleep / Windows Modern Standby) & display reconfiguration recovery with live hotkey and fresh frame capture                          | N/A      | N/A       | Required        | Required    | Manual / physical host wake check                                                        |
| `SKY-UPG-03`     | Upgrade    | V2 `BundleStore` `reloadBundle()` live hot-swap (`bundleSource: "store"`) without Electron/service restart & automatic rollback on broken/missing store bundle  | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, `verify-skydive-live.mjs`                                   |
| `SKY-UPG-04`     | Upgrade    | Previous-release Desktop upgrade preserving `skydive-host-prefs.json` (`dry-run` → `guide`), BYOK/Voice linkage, macOS TCC, zero stale-path procs & live turn   | N/A      | N/A       | Required        | Required    | `verify-desktop-upgrade.mjs`, `verify-skydive-live.mjs --require-completed-turn`         |
| `SKY-UPG-05`     | Upgrade    | Credential secrecy & privacy audit (`0600`/DACL files, private stdin/IPC only, zero API keys or `host_ipc_token` in `argv`, logs, or diagnostics zip)           | N/A      | N/A       | Required        | Required    | `verify-skydive-live.mjs`, `verify-local-client.mjs --audit-host`                        |
| `SKY-UPG-06`     | Upgrade    | Mid-turn V2 hot-swap / Windows NSIS update file-lock release (`skydive-helper.exe`, SQLite WAL), macOS `codesign` TeamID/DR TCC parity & IPC auth refusal       | N/A      | N/A       | Required        | Required    | `skydive-thin-host.test.ts`, physical macOS/Windows upgrade                              |

## Detailed test cases

### Boot, bundle integrity & post-daemon stability (`SKY-BOOT-01` .. `SKY-BOOT-05`)

#### `SKY-BOOT-01` — Surface availability & packaged/store bundle integrity

- **Selectors / Artifacts:** Active bundle (`<home>/store/skydive/<artifactId>/` when V2 store active, else `<resources>/skydive/`) `manifest.json`, `runtime/linger-skydive.mjs`, native companion binary (`native/LingerSkydive.app/Contents/MacOS/linger-skydive` on macOS, `native/skydive-helper.exe` on Windows); Web route `/t/:tenantId/settings/skydive`.
- **Procedure:** Run `node .agents/skills/verify-linger/scripts/verify-skydive-live.mjs --mode inspect-bundle --bundle-dir <path>` on the active Desktop install. Launch Desktop and verify `window.lingerDesktop.skydive.getStatus()`. On plain Web and Linux Desktop, verify the guard surfaces.
- **Expected:** `manifest.json` parses with `schemaVersion: 1`, `target` matches both host OS and CPU architecture (`darwin-arm64`, `darwin-x64`, `win32-x64`), `runtime.sha256` matches the actual SHA-256 digest of `runtime/linger-skydive.mjs`, native companion exists and is executable (`X_OK` on POSIX), and `status.available === true && status.running === true && status.companionConnected === true` on macOS/Windows. Web shows the Desktop-only card; Linux hides `[data-skydive-launcher]` and reports `available: false` unless `bundleDirOverride` is supplied.

#### `SKY-BOOT-02` — Post-`ComputerDaemon` `computer.runtime` (>20 s) provision stability

- **Regression guarded:** Prevents the production bug where `apps/desktop/src/main/index.ts` resolved `path.join(localmodelsBaseDirectory(), "state")` (`.../models/state`, nonexistent) ~14 seconds after boot once `ComputerDaemon` emitted `computer.runtime`, wiping `visionModel` and triggering `HTTP 401 ("no API key was sent")` on the first live prompt.
- **Procedure:** Cold-start packaged Desktop with BYOK or a loaded local vision model configured. Wait at least 25 seconds so `ComputerDaemon` finishes login-shell resolution and emits `computer.runtime`. Open `Settings › Skydive`, inspect `status.activeModel` and `status.configuredByok`/`status.configuredLocalVision`, and run `verify-skydive-live.mjs --mode audit-live`.
- **Expected:** `localmodelsStateDir` resolves to `<lingerHome>/runtime/localmodels/state` (never `<lingerHome>/models/state`), `Settings › Skydive` stays populated (never reverts to `Not configured`), `status.modelStatus === "ready"`, and `desktop-*.log` contains zero `HTTP 401`, zero `no API key was sent`, and zero `skydive.thin_host.refresh_provision_failed`.

#### `SKY-BOOT-03` — Space Rail launcher & Settings sidebar placement

- **Selectors / APIs:** Left Space Rail `[data-skydive-launcher]` (`data-state="idle|visible|working|..."`), Settings sidebar `nav[aria-label="Settings sections"]` → `Skydive` (last entry under `AI & Voice`).
- **Procedure:** Inspect left Space Rail bottom cluster (beside `<DesktopUpdateEntry />`) and Settings sidebar order. Click the launcher icon to open the capsule, click again while `visible` to hide, and click while `working` to stop.
- **Expected:** Skydive icon sits at the bottom of the Space Rail and `Skydive` sits at the bottom of `AI & Voice` in Settings. Status dot turns green when `visible`, pulses info when `working` (icon swaps to Stop), and shows danger ring/dot when `lastError` is non-empty.

#### `SKY-BOOT-04` — Mid-session `ComputerDaemon` restart & `subscription` mode fail-closed guard

- **Procedure:** (a) While Desktop and Skydive are active on a local vision model or local SenseVoice STT sidecar, terminate `linger-computer-daemon` (or trigger a V2 backend `reloadBinary()`) so sidecars restart on newly allocated loopback ports; submit a follow-up Skydive turn. (b) Set `model-source.json` to `mode: "subscription"` with no `byok.json` and no loaded local vision model, then inspect `Settings › Skydive`.
- **Expected:** (a) `computer.runtime` + `fs.watch` push updated loopback `baseUrl`/`apiKey` values to the child via serialized `host.update_provision`, and the follow-up turn succeeds with zero `ECONNREFUSED` or `401`. (b) Under `subscription` with no BYOK/local vision model, `modelStatus === "MODEL_NOT_CONFIGURED"` and UI guides the user to `Settings › Models`.

#### `SKY-BOOT-05` — Custom installation home & non-ASCII / space user paths

- **Procedure:** Launch Desktop with `LINGER_HOME` and `LINGER_DESKTOP_USER_DATA` containing spaces and non-ASCII characters (and separately after relocating Local Server home via `<home>/desktop/local-server.json` `home` or a secondary Windows drive). Run `verify-skydive-live.mjs --mode audit-live` and execute a live capsule turn.
- **Expected:** `storageDir` (`<activeHome>/skydive/`), `localmodelsStateDir`, `sileroVadOnnxPath`, and `--launch` / `--launch-win` companion arguments resolve without path truncation or mojibake, and live turns complete cleanly.

### Host model linkage (`SKY-MODEL-01` .. `SKY-MODEL-07`)

#### `SKY-MODEL-01` — BYOK linkage & click-to-expand row

- **Selectors / APIs:** `Settings › Skydive` → `Model` section → `BYOK` row (`button[aria-expanded]`), `<stateDir>/byok.json`, `bridge.updatePreferences({ modelSource: "byok" })`.
- **Procedure:** Configure BYOK in `Settings › Models` using each supported wire protocol in turn: `openai-chat` (`/chat/completions`), `openai-responses` (`/responses`), and `anthropic` with a custom `base_url` (`/messages`). Return to `Settings › Skydive` and click the `BYOK` row.
- **Expected:** Clicking a configured `BYOK` row expands its inline details (model ID, protocol/provider, normalized base URL, active badge) rather than navigating away. Selecting BYOK updates `skydive-host-prefs.json` and provisions `provider`/`protocol`/`baseUrl`/`endpoint`/`model` accurately. Raw `apiKey` is never rendered in DOM or returned by `getStatus()`.

#### `SKY-MODEL-02` — Local vision model discovery & multi-quant switching

- **Selectors / APIs:** `<stateDir>/runtime-index.json`, `<stateDir>/library/models/*.json`, `Settings › Skydive` → `Local` row.
- **Procedure:** Download two local vision models (or two quants of one vision model) plus one text-only model in `Settings › Models`; leave one vision model `loaded` and one `idle` (unloaded). Open `Settings › Skydive` and expand the `Local` row.
- **Expected:** Text-only models (`vision: false`) are omitted. Both vision models appear with distinct display names/quants; the loaded model shows `Ready` and is selectable (`selectedLocalModelId`), while the unloaded model shows `Not loaded` and carries an empty `baseUrl` (never leaking a stale port from a prior run).

#### `SKY-MODEL-03` — Live `fs.watch` hot-sync from `Settings › Models`

- **Procedure:** While Desktop and Skydive are running, open `Settings › Models`, change the BYOK model ID or load/unload a local vision model, then switch back to `Settings › Skydive` without restarting Desktop.
- **Expected:** `SkydiveHostSupervisorModule`'s debounced `fs.watch` (`180 ms`) and window-focus refresh update `Settings › Skydive` immediately and push a single serialized `host.update_provision` RPC to the running child.

#### `SKY-MODEL-04` — Unconfigured guidance & fail-closed credential removal

- **Procedure:** Start with no `byok.json` and no loaded local vision model (or delete `byok.json` while Desktop is running). Open `Settings › Skydive`, then attempt a prompt in the floating capsule.
- **Expected:** `status.modelStatus === "MODEL_NOT_CONFIGURED"`, both rows show `Not configured` with `Configure >` links to `/t/:tenantId/settings/models`, and the stale `"OpenAICompatibleModelAdapter requires a baseUrl"` warning is suppressed. Submitting a capsule prompt returns a clear unconfigured guidance error rather than issuing an unauthenticated `HTTP 401` against a previously cached SQLite `baseUrl`.

#### `SKY-MODEL-05` — Serialized `host.update_provision` concurrency & legacy `auto` priority

- **Procedure:** Issue overlapping preference patches (e.g., toggling `modelSource`, `pointerSpeedMode`, and `launcherShortcut` rapidly while `byok.json` updates). Also seed `skydive-host-prefs.json` with legacy `modelSource: "auto"` alongside `model-source.json` `mode: "local"` vs `"byok"`.
- **Expected:** `#syncProvisionSerialized` serializes RPC calls so no out-of-order stale provision overwrites the newest state. Under legacy `auto`, `model-source.json` `mode: "local"` prefers runnable local vision over BYOK, while `mode: "byok"` prefers BYOK.

#### `SKY-MODEL-06` — `Model Settings >` deep link & return

- **Procedure:** Click `Model Settings >` in the `Model` section header, confirm URL `/t/:tenantId/settings/models`, adjust a setting, and navigate back to `Skydive`.
- **Expected:** Navigation preserves `tenantId`, never resets `skydive-host-prefs.json`, and reflects the new model state on return.

#### `SKY-MODEL-07` — System proxy inheritance vs loopback bypass & offline local inference

- **Procedure:** Start `verify-network-faults.mjs --mode proxy` and configure Desktop / OS proxy settings. Test: (a) external HTTPS BYOK turn routes cleanly through the proxy; (b) switch proxy to `offline` (or unreachable port) while a local vision model (`127.0.0.1:<port>/v1`) and local SenseVoice/Kokoro sidecars are loaded, then execute a live Skydive turn.
- **Expected:** External BYOK works through configured proxy without leaking proxy auth; local loopback vision/STT/TTS calls bypass ambient `HTTP_PROXY`/`HTTPS_PROXY` and complete offline without hanging.

### Host voice & microphone linkage (`SKY-VOICE-01` .. `SKY-VOICE-06`)

#### `SKY-VOICE-01` — Local STT & TTS discovery precedence

- **Selectors / APIs:** `<stateDir>/speech/{runtime,config}.json`, `<stateDir>/tts/{runtime,config}.json`, `<stateDir>/runtime-index.json`, `Settings › Skydive` → `Voice` row.
- **Procedure:** Configure local STT (`sensevoice-small`) and local TTS (`kokoro-v1.0-int8` with a selected voice such as `zm_yunxi`) in `Settings › Voice`, including the state where `runtime-index.json` has an older `updated_at` with `sidecars: { speech: null, tts: null }` while `speech/runtime.json` and `tts/runtime.json` carry newer running records.
- **Expected:** Newer `speech/runtime.json` and `tts/runtime.json` override stale `runtime-index.json` `null` sidecars; `Settings › Skydive` renders `STT: sensevoice-small · TTS: kokoro-v1.0-int8 (zm_yunxi)` with a direct link to `/t/:tenantId/settings/voice`.

#### `SKY-VOICE-02` — `Ready` vs `Standby` & zero spurious SenseVoice error

- **Regression guarded:** Prevents the false warning banner `"Runtime status: Local SenseVoice STT sidecar is not running."` when SenseVoice is installed/configured on disk in standby mode.
- **Procedure:** Inspect `Settings › Skydive` with local STT installed but stopped (`sttRunning: false`), then start the local STT sidecar (`sttRunning: true`).
- **Expected:** Stopped state displays `Standby` with zero warning banner (`status.lastError` omits `STALE_SENSEVOICE_ERROR`); running state displays `Ready` and provisions loopback STT (`http://127.0.0.1:<port>/v1`) + key file to the child.

#### `SKY-VOICE-03` — Live `fs.watch` Voice sidecar start/stop sync

- **Procedure:** Start and stop local STT/TTS sidecars from `Settings › Voice` while Skydive is running.
- **Expected:** Watchers on `<stateDir>/speech{,/models,/run}` and `<stateDir>/tts{,/models,/run}` re-provision `speech.enabled`, `speech.stt`, and `speech.tts` cleanly without restarting Desktop or Skydive.

#### `SKY-VOICE-04` — Cloud Voice & explicit provider / `tts_engine` fidelity

- **Procedure:** Test each combination via `Settings › Voice`: (a) `speech_provider: "cloud"` with `xAI`/`OpenAI`/`Soniox`, (b) `speech_provider: "cloud"` with no cloud keys configured, (c) `LINGER_LOCAL_SPEECH=off`, (d) `speech_provider: "local"` with no local models installed while cloud keys exist, and (e) `tts_engine: "system"` while a local TTS model remains installed.
- **Expected:** Cloud mode displays `Cloud` + active provider (or `Not configured` when unset) and never leaks local models; forced `local` mode never falls back to Cloud summary; `tts_engine: "system"` omits local TTS model/voice from the Skydive summary.

#### `SKY-VOICE-05` — Microphone selector parity with Live Call / Meeting

- **Procedure:** Open `Settings › Skydive` → `Microphone`, grant microphone access if prompted, switch from `System default` to a specific labeled device, then open `Settings › Voice` and verify the selected `Input` device.
- **Expected:** Both pages share `readDeviceBinding` / `deviceStorageKey` in `localStorage`; changes made on either page immediately reflect on the other without breaking active Live Call or Meeting microphone bindings.

#### `SKY-VOICE-06` — Concurrent microphone coexistence (`Live Call` / `Meeting Recording` + Skydive voice)

- **Procedure:** On physical macOS (CoreAudio) and Windows 11 (WASAPI), start a Linger Room `Meeting Recording` or `Live Call`, then invoke Skydive with `speechEnabled: true` (and test the reverse order: Skydive voice active first, then start `Meeting Recording`). Hide/stop Skydive and finish the recording.
- **Expected:** Zero exclusive-mode audio device lockups, zero dropped Meeting Recording segments or corrupted audio tracks, and clean microphone release when Skydive closes.

### Preferences, hotkeys & task memory (`SKY-PREF-01` .. `SKY-PREF-04`)

#### `SKY-PREF-01` — Platform Hotkey preset dropdown & native hot-update

- **Selectors / APIs:** `Select[aria-label="Hotkey"]`, `<userData>/skydive-host-prefs.json`.
- **Procedure:** Open the Hotkey dropdown on macOS and Windows. Verify platform presets (`⌘ ⇧ Space`, `⌥ Space`, `⌃ Space`, `⌘ Space`, `⌃ ⌥ Space`, `None` on macOS; `Ctrl + Shift + Space`, `Alt + Space`, `Ctrl + Space`, `Ctrl + Alt + Space`, `Alt + Shift + Space`, `None` on Windows). Switch from default to `Option+Space` / `Alt+Space`, trigger the floating capsule with the new chord, then select `None` and confirm the old chord no longer opens the capsule. Restore default and reload Desktop. On Windows, also verify conflict badge display when another app holds the hotkey (`capabilities` lacks `"hotkey"`).
- **Expected:** Selection persists in `skydive-host-prefs.json`, hot-updates the native companion immediately without restarting Electron, preserves any legacy custom accelerator as an extra top option, and never double-registers via Electron `globalShortcut` on `darwin`/`win32`.

#### `SKY-PREF-02` — Mouse Speed selector

- **Procedure:** Switch `Mouse Speed` across `Slow` (`deliberate`), `Balanced` (`balanced`), and `Fast` (`fast`), then reload `Settings › Skydive` and reopen Desktop.
- **Expected:** Value persists in `skydive-host-prefs.json` (`pointerSpeedMode`) and is delivered to the child via `host.update_provision`.

#### `SKY-PREF-03` — Custom Instructions modal

- **Procedure:** Click `Edit` on `Custom Instructions`, enter text with leading/trailing whitespace and test the 8,000-character limit, click `Save`, verify row preview and persistence across restart, then clear and save empty text.
- **Expected:** Trimmed instructions persist (capped at 8,000 chars), truncate cleanly in the row, propagate to child `preferences.customInstructions`, and revert to `Not set` when cleared.

#### `SKY-PREF-04` — Clear Task Memory (running & stopped)

- **Procedure:** (a) With Skydive running and non-empty `skydive.sqlite3` + `episodic-timeline.sqlite3`, click `Clear` on `Clear Task Memory` and observe `Cleared` badge + `session.clear_memory` RPC. (b) With Skydive disabled/stopped, invoke `clearMemory()` and inspect `<lingerHome>/skydive/`.
- **Expected:** Running path clears runtime task and episodic memory via RPC; stopped path removes `skydive.sqlite3{,-wal,-shm}` AND `episodic-timeline.sqlite3{,-wal,-shm}` cleanly. Neither path touches `skydive-host-prefs.json`, `byok.json`, or Room/Wiki data.

### Floating capsule & live turn main flow (`SKY-CAPSULE-01` .. `SKY-CAPSULE-06`)

#### `SKY-CAPSULE-01` — Floating capsule invoke & hide

- **Procedure:** Focus an external desktop app (e.g., Finder/Notepad/browser), press the configured global hotkey, verify the floating capsule surfaces above the active app without stealing Desktop main-window focus, press `Esc` to hide, then re-open via the Space Rail launcher button.
- **Expected:** Capsule appears promptly (`status.state === "visible"`), dismisses cleanly back to `idle`, and setting Hotkey to `None` disables global hotkey invocation while Space Rail launcher still opens it.

#### `SKY-CAPSULE-02` — Real end-to-end text turn

- **Procedure:** Open the live floating capsule against a configured BYOK or loaded local vision model and submit a simple safe prompt (e.g., `"Say hello in 3 words and do not click anything."`). Inspect the visible capsule reply and run `verify-skydive-live.mjs --mode audit-live --require-completed-turn`.
- **Expected:** Capsule displays the model's answer, `desktop-*.log` records `skydive.live.fast_step` with `promptTokens > 0 && completionTokens > 0` and `skydive.live.task_finished` with `status: "completed"`, and zero `HTTP 401` / adapter / failed-turn errors occur.

#### `SKY-CAPSULE-03` — Non-ASCII / CJK & IME composition safety

- **Procedure:** Switch OS keyboard input to a CJK IME (e.g., Pinyin / Japanese IME), compose a multi-character prompt in the floating capsule, press `Enter` to commit the IME candidate, then press `Enter` again to submit.
- **Expected:** Candidate-commit `Enter` inserts the composed text without prematurely submitting; final `Enter` submits the intact UTF-8 string and completes the turn cleanly.

#### `SKY-CAPSULE-04` — Safety confirmation & protected-input guard

- **Procedure:** (a) Trigger a confirmable action and test both **Deny** and **Approve** (`confirm.respond`). (b) Focus a password field or protected OS security window while Skydive is active.
- **Expected:** Denied confirmations abort the action without side effects; approved confirmations execute once. Protected/secure input triggers `skydive.live.input_nack` (`reason: "secure_input"` or `"protected_app"`) and pauses synthetic keyboard/pointer injection until focus leaves the protected field.

#### `SKY-CAPSULE-05` — Mid-turn interruption & human takeover yield

- **Procedure:** Start a multi-step capsule task, then interrupt mid-flight via `Esc` (or clicking the Space Rail Stop button / taking manual mouse/keyboard control). Immediately submit a fresh simple prompt afterward.
- **Expected:** Active turn aborts promptly, companion releases input control, launcher/status returns to `idle`, and the next prompt executes normally with zero leaked state or hung RPCs.

#### `SKY-CAPSULE-06` — Multi-display mixed-DPI / negative-origin & `Esc × 2` killswitch recovery

- **Procedure:** Attach a secondary monitor with a different scale factor (`2x` Retina + `1x` external on macOS, or `150%` + `100%` on Windows) positioned at negative logical coordinates (left or above primary). Summon the capsule on each monitor, verify Guide/Drive coordinate accuracy, test double-`Esc` emergency release while an action holds a modifier/drag, then hot-unplug the external display and re-summon the capsule.
- **Expected:** Capsule opens on the active monitor with zero DPI cursor drift, double-`Esc` immediately releases any synthetic held keys or mouse buttons, and unplugging the monitor repositions the capsule cleanly inside visible primary-display bounds.

### OS permissions & platform boundaries (`SKY-PERM-01` .. `SKY-PERM-03`)

#### `SKY-PERM-01` — macOS 3-TCC conditional card & active prompt

- **Procedure:** On physical macOS: (a) with all 3 TCC permissions granted (`Screen Recording`, `Accessibility`, `Microphone`) and `relaunch_required: false`, open `Settings › Skydive`; (b) revoke one permission (e.g., Accessibility or Screen Recording via `tccutil` or System Settings), reload `Settings › Skydive`, click `Allow` and `System Settings`, grant the permission, and verify `Relaunch Linger`; (c) attempt a screen/control action while a permission is missing and observe `event.permission_blocked`.
- **Expected:** Permissions card is completely hidden when all 3 TCC grants are present; when any is missing, ONLY missing rows render with accurate `Required` / `Not set` badges, deep links open the exact macOS Privacy pane, `Relaunch Linger` restarts via LaunchServices, and `event.permission_blocked` throttles automatic prompts to once per 5 seconds.

#### `SKY-PERM-02` — Windows zero-TCC native runtime

- **Procedure:** On physical Windows 11 x64 (standard non-admin user): open `Settings › Skydive`, verify no macOS Permissions section is rendered, open the floating capsule over both a standard app and a UAC/elevated window, and verify `skydive-helper.exe` excludes the floating capsule from WGC capture (`WDA_EXCLUDEFROMCAPTURE`). Test `requestPermission("microphone", "open_settings")` and `"open_sound_settings"`.
- **Expected:** Zero TCC card or relaunch prompt; `screen_recording` and `accessibility` report `granted`; capsule does not self-capture recursively; elevated UIPI windows pause input cleanly without crashing `skydive-helper.exe`; external shell calls accept ONLY `ms-settings:privacy-microphone` and `ms-settings:sound`.

#### `SKY-PERM-03` — Web desktop-only & Linux hidden boundary

- **Procedure:** Open `/t/:tenantId/settings/skydive` in a standalone Chromium browser (no `window.lingerDesktop`), and launch packaged Linux x64 Desktop without `bundleDirOverride`.
- **Expected:** Plain browser renders the Desktop-only card cleanly with zero console/page errors; Linux Desktop omits `[data-skydive-launcher]` and reports `available: false` cleanly.

### Recovery, hot-swap, upgrade regression & secrecy (`SKY-UPG-01` .. `SKY-UPG-06`)

#### `SKY-UPG-01` — Child crash auto-restart & zero zombie companions on Quit

- **Procedure:** (a) Locate the live `linger-skydive.mjs` child PID and terminate it (`SIGKILL` / `taskkill /F`). Observe `desktop-*.log` (`skydive.thin_host.child_exited` → `skydive.thin_host.restart_scheduled`) and confirm auto-restart restores `running: true && companionConnected: true`. (b) Explicitly Quit Linger Desktop (`Cmd+Q` / tray `Quit`) and run `verify-skydive-live.mjs --mode audit-live --expect-stopped`.
- **Expected:** Crash triggers exponential backoff restart (`1 s`, `2 s`, `4 s`, …, capped at `15 s`; counter resets after `30 s` healthy uptime) without duplicating companions. Explicit Quit cleanly shuts down both `linger-skydive.mjs` and its native companion (`LingerSkydive.app` / `skydive-helper.exe`) leaving zero orphan processes.

#### `SKY-UPG-02` — Host sleep/wake & display reconfiguration recovery

- **Procedure:** Put the physical host to sleep (macOS lid close / `pmset sleepnow` or Windows Sleep / Modern Standby) for >= 60 s and optionally attach/detach an external display, then wake and invoke Skydive via global hotkey for a live prompt.
- **Expected:** Hotkey remains responsive, floating capsule positions within visible display bounds, and the post-wake turn captures fresh frames and completes without stale socket/display-ID failures.

#### `SKY-UPG-03` — V2 `BundleStore` `reloadBundle()` hot-swap & bad-bundle rollback

- **Procedure:** Stage a valid Skydive store artifact under `<home>/store/skydive/<artifactId>/` and trigger `reloadBundle()`, verifying `bundleSource: "store"`, updated `bundleVersion`, and `verify-skydive-live.mjs --mode audit-live` passing against the active store bundle without restarting Electron/backend. Next stage a broken store artifact (missing native companion or failing startup before `ready`) and trigger `reloadBundle()`.
- **Expected:** Valid hot-swap transitions seamlessly and preserves user prefs and model/voice provision; failed hot-swap logs `skydive.thin_host.bundle_reload_failed_rolling_back`, stops the failed child, and restores the prior working store or shell bundle cleanly.

#### `SKY-UPG-04` — Previous-release Desktop upgrade regression check

- **Procedure:** Install the prior shipped Desktop/Canary build, customize `skydive-host-prefs.json` (non-default hotkey, mouse speed, custom instructions; optionally seed legacy `mode: "dry-run"`), confirm BYOK/Voice linkage and a working turn, then upgrade in-place (or install the candidate `.dmg` / `-setup.exe`) followed by Quit → Reopen. Run `verify-skydive-live.mjs --mode audit-live --require-completed-turn`.
- **Expected:** `skydive-host-prefs.json` survives intact (with `dry-run` migrated to `guide`), BYOK/Local/Voice linkage remains populated after >25 s post-boot, macOS TCC grants remain valid (no unexpected re-prompt when signing identity matches), zero processes remain running from the previous app/bundle path, and a post-upgrade live capsule turn completes (`status: "completed"`).

#### `SKY-UPG-05` — Credential secrecy & privacy audit

- **Procedure:** Run `node .agents/skills/verify-linger/scripts/verify-skydive-live.mjs --mode audit-live` and `node .agents/skills/verify-linger/scripts/verify-local-client.mjs --audit-host` with a unique canary BYOK key configured. Inspect file permissions, process command lines (`ps`), `desktop-*.log`, `computer-daemon.log`, and an exported Desktop diagnostics zip.
- **Expected:** `byok.json`, `skydive-host-prefs.json`, `skydive.sqlite3.key`, and `episodic-timeline.sqlite3.key` carry owner-only permissions (`0600` on POSIX; Owner+`SYSTEM` DACL on Windows for `byok.json` and `<home>/skydive/`). Zero raw API keys, sidecar keys, SQLite keys, or `host_ipc_token` values appear in `ps` command lines, `desktop-*.log`, `computer-daemon.log`, `getStatus()` snapshots, or exported diagnostics zips (which exclude `*.sqlite3*` and `*.key`).

#### `SKY-UPG-06` — Mid-turn hot-swap / NSIS file-lock release, macOS `codesign` TCC parity & IPC auth refusal

- **Procedure:** (a) Trigger V2 `reloadBundle()` (and Windows NSIS `/update`) while Skydive has an active session and open SQLite WAL handles. (b) On macOS, inspect `codesign -dv --verbose=4` TeamID and Designated Requirement (DR) on `Linger.app` and `LingerSkydive.app` across releases. (c) Attempt an unauthenticated or wrong-token connection to the live Host IPC Unix socket (`0600`) or Windows Named Pipe.
- **Expected:** (a) Child releases synthetic input and unlocks `skydive-helper.exe` and `skydive.sqlite3*` cleanly on Windows (`0` `EBUSY`/`EPERM` installer lock errors). (b) Matching TeamID/DR prevents silent CDHash-only TCC invalidation across upgrades. (c) Host IPC rejects unauthenticated/wrong-token local connections immediately.

## Automatic checks to reuse

- **Desktop thin-host unit & integration suite (`apps/desktop`):**
  - `pnpm --filter @linger/desktop exec vitest run src/main/skydive-thin-host.test.ts src/main/computer-daemon.test.ts src/main/ipc.test.ts src/main/diagnostics.test.ts`
  - Covers bundle path resolution, `manifest.json` & V2 `BundleStore` `reloadBundle()` + rollback, BYOK protocol normalization (`openai-chat`, `openai-responses`, custom-URL `anthropic`), local multi-quant vision discovery (`runtime-index.json` + `library/models/*.json`), `speech/runtime.json` & `tts/config.json` precedence, `fs.watch` live sync, serialized `host.update_provision`, macOS vs Windows permission & hotkey paths, crash backoff, `clearMemory` (RPC + offline `skydive.sqlite3*` & `episodic-timeline.sqlite3*` deletion), diagnostics `.sqlite3*` exclusion, and legacy `dry-run` migration.
- **Web Settings › Skydive & launcher unit suite (`apps/web`):**
  - `pnpm --filter @linger/web test src/features/skydive/skydive-settings-page.test.tsx`
  - Covers Desktop-only Web guard, click-to-expand BYOK & multi-quant Local rows, Voice linkage (local Ready/Standby, Cloud xAI/OpenAI/Soniox, `tts_engine: "system"`, `LINGER_LOCAL_SPEECH=off`), platform Hotkey preset dropdown + Windows conflict badge, Mouse Speed, Custom Instructions modal, Clear Task Memory, conditional macOS 3-TCC card vs Windows zero-TCC layout, and zh-CN / en locale parity.
- **Live host verifier & script parity suite:**
  - `node .agents/skills/verify-linger/scripts/verify-skydive-live.mjs --mode audit-live`
  - `pnpm exec vitest run scripts/verify-linger-scripts.test.ts`
  - Auto-detects Stable/Canary/custom `LINGER_HOME` and active V2 `BundleStore` Skydive artifacts; audits bundle SHA-256, target arch, and executable companion; checks `localmodelsStateDir` (`runtime/localmodels/state` vs `models/state`), `0600`/Windows DACL secret permissions, live single-process + zero-old-path hygiene, and `desktop-*.log` + `computer-daemon.log` for zero `HTTP 401`, zero stale SenseVoice error, zero failed turns, zero credential leaks, and verified `completed` turns.
