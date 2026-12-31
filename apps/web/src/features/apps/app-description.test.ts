import { afterEach, describe, expect, it } from "vitest";

import type { TeamHubExternalApp } from "@/features/teamhub/teamhub-types";
import { resetLanguageForTest, setLanguage, translate } from "@/i18n/language";
import zhCN from "@/i18n/locales/zh-CN.json";

import { appDescription } from "./app-groups";

afterEach(() => resetLanguageForTest());

function app(key: string, description: string) {
  return { description, key } as TeamHubExternalApp;
}

describe("appDescription", () => {
  it("words a catalog app's description by its key", async () => {
    await setLanguage("zh-CN");
    expect(
      appDescription(
        app("slack", "Connect workspaces and selected channels."),
        translate,
      ),
    ).toBe(zhCN.appDescriptions.slack);
  });

  it.each(["jira", "monday", "asana"] as const)(
    "localizes the %s catalog description",
    async (key) => {
      await setLanguage("zh-CN");
      expect(appDescription(app(key, "English"), translate)).toBe(
        zhCN.appDescriptions[key],
      );
    },
  );

  it("keeps TeamHub's text for an app this client does not know", async () => {
    await setLanguage("zh-CN");
    expect(appDescription(app("future_app", "New app"), translate)).toBe(
      "New app",
    );
  });

  it("shows TeamHub's own text in English, even where the copy differs", () => {
    expect(
      appDescription(app("slack", "Slack, as TeamHub now says it."), translate),
    ).toBe("Slack, as TeamHub now says it.");
  });
});
