import { useMutation, useQueryClient } from "@tanstack/react-query";

import { Button } from "@/components/ui/button";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubLocalComputerPage } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { appNames } from "./computer-readiness";
import { actOnLocalComputerRuntimeSetup } from "./computer-runtime-setup-api";
import { computersMessages } from "./computers.messages";
import { localComputersQueryKey } from "./local-computer-queries";

export type SignOutRuntime = "claude" | "antigravity";

export function RuntimeSignOutDialog({
  app,
  computer,
  onClose,
  tenantId,
}: {
  app: SignOutRuntime;
  computer: TeamHubLocalComputerPage["items"][number];
  onClose: () => void;
  tenantId: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const signOut = useMutation({
    mutationFn: () =>
      actOnLocalComputerRuntimeSetup(
        client,
        tenantId,
        computer.computer_id,
        app,
        "logout",
      ),
    retry: false,
    onSuccess(status) {
      if (status.phase === "installed") onClose();
    },
    onSettled() {
      void queryClient.invalidateQueries({
        queryKey: localComputersQueryKey(tenantId),
      });
    },
  });
  const busy = computer.active_operations > 0;
  const error =
    signOut.error instanceof TeamHubError ? signOut.error.code : undefined;
  const warning =
    busy || error === "RUNTIME_SETUP_BUSY"
      ? computersMessages.signOutBusy
      : signOut.data?.phase === "ready"
        ? computersMessages.signOutStillReady
        : signOut.isError ||
            (signOut.data && signOut.data.phase !== "installed")
          ? computersMessages.signOutFailed
          : null;
  const name = appNames[app];
  return (
    <ModalDialog
      title={t(computersMessages.signOutOfApp, { app: name })}
      size="sm"
      onClose={() => {
        if (!signOut.isPending) onClose();
      }}
      footer={
        <>
          <Button
            data-voice-close
            disabled={signOut.isPending}
            onClick={onClose}
          >
            {t(commonMessages.cancel)}
          </Button>
          <Button
            disabled={busy || signOut.isPending}
            loading={signOut.isPending}
            data-voice-risk="never"
            tone="danger"
            onClick={() => signOut.mutate()}
          >
            {t(computersMessages.signOut)}
          </Button>
        </>
      }
    >
      <div className="space-y-3 px-5 py-4 text-sm">
        <p>
          {t(computersMessages.signOutImpact, {
            app: name,
            computer: computer.display_name,
          })}
        </p>
        {warning ? (
          <p role="alert" className="text-destructive">
            {t(warning)}
          </p>
        ) : null}
      </div>
    </ModalDialog>
  );
}
