import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { useDesktopComputer } from "@/features/local-computer/desktop-computer";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import type { LocalModel } from "@/features/local-models/local-models-queries";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubLocalComputer } from "@/features/teamhub/teamhub-types";

function resolveLocalDesktopComputer(
  computers: readonly TeamHubLocalComputer[],
  hasDesktopBridge: boolean,
  desktopComputerId: string | undefined,
): TeamHubLocalComputer | undefined {
  if (hasDesktopBridge) {
    if (!desktopComputerId) return undefined;
    return computers.find((c) => c.computer_id === desktopComputerId);
  }
  return computers.find((c) => c.status === "online") ?? computers[0];
}

/**
 * Resolves the TeamHub computer record belonging to THIS desktop machine.
 * Never falls back to a remote workstation when the desktop bridge is present
 * and unenrolled.
 */
export function useSkydiveComputerTarget(tenantId: string) {
  const { client } = useTeamHubRuntime();
  const desktop = useDesktopComputer();
  const hasDesktopBridge = desktop !== undefined;
  const desktopSettled = !hasDesktopBridge || desktop.settled;
  const desktopComputerId = desktop?.status?.computerId;
  const computersQuery = useQuery(localComputersQueryOptions(client, tenantId));
  const computers = useMemo(
    () => computersQuery.data?.items ?? [],
    [computersQuery.data?.items],
  );
  const computer = useMemo(
    () =>
      desktopSettled
        ? resolveLocalDesktopComputer(
            computers,
            hasDesktopBridge,
            desktopComputerId,
          )
        : undefined,
    [computers, desktopComputerId, desktopSettled, hasDesktopBridge],
  );
  return {
    computer,
    computerId: computer?.computer_id,
    isPending: computersQuery.isPending || !desktopSettled,
  };
}

export function isVisionLocalModel(model: LocalModel): boolean {
  return (
    model.vision === true ||
    Boolean(model.capabilities?.some((cap) => cap === "vision"))
  );
}

export function matchesActiveLocalKey(
  model: LocalModel,
  activeLocalKey: string | undefined,
): boolean {
  if (!activeLocalKey) return false;
  if (model.id === activeLocalKey || model.name === activeLocalKey) {
    return true;
  }
  const piModel = model.pi_model?.trim();
  if (!piModel) return false;
  if (piModel === activeLocalKey) return true;
  const shortPi = piModel.split("/").pop();
  return Boolean(shortPi && shortPi === activeLocalKey);
}

export function isDownloadedModelState(state: string): boolean {
  return state === "loaded" || state === "idle" || state === "loading";
}
