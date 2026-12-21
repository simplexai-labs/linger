import { createInterface } from "node:readline";

export default function serve(channel) {
  process.umask(0o077);
  const lines = createInterface({ input: process.stdin });
  lines.on("close", () => process.exit(0));
  lines.on("line", async (line) => {
    const { id, method, params } = JSON.parse(line);
    let result;
    try {
      result = await channel[method](params);
    } catch {
      // Never serialize a provider exception. It can contain an authenticated URL.
      result = { state: method === "channel/send" ? "unknown" : "failed" };
    }
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id, result }) + "\n");
  });
}
