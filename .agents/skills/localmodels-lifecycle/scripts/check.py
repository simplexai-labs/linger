#!/usr/bin/env python3
"""Formal verification runner for Linger localmodels lifecycle models (TLA+/TLC).

Pure Python 3.10+ standard library. Zero external Python/Node/Go dependencies.
Verifies two bounded TLA+ models grounded in origin/main:
  1. library-download (LibraryDownloadLifecycle.tla)
  2. kit-hotswap      (KitHotSwapLifecycle.tla)

Exit codes:
  0  All checked invariants pass in TLC.
  1  TLC found at least one confirmed invariant violation on current source.
  2  Tool error (missing Java / jar mismatch / TLC crash) or unmapped source drift.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import urllib.request
from collections.abc import Mapping, Sequence
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

SKILL_DIR = Path(__file__).resolve().parents[1]
MODEL_DIR = SKILL_DIR / "model"
REPO_ROOT = SKILL_DIR.parents[2]
TOOLS_CACHE_DIR = REPO_ROOT / ".local" / "formal-tools"
EVIDENCE_ROOT = REPO_ROOT / ".local" / "formal" / "localmodels-lifecycle"

JAR_NAME = "tla2tools-1.7.4.jar"
JAR_URL = "https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar"
JAR_SHA256 = "936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"
TLC_TIMEOUT_SECONDS = 120
PREFERRED_VERSION_LINKS = ("latest", "temurin-latest", "lts")
VERSION_TOKEN_RE = re.compile(r"\d+")


class DriftError(RuntimeError):
    """Raised when a covered source file drifted outside the reviewed mapping."""


class ToolError(RuntimeError):
    """Raised when Java, tla2tools.jar, or TLC fails operationally."""


@dataclass(frozen=True)
class GuardMapping:
    constant: str
    source_key: str
    present_true: str
    present_false: str
    label: str
    target_invariant: str


@dataclass(frozen=True)
class BoundarySuite:
    name: str
    spec: str
    sources: Mapping[str, Path]
    guards: tuple[GuardMapping, ...]
    invariants: tuple[str, ...]
    expected_on_baseline: Mapping[str, bool]


@dataclass(frozen=True)
class InvariantResult:
    boundary: str
    invariant: str
    passed: bool
    distinct_states: int | None
    depth: int | None
    trace_steps: tuple[str, ...]
    log_path: str


# --- Boundary 1: Library download, dynamic jobModelID, Cancel/Remove, stopGen, Adopted & Standby ---

B1_PRELAUNCH_FIXED = (
    "\tif l.stoppingCount > 0 || l.stopGen != gen {\n"
    "\t\trefusal := stoppingRefusal\n"
    "\t\treturn &refusal\n"
    "\t}"
)
B1_PRELAUNCH_BROKEN = (
    "\tif false { // scratch: PreLaunchStopGenGuard disabled\n"
    "\t\trefusal := stoppingRefusal\n"
    "\t\treturn &refusal\n"
    "\t}"
)

B1_REFRESH_STOPGEN_FIXED = (
    "\tif l.stoppingCount > 0 || l.stopGen != startStopGen {\n"
    "\t\tcurrent := l.currentSnapshotLocked()\n"
    "\t\tl.mu.Unlock()\n"
    "\t\tl.publishMu.Unlock()\n"
    "\t\treturn current\n"
    "\t}"
)
B1_REFRESH_STOPGEN_BROKEN = (
    "\tif false { // scratch: RefreshStopGenGuard disabled\n"
    "\t\tcurrent := l.currentSnapshotLocked()\n"
    "\t\tl.mu.Unlock()\n"
    "\t\tl.publishMu.Unlock()\n"
    "\t\treturn current\n"
    "\t}"
)

B1_DELETE_JOB_ON_EXIT_FIXED = (
    '\tif jobModelID != "" {\n'
    "\t\tdelete(l.jobs, jobModelID)\n"
    "\t\tl.downloadTracker.clear(jobModelID)"
)
B1_DELETE_JOB_ON_EXIT_BROKEN = (
    '\tif jobModelID != "" {\n'
    "\t\t// scratch: DeleteJobOnExitGuard disabled\n"
    "\t\tl.downloadTracker.clear(jobModelID)"
)

B1_ADOPTED_SKIPS_SUPERVISED_FIXED = (
    "\tfor _, job := range jobs {\n"
    "\t\tif _, supervised := l.jobs[job.Model]; supervised {\n"
    "\t\t\tcontinue\n"
    "\t\t}"
)
B1_ADOPTED_SKIPS_SUPERVISED_BROKEN = (
    "\tfor _, job := range jobs {\n"
    "\t\t// scratch: AdoptedSkipsSupervisedGuard disabled"
)

B1_STANDBY_RESUME_FILTER_FIXED = (
    "\tfor _, id := range cleaned {\n"
    "\t\tif isStandbyOnRestartModel(stateDir, id, standbySet) {\n"
    "\t\t\tcontinue\n"
    "\t\t}\n"
    "\t\tout = append(out, id)\n"
    "\t}"
)
B1_STANDBY_RESUME_FILTER_BROKEN = (
    "\tfor _, id := range cleaned {\n"
    "\t\t// scratch: StandbyResumeFilterGuard disabled\n"
    "\t\tout = append(out, id)\n"
    "\t}"
)

B1_PHASE_STARTED_UNFIXED = (
    "\tl.publishMu.Lock()\n"
    "\tl.mu.Lock()\n"
    "\tl.preserveSupervisedDownloadsLocked(&snapshot)"
)
B1_PHASE_STARTED_FIXED = (
    "\tl.publishMu.Lock()\n"
    "\tl.mu.Lock()\n"
    "\tif l.stoppingCount > 0 || l.stopGen != startStopGen {\n"
    "\t\tl.mu.Unlock()\n"
    "\t\tl.publishMu.Unlock()\n"
    "\t\tl.refreshMu.Unlock()\n"
    "\t\treturn\n"
    "\t}\n"
    "\tl.preserveSupervisedDownloadsLocked(&snapshot)"
)

B1_DYNAMIC_JOB_LATE_ID_UNFIXED = (
    "\tfor event := range events {\n"
    '\t\tif jobModelID == "" {\n'
    "\t\t\tif candidate := event.modelID(); ValidModelID(candidate) {\n"
    "\t\t\t\tjobModelID = candidate\n"
    "\t\t\t}\n"
    "\t\t}\n"
    "\t\tswitch event.Event {"
)
B1_DYNAMIC_JOB_LATE_ID_FIXED = (
    "\tfor event := range events {\n"
    '\t\tif jobModelID == "" {\n'
    "\t\t\tif candidate := event.modelID(); ValidModelID(candidate) {\n"
    "\t\t\t\tjobModelID = candidate\n"
    "\t\t\t\tif accepted {\n"
    "\t\t\t\t\tl.mu.Lock()\n"
    "\t\t\t\t\tl.jobs[jobModelID] = active\n"
    "\t\t\t\t\tl.mu.Unlock()\n"
    "\t\t\t\t}\n"
    "\t\t\t}\n"
    "\t\t}\n"
    "\t\tswitch event.Event {"
)

# --- Boundary 2: Cross-process lock, Kit hot-swap, fail-closed host version, rollback & retirement ---

B2_FAIL_CLOSED_HOST_FIXED = (
    '\tif daemonVersion == "" {\n'
    "\t\tif !opts.AllowMissingDaemonVersion {\n"
    "\t\t\treturn KitManifestTarget{}, &KitManifestError{\n"
    "\t\t\t\tCode:    ErrCodeIncompatibleDaemonVersion,\n"
    '\t\t\t\tMessage: "current Daemon version is missing",\n'
    "\t\t\t}\n"
    "\t\t}\n"
    "\t}"
)
B2_FAIL_CLOSED_HOST_BROKEN = (
    '\tif daemonVersion == "" {\n'
    "\t\t// scratch: FailClosedHostVersionGuard disabled\n"
    "\t}"
)

B2_ED25519_VERIFY_FIXED = (
    "\tif !ed25519.Verify(pubKey, rawBytes, sigBytes) {\n"
    '\t\treturn KitManifestV2{}, &KitManifestError{Code: ErrCodeInvalidSignature, Message: "manifest Ed25519 signature verification failed"}\n'
    "\t}"
)
B2_ED25519_VERIFY_BROKEN = (
    "\tif false { // scratch: Ed25519VerifyBeforeSwapGuard disabled\n"
    '\t\treturn KitManifestV2{}, &KitManifestError{Code: ErrCodeInvalidSignature, Message: "manifest Ed25519 signature verification failed"}\n'
    "\t}"
)

B2_PRUNE_PROTECT_FIXED = (
    "\tcollectActiveRecordRefs(cleanRoot, protectDir)\n"
    "\tcollectBundledRecordRefs(cleanRoot, protectDir)\n"
    "\t// Always protect any kit referenced by live model deployments, launchers,\n"
    "\t// pyvenv.cfg files, or Speech/TTS sidecar runtime descriptors.\n"
    "\tcollectLiveLauncherRefs(cleanRoot, opts, knownSHAs, protected)"
)
B2_PRUNE_PROTECT_BROKEN = (
    "\t// scratch: PruneProtectRefsGuard disabled"
)

B2_ROLLBACK_RESTORE_FIXED = (
    "\t\tu.restoreActiveRecordBestEffort(hadPriorActive, priorActiveRecord)\n"
    "\t\tif u.updateComputerConfig != nil && prevTool != nil {\n"
    "\t\t\tif cfgErr := u.updateComputerConfig(prevTool.Python, prevTool.ModuleDirectory); cfgErr != nil {\n"
    '\t\t\t\tu.logger.Warn("localmodels.kit_update.rollback_config_failed", "error", cfgErr)\n'
    "\t\t\t}\n"
    "\t\t}\n"
    "\t\tif !aborted {\n"
    "\t\t\tif rejErr := RecordRejectedKit(u.toolsRoot, RejectedKitEntry{"
)
B2_ROLLBACK_RESTORE_BROKEN = (
    "\t\t// scratch: RollbackRestoreAndRejectGuard disabled\n"
    "\t\tif false {\n"
    "\t\t\tif rejErr := RecordRejectedKit(u.toolsRoot, RejectedKitEntry{"
)

B2_VERIFY_OVERTAKER_UNFIXED = (
    "    if (cmp <= 0) {\n"
    "      let retiredStale = false;\n"
    "      if (options.retireStale) {\n"
    "        try {\n"
    "          await clearActiveKitRecord(toolsRoot);\n"
    "          retiredStale = true;\n"
    "        } catch {\n"
    "          retiredStale = false;\n"
    "        }\n"
    "      }\n"
    "      return {\n"
    "        source: bundled,\n"
    '        origin: "bundled",\n'
    "        retiredStale,\n"
    '        reason: "bundled_overtook_active",\n'
    "      };\n"
    "    }"
)
B2_VERIFY_OVERTAKER_FIXED = (
    "    if (cmp <= 0) {\n"
    "      let retiredStale = false;\n"
    "      if (options.retireStale && bundled && (await verifyBundledKitOnDisk(toolsRoot, bundled))) {\n"
    "        try {\n"
    "          await clearActiveKitRecord(toolsRoot);\n"
    "          retiredStale = true;\n"
    "        } catch {\n"
    "          retiredStale = false;\n"
    "        }\n"
    "      }\n"
    "      return {\n"
    "        source: bundled,\n"
    '        origin: "bundled",\n'
    "        retiredStale,\n"
    '        reason: "bundled_overtook_active",\n'
    "      };\n"
    "    }"
)

B2_SYNC_BUNDLED_UNFIXED = (
    "\tif res.Origin == localmodels.KitOriginBundled && res.Err == nil {\n"
    '\t\tif toolsRoot := localmodels.KitToolsRoot(res.Tool); toolsRoot != "" {'
)
B2_SYNC_BUNDLED_FIXED = (
    "\tif (res.Origin == localmodels.KitOriginBundled || res.Origin == localmodels.KitOriginActive) && res.Err == nil {\n"
    '\t\tif toolsRoot := localmodels.KitToolsRoot(res.BundledTool); toolsRoot != "" {'
)

LIBRARY_DOWNLOAD_SUITE = BoundarySuite(
    name="library-download",
    spec="LibraryDownloadLifecycle",
    sources={
        "library": REPO_ROOT / "apps/computer/local-daemon/internal/localmodels/library.go",
        "lifecycle_stop": REPO_ROOT / "apps/computer/local-daemon/internal/localmodels/lifecycle_stop.go",
    },
    guards=(
        GuardMapping(
            "PreLaunchStopGenGuard",
            "library",
            B1_PRELAUNCH_FIXED,
            B1_PRELAUNCH_BROKEN,
            "Library.launchRefusalLocked stopGen fence",
            "StopGenFencesPreLaunch",
        ),
        GuardMapping(
            "RefreshStopGenGuard",
            "library",
            B1_REFRESH_STOPGEN_FIXED,
            B1_REFRESH_STOPGEN_BROKEN,
            "Library.finishRefreshLocked stopGen fence",
            "StopGenFencesRefreshCommit",
        ),
        GuardMapping(
            "DeleteJobOnExitGuard",
            "library",
            B1_DELETE_JOB_ON_EXIT_FIXED,
            B1_DELETE_JOB_ON_EXIT_BROKEN,
            "Library.superviseJob l.jobs cleanup on exit",
            "NoOrphanSupervisedJobAfterExit",
        ),
        GuardMapping(
            "AdoptedSkipsSupervisedGuard",
            "library",
            B1_ADOPTED_SKIPS_SUPERVISED_FIXED,
            B1_ADOPTED_SKIPS_SUPERVISED_BROKEN,
            "Library.applyDiskAdoptedJobs supervised exclusion",
            "SupervisedDownloadNotOverwrittenByAdoption",
        ),
        GuardMapping(
            "StandbyResumeFilterGuard",
            "lifecycle_stop",
            B1_STANDBY_RESUME_FILTER_FIXED,
            B1_STANDBY_RESUME_FILTER_BROKEN,
            "filterResumableModelIDsWithSet standby exclusion",
            "StandbyModelsExcludedFromResume",
        ),
        GuardMapping(
            "PhaseStartedStopGenGuard",
            "library",
            B1_PHASE_STARTED_FIXED,
            B1_PHASE_STARTED_UNFIXED,
            "Library.phaseStarted stopGen fence",
            "StopGenFencesPhaseStartedCommit",
        ),
        GuardMapping(
            "DynamicJobRegisterOnLateIDGuard",
            "library",
            B1_DYNAMIC_JOB_LATE_ID_FIXED,
            B1_DYNAMIC_JOB_LATE_ID_UNFIXED,
            "Library.superviseJob late dynamic jobModelID registration",
            "DynamicJobTrackedBeforeCancelOrAdopt",
        ),
    ),
    invariants=(
        "StopGenFencesPreLaunch",
        "StopGenFencesRefreshCommit",
        "NoOrphanSupervisedJobAfterExit",
        "SupervisedDownloadNotOverwrittenByAdoption",
        "StandbyModelsExcludedFromResume",
        "StopGenFencesPhaseStartedCommit",
        "DynamicJobTrackedBeforeCancelOrAdopt",
    ),
    expected_on_baseline={
        "StopGenFencesPreLaunch": True,
        "StopGenFencesRefreshCommit": True,
        "NoOrphanSupervisedJobAfterExit": True,
        "SupervisedDownloadNotOverwrittenByAdoption": True,
        "StandbyModelsExcludedFromResume": True,
        "StopGenFencesPhaseStartedCommit": False,
        "DynamicJobTrackedBeforeCancelOrAdopt": False,
    },
)

KIT_HOTSWAP_SUITE = BoundarySuite(
    name="kit-hotswap",
    spec="KitHotSwapLifecycle",
    sources={
        "kit_manifest": REPO_ROOT / "apps/computer/local-daemon/internal/localmodels/kit_manifest.go",
        "kit_active": REPO_ROOT / "apps/computer/local-daemon/internal/localmodels/kit_active.go",
        "kit_updater": REPO_ROOT / "apps/computer/local-daemon/internal/localmodels/kit_updater.go",
        "daemon_main": REPO_ROOT / "apps/computer/local-daemon/cmd/linger-computer-daemon/main.go",
        "localmodels_active_ts": REPO_ROOT / "packages/local-installation/src/localmodels-active.ts",
    },
    guards=(
        GuardMapping(
            "FailClosedHostVersionGuard",
            "kit_manifest",
            B2_FAIL_CLOSED_HOST_FIXED,
            B2_FAIL_CLOSED_HOST_BROKEN,
            "ValidateKitManifestCompatibility fail-closed daemonVersion check",
            "FailClosedHostVersionCheck",
        ),
        GuardMapping(
            "Ed25519VerifyBeforeSwapGuard",
            "kit_manifest",
            B2_ED25519_VERIFY_FIXED,
            B2_ED25519_VERIFY_BROKEN,
            "VerifyKitManifestV2 Ed25519 signature check",
            "VerifiedSignatureBeforeActivation",
        ),
        GuardMapping(
            "PruneProtectRefsGuard",
            "kit_active",
            B2_PRUNE_PROTECT_FIXED,
            B2_PRUNE_PROTECT_BROKEN,
            "PruneUnusedKitDirs active/bundled/live reference protection",
            "NoPruneReferencedKit",
        ),
        GuardMapping(
            "RollbackRestoreAndRejectGuard",
            "kit_updater",
            B2_ROLLBACK_RESTORE_FIXED,
            B2_ROLLBACK_RESTORE_BROKEN,
            "KitUpdater.commitActivationLocked rollback & rejected.json recording",
            "RollbackConvergesToVerifiedKit",
        ),
        GuardMapping(
            "VerifyOvertakerBeforeRetireGuard",
            "localmodels_active_ts",
            B2_VERIFY_OVERTAKER_FIXED,
            B2_VERIFY_OVERTAKER_UNFIXED,
            "resolveEffectiveToolSource verify overtaking bundled kit before clearActiveKitRecord",
            "NoPrematureActiveRetireBeforeOvertakerVerified",
        ),
        GuardMapping(
            "SyncBundledRecordOnActiveOriginGuard",
            "daemon_main",
            B2_SYNC_BUNDLED_FIXED,
            B2_SYNC_BUNDLED_UNFIXED,
            "reconcileStartupLocalModelsConfig bundled.json sync across Shell upgrades",
            "BundledRecordSyncedAcrossShellUpgrade",
        ),
    ),
    invariants=(
        "FailClosedHostVersionCheck",
        "VerifiedSignatureBeforeActivation",
        "NoPruneReferencedKit",
        "RollbackConvergesToVerifiedKit",
        "NoPrematureActiveRetireBeforeOvertakerVerified",
        "BundledRecordSyncedAcrossShellUpgrade",
    ),
    expected_on_baseline={
        "FailClosedHostVersionCheck": True,
        "VerifiedSignatureBeforeActivation": True,
        "NoPruneReferencedKit": True,
        "RollbackConvergesToVerifiedKit": True,
        "NoPrematureActiveRetireBeforeOvertakerVerified": False,
        "BundledRecordSyncedAcrossShellUpgrade": False,
    },
)

SUITES: Mapping[str, BoundarySuite] = {
    LIBRARY_DOWNLOAD_SUITE.name: LIBRARY_DOWNLOAD_SUITE,
    KIT_HOTSWAP_SUITE.name: KIT_HOTSWAP_SUITE,
}


# --- Tool Discovery (PATH + mise, zero network when cached) ---


def _mise_data_dirs(environ: Mapping[str, str]) -> list[Path]:
    candidates: list[Path] = []
    if explicit := environ.get("MISE_DATA_DIR", "").strip():
        candidates.append(Path(explicit))
    if xdg := environ.get("XDG_DATA_HOME", "").strip():
        candidates.append(Path(xdg) / "mise")
    if home := (environ.get("HOME") or environ.get("USERPROFILE") or "").strip():
        candidates.append(Path(home) / ".local/share/mise")
    unique: list[Path] = []
    for d in candidates:
        if d not in unique:
            unique.append(d)
    return unique


def _version_sort_key(entry: Path) -> tuple[int, tuple[int, ...], str]:
    name = entry.name
    preferred = 1 if name in PREFERRED_VERSION_LINKS else 0
    nums = tuple(int(tok) for tok in VERSION_TOKEN_RE.findall(name))
    return (preferred, nums, name)


def _is_exec_non_shim(path: Path) -> bool:
    return "shims" not in path.parts and path.is_file() and os.access(path, os.X_OK)


def resolve_java(environ: Mapping[str, str] | None = None) -> str:
    env = os.environ if environ is None else environ
    if explicit := env.get("JAVA_HOME", "").strip():
        candidate = Path(explicit) / "bin" / "java"
        if _is_exec_non_shim(candidate):
            return str(candidate.resolve())
    found = shutil.which("java", path=env.get("PATH", os.defpath))
    if found:
        p = Path(found).absolute()
        if _is_exec_non_shim(p):
            return str(p.resolve())
    for data_dir in _mise_data_dirs(env):
        java_root = data_dir / "installs" / "java"
        if not java_root.is_dir():
            continue
        entries = sorted(
            (e for e in java_root.iterdir() if not e.name.startswith(".") and e.is_dir()),
            key=_version_sort_key,
            reverse=True,
        )
        for ver_dir in entries:
            resolved_dir = ver_dir.resolve()
            for rel in (Path("bin/java"), Path("Contents/Home/bin/java")):
                candidate = resolved_dir / rel
                if _is_exec_non_shim(candidate):
                    return str(candidate.resolve())
    raise ToolError(
        "Missing Java runtime (Java 11+ required for TLC). "
        "Checked JAVA_HOME, PATH, and ~/.local/share/mise/installs/java."
    )


def _discover_mise_tla_jar(environ: Mapping[str, str]) -> Path | None:
    for data_dir in _mise_data_dirs(environ):
        installs = data_dir / "installs"
        for subdir in ("http-tla2tools", "tla2tools"):
            tool_root = installs / subdir
            if not tool_root.is_dir():
                continue
            entries = sorted(
                (e for e in tool_root.iterdir() if not e.name.startswith(".") and e.is_dir()),
                key=_version_sort_key,
                reverse=True,
            )
            for ver_dir in entries:
                jar = ver_dir.resolve() / "tla2tools.jar"
                if jar.is_file() and hashlib.sha256(jar.read_bytes()).hexdigest() == JAR_SHA256:
                    return jar.resolve()
    return None


def resolve_tla_jar(environ: Mapping[str, str] | None = None) -> Path:
    env = os.environ if environ is None else environ
    if explicit := env.get("TLA2TOOLS_JAR", "").strip():
        jar = Path(explicit).expanduser().resolve()
        if not jar.is_file():
            raise ToolError(f"TLA2TOOLS_JAR does not exist: {jar}")
        if hashlib.sha256(jar.read_bytes()).hexdigest() != JAR_SHA256:
            raise ToolError(f"TLA2TOOLS_JAR SHA-256 mismatch (expected v1.7.4 {JAR_SHA256}): {jar}")
        return jar
    cached = TOOLS_CACHE_DIR / JAR_NAME
    if cached.is_file():
        if hashlib.sha256(cached.read_bytes()).hexdigest() != JAR_SHA256:
            raise ToolError(f"Cached TLC jar checksum mismatch: {cached}")
        return cached.resolve()
    mise_jar = _discover_mise_tla_jar(env)
    if mise_jar is not None:
        return mise_jar
    TOOLS_CACHE_DIR.mkdir(parents=True, exist_ok=True)
    try:
        with urllib.request.urlopen(JAR_URL, timeout=60) as resp:
            data = resp.read()
    except OSError as exc:
        raise ToolError(
            f"Could not download pinned {JAR_NAME} from {JAR_URL} and no local mise/cache copy found: {exc}"
        ) from exc
    if hashlib.sha256(data).hexdigest() != JAR_SHA256:
        raise ToolError(f"Downloaded {JAR_NAME} failed SHA-256 verification")
    with tempfile.NamedTemporaryFile(dir=TOOLS_CACHE_DIR, delete=False) as tmp:
        tmp.write(data)
        tmp_path = Path(tmp.name)
    tmp_path.replace(cached)
    return cached.resolve()


# --- Source-to-Model Guard Extraction & TLC Execution ---


def read_sources(suite: BoundarySuite) -> dict[str, str]:
    texts: dict[str, str] = {}
    for key, path in suite.sources.items():
        if not path.is_file():
            raise DriftError(f"Covered source file missing: {path.relative_to(REPO_ROOT)}")
        texts[key] = path.read_text(encoding="utf-8")
    return texts


def extract_constants(suite: BoundarySuite, texts: Mapping[str, str]) -> dict[str, bool]:
    values: dict[str, bool] = {}
    for g in suite.guards:
        src = texts[g.source_key]
        true_count = src.count(g.present_true)
        false_count = src.count(g.present_false)
        if true_count == 1 and false_count == 0:
            values[g.constant] = True
        elif false_count == 1 and true_count == 0:
            values[g.constant] = False
        else:
            raise DriftError(
                f"{g.label} ({g.constant}) no longer matches the model mapping "
                f"(true_matches={true_count}, false_matches={false_count}); review the skill"
            )
    return values


def mutate_once(text: str, old: str, new: str) -> str:
    if text.count(old) != 1:
        raise DriftError(f"Mutation anchor not uniquely matched (count={text.count(old)})")
    return text.replace(old, new, 1)


def _configure_cfg(cfg_text: str, values: Mapping[str, bool], invariant: str) -> str:
    out_lines: list[str] = []
    seen: set[str] = set()
    for line in cfg_text.splitlines():
        stripped = line.strip()
        if stripped.startswith("INVARIANT"):
            continue
        if "=" in stripped and not stripped.startswith("SPECIFICATION"):
            lhs = stripped.split("=", 1)[0].strip()
            if lhs in values:
                out_lines.append(f"    {lhs} = {'TRUE' if values[lhs] else 'FALSE'}")
                seen.add(lhs)
                continue
        out_lines.append(line)
    missing = set(values) - seen
    if missing:
        raise ToolError(f"Model .cfg missing constants: {sorted(missing)}")
    out_lines.extend(["INVARIANT TypeOK", f"INVARIANT {invariant}", ""])
    return "\n".join(out_lines)


def _parse_tlc_stats(stdout: str) -> tuple[int | None, int | None, tuple[str, ...]]:
    distinct: int | None = None
    depth: int | None = None
    m_states = re.search(r"(\d+)\s+states generated,\s+(\d+)\s+distinct states found", stdout)
    if m_states:
        distinct = int(m_states.group(2))
    m_depth = re.search(r"The depth of the complete state graph search is (\d+)\.", stdout)
    if m_depth:
        depth = int(m_depth.group(1))
    steps: list[str] = []
    for m_step in re.finditer(r"^State\s+(\d+):\s+<(.+?)>", stdout, re.MULTILINE):
        steps.append(f"State {m_step.group(1)}: {m_step.group(2)}")
    return distinct, depth, tuple(steps)


def run_tlc_invariant(
    java_bin: str,
    jar: Path,
    suite: BoundarySuite,
    values: Mapping[str, bool],
    invariant: str,
    out_dir: Path,
) -> InvariantResult:
    inv_dir = out_dir / suite.name / invariant
    inv_dir.mkdir(parents=True, exist_ok=True)
    spec_src = MODEL_DIR / f"{suite.spec}.tla"
    cfg_src = MODEL_DIR / f"{suite.spec}.cfg"
    (inv_dir / f"{suite.spec}.tla").write_bytes(spec_src.read_bytes())
    cfg_content = _configure_cfg(cfg_src.read_text(encoding="utf-8"), values, invariant)
    (inv_dir / f"{suite.spec}.cfg").write_text(cfg_content, encoding="utf-8")

    with tempfile.TemporaryDirectory(prefix="tlc-tmp-") as java_tmp:
        cmd = [
            java_bin,
            f"-Djava.io.tmpdir={java_tmp}",
            "-XX:+UseParallelGC",
            "-Xmx256m",
            "-cp",
            str(jar),
            "tlc2.TLC",
            "-seed",
            "1",
            "-fp",
            "1",
            "-workers",
            "1",
            "-config",
            f"{suite.spec}.cfg",
            "-metadir",
            str(inv_dir / "states"),
            f"{suite.spec}.tla",
        ]
        try:
            proc = subprocess.run(
                cmd,
                cwd=inv_dir,
                capture_output=True,
                text=True,
                timeout=TLC_TIMEOUT_SECONDS,
                check=False,
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise ToolError(f"TLC execution failed for {suite.name}/{invariant}: {exc}") from exc

    log_path = inv_dir / "tlc.out"
    log_path.write_text(proc.stdout + ("\n--- STDERR ---\n" + proc.stderr if proc.stderr else ""), encoding="utf-8")
    distinct, depth, steps = _parse_tlc_stats(proc.stdout)

    if proc.returncode == 0 and "Model checking completed. No error has been found." in proc.stdout:
        return InvariantResult(suite.name, invariant, True, distinct, depth, (), str(log_path))
    if proc.returncode == 12 and f"Invariant {invariant} is violated." in proc.stdout:
        return InvariantResult(suite.name, invariant, False, distinct, depth, steps, str(log_path))
    raise ToolError(
        f"Unexpected TLC outcome for {suite.name}/{invariant} (rc={proc.returncode}); see {log_path}"
    )


def run_suite(
    java_bin: str,
    jar: Path,
    suite: BoundarySuite,
    texts: Mapping[str, str],
    out_dir: Path,
    max_workers: int,
) -> tuple[dict[str, bool], list[InvariantResult]]:
    values = extract_constants(suite, texts)
    with ThreadPoolExecutor(max_workers=max(1, min(max_workers, len(suite.invariants)))) as pool:
        futures = [
            pool.submit(run_tlc_invariant, java_bin, jar, suite, values, inv, out_dir)
            for inv in suite.invariants
        ]
        results = [f.result() for f in futures]
    return values, results


def run_self_test(
    java_bin: str,
    jar: Path,
    selected: Sequence[BoundarySuite],
    run_dir: Path,
    max_workers: int,
) -> int:
    failures: list[str] = []
    for suite in selected:
        base_texts = read_sources(suite)
        base_consts, base_results = run_suite(java_bin, jar, suite, base_texts, run_dir / "self-test-baseline", max_workers)
        actual_base = {r.invariant: r.passed for r in base_results}
        print(f"[self-test] {suite.name} current-source constants={base_consts}")
        if actual_base != dict(suite.expected_on_baseline):
            failures.append(
                f"{suite.name} baseline mismatch: got {actual_base}, expected {dict(suite.expected_on_baseline)}"
            )
            continue
        print(f"[self-test] {suite.name} current-source: OK (matches expected verdicts)")

        for guard in suite.guards:
            is_currently_true = base_consts[guard.constant]
            mutated = dict(base_texts)
            if is_currently_true:
                label = f"break-{guard.constant}"
                mutated[guard.source_key] = mutate_once(
                    base_texts[guard.source_key], guard.present_true, guard.present_false
                )
                expected_inv_pass = False
            else:
                label = f"fix-{guard.constant}"
                mutated[guard.source_key] = mutate_once(
                    base_texts[guard.source_key], guard.present_false, guard.present_true
                )
                expected_inv_pass = True

            mut_consts = extract_constants(suite, mutated)
            res = run_tlc_invariant(
                java_bin, jar, suite, mut_consts, guard.target_invariant, run_dir / "self-test" / label
            )
            status = "PASS" if res.passed else "FAIL"
            ok = res.passed == expected_inv_pass
            marker = "OK" if ok else "MISMATCH"
            trace_note = f" ({len(res.trace_steps)} steps)" if res.trace_steps else ""
            print(
                f"[self-test] {suite.name} {label:44s} -> {guard.target_invariant}: {status}{trace_note} [{marker}]"
            )
            if not ok:
                failures.append(
                    f"{suite.name} {label}: expected {guard.target_invariant} passed={expected_inv_pass}, got {res.passed}"
                )

    if failures:
        print("\nSelf-test FAILED:", file=sys.stderr)
        for item in failures:
            print(f"  - {item}", file=sys.stderr)
        return 2
    print("\nSelf-test PASSED: every passing invariant failed under its single-guard break, and every failing invariant flipped to pass under its candidate fix.")
    return 0


def parse_args(argv: Sequence[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--boundary",
        choices=("all", *SUITES.keys()),
        default="all",
        help="Which modeled boundary to verify (default: all).",
    )
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="Run baseline + single-guard break/fix calibration in memory (never edits working tree).",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        dest="as_json",
        help="Emit machine-readable JSON output.",
    )
    parser.add_argument(
        "--jobs",
        type=int,
        default=4,
        help="Maximum parallel TLC invariant processes (default: 4).",
    )
    return parser.parse_args(argv)


def main(argv: Sequence[str] | None = None) -> int:
    args = parse_args(argv)
    selected = tuple(SUITES.values()) if args.boundary == "all" else (SUITES[args.boundary],)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    run_dir = EVIDENCE_ROOT / f"run-{stamp}-{os.getpid()}"

    try:
        java_bin = resolve_java()
        jar = resolve_tla_jar()
        if args.self_test:
            return run_self_test(java_bin, jar, selected, run_dir, args.jobs)

        all_results: list[InvariantResult] = []
        guard_summary: dict[str, dict[str, bool]] = {}
        for suite in selected:
            texts = read_sources(suite)
            consts, results = run_suite(java_bin, jar, suite, texts, run_dir, args.jobs)
            guard_summary[suite.name] = consts
            all_results.extend(results)
    except (DriftError, ToolError) as exc:
        print(f"ERROR (exit 2): {exc}", file=sys.stderr)
        return 2

    violations = [r for r in all_results if not r.passed]
    if args.as_json:
        payload: dict[str, Any] = {
            "evidence_dir": str(run_dir),
            "java": java_bin,
            "tla2tools_jar": str(jar),
            "tla2tools_sha256": JAR_SHA256,
            "guards": guard_summary,
            "results": [
                {
                    "boundary": r.boundary,
                    "invariant": r.invariant,
                    "passed": r.passed,
                    "distinct_states": r.distinct_states,
                    "depth": r.depth,
                    "trace_steps": list(r.trace_steps),
                    "log_path": r.log_path,
                }
                for r in all_results
            ],
            "violations": [f"{r.boundary}/{r.invariant}" for r in violations],
        }
        print(json.dumps(payload, indent=2))
    else:
        print(f"Evidence directory: {run_dir}")
        for suite in selected:
            print(f"\nBoundary: {suite.name} ({suite.spec})")
            for r in [x for x in all_results if x.boundary == suite.name]:
                verdict = "PASS" if r.passed else "FAIL"
                meta = (
                    f"states={r.distinct_states} depth={r.depth}"
                    if r.passed
                    else f"counterexample_steps={len(r.trace_steps)}"
                )
                print(f"  [{verdict}] {r.invariant} ({meta})")
                for step in r.trace_steps:
                    print(f"         {step}")
        if violations:
            print("\nConfirmed violations:")
            for r in violations:
                print(f"  - {r.boundary}/{r.invariant} (log: {r.log_path})")
            print("\nInspect counterexample traces and state transitions using /statechart.")
        else:
            print("\nAll checked invariants passed. Visualize state transitions using /statechart.")

    return 1 if violations else 0


if __name__ == "__main__":
    raise SystemExit(main())
