import { setLanguage } from "@/i18n/language";
import { act, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { ChannelViewOnlyBanner } from "./room-chat-composer-section";

vi.mock("../channel-icon", () => ({ ChannelBrandIcon: () => null }));

describe("ChannelViewOnlyBanner", () => {
  it("explains that the iMessage channel Room is view-only", () => {
    render(<ChannelViewOnlyBanner channel="imessage" roomName="iMessage" />);

    const banner = screen.getByTestId("channel-view-only-banner");
    expect(banner).toHaveTextContent("View only");
    expect(banner).toHaveTextContent(
      "Messages are synced from iMessage. Continue this conversation in iMessage.",
    );
  });
});

it("localizes a registered channel name and keeps other plugin labels", async () => {
  try {
    await act(() => setLanguage("zh-CN"));
    const { rerender } = render(
      <ChannelViewOnlyBanner channel="wechat" roomName="WeChat" />,
    );
    expect(screen.getByTestId("channel-view-only-banner")).toHaveTextContent(
      "\u5fae\u4fe1",
    );
    rerender(
      <ChannelViewOnlyBanner channel="plugin.demo.chat" roomName="Demo" />,
    );
    expect(screen.getByTestId("channel-view-only-banner")).toHaveTextContent(
      "Demo",
    );
  } finally {
    await act(() => setLanguage("en"));
  }
});
