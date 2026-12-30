import { createHash, randomUUID } from "node:crypto";
import { createWriteStream, existsSync, lstatSync } from "node:fs";
import {
  chmod,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rename,
  rm,
  stat,
  writeFile,
} from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { promisify } from "node:util";

import {
  defaultMarketplace,
  type CatalogPlugin,
  type PackageReview,
} from "@linger/service-kit/plugin-marketplace";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import yazl from "yazl";

import type { LocalPluginImporter, ReviewedPackage } from "./local-plugins.js";
import type { Logger } from "./log.js";
import { readPluginZipEntries } from "./plugin-archive.js";
import {
  PluginMarketplace,
  type MarketplacePlatform,
} from "./plugin-marketplace.js";

const FAKE_DAEMON = "fake-linger-computer-daemon";
const stageMetadataRegistry = new Map<string, PackageReview>();

vi.mock("node:child_process", async (importOriginal) => {
  const actual = await importOriginal<typeof import("node:child_process")>();
  const runFake = async (
    file: string,
    args?: readonly string[] | null,
  ): Promise<{ stdout: string; stderr: string }> => {
    if (file !== FAKE_DAEMON || args?.[0] !== "plugin-metadata" || !args[1]) {
      throw new Error(`Unexpected execFile call: ${file} ${String(args)}`);
    }
    const stageRoot = args[1];
    const entries = await readdir(stageRoot, { withFileTypes: true });
    const pluginEntry = entries.find((entry) => entry.isDirectory());
    if (!pluginEntry) throw new Error("No staged plugin directory found.");
    const override = stageMetadataRegistry.get(pluginEntry.name);
    if (override) {
      return { stdout: JSON.stringify(override), stderr: "" };
    }
    const manifest = JSON.parse(
      await readFile(
        path.join(stageRoot, pluginEntry.name, "manifest.json"),
        "utf8",
      ),
    ) as {
      capabilities?: PackageReview["capabilities"];
      requirements?: string[];
      npm_packages?: string[];
      connector_urls?: string[];
      runs_local_code?: boolean;
    };
    const meta: PackageReview = {
      capabilities: manifest.capabilities ?? ["skill"],
      requirements: manifest.requirements ?? [],
      npm_packages: manifest.npm_packages ?? [],
      connector_urls: manifest.connector_urls ?? [],
      runs_local_code: manifest.runs_local_code ?? false,
    };
    return { stdout: JSON.stringify(meta), stderr: "" };
  };

  const mockedExecFile = Object.assign(
    (
      file: string,
      args: readonly string[] | null | undefined,
      options: unknown,
      callback?: (error: Error | null, stdout: string, stderr: string) => void,
    ) => {
      const cb = typeof options === "function" ? options : callback;
      void runFake(file, args).then(
        ({ stdout, stderr }) => cb?.(null, stdout, stderr),
        (error: unknown) =>
          cb?.(
            error instanceof Error ? error : new Error(String(error)),
            "",
            "",
          ),
      );
    },
    {
      [promisify.custom]: (file: string, args?: readonly string[] | null) =>
        runFake(file, args),
    },
  );

  return {
    ...actual,
    execFile: mockedExecFile,
  };
});

interface LoggedEvent {
  readonly level: "info" | "warn" | "error";
  readonly event: string;
  readonly fields?: Record<string, unknown>;
}

function createTestLogger() {
  const events: LoggedEvent[] = [];
  const log: Logger = {
    info(event, fields) {
      events.push({ level: "info", event, fields });
    },
    warn(event, fields) {
      events.push({ level: "warn", event, fields });
    },
    error(event, fields) {
      events.push({ level: "error", event, fields });
    },
  };
  return { log, events };
}

async function createZipBuffer(
  entries: ReadonlyArray<{ readonly name: string; readonly content: string }>,
): Promise<Buffer> {
  const dir = await mkdtemp(path.join(os.tmpdir(), "market-zip-"));
  try {
    const zipPath = path.join(dir, "bundle.zip");
    const zip = new yazl.ZipFile();
    for (const entry of entries) {
      zip.addBuffer(Buffer.from(entry.content, "utf8"), entry.name);
    }
    zip.end();
    await new Promise<void>((resolve, reject) => {
      const out = createWriteStream(zipPath);
      out.on("close", () => resolve());
      out.on("error", reject);
      zip.outputStream.on("error", reject);
      zip.outputStream.pipe(out);
    });
    return await readFile(zipPath);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

interface BuiltPlugin {
  readonly entry: CatalogPlugin;
  readonly bytes: Buffer;
  readonly iconSvg?: string;
}

async function buildPluginFixture(options: {
  readonly id: string;
  readonly version?: string;
  readonly name?: string;
  readonly description?: string;
  readonly platforms?: MarketplacePlatform[];
  readonly capabilities?: PackageReview["capabilities"];
  readonly requirements?: string[];
  readonly npm_packages?: string[];
  readonly connector_urls?: string[];
  readonly runs_local_code?: boolean;
  readonly iconSvg?: string;
  readonly manifestOverrides?: Record<string, unknown>;
}): Promise<BuiltPlugin> {
  const version = options.version ?? "1.0.0";
  const name = options.name ?? options.id;
  const description = options.description ?? `Official ${options.id} plugin.`;
  const capabilities = options.capabilities ?? ["skill"];
  const requirements = options.requirements ?? [];
  const npm_packages = options.npm_packages ?? [];
  const connector_urls = options.connector_urls ?? [];
  const runs_local_code = options.runs_local_code ?? false;

  const bytes = await createZipBuffer([
    {
      name: "manifest.json",
      content: JSON.stringify({
        manifest_version: 1,
        id: options.id,
        plugin_version: version,
        name,
        description,
        capabilities,
        requirements,
        npm_packages,
        connector_urls,
        runs_local_code,
        ...(options.manifestOverrides ?? {}),
      }),
    },
    {
      name: `skills/${options.id}/SKILL.md`,
      content: `---\nname: ${options.id}\ndescription: ${description}\n---\n# ${name}\n`,
    },
  ]);

  const sha256 = createHash("sha256").update(bytes).digest("hex");
  const icon_sha256 = options.iconSvg
    ? createHash("sha256").update(options.iconSvg).digest("hex")
    : undefined;

  const entry: CatalogPlugin = {
    id: options.id,
    version,
    sha256,
    name,
    description,
    manifest_version: 1,
    capabilities,
    platforms: options.platforms ?? [],
    requirements,
    npm_packages,
    connector_urls,
    runs_local_code,
    asset: `${options.id}-${version}.zip`,
    size: bytes.length,
    ...(icon_sha256 ? { icon_sha256 } : {}),
  };

  return { entry, bytes, iconSvg: options.iconSvg };
}

function createFakeImporter(
  pluginsDir: string,
): Pick<LocalPluginImporter, "importReviewed"> {
  return {
    async importReviewed(
      archive: Buffer,
      reviewed: ReviewedPackage,
      checkComputer: () => void,
    ) {
      const entries = readPluginZipEntries(archive);
      const rawManifest = entries.get("manifest.json");
      if (!rawManifest) throw new Error("Missing manifest.json");
      const manifest = JSON.parse(rawManifest.toString("utf8")) as {
        id: string;
        name: string;
        plugin_version: string;
      };
      if (
        manifest.id !== reviewed.id ||
        manifest.plugin_version !== reviewed.version
      ) {
        throw new Error("Package identity differs from the reviewed release.");
      }
      checkComputer();
      await mkdir(pluginsDir, { recursive: true, mode: 0o700 });
      const target = path.join(pluginsDir, manifest.id);
      if (!reviewed.updating && existsSync(target)) {
        throw new Error(
          "A plugin with this ID already exists. Uninstall it before importing a replacement.",
        );
      }
      const stageRoot = path.join(
        pluginsDir,
        `.import-${process.pid}-${randomUUID()}.tmp`,
      );
      const stagePluginDir = path.join(stageRoot, manifest.id);
      try {
        await mkdir(stagePluginDir, { recursive: true, mode: 0o700 });
        for (const [relPath, content] of entries) {
          const dest = path.join(stagePluginDir, ...relPath.split("/"));
          await mkdir(path.dirname(dest), { recursive: true, mode: 0o700 });
          await writeFile(dest, content, { mode: 0o600 });
          if (process.platform !== "win32") await chmod(dest, 0o600);
        }
        await reviewed.verifyStage(stageRoot, FAKE_DAEMON);
        checkComputer();
        const contentDigest = createHash("sha256")
          .update(archive)
          .digest("hex");
        await reviewed.recordInstallation(stagePluginDir, contentDigest);
        checkComputer();
        await rename(stagePluginDir, target);
      } finally {
        await rm(stageRoot, { recursive: true, force: true });
      }
      return { pluginId: manifest.id, name: manifest.name };
    },
  };
}

function responseWithUrl(
  body: BodyInit,
  url: string,
  init: ResponseInit = { status: 200 },
): Response {
  const response = new Response(body, init);
  Object.defineProperty(response, "url", { value: url });
  return response;
}

describe("PluginMarketplace.seedOfficial", () => {
  beforeEach(() => {
    stageMetadataRegistry.clear();
  });

  async function setup(options: {
    readonly platform?: MarketplacePlatform;
    readonly plugins: BuiltPlugin[];
    readonly release?: string;
    readonly withdrawn?: { id: string; versions: string[]; reason: string }[];
    readonly customFetch?: (
      url: string,
      defaultHandler: () => Promise<Response>,
    ) => Promise<Response>;
  }) {
    const root = await mkdtemp(path.join(os.tmpdir(), "official-seed-test-"));
    onTestFinished(() => rm(root, { recursive: true, force: true }));
    const pluginsDir = path.join(root, "plugins");
    const cacheFile = path.join(root, "plugin-marketplaces.json");
    const seedFile = path.join(root, "official-plugins-seed.json");
    const release = options.release ?? "catalog-" + "a".repeat(40);
    const { log, events } = createTestLogger();
    const downloads: string[] = [];

    let currentPlugins = [...options.plugins];
    let currentRelease = release;
    let currentWithdrawn = [...(options.withdrawn ?? [])];

    const defaultFetch = async (
      input: RequestInfo | URL,
      init?: RequestInit,
    ): Promise<Response> => {
      expect(init?.credentials).toBe("omit");
      const url = String(input);
      downloads.push(url);
      const handleDefault = async (): Promise<Response> => {
        if (
          url ===
          `https://github.com/${defaultMarketplace}/releases/latest/download/catalog.json`
        ) {
          return responseWithUrl(
            JSON.stringify({
              schema_version: 1,
              name: "Linger Official",
              release: currentRelease,
              plugins: currentPlugins.map((p) => p.entry),
              withdrawn: currentWithdrawn,
            }),
            url,
            {
              status: 200,
              headers: { "content-type": "application/json" },
            },
          );
        }
        for (const built of currentPlugins) {
          const zipUrl = `https://github.com/${defaultMarketplace}/releases/download/${currentRelease}/${built.entry.asset}`;
          if (url === zipUrl) {
            return responseWithUrl(
              new Uint8Array(built.bytes),
              `https://release-assets.githubusercontent.com/${built.entry.asset}`,
            );
          }
          const iconUrl = `https://github.com/${defaultMarketplace}/releases/download/${currentRelease}/${built.entry.asset.replace(/zip$/, "svg")}`;
          if (url === iconUrl && built.iconSvg) {
            return responseWithUrl(built.iconSvg, url);
          }
        }
        return responseWithUrl("Not found", url, { status: 404 });
      };

      if (options.customFetch) {
        return options.customFetch(url, handleDefault);
      }
      return handleDefault();
    };

    const createMarketplace = (platformOverride?: MarketplacePlatform) =>
      new PluginMarketplace({
        pluginsDir,
        cacheFile,
        seedFile,
        fetch: defaultFetch as typeof fetch,
        importer: createFakeImporter(pluginsDir),
        log,
        platform: platformOverride ?? options.platform ?? "macos",
      });

    return {
      root,
      pluginsDir,
      cacheFile,
      seedFile,
      release,
      downloads,
      log,
      events,
      createMarketplace,
      setCatalog: (next: {
        plugins: BuiltPlugin[];
        release?: string;
        withdrawn?: { id: string; versions: string[]; reason: string }[];
      }) => {
        currentPlugins = [...next.plugins];
        if (next.release) currentRelease = next.release;
        currentWithdrawn = [...(next.withdrawn ?? [])];
      },
    };
  }

  it("installs all compatible official plugins disabled, writes receipts, records completion, and warms cacheFile while keeping custom sources", async () => {
    const iconSvg =
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>';
    const dsh = await buildPluginFixture({
      id: "dsh",
      version: "0.2.2",
      name: "DeepSeek Harness",
      capabilities: ["runtime"],
      requirements: ["dsh"],
      runs_local_code: true,
      iconSvg,
    });
    const telegram = await buildPluginFixture({
      id: "telegram",
      version: "1.0.0",
      name: "Telegram",
      capabilities: ["channel"],
      runs_local_code: true,
    });
    const whatsapp = await buildPluginFixture({
      id: "whatsapp",
      version: "1.0.0",
      name: "WhatsApp",
      capabilities: ["channel"],
      runs_local_code: true,
    });

    const fixture = await setup({
      platform: "macos",
      plugins: [dsh, telegram, whatsapp],
    });

    // Seed an existing custom subscription in cacheFile to confirm array structure and preservation.
    const customRepo = "studio/custom-plugins";
    await writeFile(
      fixture.cacheFile,
      JSON.stringify([
        { repo: defaultMarketplace },
        { repo: customRepo, failed: false },
      ]),
    );

    const marketplace = fixture.createMarketplace();
    const result = await marketplace.seedOfficial();

    expect(result).toEqual({
      status: "seeded",
      installedIds: ["dsh", "telegram", "whatsapp"],
      skippedIds: [],
      failedIds: [],
    });

    // Every plugin is written with a verified official .linger-source receipt and no enabled state file.
    for (const built of [dsh, telegram, whatsapp]) {
      const pluginDir = path.join(fixture.pluginsDir, built.entry.id);
      const receiptPath = path.join(pluginDir, ".linger-source");
      expect(existsSync(path.join(pluginDir, "manifest.json"))).toBe(true);
      expect(existsSync(receiptPath)).toBe(true);

      const receipt = JSON.parse(await readFile(receiptPath, "utf8")) as {
        id: string;
        version: string;
        sha256: string;
        repo: string;
        review: PackageReview;
        contentDigest: string;
      };
      expect(receipt).toMatchObject({
        id: built.entry.id,
        version: built.entry.version,
        sha256: built.entry.sha256,
        repo: defaultMarketplace,
        review: {
          capabilities: built.entry.capabilities,
          requirements: built.entry.requirements,
          npm_packages: built.entry.npm_packages,
          connector_urls: built.entry.connector_urls,
          runs_local_code: built.entry.runs_local_code,
        },
      });
      expect(receipt.contentDigest).toMatch(/^[a-f0-9]{64}$/);
      if (process.platform !== "win32") {
        const receiptStat = await stat(receiptPath);
        expect(receiptStat.mode & 0o777).toBe(0o600);
      }
    }
    // Seeding never enables plugins or creates daemon local-plugins.json grants.
    expect(existsSync(path.join(fixture.root, "local-plugins.json"))).toBe(
      false,
    );

    // Seed completion state is recorded atomically in official-plugins-seed.json.
    const savedSeed = JSON.parse(
      await readFile(fixture.seedFile, "utf8"),
    ) as Record<string, unknown>;
    expect(savedSeed).toMatchObject({
      schema_version: 1,
      completed: true,
      seeded_ids: ["dsh", "telegram", "whatsapp"],
      release: fixture.release,
    });
    expect(typeof savedSeed.seeded_at).toBe("string");

    // cacheFile preserves its top-level array shape, keeps custom sources, and warms official catalog + icons.
    const cachedSources = JSON.parse(
      await readFile(fixture.cacheFile, "utf8"),
    ) as Array<{
      repo: string;
      catalog?: { release: string; plugins: CatalogPlugin[] };
      icons?: Record<string, string>;
      failed?: boolean;
    }>;
    expect(Array.isArray(cachedSources)).toBe(true);
    expect(cachedSources.map((s) => s.repo)).toEqual([
      defaultMarketplace,
      customRepo,
    ]);
    expect(cachedSources[0]).toMatchObject({
      repo: defaultMarketplace,
      failed: false,
      catalog: {
        release: fixture.release,
        plugins: [dsh.entry, telegram.entry, whatsapp.entry],
      },
      icons: {
        [dsh.entry.icon_sha256!]: iconSvg,
      },
    });

    // Listing reflects warmed catalog and all installed receipts.
    const listed = await marketplace.run({ action: "list" }, () => {});
    expect(listed).toMatchObject({
      ok: true,
      state: {
        platform: "macos",
        installed: expect.arrayContaining([
          expect.objectContaining({ id: "dsh", repo: defaultMarketplace }),
          expect.objectContaining({ id: "telegram", repo: defaultMarketplace }),
          expect.objectContaining({ id: "whatsapp", repo: defaultMarketplace }),
        ]),
      },
    });
    expect(
      fixture.events.some(
        (e) =>
          e.level === "info" && e.event === "plugin_marketplace.seed_completed",
      ),
    ).toBe(true);
  });

  it.each([
    {
      platform: "linux" as const,
      expectedInstalled: ["cross-platform", "linux-only"],
      expectedSkipped: ["macos-only", "windows-only"],
    },
    {
      platform: "windows" as const,
      expectedInstalled: ["cross-platform", "windows-only"],
      expectedSkipped: ["macos-only", "linux-only"],
    },
    {
      platform: "macos" as const,
      expectedInstalled: ["cross-platform", "macos-only"],
      expectedSkipped: ["windows-only", "linux-only"],
    },
  ])(
    "filters incompatible plugins on $platform while installing cross-platform entries",
    async ({ platform, expectedInstalled, expectedSkipped }) => {
      const cross = await buildPluginFixture({
        id: "cross-platform",
        platforms: [],
      });
      const mac = await buildPluginFixture({
        id: "macos-only",
        platforms: ["macos"],
      });
      const win = await buildPluginFixture({
        id: "windows-only",
        platforms: ["windows"],
      });
      const linux = await buildPluginFixture({
        id: "linux-only",
        platforms: ["linux"],
      });

      const fixture = await setup({
        platform,
        plugins: [cross, mac, win, linux],
        withdrawn: [
          {
            id: "cross-platform",
            versions: ["0.9.0"],
            reason: "Superseded release",
          },
        ],
      });

      const result = await fixture.createMarketplace().seedOfficial();

      expect(result).toEqual({
        status: "seeded",
        installedIds: expectedInstalled,
        skippedIds: expectedSkipped,
        failedIds: [],
      });

      for (const id of expectedInstalled) {
        expect(existsSync(path.join(fixture.pluginsDir, id))).toBe(true);
      }
      for (const id of expectedSkipped) {
        expect(existsSync(path.join(fixture.pluginsDir, id))).toBe(false);
        expect(fixture.downloads.some((url) => url.includes(`/${id}-`))).toBe(
          false,
        );
      }

      const savedSeed = JSON.parse(await readFile(fixture.seedFile, "utf8"));
      expect(savedSeed).toMatchObject({
        schema_version: 1,
        completed: true,
        seeded_ids: expectedInstalled,
      });
    },
  );

  it("rejects a catalog whose withdrawn list collides with an active entry without marking completed", async () => {
    const notes = await buildPluginFixture({ id: "notes", version: "1.0.0" });
    const fixture = await setup({
      platform: "macos",
      plugins: [notes],
      withdrawn: [
        { id: "notes", versions: ["1.0.0"], reason: "Security flaw" },
      ],
    });

    const result = await fixture.createMarketplace().seedOfficial();
    expect(result).toEqual({
      status: "unavailable",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(existsSync(path.join(fixture.pluginsDir, "notes"))).toBe(false);
    expect(existsSync(fixture.seedFile)).toBe(false);
  });

  it("is strictly idempotent after completion and never resurrects uninstalled plugins or installs future additions", async () => {
    const dsh = await buildPluginFixture({ id: "dsh" });
    const telegram = await buildPluginFixture({ id: "telegram" });
    const futurePlugin = await buildPluginFixture({ id: "future-plugin" });

    const fixture = await setup({
      platform: "macos",
      plugins: [dsh, telegram],
    });
    const marketplace = fixture.createMarketplace();

    expect(await marketplace.seedOfficial()).toEqual({
      status: "seeded",
      installedIds: ["dsh", "telegram"],
      skippedIds: [],
      failedIds: [],
    });

    // User uninstalls dsh and the official catalog later adds a new plugin.
    await rm(path.join(fixture.pluginsDir, "dsh"), {
      recursive: true,
      force: true,
    });
    fixture.setCatalog({
      plugins: [dsh, telegram, futurePlugin],
      release: "catalog-" + "b".repeat(40),
    });

    const downloadsBefore = fixture.downloads.length;
    const second = await fixture.createMarketplace().seedOfficial();

    expect(second).toEqual({
      status: "already_seeded",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(fixture.downloads.length).toBe(downloadsBefore);
    expect(existsSync(path.join(fixture.pluginsDir, "dsh"))).toBe(false);
    expect(existsSync(path.join(fixture.pluginsDir, "future-plugin"))).toBe(
      false,
    );
    expect(existsSync(path.join(fixture.pluginsDir, "telegram"))).toBe(true);
  });

  it("treats a newer seed schema version as already seeded with zero network requests", async () => {
    const dsh = await buildPluginFixture({ id: "dsh" });
    const fixture = await setup({ platform: "macos", plugins: [dsh] });
    await writeFile(
      fixture.seedFile,
      JSON.stringify({ schema_version: 2, completed: true, seeded_ids: [] }),
    );

    const result = await fixture.createMarketplace().seedOfficial();
    expect(result).toEqual({
      status: "already_seeded",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(fixture.downloads).toEqual([]);
  });

  it("skips existing local plugin directories and flat manifests without overwriting them", async () => {
    const existingDirPlugin = await buildPluginFixture({ id: "dsh" });
    const existingFlatPlugin = await buildPluginFixture({ id: "whatsapp" });
    const freshPlugin = await buildPluginFixture({ id: "telegram" });

    const fixture = await setup({
      platform: "macos",
      plugins: [existingDirPlugin, existingFlatPlugin, freshPlugin],
    });

    // Pre-existing local plugin folder with custom user content and no receipt.
    const existingDir = path.join(fixture.pluginsDir, "dsh");
    await mkdir(existingDir, { recursive: true });
    await writeFile(
      path.join(existingDir, "manifest.json"),
      JSON.stringify({ id: "dsh", name: "User Local DSH" }),
    );
    await writeFile(path.join(existingDir, "local-note.txt"), "keep-me");
    // Pre-existing flat manifest claiming whatsapp.
    const existingFlat = path.join(fixture.pluginsDir, "whatsapp.yaml");
    await writeFile(existingFlat, "id: whatsapp\nname: Local WhatsApp\n");

    const result = await fixture.createMarketplace().seedOfficial();
    expect(result).toEqual({
      status: "seeded",
      installedIds: ["telegram"],
      skippedIds: ["dsh", "whatsapp"],
      failedIds: [],
    });

    // Existing plugins were never downloaded or overwritten.
    expect(fixture.downloads.some((u) => u.includes("/dsh-"))).toBe(false);
    expect(fixture.downloads.some((u) => u.includes("/whatsapp-"))).toBe(false);
    expect(
      await readFile(path.join(existingDir, "local-note.txt"), "utf8"),
    ).toBe("keep-me");
    expect(existsSync(path.join(existingDir, ".linger-source"))).toBe(false);
    expect(await readFile(existingFlat, "utf8")).toBe(
      "id: whatsapp\nname: Local WhatsApp\n",
    );

    // Fresh plugin installed, and all compatible IDs recorded in seeded_ids.
    expect(
      existsSync(path.join(fixture.pluginsDir, "telegram", ".linger-source")),
    ).toBe(true);
    const savedSeed = JSON.parse(await readFile(fixture.seedFile, "utf8"));
    expect(savedSeed).toMatchObject({
      schema_version: 1,
      completed: true,
      seeded_ids: ["dsh", "whatsapp", "telegram"],
    });
  });

  it("does not mark completed when offline and succeeds on a later launch when back online", async () => {
    const dsh = await buildPluginFixture({ id: "dsh" });
    let online = false;

    const fixture = await setup({
      platform: "macos",
      plugins: [dsh],
      customFetch: async (_url, handleDefault) => {
        if (!online) throw new Error("network unreachable");
        return handleDefault();
      },
    });

    const offlineResult = await fixture.createMarketplace().seedOfficial();
    expect(offlineResult).toEqual({
      status: "unavailable",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(existsSync(fixture.seedFile)).toBe(false);
    expect(existsSync(path.join(fixture.pluginsDir, "dsh"))).toBe(false);
    expect(
      fixture.events.some(
        (e) =>
          e.level === "warn" &&
          e.event === "plugin_marketplace.seed_unavailable",
      ),
    ).toBe(true);

    online = true;
    const onlineResult = await fixture.createMarketplace().seedOfficial();
    expect(onlineResult).toEqual({
      status: "seeded",
      installedIds: ["dsh"],
      skippedIds: [],
      failedIds: [],
    });
    expect(
      existsSync(path.join(fixture.pluginsDir, "dsh", ".linger-source")),
    ).toBe(true);
    expect(JSON.parse(await readFile(fixture.seedFile, "utf8"))).toMatchObject({
      schema_version: 1,
      completed: true,
      seeded_ids: ["dsh"],
    });
  });

  it("tolerates partial download failure, retries only failed items, and never resurrects uninstalled items", async () => {
    const alpha = await buildPluginFixture({ id: "alpha" });
    const beta = await buildPluginFixture({ id: "beta" });
    const gamma = await buildPluginFixture({ id: "gamma" });
    let failBeta = true;

    const fixture = await setup({
      platform: "macos",
      plugins: [alpha, beta, gamma],
      customFetch: async (url, handleDefault) => {
        if (failBeta && url.includes("/beta-")) {
          return responseWithUrl("Service Unavailable", url, { status: 503 });
        }
        return handleDefault();
      },
    });

    const first = await fixture.createMarketplace().seedOfficial();
    expect(first).toEqual({
      status: "partial",
      installedIds: ["alpha", "gamma"],
      skippedIds: [],
      failedIds: ["beta"],
    });
    expect(existsSync(path.join(fixture.pluginsDir, "alpha"))).toBe(true);
    expect(existsSync(path.join(fixture.pluginsDir, "gamma"))).toBe(true);
    expect(existsSync(path.join(fixture.pluginsDir, "beta"))).toBe(false);
    expect(JSON.parse(await readFile(fixture.seedFile, "utf8"))).toMatchObject({
      schema_version: 1,
      completed: false,
      seeded_ids: ["alpha", "gamma"],
    });

    // User manually uninstalls alpha before the retry succeeds.
    await rm(path.join(fixture.pluginsDir, "alpha"), {
      recursive: true,
      force: true,
    });
    failBeta = false;
    const downloadsBeforeRetry = fixture.downloads.length;

    const second = await fixture.createMarketplace().seedOfficial();
    expect(second).toEqual({
      status: "seeded",
      installedIds: ["beta"],
      skippedIds: ["alpha", "gamma"],
      failedIds: [],
    });

    const retryDownloads = fixture.downloads.slice(downloadsBeforeRetry);
    expect(retryDownloads.some((u) => u.includes("/beta-"))).toBe(true);
    expect(retryDownloads.some((u) => u.includes("/alpha-"))).toBe(false);
    expect(retryDownloads.some((u) => u.includes("/gamma-"))).toBe(false);

    expect(existsSync(path.join(fixture.pluginsDir, "alpha"))).toBe(false);
    expect(existsSync(path.join(fixture.pluginsDir, "beta"))).toBe(true);
    expect(existsSync(path.join(fixture.pluginsDir, "gamma"))).toBe(true);
    expect(JSON.parse(await readFile(fixture.seedFile, "utf8"))).toMatchObject({
      schema_version: 1,
      completed: true,
      seeded_ids: ["alpha", "gamma", "beta"],
    });

    // A third call is an immediate zero-network no-op.
    const downloadsBeforeThird = fixture.downloads.length;
    expect(await fixture.createMarketplace().seedOfficial()).toEqual({
      status: "already_seeded",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(fixture.downloads.length).toBe(downloadsBeforeThird);
  });

  it("rejects tampered ZIP digests, untrusted redirect origins, and withinReview violations without writing to disk or seeded_ids", async () => {
    const validPlugin = await buildPluginFixture({ id: "valid-plugin" });
    const badHashPlugin = await buildPluginFixture({ id: "bad-hash" });
    const badOriginPlugin = await buildPluginFixture({ id: "bad-origin" });
    const reviewBypassPlugin = await buildPluginFixture({
      id: "review-bypass",
      capabilities: ["skill"],
      runs_local_code: false,
      connector_urls: [],
    });

    // Staged daemon metadata reports capabilities/local code exceeding what catalog listed.
    stageMetadataRegistry.set("review-bypass", {
      capabilities: ["skill", "connector"],
      requirements: [],
      npm_packages: [],
      connector_urls: ["https://unlisted.example.org/mcp"],
      runs_local_code: true,
    });

    const fixture = await setup({
      platform: "macos",
      plugins: [
        validPlugin,
        badHashPlugin,
        badOriginPlugin,
        reviewBypassPlugin,
      ],
      customFetch: async (url, handleDefault) => {
        if (url.includes("/bad-hash-")) {
          // Same byte length as listed size, corrupted payload so SHA-256 fails.
          return responseWithUrl(
            new Uint8Array(Buffer.alloc(badHashPlugin.bytes.length, 0x41)),
            `https://release-assets.githubusercontent.com/${badHashPlugin.entry.asset}`,
          );
        }
        if (url.includes("/bad-origin-")) {
          return responseWithUrl(
            new Uint8Array(badOriginPlugin.bytes),
            `https://evil.example.org/${badOriginPlugin.entry.asset}`,
          );
        }
        return handleDefault();
      },
    });

    const result = await fixture.createMarketplace().seedOfficial();
    expect(result).toEqual({
      status: "partial",
      installedIds: ["valid-plugin"],
      skippedIds: [],
      failedIds: ["bad-hash", "bad-origin", "review-bypass"],
    });

    expect(existsSync(path.join(fixture.pluginsDir, "valid-plugin"))).toBe(
      true,
    );
    expect(existsSync(path.join(fixture.pluginsDir, "bad-hash"))).toBe(false);
    expect(existsSync(path.join(fixture.pluginsDir, "bad-origin"))).toBe(false);
    expect(existsSync(path.join(fixture.pluginsDir, "review-bypass"))).toBe(
      false,
    );
    // No leftover staging directories after failed verification.
    expect(await readdir(fixture.pluginsDir)).toEqual(["valid-plugin"]);

    const savedSeed = JSON.parse(await readFile(fixture.seedFile, "utf8"));
    expect(savedSeed).toMatchObject({
      schema_version: 1,
      completed: false,
      seeded_ids: ["valid-plugin"],
    });
  });

  it("serializes concurrent seedOfficial and manual list requests and recovers from an unreadable seed file", async () => {
    const dsh = await buildPluginFixture({ id: "dsh" });
    const fixture = await setup({ platform: "macos", plugins: [dsh] });
    await writeFile(fixture.seedFile, "{not-valid-json");

    const marketplace = fixture.createMarketplace();
    const [firstSeed, secondSeed, listResult] = await Promise.all([
      marketplace.seedOfficial(),
      marketplace.seedOfficial(),
      marketplace.run({ action: "list" }, () => {}),
    ]);

    expect(firstSeed).toEqual({
      status: "seeded",
      installedIds: ["dsh"],
      skippedIds: [],
      failedIds: [],
    });
    expect(secondSeed).toEqual({
      status: "already_seeded",
      installedIds: [],
      skippedIds: [],
      failedIds: [],
    });
    expect(listResult).toMatchObject({
      ok: true,
      state: {
        installed: [expect.objectContaining({ id: "dsh" })],
      },
    });
    expect(lstatSync(fixture.seedFile + ".invalid").isFile()).toBe(true);
    expect(
      fixture.downloads.filter((url) => url.endsWith("catalog.json")),
    ).toHaveLength(1);
  });
});
