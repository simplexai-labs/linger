import { Eraser01Icon } from "@hugeicons/core-free-icons";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { idempotencyHeader, teamHubData } from "@/features/teamhub/teamhub-api";
import {
  createTeamHubIdempotencyKey,
  TeamHubError,
} from "@/features/teamhub/teamhub-client";
import type { TeamHubRoom } from "@/features/teamhub/teamhub-types";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { roomDialogMessages as m } from "./room-dialogs.messages";
import { resetRoomHistoryQueries } from "./room-queries";

export function RoomHistoryClearDialog({
  onCleared,
  onClose,
  room,
  tenantId,
}: {
  onCleared?: (clearedThroughRoomSeq: number) => void;
  onClose: () => void;
  room: TeamHubRoom;
  tenantId: string;
}) {
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const t = useT();
  const [idempotencyKey] = useState(createTeamHubIdempotencyKey);
  const clearHistory = useMutation({
    mutationFn: () =>
      teamHubData(
        client.api.POST("/v0/rooms/{roomId}/history-clear", {
          params: {
            path: { roomId: room.id },
            header: idempotencyHeader(idempotencyKey),
          },
        }),
      ),
    onSuccess: (result) => {
      resetRoomHistoryQueries(queryClient, tenantId, room.id);
      onCleared?.(result.cleared_through_room_seq);
      onClose();
    },
  });
  const busy =
    clearHistory.error instanceof TeamHubError &&
    clearHistory.error.code === "ROOM_HISTORY_CLEAR_BUSY";

  return (
    <ModalDialog
      description={t(m.clearHistoryDescription)}
      onClose={() => {
        if (!clearHistory.isPending) onClose();
      }}
      size="sm"
      title={t(m.clearHistoryTitle)}
      footer={
        <>
          <Button disabled={clearHistory.isPending} onClick={onClose}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            data-voice-risk="never"
            loading={clearHistory.isPending}
            onClick={() => clearHistory.mutate()}
            tone="danger"
          >
            <Icon icon={Eraser01Icon} size={16} />
            {t(m.clearHistory)}
          </Button>
        </>
      }
    >
      {clearHistory.error ? (
        <p className="px-5 py-4 text-sm text-app-danger" role="alert">
          {busy ? t(m.clearHistoryBusy) : t(m.clearHistoryFailed)}
        </p>
      ) : null}
    </ModalDialog>
  );
}
