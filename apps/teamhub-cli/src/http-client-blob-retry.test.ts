import { describe, expect, it, vi } from "vitest";
import { createTeamHubClient, operationHeaders } from "./http-client.js";

const config = {
  url: "https://teamhub.example",
  token: "th_agent_fixture",
  identityKey: "identity",
  scope: { kind: "room" as const, id: "room_one" },
};

function upgrading() {
  return Response.json(
    { error: { code: "service_upgrading", message: "Upgrade in progress" } },
    { status: 503, headers: { "Retry-After": "1" } },
  );
}

describe("Blob-backed TeamHub writes", () => {
  it("replays the original bytes and operation ID after an upgrade fence", async () => {
    const payload = new Blob([Uint8Array.of(0, 128, 255, 10)]);
    const received: { bytes: number[]; operationId: string | null }[] = [];
    const client = createTeamHubClient(config, {
      fetch: async (_url, options) => {
        received.push({
          bytes: Array.from(
            new Uint8Array(await new Response(options?.body).arrayBuffer()),
          ),
          operationId: new Headers(options?.headers).get(
            "x-teamhub-operation-id",
          ),
        });
        return received.length === 1
          ? upgrading()
          : Response.json({ accepted: true });
      },
      sleep: async () => {},
    });
    const response = await client.request(
      "/api/agent/v1/files/document_one/body",
      {
        method: "POST",
        body: payload,
        headers: operationHeaders("docs-replace-fixture"),
      },
    );
    expect(await response.json()).toEqual({ accepted: true });
    expect(received).toEqual([
      { bytes: [0, 128, 255, 10], operationId: "docs-replace-fixture" },
      { bytes: [0, 128, 255, 10], operationId: "docs-replace-fixture" },
    ]);
  });

  it("does not retry a Blob write whose outcome is unknown", async () => {
    const fetcher = vi.fn<typeof fetch>().mockRejectedValue(new Error("lost"));
    const client = createTeamHubClient(config, {
      fetch: fetcher,
      sleep: async () => {},
    });
    await expect(
      client.request("/api/agent/v1/files/document_one/body", {
        method: "POST",
        body: new Blob(["body"]),
        headers: operationHeaders("docs-replace-fixture"),
      }),
    ).rejects.toMatchObject({
      code: "outcome_unknown",
      details: { operation_id: "docs-replace-fixture" },
    });
    expect(fetcher).toHaveBeenCalledTimes(1);
  });

  it("keeps one-shot stream bodies ineligible for replay", async () => {
    const fetcher = vi
      .fn<typeof fetch>()
      .mockImplementation(async () => upgrading());
    const client = createTeamHubClient(config, {
      fetch: fetcher,
      sleep: async () => {},
    });
    await expect(
      client.request("/api/agent/v1/files/document_one/body", {
        method: "POST",
        body: new ReadableStream(),
        headers: operationHeaders("docs-replace-fixture"),
      }),
    ).rejects.toMatchObject({ code: "service_upgrading" });
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});
