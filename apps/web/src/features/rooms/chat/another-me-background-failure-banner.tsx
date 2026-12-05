import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useQuery } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { useLocation } from "react-router";

import { HeaderAlertNotice } from "@/components/ui/header-alert-notice";
import { appNames } from "@/features/local-computer/computer-readiness";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { buildSettingsReturnState } from "@/features/settings/settings-return-to";
import { settingsMessages } from "@/features/settings/settings.messages";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubLocalRuntimeType } from "@/features/teamhub/teamhub-types";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import {
  anotherMeQueryOptions,
  tenantAgentsQueryOptions,
} from "../room-queries";
import {
  dismissBackgroundFailure,
  readDismissedBackgroundFailure,
  subscribeChatNoticeDismissals,
} from "./chat-notice-dismissal";
import { chatMessages as m } from "./chat.messages";

type BackgroundFailureReason =
  components["schemas"]["AnotherMeBackgroundFailureReason"];

function backgroundFailureText(
  t: Translate,
  reason: BackgroundFailureReason,
  app?: string,
): string {
  switch (reason) {
    case "runtime_incompatible":
      return app
        ? t(m.backgroundFailedIncompatibleNamed, { app })
        : t(m.backgroundFailedIncompatible);
    case "runtime_auth_required":
      return app
        ? t(m.backgroundFailedSignInNamed, { app })
        : t(m.backgroundFailedSignIn);
    case "runtime_unavailable":
      return app
        ? t(m.backgroundFailedRuntimeUnavailableNamed, { app })
        : t(m.backgroundFailedRuntimeUnavailable);
    default:
      return t(m.backgroundFailedUnknown);
  }
}

function shouldRouteToModelSettings({
  computerOffline,
  reason,
  runtimeType,
}: {
  computerOffline: boolean;
  reason: BackgroundFailureReason;
  runtimeType?: TeamHubLocalRuntimeType;
}): boolean {
  if (computerOffline || runtimeType !== "pi") return false;
  return (
    reason === "runtime_auth_required" ||
    reason === "runtime_incompatible" ||
    reason === "runtime_unavailable"
  );
}

/** Collapsed header indicator in the Another Me Chat while background model
 * calls keep failing (three or more in a row). Reveals the explanation, a link
 * to Settings › Models (for Pi runtime failures while the Computer is online)
 * or Settings › Computers (for computer-offline or non-Pi runtime issues), and
 * a persisted dismiss action on hover, focus, or click. */
export function AnotherMeBackgroundFailureBanner({
  client,
  computerId,
  roomId,
  runtimeType,
  tenantId,
}: {
  client: TeamHubClient;
  computerId?: string;
  roomId: string;
  runtimeType?: TeamHubLocalRuntimeType;
  tenantId: string;
}) {
  const t = useT();
  const location = useLocation();
  const { data } = useQuery(anotherMeQueryOptions(client, tenantId));
  const failure =
    data?.room_id === roomId ? data.background_failure : undefined;
  const dismissedReason = useSyncExternalStore(
    subscribeChatNoticeDismissals,
    () => readDismissedBackgroundFailure(tenantId, roomId),
    () => undefined,
  );
  const visible = Boolean(failure && dismissedReason !== failure.reason);
  const agents = useQuery({
    ...tenantAgentsQueryOptions(client, tenantId),
    enabled: visible,
  });
  const computers = useQuery({
    ...localComputersQueryOptions(client, tenantId),
    enabled: visible,
  });

  if (!failure || dismissedReason === failure.reason) return null;

  const anotherMeAgent = data?.agent_actor_id
    ? agents.data?.items.find((agent) => agent.actor.id === data.agent_actor_id)
    : undefined;
  const resolvedComputerId =
    computerId ?? anotherMeAgent?.runtime.placement?.computer_id;
  const resolvedRuntimeType =
    runtimeType ?? anotherMeAgent?.runtime.placement?.runtime_type;
  const targetComputer = resolvedComputerId
    ? computers.data?.items.find(
        (computer) => computer.computer_id === resolvedComputerId,
      )
    : undefined;
  const computerOffline = targetComputer?.status === "offline";
  const openModels = shouldRouteToModelSettings({
    computerOffline,
    reason: failure.reason,
    runtimeType: resolvedRuntimeType,
  });

  const app = resolvedRuntimeType ? appNames[resolvedRuntimeType] : undefined;
  const text = backgroundFailureText(t, failure.reason, app);
  const returnState = buildSettingsReturnState(
    location,
    anotherMeAgent?.actor.display_name || t(settingsMessages.returnLabelChat),
  );
  const encodedTenant = encodeURIComponent(tenantId);
  const destination = openModels
    ? resolvedComputerId
      ? `/t/${encodedTenant}/settings/models?computer=${encodeURIComponent(resolvedComputerId)}`
      : `/t/${encodedTenant}/settings/models`
    : `/t/${encodedTenant}/settings/computers`;

  return (
    <HeaderAlertNotice
      action={{
        label: t(
          openModels
            ? settingsMessages.openModelSettings
            : m.openComputerSettings,
        ),
        state: returnState,
        to: destination,
      }}
      dismissLabel={t(m.dismissBackgroundFailureNotice)}
      key={`${tenantId}:${roomId}`}
      onDismiss={() =>
        dismissBackgroundFailure(tenantId, roomId, failure.reason)
      }
      text={text}
    />
  );
}
