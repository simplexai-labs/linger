import { sleep } from "@linger/service-kit";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CliError } from "./errors.js";
import { createTeamHubClient, operationHeaders } from "./http-client.js";

const config = {
  url: "https://teamhub.example",
  token: "th_agent_fixture",
  identityKey: "identity",
  scope: { kind: "room" as const, id: "room_one" },
};

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("TeamHub request cancellation", () => {
  it("rejects a read whose caller has already aborted", async () => {
    const controller = new AbortController();
    controller.abort();
    const client = createTeamHubClient(config, {
      fetch: async (_url, options) => {
        options?.signal?.throwIfAborted();
        return Response.json({ files: [] });
      },
    });
    await expect(
      client.api.GET("/api/agent/v1/files", { signal: controller.signal }),
    ).rejects.toMatchObject({ code: "connection_failed" });
  });

  it("stops an in-flight read when the caller aborts", async () => {
    const controller = new AbortController();
    const client = createTeamHubClient(config, {
      fetch: async (_url, options) => {
        controller.abort();
        options?.signal?.throwIfAborted();
        return Response.json({ files: [] });
      },
    });
    await expect(
      client.api.GET("/api/agent/v1/files", { signal: controller.signal }),
    ).rejects.toMatchObject({ code: "connection_failed" });
  });

  it.each(["typed", "direct"] as const)(
    "retains the transport deadline when a %s request has a caller signal",
    async (kind) => {
      const deadline = new AbortController();
      const timeout = vi
        .spyOn(AbortSignal, "timeout")
        .mockReturnValue(deadline.signal);
      const client = createTeamHubClient(config, {
        fetch: async (_url, options) => {
          deadline.abort();
          options?.signal?.throwIfAborted();
          return Response.json({ files: [] });
        },
      });
      const options = { signal: new AbortController().signal };
      const pending =
        kind === "typed"
          ? client.api.GET("/api/agent/v1/files", options)
          : client.request("/api/agent/v1/files", options);
      await expect(pending).rejects.toMatchObject({
        code: "connection_failed",
      });
      expect(timeout).toHaveBeenCalledExactlyOnceWith(180_000);
    },
  );

  describe.each(["typed", "direct"] as const)("%s upgrade retries", (kind) => {
    it.each(["caller", "deadline"] as const)(
      "preserves the rejected write when the %s aborts during retry sleep",
      async (abortSource) => {
        vi.useFakeTimers();
        const caller = new AbortController();
        const deadlines: AbortController[] = [];
        const timeout = vi
          .spyOn(AbortSignal, "timeout")
          .mockImplementation(() => {
            const deadline = new AbortController();
            deadlines.push(deadline);
            return deadline.signal;
          });
        let startedSleeping!: () => void;
        const sleeping = new Promise<void>((resolve) => {
          startedSleeping = resolve;
        });
        const fetcher = vi.fn<typeof fetch>().mockImplementation(async () =>
          Response.json(
            {
              error: {
                code: "service_upgrading",
                message: "Service upgrade in progress",
              },
            },
            { status: 503, headers: { "Retry-After": "5" } },
          ),
        );
        let waits = 0;
        const client = createTeamHubClient(config, {
          fetch: fetcher,
          sleep: (ms, signal) => {
            waits += 1;
            // The deadline must survive a completed retry before the next wait.
            if (abortSource === "deadline" && waits === 1)
              return Promise.resolve();
            const pending = sleep(ms, signal);
            startedSleeping();
            return pending;
          },
        });
        const body = {
          invocation_id: "invocation_one",
          messages: ["A write rejected by the upgrade fence"],
        };
        const options = {
          headers: operationHeaders("op-cancel-upgrade"),
          ...(abortSource === "caller" ? { signal: caller.signal } : {}),
        };
        const pending =
          kind === "typed"
            ? client.api.POST("/api/agent/v1/direct-messages", {
                ...options,
                body,
              })
            : client.request("/api/agent/v1/direct-messages", {
                ...options,
                method: "POST",
                body: JSON.stringify(body),
              });
        const result = pending.catch((error: unknown) => error);
        await sleeping;
        if (abortSource === "caller") caller.abort();
        else deadlines[0]!.abort();
        await vi.runAllTimersAsync();

        const error = await result;
        expect(error).toBeInstanceOf(CliError);
        expect(error).toMatchObject({
          code: "service_upgrading",
          details: {
            http_status: 503,
            retryable: true,
            retry_after_seconds: 5,
            operation_id: "op-cancel-upgrade",
          },
        });
        expect(fetcher).toHaveBeenCalledTimes(abortSource === "caller" ? 1 : 2);
        expect(timeout).toHaveBeenCalledExactlyOnceWith(180_000);
      },
    );
  });
});
