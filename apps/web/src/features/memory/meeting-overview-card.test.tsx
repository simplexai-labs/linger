import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { MeetingTopic } from "./meeting-overview";
import {
  MeetingKeywords,
  MeetingNextSteps,
  MeetingOutcomes,
  MeetingOverviewCard,
} from "./meeting-overview-card";

const topics: MeetingTopic[] = [
  {
    title: "Target users",
    time: "00:00:33 – 00:03:51",
    intro: "Who the first release serves.",
    points: [
      { text: "**Founders**: early adopters.", children: [] },
      { text: "Sales teams.", children: ["Inbound first."] },
      { text: "Local services.", children: [] },
      { text: "Agencies.", children: [] },
      { text: "Creators.", children: [] },
    ],
  },
  {
    title: "Release plan",
    time: null,
    intro: null,
    points: [{ text: "Open source by October.", children: [] }],
  },
];

describe("MeetingOverviewCard", () => {
  it("shows the Meeting Summary heading and every topic completely, in order", () => {
    render(<MeetingOverviewCard topics={topics} />);
    const card = screen.getByRole("region", { name: "Meeting overview" });
    expect(
      within(card).getByRole("heading", { level: 2, name: "Meeting Summary" }),
    ).toBeVisible();
    const items = within(screen.getByRole("list", { name: "Topics" }))
      .getAllByRole("listitem")
      .filter((item) => item.parentElement?.getAttribute("aria-label"));
    expect(items.map((item) => item.textContent)).toEqual([
      "01Target users00:00:33 – 00:03:51Who the first release serves.Founders: early adopters.Sales teams.Inbound first.Local services.Agencies.Creators.",
      "02Release planOpen source by October.",
    ]);
    expect(within(items[0]!).getByText("Founders").tagName).toBe("STRONG");
    // Only the Meeting Summary content: no keywords, conclusions, or next steps.
    expect(screen.queryByRole("list", { name: "Keywords" })).toBeNull();
    expect(screen.queryByRole("group")).toBeNull();
    expect(card).not.toHaveTextContent(/more/u);
  });

  it("uses two columns when topic text is long", () => {
    const { rerender } = render(
      <MeetingOverviewCard topics={topics.slice(1)} />,
    );
    expect(screen.getByRole("list", { name: "Topics" })).toHaveClass(
      "@3xl:grid-cols-3",
    );
    rerender(
      <MeetingOverviewCard
        topics={[
          { title: "Long", time: null, intro: "x".repeat(200), points: [] },
        ]}
      />,
    );
    expect(screen.getByRole("list", { name: "Topics" })).not.toHaveClass(
      "@3xl:grid-cols-3",
    );
  });

  it("shows Keywords as tags", () => {
    render(
      <MeetingKeywords
        keywords={["dogfooding", "GitLab.com"]}
        title="Keywords"
      />,
    );
    expect(
      within(screen.getByRole("list", { name: "Keywords" }))
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["dogfooding", "GitLab.com"]);
  });

  it("leads each outcome with its kind as a tag", () => {
    render(
      <MeetingOutcomes
        outcomes={[
          {
            label: "Decision",
            text: "Ship the **web** app first.",
            children: [],
          },
          {
            label: "Action",
            text: "Prepare designs.",
            children: ["Owner: Lin"],
          },
          { label: null, text: "Noted context.", children: [] },
        ]}
        title="Decisions And Outcomes"
      />,
    );
    const section = screen.getByRole("region", {
      name: "Decisions And Outcomes",
    });
    const items = within(section)
      .getAllByRole("listitem")
      .filter((item) => item.parentElement?.parentElement === section);
    expect(items.map((item) => item.textContent)).toEqual([
      "DecisionShip the web app first.",
      "ActionPrepare designs.Owner: Lin",
      "Noted context.",
    ]);
    expect(section).not.toHaveTextContent("Decision:");
  });

  it("says None observed for an empty to-do list", () => {
    render(<MeetingOutcomes outcomes={[]} title="To-do list" />);
    expect(
      screen.getByRole("region", { name: "To-do list" }),
    ).toHaveTextContent("To-do listNone observed.");
  });

  it("renders v4.6.2 Next steps with bold action titles, optional parenthetical owner/deadline, and indented details", () => {
    render(
      <MeetingNextSteps
        steps={[
          {
            title: "Run latency benchmark",
            owner: "Alex",
            deadline: "Friday",
            details:
              "Cover macOS and Windows; depends on [QA clips](https://example.test/qa_(clips)) and [unsafe](javascript:alert(1))",
          },
          {
            title: "Confirm launch checklist",
            owner: null,
            deadline: "Monday",
            details: null,
          },
          {
            title: "Check MR-rate taxonomy",
            owner: null,
            deadline: null,
            details: null,
          },
        ]}
      />,
    );
    const section = screen.getByRole("region", { name: "Next steps" });
    expect(
      within(section).getByRole("heading", { level: 3, name: "Next steps" }),
    ).toBeVisible();
    expect(within(section).getByText("Run latency benchmark").tagName).toBe(
      "STRONG",
    );
    expect(section).toHaveTextContent(
      "Run latency benchmark (Alex, Friday)Cover macOS and Windows; depends on QA clips",
    );
    expect(
      within(section).getByRole("link", { name: "QA clips" }),
    ).toHaveAttribute("href", "https://example.test/qa_(clips)");
    const external = within(section).getByRole("link", { name: "QA clips" });
    expect(external).toHaveAttribute("target", "_blank");
    expect(external).toHaveAttribute("rel", "noopener noreferrer");
    expect(within(section).queryByRole("link", { name: "unsafe" })).toBeNull();
    expect(section).toHaveTextContent("Confirm launch checklist (Monday)");
    expect(section).toHaveTextContent("Check MR-rate taxonomy");
    expect(section).not.toHaveTextContent("Owner unassigned");
    expect(section).not.toHaveTextContent("Check MR-rate taxonomy (");
  });

  it("renders unresolved private links as text and preserves focus on resolved links", () => {
    const steps = [
      {
        title: "Review references",
        owner: null,
        deadline: null,
        details:
          "[Client](../../clients/example.md) [Evidence](../../evidence/room.md) [Details](#details)",
      },
    ];
    const view = render(<MeetingNextSteps steps={steps} />);
    for (const name of ["Client", "Evidence"]) {
      expect(screen.queryByRole("link", { name })).toBeNull();
    }
    expect(
      screen.getByRole("region", { name: "Next steps" }),
    ).toHaveTextContent("Client Evidence");
    const anchor = screen.getByRole("link", { name: "Details" });
    expect(anchor).toHaveAttribute("href", "#details");
    expect(anchor).not.toHaveAttribute("target");

    const resolveLink = (url: string) =>
      url.startsWith("../../clients/") ? "/t/tenant_1/library" : undefined;
    view.rerender(<MeetingNextSteps resolveLink={resolveLink} steps={steps} />);
    const client = screen.getByRole("link", { name: "Client" });
    expect(client).toHaveAttribute("href", "/t/tenant_1/library");
    expect(client).not.toHaveAttribute("target");
    client.focus();
    view.rerender(
      <MeetingNextSteps resolveLink={resolveLink} steps={[...steps]} />,
    );
    expect(screen.getByRole("link", { name: "Client" })).toBe(client);
    expect(client).toHaveFocus();
  });
});
