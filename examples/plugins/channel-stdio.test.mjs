import { strict as assert } from "node:assert";
import { execFileSync, spawnSync } from "node:child_process";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("invalid frames do not stop a channel or expose provider errors", () => {
  const { stdout, status } = spawnSync(
    process.execPath,
    [
      "--input-type=module",
      "-e",
      `
 import serve from "${new URL("./channel-stdio.mjs", import.meta.url).href}";
 serve({"channel/send_media":async()=>{throw Error("private")}, "channel/receive":async()=>({state:"idle"})})
 `,
    ],
    {
      encoding: "utf8",
      input:
        '{\n{"id":1,"method":"channel/send_media"}\n{"id":2,"method":"channel/receive"}\n',
    },
  );
  assert.equal(status, 0);
  const [bad, media, receive] = stdout
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  assert.equal(bad.error.code, -32700);
  assert.deepEqual(media.result, { state: "unknown" });
  assert.deepEqual(receive.result, { state: "idle" });
  assert.equal(stdout.includes("private"), false);
});

test(
  "the documented Unix entrypoint runs from a relative external package",
  { skip: process.platform === "win32" },
  (t) => {
    const root = mkdtempSync(join(tmpdir(), "channel-example-"));
    t.after(() => rmSync(root, { recursive: true, force: true }));
    const guide = readFileSync(new URL("./README.md", import.meta.url), "utf8");
    const bin = join(root, "demo", "bin");
    mkdirSync(bin, { recursive: true });
    writeFileSync(
      join(root, "demo", "manifest.json"),
      guide.split("```json\n")[1].split("```")[0],
    );
    const source = guide.split("```js\n")[1]?.split("```")[0];
    assert.ok(source?.startsWith("#!/usr/bin/env node\n"));
    writeFileSync(join(bin, "channel.mjs"), source, { mode: 0o700 });
    const bundle = fileURLToPath(
      new URL("./bundle-channel.mjs", import.meta.url),
    );
    execFileSync(process.execPath, [bundle, "demo", "demo.zip"], { cwd: root });
    execFileSync("unzip", ["-q", "demo.zip", "-d", "installed"], { cwd: root });
    const result = execFileSync(
      join(root, "installed", "bin", "channel.mjs"),
      [],
      {
        encoding: "utf8",
        input:
          '{"jsonrpc":"2.0","id":7,"method":"channel/receive","params":{}}\n',
      },
    );
    assert.deepEqual(JSON.parse(result), {
      jsonrpc: "2.0",
      id: 7,
      result: { state: "idle" },
    });
  },
);
