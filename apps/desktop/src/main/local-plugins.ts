import { execFile } from "node:child_process";
import { randomUUID } from "node:crypto";
import { existsSync, renameSync } from "node:fs";
import {
  chmod,
  lstat,
  mkdir,
  readFile,
  readdir,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { promisify } from "node:util";
import { MAX_ZIP_BYTES, readPluginZipEntries } from "./plugin-archive.js";
import { parsePluginBundle, PLUGIN_ID_PATTERN } from "./plugin-manifest.js";

import type { DesktopPluginImportResult } from "../shared/api.js";
import type { Logger } from "./log.js";

const BIN_FILE_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/u;
export interface LocalPluginImporterHost {
  importZip(checkComputer: () => void): Promise<DesktopPluginImportResult>;
}

export interface LocalPluginImporterOptions {
  readonly daemonExecutable: () => Promise<string>;
  readonly pickZipFile: () => Promise<string | undefined>;
  readonly pluginsDir: string;
  readonly protect?: (directories: readonly string[]) => Promise<void>;
  /** Extract to an isolated catalog workspace, also for another OS. */
  readonly catalogOnly?: boolean;
  readonly log?: Logger;
}

function hasBundledBinary(pluginDir: string, command: string): boolean {
  const suffixes = process.platform === "win32" ? [".exe", ".cmd", ""] : [""];
  return suffixes.some((suffix) =>
    existsSync(path.join(pluginDir, "bin", command + suffix)),
  );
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
  const { pluginsDir, protect, catalogOnly } = options;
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
      if (!hasBundledBinary(stagePluginDir, command))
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
