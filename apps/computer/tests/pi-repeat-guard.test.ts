import { execFile } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import { it } from "vitest";

const run = promisify(execFile);

// Run Pi in a disposable session, isolated from developer configuration.
// A plain stop after the scripted calls bounds a broken guard too.
it("ends a blocked Pi cycle without swallowing new work or a mid-run steer", async () => {
  const cwd = await mkdtemp(path.join(tmpdir(), "pi-repeat-"));
  try {
    await run(
      process.execPath,
      [
        "--input-type=module",
        "--eval",
        `
      import assert from "node:assert/strict";
      import { writeFileSync } from "node:fs";
      import { join } from "node:path";
      import {
        createAgentSession, DefaultResourceLoader, SessionManager, SettingsManager
      } from "@earendil-works/pi-coding-agent";
      import managed from "./tools/pi-mcp.mjs";

      const cwd = process.argv[1];
      const baseUrl = "http://127.0.0.1:1/v1";
      const api = "openai-completions";
      const model = {
        id: "fixture", name: "fixture", api, provider: "localmodels", baseUrl,
        input: ["text"], reasoning: false, contextWindow: 65536, maxTokens: 4096,
        cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      };
      writeFileSync(join(cwd, "models.json"), JSON.stringify({
        providers: { localmodels: { api, baseUrl, apiKey: "fixture", models: [model] } }
      }));
      for (const file of ["a", "b", "c"]) writeFileSync(join(cwd, file), "same");

      let steerAt = -1;
      let armCompaction = false;
      let gate, parallelReads = false;
      const warnings = [];
      const errors = [];
      const failures = [];
      const results = [];
      const observer = pi => {
        pi.on("agent_end", () => {
          if (armCompaction) {
            armCompaction = false;
            session.setAutoCompactionEnabled(true);
          }
        });
        // Pi emits tool_execution_start even for rejected calls.
        pi.on("tool_result", e => {
          results.push(e.content[0].text);
          if (gate && e.toolName === "read" && --gate.remaining === 0) gate.resolve();
        });
        pi.on("turn_end", async e => {
          if (e.turnIndex === steerAt) {
            writeFileSync(join(cwd, "a"), "updated");
            await session.steer("I fixed a. Read it again.");
          }
        });
      };
      const resourceLoader = new DefaultResourceLoader({
        cwd, agentDir: cwd, noExtensions: true, noSkills: true, noPromptTemplates: true,
        noThemes: true, extensionFactories: [managed, observer],
      });
      await resourceLoader.reload();
      const sessionManager = SessionManager.inMemory(cwd);
      const { session } = await createAgentSession({
        cwd, agentDir: cwd, resourceLoader, sessionManager, model, tools: ["read", "edit", "write"],
        settingsManager: SettingsManager.inMemory({ compaction: { enabled: false, keepRecentTokens: 32, reserveTokens: 60000 } }),
      });
      await session.bindExtensions({ mode: "rpc", onError: e => errors.push(e), uiContext: {
        setStatus(key, value) { if (key === "linger.repeat_loop") failures.push(value); }, input: async () => '{"allow":true}',
      } });
      let plan, requests, last, blocks;
      session.subscribe(e => {
        if (e.type === "message_end" && e.message.role === "assistant") {
          last = e.message;
          // Hold one real tool until its siblings finish. No timers or synthetic results.
          for (const tool of session.agent.state.tools) {
            if (tool.execute.wrapped) continue;
            const execute = tool.execute.bind(tool);
            tool.execute = async (id, input, ...args) => {
              if (gate && (tool.name === "write" || input.path === gate.path)) await gate.promise;
              return execute(id, input, ...args);
            };
            tool.execute.wrapped = true;
          }
        }
        if (e.type === "tool_execution_end" && !e.isError &&
            e.result.content.some(c => c.text?.includes("[Linger loop guard]"))) warnings.push(requests);
        if (e.type === "tool_execution_end" && e.isError &&
            e.result.content[0].text.startsWith("[Linger loop guard] Blocked")) blocks++;
      });
      let id = 0;
      session.agent.streamFunction = () => {
        const step = plan[requests++];
        const calls = typeof step === "function" ? step() : step ?? [];
        gate = undefined;
        if (parallelReads && requests <= 5) {
          gate = { ...Promise.withResolvers(), remaining: 1, path: requests % 2 ? "a" : "b" };
        } else if (calls[0]?.name === "write") {
          gate = { ...Promise.withResolvers(), remaining: 5 };
        }
        const message = {
          role: "assistant", api, provider: model.provider, model: model.id,
          timestamp: Date.now(), usage: { ...model.cost, totalTokens: 0, cost: { ...model.cost, total: 0 } },
          stopReason: calls.length ? "toolUse" : "stop",
          content: calls.length
            ? calls.map(c => ({ type: "toolCall", id: "call" + ++id, ...c }))
            : [{ type: "text", text: "done" }],
        };
        return {
          async *[Symbol.asyncIterator]() {
            yield { type: "start", partial: { ...message, content: [] } };
            yield { type: "done", reason: message.stopReason, message };
          },
          result: async () => message,
        };
      };
      async function check(steps, expectedStop, expectedRequests, expectedBlocks, prompt = "read") {
        plan = steps;
        requests = blocks = results.length = failures.length = warnings.length = 0;
        await session.prompt(prompt);
        assert.deepEqual(errors, []);
        assert.equal(requests, expectedRequests);
        assert.equal(blocks, expectedBlocks);
        assert.equal(last.stopReason, expectedStop);
        assert.deepEqual(failures, expectedStop === "toolUse" ? ["blocked"] : []);
      }
      const read = (path, limit = 2, offset = null) => ({name: "read", arguments: { path, limit, offset }});
      const cycle = (files, count) => Array.from({ length: count }, (_, i) =>
        [read(files[i % files.length], ["2", "02", "2.0", "2e0"][i % 4])]);
      const blocked = () => cycle("a", 7);
      try {
        await check(cycle("abc", 18), "toolUse", 18, 3);
        assert.equal(results.length, 15);
        const branch = sessionManager.getBranch();
        const terminal = branch.filter(e => e.type === "message").slice(-2);
        assert.equal(terminal[0].message.content[0].arguments.path, "c");
        assert.equal(terminal[1].message.toolCallId, "call18");
        for (const raw of terminal) {
          assert.ok(branch.some(e =>
            e.type === "context_edit" && e.targetId === raw.id && e.replacement === null));
        }
        assert.equal(sessionManager.buildSessionContext().messages.at(-1).toolCallId, "call17");
        await check([[read("c")]], "stop", 2, 0);
        assert.deepEqual(results, ["same"]);

        // The mixed batch finishes a new cycle for b. Its first two blocks
        // must still give the model a chance to recover, even on the next turn.
        const mixed = [read("a"), ...Array.from({length: 5}, () => read("b"))];
        await check([...blocked(), mixed, [read("b")], [read("b")]], "stop", 11, 5);
        assert.equal(results.length, 10);
        await check([[read("b")], ...blocked(), [read("b", 3)], [read("a")]], "stop", 11, 2);
        assert.equal(results.length, 8);
        await check([...blocked(), [read("a", 3, 0)], [read("a")]], "toolUse", 9, 3);
        assert.equal(results.length, 6);

        // A model may change the limit as soon as the first block arrives.
        // No further request should follow the next fully blocked batch.
        for (const prior of [1, 2]) {
          const start = cycle("a", 5 + prior);
          for (const next of [
            Array.from({length: 15}, () => [{name: "read", arguments: {path: "a"}}]),
            Array.from({length: 15}, () => [read("a", 3)]),
            Array.from({length: 15}, (_, i) => [read("a", i + 3)]),
          ]) {
            await check([...start, ...next], "toolUse", 7 + prior, prior + 1);
            assert.equal(results.length, 6);
          }

          // A blocked sibling has no tool_result hook. Count the probe
          // whichever order Pi admits the two calls in.
          for (const pair of [[read("a"), read("a", 3)], [read("a", 3), read("a")]]) {
            await check([...start, pair, [read("a", 4)]], "toolUse", 7 + prior, prior + 2);
            assert.equal(results.length, 6);
          }

          const both = Array.from({length: 5 + prior}, () => [read("a"), read("b")]);
          const retry = [read("a", 4), read("b", 4)];
          await check([...both, [read("b", 3), read("a", 3)], retry], "toolUse", 7 + prior, 2 * prior + 2);
          assert.equal(results.length, 12);

          // Probing only a must keep the original call for b blocked.
          await check([...both, [read("a", 3)], [read("b")]], "toolUse", 7 + prior, 2 * prior + 1);
          assert.equal(results.length, 11);

          // One changed result must release both regions, including the
          // unchanged sibling. The two files started with identical data.
          await check([...both, () => {
            writeFileSync(join(cwd, "b"), "changed");
            return [read("a", 3), read("b", 3)];
          }, retry], "stop", 8 + prior, 2 * prior);
          assert.deepEqual(results.slice(-2).sort(), ["changed", "same"]);
          writeFileSync(join(cwd, "b"), "same");
        }

        // The first block can itself be part of a mixed batch.
        await check([...cycle("a", 5), [read("a"), read("a", 3)], [read("a", 4)], [read("a", 5)]], "toolUse", 8, 3);
        assert.equal(results.length, 6);

        // Four probes can push part of a three-file cycle out of history.
        const wide = [read("a", 3), read("b", 3), read("c", 3), read("a", 4)];
        await check([...cycle("abc", 17), wide, [read("b", 4), read("c", 5)]], "toolUse", 19, 4);
        assert.equal(results.length, 19);

        // A validation error also skips tool_result, but is not a repeat block.
        const invalid = {name: "read", arguments: {}};
        await check([...blocked(), [read("a", 3), invalid], [read("a", 4)]], "stop", 10, 2);
        assert.equal(results.length, 7);

        // Each region in a locked cycle gets one probe, not an unlimited
        // budget renewed by probing another region.
        await check([...cycle("ab", 12), [read("a", 3)], [read("b", 3)], [read("a", 4)]], "toolUse", 15, 3);
        assert.equal(results.length, 12);

        // A new file, new offset, or actually changed result is still progress.
        await check([...blocked(), [read("a", 3)], [read("b")], [read("a", 4)]], "stop", 11, 2);
        assert.deepEqual(results.slice(-3), ["same", "same", "same"]);
        const twoLines = "first\\nsecond";
        writeFileSync(join(cwd, "a"), twoLines);
        await check([...blocked(), [read("a", 3)], [read("a", 2, 2)], [read("a", 4)]], "stop", 11, 2);
        assert.deepEqual(results.slice(-3), [twoLines, "second", twoLines]);
        writeFileSync(join(cwd, "a"), "same");
        await check([...blocked(), () => {
          writeFileSync(join(cwd, "a"), "changed");
          return [read("a", 3)];
        }, [read("a")]], "stop", 10, 2);
        assert.deepEqual(results.slice(-2), ["changed", "changed"]);
        writeFileSync(join(cwd, "a"), "same");

        // Mixed batches retain useful work even when one read is locked.
        writeFileSync(join(cwd, "c"), "new region");
        const mixedWork = [read("a", 4), read("c"), {name: "write", arguments: {path: "a", content: "changed"}}];
        await check([...blocked(), [read("a", 3)], mixedWork, [read("a", 4)]], "stop", 11, 3);
        assert.equal(results.length, 9);
        assert.ok(results.slice(6, 8).includes("new region"));
        assert.equal(results.at(-1), "changed");
        writeFileSync(join(cwd, "a"), "same");
        writeFileSync(join(cwd, "c"), "same");

        // A steer after the probe and a fresh Run both clear the region lock.
        steerAt = 7;
        await check([...blocked(), [read("a", 3)], [read("a", 4)]], "stop", 10, 2);
        assert.equal(results.at(-1), "updated");
        steerAt = -1;
        writeFileSync(join(cwd, "a"), "same");
        await check([...blocked(), [read("a", 3)], [read("a", 4)]], "toolUse", 9, 3);
        await check([[read("a", 4)]], "stop", 2, 0);
        assert.deepEqual(results, ["same"]);

        // The same region can have two versions in one cycle. A rollback
        // changes the most recent observation even if an older one matches.
        const version = (text, limit) => () => {
          writeFileSync(join(cwd, "a"), text);
          return [read("a", limit)];
        };
        await check([...Array.from({length: 5}, () => [version("old", 2), version("new", 3)]).flat(),
          [read("a")], [read("a", 3)], version("old", 4), [read("a", 3)]], "stop", 15, 2);
        assert.deepEqual(results.slice(-3), ["new", "old", "old"]);
        writeFileSync(join(cwd, "a"), "same");

        const replacement = {oldText: "missing", newText: "0"};
        await check(Array.from({length: 8}, (_, i) => [{name: "edit", arguments: {
          path: "a", ...(i % 2 ? {edits: JSON.stringify([{...replacement, newText: 0}])} : replacement)
        }}]), "toolUse", 8, 3);
        assert.equal(results.length, 5);

        parallelReads = true;
        await check(Array.from({length: 8}, () => [read("a"), read("b")]), "toolUse", 8, 6);
        assert.deepEqual(warnings, [3]);
        assert.equal(results.length, 10);
        parallelReads = false;

        // A write finishing after five stale reads must not be sorted ahead of them.
        const write = {name: "write", arguments: {path: "a", content: "changed"}};
        await check([[write, ...Array.from({length: 5}, () => read("a"))], [read("a")]], "stop", 3, 0);
        assert.deepEqual(results.slice(0, 5), Array(5).fill("same"));
        assert.equal(results.at(-1), "changed");

        steerAt = 6;
        await check(cycle("a", 8), "stop", 9, 2);
        assert.equal(results.at(-1), "updated");
        assert.equal(results.length, 6);
        writeFileSync(join(cwd, "a"), "stale");
        steerAt = 7;
        await check(cycle("a", 9), "stop", 10, 3);
        assert.equal(results.length, 6);
        assert.equal(results.at(-1), "updated");

        // Force a real Pi threshold compaction after the blocked batch is
        // projected out, then exercise manual and automatic recovery.
        steerAt = -1;
        const compactions = [];
        session.subscribe(e => {
          if (e.type === "compaction_end") compactions.push([e.reason, e.aborted, Boolean(e.result)]);
        });
        let summaries = 0;
        session.modelRuntime.streamSimple = () => {
          summaries++;
          const message = {
            role: "assistant", api, provider: model.provider, model: model.id,
            timestamp: Date.now(), usage: { ...model.cost, totalTokens: 0, cost: { ...model.cost, total: 0 } },
            stopReason: "stop",
            content: [{ type: "text", text: "## Goal\\nRecover after blocked cycle.\\n\\n## Progress\\nCleared blocked batch.\\n\\n## Next Steps\\nContinue reading.\\n\\n## Critical Context\\nFixture files intact." }],
          };
          return {
            async *[Symbol.asyncIterator]() {
              yield { type: "start", partial: { ...message, content: [] } };
              yield { type: "done", reason: message.stopReason, message };
            },
            result: async () => message,
          };
        };
        armCompaction = true;
        const largePrompt = "read ".repeat(7_000);
        await check(cycle("a", 8), "toolUse", 8, 3, largePrompt);
        assert.deepEqual(compactions, [["threshold", true, false]]);
        assert.equal(summaries, 0);
        await session.compact();
        plan = [];
        requests = 0;
        await session.prompt(largePrompt);
        assert.ok(summaries > 0);
        assert.deepEqual(compactions, [
          ["threshold", true, false], ["manual", false, true], ["threshold", false, true],
        ]);
      } finally {
        session.dispose();
      }
    `,
        cwd,
      ],
      {
        cwd: path.resolve(import.meta.dirname, ".."),
        env: { ...process.env, LINGER_PI_MANAGED_MCP_CONFIG: "" },
        timeout: 30_000,
      },
    );
  } finally {
    await rm(cwd, { recursive: true, force: true });
  }
}, 30_000);
