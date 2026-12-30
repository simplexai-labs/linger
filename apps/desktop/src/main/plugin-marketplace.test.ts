import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";

import { expect, it, onTestFinished, vi } from "vitest";

import { PluginMarketplace } from "./plugin-marketplace.js";

const zip = Buffer.from("zip");
const listing = (id: string, extra = {}) => ({
  id,
  version: "1.0.0",
  name: id,
  description: id,
  manifest_version: 1,
  capabilities: ["runtime"],
  platforms: [],
  requirements: [],
  npm_packages: [],
  runs_local_code: true,
  asset: id + "-1.0.0.zip",
  size: zip.length,
  sha256: createHash("sha256").update(zip).digest("hex"),
  ...extra,
});

// One computer. Each app has its own profile but shares the plugins folder.
async function computer(...ids: string[]) {
  const root = await mkdtemp(path.join(os.tmpdir(), "seed-"));
  onTestFinished(() => rm(root, { recursive: true, force: true }));
  const pluginsDir = path.join(root, "plugins");
  const record = path.join(root, "official-plugins-seed.json");
  const requests: string[] = [];
  const state = {
    plugins: ids.map((id) => listing(id)),
    offline: "",
    refused: "",
    wait: Promise.resolve(),
  };
  const app = (profile = "stable") =>
    new PluginMarketplace({
      pluginsDir,
      cacheFile: path.join(root, profile, "plugin-marketplaces.json"),
      fetch: async (input) => {
        const file = path.basename(String(input));
        requests.push(file);
        await state.wait;
        if (state.offline && file.startsWith(state.offline))
          throw new Error("offline");
        return file === "catalog.json"
          ? Response.json({
              schema_version: 1,
              name: "Official",
              release: "catalog-" + "a".repeat(40),
              plugins: state.plugins,
            })
          : new Response(new Uint8Array(zip));
      },
      importer: {
        async importReviewed(_archive, reviewed) {
          if (reviewed.id === state.refused) throw new Error("Refused.");
          const dir = path.join(pluginsDir, reviewed.id);
          await mkdir(dir, { recursive: true });
          await reviewed.recordInstallation(dir, "b".repeat(64));
          return { pluginId: reviewed.id, name: reviewed.id };
        },
      },
    });
  const has = (id: string) => existsSync(path.join(pluginsDir, id));
  const uninstall = (id: string) =>
    rm(path.join(pluginsDir, id), { recursive: true });
  return { app, has, pluginsDir, record, requests, state, uninstall };
}

it("seeds supported official plugins once for every app on the computer", async () => {
  const { app, has, record, requests, state, uninstall } =
    await computer("alpha");
  state.plugins.push(
    listing("elsewhere", {
      platforms: [process.platform === "win32" ? "macos" : "windows"],
    }),
    listing("later-format", { manifest_version: 2 }),
  );
  await app().seedOfficial();
  expect(["alpha", "elsewhere", "later-format"].map(has)).toEqual([
    true,
    false,
    false,
  ]);
  expect(JSON.parse(await readFile(record, "utf8"))).toEqual({
    completed: true,
    settled: ["alpha"],
  });

  await uninstall("alpha");
  state.plugins.push(listing("added-later"));
  requests.length = 0;
  await app().seedOfficial();
  await app("canary").seedOfficial();
  expect(requests).toEqual([]);
  expect(["alpha", "added-later"].map(has)).toEqual([false, false]);
});

it("leaves a computer alone when its owner already manages plugins or its record is unreadable", async () => {
  const { app, pluginsDir, record, requests } = await computer("alpha");
  await mkdir(pluginsDir);
  await app().seedOfficial();
  await writeFile(record, "{");
  await expect(app().seedOfficial()).rejects.toThrow();
  expect(requests).toEqual([]);
});

it("retries only failed downloads and settles a refused plugin", async () => {
  const { app, has, requests, state, uninstall } = await computer(
    "alpha",
    "beta",
    "gamma",
  );
  state.offline = "catalog";
  await expect(app().seedOfficial()).rejects.toThrow("unavailable");

  Object.assign(state, { offline: "beta", refused: "gamma" });
  await app().seedOfficial();
  expect(["alpha", "beta", "gamma"].map(has)).toEqual([true, false, false]);

  await uninstall("alpha");
  Object.assign(state, { offline: "", refused: "" });
  requests.length = 0;
  await app().seedOfficial();
  expect(["alpha", "beta", "gamma"].map(has)).toEqual([false, true, false]);
  expect(requests.filter((file) => file.endsWith(".zip"))).toEqual([
    "beta-1.0.0.zip",
  ]);

  requests.length = 0;
  await app().seedOfficial();
  expect(requests).toEqual([]);
});

it("lists plugins while a download is still running", async () => {
  const { app, has, requests, state } = await computer("alpha");
  let finish = () => {};
  state.wait = new Promise((resolve) => (finish = resolve));
  const marketplace = app();
  const seeding = marketplace.seedOfficial();
  await vi.waitFor(() => expect(requests).toEqual(["catalog.json"]));
  expect(await marketplace.run({ action: "list" }, () => {})).toMatchObject({
    ok: true,
    state: { installed: [] },
  });
  expect(has("alpha")).toBe(false);
  finish();
  await seeding;
  expect(has("alpha")).toBe(true);
});
