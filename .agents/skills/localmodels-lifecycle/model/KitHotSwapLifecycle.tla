------------------------- MODULE KitHotSwapLifecycle -------------------------
(*
  Bounded formal model of cross-process localmodels Kit hot-swap, fail-closed
  host version checks, Ed25519 signature verification, rollback, Shell upgrade
  bundled.json synchronization, and safe kit directory retirement (Boundary 2).

  Grounded in origin/main (commit 2b380423b720639c50e674f0e26ed9c638c0d557):
    - apps/computer/local-daemon/internal/localmodels/installer_lock.go
      (StartSettling, awaitSettled, awaitInstallerIdle, WaitForExistingInstallerLock)
    - apps/computer/local-daemon/internal/localmodels/kit_updater.go
      (Apply, applyLocked, stageAndVerifyCandidate, activateStagedKit,
       commitActivationLocked, verifyLiveSwap, Rollback, commitRollbackLocked,
       acquireKitUpdateLock, lockOp, releaseOp)
    - apps/computer/local-daemon/internal/localmodels/kit_active.go
      (WriteHostCompatRecord, ReadHostCompatRecord, WriteActiveKitRecord,
       ClearActiveKitRecord, ReadVerifiedActiveKit, WriteBundledKitRecord,
       ReadVerifiedBundledKit, resolveBundledBaseline, ResolveEffectiveKit,
       RecordRejectedKit, PruneUnusedKitDirs)
    - apps/computer/local-daemon/internal/localmodels/kit_manifest.go
      (VerifyKitManifestV2, ValidateKitManifestCompatibility)
    - apps/computer/local-daemon/internal/localmodels/tool_handle.go
      (Snapshot, SwapWithOrigin, RejectStartupKit, DeferInference, activate)
    - apps/computer/local-daemon/cmd/linger-computer-daemon/main.go
      (reconcileStartupLocalModelsConfig, startup ResolveEffectiveKit)
    - packages/local-installation/src/local-models-lock.ts (withLocalModelsLock)
    - packages/local-installation/src/localmodels-active.ts
      (writeActiveKitRecord, clearActiveKitRecord, readVerifiedActiveKit,
       resolveEffectiveToolSource)
    - packages/local-installation/src/localmodels-tool.ts (resolveToolForPrepare)
    - packages/local-installation/src/localmodels-computer.ts (localmodelsComputerTool)

  Kit version ordering modeled:
    1 = initial bundled baseline (verified on disk)
    2 = signed active hot-swap kit (newer than 1, overtaken by Shell upgrade 3)
    3 = Shell-upgraded bundled baseline (newer than 2, older than 4)
    4 = newer signed active hot-swap kit (newer than Shell upgrade 3)
    5 = bad candidate kit (fails minDaemonVersion/minLingerVersion or Ed25519 signature)
*)
EXTENDS Naturals

CONSTANTS
    FailClosedHostVersionGuard,
    Ed25519VerifyBeforeSwapGuard,
    PruneProtectRefsGuard,
    RollbackRestoreAndRejectGuard,
    VerifyOvertakerBeforeRetireGuard,
    SyncBundledRecordOnActiveOriginGuard

Kits == 1..5

VARIABLES
    onDisk,
    activeRec,
    activePrev,
    activeSigOK,
    activeHostOK,
    bundledRec,
    shellBundled,
    rejected,
    kitLock,
    installerLock,
    toolVer,
    toolOrigin,
    liveRefs,
    applyPhase,
    applyCand,
    applyPrevActive,
    applyPrevTool,
    applyPrevOrigin,
    activatedIncompatibleHost,
    activatedUnverifiedSig,
    prunedReferencedKit,
    rollbackLeftUnverified,
    prematureActiveRetire,
    bundledRecordStaleAfterShellUpgrade

vars == <<
    onDisk, activeRec, activePrev, activeSigOK, activeHostOK,
    bundledRec, shellBundled, rejected, kitLock, installerLock,
    toolVer, toolOrigin, liveRefs,
    applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
    activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
    rollbackLeftUnverified, prematureActiveRetire,
    bundledRecordStaleAfterShellUpgrade
>>

TypeOK ==
    /\ onDisk \subseteq Kits
    /\ activeRec \in 0..5
    /\ activePrev \in 0..5
    /\ activeSigOK \in BOOLEAN
    /\ activeHostOK \in BOOLEAN
    /\ bundledRec \in 0..5
    /\ shellBundled \in {1, 3}
    /\ rejected \subseteq Kits
    /\ kitLock \in BOOLEAN
    /\ installerLock \in BOOLEAN
    /\ toolVer \in Kits
    /\ toolOrigin \in {"bundled", "active"}
    /\ liveRefs \subseteq Kits
    /\ applyPhase \in {"idle", "staged", "written"}
    /\ applyCand \in 0..5
    /\ applyPrevActive \in 0..5
    /\ applyPrevTool \in Kits
    /\ applyPrevOrigin \in {"bundled", "active"}
    /\ activatedIncompatibleHost \in BOOLEAN
    /\ activatedUnverifiedSig \in BOOLEAN
    /\ prunedReferencedKit \in BOOLEAN
    /\ rollbackLeftUnverified \in BOOLEAN
    /\ prematureActiveRetire \in BOOLEAN
    /\ bundledRecordStaleAfterShellUpgrade \in BOOLEAN

Init ==
    /\ onDisk = {1}
    /\ activeRec = 0
    /\ activePrev = 0
    /\ activeSigOK = TRUE
    /\ activeHostOK = TRUE
    /\ bundledRec = 1
    /\ shellBundled = 1
    /\ rejected = {}
    /\ kitLock = FALSE
    /\ installerLock = FALSE
    /\ toolVer = 1
    /\ toolOrigin = "bundled"
    /\ liveRefs = {1}
    /\ applyPhase = "idle"
    /\ applyCand = 0
    /\ applyPrevActive = 0
    /\ applyPrevTool = 1
    /\ applyPrevOrigin = "bundled"
    /\ activatedIncompatibleHost = FALSE
    /\ activatedUnverifiedSig = FALSE
    /\ prunedReferencedKit = FALSE
    /\ rollbackLeftUnverified = FALSE
    /\ prematureActiveRetire = FALSE
    /\ bundledRecordStaleAfterShellUpgrade = FALSE

\* Go Daemon: KitUpdater.applyLocked -> stageAndVerifyCandidate for a verified signed kit (v2 or v4)
\* (kit_updater.go:1271-1474, acquireKitUpdateLock :2995).
DaemonApplyStageGood(cand) ==
    /\ applyPhase = "idle"
    /\ ~kitLock
    /\ cand \in {2, 4}
    /\ cand \notin rejected
    /\ cand > toolVer
    /\ kitLock' = TRUE
    /\ onDisk' = onDisk \cup {cand}
    /\ applyPhase' = "staged"
    /\ applyCand' = cand
    /\ UNCHANGED <<
        activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, installerLock,
        toolVer, toolOrigin, liveRefs,
        applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: KitUpdater.Check / VerifyKitManifestV2 / ValidateKitManifestCompatibility
\* confronting a bad candidate v5 (incompatible minDaemonVersion/minLingerVersion or invalid Ed25519 signature)
\* (kit_manifest.go:380-405, 580-683).
DaemonCheckBadCandidate(badKind) ==
    /\ applyPhase = "idle"
    /\ ~kitLock
    /\ badKind \in {"host_incompat", "bad_sig"}
    /\ IF badKind = "host_incompat"
       THEN IF FailClosedHostVersionGuard
            THEN UNCHANGED <<
                onDisk, toolVer, toolOrigin, activatedIncompatibleHost, activatedUnverifiedSig
                >>
            ELSE /\ activatedIncompatibleHost' = TRUE
                 /\ onDisk' = onDisk \cup {5}
                 /\ toolVer' = 5
                 /\ toolOrigin' = "active"
                 /\ UNCHANGED activatedUnverifiedSig
       ELSE IF Ed25519VerifyBeforeSwapGuard
            THEN UNCHANGED <<
                onDisk, toolVer, toolOrigin, activatedIncompatibleHost, activatedUnverifiedSig
                >>
            ELSE /\ activatedUnverifiedSig' = TRUE
                 /\ onDisk' = onDisk \cup {5}
                 /\ toolVer' = 5
                 /\ toolOrigin' = "active"
                 /\ UNCHANGED activatedIncompatibleHost
    /\ UNCHANGED <<
        activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, kitLock, installerLock,
        liveRefs, applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        prunedReferencedKit, rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: KitUpdater.commitActivationLocked writes bundled.json (first bundled->active swap)
\* and active.json before verifyLiveSwap (kit_updater.go:1615-1665).
DaemonApplyWriteActive ==
    /\ applyPhase = "staged"
    /\ kitLock
    /\ bundledRec' = IF activeRec = 0 /\ toolOrigin = "bundled" THEN toolVer ELSE bundledRec
    /\ applyPrevActive' = activeRec
    /\ applyPrevTool' = toolVer
    /\ applyPrevOrigin' = toolOrigin
    /\ activeRec' = applyCand
    /\ activePrev' = activeRec
    /\ activeSigOK' = TRUE
    /\ activeHostOK' = TRUE
    /\ applyPhase' = "written"
    /\ UNCHANGED <<
        onDisk, shellBundled, rejected, kitLock, installerLock,
        toolVer, toolOrigin, liveRefs, applyCand,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: verifyLiveSwap succeeds -> ToolHandle.SwapWithOrigin + release .kit-update.lock
\* (kit_updater.go:1674-1840, tool_handle.go:114).
DaemonApplyLiveVerifyPass ==
    /\ applyPhase = "written"
    /\ kitLock
    /\ toolVer' = applyCand
    /\ toolOrigin' = "active"
    /\ liveRefs' = liveRefs \cup {applyCand}
    /\ kitLock' = FALSE
    /\ applyPhase' = "idle"
    /\ applyCand' = 0
    /\ UNCHANGED <<
        onDisk, activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, installerLock,
        applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: verifyLiveSwap fails -> rollbackActivation restores active.json, ToolHandle,
\* and records candidate in rejected.json (kit_updater.go:1702-1772).
DaemonApplyLiveVerifyFail ==
    /\ applyPhase = "written"
    /\ kitLock
    /\ kitLock' = FALSE
    /\ applyPhase' = "idle"
    /\ applyCand' = 0
    /\ IF RollbackRestoreAndRejectGuard
       THEN /\ activeRec' = applyPrevActive
            /\ activePrev' = 0
            /\ toolVer' = applyPrevTool
            /\ toolOrigin' = applyPrevOrigin
            /\ rejected' = rejected \cup {applyCand}
            /\ UNCHANGED rollbackLeftUnverified
       ELSE /\ rollbackLeftUnverified' = TRUE
            /\ UNCHANGED <<activeRec, activePrev, toolVer, toolOrigin, rejected>>
    /\ UNCHANGED <<
        onDisk, activeSigOK, activeHostOK, bundledRec, shellBundled,
        installerLock, liveRefs, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        prematureActiveRetire, bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: KitUpdater.Rollback -> commitRollbackLocked (kit_updater.go:1970-2175).
DaemonManualRollback ==
    /\ applyPhase = "idle"
    /\ ~kitLock
    /\ activeRec \in {2, 4}
    /\ toolOrigin = "active"
    /\ LET hasPrev == activePrev # 0 /\ activePrev \in onDisk
           target == IF hasPrev THEN activePrev
                     ELSE IF bundledRec # 0 /\ bundledRec \in onDisk THEN bundledRec
                     ELSE IF shellBundled \in onDisk THEN shellBundled
                     ELSE 0
       IN /\ target # 0
          /\ IF RollbackRestoreAndRejectGuard
             THEN /\ toolVer' = target
                  /\ toolOrigin' = IF hasPrev THEN "active" ELSE "bundled"
                  /\ activeRec' = IF hasPrev THEN activePrev ELSE 0
                  /\ activePrev' = 0
                  /\ rejected' = rejected \cup {activeRec}
                  /\ UNCHANGED rollbackLeftUnverified
             ELSE /\ activeRec' = 0
                  /\ rollbackLeftUnverified' = TRUE
                  /\ UNCHANGED <<toolVer, toolOrigin, activePrev, rejected>>
    /\ UNCHANGED <<
        onDisk, activeSigOK, activeHostOK, bundledRec, shellBundled,
        kitLock, installerLock, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        prematureActiveRetire, bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon: PruneUnusedKitDirs (kit_active.go:1162-1273).
\* Protects ToolHandle active kit, active.json active & previous, bundled.json, and live launcher refs.
DaemonPruneUnusedKit(k) ==
    /\ applyPhase = "idle"
    /\ k \in onDisk
    /\ LET protected == {toolVer} \cup liveRefs \cup ({activeRec, activePrev, bundledRec} \ {0})
       IN IF PruneProtectRefsGuard
          THEN /\ k \notin protected
               /\ onDisk' = onDisk \ {k}
               /\ UNCHANGED prunedReferencedKit
          ELSE /\ onDisk' = onDisk \ {k}
               /\ prunedReferencedKit' = (prunedReferencedKit \/ (k \in protected))
    /\ UNCHANGED <<
        activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, kitLock, installerLock,
        toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Desktop Shell upgrades its shipped bundled pin from v1 to v3 (v3 is not yet unpacked on disk).
DesktopShellUpgradeAnnounce ==
    /\ shellBundled = 1
    /\ shellBundled' = 3
    /\ UNCHANGED <<
        onDisk, activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, rejected, kitLock, installerLock,
        toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Node Installer acquires operation.sqlite via withLocalModelsLock before staging/unpacking bundled v3
\* (packages/local-installation/src/local-models-lock.ts:37, installer_lock.go:108).
NodeInstallerAcquireLock ==
    /\ ~installerLock
    /\ shellBundled = 3
    /\ 3 \notin onDisk
    /\ installerLock' = TRUE
    /\ UNCHANGED <<
        onDisk, activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, kitLock,
        toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Node Installer finishes downloading and verifying bundled v3 onto disk under withLocalModelsLock
\* and releases operation.sqlite (packages/local-installation/src/local-models-lock.ts:37, localmodels-tool.ts).
NodeInstallerUnpackBundledV3 ==
    /\ installerLock
    /\ shellBundled = 3
    /\ 3 \notin onDisk
    /\ onDisk' = onDisk \cup {3}
    /\ installerLock' = FALSE
    /\ UNCHANGED <<
        activeRec, activePrev, activeSigOK, activeHostOK,
        bundledRec, shellBundled, rejected, kitLock,
        toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

\* Node Installer: resolveEffectiveToolSource(..., { retireStale: true }) called by
\* resolveToolForPrepare (localmodels-tool.ts:907) and localmodelsComputerTool (localmodels-computer.ts:79)
\* BEFORE installing/verifying the overtaking bundled v3 on disk (localmodels-active.ts:2376-2392).
NodeInstallerResolveOvertake ==
    /\ shellBundled = 3
    /\ activeRec \in {1, 2, 3}
    /\ activeRec <= shellBundled
    /\ IF VerifyOvertakerBeforeRetireGuard
       THEN IF shellBundled \in onDisk
            THEN /\ activeRec' = 0
                 /\ activePrev' = 0
                 /\ UNCHANGED prematureActiveRetire
            ELSE UNCHANGED <<activeRec, activePrev, prematureActiveRetire>>
       ELSE /\ activeRec' = 0
            /\ activePrev' = 0
            /\ prematureActiveRetire' = (prematureActiveRetire \/ (shellBundled \notin onDisk))
    /\ UNCHANGED <<
        onDisk, activeSigOK, activeHostOK, bundledRec, shellBundled,
        rejected, kitLock, installerLock, toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, bundledRecordStaleAfterShellUpgrade
        >>

\* Go Daemon startup: awaitInstallerIdle (~installerLock) + ResolveEffectiveKit +
\* reconcileStartupLocalModelsConfig (installer_lock.go:108, kit_active.go:910-1013,
\* cmd/linger-computer-daemon/main.go:1500-1524, 2337).
DaemonStartupReconcile ==
    /\ applyPhase = "idle"
    /\ ~kitLock
    /\ ~installerLock
    /\ shellBundled \in onDisk
    /\ LET sigPass == activeSigOK \/ ~Ed25519VerifyBeforeSwapGuard
           hostPass == activeHostOK \/ ~FailClosedHostVersionGuard
       IN IF activeRec # 0 /\ activeRec \in onDisk /\ sigPass /\ hostPass /\ activeRec > shellBundled
          THEN \* Origin = KitOriginActive (active_newer)
               /\ toolVer' = activeRec
               /\ toolOrigin' = "active"
               /\ liveRefs' = {activeRec}
               /\ activatedUnverifiedSig' = (activatedUnverifiedSig \/ ~activeSigOK)
               /\ activatedIncompatibleHost' = (activatedIncompatibleHost \/ ~activeHostOK)
               /\ IF bundledRec # shellBundled
                  THEN IF SyncBundledRecordOnActiveOriginGuard
                       THEN /\ bundledRec' = shellBundled
                            /\ UNCHANGED bundledRecordStaleAfterShellUpgrade
                       ELSE /\ bundledRecordStaleAfterShellUpgrade' = TRUE
                            /\ UNCHANGED bundledRec
                  ELSE UNCHANGED <<bundledRec, bundledRecordStaleAfterShellUpgrade>>
          ELSE \* Origin = KitOriginBundled (no active, incompatible/unverified active, or bundled overtook active)
               /\ toolVer' = shellBundled
               /\ toolOrigin' = "bundled"
               /\ liveRefs' = {shellBundled}
               /\ bundledRec' = shellBundled
               /\ UNCHANGED <<
                    activatedUnverifiedSig, activatedIncompatibleHost,
                    bundledRecordStaleAfterShellUpgrade
                    >>
    /\ UNCHANGED <<
        onDisk, activeRec, activePrev, activeSigOK, activeHostOK,
        shellBundled, rejected, kitLock, installerLock,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        prunedReferencedKit, rollbackLeftUnverified, prematureActiveRetire
        >>

\* Fault injection: active.json on disk is corrupted (bad signature) or host version becomes incompatible
\* before a crash-restart; Daemon startup must fail closed to verified bundled kit.
ActiveRecordBecomesUnverified(fault) ==
    /\ applyPhase = "idle"
    /\ activeRec \in {2, 4}
    /\ fault \in {"bad_sig", "host_incompat"}
    /\ IF fault = "bad_sig"
       THEN /\ activeSigOK' = FALSE
            /\ UNCHANGED activeHostOK
       ELSE /\ activeHostOK' = FALSE
            /\ UNCHANGED activeSigOK
    /\ UNCHANGED <<
        onDisk, activeRec, activePrev, bundledRec, shellBundled,
        rejected, kitLock, installerLock, toolVer, toolOrigin, liveRefs,
        applyPhase, applyCand, applyPrevActive, applyPrevTool, applyPrevOrigin,
        activatedIncompatibleHost, activatedUnverifiedSig, prunedReferencedKit,
        rollbackLeftUnverified, prematureActiveRetire,
        bundledRecordStaleAfterShellUpgrade
        >>

Next ==
    \/ \E c \in {2, 4} : DaemonApplyStageGood(c)
    \/ \E b \in {"host_incompat", "bad_sig"} : DaemonCheckBadCandidate(b)
    \/ DaemonApplyWriteActive
    \/ DaemonApplyLiveVerifyPass
    \/ DaemonApplyLiveVerifyFail
    \/ DaemonManualRollback
    \/ \E k \in Kits : DaemonPruneUnusedKit(k)
    \/ DesktopShellUpgradeAnnounce
    \/ NodeInstallerAcquireLock
    \/ NodeInstallerUnpackBundledV3
    \/ NodeInstallerResolveOvertake
    \/ DaemonStartupReconcile
    \/ \E f \in {"bad_sig", "host_incompat"} : ActiveRecordBecomesUnverified(f)

Spec == Init /\ [][Next]_vars

\* --- Safety Invariants ---

FailClosedHostVersionCheck == ~activatedIncompatibleHost

VerifiedSignatureBeforeActivation == ~activatedUnverifiedSig

NoPruneReferencedKit == ~prunedReferencedKit

RollbackConvergesToVerifiedKit == ~rollbackLeftUnverified

NoPrematureActiveRetireBeforeOvertakerVerified == ~prematureActiveRetire

BundledRecordSyncedAcrossShellUpgrade == ~bundledRecordStaleAfterShellUpgrade

===============================================================================
