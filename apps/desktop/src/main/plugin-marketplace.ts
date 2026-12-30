import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, lstatSync, readFileSync } from "node:fs";
import { readdir, rename, writeFile } from "node:fs/promises";
import path from "node:path";
import { isDeepStrictEqual, promisify } from "node:util";

import {
  readJsonIfExists,
  writeJsonAtomic,
} from "@linger/local-installation/release-descriptor";
import { runBounded } from "@linger/local-installation/verified-stamps";
import { readBoundedBytes } from "@linger/service-kit/channel-bridge";
import {
  defaultMarketplace,
  githubRepository,
  newerVersion,
  supportsPlugin,
  type Marketplace,
  type MarketplaceResult,
  type MarketplaceRequest,
  type CatalogPlugin,
  type PackageReceipt,
  type PackageReview,
} from "@linger/service-kit/plugin-marketplace";
import { z } from "zod";

import type { LocalPluginImporter } from "./local-plugins.js";
import type { Logger } from "./log.js";
import { MAX_ZIP_BYTES } from "./plugin-archive.js";
import { PLUGIN_ID_PATTERN } from "./plugin-manifest.js";

const repo = z.string().max(255).transform(githubRepository).pipe(z.string());
const version = z
  .string()
  .max(64)
  .regex(/^(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}$/);
const id = z.string().regex(PLUGIN_ID_PATTERN);
const release = z.string().regex(/^catalog-[a-f0-9]{40}$/);
const digest = z.string().regex(/^[a-f0-9]{64}$/);
const receipt = z.object({ id, version, sha256: digest, repo });
const request = z.discriminatedUnion("action", [
  z.object({ action: z.literal("list") }),
  z.object({ action: z.literal("add"), repo }),
  z.object({ action: z.literal("remove"), repo }),
  z.object({ action: z.literal("refresh"), repo: repo.optional() }),
  receipt.extend({
    action: z.literal("install"),
    release,
    previous: digest.optional(),
  }),
]);
const label = z.string().trim().min(1).max(4096);
const metadata = z.object({
  id,
  version,
  name: label,
  description: label,
  manifest_version: z.number().int().positive(),
  capabilities: z
    .array(z.enum(["runtime", "skill", "connector", "channel"]))
    .min(1)
    .max(4),
  platforms: z.array(z.enum(["macos", "windows", "linux"])).max(3),
  requirements: z.array(label).max(128),
  npm_packages: z.array(label).max(128),
  connector_urls: z.array(label).max(128).default([]),
  runs_local_code: z.boolean(),
});
const listed = metadata
  .extend({
    asset: z.string(),
    size: z.number().int().positive().max(MAX_ZIP_BYTES),
    sha256: digest,
    icon_sha256: digest.optional(),
  })
  .refine((p) => p.asset === p.id + "-" + p.version + ".zip");
const catalog = z
  .object({
    schema_version: z.literal(1),
    name: label,
    release,
    // A catalog may list packages for a newer Desktop. Leave out only those.
    plugins: z
      .array(listed.nullable().catch(null))
      .max(1000)
      .transform((all) => all.filter((p) => p !== null)),
    withdrawn: z
      .array(z.object({ id, versions: z.array(version).min(1), reason: label }))
      .default([]),
  })
  .refine((value) => {
    const ids = new Set(value.plugins.map((p) => p.id));
    const seen = new Set(value.plugins.map((p) => p.id + "@" + p.version));
    if (ids.size !== value.plugins.length) return false;
    for (const item of value.withdrawn)
      for (const v of item.versions) {
        const key = item.id + "@" + v;
        if (seen.has(key)) return false;
        seen.add(key);
      }
    return true;
  });
const review = metadata.pick({
  capabilities: true,
  requirements: true,
  npm_packages: true,
  connector_urls: true,
  runs_local_code: true,
});
const installedReceipt = receipt.extend({ review, contentDigest: digest });
const maxReceiptBytes = 128 * 1024;
const cachedSource = z.object({
  repo,
  catalog: z.unknown().optional(),
  icons: z.record(digest, z.string()).optional().catch(undefined),
  failed: z.boolean().optional(),
});
const maxSources = 32;
const seedRecord = z.object({ completed: z.boolean(), settled: z.array(id) });
// The Computer drops larger icons, so a publisher never lists one.
const maxIconBytes = 16 * 1024;
const maxSourceIconBytes = 2 * 1024 * 1024;
const iconDownloads = 8;

// The digest already binds the ZIP to the catalog. Wording and order may differ
// between publisher and Computer versions, but nothing may exceed the review.
function withinReview(staged: PackageReview, reviewed: PackageReview) {
  const covers = (needed: string[], shown: string[]) =>
    needed.every((item) => shown.includes(item));
  return (
    covers(staged.capabilities, reviewed.capabilities) &&
    covers(staged.requirements, reviewed.requirements) &&
    covers(staged.npm_packages, reviewed.npm_packages) &&
    covers(staged.connector_urls, reviewed.connector_urls) &&
    (reviewed.runs_local_code || !staged.runs_local_code)
  );
}

async function readSources(file: string): Promise<Marketplace[]> {
  let saved: unknown;
  try {
    saved = await readJsonIfExists(file, (value) => value);
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
    saved = null;
  }
  if (saved === undefined) return [{ repo: defaultMarketplace }];
  if (!Array.isArray(saved)) {
    const backup = file + ".invalid";
    await rename(file, existsSync(backup) ? backup + "-" + Date.now() : backup);
    return [{ repo: defaultMarketplace, failed: true }];
  }
  // Keep a usable subscription even if its last catalog cannot be read.
  const sources = new Map<string, Marketplace>([
    [defaultMarketplace, { repo: defaultMarketplace }],
  ]);
  for (const raw of saved) {
    const source = cachedSource.safeParse(raw);
    if (!source.success) continue;
    const { repo, catalog: cached, icons, failed } = source.data;
    if (sources.size >= maxSources && !sources.has(repo)) continue;
    const parsed = catalog.optional().safeParse(cached);
    sources.set(
      repo,
      parsed.success
        ? { repo, catalog: parsed.data, icons, failed }
        : { repo, failed: true },
    );
  }
  return [...sources.values()];
}

const receiptFile = ".linger-source";
const platform =
  process.platform === "darwin"
    ? "macos"
    : process.platform === "win32"
      ? "windows"
      : process.platform;

function installedAt(dir: string) {
  try {
    const file = path.join(dir, receiptFile);
    if (!lstatSync(dir).isDirectory()) return;
    const stat = lstatSync(file);
    if (!stat.isFile() || stat.size > maxReceiptBytes) return;
    return installedReceipt.parse(JSON.parse(readFileSync(file, "utf8")));
  } catch {
    return;
  }
}

class InstallationChanged extends Error {}

interface Options {
  pluginsDir: string;
  cacheFile: string;
  fetch: typeof fetch;
  importer: Pick<LocalPluginImporter, "importReviewed">;
  log?: Logger;
}

// The main process owns subscriptions, approved release pins and receipts.
// Web can select an entry, but never supply asset URLs or installation paths.
export class PluginMarketplace {
  readonly #options: Options;
  #tail = Promise.resolve();

  constructor(options: Options) {
    this.#options = options;
  }

  run(input: unknown, check: () => void): Promise<MarketplaceResult> {
    // A list only reads, so it never waits for a download.
    const reads = request.safeParse(input).data?.action === "list";
    const next = (reads ? Promise.resolve() : this.#tail)
      .then(() => this.#run(input, check))
      .catch((error: unknown): MarketplaceResult => {
        if (error instanceof InstallationChanged)
          return { ok: false, error: "modified" };
        return {
          ok: false,
          error: "failed",
          message: error instanceof Error ? error.message : undefined,
        };
      });
    if (!reads) this.#tail = next.then(() => undefined);
    return next;
  }

  // Installs the official plugins once per computer and leaves them disabled.
  // The record sits beside the plugins folder because every Linger app on this
  // computer shares that folder. A folder without a record belongs to an owner
  // who already manages plugins. An unreadable record throws, because guessing
  // could bring back a plugin the owner uninstalled.
  async seedOfficial(): Promise<void> {
    const { pluginsDir, log } = this.#options;
    const file = path.join(
      path.dirname(pluginsDir),
      "official-plugins-seed.json",
    );
    const saved = await readJsonIfExists(file, (v) => seedRecord.parse(v));
    if (saved ? saved.completed : existsSync(pluginsDir)) return;
    const settled = new Set(saved?.settled);
    const save = (completed: boolean) =>
      writeJsonAtomic(file, { completed, settled: [...settled] });
    await save(false);

    const repo = defaultMarketplace;
    const listed = await this.run({ action: "refresh", repo }, () => {});
    const source =
      listed.ok && "state" in listed
        ? listed.state.sources.find((s) => s.repo === repo)
        : undefined;
    if (!source?.catalog || source.failed)
      throw new Error("Official catalog unavailable.");
    const { plugins, release } = source.catalog;
    let completed = true;
    for (const plugin of plugins) {
      const { id, version, sha256 } = plugin;
      if (settled.has(id) || !supportsPlugin(plugin, platform)) continue;
      const result = await this.run(
        { action: "install", repo, release, id, version, sha256 },
        () => {},
      );
      if (!result.ok)
        log?.warn("plugin_marketplace.seed_failed", {
          plugin_id: id,
          code: result.error,
          error: result.message,
        });
      // Only a download is worth another launch. A plugin that is already here
      // or that the installer refused stays the owner's choice.
      if (result.ok || ["conflict", "failed"].includes(result.error))
        settled.add(id);
      else completed = false;
      await save(false);
    }
    await save(completed);
  }

  async #download(
    source: string,
    asset: string,
    limit: number,
    // A slow connection still gets 64 bytes per millisecond. Whole numbers only.
    signal = AbortSignal.timeout(20000 + Math.ceil(limit / 64)),
  ) {
    const response = await this.#options.fetch(
      "https://github.com/" + source + "/releases/" + asset,
      {
        credentials: "omit",
        cache: "no-store",
        signal,
      },
    );
    // Chromium follows GitHub's signed release redirects internally.
    const url = new URL(response.url || "https://github.com");
    if (
      !response.ok ||
      ![
        "https://github.com",
        "https://release-assets.githubusercontent.com",
      ].includes(url.origin)
    ) {
      await response.body?.cancel();
      throw new Error("Release unavailable.");
    }
    const bytes = await readBoundedBytes(response, limit);
    if (!bytes) throw new Error("Release asset too large.");
    return Buffer.from(bytes);
  }

  async #latest(source: string) {
    const data = await this.#download(
      source,
      "latest/download/catalog.json",
      1024 * 1024,
    );
    return catalog.parse(JSON.parse(data.toString("utf8")));
  }

  // An icon is decoration. A slow or damaged one leaves the generic icon until
  // the next refresh instead of holding back or failing this one.
  async #icons(sources: Marketplace[]) {
    const signal = AbortSignal.timeout(5000);
    const queue: (() => Promise<void>)[] = [];
    for (const source of sources) {
      const { repo, catalog, icons: saved = {} } = source;
      if (!catalog) continue;
      const icons: Record<string, string> = {};
      source.icons = icons;
      let bytes = 0;
      const keep = (sha256: string, svg: string) => {
        icons[sha256] = svg;
        bytes += svg.length;
      };
      const listed = new Map(
        catalog.plugins.map((p) => [p.icon_sha256, p.asset]),
      );
      for (const [sha256, asset] of listed) {
        if (!sha256) continue;
        if (saved[sha256]) keep(sha256, saved[sha256]);
        else
          queue.push(async () => {
            if (bytes > maxSourceIconBytes) return;
            const svg = await this.#download(
              repo,
              "download/" +
                catalog.release +
                "/" +
                asset.replace(/zip$/, "svg"),
              maxIconBytes,
              signal,
            ).catch(() => undefined);
            if (
              svg &&
              createHash("sha256").update(svg).digest("hex") === sha256
            )
              keep(sha256, svg.toString("utf8"));
          });
      }
    }
    await runBounded(queue, iconDownloads, (download) => download());
  }

  async #refresh(sources: Marketplace[]) {
    await Promise.all(
      sources.map(async (source) => {
        try {
          source.catalog = await this.#latest(source.repo);
          source.failed = false;
        } catch {
          source.failed = true;
        }
      }),
    );
    await this.#icons(sources.filter((source) => !source.failed));
  }

  async #run(input: unknown, check: () => void): Promise<MarketplaceResult> {
    check();
    const parsed = request.safeParse(input);
    if (!parsed.success) return { ok: false, error: "invalid" };
    const cmd = parsed.data;
    const { cacheFile, pluginsDir } = this.#options;
    const sources = await readSources(cacheFile);
    if (cmd.action !== "list") {
      let source = sources.find((s) => s.repo === cmd.repo);
      if (cmd.action === "install") {
        if (!source) return { ok: false, error: "invalid" };
        const latest = await this.#latest(cmd.repo).catch(() => undefined);
        if (!latest) return { ok: false, error: "unavailable" };
        const reviewed =
          source.catalog?.release === cmd.release
            ? source.catalog.plugins.find((p) => p.id === cmd.id)
            : undefined;
        const entry = latest.plugins.find((p) => p.id === cmd.id);
        // A release that changed only other packages still has this one, since
        // each release carries everything its catalog lists.
        if (
          entry &&
          isDeepStrictEqual(entry, reviewed) &&
          entry.version === cmd.version &&
          entry.sha256 === cmd.sha256
        )
          return this.#install(cmd, latest.release, entry, check);
        source.catalog = latest;
        source.failed = false;
        await this.#icons([source]);
      } else if (cmd.action === "remove") {
        if (!source || source.repo === defaultMarketplace)
          return { ok: false, error: "invalid" };
        sources.splice(sources.indexOf(source), 1);
      } else if (cmd.action === "add") {
        if (source) return { ok: false, error: "duplicate" };
        if (sources.length >= maxSources)
          return { ok: false, error: "invalid" };
        source = { repo: cmd.repo };
        await this.#refresh([source]);
        if (source.failed) return { ok: false, error: "unavailable" };
        sources.push(source);
      } else {
        if (cmd.repo && !source) return { ok: false, error: "invalid" };
        await this.#refresh(source ? [source] : sources);
      }
      check();
      await writeJsonAtomic(cacheFile, sources);
      if (cmd.action === "install") return { ok: false, error: "changed" };
    }
    check();
    const installed: PackageReceipt[] = [];
    if (existsSync(pluginsDir))
      for (const name of await readdir(pluginsDir)) {
        if (!PLUGIN_ID_PATTERN.test(name)) continue;
        const item = installedAt(path.join(pluginsDir, name));
        if (item?.id === name)
          installed.push({ ...receipt.parse(item), review: item.review });
      }
    check();
    return { ok: true, state: { sources, installed, platform } };
  }

  async #install(
    cmd: Extract<MarketplaceRequest, { action: "install" }>,
    release: string,
    entry: CatalogPlugin,
    check: () => void,
  ): Promise<MarketplaceResult> {
    const { pluginsDir, importer } = this.#options;
    const checkDestination = (dir: string, contentDigest?: string) => {
      const old = installedAt(dir);
      if (
        !old ||
        old.repo !== cmd.repo ||
        old.id !== cmd.id ||
        old.sha256 !== cmd.previous ||
        (contentDigest !== undefined && old.contentDigest !== contentDigest) ||
        !newerVersion(entry.version, old.version)
      )
        throw new InstallationChanged();
    };
    const target = path.join(pluginsDir, cmd.id);
    if (cmd.previous) checkDestination(target);
    else if (existsSync(target)) return { ok: false, error: "conflict" };
    const published = { ...receipt.parse(cmd), review: review.parse(entry) };
    const bytes = await this.#download(
      cmd.repo,
      "download/" + release + "/" + entry.asset,
      entry.size,
    ).catch(() => undefined);
    if (
      !bytes ||
      bytes.length !== entry.size ||
      createHash("sha256").update(bytes).digest("hex") !== entry.sha256
    )
      return { ok: false, error: "corrupt" };
    check();
    await importer.importReviewed(
      bytes,
      {
        id: cmd.id,
        version: cmd.version,
        updating: Boolean(cmd.previous),
        checkDestination,
        async verifyStage(root, daemon) {
          const { stdout } = await promisify(execFile)(
            daemon,
            ["plugin-metadata", root],
            { timeout: 15000, windowsHide: true },
          );
          if (!withinReview(review.parse(JSON.parse(stdout)), entry))
            throw new Error("Plugin needs more than the catalog lists.");
        },
        async recordInstallation(dir, contentDigest) {
          const data = JSON.stringify({
            ...published,
            contentDigest,
          });
          if (Buffer.byteLength(data) > maxReceiptBytes)
            throw new Error("Plugin receipt too large.");
          await writeFile(path.join(dir, receiptFile), data, {
            mode: 0o600,
            flag: "wx",
          });
        },
      },
      check,
    );
    // Refresh is a separate read. It can fail or target a different Computer
    // without changing the result of the completed publication.
    return { ok: true, published };
  }
}
