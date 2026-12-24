import { describe, expect, it } from "vitest";

import { translator } from "../i18n/language.js";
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
    expect(zh.buttons).toEqual(["退出并停止任务", "取消"]);
    expect(zh.message).toContain("退出 Linger");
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
      buttons: ["退出并安装更新", "取消"],
      defaultId: 1,
      cancelId: 1,
      message: "退出 Linger、停止正在运行的任务并安装 v0.2.8？",
      detail:
        "退出时会自动完成 v0.2.8 的安装，下次打开即为新版本。在你重新打开 Linger 之前，来自手机或网页的任务都无法在这台电脑上运行。",
    });
  });
});
