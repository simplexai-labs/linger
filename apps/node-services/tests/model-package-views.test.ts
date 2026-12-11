import { createHash } from "node:crypto";
import { mkdtemp, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { gzipSync } from "node:zlib";
import { afterEach, expect, it, vi } from "vitest";

const runtime = vi.hoisted(() => ({ packageRoot: "" }));
vi.mock("../src/paths.js", async (actual) => {
  const paths = await actual<typeof import("../src/paths.js")>();
  return {
    ...paths,
    get packageRoot() {
      return runtime.packageRoot;
    },
  };
});

const files = [
  ["package.json", Buffer.from('{"name":"model-fixture"}')],
  ["models/weights.bin", Buffer.alloc(32785, 0xa7)],
  ["models/config.bin", Buffer.from([0, 255, 128, 10, 13])],
] as const;

function archive() {
  const blocks: Buffer[] = [];
  for (const [name, body] of files) {
    const header = Buffer.alloc(512);
    header.write(`package/${name}`);
    header.write(`${body.length.toString(8).padStart(11, "0")}\0`, 124);
    header.write("0", 156);
    header.write("ustar\0", 257);
    header.fill(" ", 148, 156);
    const checksum = header.reduce((sum, byte) => sum + byte, 0);
    header.write(`${checksum.toString(8).padStart(6, "0")}\0 `, 148);
    blocks.push(header, body, Buffer.alloc((512 - (body.length % 512)) % 512));
  }
  return Buffer.concat([...blocks, Buffer.alloc(1024)]);
}

let root: string | undefined;
afterEach(async () => {
  if (root) await rm(root, { recursive: true, force: true });
  root = undefined;
});

it("keeps model bytes in bounded archive views without changing the archive", async () => {
  const { unpackTarball } = await import("../src/model-packages.js");
  const tar = archive();
  const before = Buffer.from(tar);
  const entries = unpackTarball(tar);
  expect(entries.map(([name, body]) => [name, body])).toEqual(files);
  let offset = 0;
  for (const [, body] of entries) {
    expect(body.buffer === tar.buffer).toBe(true);
    expect(body.byteOffset).toBe(tar.byteOffset + offset + 512);
    offset += 512 + Math.ceil(body.length / 512) * 512;
  }
  expect(tar).toEqual(before);
});

it("installs the exact binary files from shared archive views", async () => {
  root = await mkdtemp(path.join(os.tmpdir(), "model-package-views-"));
  runtime.packageRoot = path.join(root, "runtime");
  await mkdir(runtime.packageRoot);
  const compressed = gzipSync(archive());
  const integrity = `sha512-${createHash("sha512").update(compressed).digest("base64")}`;
  await writeFile(
    path.join(runtime.packageRoot, "models.json"),
    JSON.stringify({
      packages: {
        "model-fixture": {
          group: "voice",
          version: "1.0.0",
          integrity,
          tarballs: ["https://registry.example/model-fixture.tgz"],
        },
      },
    }),
  );
  const models = await import("../src/model-packages.js");
  const environment = { AGENT_HOME: path.join(root, "home") };
  await models.installModelPackages(["model-fixture"], environment, {
    fetch: async () => new Response(new Uint8Array(compressed)),
  });
  const directory = models.modelPackageDirectory("model-fixture", environment)!;
  for (const [name, body] of files)
    expect(await readFile(path.join(directory, name))).toEqual(body);
  expect(
    JSON.parse(
      await readFile(
        path.join(directory, ".simplex-model-package.json"),
        "utf8",
      ),
    ),
  ).toEqual({ version: "1.0.0", integrity });
});
