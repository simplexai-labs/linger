import { createHash } from "node:crypto";
import {
  link,
  mkdtemp,
  open,
  readdir,
  rm,
  stat,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { sliceConnectorPage } from "./connector-pages.js";
import { ConnectorRuntime } from "./connector-runtime.js";
import { createTeamHubClient } from "./http-client.js";

vi.mock("node:fs/promises", async (importOriginal) => {
  const actual = await importOriginal<typeof import("node:fs/promises")>();
  return { ...actual, open: vi.fn(actual.open), rm: vi.fn(actual.rm) };
});
const { open: openFile, rm: removeFile } =
  await vi.importActual<typeof import("node:fs/promises")>("node:fs/promises");
const roots: string[] = [];
afterEach(async () => {
  vi.mocked(open).mockImplementation(openFile);
  vi.mocked(rm).mockImplementation(removeFile);
  for (const root of roots.splice(0))
    await rm(root, { recursive: true, force: true });
});

async function fixture() {
  const root = await mkdtemp(path.join(tmpdir(), "connector-pages-"));
  roots.push(root);
  const identityKey = "agent_fixture:room_fixture";
  const client = createTeamHubClient(
    { url: "https://teamhub.example", token: "th_fixture", identityKey },
    { fetch: vi.fn<typeof fetch>() },
  );
  const runtime = new ConnectorRuntime(
    {
      _account: { connection_id: "connection_fixture" },
      _bindings: [],
      query: "test",
    },
    { client, cwd: root, stateRoot: root },
  );
  const directory = path.join(
    root,
    ".teamhub",
    "connector-pages",
    createHash("sha256").update(identityKey).digest("hex"),
  );
  const load = vi.fn(async () => ({ rows: [{ id: "one" }, { id: "two" }] }));
  return { runtime, directory, load };
}

describe("private connector page snapshots", () => {
  it.each(["writeFile", "sync"] as const)(
    "removes an unpublished snapshot after %s fails and permits a retry",
    async (operation) => {
      const { runtime, directory, load } = await fixture();
      const failure = Object.assign(new Error("No space left"), {
        code: "ENOSPC",
      });
      vi.mocked(open).mockImplementationOnce(async (...args) => {
        const file = await openFile(...args);
        if (operation === "writeFile") {
          const write = file.writeFile.bind(file);
          vi.spyOn(file, "writeFile").mockImplementationOnce(async () => {
            await write('{"connection":');
            throw failure;
          });
        } else {
          vi.spyOn(file, "sync").mockRejectedValueOnce(failure);
        }
        return file;
      });
      await expect(sliceConnectorPage(runtime, {}, 1, load)).rejects.toBe(
        failure,
      );
      expect(await readdir(directory)).toEqual([]);
      const first = await sliceConnectorPage(runtime, {}, 1, load);
      expect(first.rows).toEqual([{ id: "one" }]);
      expect(await sliceConnectorPage(runtime, first.next!, 1, load)).toEqual({
        rows: [{ id: "two" }],
      });
      expect(load).toHaveBeenCalledTimes(2);
    },
  );

  it("keeps a saved page usable on a repeated request", async () => {
    const { runtime, directory, load } = await fixture();
    const initial = await sliceConnectorPage(runtime, {}, 1, load);
    const filename = path.join(directory, String(initial.next!.page) + ".json");
    const original = await stat(filename);
    const retry = await sliceConnectorPage(runtime, {}, 1, load);
    expect(retry).toEqual(initial);
    expect((await stat(filename)).ino).toBe(original.ino);
    expect(await sliceConnectorPage(runtime, retry.next!, 1, load)).toEqual({
      rows: [{ id: "two" }],
    });
    expect(await readdir(directory)).toEqual([
      String(retry.next!.page) + ".json",
    ]);
  });

  it("repairs a partial snapshot left at the content-hash filename", async () => {
    const { runtime, directory, load } = await fixture();
    const initial = await sliceConnectorPage(runtime, {}, 1, load);
    const filename = path.join(directory, String(initial.next!.page) + ".json");
    await writeFile(filename, '{"connection":');

    const retry = await sliceConnectorPage(runtime, {}, 1, load);
    expect(retry).toEqual(initial);
    expect(await sliceConnectorPage(runtime, retry.next!, 1, load)).toEqual({
      rows: [{ id: "two" }],
    });
  });

  it("preserves the write failure when temporary-file cleanup also fails", async () => {
    const { runtime, directory, load } = await fixture();
    const failure = Object.assign(new Error("No space left"), {
      code: "ENOSPC",
    });
    vi.mocked(open).mockImplementationOnce(async (...args) => {
      const file = await openFile(...args);
      vi.spyOn(file, "writeFile").mockRejectedValueOnce(failure);
      return file;
    });
    vi.mocked(rm).mockRejectedValueOnce(
      Object.assign(new Error("File is busy"), { code: "EBUSY" }),
    );

    await expect(sliceConnectorPage(runtime, {}, 1, load)).rejects.toBe(
      failure,
    );
    expect(
      (await readdir(directory)).filter((name) => name.endsWith(".json")),
    ).toEqual([]);
    const retry = await sliceConnectorPage(runtime, {}, 1, load);
    expect(await sliceConnectorPage(runtime, retry.next!, 1, load)).toEqual({
      rows: [{ id: "two" }],
    });
  });

  it.each(["succeeds", "fails"] as const)(
    "keeps a concurrently published page readable when the first writer %s",
    async (outcome) => {
      const { runtime, directory, load } = await fixture();
      const started = Promise.withResolvers<void>();
      const resume = Promise.withResolvers<void>();
      const failure = Object.assign(new Error("No space left"), {
        code: "ENOSPC",
      });
      vi.mocked(open).mockImplementationOnce(async (...args) => {
        const file = await openFile(...args);
        const write = file.writeFile.bind(file);
        vi.spyOn(file, "writeFile").mockImplementationOnce(
          async (bytes, options) => {
            await file.write('{"connection":', 0, "utf8");
            started.resolve();
            await resume.promise;
            if (outcome === "fails") throw failure;
            await write(bytes, options);
          },
        );
        return file;
      });
      const pending = sliceConnectorPage(runtime, {}, 1, load).then(
        (value) => ({ value, error: undefined }),
        (error: unknown) => ({ value: undefined, error }),
      );
      await started.promise;
      try {
        const second = await sliceConnectorPage(runtime, {}, 1, load);
        const filename = path.join(
          directory,
          String(second.next!.page) + ".json",
        );
        const published = await stat(filename);
        expect(
          await sliceConnectorPage(runtime, second.next!, 1, load),
        ).toEqual({
          rows: [{ id: "two" }],
        });
        resume.resolve();
        const first = await pending;
        if (outcome === "fails") expect(first.error).toBe(failure);
        else expect(first.value).toEqual(second);
        expect((await stat(filename)).ino).toBe(published.ino);
        expect(
          await sliceConnectorPage(runtime, second.next!, 1, load),
        ).toEqual({
          rows: [{ id: "two" }],
        });
        expect(await readdir(directory)).toEqual([
          String(second.next!.page) + ".json",
        ]);
      } finally {
        resume.resolve();
        await pending;
      }
    },
  );

  it("rejects an existing snapshot with a hardlink alias instead of replacing it", async () => {
    const { runtime, directory, load } = await fixture();
    const initial = await sliceConnectorPage(runtime, {}, 1, load);
    const filename = path.join(directory, String(initial.next!.page) + ".json");
    const original = await stat(filename);
    await link(filename, path.join(directory, "alias.json"));

    await expect(
      sliceConnectorPage(runtime, {}, 1, load),
    ).rejects.toMatchObject({
      code: "unavailable",
    });
    expect((await stat(filename)).ino).toBe(original.ino);
    expect((await stat(filename)).nlink).toBe(2);
  });
});
