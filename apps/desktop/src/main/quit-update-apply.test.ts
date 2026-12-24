import { describe, expect, it } from "vitest";

import { translator } from "../i18n/language.js";
import zhCN from "../i18n/locales/zh-CN.json" with { type: "json" };
import { buildQuitConfirmDialogOptions } from "./quit-update-apply.js";

describe("buildQuitConfirmDialogOptions", () => {
  it("renders standard quit-and-stop copy when no waiting shell update is pending", () => {
    const en = buildQuitConfirmDialogOptions({ t: translator("en") });
    expect(en).toEqual({
      type: "warning",
      buttons: ["Quit and Stop Tasks", "Cancel"],
      defaultId: 1,
      cancelId: 1,
      message: "Quit Linger and stop the running tasks?",
      detail:
        "Until you open Linger again, tasks from your phone or the web can't run on this computer.",
    });

    const zh = buildQuitConfirmDialogOptions({ t: translator("zh-CN") });
    expect(zh).toEqual({
      type: "warning",
      buttons: [zhCN.dialogs.quitAndStop, zhCN.dialogs.cancel],
      defaultId: 1,
      cancelId: 1,
      message: zhCN.dialogs.quitConfirm,
      detail: zhCN.dialogs.quitConfirmDetail,
    });
  });

  it("renders localized quit-and-update copy in EN and zh-CN when a waiting shell update will apply on quit", () => {
    const en = buildQuitConfirmDialogOptions({
      waitingShellVersion: "0.2.8",
      t: translator("en"),
    });
    expect(en).toEqual({
      type: "warning",
      buttons: ["Quit and Install Update", "Cancel"],
      defaultId: 1,
      cancelId: 1,
      message: "Quit Linger, stop running tasks, and install v0.2.8?",
      detail:
        "Linger will finish installing v0.2.8 as it quits so the new version opens next time. Until you open Linger again, tasks from your phone or the web can't run on this computer.",
    });

    const zh = buildQuitConfirmDialogOptions({
      waitingShellVersion: "0.2.8",
      t: translator("zh-CN"),
    });
    expect(zh).toEqual({
      type: "warning",
      buttons: [zhCN.dialogs.quitAndUpdate, zhCN.dialogs.cancel],
      defaultId: 1,
      cancelId: 1,
      message: zhCN.dialogs.quitAndUpdateConfirm.replace("{version}", "0.2.8"),
      detail: zhCN.dialogs.quitAndUpdateConfirmDetail.replace(
        "{version}",
        "0.2.8",
      ),
    });
  });
});
