import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type {
  TeamHubAcpHarnessConfigureRequest,
  TeamHubAcpHarnessConfigureView,
} from "@/features/teamhub/teamhub-types";

const acpHarnessPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/acp-harnesses/{harnessId}";

/**
 * Sends owner data-only configuration (`enabled`, `env`, `clear_env_keys`) to a
 * locally trusted ACP 1.0 CLI harness on an online Local Computer and returns
 * its redacted status and probed model catalog.
 */
export function configureLocalComputerAcpHarness(
  client: Pick<TeamHubClient, "api">,
  tenantId: string,
  computerId: string,
  harnessId: string,
  body: TeamHubAcpHarnessConfigureRequest,
  signal?: AbortSignal,
): Promise<TeamHubAcpHarnessConfigureView> {
  return teamHubData(
    client.api.POST(acpHarnessPath, {
      body,
      params: { path: { computerId, harnessId, tenantId } },
      signal,
    }),
  );
}
