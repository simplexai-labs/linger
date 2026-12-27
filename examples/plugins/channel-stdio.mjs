import { createInterface } from "node:readline";

export default function serve(channel) {
  process.umask(0o077);
  const lines = createInterface({ input: process.stdin });
  lines.on("close", () => process.exit(0));
  lines.on("line", async (line) => {
    let request;
    try {
      request = JSON.parse(line);
    } catch {
      process.stdout.write(
        JSON.stringify({
          jsonrpc: "2.0",
          id: null,
          error: { code: -32700, message: "Parse error" },
        }) + "\n",
      );
      return;
    }
    const { id, method, params } = request ?? {};
    if (
      typeof method !== "string" ||
      !Object.hasOwn(channel, method) ||
      typeof channel[method] !== "function"
    ) {
      process.stdout.write(
        JSON.stringify({
          jsonrpc: "2.0",
          id: id ?? null,
          error: { code: -32601, message: "Method not found" },
        }) + "\n",
      );
      return;
    }
    let result;
    try {
      result = await channel[method](params);
    } catch {
      // Never serialize a provider exception. It can contain an authenticated URL.
      result = {
        state:
          method === "channel/send" || method === "channel/send_media"
            ? "unknown"
            : "failed",
      };
    }
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id, result }) + "\n");
  });
}
