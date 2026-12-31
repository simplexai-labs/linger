import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { expect, it } from "vitest";

// makensis runs only in the Windows packaging; these check how its script
// stops Linger before files are replaced or removed.
const script = readFileSync(
  path.join(
    path.dirname(fileURLToPath(import.meta.url)),
    "../../packaging/win/installer.nsi",
  ),
  "utf8",
);
const versionedHelper = readFileSync(
  path.join(
    path.dirname(fileURLToPath(import.meta.url)),
    "../../packaging/win/versioned-layout.nsh",
  ),
  "utf8",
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

it("stops an earlier release before an install replaces its files", () => {
  order(
    block('Section "Linger"', "SectionEnd"),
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
    'SetOutPath "$INSTDIR"',
    'CopyFiles /SILENT /FILESONLY "${VERSION_DIR}\\resources\\launcher\\Linger.exe" "$INSTDIR\\Linger.exe"',
    'FileOpen $0 "${CURRENT_POINTER}" w',
    'FileOpen $0 "${STOP_MARKER}" w',
  );
});

it("stores pre-compressed archives uncompressed while keeping regular files compressed", () => {
  const section = block('Section "Linger"', "SectionEnd");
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
  ).toMatch(/^; Place the outer thin launcher/);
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
    "Call ResolveActiveVersionDir",
    "${STAGE}\\resources\\app\\dist\\installer\\installer.js",
    'IfFileExists "$ActiveVersionDir\\resources\\app\\dist\\installer\\distribution.json"',
    'CopyFiles /SILENT "$ActiveVersionDir\\resources\\app\\dist\\installer\\distribution.json" "$PLUGINSDIR"',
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
    'LangString PROGRESS_SUB_UPDATING ${LANG_ENGLISH} "Updating Linger to ${VERSION}..."',
  );
  // A custom folder from /D= stays where it is.
  expect(script).toContain(
    'InstallDirRegKey HKCU "${UNINSTALL_KEY}" "InstallLocation"',
  );
});

it("starts the earlier app after a failed update only if no file was replaced", () => {
  order(
    block('Section "Linger"', "SectionEnd"),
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

it("probes bundled computer helpers across every versioned app-* folder and flat $INSTDIR before deleting Linger.exe", () => {
  const close = block("Function ${UN}CloseLinger", "FunctionEnd");
  expect(close).not.toContain("ResolveActiveVersionDir");
  order(
    close,
    "Call ${UN}ProbeAppLocks",
    "Pop $3",
    'StrCmp $3 "1" locked',
    'Delete "$INSTDIR\\Linger.exe"',
  );
  const stop = block("Function ${UN}StopLinger", "FunctionEnd");
  expect(stop).not.toContain("ResolveActiveVersionDir");
  const stopWait = block("wait:", "IntOp $1 $1 + 1");
  order(
    stopWait,
    "Call ${UN}ProbeAppLocks",
    "Pop $3",
    'StrCmp $3 "1" wait_locked',
    'Delete "$INSTDIR\\Linger.exe"',
  );

  expect(script).toContain('!include "versioned-layout.nsh"');
  const probe = versionedHelper.slice(
    versionedHelper.indexOf("Function ${UN}ProbeAppLocks"),
  );
  order(
    probe,
    "Push $0",
    "Push $1",
    "Push $2",
    "Push $3",
    'FindFirst $0 $1 "$INSTDIR\\app-*"',
    'FileOpen $3 "$INSTDIR\\$1\\resources\\cli\\computer-tools\\cua\\cua-driver.exe" a',
    'FileOpen $3 "$INSTDIR\\$1\\resources\\computer\\linger-computer-daemon.exe" a',
    'FileOpen $3 "$INSTDIR\\$1\\Linger.exe" a',
    "FindClose $0",
    'FileOpen $3 "$INSTDIR\\resources\\cli\\computer-tools\\cua\\cua-driver.exe" a',
    'FileOpen $3 "$INSTDIR\\resources\\computer\\linger-computer-daemon.exe" a',
    "probe_done:",
    "Pop $3",
    "Exch $2",
    "Exch\n",
    "Pop $1",
    "Exch\n",
    "Pop $0",
  );
  expect(probe).not.toContain('Delete "$INSTDIR\\$1\\');

  // Verify the exact NSIS stack unwind leaves $0-$3 intact and returns RESULT on top.
  const regs: Record<string, string> = {
    $0: "old0",
    $1: "old1",
    $2: "old2",
    $3: "old3",
  };
  const stack: string[] = [];
  for (const r of ["$0", "$1", "$2", "$3"]) stack.push(regs[r]!);
  regs.$0 = "findHandle";
  regs.$1 = "app-0.2.9";
  regs.$2 = "1"; // RESULT
  regs.$3 = "fileHandle";
  const unwindLines = probe
    .slice(probe.indexOf("probe_done:"), probe.indexOf("FunctionEnd"))
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => /^(Pop|Exch)\b/.test(line));
  for (const op of unwindLines) {
    if (op === "Exch") {
      const a = stack.pop()!;
      const b = stack.pop()!;
      stack.push(a, b);
    } else if (op.startsWith("Exch ")) {
      const reg = op.slice(5);
      const top = stack.pop()!;
      stack.push(regs[reg]!);
      regs[reg] = top;
    } else if (op.startsWith("Pop ")) {
      const reg = op.slice(4);
      regs[reg] = stack.pop()!;
    }
  }
  expect(regs).toEqual({ $0: "old0", $1: "old1", $2: "old2", $3: "old3" });
  expect(stack).toEqual(["1"]);
});

it("keeps versioned-layout.nsh minimal: validates schema:1 and safe app-* dir in current.json with simple app-* fallback", () => {
  // No duplicated SemVer parser or dead macros in NSIS.
  expect(versionedHelper).not.toContain("LogicLib.nsh");
  expect(versionedHelper).not.toContain("un.ResolveActiveVersionDir");
  expect(versionedHelper).not.toContain("ParseAppSemver");
  expect(versionedHelper).not.toContain("CompareAppSemverDirs");
  expect(versionedHelper).not.toContain("StripCollisionSuffix");

  const resolve = versionedHelper.slice(
    versionedHelper.indexOf("Function ResolveActiveVersionDir"),
    versionedHelper.indexOf("Function ${UN}ProbeAppLocks"),
  );
  order(
    resolve,
    'IfFileExists "$INSTDIR\\current.json" 0 scan_fallback',
    "IntCmp $3 $2 check_dir 0 check_dir",
    '"schema"',
    "IntCmp $3 $2 read_line 0 read_line",
    '"dir"',
    "IntCmp $3 $2 dir_unterminated 0 dir_unterminated",
    'StrCmp $4 "\\"',
    'StrCmp $4 "/"',
    'StrCmp $5 "1" 0 scan_fallback',
    'StrCmp $4 "app-" 0 scan_fallback',
    "IntCmp $3 $2 pointer_path_ok 0 pointer_path_ok",
    'StrCmp $4 ".." scan_fallback',
    'IfFileExists "$INSTDIR\\$6\\Linger.exe" 0 scan_fallback',
    'StrCpy $ActiveVersionDir "$INSTDIR\\$6"',
    "scan_fallback:",
    'FindFirst $0 $1 "$INSTDIR\\app-*"',
    'IfFileExists "$INSTDIR\\$1\\Linger.exe" 0 scan_next',
  );

  // Execute the actual ResolveActiveVersionDir NSIS instructions to verify
  // IntCmp loop bounds, schema:1 gating, traversal rejection, and fallback.
  const runResolve = (opts: {
    currentJson?: string;
    appDirs: readonly string[];
    existingFiles: ReadonlySet<string>;
  }): string => {
    const rawLines = resolve
      .slice(0, resolve.indexOf("FunctionEnd"))
      .split(/\r?\n/)
      .map((l) => l.replace(/;.*$/, "").trim())
      .filter((l) => l.length > 0 && !l.startsWith("Function "));
    const labels = new Map<string, number>();
    const insts: string[] = [];
    for (const line of rawLines) {
      if (line.endsWith(":")) {
        labels.set(line.slice(0, -1), insts.length);
      } else {
        insts.push(line);
      }
    }
    const vars: Record<string, string> = {
      $INSTDIR: "C:\\Linger",
      $ActiveVersionDir: "",
      $0: "",
      $1: "",
      $2: "",
      $3: "",
      $4: "",
      $5: "",
      $6: "",
    };
    const expand = (token: string): string => {
      const unquoted =
        (token.startsWith('"') && token.endsWith('"')) ||
        (token.startsWith("'") && token.endsWith("'"))
          ? token.slice(1, -1)
          : token;
      return unquoted
        .replace(/\$\\t/g, "\t")
        .replace(/\$\\r/g, "\r")
        .replace(/\$\\n/g, "\n")
        .replace(/\$ActiveVersionDir|\$INSTDIR|\$[0-6]/g, (m) => vars[m] ?? "");
    };
    const splitArgs = (line: string): string[] => {
      const args: string[] = [];
      let i = 0;
      while (i < line.length) {
        while (i < line.length && /\s/.test(line[i]!)) i++;
        if (i >= line.length) break;
        const q = line[i] === '"' || line[i] === "'" ? line[i] : "";
        const start = i;
        if (q) {
          i++;
          while (i < line.length && line[i] !== q) i++;
          i++;
          args.push(line.slice(start, i));
        } else {
          while (i < line.length && !/\s/.test(line[i]!)) i++;
          args.push(line.slice(start, i));
        }
      }
      return args;
    };
    const jsonLines =
      opts.currentJson !== undefined
        ? opts.currentJson.split(/(?<=\n)/)
        : undefined;
    let fileCursor = 0;
    let findCursor = 0;
    let errFlag = false;
    let pc = 0;
    const jump = (target: string | undefined): number => {
      if (!target || target === "0") return pc + 1;
      if (target.startsWith("+")) return pc + Number(target.slice(1));
      const dest = labels.get(target);
      expect(dest, `missing label ${target}`).toBeDefined();
      return dest!;
    };
    for (let steps = 0; pc < insts.length && steps < 20_000; steps++) {
      const parts = splitArgs(insts[pc]!);
      const op = parts[0]!;
      if (
        op === "Push" ||
        op === "Pop" ||
        op === "FileClose" ||
        op === "FindClose"
      ) {
        pc++;
      } else if (op === "ClearErrors") {
        errFlag = false;
        pc++;
      } else if (op === "Goto") {
        pc = jump(parts[1]);
      } else if (op === "IfErrors") {
        pc = errFlag ? jump(parts[1]) : jump(parts[2]);
      } else if (op === "IfFileExists") {
        const exists = opts.existingFiles.has(expand(parts[1]!));
        pc = exists ? jump(parts[2]) : jump(parts[3]);
      } else if (op === "FileOpen") {
        errFlag = jsonLines === undefined;
        fileCursor = 0;
        pc++;
      } else if (op === "FileRead") {
        if (!jsonLines || fileCursor >= jsonLines.length) {
          errFlag = true;
          vars[parts[2]!] = "";
        } else {
          vars[parts[2]!] = jsonLines[fileCursor++]!;
        }
        pc++;
      } else if (op === "FindFirst") {
        findCursor = 0;
        if (opts.appDirs.length === 0) {
          errFlag = true;
          vars[parts[2]!] = "";
        } else {
          vars[parts[2]!] = opts.appDirs[findCursor++]!;
        }
        pc++;
      } else if (op === "FindNext") {
        if (findCursor >= opts.appDirs.length) {
          errFlag = true;
          vars[parts[2]!] = "";
        } else {
          vars[parts[2]!] = opts.appDirs[findCursor++]!;
        }
        pc++;
      } else if (op === "StrLen") {
        vars[parts[1]!] = String(expand(parts[2]!).length);
        pc++;
      } else if (op === "StrCpy") {
        const src = expand(parts[2]!);
        const maxLen =
          parts[3] !== undefined ? Number(expand(parts[3])) : undefined;
        const offset = parts[4] !== undefined ? Number(expand(parts[4])) : 0;
        vars[parts[1]!] =
          maxLen !== undefined
            ? src.slice(offset, offset + maxLen)
            : src.slice(offset);
        pc++;
      } else if (op === "IntOp") {
        vars[parts[1]!] = String(
          Number(expand(parts[2]!)) + Number(expand(parts[4]!)),
        );
        pc++;
      } else if (op === "StrCmp") {
        const eq =
          expand(parts[1]!).toLowerCase() === expand(parts[2]!).toLowerCase();
        pc = eq ? jump(parts[3]) : jump(parts[4]);
      } else if (op === "IntCmp") {
        const a = Number(expand(parts[1]!));
        const b = Number(expand(parts[2]!));
        pc = a === b ? jump(parts[3]) : a < b ? jump(parts[4]) : jump(parts[5]);
      } else {
        throw new Error(`unexpected NSIS op: ${op}`);
      }
    }
    return vars.$ActiveVersionDir!;
  };

  const baseFiles = new Set([
    "C:\\Linger\\current.json",
    "C:\\Linger\\app-0.2.8\\Linger.exe",
    "C:\\Linger\\app-0.2.9\\Linger.exe",
  ]);
  // Valid current.json selects app-0.2.9 even when app-0.2.8 comes first in FindFirst.
  expect(
    runResolve({
      currentJson: '{"schema":1,"version":"0.2.9","dir":"app-0.2.9"}\n',
      appDirs: ["app-0.2.8", "app-0.2.9"],
      existingFiles: baseFiles,
    }),
  ).toBe("C:\\Linger\\app-0.2.9");
  // Multi-digit schema:10 is rejected and falls back to first app-*.
  expect(
    runResolve({
      currentJson: '{"schema":10,"version":"0.2.9","dir":"app-0.2.9"}\n',
      appDirs: ["app-0.2.8", "app-0.2.9"],
      existingFiles: baseFiles,
    }),
  ).toBe("C:\\Linger\\app-0.2.8");
  // Traversal `..` or slash inside dir is rejected and falls back to first app-*.
  expect(
    runResolve({
      currentJson: '{"schema":1,"version":"0.2.9","dir":"app-..evil"}\n',
      appDirs: ["app-0.2.8", "app-0.2.9"],
      existingFiles: new Set([
        ...baseFiles,
        "C:\\Linger\\app-..evil\\Linger.exe",
      ]),
    }),
  ).toBe("C:\\Linger\\app-0.2.8");
  expect(
    runResolve({
      currentJson: '{"schema":1,"version":"0.2.9","dir":"app-0.2.9/sub"}\n',
      appDirs: ["app-0.2.8", "app-0.2.9"],
      existingFiles: baseFiles,
    }),
  ).toBe("C:\\Linger\\app-0.2.8");
  // Flat install with no current.json and no app-* stays at $INSTDIR.
  expect(
    runResolve({
      appDirs: [],
      existingFiles: new Set(["C:\\Linger\\Linger.exe"]),
    }),
  ).toBe("C:\\Linger");
});

it("aborts if outer launcher copy or current.json write fails, then sweeps aligned legacy flat files including resources\\app before writing compat markers", () => {
  const section = block('Section "Linger"', "SectionEnd");
  order(
    section,
    "ClearErrors",
    'CopyFiles /SILENT /FILESONLY "${VERSION_DIR}\\resources\\launcher\\Linger.exe" "$INSTDIR\\Linger.exe"',
    "IfErrors launcher_copy_failed",
    'IfFileExists "$INSTDIR\\Linger.exe" launcher_copy_ok',
    'Abort "Failed to install Linger launcher."',
    "ClearErrors",
    'FileOpen $0 "${CURRENT_POINTER}" w',
    'FileWrite $0 \'{"schema":1,"version":"${VERSION}","dir":"${APP_DIR_NAME}"}$\\n\'',
    "IfErrors pointer_write_failed",
    'IfFileExists "${CURRENT_POINTER}" pointer_write_ok',
    'Abort "Failed to write Linger version pointer."',
    'RMDir /r "$INSTDIR\\resources\\app"',
    'FileOpen $0 "${STOP_MARKER}" w',
    'CreateDirectory "$INSTDIR\\resources\\app\\dist\\installer"',
    'FileOpen $0 "${INSTALLER_SCRIPT}" w',
  );
  for (const expected of [
    'RMDir /r "$INSTDIR\\resources\\app"',
    'RMDir /r "$INSTDIR\\locales"',
    'RMDir /r "$INSTDIR\\swiftshader"',
    'RMDir /r "$INSTDIR\\resources\\cli"',
    'RMDir /r "$INSTDIR\\resources\\computer"',
    'RMDir /r "$INSTDIR\\resources\\runtime"',
    'RMDir /r "$INSTDIR\\resources\\launcher"',
    'Delete "$INSTDIR\\resources\\linger.ico"',
    'Delete "$INSTDIR\\LICENSES.chromium.html"',
    'Delete "$INSTDIR\\version"',
  ]) {
    expect(section).toContain(expected);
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
    [...text.matchAll(/\$\{VERSION\}|\$INSTDIR|\$InstalledVersion/g)]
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

it("checks native 64-bit VC++ runtime after writing files, skipping silent and /update installs", () => {
  expect(script).toContain('!include "x64.nsh"');
  expect(script).toContain(
    '!define VCREDIST_DOWNLOAD_URL "https://aka.ms/vs/17/release/vc_redist.x64.exe"',
  );
  expect(script).toContain(
    'LangString VCREDIST_MISSING_PROMPT ${LANG_ENGLISH} "Local AI models require Microsoft Visual C++ 2015-2022 Redistributable (x64) version 14.40 or newer, which is missing or outdated on this PC.$\\r$\\n$\\r$\\nDownload the official Microsoft installer (vc_redist.x64.exe) now? (You can still continue installing Linger and install it later.)"',
  );
  const zhScript = readFileSync(
    path.join(
      path.dirname(fileURLToPath(import.meta.url)),
      "../i18n/locales/win-installer-zh-CN.nsh",
    ),
    "utf8",
  );
  const zhPromptLine = zhScript
    .split(/\r?\n/)
    .find((line) => line.startsWith("LangString VCREDIST_MISSING_PROMPT "));
  expect(zhPromptLine).toContain("vc_redist.x64.exe");

  order(
    block('Section "Linger"', "SectionEnd"),
    'WriteRegDWORD HKCU "${UNINSTALL_KEY}" "NoRepair" 1',
    "Call CheckVcRedist",
  );

  const check = block("Function CheckVcRedist", "FunctionEnd");
  expect(check).not.toMatch(/\bAbort\b/);
  order(
    check,
    "IfSilent done",
    "StrCmp $Updating 1 done",
    "${If} ${RunningX64}",
    "${DisableX64FSRedirection}",
    'IfFileExists "$SYSDIR\\vcruntime140.dll" 0 vcredist_checked',
    'IfFileExists "$SYSDIR\\vcruntime140_1.dll" 0 vcredist_checked',
    'IfFileExists "$SYSDIR\\msvcp140.dll" 0 vcredist_checked',
    "ClearErrors",
    'GetDLLVersion "$SYSDIR\\msvcp140.dll" $R0 $R1',
    "IfErrors vcredist_checked",
    "vcredist_checked:",
    "${EnableX64FSRedirection}",
    'MessageBox MB_YESNO|MB_ICONINFORMATION "$(VCREDIST_MISSING_PROMPT)" /SD IDNO IDYES open_vcredist',
    'ExecShell "open" "${VCREDIST_DOWNLOAD_URL}"',
    "${EndIf}",
  );
});

it("restores WoW64 filesystem redirection on every CheckVcRedist path and balances registers", () => {
  const check = block("Function CheckVcRedist", "FunctionEnd");
  expect(check.match(/\$\{DisableX64FSRedirection\}/g)).toHaveLength(1);
  expect(check.match(/\$\{EnableX64FSRedirection\}/g)).toHaveLength(1);

  const disableIdx = check.indexOf("${DisableX64FSRedirection}");
  const enableIdx = check.indexOf("${EnableX64FSRedirection}");
  expect(disableIdx).toBeGreaterThan(-1);
  expect(enableIdx).toBeGreaterThan(disableIdx);

  // Every label jumped to while WoW64 redirection is disabled must resolve
  // before or at ${EnableX64FSRedirection}, so redirection can never leak.
  const disabledWindow = check.slice(disableIdx, enableIdx);
  const labelOffset = (label: string) => {
    const match = check.match(new RegExp(`^\\s*${label}:`, "m"));
    expect(match?.index, `label ${label}:`).toBeGreaterThanOrEqual(0);
    return match!.index!;
  };
  for (const rawLine of disabledWindow.split(/\r?\n/)) {
    const line = rawLine.replace(/;.*$/, "").trim();
    if (!line || line.endsWith(":") || line.startsWith("${")) continue;
    const parts = line.split(/\s+/);
    const op = parts[0];
    const targets: string[] = [];
    if (op === "IfFileExists") targets.push(...parts.slice(2));
    else if (op === "IfErrors") targets.push(...parts.slice(1));
    else if (op === "IntCmpU") targets.push(...parts.slice(3));
    else if (op === "Goto") targets.push(...parts.slice(1));
    for (const target of targets) {
      if (target === "0") continue;
      expect(
        labelOffset(target),
        `jump target "${target}" from "${line}"`,
      ).toBeLessThan(enableIdx);
    }
  }

  // UI and shell launch must execute only after redirection is restored.
  expect(check.indexOf("MessageBox")).toBeGreaterThan(enableIdx);
  expect(check.indexOf("ExecShell")).toBeGreaterThan(enableIdx);

  const pushes = [...check.matchAll(/^\s*Push\s+(\$\w+)/gm)].map((m) => m[1]);
  const pops = [...check.matchAll(/^\s*Pop\s+(\$\w+)/gm)].map((m) => m[1]);
  expect(pushes.length).toBeGreaterThan(0);
  expect(pops).toEqual([...pushes].reverse());
});

it("compares msvcp140.dll >= 14.40.33810.0 with unsigned 16-bit extraction and no signed int32 bug", () => {
  const check = block("Function CheckVcRedist", "FunctionEnd");
  expect(check).not.toMatch(/\bIntCmp\b/);
  expect(check).not.toMatch(/\s>>\s/);

  const defines = new Map<string, number>();
  for (const match of script.matchAll(
    /^!define\s+(VCREDIST_MIN_\w+)\s+(\d+)$/gm,
  )) {
    defines.set(match[1]!, Number(match[2]!));
  }
  expect(Object.fromEntries(defines)).toEqual({
    VCREDIST_MIN_MAJOR: 14,
    VCREDIST_MIN_MINOR: 40,
    VCREDIST_MIN_BUILD: 33810,
    VCREDIST_MIN_REVISION: 0,
  });

  // Execute the actual IntOp/IntCmpU version-comparison block from
  // CheckVcRedist, feeding GetDLLVersion's signed 32-bit decimal strings
  // (where build 33810 sets bit 31: 0x84120000 -> -2079195136).
  const versionSlice = check.slice(
    check.indexOf("IntOp"),
    check.indexOf("vcredist_checked:"),
  );
  const instructions = versionSlice
    .split(/\r?\n/)
    .map((line) => line.replace(/;.*$/, "").trim())
    .filter(Boolean);

  const evaluateNsisVersion = (
    major: number,
    minor: number,
    build: number,
    revision: number,
  ): boolean => {
    const regs = new Map<string, number>([
      ["$R0", ((major & 0xffff) << 16) | (minor & 0xffff) | 0],
      ["$R1", ((build & 0xffff) << 16) | (revision & 0xffff) | 0],
      ["$4", 0],
    ]);
    const resolve = (token: string): number => {
      const def = token.match(/^\$\{(\w+)\}$/);
      if (def) {
        const value = defines.get(def[1]!);
        if (value === undefined) throw new Error(`unknown define: ${token}`);
        return value;
      }
      if (token.startsWith("$")) {
        const value = regs.get(token);
        if (value === undefined) throw new Error(`unknown register: ${token}`);
        return value;
      }
      return token.startsWith("0x")
        ? Number.parseInt(token.slice(2), 16)
        : Number(token);
    };
    const labels = new Map<string, number>();
    instructions.forEach((line, idx) => {
      if (line.endsWith(":")) labels.set(line.slice(0, -1), idx);
    });

    let pc = 0;
    while (pc < instructions.length) {
      const line = instructions[pc]!;
      if (line.endsWith(":")) {
        pc += 1;
        continue;
      }
      const parts = line.split(/\s+/);
      const op = parts[0];
      if (op === "IntOp") {
        const [, dst, lhs, operator, rhs] = parts;
        const a = resolve(lhs!);
        const b = resolve(rhs!);
        let out: number;
        if (operator === ">>>") out = (a >>> b) | 0;
        else if (operator === "&") out = (a & b) | 0;
        else throw new Error(`unexpected IntOp operator: ${operator}`);
        regs.set(dst!, out);
        pc += 1;
      } else if (op === "IntCmpU") {
        const [, lhs, rhs, jEq, jLt, jGt] = parts;
        const a = resolve(lhs!) >>> 0;
        const b = resolve(rhs!) >>> 0;
        const target = a === b ? jEq! : a < b ? jLt! : jGt!;
        if (target === "0") {
          pc += 1;
        } else if (target === "vcredist_checked") {
          break;
        } else {
          const next = labels.get(target);
          if (next === undefined) throw new Error(`unknown label: ${target}`);
          pc = next;
        }
      } else if (op === "StrCpy") {
        regs.set(parts[1]!, Number(parts[2]!));
        pc += 1;
      } else {
        throw new Error(`unexpected instruction: ${line}`);
      }
    }
    return regs.get("$4") === 1;
  };

  const cases: Array<[[number, number, number, number], boolean]> = [
    [[0, 0, 0, 0], false],
    [[13, 99, 65535, 65535], false],
    [[14, 29, 30133, 0], false],
    [[14, 38, 33135, 0], false],
    [[14, 39, 65535, 65535], false],
    [[14, 40, 32767, 0], false],
    [[14, 40, 33809, 65535], false],
    [[14, 40, 33810, 0], true],
    [[14, 40, 33810, 1], true],
    [[14, 40, 33816, 0], true],
    [[14, 40, 65535, 65535], true],
    [[14, 42, 34433, 0], true],
    [[14, 44, 35211, 0], true],
    [[15, 0, 0, 0], true],
  ];
  for (const [[major, minor, build, revision], expected] of cases) {
    expect(
      evaluateNsisVersion(major, minor, build, revision),
      `version ${major}.${minor}.${build}.${revision}`,
    ).toBe(expected);
  }
});
