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
  TeamHubLocalComputerPlugin,
  TeamHubLocalComputerPage,
} from "@/features/teamhub/teamhub-types";

import { PluginSetupDialog } from "./local-plugin-setup-dialog";

type LocalComputer = TeamHubLocalComputerPage["items"][number];

const dshHarness: TeamHubLocalComputerPlugin = {
  id: "dsh",
  capabilities: ["runtime"],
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
  plugins: TeamHubLocalComputerPlugin[] = [dshHarness],
): LocalComputer {
  return {
    active_operations: 0,
    local_plugins: plugins,
    computer_id: "mac-studio",
    daemon_version: "0.80.0",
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

describe("PluginSetupDialog", () => {
  it("shows a CLI's local sign-in command only when needed", () => {
    const props = {
      computer: sampleComputer(),
      onSave: vi.fn(),
      onClose: vi.fn(),
    };
    const plugin: TeamHubLocalComputerPlugin = {
      id: "example",
      name: "Example",
      source: "local",
      enabled: true,
      installed: true,
      status: "authentication_required",
      install_hint: "example login",
      capabilities: ["connector"],
      allowed_env: [],
      configured_env_keys: [],
      models: [],
    };
    const view = render(<PluginSetupDialog {...props} plugin={plugin} />);
    expect(screen.getByText("example login")).toBeInTheDocument();
    expect(screen.queryByText("Subscription ↗")).toBeNull();
    expect(screen.queryByRole("list")).toBeNull();
    expect(screen.queryByText(/relay credentials/)).toBeNull();
    view.rerender(
      <PluginSetupDialog {...props} plugin={{ ...plugin, status: "ready" }} />,
    );
    expect(screen.queryByText("example login")).toBeNull();
  });

  it("keeps the plan action outside the progress steps and separate from key acquisition", () => {
    const props = {
      computer: sampleComputer(),
      onSave: vi.fn(),
      onClose: vi.fn(),
    };
    const plugin = {
      ...dshHarness,
      subscription_url: "https://runtime.test/plan",
    };
    const view = render(<PluginSetupDialog {...props} plugin={plugin} />);
    const steps = screen.getAllByRole("listitem");
    expect(steps).toHaveLength(3);
    expect(steps[0]).toHaveTextContent("Install");
    expect(steps[1]).toHaveTextContent("Sign in");
    const subscription = screen.getByRole("link", { name: "Subscription ↗" });
    expect(subscription.closest(".ui-field")).toContainElement(
      screen.getByLabelText("DeepSeek API key"),
    );
    expect(subscription.parentElement).toContainElement(
      screen.getByRole("link", { name: "Get a key ↗" }),
    );
    expect(subscription).toHaveAttribute("target", "_blank");
    expect(screen.getByRole("list").querySelector("a,button")).toBeNull();
    expect(steps[1]).not.toContainElement(
      screen.getByRole("link", { name: "Get a key ↗" }),
    );
    expect(steps[2]).toHaveTextContent("Ready");
    expect(screen.queryByText(plugin.description!)).toBeNull();
    expect(
      screen.getByRole("link", { name: "Subscription ↗" }),
    ).toHaveAttribute("href", plugin.subscription_url);
    expect(screen.getByRole("link", { name: "Get a key ↗" })).toBeVisible();
    view.rerender(
      <PluginSetupDialog
        {...props}
        plugin={{ ...plugin, docs_url: undefined, allowed_env: [] }}
      />,
    );
    expect(
      screen.getByRole("link", { name: "Subscription ↗" }),
    ).toHaveAttribute("rel", "noopener noreferrer");
    expect(screen.queryByRole("link", { name: "Get a key ↗" })).toBeNull();
  });

  it("keeps all three runtime steps after sign-in with or without a subscription URL", () => {
    const plugin: TeamHubLocalComputerPlugin = {
      id: "sample-runtime",
      name: "Sample",
      source: "local",
      capabilities: ["runtime"],
      enabled: true,
      installed: true,
      status: "ready",
      allowed_env: [],
      configured_env_keys: [],
      models: [],
    };
    const props = {
      computer: sampleComputer([plugin]),
      onSave: vi.fn(),
      onClose: vi.fn(),
    };
    const view = render(<PluginSetupDialog {...props} plugin={plugin} />);
    const steps = screen.getByRole("list");
    expect(screen.getAllByRole("listitem")).toHaveLength(3);
    expect(steps).toHaveTextContent("Ready");
    expect(screen.getByRole("dialog")).toHaveAttribute("data-size", "lg");
    expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
    expect(screen.queryByText("Subscription ↗")).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
    view.rerender(
      <PluginSetupDialog
        {...props}
        plugin={{ ...plugin, subscription_url: "https://sample.test/plans" }}
      />,
    );
    expect(screen.getByRole("list")).toBe(steps);
    expect(
      screen.getByRole("link", { name: "Subscription ↗" }),
    ).toHaveAttribute("href", "https://sample.test/plans");
    expect(props.onSave).not.toHaveBeenCalled();
  });

  it("signs in with the browser instead of a key and follows its progress", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      enabled: false,
      status: "disabled",
      fingerprint: "reviewed",
      sign_in: "available",
      subscription_url: "https://runtime.test/plan",
    };
    const props = {
      computer: sampleComputer(),
      onClose: vi.fn(),
      onSave: vi.fn().mockResolvedValue({ plugin }),
    };
    const view = render(<PluginSetupDialog {...props} plugin={plugin} />);
    expect(screen.getByText("Or use an API key")).toBeVisible();
    expect(screen.getAllByText("Subscription ↗")).toHaveLength(1);
    fireEvent.click(screen.getByText("Advanced options"));
    fireEvent.change(screen.getByLabelText("Custom API base URL"), {
      target: { value: "https://proxy.test" },
    });
    fireEvent.change(screen.getByLabelText("DeepSeek API key"), {
      target: { value: "typed-key" },
    });
    const button = screen.getByRole("button", { name: "Sign in with browser" });
    fireEvent.click(button);
    await waitFor(() => expect(button).toBeEnabled());
    // The account replaces the key, but the other settings still apply.
    expect(props.onSave).toHaveBeenCalledExactlyOnceWith({
      enabled: true,
      env: { DEEPSEEK_BASE_URL: "https://proxy.test" },
      fingerprint: "reviewed",
      sign_in: true,
    });
    expect(props.onClose).not.toHaveBeenCalled();

    const show = (next: Partial<TeamHubLocalComputerPlugin>) =>
      view.rerender(
        <PluginSetupDialog {...props} plugin={{ ...plugin, ...next }} />,
      );
    show({ sign_in: "pending" });
    // Clicking again must not restart a CLI that is slow to open its page.
    expect(
      screen.getByRole("button", { name: "Waiting for sign-in…" }),
    ).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent(
      "DeepSeek Harness can take up to a minute",
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel sign-in" }));
    await waitFor(() =>
      expect(props.onSave).toHaveBeenLastCalledWith({
        fingerprint: "reviewed",
        sign_in: false,
      }),
    );
    show({ sign_in: "failed" });
    expect(screen.getByRole("status")).toHaveTextContent("Try again");
    show({ sign_in: "signed_in", enabled: true, status: "ready" });
    expect(screen.getByRole("status")).toHaveTextContent(
      "Signed in on Mac Studio.",
    );
    expect(screen.getByRole("dialog")).toHaveAccessibleName(
      "Configure DeepSeek Harness",
    );
  });

  it("installs a plugin's packages in setup before asking for an account", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      enabled: false,
      installed: false,
      status: "disabled",
      fingerprint: "reviewed",
      sign_in: "available",
      install: { state: "available", packages: ["@studio/agent@1.2.3"] },
    };
    const props = {
      computer: sampleComputer(),
      onClose: vi.fn(),
      onSave: vi.fn().mockResolvedValue({ plugin }),
    };
    const view = render(<PluginSetupDialog {...props} plugin={plugin} />);
    const show = (next: Partial<TeamHubLocalComputerPlugin>) =>
      view.rerender(
        <PluginSetupDialog {...props} plugin={{ ...plugin, ...next }} />,
      );
    const packages = plugin.install!.packages;
    expect(screen.getByRole("dialog")).toHaveAccessibleName(
      "Set up DeepSeek Harness",
    );
    expect(screen.getByRole("status")).toHaveTextContent(
      "downloads @studio/agent@1.2.3 from npm and installs it on Mac Studio",
    );
    // Nothing else can be done yet, and no command is left to the owner.
    expect(screen.queryByText(dshHarness.install_hint!)).toBeNull();
    expect(screen.queryByLabelText("DeepSeek API key")).toBeNull();
    expect(screen.queryByRole("button", { name: /Sign in|Save/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Install" }));
    await waitFor(() =>
      expect(props.onSave).toHaveBeenCalledExactlyOnceWith({
        fingerprint: "reviewed",
        install: true,
      }),
    );

    show({ install: { state: "installing", packages } });
    expect(screen.getByText("Installing…")).toBeVisible();
    expect(screen.queryByRole("progressbar")).toBeNull();
    // A second click where Install was must not reach Cancel.
    expect(screen.queryByRole("button", { name: "Install" })).toBeNull();
    expect(
      screen.getByRole("button", { name: "Cancel install" }).closest("form"),
    ).toBeNull();
    show({
      install: {
        state: "installing",
        packages,
        progress: { completed: 3 * 1024 * 1024 },
      },
    });
    expect(screen.getByText("3 MB")).toBeVisible();
    // A bar with a made-up width would shrink once the total is known.
    const bar = screen.getByRole("progressbar");
    expect(bar).not.toHaveAttribute("aria-valuenow");
    expect(bar.firstElementChild).not.toHaveAttribute("style");
    show({
      install: {
        state: "installing",
        packages,
        progress: { completed: 25, total: 100 },
      },
    });
    expect(screen.getByRole("progressbar")).toHaveAttribute(
      "aria-valuenow",
      "25",
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel install" }));
    await waitFor(() =>
      expect(props.onSave).toHaveBeenLastCalledWith({
        fingerprint: "reviewed",
        install: false,
      }),
    );

    show({ install: { state: "failed", packages, message: "no network" } });
    expect(screen.getByRole("status")).toHaveTextContent("Try again");
    expect(screen.getByText("no network")).toBeVisible();
    expect(screen.getByRole("button", { name: "Install" })).toBeEnabled();

    // The finished install changes the fingerprint without another review.
    show({ install: { state: "installing", packages } });
    show({ install: undefined, installed: true, fingerprint: "installed" });
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", { name: "Sign in with browser" }),
    );
    await waitFor(() =>
      expect(props.onSave).toHaveBeenLastCalledWith({
        enabled: true,
        fingerprint: "installed",
        sign_in: true,
      }),
    );
    // Any other change still needs one.
    show({ install: undefined, installed: true, fingerprint: "replaced" });
    expect(screen.getByRole("alert")).toHaveTextContent("changed");
  });

  it("does not install while local execution is off", () => {
    render(
      <PluginSetupDialog
        computer={{ ...sampleComputer(), allow_unverified_plugins: false }}
        onClose={vi.fn()}
        onSave={vi.fn()}
        plugin={{
          ...dshHarness,
          capabilities: ["connector"],
          source: "local",
          installed: false,
          install: { state: "available", packages: ["tools@1.0.0"] },
        }}
      />,
    );
    expect(screen.getByRole("button", { name: "Install" })).toBeDisabled();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Allow unverified local plugins",
    );
  });

  it("installs an official plugin while local execution is off", () => {
    render(
      <PluginSetupDialog
        computer={{ ...sampleComputer(), allow_unverified_plugins: false }}
        onClose={vi.fn()}
        onSave={vi.fn()}
        plugin={{
          ...dshHarness,
          source: "local",
          allow_unverified: true,
          enabled: false,
          installed: false,
          install: { state: "available", packages: ["tools@1.0.0"] },
        }}
      />,
    );
    expect(screen.getByRole("button", { name: "Install" })).toBeEnabled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps the settings that work without the missing program", async () => {
    const onSave = vi.fn().mockResolvedValue({ plugin: dshHarness });
    render(
      <PluginSetupDialog
        computer={{ ...sampleComputer(), allow_unverified_plugins: false }}
        onClose={vi.fn()}
        onSave={onSave}
        plugin={{
          ...dshHarness,
          capabilities: ["connector"],
          source: "local",
          enabled: false,
          installed: false,
          status: "disabled",
          fingerprint: "reviewed",
          connectors: [
            {
              id: "docs",
              name: "Docs",
              transport: "http",
              status: "disabled",
              tool_count: 0,
            },
          ],
          install: { state: "available", packages: ["tools@1.0.0"] },
        }}
      />,
    );
    // Local execution limits the program, not the HTTP connector.
    expect(screen.getByRole("button", { name: "Install" })).toBeDisabled();
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Allow unverified local plugins",
    );
    expect(
      screen.getByRole("button", { name: "Advanced options" }),
    ).toBeVisible();
    fireEvent.change(screen.getByLabelText("DeepSeek API key"), {
      target: { value: "typed" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save & enable" }));
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledExactlyOnceWith({
        enabled: true,
        env: { DEEPSEEK_API_KEY: "typed" },
        fingerprint: "reviewed",
      }),
    );
  });

  it("offers only the sign-in methods a runtime declares", () => {
    const props = {
      computer: sampleComputer(),
      onClose: vi.fn(),
      onSave: vi.fn(),
    };
    const view = render(<PluginSetupDialog {...props} plugin={dshHarness} />);
    expect(screen.getByLabelText("DeepSeek API key")).toBeVisible();
    expect(
      screen.queryByRole("button", { name: "Sign in with browser" }),
    ).toBeNull();
    expect(screen.queryByText("Subscription ↗")).toBeNull();
    const account = {
      ...dshHarness,
      allowed_env: [],
      sign_in: "available" as const,
    };
    view.rerender(<PluginSetupDialog {...props} plugin={account} />);
    expect(
      screen.getByRole("button", { name: "Sign in with browser" }),
    ).toBeEnabled();
    expect(screen.queryByText("Or use an API key")).toBeNull();
    // The program has to exist before it can sign in.
    view.rerender(
      <PluginSetupDialog
        {...props}
        plugin={{ ...account, installed: false }}
      />,
    );
    expect(
      screen.queryByRole("button", { name: "Sign in with browser" }),
    ).toBeNull();
  });

  it("enables an installed runtime with a saved key only on explicit save", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      enabled: false,
      status: "not_installed",
      configured_env_keys: ["DEEPSEEK_API_KEY"],
      fingerprint: "reviewed",
    };
    const onSave = vi.fn().mockResolvedValue({
      plugin: { ...plugin, status: "ready", enabled: true },
    });
    const onClose = vi.fn();
    render(
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={onSave}
        onClose={onClose}
      />,
    );
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.getByLabelText("DeepSeek API key")).toHaveValue("");
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Save & enable" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(onSave).toHaveBeenCalledWith({
      enabled: true,
      fingerprint: "reviewed",
    });
  });

  it("sends data-only env keys and advanced options for the Computer owner", async () => {
    const secret = "sk-deepseek-secret-token";
    const onConfigurePlugin = vi.fn(async () => ({
      computer_id: "mac-studio",
      viewer_is_owner: true,
      online: true,
      plugin: {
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
      <PluginSetupDialog
        computer={sampleComputer()}
        plugin={dshHarness}
        onSave={onConfigurePlugin}
        onClose={vi.fn()}
      />,
    );
    expect(
      screen.getByRole("heading", { name: "Sign in to DeepSeek Harness" }),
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

    fireEvent.click(screen.getByRole("button", { name: "Save & enable" }));

    await waitFor(() => {
      expect(onConfigurePlugin).toHaveBeenCalledWith({
        enabled: true,
        env: {
          DEEPSEEK_API_KEY: secret,
          DEEPSEEK_BASE_URL: "https://proxy.example.com/v1",
        },
      });
    });
  });

  it("keeps local setup blocked without sending secrets when execution is off", () => {
    const save = vi.fn();
    const plugin = { ...dshHarness, source: "local" as const, enabled: false };
    render(
      <PluginSetupDialog
        computer={{
          ...sampleComputer([plugin]),
          allow_unverified_plugins: false,
        }}
        plugin={plugin}
        onClose={vi.fn()}
        onSave={save}
      />,
    );
    expect(screen.getByRole("alert")).toHaveTextContent(
      /Allow unverified local plugins/,
    );
    const button = screen.getByRole("button", { name: "Save & enable" });
    expect(button).toBeDisabled();
    fireEvent.submit(button.closest("form") ?? document.querySelector("form")!);
    expect(save).not.toHaveBeenCalled();
  });

  it("names a missing field and lets an owner revoke an expired grant", async () => {
    const save = vi
      .fn()
      .mockRejectedValueOnce(
        new TeamHubError({
          code: "LOCAL_PLUGIN_AUTH_FAILED",
          message: "auth failed",
          status: 502,
        }),
      )
      .mockResolvedValueOnce({ plugin: { ...dshHarness, enabled: false } });
    const close = vi.fn();
    render(
      <PluginSetupDialog
        computer={sampleComputer()}
        plugin={dshHarness}
        onSave={save}
        onClose={close}
      />,
    );
    expect(screen.queryByRole("switch")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save & enable" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "DeepSeek API key is required.",
    );
    expect(close).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Disable" }));
    await waitFor(() => expect(close).toHaveBeenCalledOnce());
    expect(save).toHaveBeenLastCalledWith({ enabled: false });
  });

  it("checks existing access without resending saved keys", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      status: "ready",
      configured_env_keys: ["DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"],
    };
    const onSave = vi.fn().mockResolvedValue({ plugin });
    const onClose = vi.fn();
    render(
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={onSave}
        onClose={onClose}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(onSave).toHaveBeenCalledWith({ enabled: true });
  });

  it("edits one saved field without exposing or resending other values", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      status: "ready",
      configured_env_keys: ["DEEPSEEK_API_KEY", "DEEPSEEK_BASE_URL"],
    };
    const onSave = vi.fn().mockResolvedValue({ plugin });
    const onClose = vi.fn();
    render(
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={onSave}
        onClose={onClose}
      />,
    );
    const field = screen.getByLabelText("DeepSeek API key");
    expect(field).toHaveValue("");
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAttribute(
      "placeholder",
      "Saved. Type to replace the saved value.",
    );
    fireEvent.change(field, { target: { value: "draft" } });
    expect(
      screen.queryByRole("button", { name: "Remove DeepSeek API key" }),
    ).toBeNull();
    fireEvent.change(field, { target: { value: "" } });
    expect(screen.getByRole("button", { name: "Check again" })).toBeEnabled();
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.change(field, { target: { value: "  replacement  " } });
    fireEvent.click(screen.getByRole("button", { name: "Save & check" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(onSave).toHaveBeenCalledWith({
      enabled: true,
      env: { DEEPSEEK_API_KEY: "replacement" },
    });
  });

  it("can remove just an optional setting without enabling a disabled plugin", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      enabled: false,
      fingerprint: "reviewed",
      configured_env_keys: ["DEEPSEEK_BASE_URL"],
    };
    const onSave = vi.fn().mockResolvedValue({ plugin });
    render(
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={onSave}
        onClose={vi.fn()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Advanced options" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Remove Custom API base URL" }),
    );
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledOnce());
    expect(onSave).toHaveBeenCalledWith({
      enabled: false,
      fingerprint: "reviewed",
      clear_env_keys: ["DEEPSEEK_BASE_URL"],
    });
  });

  it("keeps a channel's settings open after its token is removed and until one is saved", async () => {
    const saved: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      status: "ready",
      capabilities: ["channel"],
      allowed_env: [
        { key: "BOT_TOKEN", label: "Bot token", secret: true, required: true },
      ],
      configured_env_keys: ["BOT_TOKEN"],
      models: [],
      channels: [{ id: "chat", name: "Chat", status: "pairable" }],
    };
    const removed: TeamHubLocalComputerPlugin = {
      ...saved,
      status: "authentication_required",
      configured_env_keys: [],
      channels: [
        { id: "chat", name: "Chat", status: "authentication_required" },
      ],
    };
    const onSave = vi
      .fn()
      .mockResolvedValueOnce({ plugin: removed })
      .mockResolvedValueOnce({ plugin: removed })
      .mockResolvedValue({ plugin: saved });
    const onClose = vi.fn();
    const dialog = (plugin: TeamHubLocalComputerPlugin) => (
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={onSave}
        onClose={onClose}
      />
    );
    const { rerender } = render(dialog(saved));
    fireEvent.click(screen.getByRole("button", { name: "Remove Bot token" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledOnce());
    rerender(dialog(removed));
    const submit = await screen.findByRole("button", { name: "Save & enable" });
    await waitFor(() => expect(submit).toBeEnabled());
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Bot token is required.",
    );
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText("Bot token"), {
      target: { value: "new-token" },
    });
    fireEvent.click(submit);
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(onSave).toHaveBeenLastCalledWith({
      enabled: true,
      env: { BOT_TOKEN: "new-token" },
    });
  });

  it("closes after saving a connector that still needs a browser sign-in", async () => {
    const plugin: TeamHubLocalComputerPlugin = {
      ...dshHarness,
      capabilities: ["connector"],
      status: "authentication_required",
      allowed_env: [{ key: "REGION", label: "Region", secret: false }],
      models: [],
      connectors: [
        {
          id: "docs",
          name: "Docs",
          transport: "http",
          status: "authentication_required",
          authorization: "required",
          tool_count: 0,
        },
      ],
    };
    const onClose = vi.fn();
    render(
      <PluginSetupDialog
        computer={sampleComputer([plugin])}
        plugin={plugin}
        onSave={vi.fn().mockResolvedValue({ plugin })}
        onClose={onClose}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  });

  it("masks saved keys, supports clearing them, and reports rejected credentials", async () => {
    const configuredHarness: TeamHubLocalComputerPlugin = {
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

    const onConfigurePlugin = vi.fn(async () => {
      throw new TeamHubError({
        code: "LOCAL_PLUGIN_AUTH_FAILED",
        message: "auth failed",
        status: 502,
      });
    });

    render(
      <PluginSetupDialog
        computer={sampleComputer()}
        plugin={configuredHarness}
        onSave={onConfigurePlugin}
        onClose={vi.fn()}
      />,
    );
    expect(screen.getByLabelText("DeepSeek API key")).toHaveValue("");
    const steps = screen.getByRole("list");
    expect(screen.getAllByRole("listitem")).toHaveLength(3);
    expect(screen.queryByRole("button", { name: "Clear" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Save & check" })).toBeNull();
    expect(screen.queryByText("Subscription ↗")).toBeNull();
    const remove = () =>
      fireEvent.click(
        screen.getByRole("button", { name: "Remove DeepSeek API key" }),
      );
    remove();
    expect(
      screen.getByRole("dialog", { name: "Remove DeepSeek API key?" }),
    ).toBeVisible();
    expect(onConfigurePlugin).not.toHaveBeenCalled();
    expect(screen.getByRole("list")).toBe(steps);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(
      screen.queryByRole("button", { name: "Remove & disable" }),
    ).toBeNull();
    expect(onConfigurePlugin).not.toHaveBeenCalled();
    remove();
    expect(screen.queryByRole("switch")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Remove & disable" }));

    await waitFor(() => {
      expect(onConfigurePlugin).toHaveBeenCalledWith({
        enabled: false,
        clear_env_keys: ["DEEPSEEK_API_KEY"],
      });
    });
    expect(screen.getByRole("alert")).toHaveTextContent(
      "The plugin rejected these credentials.",
    );
  });
});
