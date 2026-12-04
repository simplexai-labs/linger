import { expect, it } from "vitest";
import {
  extractLocalmodelsStderrFailure,
  formatLocalmodelsFailureMessage,
  isRuntimeStateOwnerMessage,
  localmodelsFailure,
  normalizeFailurePunctuation,
  redactLocalmodelsOutput,
  sliceSafeStderrHead,
  sliceSafeStderrTail,
} from "./localmodels-failure.js";

const args = ["gateway", "ensure", "--root", "/private/root", "--jsonl"];

it("reads the cause from the JSONL error line after progress events", () => {
  const progress = JSON.stringify({
    kind: "progress",
    stage: "download",
    completed: 10,
    total: 100,
    unit: "bytes",
  });
  const failure = localmodelsFailure(args, {
    code: 1,
    stdout: [
      progress,
      progress,
      JSON.stringify({
        schema: "localmodels.gateway-error/v1",
        code: "GATEWAY_DOWNLOAD_FAILED",
        message:
          "Download of magpie-cli-darwin-arm64 from github.com failed: host name lookup failed.",
        host: "github.com",
        reason: "host name lookup failed",
      }),
    ].join("\n"),
    stderr: "",
  });
  expect(failure).toMatchObject({
    code: "GATEWAY_DOWNLOAD_FAILED",
    cause:
      "Download of magpie-cli-darwin-arm64 from github.com failed: host name lookup failed.",
  });
  const log = failure.log.join("");
  expect(log).toContain("localmodels gateway ensure exited with code 1");
  expect(log).toContain("GATEWAY_DOWNLOAD_FAILED");
  expect(log).not.toContain('"progress"');
});

it("accepts a kind error event and falls back to its reason", () => {
  expect(
    localmodelsFailure(args, {
      code: 1,
      stdout: JSON.stringify({ kind: "error", reason: "disk full" }),
      stderr: "",
    }).cause,
  ).toBe("disk full");
});

it("uses a short tail of stderr when no error line was printed", () => {
  const failure = localmodelsFailure(args, {
    code: 1,
    stdout: "",
    stderr: [
      "Traceback (most recent call last):",
      '  File "gateway_cli.py", line 279, in ensure',
      "    raise RuntimeError(...)",
      "RuntimeError: Selected runtime must be prepared before gateway ensure",
      "",
    ].join("\n"),
  });
  expect(failure.code).toBeUndefined();
  expect(failure.cause).toMatch(
    /RuntimeError: Selected runtime must be prepared before gateway ensure$/,
  );
  expect(failure.cause).not.toContain("Traceback");
  expect(failure.log.join("")).toContain("Traceback (most recent call last)");
});

it("has no cause when the process printed nothing", () => {
  expect(
    localmodelsFailure(args, { code: 143, stdout: "", stderr: "" }),
  ).toMatchObject({
    cause: undefined,
    log: ["localmodels gateway ensure exited with code 143."],
  });
});

it("redacts credentials from the cause and the log", () => {
  const secrets = [
    "Authorization: Bearer abc.def.ghi",
    "api_key=sk-ant-0123456789abcdefghij",
    "https://user:pa55word@proxy.example/x",
    "https://objects.githubusercontent.com/a/b?X-Amz-Signature=deadbeef&X-Amz-Credential=AKIA",
    "token: ghp_0123456789abcdefghijklmn",
    "plain sk-proj-0123456789abcdefghij",
    "9git+https://user:hunter22@git.example/x",
  ];
  const failure = localmodelsFailure(args, {
    code: 1,
    stdout: JSON.stringify({
      schema: "localmodels.gateway-error/v1",
      code: "GATEWAY_DOWNLOAD_FAILED",
      message: `failed via ${secrets[3]} with ${secrets[0]}`,
    }),
    stderr: secrets.join("\n"),
  });
  const text = `${failure.cause}\n${failure.log.join("")}`;
  for (const value of [
    "abc.def.ghi",
    "sk-ant-0123456789abcdefghij",
    "pa55word",
    "deadbeef",
    "AKIA",
    "ghp_0123456789abcdefghijklmn",
    "sk-proj-0123456789abcdefghij",
    "hunter22",
  ])
    expect(text).not.toContain(value);
  expect(failure.cause).toContain(
    "https://objects.githubusercontent.com/a/b?[REDACTED]",
  );
  expect(redactLocalmodelsOutput("a\u0007b\u001b[31mc")).toBe("abc");
  const redactedMixed = redactLocalmodelsOutput(
    "Authorization: Basic dXNlcjpwYXNz /v1/models?key=k1&token=t2 (https://api.example.com/v1?api_key=xyz) sk-secret123",
  );
  expect(redactedMixed).toBe(
    "Authorization: [REDACTED] /v1/models?key=[REDACTED]&token=[REDACTED] (https://api.example.com/v1?[REDACTED]) [REDACTED]",
  );
  expect(redactLocalmodelsOutput(redactedMixed)).toBe(redactedMixed);

  // Standalone Basic / ApiKey credentials (including punctuation-adjacent Basic)
  // and CLI flags are redacted without false-positiving ordinary English prose,
  // and repeated redaction is idempotent.
  const bareCreds = redactLocalmodelsOutput(
    "error: request used Basic dXNlcjpwYXNz, Basic dXNlcjpwYXNz., Basic dXNlcjpwYXNz: and ApiKey mnopqrstuvwx and --api-key=flagsecret99 during basic check with Basic authentication and Basic HTTP",
  );
  expect(bareCreds).not.toContain("dXNlcjpwYXNz");
  expect(bareCreds).not.toContain("mnopqrstuvwx");
  expect(bareCreds).not.toContain("flagsecret99");
  expect(bareCreds).toContain("Basic [REDACTED],");
  expect(bareCreds).toContain("Basic [REDACTED].");
  expect(bareCreds).toContain("Basic [REDACTED]:");
  expect(bareCreds).toContain("ApiKey [REDACTED]");
  expect(bareCreds).toContain("--api-key=[REDACTED]");
  expect(bareCreds).toContain("basic check");
  expect(bareCreds).toContain("Basic authentication");
  expect(bareCreds).toContain("Basic HTTP");
  expect(redactLocalmodelsOutput(bareCreds)).toBe(bareCreds);
  expect(redactLocalmodelsOutput("Bearer [REDACTED]")).toBe(
    "Bearer [REDACTED]",
  );

  for (const prose of [
    "ApiKey header is required.",
    "ApiKey authentication failed.",
    "ApiKey headers are case-insensitive.",
    "ApiKey provided is invalid.",
    "ApiKey length is invalid.",
  ]) {
    expect(redactLocalmodelsOutput(prose)).toBe(prose);
  }
});

it("slices stderr head and tail on UTF-16 code-point and line/token boundaries", () => {
  // Multi-line tail drops any bisected first line so a straddling secret cannot leak.
  const multiLineSecret =
    "prefix\nBearer sk-bisect0123456789abcdefghijklmnop: error: denied\nerror: real tail cause\n";
  const safeTail = sliceSafeStderrTail(multiLineSecret, 55);
  expect(safeTail).not.toContain("123456789abcdefghijklmnop");
  expect(safeTail).toContain("error: real tail cause");

  const loneSurrogate =
    /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

  // Single-line tail lands inside a 4-byte emoji surrogate pair and keeps the trailing error.
  const emojiSingleLine = `a${"🚀".repeat(20)}  error: bad state\n`;
  const emojiTail = sliceSafeStderrTail(emojiSingleLine, 30);
  expect(emojiTail).not.toMatch(loneSurrogate);
  expect(emojiTail).toBe("error: bad state\n");

  // Head slice lands inside a 4-byte emoji surrogate pair and drops trailing spam tokens.
  const emojiHead = sliceSafeStderrHead(`error: 🚀${"🚀".repeat(20)}`, 10);
  expect(emojiHead).not.toMatch(loneSurrogate);
  expect(emojiHead).toBe("error: 🚀");

  const spamHead = sliceSafeStderrHead(
    `error: Runtime state has a foreign or unreadable owner ${"Z".repeat(500)}`,
    120,
  );
  expect(spamHead).toBe(
    "error: Runtime state has a foreign or unreadable owner",
  );
});

it("redacts hyphen-heavy 64 KiB input in linear time (no quadratic backtracking)", () => {
  const input32k = "a-".repeat(16_384);
  const input64k = "a-".repeat(32_768);
  const started32k = performance.now();
  expect(redactLocalmodelsOutput(input32k)).toBe(input32k);
  const elapsed32k = performance.now() - started32k;
  expect(elapsed32k).toBeLessThan(100);

  const started64k = performance.now();
  expect(
    redactLocalmodelsOutput(`${input64k} https://api.example.com/v1?key=s1`),
  ).toBe(`${input64k} https://api.example.com/v1?[REDACTED]`);
  const elapsed64k = performance.now() - started64k;
  expect(elapsed64k).toBeLessThan(100);
});

it("redacts URL credentials after long alphanumeric runs in linear time", () => {
  // Hex digests and base64 alternate letters and digits; a pattern that may
  // start at every letter of such a run takes about a second on this input.
  const run = "a1".repeat(20_000);
  const started = performance.now();
  expect(redactLocalmodelsOutput(`${run} ${run}https://u:p@h/x`)).toBe(
    `${run} ${run}https://[REDACTED]@h/x`,
  );
  expect(performance.now() - started).toBeLessThan(250);
});

it("keeps the end of long output within bounded log events", () => {
  const failure = localmodelsFailure(args, {
    code: 1,
    stdout: "",
    stderr: `${"x".repeat(40_000)}\nfinal cause`,
  });
  expect(failure.log.length).toBeLessThanOrEqual(9);
  expect(failure.log.every((part) => part.length <= 1800)).toBe(true);
  expect(failure.log[1]).toBe("[earlier output omitted]");
  expect(failure.log.at(-1)).toMatch(/final cause$/);
  expect(failure.cause).toMatch(/final cause$/);
});

it("turns localmodels.stack-error/v1 JSON from uncaptured stack apply output into a readable cause and causeCode", () => {
  const stackArgs = ["stack", "apply", "/private/plan.json", "--jsonl"];
  const replan = localmodelsFailure(stackArgs, {
    code: 2,
    stdout: "",
    stderr: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "guard",
      causeCode: "STACK_REPLAN_FAILED",
    })}\n`,
  });
  expect(replan).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_REPLAN_FAILED",
    cause:
      "The saved local model plan no longer fits this computer's current memory or model catalog.",
  });
  expect(replan.cause).not.toContain("{");
  expect(replan.log.join("")).toContain("STACK_REPLAN_FAILED");

  const changed = localmodelsFailure(stackArgs, {
    code: 2,
    stdout: "",
    stderr: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "guard",
      causeCode: "STACK_PLAN_CHANGED",
      changedFields: ["llm", "budget"],
    })}\n`,
  });
  expect(changed).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_PLAN_CHANGED",
    cause:
      "This computer's state or local model runtime changed since the plan was approved (llm, budget).",
  });
});

it("keeps the tool's own stack-error/v1 reason and names its error code without a cause code", () => {
  const stackArgs = ["stack", "apply", "/private/plan.json", "--jsonl"];
  const execution = localmodelsFailure(stackArgs, {
    code: 1,
    stdout: "",
    stderr: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "execution",
      message: "deployment interrupted: the service may have started",
    })}\n`,
  });
  expect(execution).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_APPLY_FAILED",
    cause: "deployment interrupted: the service may have started",
  });

  const explained = localmodelsFailure(stackArgs, {
    code: 2,
    stdout: "",
    stderr: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "guard",
      causeCode: "STACK_REPLAN_FAILED",
      message: "requires 8.5 GiB free VRAM, 7.96 GiB total.",
    })}\n`,
  });
  expect(explained).toMatchObject({
    causeCode: "STACK_REPLAN_FAILED",
    cause:
      "The saved local model plan no longer fits this computer's current memory or model catalog (requires 8.5 GiB free VRAM, 7.96 GiB total).",
  });
});

it("turns a failed stack apply JSONL result event into a readable cause", () => {
  const failure = localmodelsFailure(["stack", "apply"], {
    code: 1,
    stdout: "",
    stderr: `${JSON.stringify({
      event: "result",
      ok: false,
      components: [
        { component: "tools", status: "ok" },
        { component: "llm", status: "failed" },
      ],
      causeCode: "STACK_COMPONENT_FAILED",
    })}\n`,
  });
  expect(failure).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_COMPONENT_FAILED",
    cause: "Local model setup failed at: llm.",
  });
});

it("turns a pretty-printed localmodels.stack-up/v1 failure report into a redacted cause", () => {
  const failure = localmodelsFailure(["stack", "up"], {
    code: 1,
    stdout: JSON.stringify(
      {
        schema: "localmodels.stack-up/v1",
        plan_id: "a".repeat(64),
        ok: false,
        parts: [
          {
            name: "spark-x2.6-1.7b-18100",
            task: "chat",
            action: "failed",
            state: "inactive",
            health: "down",
            detail:
              "failed with token=sk-ant-0123456789abcdefghij while starting",
          },
        ],
        gateway: "started",
        notes: [],
      },
      null,
      1,
    ),
    stderr: "",
  });
  expect(failure.code).toBe("STACK_UP_FAILED");
  expect(failure.cause).toContain("spark-x2.6-1.7b-18100:");
  expect(failure.cause).not.toContain("sk-ant-0123456789abcdefghij");
  expect(failure.cause).not.toContain('"schema"');
});

it("extracts structured causeCode from localmodels.stack-plan-error/v1 while keeping redacted stderr cause", () => {
  const failure = localmodelsFailure(["stack", "plan", "--json"], {
    code: 2,
    stdout: `${JSON.stringify({
      schema: "localmodels.stack-plan-error/v1",
      event: "error",
      code: "HUB_UNREACHABLE",
      hosts: ["huggingface.co", "hf-mirror.com"],
    })}\n`,
    stderr:
      "stack: cannot reach huggingface.co (timed out) or hf-mirror.com (SSL EOF) to look up the model files\n",
  });
  expect(failure).toMatchObject({
    code: "HUB_UNREACHABLE",
    causeCode: "HUB_UNREACHABLE",
    cause:
      "stack: cannot reach huggingface.co (timed out) or hf-mirror.com (SSL EOF) to look up the model files",
  });
  expect(failure.log.join("")).toContain("HUB_UNREACHABLE");
});

it("collapses accidental double periods while preserving ellipses", () => {
  expect(
    normalizeFailurePunctuation(
      "  Restore the existing install and try again.. Existing resources were preserved.  ",
    ),
  ).toBe(
    "Restore the existing install and try again. Existing resources were preserved.",
  );
  expect(normalizeFailurePunctuation("Waiting...")).toBe("Waiting...");
  expect(normalizeFailurePunctuation("Failed..")).toBe("Failed.");
});

it("joins failure messages with single terminal punctuation and redacts secrets", () => {
  expect(
    formatLocalmodelsFailureMessage(
      "The upstream tool could not verify the local stack binding",
      "Pi's configuration or this computer's state cannot be read safely. Restore the existing install and try again.",
      "Existing resources were preserved.",
    ),
  ).toBe(
    "The upstream tool could not verify the local stack binding: Pi's configuration or this computer's state cannot be read safely. Restore the existing install and try again. Existing resources were preserved.",
  );
  expect(
    formatLocalmodelsFailureMessage(
      "The upstream tool could not verify the local stack binding.",
      "upstream text",
      "Existing resources were preserved.",
    ),
  ).toBe(
    "The upstream tool could not verify the local stack binding: upstream text. Existing resources were preserved.",
  );
  expect(
    formatLocalmodelsFailureMessage(
      "The upstream tool could not verify the local stack binding",
      undefined,
      "Existing resources were preserved.",
    ),
  ).toBe(
    "The upstream tool could not verify the local stack binding. Existing resources were preserved.",
  );
  expect(
    formatLocalmodelsFailureMessage(
      "The upstream tool could not verify the local stack binding",
      "Restore the existing install and try again.. Bearer secret-token-123",
      "Existing resources were preserved.",
    ),
  ).toBe(
    "The upstream tool could not verify the local stack binding: Restore the existing install and try again. Bearer [REDACTED]. Existing resources were preserved.",
  );
});

const GIB = 1024 ** 3;
const VRAM_CAUSE =
  "The graphics card doesn't have enough free memory to start the local model. Close programs that use the GPU and try again.";

it("names low free GPU memory and its byte counts from a stack-error/v1 guard", () => {
  const stackArgs = ["stack", "apply", "/private/plan.json", "--jsonl"];
  const freeBytes = Math.round(7.7 * GIB);
  const requiredBytes = 6 * GIB;
  const vram = localmodelsFailure(stackArgs, {
    code: 2,
    stdout: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "guard",
      causeCode: "STACK_VRAM_INSUFFICIENT",
      freeBytes,
      requiredBytes,
    })}\n`,
    stderr: "",
  });
  expect(vram).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_VRAM_INSUFFICIENT",
    gpuMemory: { freeBytes, requiredBytes },
    cause:
      "The graphics card doesn't have enough free memory to start the local model (7.7 GB free, 6.0 GB needed). Close programs that use the GPU and try again.",
  });
  expect(vram.cause).not.toMatch(/permission/i);
  expect(vram.log.join("")).toContain("(STACK_VRAM_INSUFFICIENT)");
});

it("names low free GPU memory without byte counts, or with unusable ones", () => {
  const stackArgs = ["stack", "apply", "/private/plan.json", "--jsonl"];
  for (const counts of [
    {},
    { freeBytes: -1, requiredBytes: 6 * GIB },
    { freeBytes: "7.7 GB", requiredBytes: 6 * GIB },
    { freeBytes: 1.5, requiredBytes: 6 * GIB },
    { freeBytes: 7 * GIB },
  ]) {
    for (const category of ["guard", "execution"]) {
      const failure = localmodelsFailure(stackArgs, {
        code: 2,
        stdout: `${JSON.stringify({
          schema: "localmodels.stack-error/v1",
          event: "error",
          code: "STACK_APPLY_FAILED",
          category,
          causeCode: "STACK_VRAM_INSUFFICIENT",
          ...counts,
        })}\n`,
        stderr: "",
      });
      expect(failure).toMatchObject({
        causeCode: "STACK_VRAM_INSUFFICIENT",
        cause: VRAM_CAUSE,
      });
      expect(failure.gpuMemory).toBeUndefined();
    }
  }
});

it("names low free GPU memory and its byte counts from a stack-result/v1 failure", () => {
  const freeBytes = Math.round(7.7 * GIB);
  const requiredBytes = Math.round(8.5 * GIB);
  const report = {
    schema: "localmodels.stack-result/v1",
    event: "result",
    state: "failed",
    ok: false,
    exit_code: 1,
    plan_id: "a".repeat(64),
    required_components: [],
    completed_components: 0,
    cause_code: "STACK_VRAM_INSUFFICIENT",
    message:
      "free VRAM is too low to start the model; close programs that use the GPU and retry",
  };
  const failure = localmodelsFailure(["stack", "apply", "--json"], {
    code: 1,
    stdout: JSON.stringify({
      ...report,
      free_bytes: freeBytes,
      required_bytes: requiredBytes,
    }),
    stderr: "",
  });
  expect(failure).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_VRAM_INSUFFICIENT",
    gpuMemory: { freeBytes, requiredBytes },
    cause:
      "The graphics card doesn't have enough free memory to start the local model (7.7 GB free, 8.5 GB needed). Close programs that use the GPU and try again.",
  });

  const bare = localmodelsFailure(["stack", "apply", "--json"], {
    code: 1,
    stdout: JSON.stringify(report),
    stderr: "",
  });
  expect(bare).toMatchObject({
    causeCode: "STACK_VRAM_INSUFFICIENT",
    cause: VRAM_CAUSE,
  });
  expect(bare.gpuMemory).toBeUndefined();
});

it("passes through stack-result/v1 cause_code, failed components, and reason_code", () => {
  const failure = localmodelsFailure(["stack", "apply", "--json"], {
    code: 1,
    stdout: JSON.stringify({
      schema: "localmodels.stack-result/v1",
      event: "result",
      state: "failed",
      ok: false,
      failed_components: ["llm"],
      component_reasons: { llm: "OUT_OF_MEMORY" },
      reason_code: "OUT_OF_MEMORY",
      cause_code: "STACK_COMPONENT_FAILED",
      message: "a component did not pass",
    }),
    stderr: "",
  });
  expect(failure).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_COMPONENT_FAILED",
    reasonCode: "OUT_OF_MEMORY",
    cause: "Local model setup failed at: llm (OUT_OF_MEMORY).",
  });
  expect(failure.log.join("")).toContain(
    "(STACK_COMPONENT_FAILED, OUT_OF_MEMORY)",
  );
});

it("passes through the JSONL result reasonCode of the first failed component", () => {
  const failure = localmodelsFailure(["stack", "apply"], {
    code: 1,
    stdout: `${JSON.stringify({
      event: "result",
      ok: false,
      components: [
        { component: "tools", status: "ok" },
        { component: "llm", status: "failed", reasonCode: "HEALTH_TIMEOUT" },
      ],
      causeCode: "STACK_COMPONENT_FAILED",
      reasonCode: "HEALTH_TIMEOUT",
    })}\n`,
    stderr: "",
  });
  expect(failure).toMatchObject({
    causeCode: "STACK_COMPONENT_FAILED",
    reasonCode: "HEALTH_TIMEOUT",
    cause: "Local model setup failed at: llm (HEALTH_TIMEOUT).",
  });
});

it("keeps an unknown stack cause code and the generic cause without guessing", () => {
  const failure = localmodelsFailure(["stack", "apply", "--jsonl"], {
    code: 2,
    stdout: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "execution",
      causeCode: "STACK_SOMETHING_NEW",
    })}\n`,
    stderr: "",
  });
  expect(failure).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_SOMETHING_NEW",
    cause: "Applying the local model plan did not finish.",
  });
  expect(failure.reasonCode).toBeUndefined();
});

it("still reads the older kit's stack-error/v1 line with only STACK_APPLY_FAILED", () => {
  const failure = localmodelsFailure(["stack", "apply", "--jsonl"], {
    code: 2,
    stdout: `${JSON.stringify({
      schema: "localmodels.stack-error/v1",
      event: "error",
      code: "STACK_APPLY_FAILED",
      category: "execution",
      causeCode: "STACK_APPLY_FAILED",
    })}\n`,
    stderr: "",
  });
  expect(failure).toMatchObject({
    code: "STACK_APPLY_FAILED",
    causeCode: "STACK_APPLY_FAILED",
    cause: "Applying the local model plan did not finish.",
  });
});

it("reads a stack-result/v1 failure report that has no event field", () => {
  const failure = localmodelsFailure(["stack", "apply", "--json"], {
    code: 1,
    stdout: JSON.stringify({
      schema: "localmodels.stack-result/v1",
      ok: false,
      cause_code: "STACK_VRAM_INSUFFICIENT",
      free_bytes: 7 * 1024 ** 3,
      required_bytes: 8 * 1024 ** 3,
    }),
    stderr: "",
  });
  expect(failure).toMatchObject({
    causeCode: "STACK_VRAM_INSUFFICIENT",
    gpuMemory: { freeBytes: 7 * 1024 ** 3, requiredBytes: 8 * 1024 ** 3 },
    cause:
      "The graphics card doesn't have enough free memory to start the local model (7.0 GB free, 8.0 GB needed). Close programs that use the GPU and try again.",
  });
});

it("skips telemetry and non-error JSON objects in stderr and strips ANSI and error prefixes", () => {
  expect(
    localmodelsFailure(["source", "apply"], {
      code: 1,
      stdout: "",
      stderr: [
        '{"kind":"stage","stage":"download","state":"connecting"}',
        '{"kind":"progress","unit":"bytes","completed":10,"total":100}',
        '{"baseUrl":"https://api.example.com","apiKey":"secret"}',
      ].join("\n"),
    }).cause,
  ).toBeUndefined();

  expect(
    localmodelsFailure(["source", "check"], {
      code: 1,
      stdout: "",
      stderr:
        "\u001b[31merror:\u001b[0m Runtime state has a foreign or unreadable owner\r\n",
    }).cause,
  ).toBe("Runtime state has a foreign or unreadable owner");

  expect(
    localmodelsFailure(["source", "check"], {
      code: 1,
      stdout: "",
      stderr: "error:   \r\n",
    }).cause,
  ).toBeUndefined();

  expect(
    localmodelsFailure(["source", "apply"], {
      code: 1,
      stdout: "",
      stderr: `${JSON.stringify({ event: "error", detail: "state directory has foreign owner" })}\n`,
    }).cause,
  ).toBe("state directory has foreign owner");
});

const OWNER = "Runtime state has a foreign or unreadable owner";

it("picks the terminal exception of a long traceback over trailing status lines", () => {
  const frames = Array.from(
    { length: 200 },
    (_, index) =>
      `  File "/opt/localmodels/frame_${index}.py", line ${index + 10}, in step\n    call_next()\n    ^^^^^^^^^^^`,
  ).join("\n");
  expect(
    extractLocalmodelsStderrFailure(
      [
        "/opt/python/lib/warnings.py:109: DeprecationWarning: deprecated helper",
        "  warnings.warn('deprecated helper')",
        "Authorization: Bearer",
        "Traceback (most recent call last):",
        frames,
        "PermissionError: Cannot open local runtime lock file",
        "startup line that is harmless",
      ].join("\n"),
      { requireErrorSignal: true },
    ),
  ).toEqual({
    message: "PermissionError: Cannot open local runtime lock file",
  });
  for (const benign of [
    "/opt/python/lib/warnings.py:10: DeprecationWarning: noisy\n  warnings.warn('noisy')\n",
    "starting up\nready\n",
  ])
    expect(
      extractLocalmodelsStderrFailure(benign, { requireErrorSignal: true }),
    ).toBeUndefined();
});

it("keeps an earlier ownership refusal ahead of a later error in the same window", () => {
  expect(
    extractLocalmodelsStderrFailure(`error: ${OWNER}\nerror: late\n`)?.message,
  ).toBe(OWNER);
  const traceback = extractLocalmodelsStderrFailure(
    [
      "Traceback (most recent call last):",
      '  File "runtime_windows_acl.py", line 12, in verify_owner',
      `RuntimeError: ${OWNER}`,
      "error: late",
    ].join("\n"),
  );
  expect(traceback?.message).toContain(OWNER);
  expect(traceback?.message).not.toBe("late");
});

it("keeps a prefixed or over-long ownership refusal ahead of a later embedded error", () => {
  expect(
    extractLocalmodelsStderrFailure(
      `2026-01-01T00:00:00Z localmodels: ${OWNER} (OSError: [WinError 5] Access is denied)`,
    )?.message,
  ).toBe(
    `2026-01-01T00:00:00Z localmodels: ${OWNER} (OSError: [WinError 5] Access is denied)`,
  );
  const long = extractLocalmodelsStderrFailure(
    `error: ${"context ".repeat(60)}${OWNER}; ValueError: retry later`,
  );
  expect(long?.message.startsWith(OWNER)).toBe(true);
  expect(isRuntimeStateOwnerMessage(long!.message)).toBe(true);

  const traceback = extractLocalmodelsStderrFailure(
    [
      "Traceback (most recent call last):",
      '  File "runtime_windows_acl.py", line 201, in verify_owner',
      `RuntimeError: ${"x".repeat(320)} ${OWNER}`,
    ].join("\n"),
  );
  expect(traceback?.message.startsWith(OWNER)).toBe(true);
});

it("reads streams over 32 KiB from their tail and head, preferring an ownership refusal", () => {
  const spam = "starting step...\n".repeat(3_500);
  expect(
    extractLocalmodelsStderrFailure(`error: ${OWNER}\n${spam}error: late\n`)
      ?.message,
  ).toBe(OWNER);
  expect(
    extractLocalmodelsStderrFailure(`error: early\n${spam}error: late cause\n`)
      ?.message,
  ).toBe("late cause");
  expect(
    extractLocalmodelsStderrFailure(`error: early cause\n${spam}`, {
      requireErrorSignal: true,
    })?.message,
  ).toBe("early cause");
  expect(
    extractLocalmodelsStderrFailure(
      `${"y".repeat(40_000)} RuntimeError: TLS certificate store unavailable`,
    )?.message,
  ).toBe("RuntimeError: TLS certificate store unavailable");
  const emoji = extractLocalmodelsStderrFailure(
    `x${"\u{1F680}".repeat(20_000)}\nerror: \u{1F680} runtime state check failed\n`,
  )?.message;
  expect(emoji).toBe("\u{1F680} runtime state check failed");
});

it("detects ownership refusals in linear time on near-miss lines", () => {
  expect(isRuntimeStateOwnerMessage(OWNER)).toBe(true);
  expect(
    isRuntimeStateOwnerMessage("Unreadable owner recorded for runtime state"),
  ).toBe(true);
  expect(isRuntimeStateOwnerMessage("runtime state is foreign")).toBe(false);
  const nearMiss = "runtime state foreign ".repeat(1_500);
  const started = performance.now();
  expect(isRuntimeStateOwnerMessage(nearMiss)).toBe(false);
  expect(extractLocalmodelsStderrFailure(nearMiss)).toBeDefined();
  expect(performance.now() - started).toBeLessThan(100);
});
