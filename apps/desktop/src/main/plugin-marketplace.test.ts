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
  const root = await mkdtemp(path.join(os.tmpdir(), "preinstall-"));
  onTestFinished(() => rm(root, { recursive: true, force: true }));
  const pluginsDir = path.join(root, "plugins");
  const record = path.join(root, "preinstalled-plugins.json");
  const requests: string[] = [];
  const state = {
    plugins: ids.map((id) => listing(id)),
    preinstalled: undefined as unknown,
    offline: "",
    refused: "",
    hold: (_file: string) => Promise.resolve(),
  };
  const app = (profile = "stable") =>
    new PluginMarketplace({
      pluginsDir,
      cacheFile: path.join(root, profile, "plugin-marketplaces.json"),
      fetch: async (input) => {
        const file = path.basename(String(input));
        requests.push(file);
        await state.hold(file);
        if (state.offline && file.startsWith(state.offline))
          throw new Error("offline");
        return file === "catalog.json"
          ? Response.json({
              schema_version: 1,
              name: "Official",
              release: "catalog-" + "a".repeat(40),
              plugins: state.plugins,
              preinstalled: state.preinstalled,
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

it("installs only the plugins the catalog preinstalls, once for every app on the computer", async () => {
  const { app, has, record, state, uninstall } = await computer(
    "partner",
    "ordinary",
  );
  state.plugins.push(
    listing("elsewhere", {
      platforms: [process.platform === "win32" ? "macos" : "windows"],
    }),
    listing("later-format", { manifest_version: 2 }),
  );
  state.preinstalled = ["partner", "elsewhere", "later-format", "unlisted"];
  await app().preinstall();
  expect(["partner", "ordinary", "elsewhere", "later-format"].map(has)).toEqual(
    [true, false, false, false],
  );
  expect(JSON.parse(await readFile(record, "utf8"))).toEqual(["partner"]);

  await uninstall("partner");
  await app().preinstall();
  await app("canary").preinstall();
  expect(has("partner")).toBe(false);

  state.preinstalled = ["partner", "ordinary"];
  await app().preinstall();
  expect(["partner", "ordinary"].map(has)).toEqual([false, true]);
});

it.each([undefined, [], "partner", [{ id: "partner" }]])(
  "installs nothing and keeps the catalog when preinstalled is %j",
  async (preinstalled) => {
    const { app, has, requests, state } = await computer("partner");
    state.preinstalled = preinstalled;
    const marketplace = app();
    await marketplace.preinstall();
    expect(requests).toEqual(["catalog.json"]);
    expect(has("partner")).toBe(false);
    expect(
      await marketplace.run({ action: "refresh" }, () => {}),
    ).toMatchObject({
      state: { sources: [{ catalog: { plugins: [{ id: "partner" }] } }] },
    });
  },
);

it("installs nothing when the record is unreadable", async () => {
  const { app, record, requests, state } = await computer("partner");
  state.preinstalled = ["partner"];
  await writeFile(record, "{");
  await expect(app().preinstall()).rejects.toThrow();
  expect(requests).toEqual([]);
});

it("retries only failed downloads and settles a refused plugin", async () => {
  const { app, has, requests, state } = await computer("alpha", "beta");
  state.preinstalled = ["alpha", "beta"];
  state.offline = "catalog";
  await expect(app().preinstall()).rejects.toThrow("offline");

  Object.assign(state, { offline: "alpha", refused: "beta" });
  await app().preinstall();
  expect(["alpha", "beta"].map(has)).toEqual([false, false]);

  Object.assign(state, { offline: "", refused: "" });
  requests.length = 0;
  await app().preinstall();
  expect(["alpha", "beta"].map(has)).toEqual([true, false]);
  expect(requests).not.toContain("beta-1.0.0.zip");
});

it("lists plugins while a preinstall is still downloading", async () => {
  const { app, has, requests, state } = await computer("partner");
  state.preinstalled = ["partner"];
  let finish = () => {};
  const held = new Promise<void>((resolve) => (finish = resolve));
  const marketplace = app();
  state.hold = (file) => (file.endsWith(".zip") ? held : Promise.resolve());
  const installing = marketplace.preinstall();
  await vi.waitFor(() => expect(requests).toContain("partner-1.0.0.zip"));
  expect(await marketplace.run({ action: "list" }, () => {})).toMatchObject({
    ok: true,
    state: { installed: [] },
  });
  finish();
  await installing;
  expect(has("partner")).toBe(true);
});
