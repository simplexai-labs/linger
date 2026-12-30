import { spawn } from "node:child_process";
import { access } from "node:fs/promises";
import { dirname, isAbsolute, join } from "node:path";
import {
  isDirectRun,
  runPackagedInstallerPiSmoke,
} from "./desktop-smoke-helpers.mjs";

function runSmokeCommand(label, executable, args, timeoutMs, extraEnv = {}) {
  return new Promise((resolve, reject) => {
    const env = { ...process.env, ...extraEnv };
    delete env.ELECTRON_RUN_AS_NODE;
    delete env.NODE_PATH;
    delete env.NODE_OPTIONS;
    const child = spawn(executable, args, {
      env,
      windowsHide: true,
      stdio: ["ignore", "pipe", "pipe"],
    });
    let stdout = "";
    let stderr = "";
    let finished = false;
    const timer = setTimeout(() => {
      if (finished) return;
      finished = true;
      child.kill();
      reject(new Error(`${label}: timed out after ${timeoutMs}ms`));
    }, timeoutMs);
    child.stdout?.setEncoding("utf8").on("data", (chunk) => {
      stdout += chunk;
    });
    child.stderr?.setEncoding("utf8").on("data", (chunk) => {
      stderr = (stderr + chunk).slice(-1500);
    });
    child.on("error", (error) => {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      reject(new Error(`${label}: process error: ${error.code ?? error.name}`));
    });
    child.on("close", (code) => {
      if (finished) return;
      finished = true;
      clearTimeout(timer);
      if (code !== 0) {
        const diagnostic = stderr.trim().slice(-1500);
        reject(
          new Error(
            `${label}: exited with ${code}${diagnostic ? `\n${diagnostic}` : ""}`,
          ),
        );
        return;
      }
      resolve({ stdout, stderr });
    });
  });
}

export async function probeBundledPowerShell(
  executable,
  { nodeExecutable, expectedVersion = "7.6.10", timeoutMs = 15_000 } = {},
) {
  const { stdout: versionOutput } = await runSmokeCommand(
    "PowerShell smoke",
    executable,
    [
      "-NoProfile",
      "-NonInteractive",
      "-Command",
      "$PSVersionTable.PSVersion.ToString()",
    ],
    timeoutMs,
  );
  const actualVersion = versionOutput.trim();
  if (actualVersion !== expectedVersion) {
    throw new Error(
      `PowerShell smoke: expected version ${expectedVersion}, got ${actualVersion || "(empty)"}`,
    );
  }
  if (nodeExecutable) {
    const quotedNode = nodeExecutable.replaceAll("'", "''");
    const expectedArg = '[{"question":"a b"}]';
    const command = `& '${quotedNode}' -e 'process.stdout.write(process.argv[1])' '${expectedArg}'`;
    const { stdout: echoed } = await runSmokeCommand(
      "PowerShell smoke",
      executable,
      ["-NoProfile", "-NonInteractive", "-Command", command],
      timeoutMs,
    );
    if (echoed !== expectedArg) {
      throw new Error(
        `PowerShell smoke: native JSON argument mismatch: expected ${expectedArg}, got ${echoed}`,
      );
    }
  }
  const utf8Sample = "caf\u00e9-\u4f60\u597d";
  const utf8Command = [
    "$OutputEncoding = [System.Text.UTF8Encoding]::new($false)",
    "try { [Console]::OutputEncoding = $OutputEncoding } catch {}",
    "$ProgressPreference = 'SilentlyContinue'",
    "if ($PSVersionTable.PSEdition -ne 'Core') { $PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'; $PSDefaultParameterValues['Set-Content:Encoding'] = 'utf8' }",
    "$sample = 'caf' + [char]0x00E9 + '-' + [char]0x4F60 + [char]0x597D",
    "$tmp = [System.IO.Path]::GetTempFileName()",
    "try { Write-Progress -Activity 'smoke' -Status 'utf8'; $sample | Out-File -FilePath $tmp; $a = (Get-Content -Raw -Encoding UTF8 -Path $tmp).Trim(); Set-Content -Path $tmp -Value $a; (Get-Content -Raw -Encoding UTF8 -Path $tmp).Trim() } finally { Remove-Item -LiteralPath $tmp -ErrorAction SilentlyContinue }",
  ].join("; ");
  const { stdout: utf8Output, stderr: utf8Stderr } = await runSmokeCommand(
    "PowerShell smoke",
    executable,
    ["-NoProfile", "-NonInteractive", "-Command", utf8Command],
    timeoutMs,
  );
  if (utf8Stderr.trim().length > 0) {
    throw new Error(
      `PowerShell smoke: unexpected stderr output: ${utf8Stderr.trim()}`,
    );
  }
  if (utf8Output.trim() !== utf8Sample) {
    throw new Error(
      `PowerShell smoke: UTF-8 file round-trip mismatch: expected ${utf8Sample}, got ${utf8Output.trim() || "(empty)"}`,
    );
  }
}

export async function probeBundledGitBash(
  executable,
  { timeoutMs = 15_000 } = {},
) {
  const { stdout: versionOutput } = await runSmokeCommand(
    "Git Bash smoke",
    executable,
    ["--version"],
    timeoutMs,
    { MSYS_NO_PATHCONV: "1", MSYS2_ARG_CONV_EXCL: "*" },
  );
  if (!/gnu bash/i.test(versionOutput)) {
    throw new Error(
      `Git Bash smoke: expected GNU bash banner, got ${versionOutput.trim() || "(empty)"}`,
    );
  }
  const expectedArg = '[{"question":"a b"}]';
  const { stdout: echoed } = await runSmokeCommand(
    "Git Bash smoke",
    executable,
    ["-c", 'printf "%s" "$1"', "_", expectedArg],
    timeoutMs,
    { MSYS_NO_PATHCONV: "1", MSYS2_ARG_CONV_EXCL: "*" },
  );
  if (echoed !== expectedArg) {
    throw new Error(
      `Git Bash smoke: argument mismatch: expected ${expectedArg}, got ${echoed}`,
    );
  }
}

async function main() {
  const home = process.env.LINGER_HOME;
  if (
    process.platform !== "win32" ||
    process.arch !== "x64" ||
    !home ||
    !isAbsolute(home)
  )
    throw new Error(
      "Expected a Windows x64 package and an absolute smoke home",
    );
  const resources = join(dirname(process.execPath), "resources");
  const node = join(resources, "runtime", "bin", "node.exe");
  const bundledPwsh = join(resources, "runtime", "pwsh", "pwsh.exe");
  const bundledGitBash = join(
    resources,
    "runtime",
    "git-bash",
    "bin",
    "bash.exe",
  );
  const installer = join(resources, "app", "dist", "installer", "installer.js");
  const daemon = join(resources, "computer", "linger-computer-daemon.exe");
  const bundledPi = join(resources, "cli", "computer-tools", "bin", "pi.exe");
  const extension = join(
    resources,
    "cli",
    "computer-tools",
    "extensions",
    "pi-mcp.mjs",
  );
  await access(node);
  await access(bundledPwsh);
  await access(bundledGitBash);
  await access(installer);
  await access(daemon);
  await access(bundledPi);
  await access(extension);
  if (process.env.LINGER_SKIP_SKYDIVE_PREBUILT !== "1") {
    await access(join(resources, "skydive", "runtime", "linger-skydive.mjs"));
    await access(join(resources, "skydive", "native", "skydive-helper.exe"));
  }
  const pwshStart = performance.now();
  await probeBundledPowerShell(bundledPwsh, { nodeExecutable: node });
  console.log(
    JSON.stringify({
      phase: "bundled_pwsh",
      version: "7.6.10",
      result: "passed",
      elapsed_ms: Math.round(performance.now() - pwshStart),
    }),
  );
  const gitBashStart = performance.now();
  await probeBundledGitBash(bundledGitBash);
  console.log(
    JSON.stringify({
      phase: "bundled_git_bash",
      result: "passed",
      elapsed_ms: Math.round(performance.now() - gitBashStart),
    }),
  );
  await runPackagedInstallerPiSmoke({
    nodeExecutable: node,
    installerEntry: installer,
    daemonExecutable: daemon,
    home,
    bundledPi,
    extension,
    gitBashExecutable: bundledGitBash,
    platform: "win32",
  });
}

if (isDirectRun(import.meta.url)) {
  main().catch((error) => {
    console.error(error.message);
    process.exitCode = 1;
  });
}
