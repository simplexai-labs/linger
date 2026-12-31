import { existsSync } from "node:fs";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { accountProfileQueryKey } from "@/features/settings/account-profile-queries";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { ActorAvatar } from "./actor-avatar";
import { ActorAvatarImageProvider } from "./actor-avatar-image";
import { defaultHumanAvatar, HUMAN_AVATAR_SOURCES } from "./human-avatar";

describe("ActorAvatar", () => {
  const pictureOf = (name: string) =>
    screen.getByRole("img", { name }).querySelector("img")?.getAttribute("src");

  it("draws a Human without a picture as a default figure on the shared tile", () => {
    render(<ActorAvatar kind="human" name="Jenny Bin" />);

    const avatar = screen.getByRole("img", { name: "Jenny Bin avatar" });
    expect(avatar).toHaveAttribute("title", "Jenny Bin");
    // Same tile as an Agent: a rounded square, never a circle.
    expect(avatar).toHaveClass("rounded-[20%]", "size-10");
    expect(avatar).toHaveTextContent("");
    expect(pictureOf("Jenny Bin avatar")).toMatch(
      /^\/human-avatars\/figure_\d{2}\.jpg$/,
    );
  });

  it("keeps one figure per Actor across names and sizes and spreads Actors over the set", () => {
    const { rerender } = render(
      <ActorAvatar actorId="actor-jenny" kind="human" name="Jenny Bin" />,
    );
    const first = pictureOf("Jenny Bin avatar");
    rerender(
      <ActorAvatar actorId="actor-jenny" kind="human" name="Jen" size="nav" />,
    );
    expect(pictureOf("Jen avatar")).toBe(first);
    expect(screen.getByRole("img", { name: "Jen avatar" })).toHaveClass(
      "size-8",
    );
    const pictures = new Set(
      Array.from({ length: 200 }, (_, index) =>
        defaultHumanAvatar(`actor-${index}`),
      ),
    );
    expect(pictures).toEqual(new Set(HUMAN_AVATAR_SOURCES));
    for (const source of HUMAN_AVATAR_SOURCES) {
      expect(existsSync(`public${source}`)).toBe(true);
    }
  });

  it("draws an Agent as its music character on a rounded square", () => {
    render(
      <ActorAvatar
        avatarKey="figure:beat_03:4167B0"
        kind="agent"
        name="Codex"
        size="nav"
      />,
    );

    const avatar = screen.getByRole("img", { name: "Codex avatar" });
    expect(avatar).toHaveAttribute("title", "Codex");
    expect(avatar).toHaveClass("size-8", "rounded-[20%]", "overflow-hidden");
    const tile = avatar.querySelector<HTMLElement>(".agent-avatar-tile")!;
    expect(tile.style.backgroundColor).toBe("rgb(65, 103, 176)");
    expect(tile.querySelector("img")?.getAttribute("src")).toContain(
      "beat_03.svg",
    );
    expect(avatar).not.toHaveTextContent("CO");
  });

  it("gives an Actor without a name an accessible fallback", () => {
    render(<ActorAvatar kind="agent" name="   " size="xs" />);

    const fallback = screen.getByRole("img", { name: "Unknown Actor avatar" });
    expect(fallback).toHaveAttribute("title", "Unknown Actor");
    expect(fallback).toHaveClass("size-7");
    expect(fallback.querySelector(".agent-avatar-tile img")).not.toBeNull();
  });

  it("shows the Settings profile picture wherever the Actor appears", async () => {
    const runtime = createTestTeamHubRuntime();

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const identity = runtime.seed.identity;
    const actor = identity.actors[0]!;
    queryClient.setQueryData(accountProfileQueryKey(actor.tenant_id), {
      avatar_image: "data:image/png;base64,AAAA",
      name: actor.display_name,
    });

    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <ActorAvatarImageProvider
            identity={identity}
            tenantId={actor.tenant_id}
          >
            <ActorAvatar
              actorId={actor.id}
              kind="human"
              name={actor.display_name}
              size="nav"
            />
          </ActorAvatarImageProvider>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    const avatar = await screen.findByRole("img", {
      name: `${actor.display_name} avatar`,
    });
    await waitFor(() =>
      expect(avatar).toHaveAttribute("src", "data:image/png;base64,AAAA"),
    );
    expect(avatar.tagName).toBe("IMG");
  });
});
