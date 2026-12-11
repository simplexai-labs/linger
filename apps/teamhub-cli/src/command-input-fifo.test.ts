import { execFile } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { afterEach, expect, it } from "vitest";

const execute = promisify(execFile);
const roots: string[] = [];
afterEach(async () => {
  for (const root of roots.splice(0))
    await rm(root, { recursive: true, force: true });
});

it.skipIf(process.platform === "win32")(
  "rejects a named pipe input without waiting for a writer",
  async () => {
    const root = await mkdtemp(path.join(tmpdir(), "teamhub-input-fifo-"));
    roots.push(root);
    await execute("mkfifo", [path.join(root, "body")]);
    // A subprocess bounds the old blocking open and lets its pending libuv
    // operation be cleaned up even when no writer ever opens the pipe.
    const module = new URL("./command-input.ts", import.meta.url).href;
    const script = `
      import { createInputReader } from ${JSON.stringify(module)};
      try {
        await createInputReader({ cwd: process.argv[1] }).text("body");
        process.exitCode = 1;
      } catch (error) {
        process.stdout.write(JSON.stringify({ code: error.code, details: error.details }));
      }
    `;
    const { stdout } = await execute(
      process.execPath,
      ["--import", "tsx", "--input-type=module", "--eval", script, root],
      {
        cwd: path.resolve(import.meta.dirname, ".."),
        encoding: "utf8",
        timeout: 5_000,
        killSignal: "SIGKILL",
      },
    );
    expect(JSON.parse(stdout)).toEqual({
      code: "invalid_input",
      details: {
        issues: [
          {
            path: "--file",
            code: "unreadable",
            message: "body: not an ordinary file.",
          },
        ],
      },
    });
  },
  15_000,
);
