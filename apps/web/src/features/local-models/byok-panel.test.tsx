import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { ByokCombobox } from "./byok-combobox";
import { ByokPanel, type ByokDraftState } from "./byok-panel";
import {
  BYOK_PROVIDER_PRESETS,
  matchByokProviderPreset,
} from "./byok-providers";
import type { ModelSourceStatus } from "./model-source-queries";

const unconfiguredStatus: ModelSourceStatus = {
  byok: { configured: false, key_saved: false },
  direct_pi: true,
  mode: "local",
  runtime: "pi",
  runtime_model: "localmodels-library/qwen3-coder-30b",
};

function renderByokPanel(status: ModelSourceStatus = unconfiguredStatus) {
  const runtime = createTestTeamHubRuntime();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const switcher = {
    clearFeedback: vi.fn(),
    failure: undefined,
    pending: undefined,
    request: vi.fn(),
    saveRevision: 0,
  };

  function Harness() {
    const [draft, setDraft] = useState<ByokDraftState | null>(null);
    return (
      <ByokPanel
        computerId="computer-lab"
        disabled={false}
        draft={draft ?? undefined}
        onDraftChange={setDraft}
        status={status}
        switcher={switcher}
        tenantId="tenant-northstar"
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

  return { runtime, switcher };
}

describe("ByokPanel presets, combobox hint, fetch button, and inline status", () => {
  it("populates standard endpoints and shows the detected protocol badge when provider chips are selected", () => {
    renderByokPanel();
    const providerGroup = screen.getByRole("group", { name: "Provider" });
    expect(within(providerGroup).getAllByRole("button")).toHaveLength(
      BYOK_PROVIDER_PRESETS.length,
    );

    const urlInput = screen.getByLabelText("API URL");

    fireEvent.click(
      within(providerGroup).getByRole("button", { name: "Anthropic" }),
    );
    expect(urlInput).toHaveValue("https://api.anthropic.com/v1/messages");
    expect(
      document.querySelector('[data-byok-protocol="anthropic"]'),
    ).toHaveTextContent("Anthropic Messages");

    fireEvent.click(
      within(providerGroup).getByRole("button", { name: "OpenAI" }),
    );
    expect(urlInput).toHaveValue("https://api.openai.com/v1/chat/completions");
    expect(
      document.querySelector('[data-byok-protocol="openai-chat"]'),
    ).toHaveTextContent("OpenAI Chat Completions");

    fireEvent.click(
      within(providerGroup).getByRole("button", { name: "Ollama (local)" }),
    );
    expect(urlInput).toHaveValue("http://127.0.0.1:11434/v1/chat/completions");
    expect(screen.getByLabelText("API key")).toHaveAttribute(
      "placeholder",
      "Optional for local endpoints",
    );

    fireEvent.click(
      within(providerGroup).getByRole("button", { name: "Custom" }),
    );
    expect(urlInput).toHaveValue("");
    expect(document.querySelector("[data-byok-protocol]")).toBeNull();
  });

  it("opens an empty hint when clicking the combobox chevron before models are fetched", () => {
    renderByokPanel();
    fireEvent.click(
      screen.getByRole("button", { name: "Show Model suggestions" }),
    );
    expect(
      screen.getByText("Enter your API endpoint and key, then click Fetch."),
    ).toBeVisible();
  });

  it("hides the combobox chevron when there are no options and no emptyHint", () => {
    render(
      <ByokCombobox
        disabled={false}
        id="combo-test"
        label="Model"
        onOpenChange={() => undefined}
        onValueChange={() => undefined}
        open={false}
        options={[]}
        placeholder="model"
        value=""
      />,
    );
    expect(
      screen.queryByRole("button", { name: "Show Model suggestions" }),
    ).toBeNull();
  });

  it("shows a labeled Fetch button and renders test status inline without floating positioning", async () => {
    const { runtime } = renderByokPanel();
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source/test",
      () =>
        Response.json({
          context_window: 128000,
          model_id: "gpt-5.4",
          ok: true,
          protocol: "openai-chat",
          url: "https://api.openai.com/v1/chat/completions",
        }),
    );

    const fetchButton = screen.getByRole("button", { name: "Fetch" });
    expect(fetchButton).toBeDisabled();

    fireEvent.click(screen.getByRole("button", { name: "OpenAI" }));
    expect(fetchButton).toBeEnabled();

    fireEvent.change(screen.getByRole("combobox", { name: "Model" }), {
      target: { value: "gpt-5.4" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));

    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent("Connected");
    expect(status).toHaveTextContent("gpt-5.4");
    expect(status).not.toHaveClass("absolute", "bottom-full");
  });

  it("matches known origins and falls back to Custom for unrecognized URLs", () => {
    expect(
      matchByokProviderPreset("https://openrouter.ai/api/v1/chat/completions")
        ?.id,
    ).toBe("openrouter");
    expect(
      matchByokProviderPreset("http://localhost:11434/v1/chat/completions")?.id,
    ).toBe("ollama");
    expect(
      matchByokProviderPreset("https://proxy.acme.internal/v1/chat/completions")
        ?.id,
    ).toBe("custom");
    expect(matchByokProviderPreset("")).toBeUndefined();
  });
});
