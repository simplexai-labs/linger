import {
  Add01Icon,
  Delete02Icon,
  Settings01Icon,
} from "@hugeicons/core-free-icons";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { configureLocalComputerAcpHarness } from "@/features/local-computer/acp-harness-api";
import {
  AcpPluginLogo,
  hasAcpRuntimeCapability,
  resolveAcpPluginCapabilities,
  stripHarnessPrefixFromModelLabel,
} from "@/features/local-computer/acp-harness-brand";
import { AcpHarnessSetupDialog } from "@/features/local-computer/acp-harness-setup-dialog";
import { useDesktopComputer } from "@/features/local-computer/desktop-computer";
import {
  localComputersQueryKey,
  localComputersQueryOptions,
} from "@/features/local-computer/local-computer-queries";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubLocalComputerAcpHarness } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { pluginsMessages } from "./plugins.messages";

interface DesktopPluginImportResult {
  readonly ok: boolean;
  readonly canceled?: boolean;
  readonly harnessId?: string;
  readonly name?: string;
  readonly message?: string;
}

interface DesktopPluginsApi {
  importZip(): Promise<DesktopPluginImportResult>;
}

function desktopPluginsApi(): DesktopPluginsApi | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as { lingerDesktop?: { plugins?: DesktopPluginsApi } })
    .lingerDesktop?.plugins;
}

const LOCAL_POLICY_HARNESS_ID = "local-policy";

export function PluginsPage() {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const [searchParams, setSearchParams] = useSearchParams();
  const desktopComputer = useDesktopComputer();
  const thisComputerId = desktopComputer?.status?.computerId;

  const { data: inventory } = useSuspenseQuery(
    localComputersQueryOptions(client, tenantId),
  );
  const computers = inventory.items;
  const requestedComputerId = searchParams.get("computer");
  const selectedComputer =
    (requestedComputerId
      ? computers.find((c) => c.computer_id === requestedComputerId)
      : undefined) ??
    (thisComputerId
      ? computers.find((c) => c.computer_id === thisComputerId)
      : undefined) ??
    computers.find((c) => c.status === "online") ??
    computers[0];

  const [configureHarnessId, setConfigureHarnessId] = useState<string | null>(
    null,
  );
  const [bannerError, setBannerError] = useState<string | null>(null);

  const invalidateInventory = async () => {
    await queryClient.invalidateQueries({
      queryKey: localComputersQueryKey(tenantId),
    });
  };

  const importMutation = useMutation({
    mutationFn: async () => {
      if (!selectedComputer) {
        throw new Error(t(pluginsMessages.noComputersDescription));
      }
      const api = desktopPluginsApi();
      const canImportLocally =
        Boolean(api) &&
        (!thisComputerId || selectedComputer.computer_id === thisComputerId);
      if (!api || !canImportLocally) {
        throw new Error(
          t(pluginsMessages.desktopOnlyHint, {
            computer: selectedComputer.display_name,
          }),
        );
      }
      const imported = await api.importZip();
      if (!imported.ok) {
        if (imported.canceled) return null;
        throw new Error(
          imported.message || t(pluginsMessages.importFailedFallback),
        );
      }
      if (selectedComputer.status === "online" && imported.harnessId) {
        const configured = await configureLocalComputerAcpHarness(
          client,
          tenantId,
          selectedComputer.computer_id,
          imported.harnessId,
          { enabled: true },
        );
        await invalidateInventory();
        if (
          configured.harness.status === "authentication_required" &&
          configured.harness.allowed_env.length > 0
        ) {
          setConfigureHarnessId(configured.harness.id);
        }
        return imported;
      }
      await invalidateInventory();
      return imported;
    },
    onMutate: () => {
      setBannerError(null);
    },
    onError: (error) => {
      setBannerError(
        error instanceof Error
          ? error.message
          : t(pluginsMessages.importFailedFallback),
      );
    },
  });

  const toggleMutation = useMutation({
    mutationFn: async ({
      harnessId,
      enabled,
    }: {
      harnessId: string;
      enabled: boolean;
    }) => {
      if (!selectedComputer) return;
      await configureLocalComputerAcpHarness(
        client,
        tenantId,
        selectedComputer.computer_id,
        harnessId,
        { enabled },
      );
      await invalidateInventory();
    },
    onMutate: () => setBannerError(null),
    onError: (error) => {
      setBannerError(
        error instanceof Error
          ? error.message
          : t(pluginsMessages.importFailedFallback),
      );
    },
  });

  const uninstallMutation = useMutation({
    mutationFn: async (harnessId: string) => {
      if (!selectedComputer) return;
      await configureLocalComputerAcpHarness(
        client,
        tenantId,
        selectedComputer.computer_id,
        harnessId,
        { uninstall: true },
      );
      await invalidateInventory();
    },
    onMutate: () => setBannerError(null),
    onError: (error) => {
      setBannerError(
        error instanceof Error
          ? error.message
          : t(pluginsMessages.importFailedFallback),
      );
    },
  });

  const policyMutation = useMutation({
    mutationFn: async (allowUnverified: boolean) => {
      if (!selectedComputer) return;
      await configureLocalComputerAcpHarness(
        client,
        tenantId,
        selectedComputer.computer_id,
        LOCAL_POLICY_HARNESS_ID,
        { allow_unverified: allowUnverified },
      );
      await invalidateInventory();
    },
    onMutate: () => setBannerError(null),
    onError: (error) => {
      setBannerError(
        error instanceof Error
          ? error.message
          : t(pluginsMessages.importFailedFallback),
      );
    },
  });

  if (!selectedComputer) {
    return (
      <div className="mx-auto flex w-full max-w-(--app-settings-width) flex-col gap-6">
        <div className="flex items-center justify-between gap-4">
          <h2 className="text-xl font-semibold tracking-tight text-foreground">
            {t(pluginsMessages.title)}
          </h2>
        </div>
        <div className="rounded-xl border border-border bg-card p-5 space-y-3">
          <div className="text-sm font-medium text-foreground">
            {t(pluginsMessages.noComputersTitle)}
          </div>
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.noComputersDescription)}
          </p>
          <div>
            <Link
              className="inline-flex h-8 items-center rounded-md border border-border px-3 text-xs font-medium text-foreground hover:bg-accent"
              to={`/t/${tenantId}/settings/computers`}
            >
              {t(pluginsMessages.openComputers)}
            </Link>
          </div>
        </div>
      </div>
    );
  }

  const online = selectedComputer.status === "online";
  const harnesses = selectedComputer.acp_harnesses ?? [];
  const allowUnverified = Boolean(selectedComputer.acp_allow_unverified);
  const configureTarget: TeamHubLocalComputerAcpHarness | null =
    configureHarnessId
      ? (harnesses.find((item) => item.id === configureHarnessId) ?? null)
      : null;

  return (
    <div className="mx-auto flex w-full max-w-(--app-settings-width) flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-3">
          <h2 className="text-xl font-semibold tracking-tight text-foreground">
            {t(pluginsMessages.title)}
          </h2>
          {computers.length > 1 ? (
            <select
              aria-label={t(pluginsMessages.computerLabel)}
              className="h-8 rounded-md border border-border bg-background px-2.5 text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onChange={(event) => {
                const nextId = event.target.value;
                setSearchParams(
                  (prev) => {
                    const next = new URLSearchParams(prev);
                    next.set("computer", nextId);
                    return next;
                  },
                  { replace: true },
                );
              }}
              value={selectedComputer.computer_id}
            >
              {computers.map((computer) => (
                <option key={computer.computer_id} value={computer.computer_id}>
                  {computer.display_name}
                </option>
              ))}
            </select>
          ) : null}
        </div>
        <Button
          disabled={!online}
          loading={importMutation.isPending}
          onClick={() => importMutation.mutate()}
          tone="primary"
        >
          <Icon icon={Add01Icon} size={14} />
          {t(
            importMutation.isPending
              ? pluginsMessages.importingPlugin
              : pluginsMessages.importPlugin,
          )}
        </Button>
      </div>

      {!online ? (
        <div
          className="rounded-lg border border-border bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground"
          role="status"
        >
          {t(pluginsMessages.offlineHint, {
            computer: selectedComputer.display_name,
          })}
        </div>
      ) : null}

      {bannerError ? (
        <div
          className="rounded-lg border border-destructive/30 bg-destructive/5 px-3.5 py-2.5 text-xs text-app-danger"
          role="alert"
        >
          {bannerError}
        </div>
      ) : null}

      <section className="space-y-2.5">
        <h3 className="text-xs font-medium text-muted-foreground">
          {t(pluginsMessages.installedSection)}
        </h3>
        {harnesses.length === 0 ? (
          <div className="rounded-xl border border-border bg-card px-4 py-5 space-y-1">
            <div className="text-sm font-medium text-foreground">
              {t(pluginsMessages.emptyTitle)}
            </div>
            <p className="text-xs text-muted-foreground">
              {t(pluginsMessages.emptyDescription)}
            </p>
          </div>
        ) : (
          <div className="space-y-2.5">
            {harnesses.map((harness) => (
              <InstalledPluginCard
                busy={toggleMutation.isPending || uninstallMutation.isPending}
                harness={harness}
                key={harness.id}
                onConfigure={() => setConfigureHarnessId(harness.id)}
                onToggle={(enabled) =>
                  toggleMutation.mutate({ enabled, harnessId: harness.id })
                }
                onUninstall={() => uninstallMutation.mutate(harness.id)}
                online={online}
              />
            ))}
          </div>
        )}
      </section>

      <section className="space-y-2.5">
        <h3 className="text-xs font-medium text-muted-foreground">
          {t(pluginsMessages.localExecutionSection)}
        </h3>
        <div className="flex items-start justify-between gap-4 rounded-xl border border-border bg-card px-4 py-3.5">
          <div className="min-w-0 space-y-1">
            <div className="text-sm font-semibold text-foreground">
              {t(pluginsMessages.allowUnverifiedTitle)}
            </div>
            <p className="text-xs text-muted-foreground">
              {t(pluginsMessages.allowUnverifiedDescription)}
            </p>
            {allowUnverified ? (
              <p className="pt-1 text-xs text-muted-foreground">
                {t(pluginsMessages.allowUnverifiedActiveNote)}
              </p>
            ) : null}
          </div>
          <input
            aria-label={t(pluginsMessages.allowUnverifiedTitle)}
            checked={allowUnverified}
            className="agent-connector-switch mt-0.5 shrink-0"
            disabled={!online || policyMutation.isPending}
            onChange={(event) => policyMutation.mutate(event.target.checked)}
            role="switch"
            type="checkbox"
          />
        </div>
      </section>

      {configureTarget ? (
        <AcpHarnessSetupDialog
          computer={selectedComputer}
          harness={configureTarget}
          onClose={() => setConfigureHarnessId(null)}
          onSave={async (body) => {
            const view = await configureLocalComputerAcpHarness(
              client,
              tenantId,
              selectedComputer.computer_id,
              configureTarget.id,
              body,
            );
            await invalidateInventory();
            return view;
          }}
        />
      ) : null}
    </div>
  );
}

function InstalledPluginCard({
  busy,
  harness,
  onConfigure,
  onToggle,
  onUninstall,
  online,
}: {
  busy: boolean;
  harness: TeamHubLocalComputerAcpHarness;
  onConfigure: () => void;
  onToggle: (enabled: boolean) => void;
  onUninstall: () => void;
  online: boolean;
}) {
  const t = useT();
  const capabilities = resolveAcpPluginCapabilities(harness);
  const modelLabels = harness.models
    .map((model) => stripHarnessPrefixFromModelLabel(model.label, harness.name))
    .join(", ");
  const connectorLabels = (harness.connectors ?? [])
    .map((connector) =>
      connector.tool_names.length > 0
        ? t(pluginsMessages.connectorWithTools, {
            count: connector.tool_names.length,
            name: connector.name,
          })
        : connector.name,
    )
    .join(", ");
  const skillLabels = (harness.skills ?? [])
    .map((skill) => `/${skill.name}`)
    .join(", ");
  const canConfigure =
    harness.allowed_env.length > 0 ||
    Boolean(harness.docs_url) ||
    Boolean(harness.install_hint) ||
    hasAcpRuntimeCapability(harness);

  const statusPill = !harness.enabled ? (
    <span className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground">
      <span
        aria-hidden
        className="size-1.5 rounded-full bg-muted-foreground/60"
      />
      {t(pluginsMessages.statusDisabled)}
    </span>
  ) : harness.status === "ready" ? (
    <span className="inline-flex items-center gap-1 text-xs font-medium text-emerald-600 dark:text-emerald-400">
      <span aria-hidden className="size-1.5 rounded-full bg-emerald-500" />
      {t(pluginsMessages.statusEnabled)}
    </span>
  ) : harness.status === "authentication_required" ? (
    <span className="inline-flex items-center gap-1 text-xs font-medium text-amber-600 dark:text-amber-400">
      <span aria-hidden className="size-1.5 rounded-full bg-amber-500" />
      {t(pluginsMessages.statusApiKeyRequired)}
    </span>
  ) : !harness.installed ? (
    <span className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground">
      <span
        aria-hidden
        className="size-1.5 rounded-full bg-muted-foreground/60"
      />
      {t(pluginsMessages.statusNotInstalled)}
    </span>
  ) : (
    <span className="inline-flex items-center gap-1 text-xs font-medium text-app-danger">
      <span aria-hidden className="size-1.5 rounded-full bg-destructive" />
      {t(pluginsMessages.statusNeedsAttention)}
    </span>
  );

  const versionText = harness.plugin_version
    ? `v${harness.plugin_version.replace(/^v/iu, "")}`
    : undefined;

  return (
    <div className="flex items-start gap-3.5 rounded-xl border border-border bg-card px-4 py-3.5">
      <div className="mt-0.5 flex size-9 shrink-0 items-center justify-center rounded-lg border border-border/60 bg-muted/30">
        <AcpPluginLogo
          active={harness.enabled}
          iconSvg={harness.icon_svg}
          size={20}
        />
      </div>
      <div className="min-w-0 flex-1 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-semibold text-foreground">
            {harness.name}
          </span>
          {versionText ? (
            <span className="text-xs text-muted-foreground">{versionText}</span>
          ) : null}
          {capabilities.map((capability) => (
            <span
              className="inline-flex items-center gap-1 rounded-full bg-muted px-2 py-0.5 text-[11px] font-medium text-muted-foreground"
              key={capability}
            >
              <span
                aria-hidden
                className={
                  capability === "runtime"
                    ? "size-1.5 rounded-full bg-blue-500"
                    : capability === "connector"
                      ? "size-1.5 rounded-full bg-indigo-500"
                      : "size-1.5 rounded-full bg-teal-500"
                }
              />
              {t(
                capability === "runtime"
                  ? pluginsMessages.acpHarnessBadge
                  : capability === "connector"
                    ? pluginsMessages.connectorBadge
                    : pluginsMessages.skillBadge,
              )}
            </span>
          ))}
          {statusPill}
        </div>
        {harness.description ? (
          <p className="text-xs text-muted-foreground">{harness.description}</p>
        ) : null}
        {modelLabels ? (
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.modelsLine, { models: modelLabels })}
          </p>
        ) : null}
        {connectorLabels ? (
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.connectorsLine, { connectors: connectorLabels })}
          </p>
        ) : null}
        {skillLabels ? (
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.skillsLine, { skills: skillLabels })}
          </p>
        ) : null}
        {!harness.installed && harness.install_hint ? (
          <p className="font-mono text-[11px] text-muted-foreground">
            {t(pluginsMessages.installCommandLine, {
              command: harness.install_hint,
            })}
          </p>
        ) : null}
        {harness.enabled && harness.status === "error" && harness.message ? (
          <p className="text-xs text-app-danger">{harness.message}</p>
        ) : null}
      </div>
      <div className="flex shrink-0 items-center gap-2.5 pt-0.5">
        {canConfigure ? (
          <Button
            disabled={!online || busy}
            onClick={onConfigure}
            size="compact"
            tone="secondary"
          >
            <Icon icon={Settings01Icon} size={13} />
            {t(pluginsMessages.configureButton)}
          </Button>
        ) : null}
        <button
          aria-label={t(pluginsMessages.uninstallAria, { name: harness.name })}
          className="inline-flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-accent hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50"
          data-voice-risk="confirm"
          disabled={!online || busy}
          onClick={onUninstall}
          type="button"
        >
          <Icon icon={Delete02Icon} size={15} />
        </button>
        <input
          aria-label={t(pluginsMessages.enableAria, { name: harness.name })}
          checked={harness.enabled}
          className="agent-connector-switch"
          disabled={!online || busy}
          onChange={(event) => onToggle(event.target.checked)}
          role="switch"
          type="checkbox"
        />
      </div>
    </div>
  );
}
