import { strict as assert } from "node:assert";
import { spawnSync } from "node:child_process";
import { test } from "node:test";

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
