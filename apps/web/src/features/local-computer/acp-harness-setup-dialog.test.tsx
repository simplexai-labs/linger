import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import type {
  TeamHubLocalComputerAcpHarness,
  TeamHubLocalComputerPage,
} from "@/features/teamhub/teamhub-types";

import { ComputerDetail } from "./computer-detail";

type LocalComputer = TeamHubLocalComputerPage["items"][number];

const dshHarness: TeamHubLocalComputerAcpHarness = {
  id: "dsh",
  name: "DeepSeek Harness",
  description: "DeepSeek official ACP 1.0 coding agent CLI",
  source: "builtin",
  enabled: true,
  installed: true,
  status: "authentication_required",
  version: "0.2.2",
  install_hint: "npm install -g @deepseek-ai/dsh",
  docs_url: "https://platform.deepseek.com/api_keys",
  allowed_env: [
    {
      key: "DEEPSEEK_API_KEY",
      label: "DeepSeek API key",
      secret: true,
      required: true,
      placeholder: "sk-...",
    },
    {
      key: "DEEPSEEK_BASE_URL",
      label: "Custom API base URL",
      secret: false,
      required: false,
      placeholder: "https://api.deepseek.com",
    },
  ],
  configured_env_keys: [],
  models: [],
};

function sampleComputer(
  harnesses: TeamHubLocalComputerAcpHarness[] = [dshHarness],
): LocalComputer {
  return {
    active_operations: 0,
    acp_harnesses: harnesses,
    computer_id: "mac-studio",
    daemon_version: "0.78.0",
    display_name: "Mac Studio",
    platform: "darwin",
    runtimes: [{ models: [], status: "ready", type: "codex" }],
    status: "online",
    upgrade_required: false,
    workspace_grants: [],
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("AcpHarnessSetupDialog in ComputerDetail", () => {
  it("sends data-only env keys and advanced options for the Computer owner", async () => {
    const secret = "sk-deepseek-secret-token";
    const onConfigureAcpHarness = vi.fn(async () => ({
      computer_id: "mac-studio",
      viewer_is_owner: true,
      online: true,
      harness: {
        ...dshHarness,
        status: "ready" as const,
        configured_env_keys: ["DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"],
        models: [
          {
            id: "dsh/deepseek-flash",
            label: "DeepSeek Harness - DeepSeek Flash",
            is_default: true,
          },
        ],
      },
    }));

    render(
      <ComputerDetail
        agentAvailabilities={new Map()}
        agents={[]}
        computer={sampleComputer()}
        onConfigureAcpHarness={onConfigureAcpHarness}
        onOpenAgent={vi.fn()}
      />,
    );

    expect(screen.getByText("DeepSeek Harness")).toBeVisible();
    expect(screen.getByText("API key required")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(
      screen.getByRole("heading", { name: "Configure DeepSeek Harness" }),
    ).toBeVisible();
    expect(screen.getByRole("link", { name: "Get a key ↗" })).toHaveAttribute(
      "href",
      "https://platform.deepseek.com/api_keys",
    );

    const keyInput = screen.getByLabelText("DeepSeek API key");
    expect(keyInput).toHaveAttribute("type", "password");
    fireEvent.change(keyInput, { target: { value: `  ${secret}  ` } });

    fireEvent.click(screen.getByRole("button", { name: "Show value" }));
    expect(keyInput).toHaveAttribute("type", "text");

    fireEvent.click(screen.getByRole("button", { name: "Advanced options" }));
    fireEvent.change(screen.getByLabelText("Custom API base URL"), {
      target: { value: "https://proxy.example.com/v1" },
    });

    fireEvent.click(screen.getByRole("button", { name: "Save & check" }));

    await waitFor(() => {
      expect(onConfigureAcpHarness).toHaveBeenCalledWith("dsh", {
        enabled: true,
        env: {
          DEEPSEEK_API_KEY: secret,
          DEEPSEEK_BASE_URL: "https://proxy.example.com/v1",
        },
      });
    });
  });

  it("masks saved keys, supports clearing them, and blocks non-owners", async () => {
    const configuredHarness: TeamHubLocalComputerAcpHarness = {
      ...dshHarness,
      status: "ready",
      configured_env_keys: ["DEEPSEEK_API_KEY"],
      models: [
        {
          id: "dsh/deepseek-flash",
          label: "DeepSeek Harness - DeepSeek Flash",
          is_default: true,
        },
      ],
    };

    const { unmount } = render(
      <ComputerDetail
        agentAvailabilities={new Map()}
        agents={[]}
        computer={sampleComputer([configuredHarness])}
        onOpenAgent={vi.fn()}
        viewerIsOwner={false}
      />,
    );
    expect(screen.getAllByText("DeepSeek Harness").length).toBeGreaterThan(0);
    expect(
      screen.queryByRole("button", { name: "Configure DeepSeek Harness" }),
    ).not.toBeInTheDocument();
    unmount();

    const onConfigureAcpHarness = vi.fn(async () => {
      throw new TeamHubError({
        code: "ACP_HARNESS_AUTH_FAILED",
        message: "auth failed",
        status: 502,
      });
    });

    render(
      <ComputerDetail
        agentAvailabilities={new Map()}
        agents={[]}
        computer={sampleComputer([configuredHarness])}
        onConfigureAcpHarness={onConfigureAcpHarness}
        onOpenAgent={vi.fn()}
      />,
    );

    fireEvent.click(
      screen.getByRole("button", { name: "Configure DeepSeek Harness" }),
    );
    expect(screen.getByText("Saved")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    fireEvent.click(screen.getByRole("button", { name: "Save & check" }));

    await waitFor(() => {
      expect(onConfigureAcpHarness).toHaveBeenCalledWith("dsh", {
        enabled: true,
        clear_env_keys: ["DEEPSEEK_API_KEY"],
      });
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "The harness rejected these credentials.",
    );
  });
});
