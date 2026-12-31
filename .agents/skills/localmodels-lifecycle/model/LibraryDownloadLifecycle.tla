----------------------- MODULE LibraryDownloadLifecycle -----------------------
(*
  Bounded formal model of Linger Computer Daemon localmodels Library download
  and lifecycle state machine (Boundary 1).

  Grounded in origin/main (commit 2b380423b720639c50e674f0e26ed9c638c0d557):
    - apps/computer/local-daemon/internal/localmodels/library.go
      (enterPreLaunch, reserveLaunch, checkLaunchAllowed, beginStopAll,
       waitPreLaunch, startJob, startLibraryStream, launchJob, superviseJob,
       phaseStarted, applyProgressEvent, preserveSupervisedDownloadsLocked,
       refreshWithHook, finishRefreshLocked, runAction, pollAdopted,
       applyDiskAdoptedJobs, isAdoptedJobLocked)
    - apps/computer/local-daemon/internal/localmodels/library_disk.go
      (hasDiskJobFile, hasAnyDiskJobFiles)
    - apps/computer/local-daemon/internal/localmodels/custom_hub.go
      (ValidCustomFilePath, ValidCustomRepoID, ValidCustomRevision)
    - apps/computer/local-daemon/internal/localmodels/kit_lifecycle.go
      (isStandbyOnRestartID, isStandbyOnRestartRow, isStandbyOnRestartRecord,
       buildManagedRestoreRequest)
    - apps/computer/local-daemon/internal/localmodels/lifecycle_stop.go
      (StopAll, resetStateAfterStop, WriteResumeLocalModels,
       ReadResumeLocalModels, filterResumableModelIDs)
*)
EXTENDS Naturals

CONSTANTS
    PreLaunchStopGenGuard,
    RefreshStopGenGuard,
    DeleteJobOnExitGuard,
    AdoptedSkipsSupervisedGuard,
    StandbyResumeFilterGuard,
    PhaseStartedStopGenGuard,
    DynamicJobRegisterOnLateIDGuard

Models == {"preset", "custom"}
MaxStopGen == 1

VARIABLES
    stopGen,
    stopping,
    activePreLaunch,
    prePhase,
    preGen,
    preKind,
    supPhase,
    supKind,
    supModel,
    supAnswered,
    supAccepted,
    supCancelled,
    jobs,
    snapState,
    refreshPhase,
    refreshStartGen,
    refreshSawLoaded,
    phaseStartPhase,
    phaseStartGen,
    phaseStartSawLoaded,
    diskJob,
    cancelPhase,
    cancelTarget,
    cancelSawJob,
    resumeModels,
    resumeExplicitEmpty,
    leakedPreLaunchChild,
    staleRefreshCommitted,
    stalePhaseStartedCommitted,
    removeBlockedByOrphanJob,
    adoptedOverwroteSupervised,
    standbyClearedEmptyResume,
    untrackedDynamicJob

vars == <<
    stopGen, stopping, activePreLaunch,
    prePhase, preGen, preKind,
    supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
    jobs, snapState,
    refreshPhase, refreshStartGen, refreshSawLoaded,
    phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
    diskJob, cancelPhase, cancelTarget, cancelSawJob,
    resumeModels, resumeExplicitEmpty,
    leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
    removeBlockedByOrphanJob, adoptedOverwroteSupervised,
    standbyClearedEmptyResume, untrackedDynamicJob
>>

TypeOK ==
    /\ stopGen \in 0..MaxStopGen
    /\ stopping \in BOOLEAN
    /\ activePreLaunch \in 0..1
    /\ prePhase \in {"idle", "entered", "spawned"}
    /\ preGen \in 0..MaxStopGen
    /\ preKind \in {"none", "preset_dl", "custom_dl"}
    /\ supPhase \in {"idle", "running"}
    /\ supKind \in {"none", "preset_dl", "custom_dl"}
    /\ supModel \in {"none", "preset", "custom"}
    /\ supAnswered \in BOOLEAN
    /\ supAccepted \in BOOLEAN
    /\ supCancelled \in BOOLEAN
    /\ jobs \subseteq Models
    /\ snapState \in [Models -> {"absent", "downloading", "idle", "loaded", "failed"}]
    /\ refreshPhase \in {"idle", "reading"}
    /\ refreshStartGen \in 0..MaxStopGen
    /\ refreshSawLoaded \in BOOLEAN
    /\ phaseStartPhase \in {"idle", "reading"}
    /\ phaseStartGen \in 0..MaxStopGen
    /\ phaseStartSawLoaded \in BOOLEAN
    /\ diskJob \in [Models -> {"none", "active"}]
    /\ cancelPhase \in {"idle", "captured"}
    /\ cancelTarget \in {"none", "preset", "custom"}
    /\ cancelSawJob \in BOOLEAN
    /\ resumeModels \subseteq Models
    /\ resumeExplicitEmpty \in BOOLEAN
    /\ leakedPreLaunchChild \in BOOLEAN
    /\ staleRefreshCommitted \in BOOLEAN
    /\ stalePhaseStartedCommitted \in BOOLEAN
    /\ removeBlockedByOrphanJob \in BOOLEAN
    /\ adoptedOverwroteSupervised \in BOOLEAN
    /\ standbyClearedEmptyResume \in BOOLEAN
    /\ untrackedDynamicJob \in BOOLEAN

Init ==
    /\ stopGen = 0
    /\ stopping = FALSE
    /\ activePreLaunch = 0
    /\ prePhase = "idle"
    /\ preGen = 0
    /\ preKind = "none"
    /\ supPhase = "idle"
    /\ supKind = "none"
    /\ supModel = "none"
    /\ supAnswered = FALSE
    /\ supAccepted = FALSE
    /\ supCancelled = FALSE
    /\ jobs = {}
    /\ snapState = [m \in Models |-> IF m = "preset" THEN "loaded" ELSE "absent"]
    /\ refreshPhase = "idle"
    /\ refreshStartGen = 0
    /\ refreshSawLoaded = FALSE
    /\ phaseStartPhase = "idle"
    /\ phaseStartGen = 0
    /\ phaseStartSawLoaded = FALSE
    /\ diskJob = [m \in Models |-> "none"]
    /\ cancelPhase = "idle"
    /\ cancelTarget = "none"
    /\ cancelSawJob = FALSE
    /\ resumeModels = {}
    /\ resumeExplicitEmpty = FALSE
    /\ leakedPreLaunchChild = FALSE
    /\ staleRefreshCommitted = FALSE
    /\ stalePhaseStartedCommitted = FALSE
    /\ removeBlockedByOrphanJob = FALSE
    /\ adoptedOverwroteSupervised = FALSE
    /\ standbyClearedEmptyResume = FALSE
    /\ untrackedDynamicJob = FALSE

\* Library.enterPreLaunch (library.go:572-590) called by startJob (library.go:2432).
EnterPreLaunch(kind) ==
    /\ prePhase = "idle"
    /\ supPhase = "idle"
    /\ ~stopping
    /\ kind \in {"preset_dl", "custom_dl"}
    /\ (kind = "preset_dl" => snapState["preset"] = "absent")
    /\ (kind = "custom_dl" => snapState["custom"] \in {"absent", "failed"})
    /\ prePhase' = "entered"
    /\ preGen' = stopGen
    /\ preKind' = kind
    /\ activePreLaunch' = 1
    /\ UNCHANGED <<
        stopGen, stopping,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.startLibraryStream: reserveLaunch + cmd.Start / client.startJob (library.go:2466-2530).
ReserveAndSpawn ==
    /\ prePhase = "entered"
    /\ IF PreLaunchStopGenGuard /\ (stopping \/ stopGen # preGen)
       THEN /\ prePhase' = "idle"
            /\ preKind' = "none"
            /\ activePreLaunch' = 0
       ELSE /\ prePhase' = "spawned"
            /\ UNCHANGED <<preKind, activePreLaunch>>
    /\ UNCHANGED <<
        stopGen, stopping, preGen,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.startLibraryStream post-start checkLaunchAllowed + launchJob -> readKitEvents + leavePreLaunch
\* (library.go:2441, 2497, 2531-2578).
PostSpawnCheckAndSupervise ==
    /\ prePhase = "spawned"
    /\ prePhase' = "idle"
    /\ preKind' = "none"
    /\ activePreLaunch' = 0
    /\ IF stopping \/ stopGen # preGen
       THEN IF PreLaunchStopGenGuard
            THEN UNCHANGED <<
                supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
                leakedPreLaunchChild
                >>
            ELSE /\ leakedPreLaunchChild' = TRUE
                 /\ UNCHANGED <<
                    supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled
                    >>
       ELSE /\ supPhase' = "running"
            /\ supKind' = preKind
            /\ supModel' = IF preKind = "preset_dl" THEN "preset" ELSE "none"
            /\ supAnswered' = FALSE
            /\ supAccepted' = FALSE
            /\ supCancelled' = FALSE
            /\ UNCHANGED leakedPreLaunchChild
    /\ UNCHANGED <<
        stopGen, stopping, preGen,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.superviseJob first progress event carrying a valid model ID (library.go:2686-2710).
SuperviseFirstProgressWithID ==
    /\ supPhase = "running"
    /\ ~supAnswered
    /\ LET m == IF supModel = "none" THEN "custom" ELSE supModel
       IN /\ supModel' = m
          /\ supAnswered' = TRUE
          /\ supAccepted' = TRUE
          /\ jobs' = jobs \cup {m}
          /\ diskJob' = [diskJob EXCEPT ![m] = "active"]
          /\ snapState' = [snapState EXCEPT ![m] = "downloading"]
          /\ IF phaseStartPhase = "idle"
             THEN /\ phaseStartPhase' = "reading"
                  /\ phaseStartGen' = stopGen
                  /\ phaseStartSawLoaded' = (snapState["preset"] = "loaded")
             ELSE UNCHANGED <<phaseStartPhase, phaseStartGen, phaseStartSawLoaded>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supCancelled,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.superviseJob first progress event on ActionCustomDownload before model ID is resolved
\* (library.go:2686-2698; parseEvent in status.go:739-758 accepts empty model).
SuperviseFirstProgressWithoutID ==
    /\ supPhase = "running"
    /\ supKind = "custom_dl"
    /\ ~supAnswered
    /\ supModel = "none"
    /\ supAnswered' = TRUE
    /\ supAccepted' = TRUE
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.superviseJob subsequent progress event supplying valid jobModelID after answered=TRUE
\* (library.go:2652-2710). Because reply() is guarded by `if !answered`, l.jobs[jobModelID] is skipped
\* unless DynamicJobRegisterOnLateIDGuard is present.
SuperviseLaterProgressDiscoverID ==
    /\ supPhase = "running"
    /\ supKind = "custom_dl"
    /\ supAnswered
    /\ supAccepted
    /\ supModel = "none"
    /\ supModel' = "custom"
    /\ diskJob' = [diskJob EXCEPT !["custom"] = "active"]
    /\ snapState' = [snapState EXCEPT !["custom"] = "downloading"]
    /\ IF DynamicJobRegisterOnLateIDGuard
       THEN /\ jobs' = jobs \cup {"custom"}
            /\ UNCHANGED untrackedDynamicJob
       ELSE /\ untrackedDynamicJob' = TRUE
            /\ UNCHANGED jobs
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supAnswered, supAccepted, supCancelled,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume
        >>

\* Library.superviseJob terminal result, error, or CANCELLED exit (library.go:2715-2785).
SuperviseTerminalExit(outcome) ==
    /\ supPhase = "running"
    /\ outcome \in {"succeeded", "failed", "cancelled"}
    /\ supPhase' = "idle"
    /\ supKind' = "none"
    /\ supModel' = "none"
    /\ supAnswered' = FALSE
    /\ supAccepted' = FALSE
    /\ supCancelled' = (outcome = "cancelled")
    /\ IF supAccepted /\ supModel \in Models
       THEN /\ jobs' = IF DeleteJobOnExitGuard THEN jobs \ {supModel} ELSE jobs
            /\ diskJob' = [diskJob EXCEPT ![supModel] = "none"]
            /\ snapState' = [snapState EXCEPT ![supModel] = IF outcome = "succeeded" THEN "idle" ELSE "failed"]
       ELSE UNCHANGED <<jobs, diskJob, snapState>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.runAction(ActionCancel): captures l.jobs[action.Model] before Kit call (library.go:2204-2248).
ActionCancelStart(m) ==
    /\ cancelPhase = "idle"
    /\ m \in Models
    /\ snapState[m] = "downloading"
    /\ cancelPhase' = "captured"
    /\ cancelTarget' = m
    /\ cancelSawJob' = (m \in jobs)
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

ActionCancelFinish ==
    /\ cancelPhase = "captured"
    /\ cancelPhase' = "idle"
    /\ cancelTarget' = "none"
    /\ cancelSawJob' = FALSE
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.runAction(ActionRemove) on a terminal idle/failed model (library.go:2058-2065, 2204-2248).
ActionRemove(m) ==
    /\ m \in Models
    /\ supPhase = "idle"
    /\ snapState[m] \in {"idle", "failed"}
    /\ IF m \in jobs
       THEN /\ removeBlockedByOrphanJob' = TRUE
            /\ UNCHANGED snapState
       ELSE /\ snapState' = [snapState EXCEPT ![m] = "absent"]
            /\ UNCHANGED removeBlockedByOrphanJob
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.refreshWithHook / finishRefreshLocked (library.go:1231-1430).
StartRefresh ==
    /\ refreshPhase = "idle"
    /\ ~stopping
    /\ refreshPhase' = "reading"
    /\ refreshStartGen' = stopGen
    /\ refreshSawLoaded' = (snapState["preset"] = "loaded")
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

CommitRefresh ==
    /\ refreshPhase = "reading"
    /\ refreshPhase' = "idle"
    /\ IF stopping \/ stopGen # refreshStartGen
       THEN IF RefreshStopGenGuard
            THEN UNCHANGED <<staleRefreshCommitted, snapState>>
            ELSE IF refreshSawLoaded
                 THEN /\ staleRefreshCommitted' = TRUE
                      /\ snapState' = [snapState EXCEPT !["preset"] = "loaded"]
                 ELSE UNCHANGED <<staleRefreshCommitted, snapState>>
       ELSE UNCHANGED <<staleRefreshCommitted, snapState>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.phaseStarted (library.go:2827-2878): commits status read under publishMu+mu.
\* On origin/main, phaseStarted does not check stoppingCount or stopGen before committing l.current.
CommitPhaseStarted ==
    /\ phaseStartPhase = "reading"
    /\ phaseStartPhase' = "idle"
    /\ IF stopping \/ stopGen # phaseStartGen
       THEN IF PhaseStartedStopGenGuard
            THEN UNCHANGED <<stalePhaseStartedCommitted, snapState>>
            ELSE IF phaseStartSawLoaded
                 THEN /\ stalePhaseStartedCommitted' = TRUE
                      /\ snapState' = [snapState EXCEPT !["preset"] = "loaded"]
                 ELSE UNCHANGED <<stalePhaseStartedCommitted, snapState>>
       ELSE UNCHANGED <<stalePhaseStartedCommitted, snapState>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.pollAdopted / applyDiskAdoptedJobs / isAdoptedJobLocked (library.go:3069-3292).
PollAdoptedApply(m) ==
    /\ m \in Models
    /\ diskJob[m] = "active"
    /\ IF AdoptedSkipsSupervisedGuard
       THEN IF m \in jobs \/ snapState[m] # "downloading"
            THEN UNCHANGED <<adoptedOverwroteSupervised, snapState>>
            ELSE UNCHANGED <<adoptedOverwroteSupervised, snapState>>
       ELSE IF m \in jobs \/ snapState[m] \in {"idle", "failed", "absent"}
            THEN /\ adoptedOverwroteSupervised' = TRUE
                 /\ snapState' = [snapState EXCEPT ![m] = "downloading"]
            ELSE UNCHANGED <<adoptedOverwroteSupervised, snapState>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.StopAll -> beginStopAll (library.go:618-643, lifecycle_stop.go:283-290).
BeginStopAll ==
    /\ ~stopping
    /\ stopGen < MaxStopGen
    /\ stopping' = TRUE
    /\ stopGen' = stopGen + 1
    /\ UNCHANGED <<
        activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs, snapState,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels, resumeExplicitEmpty,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Library.StopAll -> waitPreLaunch + WriteResumeLocalModels + resetStateAfterStop
\* (library.go:647-657, lifecycle_stop.go:296-355, 540-555, 1566-1635).
FinishStopAll ==
    /\ stopping
    /\ activePreLaunch = 0
    /\ LET loaded == {m \in Models : snapState[m] = "loaded"}
           filtered == IF StandbyResumeFilterGuard THEN loaded \ {"custom"} ELSE loaded
       IN /\ resumeModels' = filtered
          /\ resumeExplicitEmpty' = (filtered = {})
          /\ snapState' = [m \in Models |-> IF snapState[m] = "loaded" THEN "idle" ELSE snapState[m]]
          /\ stopping' = FALSE
    /\ UNCHANGED <<
        stopGen, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        standbyClearedEmptyResume, untrackedDynamicJob
        >>

\* Load a downloaded model (curated preset or standby-on-restart custom model) and update resume-models.json
\* (library.go:2784-2805, kit_lifecycle.go:83-100).
LoadModel(m) ==
    /\ ~stopping
    /\ m \in Models
    /\ snapState[m] = "idle"
    /\ snapState' = [snapState EXCEPT ![m] = "loaded"]
    /\ IF m = "custom" /\ resumeExplicitEmpty
       THEN IF StandbyResumeFilterGuard
            THEN UNCHANGED <<resumeExplicitEmpty, standbyClearedEmptyResume>>
            ELSE /\ resumeExplicitEmpty' = FALSE
                 /\ standbyClearedEmptyResume' = TRUE
       ELSE IF m = "preset" /\ resumeExplicitEmpty
            THEN /\ resumeExplicitEmpty' = FALSE
                 /\ UNCHANGED standbyClearedEmptyResume
            ELSE UNCHANGED <<resumeExplicitEmpty, standbyClearedEmptyResume>>
    /\ UNCHANGED <<
        stopGen, stopping, activePreLaunch, prePhase, preGen, preKind,
        supPhase, supKind, supModel, supAnswered, supAccepted, supCancelled,
        jobs,
        refreshPhase, refreshStartGen, refreshSawLoaded,
        phaseStartPhase, phaseStartGen, phaseStartSawLoaded,
        diskJob, cancelPhase, cancelTarget, cancelSawJob,
        resumeModels,
        leakedPreLaunchChild, staleRefreshCommitted, stalePhaseStartedCommitted,
        removeBlockedByOrphanJob, adoptedOverwroteSupervised,
        untrackedDynamicJob
        >>

Next ==
    \/ \E k \in {"preset_dl", "custom_dl"} : EnterPreLaunch(k)
    \/ ReserveAndSpawn
    \/ PostSpawnCheckAndSupervise
    \/ SuperviseFirstProgressWithID
    \/ SuperviseFirstProgressWithoutID
    \/ SuperviseLaterProgressDiscoverID
    \/ \E o \in {"succeeded", "failed", "cancelled"} : SuperviseTerminalExit(o)
    \/ \E m \in Models : ActionCancelStart(m)
    \/ ActionCancelFinish
    \/ \E m \in Models : ActionRemove(m)
    \/ StartRefresh
    \/ CommitRefresh
    \/ CommitPhaseStarted
    \/ \E m \in Models : PollAdoptedApply(m)
    \/ BeginStopAll
    \/ FinishStopAll
    \/ \E m \in Models : LoadModel(m)

Spec == Init /\ [][Next]_vars

\* --- Safety Invariants ---

StopGenFencesPreLaunch == ~leakedPreLaunchChild

StopGenFencesRefreshCommit == ~staleRefreshCommitted

NoOrphanSupervisedJobAfterExit ==
    (supPhase = "idle" => jobs = {}) /\ ~removeBlockedByOrphanJob

SupervisedDownloadNotOverwrittenByAdoption == ~adoptedOverwroteSupervised

StandbyModelsExcludedFromResume ==
    ("custom" \notin resumeModels) /\ ~standbyClearedEmptyResume

StopGenFencesPhaseStartedCommit == ~stalePhaseStartedCommitted

DynamicJobTrackedBeforeCancelOrAdopt == ~untrackedDynamicJob

===============================================================================
