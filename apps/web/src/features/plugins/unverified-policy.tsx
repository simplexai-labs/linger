import { Alert02Icon } from "@hugeicons/core-free-icons";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import type {
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { pluginsMessages as m } from "./plugins.messages";

export function isUnverifiedBlocked(
  computer: Pick<TeamHubLocalComputer, "allow_unverified_plugins">,
  plugin: Pick<TeamHubLocalComputerPlugin, "source" | "allow_unverified">,
): boolean {
  return (
    computer.allow_unverified_plugins === false &&
    plugin.source === "local" &&
    plugin.allow_unverified !== true
  );
}

export function UnverifiedPolicyBanner({
  disabled,
  onReview,
}: {
  disabled: boolean;
  onReview: () => void;
}) {
  const t = useT();
  return (
    <div
      className="flex flex-wrap items-center justify-between gap-3 rounded-xl bg-app-warning/10 px-4 py-3 text-sm text-foreground"
      data-plugins-unverified-banner=""
      role="status"
    >
      <div className="flex min-w-0 flex-1 basis-52 items-start gap-2.5">
        <Icon
          className="mt-0.5 shrink-0 text-app-warning"
          icon={Alert02Icon}
          size={16}
        />
        <p className="min-w-0 text-xs leading-5 text-foreground">
          {t(m.unverifiedBlockedNotice)}
        </p>
      </div>
      <Button
        data-plugins-allow-unverified=""
        disabled={disabled}
        onClick={onReview}
        size="compact"
        tone="secondary"
      >
        {t(m.allowUnverifiedAction)}
      </Button>
    </div>
  );
}

export function UnverifiedConfirmDialog({
  open,
  loading,
  disabled,
  error,
  onClose,
  onConfirm,
}: {
  open: boolean;
  loading: boolean;
  disabled: boolean;
  error: string | null;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const t = useT();
  if (!open) return null;
  return (
    <ModalDialog
      footer={
        <>
          <Button data-voice-close disabled={loading} onClick={onClose}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            data-plugins-confirm-unverified=""
            data-voice-risk="never"
            disabled={disabled}
            loading={loading}
            onClick={onConfirm}
            tone="primary"
          >
            {t(m.allowUnverifiedConfirm)}
          </Button>
        </>
      }
      onClose={onClose}
      size="sm"
      title={t(m.allowUnverifiedTitle)}
    >
      <div className="space-y-3 px-5 py-3" data-plugins-unverified-dialog="">
        <p className="break-words text-sm leading-5 text-muted-foreground">
          {t(m.allowUnverifiedRiskBody)}
        </p>
        {error ? <FormFeedback tone="danger">{error}</FormFeedback> : null}
      </div>
    </ModalDialog>
  );
}
