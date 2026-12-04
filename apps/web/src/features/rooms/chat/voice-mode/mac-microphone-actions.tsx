import { useState } from "react";
import { desktopPlatform } from "@/app/desktop-shell";
import { Button } from "@/components/ui/button";
import { desktopPermissions } from "@/features/local-computer/desktop-computer";
import { useT } from "@/i18n/use-translation";
import { voiceWindowMessages } from "./voice-window.messages";

/**
 * Shared macOS Desktop microphone permission recovery controls: opens System
 * Settings on Microphone and offers a confirmed relaunch so TCC picks up a
 * newly granted permission.
 */
export function MacMicrophoneActions({
  variant = "link",
}: {
  variant?: "button" | "link";
}) {
  const t = useT();
  const [restarting, setRestarting] = useState(false);
  const perms =
    desktopPlatform() === "darwin" ? desktopPermissions() : undefined;
  if (!perms) return null;

  const openSettings = () => {
    void perms
      .act({
        action: "open_settings",
        subject: "linger",
        permission: "microphone",
      })
      .catch(() => undefined);
  };
  const relaunch = () => {
    setRestarting(true);
    void perms
      .act({ action: "relaunch", subject: "linger" })
      .catch(() => setRestarting(false));
  };

  if (variant === "button") {
    return (
      <>
        <Button onClick={openSettings} size="compact" tone="secondary">
          {t(voiceWindowMessages.openMicrophoneSettings)}
        </Button>
        <Button
          data-voice-risk="confirm"
          disabled={restarting}
          onClick={relaunch}
          size="compact"
          tone="ghost"
        >
          {t(voiceWindowMessages.restartLinger)}
        </Button>
      </>
    );
  }

  return (
    <>
      <button
        className="rounded text-[11px] font-medium leading-4 text-app-ink underline decoration-app-border underline-offset-2 hover:decoration-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
        onClick={openSettings}
        type="button"
      >
        {t(voiceWindowMessages.openMicrophoneSettings)}
      </button>
      <button
        className="rounded text-[11px] font-medium leading-4 text-app-ink underline decoration-app-border underline-offset-2 hover:decoration-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus disabled:opacity-50"
        data-voice-risk="confirm"
        disabled={restarting}
        onClick={relaunch}
        type="button"
      >
        {t(voiceWindowMessages.restartLinger)}
      </button>
    </>
  );
}
