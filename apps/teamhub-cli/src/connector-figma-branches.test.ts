import { expect, it } from "vitest";
import { runCli } from "./cli.js";
import { figmaTarget } from "./connector-figma.js";
import inputs from "./test-support/connector-tool-inputs.json" with { type: "json" };
import { requestBodyText, requestUrlText } from "./test-support/fetch-text.js";

it.each(["design", "file"])(
  "reads the selected branch from a Figma %s link",
  async (kind) => {
    const output: string[] = [];
    const errors: string[] = [];
    const calls: unknown[] = [];
    const fetcher: typeof fetch = async (url, init) => {
      const endpoint = requestUrlText(url);
      const body = JSON.parse(requestBodyText(init?.body ?? "{}"));
      if (endpoint.endsWith("/apps/account")) {
        return Response.json({
          status: "ready",
          account: {
            connection_id: "connection_figma",
            app_key: "figma",
            display_name: "Design",
            identity_label: "designer@example.test",
          },
        });
      }
      if (endpoint.endsWith("/apps/tools/bind")) {
        return Response.json({
          tools: (body.tool_slugs as string[]).map((slug) => ({
            tool_slug: slug,
            tool_version: body.tool_version,
            app_key: "figma",
            input_schema: (inputs as Record<string, unknown>)[slug],
          })),
        });
      }
      if (endpoint.endsWith("/apps/tools/execute")) {
        calls.push(body.arguments);
        return Response.json({
          data: {
            name: body.arguments.file_key === "BranchKey" ? "Branch" : "Main",
            nodes: {
              "1:2": { document: { id: "1:2", name: "Screen", type: "FRAME" } },
            },
          },
        });
      }
      throw new Error(`Unexpected endpoint ${endpoint}`);
    };
    const code = await runCli(
      [
        "figma",
        "read",
        `https://www.figma.com/${kind}/MainKey/branch/BranchKey/Design?node-id=1-2`,
        "--json",
      ],
      {
        cwd: process.cwd(),
        env: {
          TEAMHUB_URL: "https://teamhub.example",
          TEAMHUB_TOKEN: "th_agent_fixture",
        },
        fetch: fetcher,
        stdout: (value) => {
          output.push(value);
        },
        stderr: (value) => {
          errors.push(value);
        },
      },
    );
    expect(errors).toEqual([]);
    expect(code).toBe(0);
    expect(JSON.parse(output.join(""))).toMatchObject({
      file: {
        fileKey: "BranchKey",
        name: "Branch",
        document: { nodeId: "1:2" },
      },
    });
    expect(calls).toEqual([{ file_key: "BranchKey", ids: "1:2", depth: 1 }]);
  },
);

it("keeps main-file links named branch and rejects an empty branch target", () => {
  expect(figmaTarget("https://www.figma.com/design/MainKey/branch")).toEqual({
    fileKey: "MainKey",
  });
  expect(() =>
    figmaTarget("https://www.figma.com/design/MainKey/branch/"),
  ).toThrow("The Figma branch link has no valid branch key.");
});
