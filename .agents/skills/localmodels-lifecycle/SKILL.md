---
name: localmodels-lifecycle
description: "Formal verification of Linger localmodels download, cancel/remove, stopGen fencing, adopted jobs, standby-on-restart, cross-process kit lock, fail-closed host version checks, hot-swap, rollback, and retirement invariants across Go Computer Daemon and TypeScript local-installation. Use whenever editing localmodels Library job/stop/restore code or KitUpdater/active/bundled/lock files."
---

# Localmodels Lifecycle Formal Verification

This project-local skill model-checks the two highest-risk concurrency and state-machine boundaries in Linger's `localmodels` stack using bounded TLA+/TLC specifications grounded directly in the Go Computer Daemon and TypeScript `@linger/local-installation` source code.

We use **TLA+/TLC** because both boundaries are multi-goroutine or cross-process interleaving protocols where unit tests rarely exercise every schedule across `stopGen` fences, dynamic `jobModelID` discovery, disk job adoption, Ed25519 verification, Shell upgrades, and directory pruning.

Read every TLA+/TLC result (both failing counterexamples and passing state-transition graphs) using `/statechart`. Keep models and code mappings in sync after product changes using `/maintain-formal-verification-skill`.

## Sync Commit

- **Last verified sync commit:** `2b380423b720639c50e674f0e26ed9c638c0d557` (`origin/main`)
- **Rule:** Advance the sync commit **only** after confirming that both TLA+ models, guard mappings in [scripts/check.py](scripts/check.py), and [references/source-mapping.md](references/source-mapping.md) accurately describe the covered code at the new commit. Never weaken an invariant to silence a real code violation.

Quick drift check against the sync commit:

```bash
git diff 2b380423b720639c50e674f0e26ed9c638c0d557 -- \
  apps/computer/local-daemon/internal/localmodels/library.go \
  apps/computer/local-daemon/internal/localmodels/library_disk.go \
  apps/computer/local-daemon/internal/localmodels/custom_hub.go \
  apps/computer/local-daemon/internal/localmodels/kit_lifecycle.go \
  apps/computer/local-daemon/internal/localmodels/lifecycle_stop.go \
  apps/computer/local-daemon/internal/localmodels/installer_lock.go \
  apps/computer/local-daemon/internal/localmodels/kit_updater.go \
  apps/computer/local-daemon/internal/localmodels/kit_active.go \
  apps/computer/local-daemon/internal/localmodels/kit_manifest.go \
  apps/computer/local-daemon/internal/localmodels/tool_handle.go \
  apps/computer/local-daemon/cmd/linger-computer-daemon/main.go \
  packages/local-installation/src/local-models-lock.ts \
  packages/local-installation/src/localmodels-active.ts \
  packages/local-installation/src/localmodels-tool.ts \
  packages/local-installation/src/localmodels-computer.ts
```

## Running the Check

Run from the repository root:

```bash
python3 .agents/skills/localmodels-lifecycle/scripts/check.py
```

Run a single boundary or calibrate all single-guard mutants (in-memory only, never mutates the working tree):

```bash
python3 .agents/skills/localmodels-lifecycle/scripts/check.py --boundary library-download
python3 .agents/skills/localmodels-lifecycle/scripts/check.py --boundary kit-hotswap
python3 .agents/skills/localmodels-lifecycle/scripts/check.py --self-test
```

### Tool & Version Requirements

- **Python:** 3.10+ (standard library only; zero extra packages).
- **Java:** Java 11+ (`JAVA_HOME`, `PATH`, or `mise` installs under `~/.local/share/mise/installs/java`).
- **TLA+ Tools:** pinned `tla2tools.jar` **v1.7.4** (SHA-256 `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`), auto-discovered from `TLA2TOOLS_JAR`, `.local/formal-tools/tla2tools-1.7.4.jar`, or `mise` (`http-tla2tools` / `tla2tools`), or downloaded once to gitignored `.local/formal-tools/`.
- **Evidence output:** written only to gitignored `.local/formal/localmodels-lifecycle/run-*/`.

### Exit Codes & Interpreting Results

- **Exit `0`:** Every checked invariant passes in TLC. Use `/statechart` to visualize the state-transition graph when reviewing protocol changes.
- **Exit `1`:** TLC found at least one confirmed invariant violation on the current source (`Confirmed violations:` lists each failing invariant and its `tlc.out` log). Read the counterexample trace with `/statechart` and replay each step against the real code:
  - If every step is reachable in the real source, it is a **real bug** (keep the invariant intact and track or fix the product code separately).
  - Only update the TLA+ model if a step in the trace is provably unreachable in real code (a **modeling error**).
- **Exit `2`:** Operational tool error (missing Java, checksum mismatch, TLC failure) or **unmapped source drift** (`no longer matches the model mapping; review the skill`). Never treat exit `2` as pass or as a confirmed product bug; inspect the diff and sync via `/maintain-formal-verification-skill`.

---

## Boundary 1: Library Download, Cancel/Remove, `stopGen` Fence, Adopted Jobs & Standby-on-Restart

Model: [model/LibraryDownloadLifecycle.tla](model/LibraryDownloadLifecycle.tla) (`59,547` distinct states, depth `36` at sync commit).

### Covered Files & Functions

- `apps/computer/local-daemon/internal/localmodels/library.go`: `launchRefusalLocked`, `checkLaunchAllowed`, `enterPreLaunch`, `leavePreLaunch`, `reserveLaunch`, `beginStopAll`, `waitPreLaunch`, `refreshWithHook`, `finishRefreshLocked`, `preserveSupervisedDownloadsLocked`, `ActWithResult`, `runAction`, `startJob`, `startLibraryStream`, `launchJob`, `superviseJob`, `phaseStarted`, `applyProgressEvent`, `pollAdopted`, `applyDiskAdoptedJobs`, `isAdoptedJobLocked`, `persistStandbyResumeIfIdle`.
- `apps/computer/local-daemon/internal/localmodels/library_disk.go`: `hasDiskJobFile`, `hasAnyDiskJobFiles`.
- `apps/computer/local-daemon/internal/localmodels/custom_hub.go`: `ValidCustomFilePath`, `ValidCustomRepoID`, `ValidCustomRevision`, `parseCustomHubFailure`.
- `apps/computer/local-daemon/internal/localmodels/kit_lifecycle.go`: `isStandbyOnRestartID`, `isStandbyOnRestartRow`, `isStandbyOnRestartRecord`, `buildManagedRestoreRequest`.
- `apps/computer/local-daemon/internal/localmodels/lifecycle_stop.go`: `StopAll`, `resetStateAfterStop`, `WriteResumeLocalModels`, `ReadResumeLocalModels`, `filterResumableModelIDsWithSet`.

### Properties & Status at Sync Commit (`2b380423b`)

| Invariant                                    | Plain-English Property                                                                                                                                                                                                       | Harm if Violated                                                                                                                                                                                                  | Sync Status                                                               |
| -------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| `StopGenFencesPreLaunch`                     | Once `beginStopAll` advances `stopGen`, no in-flight pre-launch `startJob`/`startLibraryStream` goroutine leaves a running child or managed job past `waitPreLaunch`.                                                        | A download or load spawned concurrently with quit or stop leaks an orphan process that keeps GPU/disk busy after `StopAll`.                                                                                       | **PASS**                                                                  |
| `StopGenFencesRefreshCommit`                 | A `Refresh`/`refreshWithHook` read that started before `beginStopAll` never commits or publishes a pre-stop snapshot after `stopGen` advances.                                                                               | Post-stop UI and Pi catalogs snap back to stale loaded models that were already unloaded.                                                                                                                         | **PASS**                                                                  |
| `NoOrphanSupervisedJobAfterExit`             | Once a supervised download exits on any terminal event (`result`, `error`, or `CANCELLED`), `superviseJob` removes its `l.jobs` entry before refreshing so `ActionRemove` is never blocked by an orphan entry.               | Failed or cancelled downloads remain stuck in `l.jobs`, forcing `preserveSupervisedDownloadsLocked` to keep them downloading and blocking removal.                                                                | **PASS**                                                                  |
| `SupervisedDownloadNotOverwrittenByAdoption` | `isAdoptedJobLocked` and `applyDiskAdoptedJobs` skip models currently supervised in `l.jobs` and never revert terminal snapshot states back to `downloading`.                                                                | Disk polling fights live stream progress or resurrects a finished/failed download in the snapshot.                                                                                                                | **PASS**                                                                  |
| `StandbyModelsExcludedFromResume`            | Custom (`custom.*`) and locally imported (`local-*` / `StandbyOnRestart`) models are never written to `resume-models.json`, and loading one never clears an explicit empty `resume-models.json`.                             | App restart unexpectedly auto-loads heavy custom or externally imported models or re-enables fallback auto-loading of unloaded curated models.                                                                    | **PASS**                                                                  |
| `StopGenFencesPhaseStartedCommit`            | A `phaseStarted` library status read that began before `beginStopAll` must never commit a stale pre-stop loaded snapshot after `StopAll` begins or finishes `resetStateAfterStop`.                                           | A job's in-flight `phaseStarted` read overwrites `l.current` and `l.loaded` after `StopAll`, resurrecting unloaded models in the snapshot.                                                                        | **FAIL** (real code bug in `library.go:2827-2878`, tracked in `WHI-2161`) |
| `DynamicJobTrackedBeforeCancelOrAdopt`       | For `ActionCustomDownload` (`action.Model == ""`), once any `progress` event reveals a valid `jobModelID`, the job must be registered in `l.jobs[jobModelID]` even if an earlier progress event already answered the caller. | A custom download with a late-discovered `jobModelID` runs untracked outside `l.jobs`, breaking `ActionCancel` reconciliation, `preserveSupervisedDownloadsLocked`, `hasManagedWorkload`, and adoption exclusion. | **FAIL** (real code bug in `library.go:2652-2700`, tracked in `WHI-2161`) |

### Bounds & Assumptions (Boundary 1)

- **Models:** 2 models (`"preset"` curated and `"custom"` standby-on-restart).
- **Stop generations:** `MaxStopGen = 1` (covers one full `BeginStopAll` / `FinishStopAll` transition plus post-stop loads and commits).
- **Concurrency:** 1 active pre-launch slot, 1 active supervised download stream, 1 concurrent `Refresh`, 1 concurrent `phaseStarted`, 1 concurrent `ActionCancel`, plus `ActionRemove` and `pollAdopted`.
- **Assumptions:** `parseEvent` (`status.go:739-758`) accepts `progress` events regardless of whether `model` is populated; `StopAll` cancels `launchCtx` without cancelling `l.ctx`; `resetStateAfterStop` (`lifecycle_stop.go:1566-1635`) locks `publishMu` + `mu` without acquiring `refreshMu`.

---

## Boundary 2: Cross-Process Lock, Decoupled Kit Hot-Swap, Fail-Closed Host Checks, Rollback & Retirement

Model: [model/KitHotSwapLifecycle.tla](model/KitHotSwapLifecycle.tla) (`13,996` distinct states, depth `25` at sync commit).

### Covered Files & Functions

- `apps/computer/local-daemon/internal/localmodels/installer_lock.go`: `StartSettling`, `awaitSettled`, `awaitInstallerIdle`, `WaitForExistingInstallerLock`, `installerLockFileBusy`.
- `apps/computer/local-daemon/internal/localmodels/kit_updater.go`: `Apply`, `applyLocked`, `stageAndVerifyCandidate`, `activateStagedKit`, `commitActivationLocked`, `verifyLiveSwap`, `Rollback`, `commitRollbackLocked`, `acquireKitUpdateLock`, `lockOp`, `releaseOp`.
- `apps/computer/local-daemon/internal/localmodels/kit_active.go`: `WriteHostCompatRecord`, `ReadHostCompatRecord`, `WriteActiveKitRecord`, `ClearActiveKitRecord`, `ReadVerifiedActiveKit`, `WriteBundledKitRecord`, `ReadVerifiedBundledKit`, `resolveBundledBaseline`, `ResolveEffectiveKit`, `RecordRejectedKit`, `PruneUnusedKitDirs`.
- `apps/computer/local-daemon/internal/localmodels/kit_manifest.go`: `VerifyKitManifestV2`, `ValidateKitManifestCompatibility`.
- `apps/computer/local-daemon/internal/localmodels/tool_handle.go`: `Snapshot`, `SwapWithOrigin`, `RejectStartupKit`, `DeferInference`, `activate`.
- `apps/computer/local-daemon/cmd/linger-computer-daemon/main.go`: `reconcileStartupLocalModelsConfig`, startup `ResolveEffectiveKit`.
- `packages/local-installation/src/local-models-lock.ts`: `withLocalModelsLock`.
- `packages/local-installation/src/localmodels-active.ts`: `writeActiveKitRecord`, `clearActiveKitRecord`, `readVerifiedActiveKit`, `resolveEffectiveToolSource`.
- `packages/local-installation/src/localmodels-tool.ts`: `resolveToolForPrepare`, `installedPinnedTool`.
- `packages/local-installation/src/localmodels-computer.ts`: `localmodelsComputerTool`.

### Properties & Status at Sync Commit (`2b380423b`)

| Invariant                                        | Plain-English Property                                                                                                                                                               | Harm if Violated                                                                                                                                                | Sync Status                                          |
| ------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------- |
| `FailClosedHostVersionCheck`                     | A kit manifest whose `minDaemonVersion` or `minLingerVersion` fails (or is missing when required) is rejected and never activated on `ToolHandle`.                                   | An incompatible kit runs against an older Daemon or Desktop Shell, causing protocol mismatches or crashes.                                                      | **PASS**                                             |
| `VerifiedSignatureBeforeActivation`              | `ToolHandle` activates only a kit whose Ed25519 signature and on-disk `tool.json` checksum verify cleanly; tampered `active.json` falls back to the verified bundled baseline.       | A tampered or corrupted manifest/archive executes unverified Python code on the host.                                                                           | **PASS**                                             |
| `NoPruneReferencedKit`                           | `PruneUnusedKitDirs` never removes a kit directory referenced by `ToolHandle`, `active.json` (current or `previous`), `bundled.json`, or live inference launchers.                   | Deleting an in-use or rollback-target kit breaks running inference/voice sidecars or leaves rollback with a missing directory.                                  | **PASS**                                             |
| `RollbackConvergesToVerifiedKit`                 | Failed live verification in `Apply` and manual `Rollback` restore `ToolHandle` and `active.json` to a verified previous or bundled kit and record the failed kit in `rejected.json`. | A broken upgrade leaves the host stuck on a failing kit or loops re-applying the same broken release.                                                           | **PASS**                                             |
| `NoPrematureActiveRetireBeforeOvertakerVerified` | During a Shell upgrade where the new bundled kit overtakes `active.json`, `active.json` must not be deleted before the overtaking bundled kit is installed and verified on disk.     | If downloading or verifying the new bundled kit fails or crashes, deleting `active.json` early loses the verified active kit and downgrades or breaks the host. | **FAIL** (maps to in-flight PR `#2181` / `WHI-1328`) |
| `BundledRecordSyncedAcrossShellUpgrade`          | When a Shell upgrade installs a newer bundled baseline while an even newer `active.json` remains selected, `bundled.json` must update to the new bundled baseline.                   | `bundled.json` stays pinned to an obsolete pre-upgrade baseline, causing future rollbacks or retirements to revert to the wrong bundled version.                | **FAIL** (maps to in-flight PR `#2181` / `WHI-1328`) |

### Bounds & Assumptions (Boundary 2)

- **Kit version lattice:** 5 symbolic kits (`1` initial bundled on disk, `2` signed active override overtaken by Shell upgrade `3`, `3` Shell-upgraded bundled baseline, `4` signed active override newer than `3`, `5` bad candidate failing host version or Ed25519 checks).
- **Processes & locks:** 2 concurrent OS processes (`GoDaemon` holding `.kit-update.lock` during `Apply`/`Rollback` and waiting on `operation.sqlite` via `awaitInstallerIdle`; `NodeInstaller` holding `operation.sqlite` via `withLocalModelsLock` during bundled unpack while calling `resolveEffectiveToolSource` before unpack).
- **Assumptions:** Atomic JSON file replacement (`privatefs.WriteFile` / `atomicPrivate`) succeeds or leaves the previous file intact; Ed25519 cryptography is sound.

---

## Uncovered Scope & Pending Sync Targets

This skill deliberately bounds itself to the two state machines above. The following areas are **not** yet formally verified:

- **Multi-lock load / inference lease / idle-unload / engine hot-upgrade** (`EnsureLoaded`, `AcquireUse`, `sweepIdleModels`, `library_engine_upgrade.go` — earlier audit Boundary #2).
- **Online `Add model` Hub search, cross-origin redirects & gated token isolation** (`hub_search.go`, `use-add-model-flow.ts`, `add-model-probe.ts` — earlier audit Boundary #4).
- **`From this computer` local import, Relink & non-owner host-path redaction** (`local_import.go`, `handlers_local_models_import.go`, `runner-local-models-import.ts` — earlier audit Boundary #5).
- **Four-layer mixed-version capability negotiation** (Daemon, Agent Service, TeamHub, Web — earlier audit Boundary #6).
- **Python `localmodels` CLI internal disk cleanup** (e.g., 401 partial directory/job-file cleanup tracked in `WHI-2156`).

When the following in-flight PRs and issues merge into `main`, run `/maintain-formal-verification-skill` to re-verify covered code, flip resolved findings from `FAIL` to `PASS` where proven, and advance the sync commit:

- `WHI-2161` (expected to resolve `StopGenFencesPhaseStartedCommit` and `DynamicJobTrackedBeforeCancelOrAdopt` in `library.go`).
- PR `#2181` / `WHI-1328` (expected to resolve `NoPrematureActiveRetireBeforeOvertakerVerified` and `BundledRecordSyncedAcrossShellUpgrade`).
- PR `#2182` / `WHI-1328` (`LastAppliedAt` lifecycle & prerelease parsing).
- `WHI-2156` (gated custom download 401 cleanup & 409 remove guard).
- PR `#2178` (`WHI-2143`) and PR `#2179` (`WHI-2144`) (`Add model` / local import frontend & probe refinements).

See [references/source-mapping.md](references/source-mapping.md) for exact file SHA-256 digests, line anchors, and guard-to-constant bindings at the sync commit.
