import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import {
  createAgentSession,
  createBashToolDefinition,
  DefaultResourceLoader,
  type ExtensionAPI,
  type ExtensionUIContext,
  SessionManager,
  SettingsManager,
} from "@earendil-works/pi-coding-agent";
import { describe, expect, it } from "vitest";

type Handler = (event: Record<string, unknown>) => unknown;

const scan = (index: number, source = "sample.txt") =>
  `python -c "src=open('${source}').read(); i=0; print(src[i+${index}])"`;

async function characterScanHarness(toolName = "bash") {
  const handlers = new Map<string, Handler>();
  const { registerCharacterScanGuard } = (await import(
    new URL("../tools/pi-mcp.mjs", import.meta.url).href
  )) as {
    registerCharacterScanGuard: (pi: {
      on: (event: string, handler: Handler) => void;
    }) => void;
  };
  registerCharacterScanGuard({
    on: (event, handler) => handlers.set(event, handler),
  });
  const emit = (name: string, event: Record<string, unknown>) =>
    handlers.get(name)!(event);
  const request = (index: number, command = scan(index)) => ({
    role: "assistant",
    stopReason: "toolUse",
    content: [
      {
        type: "toolCall",
        name: toolName,
        id: "scan-" + index,
        arguments: { command },
      },
    ],
  });
  function read(
    index: number,
    text = "x\r\n",
    command = scan(index),
    isError = false,
  ) {
    const message = request(index, command);
    expect(emit("message_end", { message })).toBeUndefined();
    const event = {
      toolCallId: message.content[0]!.id,
      toolName,
      content: [{ type: "text", text }],
      isError,
      structuredContent: { exitCode: isError ? 1 : 0 },
    };
    const result = emit("tool_result", event);
    emit("message_end", { message: { role: "toolResult", ...event } });
    return result;
  }
  return { emit, request, read };
}

describe("Pi character scan guard", () => {
  it("warns once, stops before the sixth read and preserves other context edits", async () => {
    const { emit, request, read } = await characterScanHarness();
    for (const [index, char] of ["a", " ", "é", "😀", "b"].entries()) {
      const result = read(index, char + "\r\n");
      if (index === 2) {
        expect(result).toMatchObject({
          structuredContent: { exitCode: 0 },
          content: [
            { type: "text", text: char + "\r\n" },
            { type: "text", text: expect.stringContaining("Read a range") },
          ],
        });
      } else {
        expect(result).toBeUndefined();
      }
      emit("message_end", { message: { role: "system", content: "" } });
    }
    const message = request(5);
    expect(emit("message_end", { message })).toMatchObject({
      message: {
        stopReason: "error",
        errorMessage: expect.stringContaining("one-character"),
      },
    });
    const prior = {
      type: "context_edit",
      targetId: "previous",
      replacement: null,
    };
    expect(
      emit("turn_end", {
        message,
        messageEntryId: "blocked",
        entries: [prior],
      }),
    ).toEqual({
      entries: [
        prior,
        { type: "context_edit", targetId: "blocked", replacement: null },
      ],
    });
  });

  it.each([
    ["bash", "python -c \"with open('sample.txt') as f: print(f.read()[N])\""],
    ["bash", "python -c \"f=open('sample.txt'); f.seek(N); print(f.read(1))\""],
    [
      "bash",
      "python -c \"print(Path('sample.txt').read_text()[N], end='')\" 2>&1",
    ],
    ["bash", "python -c \"src=open('sample.txt').read(); i=N; print(src[i])\""],
    ["bash", "cut -c N sample.txt"],
    ["bash", "cut -bN sample.txt"],
    ["bash", "dd if=sample.txt bs=1 skip=N count=1"],
    ["powershell", "(Get-Content -Raw sample.txt)[N]"],
  ])(
    "recognizes an advancing %s offset across a digit boundary in %s",
    async (tool, template) => {
      const { read } = await characterScanHarness(tool);
      for (const index of [8, 9, 10]) {
        const result = read(index, "a", template.replace("N", String(index)));
        if (index === 10) expect(result).toBeDefined();
      }
    },
  );

  it.each([
    "cut -c N   ",
    "cut -c N   ;",
    "cut -c N   | tail",
    "cut -c N $file",
    "cut -c N >file",
    "cut -c N-10 sample.txt",
    "curl 'https://example.test/?page=N'",
    "python -c \"attempt=N; print(open('status.txt').read()[0])\"",
    "python -c \"import glob; print(open(sorted(glob.glob('job*.txt'))[N]).read()[0])\"",
    "python -c \"from pathlib import Path; print(sorted(Path('.').glob('job*.txt'))[N].read_text()[0])\"",
    "python -c \"import glob; p = sorted(glob.glob('job*.txt'))[N]; print(open(p).read()[0])\"",
    "python -c \"import glob; i=N; print(open(sorted(glob.glob('job*.txt'))[i]).read()[0])\"",
    "python -c \"import glob\\nwith open(sorted(glob.glob('job*.txt'))[N]) as f:\\n    print(f.read()[0])\"",
    'powershell "$f = (Get-ChildItem job*.txt)[N]; (Get-Content -Raw $f)[0]"',
    'powershell "(Get-Content -Raw (Get-ChildItem job*.txt)[N])[0]"',
    'powershell "Get-Content -Raw (Get-ChildItem job*.txt)[N]"',
    'powershell "$files = Get-ChildItem job*.txt; Get-Content -Raw $files[N]"',
    'powershell "(Get-Content -Path (Get-ChildItem job*.txt)[N] -Raw)[0]"',
    'powershell "(Get-Content -Raw (Get-ChildItem job*.txt)[N]).Substring(0, 1)"',
    'powershell "$i=N; Get-Content -Raw (Get-ChildItem job*.txt)[$i]"',
    "python -c \"s=open('status.txt').read(); attempt=N; print(s[0])\"",
    "python -c \"s=open('status.txt').read(); attempt=N; print(s.strip())\"",
    'powershell "$s = Get-Content -Raw status.txt; $attempt=N; $s[0]"',
    "python -c \"print(open('sample.txt').read()[N:N+8])\"",
    "python -c \"print(open('sampleN.txt').read()[1])\"",
    "python -c \"print(open('sample.txt').read()[N+N])\"",
  ])("leaves unrelated commands alone: %s", async (template) => {
    const { read } = await characterScanHarness();
    for (let index = 1; index <= 6; index++) {
      expect(
        read(index, "x", template.replaceAll("N", String(index))),
      ).toBeUndefined();
    }
  });

  it("rejects long cut operands without backtracking", async () => {
    const { read } = await characterScanHarness();
    const tail = " ".repeat(100_000) + "; echo later";
    for (const index of [1, 2, 3]) {
      expect(read(index, "x", "cut -c " + index + tail)).toBeUndefined();
    }
  });

  it("resets on errors, larger results, missing results, mixed calls or user messages", async () => {
    const { read, emit, request } = await characterScanHarness();
    read(0);
    read(1);
    expect(read(2, "xy")).toBeUndefined();
    expect(read(3)).toBeUndefined();
    expect(read(4, "x", scan(4), true)).toBeUndefined();
    expect(read(5)).toBeUndefined();
    expect(read(6)).toBeUndefined();
    emit("message_end", { message: request(7) });
    expect(read(8)).toBeUndefined();
    expect(read(9)).toBeUndefined();
    const mixed = request(10);
    mixed.content.push(...request(11).content);
    expect(emit("message_end", { message: mixed })).toBeUndefined();
    expect(read(11)).toBeUndefined();
    expect(read(12)).toBeUndefined();
    emit("message_end", { message: { role: "user", content: "continue" } });
    expect(read(13)).toBeUndefined();
  });

  it("does not carry a streak across sources, tools or a different numeric position", async () => {
    const { read, emit, request } = await characterScanHarness();
    for (let index = 0; index < 5; index++) read(index);
    expect(read(5, "x", scan(5, "other.txt"))).toBeUndefined();
    for (let index = 0; index < 5; index++) read(index);
    const other = request(5);
    other.content[0]!.name = "powershell";
    expect(emit("message_end", { message: other })).toBeUndefined();
    const twoOffsets = (left: number, right: number) =>
      `python -c "s=open('sample.txt').read(); print(s[${left}] or s[${right}])"`;
    for (let index = 0; index < 5; index++)
      read(index, "x", twoOffsets(index, 0));
    expect(read(5, "x", twoOffsets(4, 1))).toBeUndefined();
  });

  it("requires an exact +1 and the same tool options", async () => {
    const { read, request, emit } = await characterScanHarness();
    for (let index = 0; index < 6; index++) {
      expect(read(index, "x", scan(index * 2))).toBeUndefined();
    }
    for (let index = 0; index < 5; index++) read(index);
    const next = request(5);
    Object.assign(next.content[0]!.arguments, { timeout: 10 });
    expect(emit("message_end", { message: next })).toBeUndefined();
    for (let index = 0; index < 5; index++) read(index);
    emit("agent_start", {});
    expect(read(5)).toBeUndefined();
  });

  it.each([
    "advancing",
    "fixed",
    "polling",
    "file-selection",
    "assigned-file-selection",
  ])(
    "runs a real managed Pi session with %s offsets",
    async (scenario) => {
      const { default: managedExtension } = (await import(
        new URL("../tools/pi-mcp.mjs", import.meta.url).href
      )) as {
        default: (
          pi: ExtensionAPI,
          opts: { platform: string },
        ) => Promise<void>;
      };
      const cwd = await mkdtemp(
        path.join(tmpdir(), "linger-pi-character-scan-"),
      );
      try {
        const model = {
          id: "scan-test",
          name: "scan-test",
          provider: "fixture",
          api: "openai-completions",
          baseUrl: "http://127.0.0.1:1/v1",
          reasoning: false,
          input: ["text" as const],
          cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
          contextWindow: 32768,
          maxTokens: 2048,
        };
        await writeFile(
          path.join(cwd, "models.json"),
          JSON.stringify({
            providers: {
              fixture: {
                baseUrl: model.baseUrl,
                api: model.api,
                apiKey: "fixture",
                models: [{ id: model.id }],
              },
            },
          }),
        );
        // Use Pi's bash tool with deterministic output instead of spawning a shell.
        const calls: string[] = [];
        const bash = createBashToolDefinition(cwd, {
          operations: {
            async exec(command, _dir, { onData }) {
              calls.push(command);
              const output =
                scenario === "fixed"
                  ? "a"
                  : String.fromCharCode(96 + calls.length);
              onData(Buffer.from(output + "\n"));
              return { exitCode: 0 };
            },
          },
        });
        const resourceLoader = new DefaultResourceLoader({
          cwd,
          agentDir: cwd,
          noExtensions: true,
          noSkills: true,
          noPromptTemplates: true,
          noThemes: true,
          extensionFactories: [
            async (pi) => {
              await managedExtension(pi, { platform: "linux" });
              pi.registerTool(bash);
            },
          ],
        });
        await resourceLoader.reload();
        const sessionManager = SessionManager.inMemory(cwd);
        const { session } = await createAgentSession({
          cwd,
          agentDir: cwd,
          model,
          resourceLoader,
          sessionManager,
          settingsManager: SettingsManager.inMemory({
            retry: { enabled: false },
            compaction: { enabled: false },
          }),
          tools: ["bash"],
        });
        try {
          await session.bindExtensions({
            mode: "rpc",
            uiContext: {
              input: async () => JSON.stringify({ allow: true }),
              setStatus() {},
            } as unknown as ExtensionUIContext,
          });
          let turns = 0;
          const stream = () => {
            const index = turns++;
            const offset = scenario === "fixed" ? 0 : index;
            const command =
              scenario === "polling"
                ? `python3 -c "attempt=${index}; print(open('status.txt').read()[0])"`
                : scenario === "file-selection"
                  ? `python3 -c "import glob; print(open(sorted(glob.glob('job*.txt'))[${index}]).read()[0])"`
                  : scenario === "assigned-file-selection"
                    ? `python3 -c "import glob; i=${index}; print(open(sorted(glob.glob('job*.txt'))[i]).read()[0])"`
                    : `python3 -c "print(open('sample.txt').read()[${offset}])"`;
            const message = {
              role: "assistant",
              api: model.api,
              model: model.id,
              provider: model.provider,
              content:
                index < 6
                  ? [
                      {
                        type: "toolCall",
                        id: "read-" + index,
                        name: "bash",
                        arguments: { command },
                      },
                    ]
                  : [{ type: "text", text: "done" }],
              stopReason: index < 6 ? "toolUse" : "stop",
              usage: {
                input: 1,
                output: 1,
                cacheRead: 0,
                cacheWrite: 0,
                totalTokens: 2,
                cost: { ...model.cost, total: 0 },
              },
              timestamp: Date.now(),
            };
            return {
              async *[Symbol.asyncIterator]() {
                yield { type: "start", partial: { ...message, content: [] } };
                yield { type: "done", reason: message.stopReason, message };
              },
              result: async () => message,
            };
          };
          (session.agent as { streamFunction: unknown }).streamFunction =
            stream;
          const results: string[] = [];
          let lastStop: string | undefined;
          session.subscribe((event) => {
            if (event.type !== "message_end") return;
            const msg = event.message;
            if (msg.role === "assistant") lastStop = msg.stopReason;
            if (msg.role === "toolResult") {
              results.push(
                msg.content
                  .map((b) => (b.type === "text" ? b.text : ""))
                  .join(""),
              );
            }
          });
          await session.prompt("Read sample.txt");
          if (scenario === "advancing") {
            expect(calls).toHaveLength(5);
            expect(results[2]).toContain("Read a range");
            expect(turns).toBe(6);
            expect(lastStop).toBe("error");
            const history = sessionManager.buildSessionContext().messages;
            expect(history.filter((m) => m.role === "assistant")).toHaveLength(
              5,
            );
            expect(JSON.stringify(history)).not.toContain("read-5");
          } else if (scenario === "fixed") {
            expect(calls).toHaveLength(5);
            expect(results[2]).toContain("same result 3 times");
            expect(results[5]).toContain("Blocked:");
            expect(lastStop).toBe("stop");
          } else {
            expect(calls).toHaveLength(6);
            expect(results.join("")).not.toContain("loop guard");
            expect(lastStop).toBe("stop");
          }
        } finally {
          session.dispose();
        }
      } finally {
        await rm(cwd, { recursive: true, force: true });
      }
    },
    30_000,
  );
});
