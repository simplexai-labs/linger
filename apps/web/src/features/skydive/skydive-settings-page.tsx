import { Alert02Icon, ArrowRight01Icon } from "@hugeicons/core-free-icons";
import { QueryClientContext } from "@tanstack/react-query";
import { useCallback, useContext, useEffect, useState } from "react";
import { Link, useParams } from "react-router";

import { buttonClassName } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Select, SelectItem } from "@/components/ui/select";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsSection,
} from "@/features/settings/settings-ui";
import { useOptionalTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import {
  getSkydiveDesktopBridge,
  isLocalModelRunnable,
  localModelKey,
  type SkydiveConfiguredModelSummary,
  type SkydivePermissionAction,
  type SkydivePermissionName,
  type SkydivePlatform,
  type SkydivePointerSpeedMode,
  type SkydiveStatus,
} from "./skydive-bridge";
import { SkydiveByokRow } from "./skydive-byok-section";
import { SkydiveLocalModelsRow } from "./skydive-local-vision-section";
import { SkydivePermissionsSection } from "./skydive-permissions-section";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import { SkydiveShortcutRow } from "./skydive-shortcut-row";
import { SkydiveVoiceSection } from "./skydive-voice-section";

function resolveVisionModelSelection(status: SkydiveStatus | null) {
  const configuredByok: SkydiveConfiguredModelSummary | undefined =
    status?.configuredByok ??
    (status?.activeModel?.source === "byok" ? status.activeModel : undefined);
  const configuredLocalModels: readonly SkydiveConfiguredModelSummary[] =
    status?.configuredLocalVisionModels &&
    status.configuredLocalVisionModels.length > 0
      ? status.configuredLocalVisionModels
      : status?.configuredLocalVision
        ? [status.configuredLocalVision]
        : status?.activeModel?.source === "local-downloaded"
          ? [status.activeModel]
          : [];
  const rawConfiguredLocal =
    status?.configuredLocalVision ?? configuredLocalModels[0];
  const activeRunningLocal =
    status?.activeModel?.source === "local-downloaded"
      ? (configuredLocalModels.find(
          (item) =>
            isLocalModelRunnable(item) &&
            item.model === status.activeModel!.model &&
            item.baseUrl === status.activeModel!.baseUrl &&
            (!status.selectedLocalModelId ||
              localModelKey(item) === status.selectedLocalModelId),
        ) ??
        configuredLocalModels.find(
          (item) =>
            isLocalModelRunnable(item) &&
            item.model === status.activeModel!.model &&
            item.baseUrl === status.activeModel!.baseUrl,
        ))
      : undefined;
  const firstRunnableLocal = configuredLocalModels.find(isLocalModelRunnable);
  const configuredLocal =
    activeRunningLocal ??
    (isLocalModelRunnable(rawConfiguredLocal)
      ? rawConfiguredLocal
      : (firstRunnableLocal ?? rawConfiguredLocal));
  const configuredLocalRunnable = isLocalModelRunnable(configuredLocal);
  const activeSource: "byok" | "local-downloaded" | undefined =
    status?.activeModel?.source ??
    (status?.modelSource === "local-downloaded"
      ? configuredLocalRunnable
        ? "local-downloaded"
        : undefined
      : configuredByok
        ? "byok"
        : undefined);
  const activeLocalKey =
    activeSource === "local-downloaded" &&
    configuredLocalRunnable &&
    configuredLocal
      ? localModelKey(configuredLocal)
      : undefined;

  return {
    activeLocalKey,
    activeSource,
    configuredByok,
    configuredLocal,
    configuredLocalModels,
  };
}

function SkydiveModelCallout({
  localVisionInstalled,
  modelsHref,
}: {
  localVisionInstalled: boolean;
  modelsHref: string;
}) {
  const t = useT();
  return (
    <div
      className="flex flex-wrap items-center justify-between gap-3 rounded-2xl bg-app-surface-soft px-4 py-2.5"
      data-skydive-model-callout=""
      role="status"
    >
      <div className="flex min-w-0 flex-1 items-center gap-2.5">
        <span
          aria-hidden="true"
          className="flex size-6 shrink-0 items-center justify-center rounded-full bg-[var(--app-status-warning-surface)] text-app-warning"
        >
          <Icon icon={Alert02Icon} size={13} />
        </span>
        <p className="min-w-0 text-sm font-medium text-foreground">
          {t(
            localVisionInstalled
              ? m.modelRequiredLocalTitle
              : m.modelRequiredTitle,
          )}
        </p>
      </div>
      <Link
        className={buttonClassName({
          className: "shrink-0",
          size: "compact",
          tone: "surface",
        })}
        to={modelsHref}
      >
        <span>{t(m.modelRequiredOpenModels)}</span>
        <Icon icon={ArrowRight01Icon} size={13} />
      </Link>
    </div>
  );
}

function SkydivePreferencesSection({
  busy,
  onSavePointerSpeed,
  onSaveShortcut,
  platform,
  status,
}: {
  busy: boolean;
  onSavePointerSpeed: (value: SkydivePointerSpeedMode) => void;
  onSaveShortcut: (nextShortcut: string) => void;
  platform: SkydivePlatform;
  status: SkydiveStatus;
}) {
  const t = useT();
  const pointerSpeedMode: SkydivePointerSpeedMode =
    status.pointerSpeedMode ?? "balanced";
  return (
    <SettingsSection title={t(m.interactionSectionTitle)}>
      <SettingsCard>
        <SkydiveShortcutRow
          busy={busy}
          capabilities={status.capabilities}
          companionConnected={status.companionConnected}
          onSaveShortcut={onSaveShortcut}
          platform={platform}
          running={status.running}
          shortcut={status.launcherShortcut}
        />

        <SettingRow label={t(m.mouseSpeedLabel)}>
          <div className="min-w-0">
            <Select
              align="right"
              aria-label={t(m.mouseSpeedLabel)}
              disabled={busy}
              onValueChange={(value) => {
                if (
                  value === "deliberate" ||
                  value === "balanced" ||
                  value === "fast"
                ) {
                  onSavePointerSpeed(value);
                }
              }}
              value={pointerSpeedMode}
              variant="pill"
            >
              <SelectItem value="deliberate">
                {t(m.mouseSpeedDeliberate)}
              </SelectItem>
              <SelectItem value="balanced">
                {t(m.mouseSpeedBalanced)}
              </SelectItem>
              <SelectItem value="fast">{t(m.mouseSpeedFast)}</SelectItem>
            </Select>
          </div>
        </SettingRow>
      </SettingsCard>
    </SettingsSection>
  );
}

export function SkydiveSettingsPage() {
  const t = useT();
  const { tenantId = "" } = useParams();
  const teamHubRuntime = useOptionalTeamHubRuntime();
  const queryClient = useContext(QueryClientContext);
  const canInlineConfig = Boolean(teamHubRuntime && tenantId && queryClient);
  const {
    bridge,
    permissions: permissionsBridge,
    platform: shellPlatform,
  } = getSkydiveDesktopBridge();
  const [status, setStatus] = useState<SkydiveStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const refreshBridgeStatus = useCallback(() => {
    if (!bridge) return;
    void bridge
      .getStatus()
      .then((next) => setStatus(next))
      .catch(() => undefined);
  }, [bridge]);

  useEffect(() => {
    if (!bridge) return;
    let active = true;
    const fetchStatus = () => {
      void bridge
        .getStatus()
        .then((next) => {
          if (active) setStatus(next);
        })
        .catch((err: unknown) => {
          if (active)
            setError(err instanceof Error ? err.message : String(err));
        });
    };
    fetchStatus();
    const off = bridge.onStatus((next) => {
      if (active) setStatus(next);
    });
    window.addEventListener("focus", fetchStatus);
    return () => {
      active = false;
      off();
      window.removeEventListener("focus", fetchStatus);
    };
  }, [bridge]);

  const runAction = useCallback(
    async (fn: () => Promise<SkydiveStatus>): Promise<boolean> => {
      setBusy(true);
      setError(null);
      try {
        setStatus(await fn());
        return true;
      } catch (err: unknown) {
        setError(err instanceof Error ? err.message : String(err));
        return false;
      } finally {
        setBusy(false);
      }
    },
    [],
  );

  const runPermissionRequest = useCallback(
    (permission: SkydivePermissionName, action: SkydivePermissionAction) => {
      if (!bridge) return;
      setBusy(true);
      setError(null);
      void bridge
        .requestPermission(permission, action)
        .then((nextPermissions) => {
          setStatus((prev) =>
            prev ? { ...prev, permissions: nextPermissions } : prev,
          );
        })
        .catch((err: unknown) => {
          setError(err instanceof Error ? err.message : String(err));
        })
        .finally(() => setBusy(false));
    },
    [bridge],
  );

  if (!bridge) {
    return (
      <SettingsPage title={t(m.title)}>
        <SettingsCard
          className="px-4 py-6 text-sm text-muted-foreground"
          divided={false}
        >
          {t(m.desktopOnly)}
        </SettingsCard>
      </SettingsPage>
    );
  }

  const platform: SkydivePlatform =
    status?.platform ?? shellPlatform ?? "darwin";
  const {
    activeLocalKey,
    activeSource,
    configuredByok,
    configuredLocal,
    configuredLocalModels,
  } = resolveVisionModelSelection(status);
  const modelNotConfigured = Boolean(
    status?.available && status.modelStatus === "MODEL_NOT_CONFIGURED",
  );
  const localVisionInstalled = Boolean(
    status?.localVisionAvailable || configuredLocalModels.length > 0,
  );
  const modelsHref = tenantId ? `/t/${tenantId}/settings/models` : "../models";
  const voiceHref = tenantId ? `/t/${tenantId}/settings/voice` : "../voice";

  return (
    <SettingsPage title={t(m.title)}>
      {error ? <FormFeedback tone="danger">{error}</FormFeedback> : null}

      {status && !status.available ? (
        <SettingsCard
          className="px-4 py-6 text-sm text-muted-foreground"
          divided={false}
        >
          {t(m.bundleUnavailable)}
        </SettingsCard>
      ) : null}

      {status ? (
        <>
          <SettingsSection
            actions={
              <Link
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
                to={modelsHref}
              >
                <span>{t(m.openModels)}</span>
                <Icon icon={ArrowRight01Icon} size={13} />
              </Link>
            }
            title={t(m.modelSectionTitle)}
          >
            {modelNotConfigured ? (
              <SkydiveModelCallout
                localVisionInstalled={localVisionInstalled}
                modelsHref={modelsHref}
              />
            ) : null}

            <SettingsCard>
              <SkydiveByokRow
                active={activeSource === "byok"}
                busy={busy}
                configuredByok={configuredByok}
                modelsByokConfigured={Boolean(status.modelsByokConfigured)}
                onResetOverride={() =>
                  runAction(() =>
                    bridge.updatePreferences({ byokOverride: null }),
                  )
                }
                onSaveOverride={(patch) =>
                  runAction(() =>
                    bridge.updatePreferences({
                      byokOverride: patch,
                      modelSource: "byok",
                    }),
                  )
                }
                onSelect={() => {
                  void runAction(() =>
                    bridge.updatePreferences({ modelSource: "byok" }),
                  );
                }}
              />

              <SkydiveLocalModelsRow
                activeLocalKey={activeLocalKey}
                activeSource={activeSource}
                busy={busy}
                canInlineConfig={canInlineConfig}
                configuredLocal={configuredLocal}
                configuredLocalModels={configuredLocalModels}
                modelsHref={modelsHref}
                onConfigChanged={refreshBridgeStatus}
                onSelectLocalModel={(localModelId) => {
                  void runAction(() =>
                    bridge.updatePreferences({
                      modelSource: "local-downloaded",
                      localModelId,
                    }),
                  );
                }}
                tenantId={tenantId}
              />
            </SettingsCard>
          </SettingsSection>

          <SkydiveVoiceSection
            busy={busy}
            canInlineConfig={canInlineConfig}
            onConfigChanged={refreshBridgeStatus}
            onSetSpeechEnabled={(enabled) =>
              runAction(() =>
                bridge.updatePreferences({ speechEnabled: enabled }),
              )
            }
            onSetSpokenReplies={(enabled) =>
              runAction(() =>
                bridge.updatePreferences({ spokenRepliesEnabled: enabled }),
              )
            }
            status={status}
            tenantId={tenantId}
            voiceHref={voiceHref}
          />

          <SkydivePreferencesSection
            busy={busy}
            onSavePointerSpeed={(value) => {
              void runAction(() =>
                bridge.updatePreferences({ pointerSpeedMode: value }),
              );
            }}
            onSaveShortcut={(nextShortcut) => {
              void runAction(() =>
                bridge.updatePreferences({ launcherShortcut: nextShortcut }),
              );
            }}
            platform={platform}
            status={status}
          />

          <SkydivePermissionsSection
            busy={busy}
            onRequestPermission={runPermissionRequest}
            permissionsBridge={permissionsBridge}
            platform={platform}
            status={status}
          />

          {status.lastError ? (
            <FormFeedback tone="warning">
              {t(m.runtimeStatusError, { error: status.lastError })}
            </FormFeedback>
          ) : null}
        </>
      ) : null}
    </SettingsPage>
  );
}
