// Stage a fresh archive so an existing ZIP cannot retain stale files.
import { execFileSync } from "node:child_process";
import { existsSync, cpSync, mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const plugins = fileURLToPath(new URL(".", import.meta.url));
const [source, output] = process.argv.slice(2);
if (!source || !output)
  throw new Error("Specify a channel directory and an output ZIP");
const channel = resolve(plugins, source);
const zip = resolve(output);
const work = mkdtempSync(join(tmpdir(), "channel-build-"));
const stage = join(work, "plugin");
const bin = join(stage, "bin");
try {
  mkdirSync(bin, { recursive: true });
  cpSync(join(channel, "manifest.json"), join(stage, "manifest.json"));
  cpSync(join(channel, "bin"), bin, { recursive: true });
  cpSync(join(plugins, "channel-stdio.mjs"), join(bin, "channel-stdio.mjs"));
  const icon = join(channel, "icon.svg");
  if (existsSync(icon)) cpSync(icon, join(stage, "icon.svg"));
  execFileSync("zip", ["-Xqr", join(work, "out.zip"), "."], {
    cwd: stage,
  });
  cpSync(join(work, "out.zip"), zip);
} finally {
  rmSync(work, { recursive: true, force: true });
}
