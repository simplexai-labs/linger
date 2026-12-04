import { describe, expect, it, vi } from "vitest";
import { runCli } from "./cli.js";
import { requestUrlText } from "./test-support/fetch-text.js";

type Json = Record<string, unknown>;

function fixture(
  responses: readonly (Response | { status?: number; body: Json })[],
) {
  const calls: {
    method: string;
    url: string;
    operationId: string | null;
  }[] = [];
  const output: string[] = [];
  const errors: string[] = [];
  let index = 0;
  const fetcher = vi.fn<typeof fetch>(async (url, init) => {
    const headers = new Headers(init?.headers);
    calls.push({
      method: init?.method ?? "GET",
      url: requestUrlText(url),
      operationId: headers.get("x-teamhub-operation-id"),
    });
    const entry = responses[Math.min(index, responses.length - 1)]!;
    index += 1;
    if (entry instanceof Response) return entry;
    return Response.json(entry.body, { status: entry.status ?? 200 });
  });
  const deps = {
    cwd: process.cwd(),
    env: {
      TEAMHUB_URL: "https://teamhub.example",
      TEAMHUB_TOKEN: "th_agent_fixture",
    },
    fetch: fetcher,
    stdout: (s: string) => void output.push(s),
    stderr: (s: string) => void errors.push(s),
  };
  return { calls, output, errors, deps };
}

const sampleList = {
  agent_actor_id: "actor_agent_one",
  binding_version: 7,
  effective_count: 2,
  limit: 100,
  items: [
    {
      skill_id: "simplexai_teamhub_files",
      name: "teamhub-files",
      manifest_version: "1.0.5",
      source: "default",
      is_default: true,
      enabled: true,
      access_scope: "platform",
    },
    {
      binding_id: "agent_skill_binding_one",
      skill_id: "skill_notes",
      name: "sidebar-notes",
      manifest_version: "1.0.1",
      source: "explicit",
      is_default: false,
      enabled: true,
      access_scope: "owner",
      updated_at: "2026-12-01T00:00:00Z",
    },
  ],
};

describe("skill list", () => {
  it("renders default and explicit bindings with counts", async () => {
    const f = fixture([{ body: sampleList }]);
    expect(await runCli(["skill", "list"], f.deps)).toBe(0);
    expect(f.calls).toEqual([
      {
        method: "GET",
        url: "https://teamhub.example/api/agent/v1/skills/bindings",
        operationId: null,
      },
    ]);
    const text = f.output.join("");
    expect(text).toContain("actor_agent_one");
    expect(text).toContain("2/100");
    expect(text).toContain("binding version 7");
    expect(text).toContain("teamhub-files");
    expect(text).toContain("default");
    expect(text).toContain("sidebar-notes");
    expect(text).toContain("agent_skill_binding_one");
    expect(text).toContain("installed");
  });

  it("prints structured JSON with --json", async () => {
    const f = fixture([{ body: sampleList }]);
    expect(await runCli(["skill", "list", "--json"], f.deps)).toBe(0);
    expect(JSON.parse(f.output.join(""))).toEqual(sampleList);
  });

  it("shows capacity guidance when effective_count reaches limit", async () => {
    const f = fixture([
      { body: { ...sampleList, effective_count: 100, limit: 100 } },
    ]);
    expect(await runCli(["skill", "list"], f.deps)).toBe(0);
    expect(f.output.join("")).toContain("teamhub skill unbind");
  });
});

describe("skill unbind", () => {
  it("unbinds by name or binding_id with optional expected version and operation id", async () => {
    const receipt = {
      unbound: true,
      binding_id: "agent_skill_binding_one",
      skill_id: "skill_notes",
      name: "sidebar-notes",
      manifest_version: "1.0.1",
      binding_version: 8,
      replayed: false,
    };
    const f = fixture([{ body: receipt }]);
    expect(
      await runCli(
        [
          "skill",
          "unbind",
          "sidebar-notes",
          "--expected-binding-version",
          "7",
          "--operation-id",
          "op-unbind-1",
        ],
        f.deps,
      ),
    ).toBe(0);
    expect(f.calls).toEqual([
      {
        method: "DELETE",
        url: "https://teamhub.example/api/agent/v1/skills/bindings/sidebar-notes?expected_binding_version=7",
        operationId: "op-unbind-1",
      },
    ]);
    const text = f.output.join("");
    expect(text).toContain("Unbound Skill sidebar-notes");
    expect(text).toContain("agent_skill_binding_one");
    expect(text).toContain("binding version 8");
  });

  it("outputs JSON receipt with --json including replayed status", async () => {
    const receipt = {
      unbound: true,
      binding_id: "agent_skill_binding_one",
      skill_id: "skill_notes",
      name: "sidebar-notes",
      manifest_version: "1.0.1",
      binding_version: 8,
      replayed: true,
    };
    const f = fixture([{ body: receipt }]);
    expect(
      await runCli(
        ["skill", "unbind", "agent_skill_binding_one", "--json"],
        f.deps,
      ),
    ).toBe(0);
    expect(JSON.parse(f.output.join(""))).toEqual(receipt);
  });

  it.each([
    [[]],
    [["../escape"]],
    [["a", "b"]],
    [["sidebar-notes", "--expected-binding-version", "0"]],
    [["sidebar-notes", "--expected-binding-version", "abc"]],
  ])("rejects invalid arguments %j before any HTTP request", async (args) => {
    const f = fixture([{ body: {} }]);
    expect(await runCli(["skill", "unbind", ...args], f.deps)).toBe(2);
    expect(f.calls).toEqual([]);
  });

  it("renders enriched skill_set_conflict issues and exits with code 3", async () => {
    const f = fixture([
      {
        status: 409,
        body: {
          error: {
            code: "skill_set_conflict",
            message:
              'Skill name "teamhub-files" conflicts with managed default Skill teamhub-files (simplexai_teamhub_files)',
            request_id: "req_conflict_1",
            issues: [
              {
                path: "teamhub-files",
                code: "default_name_conflict",
                message:
                  'Skill name "teamhub-files" conflicts with managed default Skill teamhub-files (simplexai_teamhub_files)',
              },
            ],
          },
        },
      },
    ]);
    expect(await runCli(["skill", "unbind", "dup-skill"], f.deps)).toBe(3);
    const errText = f.errors.join("");
    expect(errText).toContain("teamhub: skill_set_conflict:");
    expect(errText).toContain("teamhub skill list");
    expect(errText).toContain("default_name_conflict");
    expect(errText).toContain("simplexai_teamhub_files");
  });

  it("exits 4 when trying to unbind a managed default skill and 5 on missing binding", async () => {
    const defaultResp = fixture([
      {
        status: 403,
        body: {
          error: {
            code: "operation_forbidden",
            message:
              "managed default Skill teamhub-files (simplexai_teamhub_files) cannot be unbound",
            request_id: "req_default_1",
            issues: [
              {
                path: "teamhub-files",
                code: "default_skill_immutable",
                message:
                  "managed default Skill teamhub-files (simplexai_teamhub_files) cannot be unbound",
              },
            ],
          },
        },
      },
    ]);
    expect(
      await runCli(["skill", "unbind", "teamhub-files"], defaultResp.deps),
    ).toBe(4);
    expect(defaultResp.errors.join("")).toContain("default_skill_immutable");

    const missingResp = fixture([
      {
        status: 404,
        body: {
          error: {
            code: "not_found",
            message: "Skill binding was not found for this Agent",
            request_id: "req_missing_1",
          },
        },
      },
    ]);
    expect(
      await runCli(
        ["skill", "unbind", "binding_other_tenant"],
        missingResp.deps,
      ),
    ).toBe(5);
  });
});
