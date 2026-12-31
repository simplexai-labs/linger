# Source Mapping & Baseline Anchor

- **Sync commit:** `2b380423b720639c50e674f0e26ed9c638c0d557`
- **Pinned TLC version:** `tla2tools.jar` v1.7.4 (SHA-256 `936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`)

## Covered File Digests (SHA-256 at Sync Commit)

| File                                                                | SHA-256                                                            | Boundary   |
| ------------------------------------------------------------------- | ------------------------------------------------------------------ | ---------- |
| `apps/computer/local-daemon/internal/localmodels/library.go`        | `5e8b9e2ddf53d7bcbdc4243e26fbc2af6fdd9c956ed5bea9885e1a1c57e7b192` | Boundary 1 |
| `apps/computer/local-daemon/internal/localmodels/library_disk.go`   | `59f9dc62eb7feef14f691efbe8a64d30072e1c6ed8c351833d4a89bdb44723d6` | Boundary 1 |
| `apps/computer/local-daemon/internal/localmodels/custom_hub.go`     | `b9e79760ca85ea587182351eb94aff7faf71f711db990b88d1fb5e395fc7493d` | Boundary 1 |
| `apps/computer/local-daemon/internal/localmodels/kit_lifecycle.go`  | `9866b2017af43870292229b4d31cb0065ff0168268249e81cdc841ff5788f717` | Boundary 1 |
| `apps/computer/local-daemon/internal/localmodels/lifecycle_stop.go` | `ec9bac6995e28b9fc2a9b7a8320b5a429bde0ecdc7b81a691dbf563ca35fa090` | Boundary 1 |
| `apps/computer/local-daemon/internal/localmodels/installer_lock.go` | `fe8f94024f24f9d1fb3601c074445e45a56c1e8b92a7e4dfb811de9ea448c251` | Boundary 2 |
| `apps/computer/local-daemon/internal/localmodels/kit_updater.go`    | `870085db76dae9236200a1a1290a150de23825ef8a89f6dfc1d327e020fa4f54` | Boundary 2 |
| `apps/computer/local-daemon/internal/localmodels/kit_active.go`     | `48c4703302dee06f8ba264bdbef4d6d68826544c4ee23aeaf670a8fa28c4ae3a` | Boundary 2 |
| `apps/computer/local-daemon/internal/localmodels/kit_manifest.go`   | `eca31b59a8a9a2f4ebc16a96c8c515f86c4c60a29f5d950545a54307da50dc81` | Boundary 2 |
| `apps/computer/local-daemon/internal/localmodels/tool_handle.go`    | `ee604eb9c513a5b4b9380677a36de3fff04b32af91c5d810f2972e3a84a091ae` | Boundary 2 |
| `apps/computer/local-daemon/cmd/linger-computer-daemon/main.go`     | `48d1c937e095c9bbc7c7a554e1071cefb648eec50d19c951c9b23e8886797048` | Boundary 2 |
| `packages/local-installation/src/local-models-lock.ts`              | `95a3a941eccbe74911ad515224805e21a03532cdf231ac49d976a1446ec18f2e` | Boundary 2 |
| `packages/local-installation/src/localmodels-active.ts`             | `1ec5e66317dc454d9fb8485d5d75cbb224dbc3628570be08ae67448dae80a3e8` | Boundary 2 |
| `packages/local-installation/src/localmodels-tool.ts`               | `a51da5eca268befb4205efbeeedf0e13711c74fb15044d8a6fac8e650f056a67` | Boundary 2 |
| `packages/local-installation/src/localmodels-computer.ts`           | `fea4248117aed2dc9f6d964c4ce7083295f1fd6b1e52affe3f90332923e3d363` | Boundary 2 |

## Guard Constant Bindings

### Boundary 1 (`LibraryDownloadLifecycle.tla`)

| Constant                          | Baseline Value | Anchored Code Location                                                                                        | Guarded Invariant                            |
| --------------------------------- | -------------- | ------------------------------------------------------------------------------------------------------------- | -------------------------------------------- |
| `PreLaunchStopGenGuard`           | `TRUE`         | `library.go:554-563, 601-609, 2466, 2531` (`launchRefusalLocked`, `reserveLaunch`, `checkLaunchAllowed`)      | `StopGenFencesPreLaunch`                     |
| `RefreshStopGenGuard`             | `TRUE`         | `library.go:1235, 1332, 1360, 1421` (`refreshWithHook`, `finishRefreshLocked`)                                | `StopGenFencesRefreshCommit`                 |
| `DeleteJobOnExitGuard`            | `TRUE`         | `library.go:2769-2771, 2225-2227` (`superviseJob` cleanup, `runAction` cancel reconciliation)                 | `NoOrphanSupervisedJobAfterExit`             |
| `AdoptedSkipsSupervisedGuard`     | `TRUE`         | `library.go:3159-3165, 3207-3209, 3284-3292` (`applyDiskAdoptedJobs`, `isAdoptedJobLocked`)                   | `SupervisedDownloadNotOverwrittenByAdoption` |
| `StandbyResumeFilterGuard`        | `TRUE`         | `lifecycle_stop.go:155-177, 540-555`, `kit_lifecycle.go:83-100, 151-165`, `library.go:2784-2805`              | `StandbyModelsExcludedFromResume`            |
| `PhaseStartedStopGenGuard`        | `FALSE`        | `library.go:2827-2878` (`phaseStarted` lacks `stopGen` / `stoppingCount` check before committing `l.current`) | `StopGenFencesPhaseStartedCommit`            |
| `DynamicJobRegisterOnLateIDGuard` | `FALSE`        | `library.go:2652-2700` (`superviseJob` only registers `l.jobs[jobModelID]` inside `if !answered`)             | `DynamicJobTrackedBeforeCancelOrAdopt`       |

### Boundary 2 (`KitHotSwapLifecycle.tla`)

| Constant                               | Baseline Value | Anchored Code Location                                                                                                             | Guarded Invariant                                |
| -------------------------------------- | -------------- | ---------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------ |
| `FailClosedHostVersionGuard`           | `TRUE`         | `kit_manifest.go:621-683`, `localmodels-active.ts:1255-1315` (`ValidateKitManifestCompatibility`)                                  | `FailClosedHostVersionCheck`                     |
| `Ed25519VerifyBeforeSwapGuard`         | `TRUE`         | `kit_manifest.go:380-405`, `kit_active.go:491-542`, `localmodels-active.ts:1905-2025`                                              | `VerifiedSignatureBeforeActivation`              |
| `PruneProtectRefsGuard`                | `TRUE`         | `kit_active.go:1162-1273` (`PruneUnusedKitDirs`, `collectActiveRecordRefs`, `collectBundledRecordRefs`, `collectLiveLauncherRefs`) | `NoPruneReferencedKit`                           |
| `RollbackRestoreAndRejectGuard`        | `TRUE`         | `kit_updater.go:1702-1772, 2009-2175` (`rollbackActivation`, `commitRollbackLocked`, `RecordRejectedKit`)                          | `RollbackConvergesToVerifiedKit`                 |
| `VerifyOvertakerBeforeRetireGuard`     | `FALSE`        | `localmodels-active.ts:2376-2392`, `localmodels-tool.ts:907`, `localmodels-computer.ts:79`                                         | `NoPrematureActiveRetireBeforeOvertakerVerified` |
| `SyncBundledRecordOnActiveOriginGuard` | `FALSE`        | `cmd/linger-computer-daemon/main.go:1513-1522` (`reconcileStartupLocalModelsConfig`)                                               | `BundledRecordSyncedAcrossShellUpgrade`          |
