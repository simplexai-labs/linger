import { execFile, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { existsSync, renameSync } from "node:fs";
import {
  chmod,
  lstat,
  mkdir,
  readFile,
  readdir,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";
import { MAX_ZIP_BYTES, readPluginZipEntries } from "./plugin-archive.js";
import { parsePluginBundle, PLUGIN_ID_PATTERN } from "./plugin-manifest.js";

import type { DesktopPluginImportResult } from "../shared/api.js";
import type { Logger } from "./log.js";

const NPM_INSTALL_TIMEOUT_MS = 180_000;

const BIN_FILE_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/u;
export interface PluginNpmPackageItem {
  readonly npmPackage: string;
  readonly command: string;
}

export interface PluginNpmInstallContext {
  readonly pluginId: string;
  readonly npmPackage: string;
  readonly command: string;
  readonly packages?: readonly PluginNpmPackageItem[];
  readonly pluginDir: string;
}

export type PluginNpmPackageInstaller = (
  context: PluginNpmInstallContext,
) => Promise<void>;

export interface LocalPluginImporterHost {
  importZip(checkComputer: () => void): Promise<DesktopPluginImportResult>;
}

export interface LocalPluginImporterOptions {
  readonly daemonExecutable: () => Promise<string>;
  readonly pickZipFile: () => Promise<string | undefined>;
  readonly pluginsDir: string;
  readonly protect?: (directories: readonly string[]) => Promise<void>;
  readonly installNpmPackage?: PluginNpmPackageInstaller;
  /** Extract to an isolated catalog workspace without provisioning for this OS. */
  readonly catalogOnly?: boolean;
  readonly log?: Logger;
}

function hasLocalPluginBinary(pluginDir: string, command: string): boolean {
  if (path.isAbsolute(command)) {
    return existsSync(command);
  }
  const candidates =
    process.platform === "win32"
      ? [
          path.join(pluginDir, "bin", `${command}.exe`),
          path.join(pluginDir, "bin", `${command}.cmd`),
          path.join(pluginDir, "bin", command),
          path.join(
            pluginDir,
            "runtime",
            "node_modules",
            ".bin",
            `${command}.cmd`,
          ),
          path.join(
            pluginDir,
            "runtime",
            "node_modules",
            ".bin",
            `${command}.exe`,
          ),
          path.join(pluginDir, "runtime", "node_modules", ".bin", command),
        ]
      : [
          path.join(pluginDir, "bin", command),
          path.join(pluginDir, "runtime", "node_modules", ".bin", command),
        ];
  return candidates.some((candidate) => existsSync(candidate));
}

function findCommandOnPath(
  command: string,
  env: Readonly<Record<string, string | undefined>>,
): string | undefined {
  if (path.isAbsolute(command)) {
    return existsSync(command) ? command : undefined;
  }
  const rawPath = env.PATH ?? env.Path ?? "";
  const dirs = rawPath.split(path.delimiter).filter((dir) => dir.length > 0);
  if (process.platform !== "win32") {
    for (const extra of ["/opt/homebrew/bin", "/usr/local/bin"]) {
      if (!dirs.includes(extra) && existsSync(extra)) {
        dirs.push(extra);
      }
    }
  }
  const exts =
    process.platform === "win32" ? [".cmd", ".exe", ".bat", ""] : [""];
  for (const dir of dirs) {
    for (const ext of exts) {
      const full = path.join(dir, `${command}${ext}`);
      if (existsSync(full)) {
        return full;
      }
    }
  }
  return undefined;
}

function quoteWindowsCmdArg(value: string): string {
  return `"${value.replace(/"/gu, '""').replace(/%/gu, "%%")}"`;
}

function runPackageManagerCommand(
  program: string,
  args: readonly string[],
  env: NodeJS.ProcessEnv,
): Promise<{ readonly ok: boolean; readonly stderr: string }> {
  return new Promise((resolve) => {
    const isWinBatch =
      process.platform === "win32" && /\.(?:cmd|bat)$/iu.test(program);
    const spawnProgram = isWinBatch
      ? env.ComSpec || env.COMSPEC || "cmd.exe"
      : program;
    const spawnArgs = isWinBatch
      ? [
          "/d",
          "/s",
          "/c",
          `"${[program, ...args].map(quoteWindowsCmdArg).join(" ")}"`,
        ]
      : [...args];
    const child = spawn(spawnProgram, spawnArgs, {
      env,
      stdio: ["ignore", "ignore", "pipe"],
      shell: false,
      ...(isWinBatch ? { windowsVerbatimArguments: true } : {}),
      windowsHide: true,
    });
    const stderrChunks: Buffer[] = [];
    let settled = false;
    const finish = (ok: boolean, reason?: string) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      const stderrText =
        reason ?? Buffer.concat(stderrChunks).toString("utf8").trim();
      resolve({ ok, stderr: stderrText.slice(-600) });
    };
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      finish(false, "Package installation timed out.");
    }, NPM_INSTALL_TIMEOUT_MS);
    child.stderr?.on("data", (chunk: Buffer) => {
      if (stderrChunks.length < 32) {
        stderrChunks.push(chunk);
      }
    });
    child.once("error", (err) => finish(false, err.message));
    child.once("close", (code) => finish(code === 0));
  });
}

export function createDefaultNpmPackageProvisioner(options: {
  readonly resolveEnv: () =>
    | Promise<Readonly<Record<string, string | undefined>>>
    | Readonly<Record<string, string | undefined>>;
  readonly log?: Logger;
}): PluginNpmPackageInstaller {
  return async (context) => {
    const { pluginId, pluginDir } = context;
    const requested =
      context.packages && context.packages.length > 0
        ? context.packages
        : [{ npmPackage: context.npmPackage, command: context.command }];

    const rawEnv = await options.resolveEnv();
    const missing = requested.filter(
      (item) =>
        !hasLocalPluginBinary(pluginDir, item.command) &&
        !findCommandOnPath(item.command, rawEnv),
    );
    if (missing.length === 0) {
      return;
    }

    const childEnv: NodeJS.ProcessEnv = {};
    for (const [key, value] of Object.entries(rawEnv)) {
      if (typeof value !== "string") continue;
      if (
        ["http_proxy", "https_proxy", "all_proxy"].includes(key.toLowerCase())
      ) {
        const proxy = URL.parse(value);
        if (
          proxy?.hostname &&
          !proxy.username &&
          !proxy.password &&
          !proxy.search &&
          !proxy.hash &&
          (!proxy.pathname || proxy.pathname === "/") &&
          ["http:", "https:", "socks5:", "socks5h:"].includes(proxy.protocol)
        )
          childEnv[key] = value;
        continue;
      }
      if (
        [
          "path",
          "home",
          "userprofile",
          "systemroot",
          "localappdata",
          "appdata",
          "tmpdir",
          "tmp",
          "temp",
          "lang",
          "pathext",
          "windir",
          "comspec",
          "no_proxy",
        ].includes(key.toLowerCase())
      )
        childEnv[key] = value;
    }
    if (process.platform !== "win32") {
      const pathParts = (childEnv.PATH ?? "")
        .split(path.delimiter)
        .filter(Boolean);
      for (const extra of ["/opt/homebrew/bin", "/usr/local/bin"]) {
        if (!pathParts.includes(extra) && existsSync(extra)) {
          pathParts.push(extra);
        }
      }
      childEnv.PATH = pathParts.join(path.delimiter);
    }

    const packageSpecs = [...new Set(missing.map((item) => item.npmPackage))];
    for (const spec of packageSpecs) {
      if (
        !/@(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-[0-9a-z-]+(?:\.[0-9a-z-]+)*)?$/iu.test(
          spec,
        )
      )
        throw new Error(
          "Automatic installation requires an exact npm_package version, such as package@1.2.3.",
        );
    }
    const packageLabel = packageSpecs.join(", ");
    const stageDir = path.join(pluginDir, `.runtime.${randomUUID()}.tmp`);
    await mkdir(stageDir, { recursive: true, mode: 0o700 });
    try {
      const pkgManifest = {
        name: "linger-plugin-runtime",
        private: true,
      };
      await writeFile(
        path.join(stageDir, "package.json"),
        `${JSON.stringify(pkgManifest, null, 2)}\n`,
        { encoding: "utf8", mode: 0o600 },
      );
      let installed = false;
      let lastError = "";

      const pnpmBin = findCommandOnPath("pnpm", childEnv);
      if (pnpmBin) {
        const pnpmArgs = [
          "add",
          "--prefer-offline",
          "--ignore-workspace",
          // The entire package moves after install. Absolute junctions would point into staging.
          "--config.node-linker=hoisted",
          "--dir",
          stageDir,
          "--ignore-scripts",
          "--save-exact",
          "--",
          ...packageSpecs,
        ];
        const res = await runPackageManagerCommand(pnpmBin, pnpmArgs, childEnv);
        if (res.ok) {
          installed = true;
        } else {
          lastError = res.stderr;
          await rm(path.join(stageDir, "node_modules"), {
            recursive: true,
            force: true,
          }).catch(() => undefined);
        }
      }

      if (!installed) {
        const npmBin = findCommandOnPath("npm", childEnv);
        if (!npmBin) {
          throw new Error(
            `Node.js/npm was not found on PATH to install ${packageLabel}.`,
          );
        }
        const npmArgs = [
          "install",
          "--prefix",
          stageDir,
          "--no-audit",
          "--no-fund",
          "--loglevel=error",
          "--ignore-scripts",
          "--save-exact",
          "--",
          ...packageSpecs,
        ];
        const res = await runPackageManagerCommand(npmBin, npmArgs, childEnv);
        if (!res.ok) {
          throw new Error(
            res.stderr || `Failed to install ${packageLabel} with npm.`,
          );
        }
      }

      const binDir = path.join(stageDir, "node_modules", ".bin");
      for (const item of missing) {
        const expectedBins =
          process.platform === "win32"
            ? [
                path.join(binDir, `${item.command}.cmd`),
                path.join(binDir, `${item.command}.exe`),
                path.join(binDir, item.command),
              ]
            : [path.join(binDir, item.command)];
        if (!expectedBins.some((candidate) => existsSync(candidate))) {
          throw new Error(
            lastError ||
              `Package ${item.npmPackage} did not provide executable "${item.command}".`,
          );
        }
      }

      const targetRuntimeDir = path.join(pluginDir, "runtime");
      await rm(targetRuntimeDir, { recursive: true, force: true });
      await rename(stageDir, targetRuntimeDir);
      options.log?.info("local_plugin.runtime_provisioned", {
        plugin_id: pluginId,
        npm_package: packageLabel,
      });
    } catch (error) {
      await rm(stageDir, { recursive: true, force: true }).catch(
        () => undefined,
      );
      throw error;
    }
  };
}

const MAX_INSTALLED_PLUGINS = 32;

// Names an import's hidden staging directory by whether its Desktop process
// still runs. Other names, including every plugin ID, are undefined.
function importStage(name: string): "live" | "abandoned" | undefined {
  const stage = /^\.import-([1-9]\d*)-[a-f0-9-]{36}\.tmp$/u.exec(name);
  if (!stage) return undefined;
  try {
    process.kill(Number(stage[1]), 0);
    return "live";
  } catch (error) {
    return (error as NodeJS.ErrnoException).code === "EPERM"
      ? "live"
      : "abandoned";
  }
}

// A live import reserves a slot, but its staging directory never claims a
// plugin ID.
function occupiesPluginSlot(name: string): boolean {
  return PLUGIN_ID_PATTERN.test(name) || importStage(name) === "live";
}

// Moving <stage>/<id> into place is the commit point. Only a stage with
// BOTH directories can represent an interrupted swap. After commit even a
// missing destination (e.g. uninstall) must never bring the backup back.
async function recoverImports(pluginsDir: string) {
  if (!existsSync(pluginsDir)) return;
  for (const entry of await readdir(pluginsDir, { withFileTypes: true })) {
    if (!entry.isDirectory() || importStage(entry.name) !== "abandoned")
      continue;
    const stage = path.join(pluginsDir, entry.name);
    const children = await readdir(stage, { withFileTypes: true });
    const pending = children.find(
      (c) => c.isDirectory() && PLUGIN_ID_PATTERN.test(c.name),
    );
    if (
      pending &&
      children.some((c) => c.isDirectory() && c.name === ".previous")
    ) {
      const target = path.join(pluginsDir, pending.name);
      if (!existsSync(target))
        renameSync(path.join(stage, ".previous"), target);
    }
    await discardStage(stage);
  }
}

async function discardStage(stage: string) {
  await rm(stage, { recursive: true, force: true }).catch(() => undefined);
}

async function installationDigest(daemon: string, root: string, id: string) {
  const { stdout } = await promisify(execFile)(
    daemon,
    ["plugin-install-target", root, id],
    { timeout: 60000, windowsHide: true },
  ).catch(() => {
    throw new Error(
      "Could not verify the installation. Check for a conflicting local plugin or update Linger Computer.",
    );
  });
  if (stdout && !/^[a-f0-9]{64}$/u.test(stdout))
    throw new Error("Invalid plugin fingerprint.");
  return stdout;
}

async function checkPluginCapacity(pluginsDir: string, additional: number) {
  const entries = await readdir(pluginsDir, { withFileTypes: true });
  const flat = entries.filter(
    (entry) => entry.isFile() && /\.(?:json|ya?ml)$/iu.test(entry.name),
  );
  const occupied =
    flat.length +
    entries.filter(
      (entry) => entry.isDirectory() && occupiesPluginSlot(entry.name),
    ).length;
  if (occupied + additional > MAX_INSTALLED_PLUGINS) {
    throw new Error(
      `This computer supports up to ${MAX_INSTALLED_PLUGINS} plugins. Uninstall one before importing another.`,
    );
  }
  return flat.length > 0;
}

export interface ReviewedPackage {
  readonly id: string;
  readonly version: string;
  readonly updating: boolean;
  checkDestination(path: string, digest: string): void;
  recordInstallation(dir: string, digest: string): Promise<void>;
  verifyStage(root: string, daemon: string): Promise<void>;
}

async function importPluginZipArchive(
  options: LocalPluginImporterOptions,
  archive: Buffer,
  checkComputer?: () => void,
  reviewed?: ReviewedPackage,
): Promise<{ readonly pluginId: string; readonly name: string }> {
  const { pluginsDir, protect, installNpmPackage, catalogOnly } = options;
  const entries = readPluginZipEntries(archive);
  const daemon = await options.daemonExecutable();
  const { manifest, bundledSkills, serialized } = await parsePluginBundle(
    entries,
    daemon,
    catalogOnly,
  );

  if (
    reviewed &&
    (manifest.id !== reviewed.id ||
      manifest.plugin_version !== reviewed.version)
  ) {
    throw new Error("Package identity differs from the reviewed release.");
  }
  if (reviewed) checkComputer?.();
  await mkdir(pluginsDir, { recursive: true, mode: 0o700 });
  if (process.platform !== "win32") {
    await chmod(pluginsDir, 0o700);
  }
  if (protect) await protect([pluginsDir]);
  const pluginDir = path.join(pluginsDir, manifest.id);
  const relative = path.relative(pluginsDir, pluginDir);
  if (relative !== manifest.id) {
    throw new Error("Resolved plugin directory escaped plugins root.");
  }

  function checkDestination(digest: string) {
    const extensions = [".json", ".yaml", ".yml"];
    if (
      reviewed?.updating &&
      !extensions.some((ext) => existsSync(pluginDir + ext))
    ) {
      reviewed.checkDestination(pluginDir, digest);
      return;
    }
    if (
      extensions.some(
        (ext) =>
          existsSync(pluginDir + ext) ||
          existsSync(path.join(pluginDir, "manifest" + ext)),
      )
    ) {
      throw new Error(
        "A plugin with this ID already exists. Uninstall it before importing a replacement.",
      );
    }
    if (existsSync(pluginDir)) {
      throw new Error(
        `No plugin manifest found. Move ~/.linger/plugins/${manifest.id} aside before retrying.`,
      );
    }
  }
  async function validateTarget(slots: number) {
    const hasFlat = await checkPluginCapacity(pluginsDir, slots);
    // Flat manifest names need not match their logical IDs. Ordinary ZIP
    // imports without flat files also work with older Computers.
    return hasFlat || reviewed?.updating
      ? installationDigest(daemon, pluginsDir, manifest.id)
      : "";
  }
  await recoverImports(pluginsDir);
  checkDestination(await validateTarget(reviewed?.updating ? 0 : 1));
  const stageRoot = path.join(
    pluginsDir,
    `.import-${process.pid}-${randomUUID()}.tmp`,
  );
  const stagePluginDir = path.join(stageRoot, manifest.id);
  await mkdir(stageRoot, { mode: 0o700 });
  if (process.platform !== "win32") {
    await chmod(stageRoot, 0o700);
  }

  const previous = path.join(stageRoot, ".previous");
  let restoring = false;
  try {
    await mkdir(stagePluginDir, { mode: 0o700 });
    if (protect) await protect([stageRoot, stagePluginDir]);
    const bundledBins: Array<{ readonly name: string; readonly data: Buffer }> =
      [];
    for (const [entryKey, content] of entries) {
      if (!entryKey.startsWith("bin/")) continue;
      const subName = entryKey.slice(4);
      if (!BIN_FILE_NAME_PATTERN.test(subName)) {
        throw new Error(`Invalid bundled binary filename "${subName}".`);
      }
      bundledBins.push({ name: subName, data: content });
    }
    if (bundledBins.length > 0) {
      const binDir = path.join(stagePluginDir, "bin");
      await mkdir(binDir, { recursive: true, mode: 0o700 });
      if (process.platform !== "win32") {
        await chmod(binDir, 0o700);
      }
      for (const binEntry of bundledBins) {
        const targetBin = path.join(binDir, binEntry.name);
        await writeFile(targetBin, binEntry.data, { mode: 0o700 });
        if (process.platform !== "win32") {
          await chmod(targetBin, 0o700);
        }
      }
    }

    for (const { command } of manifest.channels ?? []) {
      if (!hasLocalPluginBinary(stagePluginDir, command))
        throw new Error(`Missing bundled channel executable "${command}".`);
    }
    if (bundledSkills.size > 0) {
      const skillsDir = path.join(stagePluginDir, "skills");
      await mkdir(skillsDir, { recursive: true, mode: 0o700 });
      if (process.platform !== "win32") {
        await chmod(skillsDir, 0o700);
      }
      for (const [skillName, skillFiles] of bundledSkills) {
        const targetSkillDir = path.join(skillsDir, skillName);
        await mkdir(targetSkillDir, { recursive: true, mode: 0o700 });
        if (process.platform !== "win32") {
          await chmod(targetSkillDir, 0o700);
        }
        for (const [relPath, content] of skillFiles) {
          const destFile = path.join(targetSkillDir, ...relPath.split("/"));
          const relCheck = path.relative(targetSkillDir, destFile);
          if (relCheck.startsWith("..") || path.isAbsolute(relCheck)) {
            throw new Error(
              `Bundled skill file "${relPath}" escaped skill root.`,
            );
          }
          await mkdir(path.dirname(destFile), {
            recursive: true,
            mode: 0o700,
          });
          const fileMode = relPath.startsWith("scripts/") ? 0o700 : 0o600;
          await writeFile(destFile, content, { mode: fileMode, flag: "wx" });
          if (process.platform !== "win32") {
            await chmod(destFile, fileMode);
          }
        }
      }
    }

    const stagedManifestPath = path.join(stagePluginDir, "manifest.json");
    await writeFile(stagedManifestPath, serialized, {
      encoding: "utf8",
      mode: 0o600,
    });
    if (process.platform !== "win32") {
      await chmod(stagedManifestPath, 0o600);
    }

    if (reviewed) {
      await reviewed.verifyStage(stageRoot, daemon);
      checkComputer?.();
    }
    if (!catalogOnly && installNpmPackage) {
      const packagesToInstall: PluginNpmPackageItem[] = [];
      if (manifest.command && manifest.npm_package) {
        packagesToInstall.push({
          npmPackage: manifest.npm_package,
          command: manifest.command,
        });
      }
      for (const conn of manifest.connectors ?? []) {
        if (conn.transport === "stdio" && conn.command && conn.npm_package) {
          packagesToInstall.push({
            npmPackage: conn.npm_package,
            command: conn.command,
          });
        }
      }
      const missingPackages = packagesToInstall.filter(
        (item) => !hasLocalPluginBinary(stagePluginDir, item.command),
      );
      if (missingPackages.length > 0) {
        await installNpmPackage({
          pluginId: manifest.id,
          npmPackage: missingPackages[0]!.npmPackage,
          command: missingPackages[0]!.command,
          packages: missingPackages,
          pluginDir: stagePluginDir,
        });
      }
    }

    if (protect) await protect([pluginsDir, stagePluginDir]);
    if (reviewed) {
      const digest = await installationDigest(daemon, stageRoot, manifest.id);
      if (!digest) throw new Error("Missing staged plugin.");
      await reviewed.recordInstallation(stagePluginDir, digest);
    }

    // The live stage already reserves a slot. Keep the final checks and
    // both same-volume moves synchronous with respect to other imports.
    const current = await validateTarget(reviewed?.updating ? -1 : 0);
    checkComputer?.();
    checkDestination(current);
    if (reviewed?.updating) {
      renameSync(pluginDir, previous);
      restoring = true;
    }
    try {
      renameSync(stagePluginDir, pluginDir);
      restoring = false;
    } catch (error) {
      if (restoring) {
        renameSync(previous, pluginDir);
        restoring = false;
      }
      throw error;
    }
  } finally {
    // Preserve both directories if even the immediate rollback failed.
    if (!restoring) await discardStage(stageRoot);
  }

  return { pluginId: manifest.id, name: manifest.name };
}

export class LocalPluginImporter implements LocalPluginImporterHost {
  readonly #options: LocalPluginImporterOptions;

  constructor(options: LocalPluginImporterOptions) {
    this.#options = options;
  }

  recover() {
    return recoverImports(this.#options.pluginsDir);
  }

  importReviewed(
    archive: Buffer,
    reviewed: ReviewedPackage,
    checkComputer: () => void,
  ) {
    return importPluginZipArchive(
      this.#options,
      archive,
      checkComputer,
      reviewed,
    );
  }

  async importZip(
    checkComputer?: () => void,
  ): Promise<DesktopPluginImportResult> {
    try {
      checkComputer?.();
      const selected = await this.#options.pickZipFile();
      if (!selected) {
        return { ok: false, canceled: true };
      }
      checkComputer?.();
      const fileStat = await lstat(selected);
      if (!fileStat.isFile() || fileStat.size > MAX_ZIP_BYTES) {
        throw new Error("Plugin archive must be a regular file up to 16 MiB.");
      }
      const imported = await importPluginZipArchive(
        this.#options,
        await readFile(selected),
        checkComputer,
      );
      this.#options.log?.info("local_plugin.imported", {
        plugin_id: imported.pluginId,
      });
      return {
        ok: true,
        pluginId: imported.pluginId,
        name: imported.name,
      };
    } catch (error) {
      const message =
        error instanceof Error ? error.message : "Could not import plugin ZIP.";
      this.#options.log?.warn("local_plugin.import_failed", { error: message });
      return { ok: false, message };
    }
  }
}
