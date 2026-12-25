import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { expect, it } from "vitest";

// makensis runs only in the Windows packaging; these check how its script
// stops Linger before files are replaced or removed.
const winPackagingDir = path.join(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../packaging/win",
);
const installerScript = readFileSync(
  path.join(winPackagingDir, "installer.nsi"),
  "utf8",
);
const versionedLayoutScript = readFileSync(
  path.join(winPackagingDir, "versioned-layout.nsh"),
  "utf8",
);
const script = installerScript.replace(
  '!include "versioned-layout.nsh"',
  versionedLayoutScript,
);
const block = (start: string, end: string) => {
  const from = script.indexOf(start);
  expect(from).toBeGreaterThanOrEqual(0);
  return script.slice(from, script.indexOf(end, from));
};
const order = (text: string, ...steps: string[]) => {
  let cursor = 0;
  for (const step of steps) {
    const at = text.indexOf(step, cursor);
    expect(
      at,
      `expected "${step}" at or after offset ${cursor}`,
    ).toBeGreaterThanOrEqual(0);
    cursor = at + step.length;
  }
};
const expandUn = (text: string, un: "" | "un.") => {
  const out: string[] = [];
  let active = true;
  let inBranch = false;
  for (const line of text.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (trimmed === '!if "${UN}" == ""') {
      inBranch = true;
      active = un === "";
    } else if (trimmed === '!if "${UN}" == "un."') {
      inBranch = true;
      active = un === "un.";
    } else if (trimmed === "!else") {
      if (inBranch) active = !active;
    } else if (trimmed === "!endif") {
      inBranch = false;
      active = true;
    } else if (active) {
      out.push(line);
    }
  }
  return out.join("\n").replaceAll("${UN}", un);
};

it("stops an earlier release before installing into a versioned app folder and writing current.json", () => {
  order(
    block('Section "${PRODUCT_NAME}"', "SectionEnd"),
    "Call StopEarlierLinger",
    "Call CloseLinger",
    'RMDir /r "${VERSION_DIR}"',
    'SetOutPath "${VERSION_DIR}"',
    'File /r /x *.tar.gz /x *.tar.zst /x *.tgz /x *.zip "${STAGE}\\*"',
    "SetCompress off",
    'File /nonfatal /r "${STAGE}\\*.tar.gz"',
    'File /nonfatal /r "${STAGE}\\*.tar.zst"',
    'File /nonfatal /r "${STAGE}\\*.tgz"',
    'File /nonfatal /r "${STAGE}\\*.zip"',
    "SetCompress auto",
    'CopyFiles /SILENT /FILESONLY "${VERSION_DIR}\\resources\\launcher\\Linger.exe" "$INSTDIR\\Linger.exe"',
    'FileOpen $0 "${CURRENT_POINTER}" w',
    'FileOpen $0 "${STOP_MARKER}" w',
    'FileOpen $0 "${INSTALLER_SCRIPT}" w',
    "ClearErrors",
    'WriteUninstaller "$INSTDIR\\Uninstall Linger.exe"',
  );
});

it("stores pre-compressed archives uncompressed while keeping regular files compressed", () => {
  const section = block('Section "${PRODUCT_NAME}"', "SectionEnd");
  expect(section).not.toContain('\n  File /r "${STAGE}\\*"');
  expect(section).toContain(
    'File /r /x *.tar.gz /x *.tar.zst /x *.tgz /x *.zip "${STAGE}\\*"',
  );
  const offStart = section.indexOf("SetCompress off");
  const autoStart = section.indexOf("SetCompress auto");
  expect(offStart).toBeGreaterThan(-1);
  expect(autoStart).toBeGreaterThan(offStart);
  expect(section.slice(0, offStart).trimEnd()).toMatch(
    /SetOutPath "\$\{VERSION_DIR\}"$/,
  );
  expect(
    section.slice(autoStart + "SetCompress auto".length).trimStart(),
  ).toMatch(/SetOutPath "\$INSTDIR"/);
  const uncompressedBlock = section.slice(offStart, autoStart);
  for (const ext of ["*.tar.gz", "*.tar.zst", "*.tgz", "*.zip"]) {
    expect(uncompressedBlock).toContain(
      `File /nonfatal /r "\${STAGE}\\${ext}"`,
    );
  }
});

it("stops Linger before the uninstall removes it", () => {
  order(
    block('Section "Uninstall"', "SectionEnd"),
    'StrCpy $R0 "${INSTALLER_SCRIPT}"',
    "Call un.StopLinger",
    "Call un.CloseLinger",
    'RMDir /r "$INSTDIR"',
  );
});

it("asks only a release that knows --quit to quit with --keep-services, then runs the stop", () => {
  const stop = block("Function ${UN}StopLinger", "FunctionEnd");
  order(
    stop,
    'IfFileExists "${STOP_MARKER}" 0 stop',
    "ExecWait '\"$INSTDIR\\Linger.exe\" --quit --keep-services'",
    "stop:",
    "--instance desktop --stop",
  );
});

it("waits for the app to exit only when it was asked to quit", () => {
  const stop = block("Function ${UN}StopLinger", "FunctionEnd");
  order(
    stop,
    "--instance desktop --stop",
    "stopped:",
    'IfFileExists "${STOP_MARKER}" 0 done',
    "Sleep 500",
    "done:",
  );
});

it("stops every earlier release with this release's script", () => {
  const earlier = block("Function StopEarlierLinger", "FunctionEnd");
  // An earlier release's own script may leave its services running.
  expect(earlier).not.toContain("STOP_MARKER");
  order(
    earlier,
    'IfFileExists "$INSTDIR\\Linger.exe" 0 done',
    "${STAGE}\\resources\\app\\dist\\installer\\installer.js",
    'IfFileExists "$INSTDIR\\resources\\app\\dist\\installer\\distribution.json"',
    'CopyFiles /SILENT "$INSTDIR\\resources\\app\\dist\\installer\\distribution.json" "$PLUGINSDIR"',
    'StrCpy $R0 "$PLUGINSDIR\\stop.mjs"',
    "Call StopLinger",
  );
  expect(script).toContain(
    '!define INSTALLER_SCRIPT "$INSTDIR\\resources\\app\\dist\\installer\\installer.js"',
  );
});

it("stops the services again when Retry follows a running Linger", () => {
  order(
    block("Function ${UN}CloseLinger", "FunctionEnd"),
    "IDRETRY again",
    "again:",
    "Call ${UN}StopLinger",
    "Goto retry",
  );
});

it("reads /update and /relaunch from the command line", () => {
  order(
    block("Function .onInit", "FunctionEnd"),
    "${GetParameters} $0",
    '${GetOptions} $0 "/update" $1',
    "StrCpy $Updating 1",
    '${GetOptions} $0 "/relaunch" $1',
    "StrCpy $Relaunch 1",
  );
  expect(script).toContain('!include "FileFunc.nsh"');
});

it("starts Linger after an install only when asked to relaunch", () => {
  order(
    block("Function .onInstSuccess", "FunctionEnd"),
    "StrCmp $Relaunch 1 0 done",
    "Exec '\"$INSTDIR\\Linger.exe\"'",
    "done:",
  );
});

it("shows an update only its progress page while gating welcome and finish behind SkipWhenUpdating", () => {
  order(
    script,
    "!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipWhenUpdating",
    "!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowWelcome",
    "!insertmacro MUI_PAGE_WELCOME",
    "!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowProgress",
    "!insertmacro MUI_PAGE_INSTFILES",
    "!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipWhenUpdating",
    "!define MUI_PAGE_CUSTOMFUNCTION_SHOW ShowFinish",
    "!insertmacro MUI_PAGE_FINISH",
  );
  expect(script.match(/!insertmacro MUI_PAGE_/g)).toHaveLength(3);
  expect(script).not.toContain("MUI_PAGE_DIRECTORY");
  expect(
    script.match(/!define MUI_PAGE_CUSTOMFUNCTION_PRE SkipWhenUpdating/g),
  ).toHaveLength(2);
  order(
    block("Function SkipWhenUpdating", "FunctionEnd"),
    "$Updating",
    "Abort",
  );
  order(
    block("Function ShowProgress", "FunctionEnd"),
    "$Updating",
    'MUI_HEADER_TEXT "$(PROGRESS_TITLE_UPDATING)" "$(PROGRESS_SUB_UPDATING)"',
  );
  expect(script).toContain(
    'LangString PROGRESS_SUB_UPDATING ${LANG_ENGLISH} "Updating ${PRODUCT_NAME} to ${VERSION}..."',
  );
  // A custom folder from /D= stays where it is.
  expect(script).toContain(
    'InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"',
  );
});

it("starts the earlier app after a failed update only if no file was replaced", () => {
  order(
    block('Section "${PRODUCT_NAME}"', "SectionEnd"),
    "Call RemoveLegacyInstall",
    "StrCpy $Replacing 1",
    'RMDir /r "${VERSION_DIR}"',
  );
  const failed = block("Function .onInstFailed", "FunctionEnd");
  order(
    failed,
    "StrCmp $Updating 1 0 done",
    "StrCmp $Replacing 1 rerun",
    'IfFileExists "$INSTDIR\\Linger.exe" 0 rerun',
    "StrCmp $Relaunch 1 0 done",
    "Exec '\"$INSTDIR\\Linger.exe\"'",
    "rerun:",
    "Run this setup again",
    "$EXEPATH",
    "done:",
  );
});

it("skips --stop during /update after --quit and jumps straight to waiting for Linger.exe", () => {
  expect(script).toContain("Var ForceFullStop");
  const stopInstall = expandUn(
    block("Function ${UN}StopLinger", "FunctionEnd"),
    "",
  );
  order(
    stopInstall,
    "StrCpy $2 0",
    'IfFileExists "$INSTDIR\\Linger.exe" 0 done',
    'IfFileExists "${STOP_MARKER}" 0 stop',
    "ExecWait '\"$INSTDIR\\Linger.exe\" --quit --keep-services'",
    "StrCmp $Updating 1 0 stop",
    "StrCmp $ForceFullStop 1 stop 0",
    "StrCpy $2 1",
    "Goto wait_start",
    "stop:",
    "--instance desktop --stop",
    "stopped:",
    'IfFileExists "${STOP_MARKER}" 0 done',
    "wait_start:",
    "StrCpy $1 0",
    "wait:",
    'Delete "$INSTDIR\\Linger.exe"',
  );
});

it("falls back once to --stop if Linger.exe stays locked after /update waits", () => {
  const stopInstall = expandUn(
    block("Function ${UN}StopLinger", "FunctionEnd"),
    "",
  );
  const waitSection = stopInstall.slice(stopInstall.indexOf("wait_start:"));
  order(
    waitSection,
    "wait_start:",
    "wait:",
    'Delete "$INSTDIR\\Linger.exe"',
    "IntCmp $1 20 wait_expired",
    "Sleep 500",
    "Goto wait",
    "wait_expired:",
    "StrCmp $2 1 0 done",
    "StrCpy $2 0",
    "StrCpy $ForceFullStop 1",
    "Goto stop",
    "done:",
  );
});

it("forces a full --stop on Retry in CloseLinger for installs only", () => {
  const closeRaw = block("Function ${UN}CloseLinger", "FunctionEnd");
  order(
    closeRaw,
    "again:",
    '!if "${UN}" == ""',
    "StrCpy $ForceFullStop 1",
    "!endif",
    "Call ${UN}StopLinger",
    "Goto retry",
  );
  const closeInstall = expandUn(closeRaw, "");
  order(closeInstall, "again:", "StrCpy $ForceFullStop 1", "Call StopLinger");
  const closeUninstall = expandUn(closeRaw, "un.");
  expect(closeUninstall).not.toContain("ForceFullStop");
  order(closeUninstall, "again:", "Call un.StopLinger", "Goto retry");
});

it("probes active versioned helpers and all app-* folders non-destructively before deleting outer Linger.exe during StopLinger and CloseLinger", () => {
  expect(script).toContain(
    '!define CUA_DRIVER_EXE "$ActiveVersionDir\\resources\\cli\\computer-tools\\cua\\cua-driver.exe"',
  );
  expect(script).toContain(
    '!define COMPUTER_DAEMON_EXE "$ActiveVersionDir\\resources\\computer\\linger-computer-daemon.exe"',
  );
  expect(script).toContain(
    '!define VERSION_EXE "$ActiveVersionDir\\Linger.exe"',
  );

  const resolve = block("Function ${UN}ResolveActiveVersionDir", "FunctionEnd");
  order(
    resolve,
    'IfFileExists "${CURRENT_POINTER}" read_pointer scan_app_dirs',
    "StrCmpS $8 '\"dir\"' found_key",
    "StrCmp $8 '\\' read_pointer_eof",
    "StrCmp $8 '/' read_pointer_eof",
    'StrCmp $8 "}" found_close_brace',
    'StrCmpS $8 "app-" 0 scan_app_dirs',
    'StrCmp $8 ".." scan_app_dirs',
    'IfFileExists "$INSTDIR\\$9\\Linger.exe" 0 scan_app_dirs',
    'StrCpy $ActiveVersionDir "$INSTDIR\\$9"',
    "scan_app_dirs:",
    'FindFirst $4 $5 "$INSTDIR\\app-*"',
    "Call ${UN}ParseAppSemver",
    "Call ${UN}CompareAppSemverDirs",
    "FindClose $4",
  );

  const probe = block("Function ${UN}ProbeAppLocks", "FunctionEnd");
  order(
    probe,
    'FileOpen $3 "${CUA_DRIVER_EXE}" a',
    'FileOpen $3 "${COMPUTER_DAEMON_EXE}" a',
    'FileOpen $3 "${VERSION_EXE}" a',
    'FileOpen $3 "${VERSION_DIR}\\Linger.exe" a',
    'FindFirst $4 $5 "$INSTDIR\\app-*"',
    'FileOpen $3 "$INSTDIR\\$5\\resources\\cli\\computer-tools\\cua\\cua-driver.exe" a',
    'FileOpen $3 "$INSTDIR\\$5\\resources\\computer\\linger-computer-daemon.exe" a',
    'FileOpen $3 "$INSTDIR\\$5\\Linger.exe" a',
    "FindClose $4",
  );
  expect(probe.match(/FileClose \$3/g)).toHaveLength(7);
  expect(probe).not.toContain("Delete ");

  const close = block("Function ${UN}CloseLinger", "FunctionEnd");
  order(
    close,
    "Call ${UN}ResolveActiveVersionDir",
    "Call ${UN}ProbeAppLocks",
    'StrCmp $3 "1" locked',
    'Delete "$INSTDIR\\Linger.exe"',
  );

  const stop = block("Function ${UN}StopLinger", "FunctionEnd");
  expect(stop).toContain("Call ${UN}ResolveActiveVersionDir");
  const stopWait = block("wait:", "IntOp $1 $1 + 1");
  order(
    stopWait,
    "Call ${UN}ProbeAppLocks",
    'StrCmp $3 "1" wait_locked',
    'Delete "$INSTDIR\\Linger.exe"',
  );
});

/**
 * Minimal deterministic interpreter for the pure-NSIS pointer/SemVer/lock
 * helper functions in installer.nsi so fallback and locking logic is executed
 * directly against the real NSIS source (both "" and "un." instantiations).
 */
function createNsisHelperRunner(
  un: "" | "un.",
  options: {
    readonly instDir: string;
    readonly version: string;
    readonly files: Readonly<Record<string, string>>;
    readonly lockedPaths?: ReadonlySet<string>;
  },
) {
  const versionDir = `${options.instDir}\\app-${options.version}`;
  const defines: Record<string, string> = {
    VERSION: options.version,
    APP_DIR_NAME: `app-${options.version}`,
    VERSION_DIR: versionDir,
    CURRENT_POINTER: `${options.instDir}\\current.json`,
    CUA_DRIVER_EXE:
      "$ActiveVersionDir\\resources\\cli\\computer-tools\\cua\\cua-driver.exe",
    COMPUTER_DAEMON_EXE:
      "$ActiveVersionDir\\resources\\computer\\linger-computer-daemon.exe",
    VERSION_EXE: "$ActiveVersionDir\\Linger.exe",
  };

  const fnNames = [
    "IsAllDigits",
    "CompareUintStrings",
    "StripCollisionSuffix",
    "ParseAppSemver",
    "CompareAppSemverDirs",
    "ResolveActiveVersionDir",
    "ProbeAppLocks",
  ];
  const functions = new Map<
    string,
    { lines: string[]; labels: Map<string, number> }
  >();

  for (const name of fnNames) {
    const raw = expandUn(block(`Function \${UN}${name}`, "FunctionEnd"), un);
    const lines: string[] = [];
    const labels = new Map<string, number>();
    for (const rawLine of raw.split(/\r?\n/).slice(1)) {
      const trimmed = rawLine.trim();
      if (!trimmed || trimmed.startsWith(";")) continue;
      if (/^[A-Za-z_][A-Za-z0-9_]*:$/.test(trimmed)) {
        labels.set(trimmed.slice(0, -1), lines.length);
      } else {
        lines.push(trimmed);
      }
    }
    functions.set(`${un}${name}`, { lines, labels });
  }

  const normalize = (p: string) => p.replaceAll("/", "\\").toLowerCase();
  const fileMap = new Map<string, string>();
  const origKeys = new Map<string, string>();
  for (const [k, v] of Object.entries(options.files)) {
    fileMap.set(normalize(k), v);
    origKeys.set(normalize(k), k.replaceAll("/", "\\"));
  }
  const locked = new Set(
    [...(options.lockedPaths ?? [])].map((p) => normalize(p)),
  );

  const vars: Record<string, string> = {
    INSTDIR: options.instDir,
    ActiveVersionDir: "",
    SemverMajor: "",
    SemverMinor: "",
    SemverPatch: "",
    SemverPre: "",
    "0": "",
    "1": "",
    "2": "",
    "3": "",
    "4": "",
    "5": "",
    "6": "",
    "7": "",
    "8": "",
    "9": "",
  };
  const stack: string[] = [];
  const openFiles = new Map<
    string,
    { mode: string; lines: string[]; idx: number }
  >();
  const openFinds = new Map<string, { entries: string[]; idx: number }>();
  let nextHandle = 1;
  let errorFlag = false;

  const tokenize = (line: string): string[] => {
    const out: string[] = [];
    let i = 0;
    while (i < line.length) {
      while (i < line.length && (line[i] === " " || line[i] === "\t")) i++;
      if (i >= line.length) break;
      const q = line[i];
      if (q === '"' || q === "'") {
        i++;
        let val = "";
        while (i < line.length && line[i] !== q) {
          val += line[i++];
        }
        i++; // closing quote
        out.push(val);
      } else {
        let val = "";
        while (i < line.length && line[i] !== " " && line[i] !== "\t") {
          val += line[i++];
        }
        out.push(val);
      }
    }
    return out;
  };

  const expand = (raw: string): string => {
    let s = raw;
    for (let pass = 0; pass < 3; pass++) {
      s = s.replace(/\$\{(\w+)\}/g, (_, k: string) => defines[k] ?? "");
      s = s
        .replace(/\$\\t/g, "\t")
        .replace(/\$\\r/g, "\r")
        .replace(/\$\\n/g, "\n");
      s = s.replace(
        /\$([0-9]|INSTDIR|ActiveVersionDir|SemverMajor|SemverMinor|SemverPatch|SemverPre)\b/g,
        (_, k: string) => vars[k] ?? "",
      );
    }
    return s;
  };
  const varName = (token: string): string => token.replace(/^\$/, "");

  const resolveJump = (
    target: string | undefined,
    pc: number,
    labels: Map<string, number>,
  ): number => {
    if (!target || target === "0") return pc + 1;
    if (/^[+-]\d+$/.test(target)) return pc + Number.parseInt(target, 10);
    const resolved = labels.get(target);
    if (resolved === undefined) {
      throw new Error(`Unknown NSIS jump target: ${target}`);
    }
    return resolved;
  };

  const call = (name: string): void => {
    const fn = functions.get(name);
    if (!fn) throw new Error(`Unknown NSIS function: ${name}`);
    let pc = 0;
    let steps = 0;
    while (pc < fn.lines.length) {
      if (++steps > 50_000) {
        throw new Error(`NSIS function ${name} exceeded step limit`);
      }
      const tokens = tokenize(fn.lines[pc]!);
      const op = tokens[0]!;
      if (op === "Push") {
        stack.push(expand(tokens[1]!));
        pc++;
      } else if (op === "Pop") {
        if (stack.length === 0) throw new Error(`Stack underflow in ${name}`);
        vars[varName(tokens[1]!)] = stack.pop()!;
        pc++;
      } else if (op === "Exch") {
        if (tokens.length === 1) {
          if (stack.length < 2) throw new Error(`Exch underflow in ${name}`);
          const a = stack.pop()!;
          const b = stack.pop()!;
          stack.push(a, b);
        } else {
          if (stack.length < 1) throw new Error(`Exch underflow in ${name}`);
          const vn = varName(tokens[1]!);
          const top = stack.pop()!;
          stack.push(vars[vn] ?? "");
          vars[vn] = top;
        }
        pc++;
      } else if (op === "StrCpy") {
        const dst = varName(tokens[1]!);
        const src = expand(tokens[2]!);
        const maxLenRaw = tokens[3] !== undefined ? expand(tokens[3]) : "";
        const startRaw = tokens[4] !== undefined ? expand(tokens[4]) : "";
        let start = startRaw ? Number.parseInt(startRaw, 10) : 0;
        if (start < 0) start = Math.max(0, src.length + start);
        const sliced =
          maxLenRaw === ""
            ? src.slice(start)
            : src.slice(
                start,
                start + Math.max(0, Number.parseInt(maxLenRaw, 10)),
              );
        vars[dst] = sliced;
        pc++;
      } else if (op === "StrLen") {
        vars[varName(tokens[1]!)] = String(expand(tokens[2]!).length);
        pc++;
      } else if (op === "IntOp") {
        const dst = varName(tokens[1]!);
        const a = Number.parseInt(expand(tokens[2]!), 10) || 0;
        const operator = tokens[3]!;
        const b = Number.parseInt(expand(tokens[4]!), 10) || 0;
        vars[dst] = String(operator === "+" ? a + b : a - b);
        pc++;
      } else if (op === "StrCmp" || op === "StrCmpS") {
        const a = expand(tokens[1]!);
        const b = expand(tokens[2]!);
        const eq =
          op === "StrCmpS" ? a === b : a.toLowerCase() === b.toLowerCase();
        pc = resolveJump(eq ? tokens[3] : tokens[4], pc, fn.labels);
      } else if (op === "IntCmp") {
        const a = Number.parseInt(expand(tokens[1]!), 10) || 0;
        const b = Number.parseInt(expand(tokens[2]!), 10) || 0;
        const target = a === b ? tokens[3] : a < b ? tokens[4] : tokens[5];
        pc = resolveJump(target, pc, fn.labels);
      } else if (op === "Goto") {
        pc = resolveJump(tokens[1], pc, fn.labels);
      } else if (op === "ClearErrors") {
        errorFlag = false;
        pc++;
      } else if (op === "IfErrors") {
        pc = resolveJump(errorFlag ? tokens[1] : tokens[2], pc, fn.labels);
        errorFlag = false;
      } else if (op === "IfFileExists") {
        const exists = fileMap.has(normalize(expand(tokens[1]!)));
        pc = resolveJump(exists ? tokens[2] : tokens[3], pc, fn.labels);
      } else if (op === "FileOpen") {
        const dst = varName(tokens[1]!);
        const filePath = normalize(expand(tokens[2]!));
        const mode = tokens[3]!;
        if (!fileMap.has(filePath) || (mode === "a" && locked.has(filePath))) {
          vars[dst] = "";
          errorFlag = true;
        } else {
          const handle = `f${nextHandle++}`;
          const content = fileMap.get(filePath)!;
          const lines =
            content === "" ? [] : (content.match(/[^\n]*\n|[^\n]+/g) ?? []);
          openFiles.set(handle, { mode, lines, idx: 0 });
          vars[dst] = handle;
        }
        pc++;
      } else if (op === "FileRead") {
        const handle = expand(tokens[1]!);
        const dst = varName(tokens[2]!);
        const state = openFiles.get(handle);
        if (!state || state.idx >= state.lines.length) {
          vars[dst] = "";
          errorFlag = true;
        } else {
          vars[dst] = state.lines[state.idx++]!;
        }
        pc++;
      } else if (op === "FileClose") {
        const handle = expand(tokens[1]!);
        if (!openFiles.delete(handle)) {
          throw new Error(`Closing unknown/already-closed handle ${handle}`);
        }
        pc++;
      } else if (op === "FindFirst") {
        const hDst = varName(tokens[1]!);
        const fDst = varName(tokens[2]!);
        const pattern = expand(tokens[3]!);
        const dirPrefix = normalize(pattern.replace(/\\app-\*$/, "") + "\\");
        const matched = new Set<string>();
        for (const [normKey, orig] of origKeys.entries()) {
          if (!normKey.startsWith(dirPrefix)) continue;
          const rest = orig.slice(dirPrefix.length);
          const seg = rest.split("\\")[0]!;
          if (seg.toLowerCase().startsWith("app-")) {
            matched.add(seg);
          }
        }
        const entries = [...matched];
        if (entries.length === 0) {
          vars[hDst] = "";
          vars[fDst] = "";
          errorFlag = true;
        } else {
          const handle = `d${nextHandle++}`;
          openFinds.set(handle, { entries, idx: 1 });
          vars[hDst] = handle;
          vars[fDst] = entries[0]!;
        }
        pc++;
      } else if (op === "FindNext") {
        const handle = expand(tokens[1]!);
        const fDst = varName(tokens[2]!);
        const state = openFinds.get(handle);
        if (!state || state.idx >= state.entries.length) {
          vars[fDst] = "";
          errorFlag = true;
        } else {
          vars[fDst] = state.entries[state.idx++]!;
        }
        pc++;
      } else if (op === "FindClose") {
        const handle = expand(tokens[1]!);
        if (!openFinds.delete(handle)) {
          throw new Error(`FindClose on unknown handle ${handle}`);
        }
        pc++;
      } else if (op === "Call") {
        call(tokens[1]!);
        pc++;
      } else if (op === "System::Call") {
        const spec = tokens[1]!;
        const match = spec.match(
          /CompareStringOrdinal\(w r(\d), i -1, w r(\d), i -1, i 0\) i \.r(\d)/,
        );
        if (!match) throw new Error(`Unsupported System::Call: ${spec}`);
        const a = vars[match[1]!] ?? "";
        const b = vars[match[2]!] ?? "";
        vars[match[3]!] = a === b ? "2" : a < b ? "1" : "3";
        pc++;
      } else {
        throw new Error(
          `Unsupported NSIS instruction in ${name}: ${fn.lines[pc]}`,
        );
      }
    }
  };

  return { call, vars, stack, openFiles, openFinds, functions };
}

it("has zero dangling or unreferenced NSIS labels across both install and uninstall helper expansions", () => {
  for (const un of ["", "un."] as const) {
    const runner = createNsisHelperRunner(un, {
      instDir: "C:\\Users\\dev\\AppData\\Local\\Programs\\Linger",
      version: "0.2.9",
      files: {},
    });
    for (const [fnName, { lines, labels }] of runner.functions) {
      const referenced = new Set<string>();
      for (const line of lines) {
        for (const label of labels.keys()) {
          if (new RegExp(`\\b${label}\\b`).test(line)) {
            referenced.add(label);
          }
        }
      }
      for (const label of labels.keys()) {
        expect(
          referenced.has(label),
          `unreferenced label ${label} in ${fnName}`,
        ).toBe(true);
      }
    }
  }
});

it("resolves current.json, falls back to highest valid semver app-* on corrupt/missing pointer, and probes all app-* locks", () => {
  const instDir = "C:\\Users\\dev\\AppData\\Local\\Programs\\Linger";

  for (const un of ["", "un."] as const) {
    // 1. Valid current.json selects pointed version even when a newer app-* exists.
    {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.10",
        files: {
          [`${instDir}\\current.json`]:
            '{"schema":1,"version":"0.2.8","dir":"app-0.2.8"}\n',
          [`${instDir}\\app-0.2.8\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.9\\Linger.exe`]: "exe",
        },
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(r.vars.ActiveVersionDir).toBe(`${instDir}\\app-0.2.8`);
      expect(r.stack).toEqual([]);
      expect(r.openFiles.size).toBe(0);
      expect(r.openFinds.size).toBe(0);
    }

    // 2. Truncated/corrupt/stale/traversal current.json falls back to highest valid semver app-*.
    for (const badPointer of [
      '{"schema":1,"version":"0.2.8","dir":"app-0.2.8"', // truncated missing '}'
      '{"schema":1,"version":"0.2.8","dir":"app-0.2.', // truncated mid-value
      "not json at all",
      "",
      '{"schema":1,"version":"0.2.7","dir":"app-0.2.7"}\n', // missing dir
      '{"schema":1,"version":"0.2.8","dir":"app-../evil"}\n', // traversal
    ]) {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.11",
        files: {
          [`${instDir}\\current.json`]: badPointer,
          [`${instDir}\\Linger.exe`]: "thin",
          [`${instDir}\\app-backup\\Linger.exe`]: "junk",
          [`${instDir}\\app-0.2.8\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.10-canary.9\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.10-canary.10\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.9\\Linger.exe`]: "exe",
        },
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(
        r.vars.ActiveVersionDir,
        `pointer=${JSON.stringify(badPointer)}`,
      ).toBe(`${instDir}\\app-0.2.10-canary.10`);
      expect(r.stack).toEqual([]);
      expect(r.openFiles.size).toBe(0);
      expect(r.openFinds.size).toBe(0);
    }

    // 3. Stable beats prerelease, collision timestamp suffix strips cleanly, and dirName breaks ties.
    {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.11",
        files: {
          [`${instDir}\\app-0.2.10-canary.12\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.10\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.10-1700000000000\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.10-canary.12-1700000000000-1\\Linger.exe`]:
            "exe",
        },
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(r.vars.ActiveVersionDir).toBe(
        `${instDir}\\app-0.2.10-1700000000000`,
      );
      expect(r.stack).toEqual([]);
      expect(r.openFiles.size).toBe(0);
      expect(r.openFinds.size).toBe(0);
    }

    // 4. Legacy flat install (no current.json, no app-*) falls back to $INSTDIR.
    {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.9",
        files: {
          [`${instDir}\\Linger.exe`]: "legacy",
        },
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(r.vars.ActiveVersionDir).toBe(instDir);
    }

    // 5. Fresh install falls back to ${VERSION_DIR}.
    {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.9",
        files: {},
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(r.vars.ActiveVersionDir).toBe(`${instDir}\\app-0.2.9`);
    }

    // 6. ProbeAppLocks catches a locked helper in an older app-* folder even when
    //    current.json is corrupt and a newer app-* exists, and closes all handles.
    {
      const lockedDaemon = `${instDir}\\app-0.2.8\\resources\\computer\\linger-computer-daemon.exe`;
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.10",
        files: {
          [`${instDir}\\current.json`]: "{truncated",
          [`${instDir}\\Linger.exe`]: "thin",
          [`${instDir}\\app-0.2.8\\Linger.exe`]: "exe",
          [lockedDaemon]: "daemon",
          [`${instDir}\\app-0.2.9\\Linger.exe`]: "exe",
        },
        lockedPaths: new Set([lockedDaemon]),
      });
      r.call(`${un}ResolveActiveVersionDir`);
      expect(r.vars.ActiveVersionDir).toBe(`${instDir}\\app-0.2.9`);
      r.call(`${un}ProbeAppLocks`);
      expect(r.stack.pop()).toBe("1");
      expect(r.stack).toEqual([]);
      expect(r.openFiles.size).toBe(0);
      expect(r.openFinds.size).toBe(0);
    }

    // 7. ProbeAppLocks returns "0" once every binary is unlocked.
    {
      const r = createNsisHelperRunner(un, {
        instDir,
        version: "0.2.10",
        files: {
          [`${instDir}\\current.json`]:
            '{"schema":1,"version":"0.2.9","dir":"app-0.2.9"}\n',
          [`${instDir}\\Linger.exe`]: "thin",
          [`${instDir}\\app-0.2.9\\Linger.exe`]: "exe",
          [`${instDir}\\app-0.2.9\\resources\\computer\\linger-computer-daemon.exe`]:
            "daemon",
        },
      });
      r.call(`${un}ResolveActiveVersionDir`);
      r.call(`${un}ProbeAppLocks`);
      expect(r.stack.pop()).toBe("0");
      expect(r.stack).toEqual([]);
      expect(r.openFiles.size).toBe(0);
      expect(r.openFinds.size).toBe(0);
    }
  }
});

it("always runs --stop for manual overwrite installs and uninstalls", () => {
  const stopRaw = block("Function ${UN}StopLinger", "FunctionEnd");
  // Manual overwrite installs leave $Updating unset, so StrCmp $Updating 1 0 stop
  // branches directly to stop: before setting $2 = 1 or jumping to wait_start.
  const stopInstall = expandUn(stopRaw, "");
  order(
    stopInstall,
    "StrCpy $2 0",
    "ExecWait '\"$INSTDIR\\Linger.exe\" --quit --keep-services'",
    "StrCmp $Updating 1 0 stop",
    "StrCpy $2 1",
    "Goto wait_start",
    "stop:",
    "--instance desktop --stop",
  );

  // Uninstall excludes the entire /update fast path and fallback labels so
  // un.StopLinger always runs --stop with no unused labels or variables.
  const stopUninstall = expandUn(stopRaw, "un.");
  expect(stopUninstall).not.toContain("$Updating");
  expect(stopUninstall).not.toContain("$ForceFullStop");
  expect(stopUninstall).not.toContain("$2");
  expect(stopUninstall).not.toContain("wait_start");
  expect(stopUninstall).not.toContain("wait_expired");
  order(
    stopUninstall,
    'IfFileExists "${STOP_MARKER}" 0 stop',
    "ExecWait '\"$INSTDIR\\Linger.exe\" --quit --keep-services'",
    "stop:",
    "--instance desktop --stop",
    "IDRETRY stop",
    "stopped:",
    'IfFileExists "${STOP_MARKER}" 0 done',
    "wait:",
    'Delete "$INSTDIR\\Linger.exe"',
    "IntCmp $1 20 done",
    "Goto wait",
    "done:",
  );
});

it("detects fresh, upgrade, legacy, and same-version reinstall modes in .onInit", () => {
  const init = block("Function .onInit", "FunctionEnd");
  order(
    init,
    'StrCpy $InstallMode "fresh"',
    'IfFileExists "$INSTDIR\\Linger.exe" detect_current',
    'IfFileExists "${LEGACY_INSTDIR}\\Linger.exe" detect_legacy',
    "detect_current:",
    'ReadRegStr $0 HKCU "${UNINSTALL_KEY}" "InstallLocation"',
    'StrCmp $0 "$INSTDIR" 0 mark_upgrade_unknown',
    'ReadRegStr $InstalledVersion HKCU "${UNINSTALL_KEY}" "DisplayVersion"',
    'StrCmp $InstalledVersion "${VERSION}" mark_reinstall',
    'StrCpy $InstallMode "upgrade"',
    "mark_reinstall:",
    'StrCpy $InstallMode "reinstall"',
    "detect_legacy:",
    "mark_upgrade_unknown:",
    'StrCpy $InstalledVersion ""',
    'StrCpy $InstallMode "upgrade"',
  );
});

it("customizes welcome copy, read-only install path, and Install/Update/Reinstall CTA verbs", () => {
  const welcome = block("Function ShowWelcome", "FunctionEnd");
  order(
    welcome,
    "GetDlgItem $0 $HWNDPARENT 1",
    'StrCmp $InstallMode "reinstall" mode_reinstall',
    'StrCmp $InstallMode "upgrade" mode_upgrade',
    'SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_FRESH)"',
    'SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_FRESH)"',
    'SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_FRESH)"',
    "mode_upgrade:",
    'SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_UPGRADE)"',
    'SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_UPGRADE)"',
    'StrCmp $InstalledVersion "" upgrade_unknown',
    'SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_UPGRADE)"',
    "upgrade_unknown:",
    'SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_UPGRADE_UNKNOWN)"',
    "mode_reinstall:",
    'SendMessage $mui.WelcomePage.Title ${WM_SETTEXT} 0 "STR:$(WELCOME_TITLE_REINSTALL)"',
    'SendMessage $mui.WelcomePage.Text ${WM_SETTEXT} 0 "STR:$(WELCOME_TEXT_REINSTALL)"',
    'SendMessage $0 ${WM_SETTEXT} 0 "STR:$(WELCOME_BTN_REINSTALL)"',
  );

  // Every welcome text variant displays the read-only $INSTDIR path.
  for (const key of [
    "WELCOME_TEXT_FRESH",
    "WELCOME_TEXT_UPGRADE",
    "WELCOME_TEXT_UPGRADE_UNKNOWN",
    "WELCOME_TEXT_REINSTALL",
  ]) {
    const match = script.match(
      new RegExp(`LangString ${key} \\$\\{LANG_ENGLISH\\} "([^"]+)"`),
    );
    expect(match?.[1]).toContain("$INSTDIR");
  }
});

it("bundles valid 24-bit Linger NSIS bitmaps and stages them with UTF-8 locale includes", () => {
  const winDir = path.join(
    path.dirname(fileURLToPath(import.meta.url)),
    "../../packaging/win",
  );
  const readBmpInfo = (filename: string) => {
    const buf = readFileSync(path.join(winDir, filename));
    expect(buf.subarray(0, 2).toString("ascii")).toBe("BM");
    expect(buf.readUInt32LE(14)).toBe(40); // Windows 3.x BITMAPINFOHEADER
    return {
      width: buf.readInt32LE(18),
      height: Math.abs(buf.readInt32LE(22)),
      bpp: buf.readUInt16LE(28),
      compression: buf.readUInt32LE(30),
    };
  };

  expect(readBmpInfo("linger-nsis-sidebar-164x314.bmp")).toEqual({
    width: 164,
    height: 314,
    bpp: 24,
    compression: 0,
  });
  expect(readBmpInfo("linger-nsis-header-150x57.bmp")).toEqual({
    width: 150,
    height: 57,
    bpp: 24,
    compression: 0,
  });

  expect(script).toContain(
    '!define MUI_WELCOMEFINISHPAGE_BITMAP "linger-nsis-sidebar-164x314.bmp"',
  );
  expect(script).toContain(
    '!define MUI_WELCOMEFINISHPAGE_BITMAP_STRETCH "AspectFitHeight"',
  );
  expect(script).toContain("!define MUI_HEADERIMAGE");
  expect(script).toContain("!define MUI_HEADERIMAGE_RIGHT");
  expect(script).toContain(
    '!define MUI_HEADERIMAGE_BITMAP "linger-nsis-header-150x57.bmp"',
  );
  expect(script).toContain(
    '!define MUI_HEADERIMAGE_BITMAP_STRETCH "AspectFitHeight"',
  );

  const packager = readFileSync(path.join(winDir, "package.py"), "utf8");
  expect(installerScript).toContain('!include "versioned-layout.nsh"');
  expect(installerScript).not.toContain("!macro RESOLVE_ACTIVE_VERSION_DIR");
  expect(packager).toContain("versioned-layout.nsh");
  expect(packager).toContain("linger-nsis-sidebar-164x314.bmp");
  expect(packager).toContain("linger-nsis-header-150x57.bmp");
  expect(packager).toContain("win-installer-zh-CN.nsh");
  expect(packager).toContain('"-INPUTCHARSET", "UTF8"');
});

it("keeps English and SimpChinese NSIS LangStrings and placeholders in 1-to-1 parity", () => {
  const zhPath = path.join(
    path.dirname(fileURLToPath(import.meta.url)),
    "../i18n/locales/win-installer-zh-CN.nsh",
  );
  const zhScript = readFileSync(zhPath, "utf8");
  const parseLangStrings = (source: string, lang: string) => {
    const entries = new Map<string, string>();
    const re = new RegExp(
      `^LangString\\s+(\\w+)\\s+\\$\\{${lang}\\}\\s+"(.*)"$`,
      "gm",
    );
    for (const match of source.matchAll(re)) {
      entries.set(match[1]!, match[2]!);
    }
    return entries;
  };
  const placeholders = (text: string) =>
    [
      ...text.matchAll(
        /\$\{PRODUCT_NAME\}|\$\{VERSION\}|\$INSTDIR|\$InstalledVersion/g,
      ),
    ]
      .map((match) => match[0])
      .sort();

  const en = parseLangStrings(script, "LANG_ENGLISH");
  const zh = parseLangStrings(zhScript, "LANG_SIMPCHINESE");
  expect(en.size).toBeGreaterThanOrEqual(20);
  expect([...zh.keys()].sort()).toEqual([...en.keys()].sort());
  for (const [key, enText] of en) {
    expect(placeholders(zh.get(key)!), `placeholders for ${key}`).toEqual(
      placeholders(enText),
    );
  }
});

it("defaults flavor defines to stable and gates legacy Simplex migration behind ALLOW_LEGACY_MIGRATION", () => {
  expect(script).toContain('!define PRODUCT_NAME "Linger"');
  expect(script).toContain('!define INSTALL_DIR_NAME "Linger"');
  expect(script).toContain(
    '!define UNINSTALL_KEY "Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\Linger"',
  );
  expect(script).toContain('!define SHORTCUT_NAME "Linger.lnk"');
  expect(script).toContain(
    '!define APP_ID "com.simplexai.linger.desktop.preview"',
  );
  expect(script).toContain("!define ALLOW_LEGACY_MIGRATION 1");
  expect(script.match(/!if \$\{ALLOW_LEGACY_MIGRATION\} != 0/g)).toHaveLength(
    4,
  );
});
