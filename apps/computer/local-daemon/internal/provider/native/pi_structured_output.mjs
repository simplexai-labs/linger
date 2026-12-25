import { readFileSync } from "node:fs";

const schema = JSON.parse(
  readFileSync(new URL("./structured.json", import.meta.url), "utf8"),
);

export default function registerStructuredOutputExtension(pi) {
  pi.on("before_provider_request", (event) => {
    if (!event?.payload || typeof event.payload !== "object") {
      return undefined;
    }
    const payload = { ...event.payload };
    // A warm-up only needs the model to read the prompt. It starts this
    // process, so its request is the first one. The environment holds the mark
    // because Pi reloads this module for every new session.
    if (process.env.LINGER_PI_WARMUP_READ_ONLY === "1") {
      delete process.env.LINGER_PI_WARMUP_READ_ONLY;
      delete payload.max_completion_tokens;
      payload.max_tokens = 1;
    }
    return {
      ...payload,
      response_format: {
        type: "json_schema",
        json_schema: {
          name: "structured_output",
          strict: true,
          schema,
        },
      },
    };
  });
}
