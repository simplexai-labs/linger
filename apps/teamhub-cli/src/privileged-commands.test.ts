import { describe, expect, it } from "vitest";
import { parseDomainCommand } from "./domain-commands.js";

describe("privileged request command", () => {
  it("normalizes single-command argv after -- with default cwd and requires_password=true", async () => {
    const parsed = await parseDomainCommand(
      [
        "privileged",
        "request",
        "--title",
        "Configure Wi-Fi DNS",
        "--purpose",
        "Set Cloudflare and Google DNS servers.",
        "--",
        "networksetup",
        "-setdnsservers",
        "Wi-Fi",
        "1.1.1.1",
        "8.8.8.8",
      ],
      { cwd: "/Users/alice" },
    );

    expect(parsed.route).toBe("commands");
    expect(parsed.body).toEqual({
      command: ["privileged", "request"],
      input: {
        title: "Configure Wi-Fi DNS",
        purpose: "Set Cloudflare and Google DNS servers.",
        argv: ["networksetup", "-setdnsservers", "Wi-Fi", "1.1.1.1", "8.8.8.8"],
        cwd: "/Users/alice",
        requires_password: true,
      },
    });
  });

  it("supports --no-password, --cwd, --ttl, --timeout, and --thread", async () => {
    const parsed = await parseDomainCommand(
      [
        "privileged",
        "request",
        "--title",
        "Restart nginx",
        "--purpose",
        "Apply renewed TLS certificate.",
        "--cwd",
        "/etc/nginx",
        "--ttl",
        "120",
        "--timeout",
        "45",
        "--no-password",
        "--thread",
        "thread_1",
        "--",
        "systemctl",
        "restart",
        "nginx",
      ],
      { cwd: "/tmp" },
    );

    expect(parsed.body.input).toEqual({
      title: "Restart nginx",
      purpose: "Apply renewed TLS certificate.",
      argv: ["systemctl", "restart", "nginx"],
      cwd: "/etc/nginx",
      requires_password: false,
      ttl_seconds: 120,
      exec_timeout_seconds: 45,
      thread_id: "thread_1",
    });
  });

  it("rejects missing -- separator, malformed argv, and invalid bounds while delegating executable policy to TeamHub", async () => {
    await expect(
      parseDomainCommand(
        [
          "privileged",
          "request",
          "--title",
          "Missing command",
          "--purpose",
          "Test missing separator",
        ],
        { cwd: "/tmp" },
      ),
    ).rejects.toThrow(/`--`/);

    await expect(
      parseDomainCommand(
        [
          "privileged",
          "request",
          "--title",
          "Whitespace executable",
          "--purpose",
          "Reject multi-token executable string",
          "--",
          "networksetup -listallnetworkservices",
        ],
        { cwd: "/tmp" },
      ),
    ).rejects.toThrow(/single non-empty token/i);

    // Executable policy enforcement lives authoritatively in TeamHub and local-daemon
    // so the CLI never carries a third drifting blocklist copy.
    const forwarded = await parseDomainCommand(
      [
        "privileged",
        "request",
        "--title",
        "Server policy check",
        "--purpose",
        "Forwarded to TeamHub policy validation",
        "--",
        "bash",
        "-c",
        "id",
      ],
      { cwd: "/tmp" },
    );
    expect(forwarded.body.input).toEqual(
      expect.objectContaining({ argv: ["bash", "-c", "id"] }),
    );

    await expect(
      parseDomainCommand(
        [
          "privileged",
          "request",
          "--title",
          "Bad TTL",
          "--purpose",
          "Too short",
          "--ttl",
          "30",
          "--",
          "brew",
          "list",
        ],
        { cwd: "/tmp" },
      ),
    ).rejects.toThrow(/--ttl/i);

    await expect(
      parseDomainCommand(
        [
          "privileged",
          "request",
          "--title",
          "Relative cwd",
          "--purpose",
          "Invalid cwd",
          "--cwd",
          "relative/dir",
          "--",
          "brew",
          "list",
        ],
        { cwd: "/tmp" },
      ),
    ).rejects.toThrow(/--cwd/i);
  });
});
