import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

import { localComputersQueryKey } from "@/features/local-computer/local-computer-queries";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import type {
  TeamHubLocalComputerPage,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";

import { agentRuntimeMessages } from "./agent-runtime.messages";
import {
  type AgentRuntimeField,
  EditAgentRuntimeDialog,
  type AgentRuntimeUpdateInput,
} from "./edit-agent-runtime-dialog";

type LocalComputer = TeamHubLocalComputerPage["items"][number];

describe("EditAgentRuntimeDialog", () => {
  it("shows the saved model as it is while the computers load", () => {
    renderDialog({ onSave: vi.fn(), computersPending: true });
    expect(setting("Model")).toHaveTextContent("codex-default");
    expect(setting("Model")).not.toHaveTextContent(/Unavailable/);
  });

  it("preserves a removed model and requires an explicit selection", async () => {
    const registration = localCodexAgent();
    registration.runtime.model = "removed-model";
    const onSave = vi.fn();
    renderDialog({ registration, onSave });
    await screen.findByText(
      "The current model is unavailable. Choose another model.",
    );
    expect(setting("Model")).toHaveTextContent("removed-model · Unavailable");
    const list = await openSetting("Model");
    const removed = within(list).getByRole("option", {
      name: "removed-model · Unavailable",
    });
    expect(removed).toHaveAttribute("aria-selected", "true");
    expect(removed).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
    expect(onSave).not.toHaveBeenCalled();
  });
  it("keeps the saved Reasoning beside an unavailable model", async () => {
    const registration = localCodexAgent();
    registration.runtime.model = "removed-model";
    registration.runtime.reasoning_effort = "medium";
    renderDialog({ registration, onSave: vi.fn(), field: "model" });
    await screen.findByText(
      "The current model is unavailable. Choose another model.",
    );
    const reasoning = setting("Reasoning");
    expect(reasoning).toHaveTextContent("Medium · Unavailable");
    expect(reasoning).toBeDisabled();
    fireEvent.click(reasoning);
    expect(reasoning).toHaveAttribute("aria-expanded", "false");
  });
  it("shows a known empty catalog without restoring defaults", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes = computer.runtimes.map((runtime) => ({
      ...runtime,
      models: [],
    }));
    renderDialog({ onSave: vi.fn(), computersOverride: { items: [computer] } });
    await screen.findByText("No models are available for this runtime.");
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
  });
  it.each([
    ["model", false],
    ["reasoning", true],
  ] as const)(
    "locks the placement when opened from %s",
    async (field, modelLocked) => {
      renderDialog({ onSave: vi.fn(), field });
      await waitFor(() =>
        expect(setting("Model")).toHaveTextContent("Codex default"),
      );
      expect(setting("Computer")).toBeDisabled();
      expect(setting("Runtime")).toBeDisabled();
      expect(setting("Model")).toHaveProperty("disabled", modelLocked);
    },
  );
  it("edits the model and reasoning without changing the bound Computer or workspace", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({ onSave });
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent("Codex default"),
    );
    const computer = setting("Computer");
    expect(computer).toHaveTextContent("Old Mac");
    // The composer opens the full Runtime settings, so the Computer stays
    // selectable there; leaving it alone keeps the bound placement.
    expect(computer).toBeEnabled();
    await choose("Model", "Codex fast");
    await choose("Reasoning", "High");
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "codex-fast",
        reasoning_effort: "high",
        placement: localCodexAgent().runtime.placement,
      },
    });
  });

  it("opens a setting's choices in a list that closes once one is chosen", async () => {
    renderDialog({ onSave: vi.fn() });
    const model = await screen.findByRole("combobox", { name: "Agent model" });
    await waitFor(() => expect(model).toHaveTextContent("Codex default"));
    // No setting starts open.
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(model).toHaveAttribute("aria-expanded", "false");

    const list = await openSetting("Model");
    expect(model).toHaveAttribute("aria-expanded", "true");
    expect(
      within(list)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual(["Codex default", "Codex fast"]);
    fireEvent.click(within(list).getByRole("option", { name: "Codex fast" }));
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    expect(model).toHaveAttribute("aria-expanded", "false");
    expect(model).toHaveTextContent("Codex fast");
  });

  it("never falls back to a different computer if the configured binding is missing", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const registration = localCodexAgent();
    if (registration.runtime.placement?.type === "local") {
      registration.runtime.placement.computer_id = "computer-removed";
    }
    renderDialog({ onSave, registration });
    await screen.findByText("Runtime options are unavailable.");
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
    expect(onSave).not.toHaveBeenCalled();
  });

  it("rebinds to a writable workspace on the same computer when the saved workspace grant is missing", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const registration = localCodexAgent();
    registration.agent_type = "anotherme";
    registration.runtime = {
      model: "gpt-5.6-terra",
      reasoning_effort: "medium",
      placement: {
        computer_id: "computer-old",
        runtime_type: "codex",
        type: "local",
        workspace_grant_id: "grant-removed",
      },
    };
    const computer = localComputer("computer-old", "My PC", "online", {
      workspace_grants: [
        { grant_id: "grant-read", label: "Read only", mode: "read-only" },
        {
          grant_id: "grant-current",
          label: "Linger",
          mode: "workspace-write",
        },
      ],
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
            label: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
            allowed_reasoning_effort: ["low", "medium"],
            default_reasoning_effort: "medium",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];

    renderDialog({
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });
    await screen.findByText(
      "The current model is unavailable. Choose another model.",
    );
    expect(
      screen.queryByText("Runtime options are unavailable."),
    ).not.toBeInTheDocument();
    expect(setting("Model")).toHaveTextContent("gpt-5.6-terra · Unavailable");
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();

    await choose("Runtime", "Pi", "Ready");
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(
        "qwen3.8-flash-next-nvfp4-nvfp4-qad",
      ),
    );
    expect(
      screen.queryByText("Runtime options are unavailable."),
    ).not.toBeInTheDocument();
    expect(
      screen.getByText(
        "The saved workspace is unavailable. Saving will use Linger.",
      ),
    ).toBeVisible();
    const save = screen.getByRole("button", { name: "Save Runtime" });
    expect(save).toBeEnabled();

    fireEvent.click(save);
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
        reasoning_effort: "medium",
        placement: {
          computer_id: "computer-old",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-current",
        },
      },
    });
  });

  it("keeps the configured writable workspace grant when multiple writable grants exist", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const registration = localCodexAgent();
    if (registration.runtime.placement?.type === "local") {
      registration.runtime.placement.workspace_grant_id = "grant-second";
    }
    const computer = localComputer("computer-old", "Old Mac", "online", {
      workspace_grants: [
        {
          grant_id: "grant-first",
          label: "First",
          mode: "workspace-write",
        },
        {
          grant_id: "grant-second",
          label: "Second",
          mode: "workspace-write",
        },
      ],
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent("Codex default"),
    );
    expect(
      screen.queryByText(/The saved workspace is unavailable\./),
    ).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "codex-default",
        placement: {
          computer_id: "computer-old",
          runtime_type: "codex",
          type: "local",
          workspace_grant_id: "grant-second",
        },
      },
    });
  });

  it("rebinds when the saved workspace grant is downgraded to read-only and blocks saving when no writable grant exists", async () => {
    const onSaveWritable = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const downgradedRegistration = localCodexAgent();
    if (downgradedRegistration.runtime.placement?.type === "local") {
      downgradedRegistration.runtime.placement.workspace_grant_id =
        "grant-read";
    }
    const mixedComputer = localComputer("computer-old", "Old Mac", "online", {
      workspace_grants: [
        { grant_id: "grant-read", label: "Read only", mode: "read-only" },
        {
          grant_id: "grant-writable",
          label: "Writable",
          mode: "workspace-write",
        },
      ],
    });
    const { unmount } = renderDialog({
      computersOverride: { items: [mixedComputer] },
      onSave: onSaveWritable,
      registration: downgradedRegistration,
    });
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Save Runtime" }),
      ).toBeEnabled(),
    );
    expect(
      screen.getByText(
        "The saved workspace is unavailable. Saving will use Writable.",
      ),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSaveWritable).toHaveBeenCalledWith({
      runtime: {
        model: "codex-default",
        placement: {
          computer_id: "computer-old",
          runtime_type: "codex",
          type: "local",
          workspace_grant_id: "grant-writable",
        },
      },
    });
    unmount();

    const onSaveReadOnly = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const readOnlyComputer = localComputer(
      "computer-old",
      "Old Mac",
      "online",
      {
        workspace_grants: [
          { grant_id: "grant-read", label: "Read only", mode: "read-only" },
        ],
      },
    );
    const readOnlyView = renderDialog({
      computersOverride: { items: [readOnlyComputer] },
      onSave: onSaveReadOnly,
      registration: downgradedRegistration,
    });
    expect(
      await screen.findByText(
        "This computer has no writable workspace. Choose another computer.",
      ),
    ).toBeVisible();
    expect(
      screen.queryByText("Runtime options are unavailable."),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
    expect(onSaveReadOnly).not.toHaveBeenCalled();
    readOnlyView.unmount();

    const onCloseLocked = vi.fn();
    renderDialog({
      computersOverride: { items: [readOnlyComputer] },
      field: "model",
      onClose: onCloseLocked,
      onSave: onSaveReadOnly,
      registration: downgradedRegistration,
    });
    const computersLink = await screen.findByRole("link", {
      name: "Settings › Computers",
    });
    expect(computersLink).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/computers",
    );
    expect(computersLink.closest("p")).toHaveTextContent(
      "This computer has no writable workspace. Add a writable folder in Settings › Computers.",
    );
    expect(
      screen.queryByText(/Choose another computer\./),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
    fireEvent.click(computersLink);
    expect(onCloseLocked).toHaveBeenCalledTimes(1);
  });

  it("keeps the chosen runtime and model when re-selecting the already selected computer", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [{ id: "pi-local", label: "Pi local" }],
        status: "ready",
        type: "pi",
      },
    ];
    renderDialog({ computersOverride: { items: [computer] }, onSave });
    await choose("Runtime", "Pi", "Ready");
    await waitFor(() => expect(setting("Model")).toHaveTextContent("Pi local"));
    await choose("Computer", "Old Mac", "Online");
    expect(setting("Runtime")).toHaveTextContent("Pi");
    expect(setting("Model")).toHaveTextContent("Pi local");
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "pi-local",
        placement: {
          computer_id: "computer-old",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    });
  });

  it("keeps the form usable when a background computer refetch fails with cached data", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const listTenantLocalComputers = vi
      .fn()
      .mockResolvedValueOnce({
        items: [localComputer("computer-old", "Old Mac", "online")],
      })
      .mockRejectedValueOnce(new Error("transient network error"));
    render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <EditAgentRuntimeDialog
            client={{ listTenantLocalComputers }}
            isPending={false}
            onClose={vi.fn()}
            onSave={onSave}
            registration={localCodexAgent()}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );
    const save = await screen.findByRole("button", { name: "Save Runtime" });
    await waitFor(() => expect(save).toBeEnabled());
    await act(async () => {
      await queryClient.refetchQueries({
        queryKey: localComputersQueryKey("tenant-northstar"),
      });
    });
    expect(listTenantLocalComputers).toHaveBeenCalledTimes(2);
    expect(
      screen.queryByText("Runtime options are unavailable."),
    ).not.toBeInTheDocument();
    expect(save).toBeEnabled();
  });

  it("renders dynamic model-advertised reasoning efforts like minimal and future tokens", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes[1] = {
      type: "codex",
      status: "ready",
      models: [
        {
          id: "codex-default",
          label: "Codex default",
          allowed_reasoning_effort: ["minimal", "low", "custom_tier"],
          default_reasoning_effort: "minimal",
        },
      ],
    };
    renderDialog({ onSave, computersOverride: { items: [computer] } });
    await waitFor(() =>
      expect(setting("Reasoning")).toHaveTextContent("Minimal"),
    );
    await choose("Reasoning", "Custom tier");
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "codex-default",
        reasoning_effort: "custom_tier",
        placement: localCodexAgent().runtime.placement,
      },
    });
  });

  it.each(["claude", "pi"] as const)(
    "switches local runtime to %s while retaining the Computer and transport",
    async (type) => {
      const onSave = vi.fn();
      const computer = localComputer("computer-old", "Old Mac", "online");
      computer.runtimes = [
        ...computer.runtimes.filter((item) => item.type !== type),
        {
          type,
          status: "ready",
          models: [{ id: "custom-model", label: "Custom model" }],
        },
      ];
      renderDialog({ onSave, computersOverride: { items: [computer] } });
      await waitFor(() =>
        expect(setting("Runtime")).toHaveTextContent("Codex"),
      );
      await choose("Runtime", type === "pi" ? "Pi" : "Claude Code", "Ready");
      await waitFor(() =>
        expect(setting("Model")).toHaveTextContent("Custom model"),
      );
      fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
      expect(onSave).toHaveBeenCalledWith({
        runtime: {
          model: "custom-model",
          placement: {
            ...localCodexAgent().runtime.placement,
            runtime_type: type,
          },
        },
      });
    },
  );

  it("names a missing runtime and gives its install command", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online", {
      platform: "darwin",
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_NOT_INSTALLED",
        message: "Runtime executable not found",
        models: [],
        status: "not_installed",
        type: "pi",
      },
    ];
    renderDialog({ computersOverride: { items: [computer] }, onSave: vi.fn() });
    await choose("Runtime", "Pi", "Not installed");
    expect(
      screen.getByText("npm install -g @earendil-works/pi-coding-agent"),
    ).toBeVisible();
    expect(
      screen.queryByText("Runtime executable not found"),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
  });

  it("tells the owner to update an incompatible Antigravity CLI with agy update", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online", {
      platform: "darwin",
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_INCOMPATIBLE",
        message: "antigravity version 1.5.9 is below minimum 1.5.12",
        models: [],
        status: "incompatible",
        type: "antigravity",
        version: "1.5.9",
      },
    ];
    renderDialog({ computersOverride: { items: [computer] }, onSave: vi.fn() });
    await choose("Runtime", "Antigravity", "Update needed");
    expect(screen.getByText("Antigravity update required")).toBeVisible();
    expect(
      screen.getByText("antigravity version 1.5.9 is below minimum 1.5.12"),
    ).toBeVisible();
    expect(screen.getByText("agy update")).toBeVisible();
    expect(
      screen.queryByText("The npm commands need Node.js."),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
  });

  it("reports a Linger Computer upgrade instead of an AI app update when upgrade_required is set", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online", {
      platform: "darwin",
      upgrade_required: true,
    });
    renderDialog({ computersOverride: { items: [computer] }, onSave: vi.fn() });
    const link = await screen.findByRole("link", {
      name: "Settings › Computers",
    });
    expect(link.closest("div")).toHaveTextContent(
      "Old Mac needs a Linger update.",
    );
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
  });

  it("ignores stale model entries on a non-ready runtime until it turns ready", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const computer = localComputer("computer-old", "Old Mac", "online");
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave,
      queryClient,
    });
    await choose("Runtime", "Claude Code", "Sign-in required");
    expect(setting("Model")).toHaveTextContent("No models available");
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();

    await act(async () => {
      queryClient.setQueryData(localComputersQueryKey("tenant-northstar"), {
        items: [
          {
            ...computer,
            runtimes: computer.runtimes.map((item) =>
              item.type === "claude"
                ? {
                    models: [
                      {
                        id: "claude-sonnet-4-6",
                        label: "Claude Sonnet 4.6",
                      },
                    ],
                    status: "ready" as const,
                    type: item.type,
                  }
                : item,
            ),
          },
        ],
      });
    });
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent("Claude Sonnet 4.6"),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "claude-sonnet-4-6",
        placement: {
          computer_id: "computer-old",
          runtime_type: "claude",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    });
  });

  it("picks a model once the chosen runtime turns ready while open", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const computer = localComputer("computer-old", "Old Mac", "online");
    // A signed-out runtime reports no models until it is ready.
    const claudeModels = computer.runtimes[0]!.models;
    computer.runtimes[0] = { ...computer.runtimes[0]!, models: [] };
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave,
      queryClient,
    });
    await choose("Runtime", "Claude Code", "Sign-in required");
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();

    await act(async () => {
      queryClient.setQueryData(localComputersQueryKey("tenant-northstar"), {
        items: [
          {
            ...computer,
            runtimes: computer.runtimes.map((item) =>
              item.type === "claude"
                ? {
                    models: claudeModels,
                    status: "ready" as const,
                    type: item.type,
                  }
                : item,
            ),
          },
        ],
      });
    });
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent("Claude default"),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "claude-default",
        placement: {
          computer_id: "computer-old",
          runtime_type: "claude",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    });
  });

  it("blocks an unauthenticated target and allows choosing a ready runtime again", async () => {
    const onSave = vi.fn();
    renderDialog({ onSave });
    await waitFor(() => expect(setting("Runtime")).toHaveTextContent("Codex"));
    await choose("Runtime", "Claude Code", "Sign-in required");
    expect(screen.getByText("Claude Code sign-in required")).toBeVisible();
    expect(screen.getByText("claude auth login")).toBeVisible();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
    await choose("Runtime", "Codex", "Ready");
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Save Runtime" }),
      ).toBeEnabled(),
    );
    expect(onSave).not.toHaveBeenCalled();
  });

  it("saves on an offline Computer from its last reported Runtimes", async () => {
    renderDialog({
      onSave: vi.fn(),
      computersOverride: {
        items: [localComputer("computer-old", "Old Mac", "offline")],
      },
    });
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Save Runtime" }),
      ).toBeEnabled(),
    );
  });

  it("moves to another computer keeping the ready runtime, model, and reasoning", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const registration = localCodexAgent();
    registration.runtime.model = "codex-fast";
    registration.runtime.reasoning_effort = "high";
    const target = localComputer("computer-new", "New Mac", "online", {
      workspace_grants: [
        { grant_id: "grant-read", label: "Read only", mode: "read-only" },
        {
          grant_id: "grant-new-workspace",
          label: "New workspace",
          mode: "workspace-write",
        },
      ],
    });
    renderDialog({
      computersOverride: {
        items: [localComputer("computer-old", "Old Mac", "online"), target],
      },
      field: "computer",
      onSave,
      registration,
    });
    await waitFor(() =>
      expect(setting("Computer")).toHaveTextContent("Old Mac"),
    );
    expect(screen.queryByText(agentRuntimeMessages.moveHint.source)).toBeNull();
    await choose("Computer", "New Mac", "Online");
    expect(setting("Runtime")).toHaveTextContent("Codex");
    expect(setting("Model")).toHaveTextContent("Codex fast");
    expect(setting("Reasoning")).toHaveTextContent("High");
    expect(
      screen.getByText(agentRuntimeMessages.moveHint.source),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Move Agent" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "codex-fast",
        reasoning_effort: "high",
        placement: {
          computer_id: "computer-new",
          runtime_type: "codex",
          type: "local",
          workspace_grant_id: "grant-new-workspace",
        },
      },
    });
  });

  it("falls back to the target's first model and its default reasoning", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const registration = localCodexAgent();
    registration.runtime.model = "codex-fast";
    registration.runtime.reasoning_effort = "high";
    const target = localComputer("computer-new", "New Mac", "online");
    target.runtimes = [
      {
        models: [
          {
            id: "codex-next",
            label: "Codex next",
            allowed_reasoning_effort: ["low", "medium"],
            default_reasoning_effort: "medium",
          },
        ],
        status: "ready",
        type: "codex",
      },
    ];
    renderDialog({
      computersOverride: {
        items: [localComputer("computer-old", "Old Mac", "online"), target],
      },
      field: "computer",
      onSave,
      registration,
    });
    await waitFor(() =>
      expect(setting("Computer")).toHaveTextContent("Old Mac"),
    );
    await choose("Computer", "New Mac", "Online");
    expect(setting("Model")).toHaveTextContent("Codex next");
    expect(setting("Reasoning")).toHaveTextContent("Medium");
    fireEvent.click(screen.getByRole("button", { name: "Move Agent" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: expect.objectContaining({
        model: "codex-next",
        reasoning_effort: "medium",
      }),
    });
  });

  it("leaves the runtime empty when the current runtime isn't ready on the target", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const target = localComputer("computer-new", "New Mac", "online");
    target.runtimes = [
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message: "Codex authentication is required",
        models: [{ id: "codex-default", label: "Codex default" }],
        status: "authentication_required",
        type: "codex",
      },
      {
        models: [{ id: "claude-default", label: "Claude default" }],
        status: "ready",
        type: "claude",
      },
    ];
    renderDialog({
      computersOverride: {
        items: [localComputer("computer-old", "Old Mac", "online"), target],
      },
      field: "computer",
      onSave,
    });
    await waitFor(() =>
      expect(setting("Computer")).toHaveTextContent("Old Mac"),
    );
    await choose("Computer", "New Mac", "Online");
    expect(setting("Runtime")).toHaveTextContent("Choose a runtime");
    expect(
      screen.getByText("Codex isn't ready on New Mac. Choose another Runtime."),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "Move Agent" })).toBeDisabled();
    await choose("Runtime", "Claude Code", "Ready");
    expect(setting("Model")).toHaveTextContent("Claude default");
    fireEvent.click(screen.getByRole("button", { name: "Move Agent" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: {
        model: "claude-default",
        placement: {
          computer_id: "computer-new",
          runtime_type: "claude",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    });
  });

  it("offers offline computers and disables upgrade-required ones as move targets", async () => {
    renderDialog({
      computersOverride: {
        items: [
          localComputer("computer-old", "Old Mac", "online"),
          localComputer("computer-offline", "Offline Mac", "offline"),
          localComputer("computer-legacy", "Legacy Mac", "online", {
            upgrade_required: true,
          }),
        ],
      },
      field: "computer",
      onSave: vi.fn(),
    });
    await waitFor(() =>
      expect(setting("Computer")).toHaveTextContent("Old Mac"),
    );
    const list = await openSetting("Computer");
    const offline = within(list).getByRole("option", {
      name: optionName("Offline Mac", "Offline"),
    });
    expect(offline).toBeEnabled();
    const legacy = within(list).getByRole("option", {
      name: optionName("Legacy Mac", "Online · Upgrade required"),
    });
    expect(legacy).toBeDisabled();
    const current = within(list).getByRole("option", {
      name: optionName("Old Mac", "Online"),
    });
    expect(current).toBeEnabled();
    expect(current).toHaveAttribute("aria-selected", "true");
  });

  it("cannot move to a computer without a writable workspace", async () => {
    const onSave = vi.fn();
    renderDialog({
      computersOverride: {
        items: [
          localComputer("computer-old", "Old Mac", "online"),
          localComputer("computer-new", "New Mac", "online", {
            workspace_grants: [
              { grant_id: "grant-read", label: "Read only", mode: "read-only" },
            ],
          }),
        ],
      },
      field: "computer",
      onSave,
    });
    await waitFor(() =>
      expect(setting("Computer")).toHaveTextContent("Old Mac"),
    );
    await choose("Computer", "New Mac", "Online");
    expect(
      screen.getByText(
        "This computer has no writable workspace. Choose another computer.",
      ),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "Move Agent" })).toBeDisabled();
    expect(onSave).not.toHaveBeenCalled();
  });

  it("links Pi runtime settings to Local models when ready with models", async () => {
    const onClose = vi.fn();
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/qwen3-coder-30b",
            label: "Qwen3 Coder 30B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    renderDialog({
      computersOverride: { items: [computer] },
      onClose,
      onSave: vi.fn(),
    });
    await choose("Runtime", "Pi", "Ready");

    const link = await screen.findByRole("link", { name: "Settings › Models" });
    expect(link).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/models?computer=computer-old",
    );
    expect(link.closest("p")).toHaveTextContent(
      "Manage downloaded models in Settings › Models.",
    );
    fireEvent.click(link);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it.each(["ready-empty", "not-installed"] as const)(
    "guides Pi setup in Local models when %s",
    async (mode) => {
      const onClose = vi.fn();
      const computer = localComputer("computer-old", "Old Mac", "online");
      computer.runtimes = [
        ...computer.runtimes,
        mode === "ready-empty"
          ? {
              models: [],
              status: "ready",
              type: "pi",
            }
          : {
              message: "Install Pi on this computer.",
              models: [],
              status: "not_installed",
              type: "pi",
            },
      ];
      renderDialog({
        computersOverride: { items: [computer] },
        onClose,
        onSave: vi.fn(),
      });
      await choose(
        "Runtime",
        "Pi",
        mode === "ready-empty" ? "Ready" : "Not installed",
      );

      if (mode === "ready-empty") {
        expect(
          await screen.findByText("No models are available for this runtime."),
        ).toBeVisible();
      }
      const link = await screen.findByRole("link", {
        name: "Settings › Models",
      });
      expect(link).toHaveAttribute(
        "href",
        "/t/tenant-northstar/settings/models?computer=computer-old",
      );
      expect(link.closest("p")).toHaveTextContent(
        "Download and load a local model in Settings › Models to run Agents with Pi on this computer.",
      );
      fireEvent.click(link);
      expect(onClose).toHaveBeenCalledTimes(1);
    },
  );

  it("resolves an unloaded local model name in the unavailable Model option", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      { models: [], status: "ready", type: "pi" },
    ];
    const registration = localCodexAgent();
    registration.runtime = {
      model: "localmodels-library/qwen3-coder-30b",
      placement: {
        computer_id: "computer-old",
        runtime_type: "pi",
        type: "local",
        workspace_grant_id: "grant-workspace",
      },
    };
    const api = {
      GET: vi.fn().mockResolvedValue({
        data: {
          available: true,
          computer: {
            computer_id: "computer-old",
            display_name: "Old Mac",
            status: "online",
          },
          models: [
            {
              model: {
                id: "qwen3-coder-30b:Q4_K_M",
                name: "Qwen3 Coder 30B",
                pi_model: "localmodels-library/qwen3-coder-30b",
                state: "idle",
              },
              used_by: [],
            },
          ],
          pools: [],
          viewer_is_owner: true,
        },
        response: new Response(null, { status: 200 }),
      }),
    };
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(
        "Qwen3 Coder 30B · Unavailable",
      ),
    );
  });

  it("resolves a legacy localmodels-library Agent model against a direct-Pi local model snapshot", async () => {
    const computer = localComputer("computer-old", "Old Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      { models: [], status: "ready", type: "pi" },
    ];
    const registration = localCodexAgent();
    registration.runtime = {
      model:
        "localmodels-library/localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B",
      placement: {
        computer_id: "computer-old",
        runtime_type: "pi",
        type: "local",
        workspace_grant_id: "grant-workspace",
      },
    };
    const api = {
      GET: vi.fn().mockResolvedValue({
        data: {
          available: true,
          computer: {
            computer_id: "computer-old",
            display_name: "Old Mac",
            status: "online",
          },
          models: [
            {
              model: {
                id: "qwen3-coder-30b:Q4_K_M",
                name: "Qwen3 Coder 30B",
                pi_model: "localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B",
                state: "idle",
              },
              used_by: [],
            },
          ],
          pools: [],
          viewer_is_owner: true,
        },
        response: new Response(null, { status: 200 }),
      }),
    };
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(
        "Qwen3 Coder 30B · Unavailable",
      ),
    );
  });

  it("explains an incompatible Codex runtime with version, diagnostic detail, and update command", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online", {
      platform: "darwin",
      runtimes: [
        {
          error_code: "RUNTIME_INCOMPATIBLE",
          message: "codex version 0.150.1 is below minimum 0.166.0",
          models: [],
          status: "incompatible",
          type: "codex",
          version: "codex-cli 0.150.1",
        },
      ],
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    expect(await screen.findByText("Codex update required")).toBeVisible();
    expect(
      screen.getByText("codex version 0.150.1 is below minimum 0.166.0"),
    ).toBeVisible();
    expect(screen.getByText("npm install -g @openai/codex")).toBeVisible();
    expect(
      screen.getByText(
        "If you installed Codex from Homebrew or its macOS app, update it there instead.",
      ),
    ).toBeVisible();
    expect(
      screen.queryByText("Studio Mac needs an update to run Codex."),
    ).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeDisabled();
  });

  it("distinguishes a Computer daemon upgrade requirement from a Runtime update", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online", {
      upgrade_required: true,
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    const link = await screen.findByRole("link", {
      name: "Settings › Computers",
    });
    expect(link).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/computers",
    );
    expect(link.closest("div")).toHaveTextContent(
      "Studio Mac needs a Linger update.",
    );
    expect(
      screen.queryByText(
        "Install and sign in to this runtime on the computer, then wait for it to become ready.",
      ),
    ).not.toBeInTheDocument();
  });

  it("guides Pi to Settings › Models when local models are available and none is downloaded", async () => {
    const onClose = vi.fn();
    const computer = localComputer("computer-old", "Studio Mac", "online", {
      platform: "darwin",
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message:
          "Configure a Pi API key or open pi and enter /login as the Computer user",
        models: [],
        status: "authentication_required",
        type: "pi",
        version: "1.5.2",
      },
    ];
    const api = mockLocalModelsApi({
      available: true,
      models: [
        {
          model: {
            availability: { downloadable: true },
            id: "qwen3-coder-30b:Q4_K_M",
            name: "Qwen3 Coder 30B",
            pi_model: "localmodels-library/qwen3-coder-30b",
            state: "absent",
          },
          used_by: [],
        },
      ],
    });
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onClose,
      onSave: vi.fn(),
    });

    await choose("Runtime", "Pi", "Model needed");

    expect(await screen.findByText("Pi needs a model")).toBeVisible();
    const links = screen.getAllByRole("link", { name: "Settings › Models" });
    expect(links).toHaveLength(1);
    expect(links[0]!.closest("p")).toHaveTextContent(
      "No local model on Studio Mac yet.",
    );
    expect(links[0]).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/models?computer=computer-old",
    );
    expect(
      screen.getByText("Using the standalone Pi CLI instead?"),
    ).toBeVisible();
    expect(
      screen.queryByText(
        "Download and load a local model in Settings › Models to run Agents with Pi on this computer.",
      ),
    ).not.toBeInTheDocument();
    fireEvent.click(links[0]!);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows download progress instead of Pi sign-in while a local model is downloading", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online", {
      platform: "darwin",
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message: "sign in",
        models: [],
        status: "authentication_required",
        type: "pi",
      },
    ];
    const api = mockLocalModelsApi({
      available: true,
      models: [
        {
          model: {
            download: {
              bytes_per_second: 50_000_000,
              done_bytes: 420,
              step: "download",
              total_bytes: 1_000,
            },
            id: "qwen3-coder-30b:Q4_K_M",
            name: "Qwen3 Coder 30B",
            pi_model: "localmodels-library/qwen3-coder-30b",
            state: "downloading",
          },
          used_by: [],
        },
      ],
    });
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    await choose("Runtime", "Pi", "Downloading model");

    expect(await screen.findByText("Downloading local model")).toBeVisible();
    expect(
      screen.getByRole("link", { name: "Settings › Models" }).closest("p"),
    ).toHaveTextContent("Qwen3 Coder 30B is downloading on Studio Mac (42%).");
    expect(screen.queryByText("Pi sign-in required")).not.toBeInTheDocument();
  });

  it("shows stopped download guidance when a local model download failed", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message: "sign in",
        models: [],
        status: "authentication_required",
        type: "pi",
      },
    ];
    const api = mockLocalModelsApi({
      available: true,
      models: [
        {
          model: {
            error: { code: "NETWORK_UNAVAILABLE" },
            id: "qwen3-coder-30b:Q4_K_M",
            name: "Qwen3 Coder 30B",
            pi_model: "localmodels-library/qwen3-coder-30b",
            state: "failed",
          },
          used_by: [],
        },
      ],
    });
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    await choose("Runtime", "Pi", "Model needed");

    expect(
      await screen.findByText("Local model download stopped"),
    ).toBeVisible();
  });

  it("shows Pi CLI sign-in without a local models footnote when local models are unavailable", async () => {
    const computer = localComputer("computer-old", "Linux Server", "online", {
      platform: "linux",
    });
    computer.runtimes = [
      ...computer.runtimes,
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message: "sign in",
        models: [],
        status: "authentication_required",
        type: "pi",
      },
    ];
    const api = mockLocalModelsApi({
      available: false,
      models: [],
      reason: { code: "TOOL_NOT_INSTALLED" },
    });
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    await choose("Runtime", "Pi", "Sign-in required");

    expect(await screen.findByText("Pi sign-in required")).toBeVisible();
    expect(screen.getByText("Or enter /login in Pi.")).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Settings › Models" }),
    ).not.toBeInTheDocument();
  });

  it("shows checking and check-failed states clearly instead of install fallback", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online", {
      runtimes: [
        {
          models: [],
          status: "unknown",
          type: "codex",
        },
        {
          error_code: "RUNTIME_DIAGNOSTIC_FAILED",
          message: "Claude authentication status probe failed",
          models: [],
          status: "error",
          type: "claude",
        },
      ],
    });
    renderDialog({
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
    });

    expect(await screen.findByText("Checking Codex")).toBeVisible();
    expect(
      screen.queryByText(
        "Install and sign in to this runtime on the computer, then wait for it to become ready.",
      ),
    ).not.toBeInTheDocument();

    await choose("Runtime", "Claude Code", "Could not check");

    expect(await screen.findByText("Couldn't check Claude Code")).toBeVisible();
    expect(
      screen.getByText("Claude authentication status probe failed"),
    ).toBeVisible();
  });

  it("marks direct-Pi local models with readiness badges without marking BYOK models", async () => {
    const api = mockLocalModelsApi({
      models: [
        {
          model: {
            availability: { downloadable: true },
            context_tokens: 65536,
            description: "",
            download_bytes: 3_500_000_000,
            fit: "unified",
            id: "spark-x2.6-4b-q4km:Q4_K_M",
            memory_bytes: 7_200_000_000,
            name: "Spark-X2.6 4B (Q4_K_M)",
            pi_model:
              "localmodels-lib-spark-x2-6-4b-q4km-q4-k-m/Spark-X2.6-4B-Q4_K_M",
            pool: "unified",
            quant: "Q4_K_M",
            recommended: false,
            state: "idle",
            vision: false,
          },
          used_by: [],
        },
        {
          model: {
            availability: { downloadable: true },
            context_tokens: 131072,
            description: "",
            download_bytes: 18_000_000_000,
            fit: "unified",
            id: "qwen3-coder-30b:Q4_K_M",
            memory_bytes: 18_000_000_000,
            name: "Qwen3 Coder 30B",
            pi_model: "localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B",
            pool: "unified",
            quant: "Q4_K_M",
            recommended: true,
            state: "loaded",
            vision: false,
          },
          used_by: [],
        },
      ],
    });
    const computersOverride: TeamHubLocalComputerPage = {
      items: [
        localComputer("computer-old", "Old Mac", "online", {
          runtimes: [
            {
              models: [
                {
                  id: "localmodels-byok/deepseek/deepseek-v4.1-flash-1017",
                  label: "deepseek/deepseek-v4.1-flash-1017",
                },
                {
                  id: "localmodels-lib-spark-x2-6-4b-q4km-q4-k-m/Spark-X2.6-4B-Q4_K_M",
                  label: "Spark-X2.6 4B (Q4_K_M)",
                },
                {
                  id: "localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B",
                  label: "Qwen3 Coder 30B",
                },
              ],
              status: "ready",
              type: "pi",
            },
          ],
        }),
      ],
    };
    const piAgent: TeamHubTenantAgent = {
      ...localCodexAgent(),
      runtime: {
        ...localCodexAgent().runtime,
        model: "localmodels-byok/deepseek/deepseek-v4.1-flash-1017",
        placement: {
          ...localCodexAgent().runtime.placement!,
          runtime_type: "pi",
        },
      },
    };

    renderDialog({
      api,
      computersOverride,
      onSave: vi.fn(),
      registration: piAgent,
    });

    const list = await openSetting("Model");
    expect(
      await within(list).findByRole("option", {
        name: optionName("Spark-X2.6 4B (Q4_K_M)", "Standby"),
      }),
    ).toBeVisible();
    expect(
      within(list).getByRole("option", {
        name: optionName("Qwen3 Coder 30B", "Loaded"),
      }),
    ).toBeVisible();
    expect(
      within(list).getByRole("option", {
        name: optionName("deepseek/deepseek-v4.1-flash-1017"),
      }),
    ).toBeVisible();

    fireEvent.click(
      within(list).getByRole("option", {
        name: optionName("Spark-X2.6 4B (Q4_K_M)", "Standby"),
      }),
    );
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    expect(setting("Model")).toHaveTextContent(
      /Spark-X2\.6 4B \(Q4_K_M\).*Standby/u,
    );
  });

  it("keeps legacy local and BYOK Pi sentinels editable on the current Computer and preserves source on move", async () => {
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    const byokModel = {
      id: "localmodels-byok/gpt-5.4",
      label: "GPT-5.4",
      is_default: true,
    };
    const localModel = {
      id: "localmodels-lib-qwen3-4b/Qwen3-4B",
      label: "Qwen3 4B",
      is_default: false,
    };
    const piComputer = (id: string, name: string) =>
      localComputer(id, name, "online", {
        runtimes: [
          {
            models: [byokModel, localModel],
            status: "ready",
            type: "pi",
          },
        ],
      });
    const legacyLocalPiAgent: TeamHubTenantAgent = {
      ...localCodexAgent(),
      runtime: {
        model: "localmodels/localmodels-agent",
        placement: {
          computer_id: "computer-old",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-workspace",
        },
      },
    };
    renderDialog({
      api: mockLocalModelsApi({}),
      computersOverride: {
        items: [
          piComputer("computer-old", "Old Mac"),
          piComputer("computer-new", "New Mac"),
        ],
      },
      field: "computer",
      onSave,
      registration: legacyLocalPiAgent,
    });
    await waitFor(() => expect(setting("Model")).toHaveTextContent("Qwen3 4B"));
    expect(screen.getByRole("button", { name: "Save Runtime" })).toBeEnabled();

    await choose("Computer", "New Mac", "Online");
    expect(setting("Model")).toHaveTextContent("Qwen3 4B");
    fireEvent.click(screen.getByRole("button", { name: "Move Agent" }));
    expect(onSave).toHaveBeenCalledWith({
      runtime: expect.objectContaining({
        model: localModel.id,
        placement: expect.objectContaining({
          computer_id: "computer-new",
          runtime_type: "pi",
        }),
      }),
    });
  });

  it("matches legacy localmodels-library/ Agents against direct-Pi snapshots in readiness and Make room", async () => {
    const directLoaded = "localmodels-lib-loaded-20b/Loaded-20B";
    const directStandby = "localmodels-lib-spark-4b/Spark-4B";
    const legacyStandby = `localmodels-library/${directStandby}`;
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          { id: directLoaded, label: "Loaded 20B" },
          { id: directStandby, label: "Spark 4B" },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent(legacyStandby);
    const api = mockLocalModelsApi({
      models: [
        localModelRow(
          {
            id: "loaded-20b:Q4_K_M",
            memory_bytes: 20 * 1024 ** 3,
            name: "Loaded 20B",
            pi_model: directLoaded,
            pool: "gpu:0",
            state: "loaded",
          },
          [
            {
              agent_id: registration.agent_management_id,
              name: registration.actor.display_name,
            },
            { agent_id: "agent-other", name: "Other Helper" },
          ],
        ),
        localModelRow({
          id: "spark-4b:Q8_0",
          memory_bytes: 12 * 1024 ** 3,
          name: "Spark 4B",
          pi_model: directStandby,
          pool: "gpu:0",
          state: "idle",
        }),
      ],
      pools: [
        {
          gpu_index: 0,
          holders: [
            {
              bytes: 20 * 1024 ** 3,
              id: "loaded-20b:Q4_K_M",
              kind: "model",
              name: "Loaded 20B",
            },
          ],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 20 * 1024 ** 3,
        },
      ],
    });

    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Spark 4B.*Standby/u),
    );
    expect(
      screen.getByRole("button", { name: "Unload & switch" }),
    ).toBeEnabled();
    // Because the legacy Agent's model normalizes to the same direct-Pi
    // selector as Spark 4B (not switching away), its own name stays listed if
    // it appeared on the unloaded model alongside Other Helper.
    expect(
      screen.getByText(
        "Local Pi, Other Helper will move to standby and load on next message once memory is free.",
      ),
    ).toBeVisible();
  });

  it("sorts Pi local models by readiness, shows status badges, and exposes unloaded Spark reasoning efforts", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            allowed_reasoning_effort: ["none", "low", "medium", "high"],
            default_reasoning_effort: "medium",
            id: "localmodels-library/failed-model",
            label: "Failed 7B",
          },
          {
            allowed_reasoning_effort: ["none", "low", "high"],
            default_reasoning_effort: "high",
            id: "localmodels-library/spark-x2.6-4b",
            label: "Spark X2.6 4B",
          },
          {
            allowed_reasoning_effort: ["none", "low", "medium", "high"],
            default_reasoning_effort: "medium",
            id: "localmodels-library/loading-model",
            label: "Loading 14B",
          },
          {
            allowed_reasoning_effort: ["none", "low", "medium", "high"],
            default_reasoning_effort: "medium",
            id: "localmodels-library/loaded-model",
            label: "Loaded 4B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-model");
    const api = mockLocalModelsApi({
      models: [
        localModelRow({
          error: { code: "ENGINE_START_FAILED" },
          id: "failed-7b:Q4_K_M",
          memory_bytes: 5 * 1024 ** 3,
          name: "Failed 7B",
          pi_model: "localmodels-library/failed-model",
          pool: "gpu:0",
          state: "failed",
        }),
        localModelRow({
          id: "spark-x2.6-4b:Q8_0",
          memory_bytes: 4 * 1024 ** 3,
          name: "Spark X2.6 4B",
          pi_model: "localmodels-library/spark-x2.6-4b",
          pool: "gpu:0",
          state: "idle",
        }),
        localModelRow({
          id: "loading-14b:Q4_K_M",
          memory_bytes: 8 * 1024 ** 3,
          name: "Loading 14B",
          pi_model: "localmodels-library/loading-model",
          pool: "gpu:0",
          state: "loading",
        }),
        localModelRow({
          id: "loaded-4b:Q4_K_M",
          memory_bytes: 4 * 1024 ** 3,
          name: "Loaded 4B",
          pi_model: "localmodels-library/loaded-model",
          pool: "gpu:0",
          state: "loaded",
        }),
      ],
      pools: [
        {
          gpu_index: 0,
          holders: [
            {
              bytes: 4 * 1024 ** 3,
              id: "loaded-4b:Q4_K_M",
              kind: "model",
              name: "Loaded 4B",
            },
          ],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 4 * 1024 ** 3,
        },
      ],
    });
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 4B.*Loaded/),
    );
    const list = await openSetting("Model");
    expect(
      within(list)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual([
      "Loaded 4BLoaded",
      "Loading 14BLoading",
      "Spark X2.6 4BStandby",
      "Failed 7BCouldn't load",
    ]);

    fireEvent.click(
      within(list).getByRole("option", {
        name: optionName("Spark X2.6 4B", "Standby"),
      }),
    );
    await waitFor(() => expect(setting("Reasoning")).toHaveTextContent("High"));
    const efforts = await openSetting("Reasoning");
    expect(
      within(efforts)
        .getAllByRole("option")
        .map((option) => option.textContent),
    ).toEqual(["None", "Low", "High"]);
    fireEvent.click(within(efforts).getByRole("option", { name: "Low" }));

    const primary = screen.getByRole("button", { name: "Load & switch" });
    expect(primary).toBeEnabled();
    fireEvent.click(primary);

    await waitFor(() =>
      expect(api.POST).toHaveBeenCalledWith(
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions",
        {
          body: { action: "load" },
          params: {
            path: {
              computerId: "computer-old",
              modelId: "spark-x2.6-4b:Q8_0",
              tenantId: "tenant-northstar",
            },
          },
        },
      ),
    );
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledWith({
        runtime: {
          model: "localmodels-library/spark-x2.6-4b",
          placement: registration.runtime.placement,
          reasoning_effort: "low",
        },
      }),
    );
  });

  it("saves loaded and loading Pi models directly without triggering a duplicate load", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/loaded-model",
            label: "Loaded 4B",
          },
          {
            id: "localmodels-library/loading-model",
            label: "Loading 14B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-model");
    const api = mockLocalModelsApi({
      models: [
        localModelRow({
          id: "loaded-4b:Q4_K_M",
          name: "Loaded 4B",
          pi_model: "localmodels-library/loaded-model",
          pool: "gpu:0",
          state: "loaded",
        }),
        localModelRow({
          id: "loading-14b:Q4_K_M",
          name: "Loading 14B",
          pi_model: "localmodels-library/loading-model",
          pool: "gpu:0",
          state: "loading",
        }),
      ],
    });
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 4B.*Loaded/),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(api.POST).not.toHaveBeenCalled();
    expect(onSave).toHaveBeenCalledTimes(1);

    await choose("Model", "Loading 14B", "Loading");
    expect(
      screen.getByText(
        "Loading 14B is loading on Studio Mac. Saving reuses the in-flight load.",
      ),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    expect(api.POST).not.toHaveBeenCalled();
    expect(onSave).toHaveBeenLastCalledWith({
      runtime: {
        model: "localmodels-library/loading-model",
        placement: registration.runtime.placement,
      },
    });
  });

  it("keeps the dialog open with an error and does not mutate Agent config when load is refused", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/loaded-model",
            label: "Loaded 4B",
          },
          {
            id: "localmodels-library/standby-model",
            label: "Standby 8B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-model");
    const api = mockLocalModelsApi(
      {
        models: [
          localModelRow({
            id: "loaded-4b:Q4_K_M",
            memory_bytes: 4 * 1024 ** 3,
            name: "Loaded 4B",
            pi_model: "localmodels-library/loaded-model",
            pool: "gpu:0",
            state: "loaded",
          }),
          localModelRow({
            id: "standby-8b:Q4_K_M",
            memory_bytes: 8 * 1024 ** 3,
            name: "Standby 8B",
            pi_model: "localmodels-library/standby-model",
            pool: "gpu:0",
            state: "idle",
          }),
        ],
        pools: [
          {
            gpu_index: 0,
            holders: [
              {
                bytes: 4 * 1024 ** 3,
                id: "loaded-4b:Q4_K_M",
                kind: "model",
                name: "Loaded 4B",
              },
            ],
            id: "gpu:0",
            kind: "gpu",
            total_bytes: 24 * 1024 ** 3,
            used_bytes: 4 * 1024 ** 3,
          },
        ],
      },
      {
        POST: vi.fn().mockRejectedValue(
          new TeamHubError({
            code: "LOCAL_MODEL_NO_ROOM",
            details: [
              { field: "need_bytes", reason: String(8 * 1024 ** 3) },
              { field: "free_bytes", reason: String(5 * 1024 ** 3) },
              { field: "shortfall_bytes", reason: String(3 * 1024 ** 3) },
            ],
            message: "Not enough free memory",
            status: 409,
          }),
        ),
      },
    );
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 4B.*Loaded/),
    );
    await choose("Model", "Standby 8B", "Standby");
    fireEvent.click(screen.getByRole("button", { name: "Load & switch" }));

    expect(
      await screen.findByText(
        "Needs 3 GB more free memory (5 GB free, 8 GB minimum required).",
      ),
    ).toBeVisible();
    expect(onSave).not.toHaveBeenCalled();
    expect(
      screen.getByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
  });

  it("offers inline Make room unload-and-switch with affected-Agent warnings when VRAM is tight", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/loaded-20b",
            label: "Loaded 20B",
          },
          {
            allowed_reasoning_effort: ["none", "low", "high"],
            default_reasoning_effort: "high",
            id: "localmodels-library/spark-x2.6-4b",
            label: "Spark X2.6 4B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-20b");
    const api = mockLocalModelsApi({
      models: [
        localModelRow(
          {
            id: "loaded-20b:Q4_K_M",
            memory_bytes: 20 * 1024 ** 3,
            name: "Loaded 20B",
            pi_model: "localmodels-library/loaded-20b",
            pool: "gpu:0",
            state: "loaded",
          },
          [
            { agent_id: "agent-other", name: "Code reviewer" },
            { agent_id: registration.agent_management_id, name: "Local Pi" },
          ],
        ),
        localModelRow({
          id: "spark-x2.6-4b:Q8_0",
          memory_bytes: 12 * 1024 ** 3,
          name: "Spark X2.6 4B",
          pi_model: "localmodels-library/spark-x2.6-4b",
          pool: "gpu:0",
          state: "idle",
        }),
      ],
      pools: [
        {
          gpu_index: 0,
          holders: [
            {
              bytes: 20 * 1024 ** 3,
              id: "loaded-20b:Q4_K_M",
              kind: "model",
              name: "Loaded 20B",
            },
          ],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 20 * 1024 ** 3,
        },
      ],
    });
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 20B.*Loaded/),
    );
    await choose("Model", "Spark X2.6 4B", "Standby");

    expect(
      screen.getByText("Spark X2.6 4B needs 12 GB on GPU 0; 4 GB is free."),
    ).toBeVisible();
    expect(
      screen.getByText(
        "Code reviewer will move to standby and load on next message once memory is free.",
      ),
    ).toBeVisible();
    const unloadSwitch = screen.getByRole("button", {
      name: "Unload & switch",
    });
    expect(unloadSwitch).toBeEnabled();

    // Unchecking the preselected model blocks switching until enough room is selected.
    const checkbox = screen.getByRole("checkbox", { name: /Loaded 20B/ });
    expect(checkbox).toBeChecked();
    fireEvent.click(checkbox);
    expect(unloadSwitch).toBeDisabled();
    fireEvent.click(checkbox);
    expect(unloadSwitch).toBeEnabled();

    fireEvent.click(unloadSwitch);

    await waitFor(() =>
      expect(api.POST).toHaveBeenCalledWith(
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions",
        {
          body: {
            action: "load",
            unload_first: ["loaded-20b:Q4_K_M"],
          },
          params: {
            path: {
              computerId: "computer-old",
              modelId: "spark-x2.6-4b:Q8_0",
              tenantId: "tenant-northstar",
            },
          },
        },
      ),
    );
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledWith({
        runtime: {
          model: "localmodels-library/spark-x2.6-4b",
          placement: registration.runtime.placement,
          reasoning_effort: "high",
        },
      }),
    );
  });

  it("blocks blind switch and offers Recheck memory + Models link when non-managed memory prevents loading", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/loaded-4b",
            label: "Loaded 4B",
          },
          {
            id: "localmodels-library/large-20b",
            label: "Large 20B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-4b");
    const api = mockLocalModelsApi({
      models: [
        localModelRow({
          id: "loaded-4b:Q4_K_M",
          memory_bytes: 4 * 1024 ** 3,
          name: "Loaded 4B",
          pi_model: "localmodels-library/loaded-4b",
          pool: "gpu:0",
          state: "loaded",
        }),
        localModelRow({
          id: "large-20b:Q4_K_M",
          memory_bytes: 20 * 1024 ** 3,
          name: "Large 20B",
          pi_model: "localmodels-library/large-20b",
          pool: "gpu:0",
          state: "idle",
        }),
      ],
      pools: [
        {
          external_holders: [{ bytes: 12 * 1024 ** 3, name: "Blender" }],
          gpu_index: 0,
          holders: [
            {
              bytes: 4 * 1024 ** 3,
              id: "loaded-4b:Q4_K_M",
              kind: "model",
              name: "Loaded 4B",
            },
          ],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 16 * 1024 ** 3,
        },
      ],
    });
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 4B.*Loaded/),
    );
    await choose("Model", "Large 20B", "Standby");

    expect(screen.getByText("Other apps")).toBeVisible();
    expect(
      screen.getByText(
        "Other apps are using 12 GB. Close other apps that use GPU 0, then click Recheck memory.",
      ),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Unload & switch" }),
    ).toBeDisabled();

    const recheck = screen.getByRole("button", { name: "Recheck memory" });
    fireEvent.click(recheck);
    await waitFor(() =>
      expect(api.POST).toHaveBeenCalledWith(
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
        {
          params: {
            path: {
              computerId: "computer-old",
              tenantId: "tenant-northstar",
            },
          },
        },
      ),
    );
    expect(onSave).not.toHaveBeenCalled();
  });

  it.each([
    {
      computerStatus: "offline" as const,
      expectedNotice:
        "Studio Mac is offline. Standby 8B will stay on standby until it reconnects.",
      name: "offline computer",
      viewerIsOwner: true,
    },
    {
      computerStatus: "online" as const,
      expectedNotice:
        "Standby 8B isn't loaded on Studio Mac yet. Only the person who connected Studio Mac can load or unload its models.",
      name: "non-owner viewer",
      viewerIsOwner: false,
    },
  ])(
    "degrades gracefully to read-only status without local-model actions for $name",
    async ({ computerStatus, expectedNotice, viewerIsOwner }) => {
      const computer = localComputer(
        "computer-old",
        "Studio Mac",
        computerStatus,
      );
      computer.runtimes = [
        ...computer.runtimes,
        {
          models: [
            {
              id: "localmodels-library/loaded-20b",
              label: "Loaded 20B",
            },
            {
              id: "localmodels-library/standby-8b",
              label: "Standby 8B",
            },
          ],
          status: "ready",
          type: "pi",
        },
      ];
      const registration = localPiAgent("localmodels-library/loaded-20b");
      const api = mockLocalModelsApi({
        computer: {
          computer_id: "computer-old",
          display_name: "Studio Mac",
          status: computerStatus,
        },
        models: [
          localModelRow({
            id: "loaded-20b:Q4_K_M",
            memory_bytes: 20 * 1024 ** 3,
            name: "Loaded 20B",
            pi_model: "localmodels-library/loaded-20b",
            pool: "gpu:0",
            state: "loaded",
          }),
          localModelRow({
            id: "standby-8b:Q4_K_M",
            memory_bytes: 12 * 1024 ** 3,
            name: "Standby 8B",
            pi_model: "localmodels-library/standby-8b",
            pool: "gpu:0",
            state: "idle",
          }),
        ],
        pools: [
          {
            gpu_index: 0,
            holders: [
              {
                bytes: 20 * 1024 ** 3,
                id: "loaded-20b:Q4_K_M",
                kind: "model",
                name: "Loaded 20B",
              },
            ],
            id: "gpu:0",
            kind: "gpu",
            total_bytes: 24 * 1024 ** 3,
            used_bytes: 20 * 1024 ** 3,
          },
        ],
        viewer_is_owner: viewerIsOwner,
      });
      const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
      renderDialog({
        api,
        computersOverride: { items: [computer] },
        onSave,
        registration,
      });

      if (computerStatus === "online") {
        await waitFor(() =>
          expect(setting("Model")).toHaveTextContent(/Loaded 20B.*Loaded/),
        );
        await choose("Model", "Standby 8B", "Standby");
      } else {
        await waitFor(() => expect(api.GET).toHaveBeenCalled());
        await waitFor(() =>
          expect(setting("Model")).toHaveTextContent("Loaded 20B"),
        );
        expect(setting("Model")).not.toHaveTextContent("Loaded 20B Loaded");
        await choose("Model", "Standby 8B");
      }

      expect(screen.getByText(expectedNotice)).toBeVisible();
      expect(screen.queryByRole("checkbox")).toBeNull();
      expect(
        screen.queryByRole("button", { name: "Recheck memory" }),
      ).toBeNull();
      const save = screen.getByRole("button", { name: "Save Runtime" });
      expect(save).toBeEnabled();
      fireEvent.click(save);
      expect(api.POST).not.toHaveBeenCalled();
      expect(onSave).toHaveBeenCalledWith({
        runtime: {
          model: "localmodels-library/standby-8b",
          placement: registration.runtime.placement,
        },
      });
    },
  );

  it("shows offline notice instead of a loading spinner and omits stale option badges when offline mid-load", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "offline");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/loaded-20b",
            label: "Loaded 20B",
          },
          {
            id: "localmodels-library/loading-8b",
            label: "Loading 8B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/loaded-20b");
    const api = mockLocalModelsApi({
      computer: {
        computer_id: "computer-old",
        display_name: "Studio Mac",
        status: "offline",
      },
      models: [
        localModelRow({
          id: "loaded-20b:Q4_K_M",
          memory_bytes: 20 * 1024 ** 3,
          name: "Loaded 20B",
          pi_model: "localmodels-library/loaded-20b",
          pool: "gpu:0",
          state: "loaded",
        }),
        localModelRow({
          id: "loading-8b:Q4_K_M",
          memory_bytes: 8 * 1024 ** 3,
          name: "Loading 8B",
          pi_model: "localmodels-library/loading-8b",
          pool: "gpu:0",
          state: "loading",
        }),
      ],
      pools: [
        {
          gpu_index: 0,
          holders: [],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 20 * 1024 ** 3,
        },
      ],
    });
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave: vi.fn(),
      registration,
    });

    await waitFor(() => expect(api.GET).toHaveBeenCalled());
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent("Loaded 20B"),
    );
    expect(setting("Model")).not.toHaveTextContent(/Loaded\s*$/);
    await choose("Model", "Loading 8B");

    expect(
      screen.getByText(
        "Studio Mac is offline. Loading 8B will stay on standby until it reconnects.",
      ),
    ).toBeVisible();
    expect(
      screen.queryByText(/Saving reuses the in-flight load/),
    ).not.toBeInTheDocument();
  });

  it("offers Load Anyway in inline Make room when elastic admission allows force-loading", async () => {
    const computer = localComputer("computer-old", "Studio Mac", "online");
    computer.runtimes = [
      ...computer.runtimes,
      {
        models: [
          {
            id: "localmodels-library/elastic-8b",
            label: "Elastic 8B",
          },
          {
            id: "localmodels-library/tight-14b",
            label: "Tight 14B",
          },
        ],
        status: "ready",
        type: "pi",
      },
    ];
    const registration = localPiAgent("localmodels-library/elastic-8b");
    const api = mockLocalModelsApi({
      computer: {
        computer_id: "computer-old",
        display_name: "Studio Mac",
        host: { gpus: [], ram_total_bytes: 16 * 1024 ** 3 },
        status: "online",
      },
      models: [
        localModelRow({
          fit: "unified",
          id: "elastic-8b:Q4_K_M",
          memory_bytes: 4 * 1024 ** 3,
          minimum_memory_bytes: 4 * 1024 ** 3,
          name: "Elastic 8B",
          pi_model: "localmodels-library/elastic-8b",
          pool: "unified",
          state: "loaded",
        }),
        localModelRow({
          fit: "unified",
          id: "tight-14b:Q4_K_M",
          memory_bytes: 12 * 1024 ** 3,
          minimum_memory_bytes: 10 * 1024 ** 3,
          name: "Tight 14B",
          pi_model: "localmodels-library/tight-14b",
          pool: "unified",
          state: "idle",
        }),
      ],
      pools: [
        {
          holders: [
            {
              bytes: 4 * 1024 ** 3,
              id: "elastic-8b:Q4_K_M",
              kind: "model",
              name: "Elastic 8B",
            },
          ],
          id: "unified",
          kind: "unified",
          total_bytes: 16 * 1024 ** 3,
          used_bytes: 13 * 1024 ** 3,
        },
      ],
    });
    const onSave = vi.fn<(input: AgentRuntimeUpdateInput) => void>();
    renderDialog({
      api,
      computersOverride: { items: [computer] },
      onSave,
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Elastic 8B.*Loaded/),
    );
    await choose("Model", "Tight 14B", "Standby");

    expect(
      screen.getByText(
        "Forcing a load overrides the memory safety guard and may cause heavy system swap or slowdown.",
      ),
    ).toBeVisible();
    const loadAnyway = screen.getByRole("button", { name: "Load Anyway" });
    expect(loadAnyway).toBeEnabled();
    fireEvent.click(loadAnyway);

    await waitFor(() =>
      expect(api.POST).toHaveBeenCalledWith(
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions",
        {
          body: {
            action: "load",
            force: true,
          },
          params: {
            path: {
              computerId: "computer-old",
              modelId: "tight-14b:Q4_K_M",
              tenantId: "tenant-northstar",
            },
          },
        },
      ),
    );
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledWith({
        runtime: {
          model: "localmodels-library/tight-14b",
          placement: registration.runtime.placement,
        },
      }),
    );
  });

  it("scopes recheck and local-action errors to computer and model, and hides the Pi panel on non-Pi runtimes", async () => {
    const piModels = [
      { id: "localmodels-library/loaded-20b", label: "Loaded 20B" },
      { id: "localmodels-library/standby-12b", label: "Standby 12B" },
    ];
    const oldComputer = localComputer("computer-old", "Studio Mac", "online");
    oldComputer.runtimes = [
      ...oldComputer.runtimes,
      { models: piModels, status: "ready", type: "pi" },
    ];
    const newComputer = localComputer("computer-new", "Office Mac", "online");
    newComputer.runtimes = [
      ...newComputer.runtimes,
      { models: piModels, status: "ready", type: "pi" },
    ];
    const registration = localPiAgent("localmodels-library/loaded-20b");
    const tightView = (computerId: string, displayName: string) => ({
      available: true,
      computer: {
        computer_id: computerId,
        display_name: displayName,
        status: "online",
      },
      models: [
        localModelRow({
          id: "loaded-20b:Q4_K_M",
          memory_bytes: 20 * 1024 ** 3,
          name: "Loaded 20B",
          pi_model: "localmodels-library/loaded-20b",
          pool: "gpu:0",
          state: "loaded",
        }),
        localModelRow({
          id: "standby-12b:Q4_K_M",
          memory_bytes: 12 * 1024 ** 3,
          name: "Standby 12B",
          pi_model: "localmodels-library/standby-12b",
          pool: "gpu:0",
          state: "idle",
        }),
      ],
      pools: [
        {
          gpu_index: 0,
          holders: [
            {
              bytes: 20 * 1024 ** 3,
              id: "loaded-20b:Q4_K_M",
              kind: "model",
              name: "Loaded 20B",
            },
          ],
          id: "gpu:0",
          kind: "gpu",
          total_bytes: 24 * 1024 ** 3,
          used_bytes: 20 * 1024 ** 3,
        },
      ],
      viewer_is_owner: true,
    });
    const api = {
      GET: vi.fn(
        (
          _path: string,
          init?: { params?: { path?: { computerId?: string } } },
        ) => {
          const id = init?.params?.path?.computerId ?? "computer-old";
          return Promise.resolve({
            data: tightView(
              id,
              id === "computer-new" ? "Office Mac" : "Studio Mac",
            ),
            response: new Response(null, { status: 200 }),
          });
        },
      ),
      POST: vi.fn((path: string) => {
        if (path.endsWith("/local-models")) {
          return Promise.reject(new Error("Memory probe timed out"));
        }
        return Promise.reject(new Error("Load refused on Studio Mac"));
      }),
    };
    renderDialog({
      api,
      computersOverride: { items: [oldComputer, newComputer] },
      field: "computer",
      onSave: vi.fn(),
      registration,
    });

    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 20B.*Loaded/),
    );
    await choose("Model", "Standby 12B", "Standby");
    fireEvent.click(screen.getByRole("button", { name: "Recheck memory" }));
    expect(await screen.findByText("Memory probe timed out")).toBeVisible();

    // Switching to a non-Pi runtime hides the Pi status panel and its recheck error.
    await choose("Runtime", "Codex", "Ready");
    expect(screen.queryByText("Memory probe timed out")).toBeNull();

    // Switching back to Pi does not resurrect the stale recheck error.
    await choose("Runtime", "Pi", "Ready");
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 20B.*Loaded/),
    );
    await choose("Model", "Standby 12B", "Standby");
    expect(screen.queryByText("Memory probe timed out")).toBeNull();

    // A local-action error and custom unload selection on computer-old do not leak to computer-new with the same model ID.
    const checkbox = screen.getByRole("checkbox", { name: /Loaded 20B/ });
    expect(checkbox).toBeChecked();
    fireEvent.click(checkbox);
    expect(checkbox).not.toBeChecked();
    fireEvent.click(checkbox);
    fireEvent.click(screen.getByRole("button", { name: "Unload & switch" }));
    expect(await screen.findByText("Load refused on Studio Mac")).toBeVisible();
    fireEvent.click(checkbox);
    expect(checkbox).not.toBeChecked();

    await choose("Computer", "Office Mac", "Online");
    await choose("Runtime", "Pi", "Ready");
    await waitFor(() =>
      expect(setting("Model")).toHaveTextContent(/Loaded 20B.*Loaded/),
    );
    await choose("Model", "Standby 12B", "Standby");
    expect(screen.queryByText("Load refused on Studio Mac")).toBeNull();
    expect(screen.getByRole("checkbox", { name: /Loaded 20B/ })).toBeChecked();
  });
});

const settingNames = {
  Computer: "Agent computer",
  Model: "Agent model",
  Reasoning: "Agent reasoning effort",
  Runtime: "Agent runtime",
} as const;

type Setting = keyof typeof settingNames;

/** A setting's Select trigger. */
function setting(label: Setting) {
  return screen.getByRole("combobox", { name: settingNames[label] });
}

/** Opens a setting's Select once the dialog has loaded and returns its
 * floating list. */
async function openSetting(label: Setting) {
  await waitFor(() => expect(setting(label)).toBeEnabled());
  fireEvent.click(setting(label));
  return screen.findByRole("listbox");
}

/** A choice's name: its label, followed by its status when it has one. */
function optionName(name: string, status?: string) {
  const escape = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(
    `^${escape(name)}${status ? `\\s*${escape(status)}` : ""}$`,
  );
}

/** Picks a choice and checks its list closes. A Computer or Runtime status
 * is checked before choosing; a Pi status settles once the Computer's local
 * models load. */
async function choose(label: Setting, name: string, status?: string) {
  const list = await openSetting(label);
  fireEvent.click(
    await within(list).findByRole("option", { name: optionName(name, status) }),
  );
  await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
}

function mockLocalModelsApi(
  overrides: Record<string, unknown>,
  handlers?: { POST?: ReturnType<typeof vi.fn> },
) {
  return {
    GET: vi.fn().mockResolvedValue({
      data: {
        available: true,
        computer: {
          computer_id: "computer-old",
          display_name: "Studio Mac",
          status: "online",
        },
        models: [],
        pools: [],
        viewer_is_owner: true,
        ...overrides,
      },
      response: new Response(null, { status: 200 }),
    }),
    POST:
      handlers?.POST ??
      vi.fn().mockResolvedValue({
        data: { outcome: "accepted" },
        response: new Response(null, { status: 202 }),
      }),
  };
}

function localModelRow(
  overrides: Record<string, unknown>,
  usedBy: { agent_id: string; name: string }[] = [],
) {
  return {
    model: {
      availability: { downloadable: true },
      context_tokens: 32768,
      description: "Test local model.",
      download_bytes: 4 * 1024 ** 3,
      fit: "gpu",
      id: "model-1:Q4_K_M",
      memory_bytes: 4 * 1024 ** 3,
      name: "Model 1",
      pool: "gpu:0",
      quant: "Q4_K_M",
      recommended: false,
      state: "idle",
      vision: false,
      ...overrides,
    },
    used_by: usedBy,
  };
}

function localPiAgent(model: string): TeamHubTenantAgent {
  const base = localCodexAgent();
  return {
    ...base,
    actor: {
      ...base.actor,
      display_name: "Local Pi",
    },
    runtime: {
      model,
      placement: {
        computer_id: "computer-old",
        runtime_type: "pi",
        type: "local",
        workspace_grant_id: "grant-workspace",
      },
    },
  };
}

function renderDialog({
  api,
  field = "runtime",
  onClose = vi.fn(),
  onSave,
  registration = localCodexAgent(),
  computersOverride,
  computersPending = false,
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  }),
}: {
  api?: { GET: ReturnType<typeof vi.fn>; POST?: ReturnType<typeof vi.fn> };
  queryClient?: QueryClient;
  field?: AgentRuntimeField;
  onClose?: () => void;
  onSave: (input: AgentRuntimeUpdateInput) => void;
  registration?: TeamHubTenantAgent;
  computersOverride?: TeamHubLocalComputerPage;
  /** Leaves the computers request unanswered, as while it is in flight. */
  computersPending?: boolean;
}) {
  const computers: TeamHubLocalComputerPage = computersOverride ?? {
    items: [
      localComputer("computer-old", "Old Mac", "online"),
      localComputer("computer-new", "New Mac", "online"),
    ],
  };
  const client = {
    ...(api ? { api: api as never } : {}),
    listTenantLocalComputers: computersPending
      ? vi.fn(() => new Promise<TeamHubLocalComputerPage>(() => {}))
      : vi.fn().mockResolvedValue(computers),
  };

  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditAgentRuntimeDialog
          field={field}
          client={client}
          isPending={false}
          onClose={onClose}
          onSave={onSave}
          registration={registration}
          tenantId="tenant-northstar"
        />
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

function localComputer(
  computerId: string,
  displayName: string,
  status: "online" | "offline",
  overrides: Partial<LocalComputer> = {},
): LocalComputer {
  return {
    active_operations: 0,
    computer_id: computerId,
    display_name: displayName,
    runtimes: [
      {
        error_code: "RUNTIME_AUTHENTICATION_REQUIRED",
        message: "Claude authentication is required",
        models: [{ id: "claude-default", label: "Claude default" }],
        status: "authentication_required",
        type: "claude",
      },
      {
        models: [
          { id: "codex-default", label: "Codex default" },
          {
            id: "codex-fast",
            label: "Codex fast",
            allowed_reasoning_effort: ["low", "high"],
          },
        ],
        status: "ready" as const,
        type: "codex" as const,
      },
    ],
    status,
    upgrade_required: false,
    workspace_grants: [
      {
        grant_id: "grant-workspace",
        label: "Workspace",
        mode: "workspace-write",
      },
    ],
    ...overrides,
  };
}

function localCodexAgent(): TeamHubTenantAgent {
  const timestamp = "2026-09-01T15:40:00Z";
  return {
    actor: {
      created_at: timestamp,
      display_name: "Local Codex",
      handle: "@local_codex",
      id: "actor-local-codex",
      kind: "agent",
      tenant_id: "tenant-northstar",
    },
    agent_management_id: "agent-local-codex",
    agent_type: "general",
    configuration_revision: 1,
    created_at: timestamp,
    created_by: {
      display_name: "Jenny Bin",
      id: "actor-jenny",
      kind: "human",
      tenant_id: "tenant-northstar",
    },
    description: "",
    instructions: "Work locally.",
    runtime: {
      model: "codex-default",
      placement: {
        computer_id: "computer-old",
        runtime_type: "codex",
        type: "local",
        workspace_grant_id: "grant-workspace",
      },
    },
    skill_bindings: [],
    updated_at: timestamp,
    visibility_scope: "sponsor",
  };
}
