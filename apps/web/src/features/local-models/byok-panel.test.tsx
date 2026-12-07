import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import {
  type ByokDraftState,
  ByokPanel,
  initialByokDraft,
  isByokDraftDirty,
} from "./byok-panel";
import type { ModelSourceSwitcher } from "./model-source-panel";
import type {
  ModelSourceStatus,
  ModelSourceSwitchRequest,
} from "./model-source-queries";

const tenantId = "tenant-northstar";
const computerId = "computer-macbook";
const modelSourceTestPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source/test";

function renderByokPanel({
  disabled = false,
  status,
  switcherRequest = vi.fn(),
}: {
  disabled?: boolean;
  status: ModelSourceStatus;
  switcherRequest?: (body: ModelSourceSwitchRequest) => void;
}) {
  const runtime = createTestTeamHubRuntime();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const switcher: ModelSourceSwitcher = {
    clearFeedback: vi.fn(),
    failure: undefined,
    pending: undefined,
    request: switcherRequest,
    saveRevision: 0,
  };

  function Harness() {
    const [draft, setDraft] = useState<ByokDraftState | null>(null);
    return (
      <ByokPanel
        computerId={computerId}
        disabled={disabled}
        draft={draft ?? undefined}
        onDraftChange={setDraft}
        status={status}
        switcher={switcher}
        tenantId={tenantId}
      />
    );
  }

  render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <Harness />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );

  return { runtime, switcherRequest };
}

describe("ByokPanel concurrency", () => {
  it("validates blank (Auto), 1..32, and invalid values, and sends or omits concurrency on Test and Save", async () => {
    const switcherRequest = vi.fn();
    const { runtime } = renderByokPanel({
      status: {
        byok: { configured: false, key_saved: false },
        direct_pi: true,
        mode: "local",
        runtime: "pi",
        runtime_model: "localmodels-lib-qwen/qwen",
      },
      switcherRequest,
    });

    const testedBodies: unknown[] = [];
    runtime.server.on("POST", modelSourceTestPath, ({ body }) => {
      testedBodies.push(body);
      return Response.json({
        context_window: 65536,
        model_id: "vllm/qwen3-32b",
        ok: true,
        protocol: "openai-chat",
        url: "http://127.0.0.1:8000/v1/chat/completions",
      });
    });

    const urlInput = screen.getByLabelText("API URL");
    const modelInput = screen.getByRole("combobox", { name: "Model" });
    const concurrencyInput = screen.getByLabelText("Concurrency");
    const testButton = screen.getByRole("button", { name: "Test" });
    const saveButton = screen.getByRole("button", {
      name: "Save & Switch to BYOK",
    });

    expect(concurrencyInput).toHaveAttribute("placeholder", "Auto");
    expect(
      screen.getByText(
        "Max concurrent requests (1–32). Leave blank for automatic detection.",
      ),
    ).toBeVisible();

    fireEvent.change(urlInput, {
      target: { value: "http://127.0.0.1:8000/v1/chat/completions" },
    });
    fireEvent.change(modelInput, { target: { value: "vllm/qwen3-32b" } });

    // Blank (Auto) is valid and omits concurrency.
    expect(concurrencyInput).not.toHaveAttribute("aria-invalid");
    expect(testButton).toBeEnabled();
    expect(saveButton).toBeEnabled();

    // Invalid inputs disable Test and Save and show validation error.
    for (const bad of ["0", "33", "abc", "1.5", "-2"]) {
      fireEvent.change(concurrencyInput, { target: { value: bad } });
      expect(concurrencyInput).toHaveAttribute("aria-invalid", "true");
      expect(
        screen.getByText(
          "Enter a whole number between 1 and 32, or leave blank for Auto.",
        ),
      ).toBeVisible();
      expect(testButton).toBeDisabled();
      expect(saveButton).toBeDisabled();

      // Direct form submit is also blocked while invalid.
      fireEvent.submit(screen.getByRole("form", { name: "BYOK" }));
      expect(switcherRequest).not.toHaveBeenCalled();
    }

    // Valid value 4 enables Test and Save and forwards concurrency: 4.
    fireEvent.change(concurrencyInput, { target: { value: "4" } });
    expect(concurrencyInput).not.toHaveAttribute("aria-invalid");
    expect(testButton).toBeEnabled();
    expect(saveButton).toBeEnabled();

    fireEvent.click(testButton);
    await waitFor(() => expect(testedBodies).toHaveLength(1));
    expect(testedBodies[0]).toEqual({
      byok: {
        base_url: "http://127.0.0.1:8000",
        concurrency: 4,
        endpoint: "/chat/completions",
        model_id: "vllm/qwen3-32b",
        path: "/v1",
        protocol: "openai-chat",
      },
    });

    fireEvent.click(saveButton);
    expect(switcherRequest).toHaveBeenCalledTimes(1);
    expect(switcherRequest).toHaveBeenLastCalledWith({
      byok: {
        base_url: "http://127.0.0.1:8000",
        concurrency: 4,
        endpoint: "/chat/completions",
        model_id: "vllm/qwen3-32b",
        path: "/v1",
        protocol: "openai-chat",
      },
      mode: "byok",
      runtime: "pi",
    });

    // Clearing back to blank omits concurrency to reset to Auto.
    fireEvent.change(concurrencyInput, { target: { value: "" } });
    fireEvent.click(saveButton);
    expect(switcherRequest).toHaveBeenCalledTimes(2);
    const resetCall = switcherRequest.mock.calls[1]![0] as {
      byok: Record<string, unknown>;
    };
    expect(resetCall.byok).not.toHaveProperty("concurrency");
  });

  it("displays saved concurrency in summary card, preserves it on Switch and Test, and tracks dirty state", async () => {
    const savedStatus: ModelSourceStatus = {
      byok: {
        base_url: "http://127.0.0.1:8000",
        concurrency: 4,
        configured: true,
        endpoint: "/chat/completions",
        key_saved: true,
        model_id: "vllm/qwen3-32b",
        path: "/v1",
        protocol: "openai-chat",
      },
      direct_pi: true,
      mode: "local",
      runtime: "pi",
      runtime_model: "localmodels-lib-qwen/qwen",
    };

    const baseline = initialByokDraft(savedStatus);
    expect(baseline.concurrency).toBe("4");
    expect(isByokDraftDirty({ ...baseline, editing: true }, savedStatus)).toBe(
      false,
    );
    expect(
      isByokDraftDirty(
        { ...baseline, concurrency: "8", editing: true },
        savedStatus,
      ),
    ).toBe(true);
    expect(
      isByokDraftDirty(
        { ...baseline, concurrency: "", editing: true },
        savedStatus,
      ),
    ).toBe(true);

    const switcherRequest = vi.fn();
    const { runtime } = renderByokPanel({
      status: savedStatus,
      switcherRequest,
    });

    const testedBodies: unknown[] = [];
    runtime.server.on("POST", modelSourceTestPath, ({ body }) => {
      testedBodies.push(body);
      return Response.json({
        context_window: 65536,
        model_id: "vllm/qwen3-32b",
        ok: true,
        protocol: "openai-chat",
        url: "http://127.0.0.1:8000/v1/chat/completions",
      });
    });

    // Summary card shows saved Concurrency value.
    expect(screen.getByText("Concurrency")).toBeVisible();
    expect(screen.getByText("4")).toBeVisible();

    // Clicking Test from summary card preserves concurrency: 4.
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    await waitFor(() => expect(testedBodies).toHaveLength(1));
    expect(testedBodies[0]).toEqual({
      byok: expect.objectContaining({ concurrency: 4 }),
    });

    // Clicking Switch from summary card preserves concurrency: 4.
    fireEvent.click(screen.getByRole("button", { name: "Switch" }));
    expect(switcherRequest).toHaveBeenCalledWith({
      byok: expect.objectContaining({
        concurrency: 4,
        model_id: "vllm/qwen3-32b",
        reuse_saved_key: true,
      }),
      mode: "byok",
      runtime: "pi",
    });

    // Entering Edit mode pre-fills Concurrency with "4".
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect(screen.getByLabelText("Concurrency")).toHaveValue("4");
  });

  it("omits the Concurrency column on the summary card when unset (Auto)", () => {
    renderByokPanel({
      status: {
        byok: {
          base_url: "http://127.0.0.1:8000",
          configured: true,
          endpoint: "/chat/completions",
          key_saved: true,
          model_id: "vllm/qwen3-32b",
          path: "/v1",
          protocol: "openai-chat",
        },
        direct_pi: true,
        mode: "byok",
        runtime: "pi",
        runtime_model: "localmodels-byok/vllm/qwen3-32b",
      },
    });

    expect(screen.queryByText("Concurrency")).toBeNull();
  });
});
