import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Skeleton } from "@/components/ui/skeleton";
import { SettingsStatusBadge } from "@/features/settings/settings-ui";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalSpeechModel,
  TeamHubVoiceSettings,
} from "@/features/teamhub/teamhub-types";
import {
  actOnLocalComputerSpeech,
  activateLocalSpeechModel,
  DEFAULT_VOICE_SETTINGS,
  localSpeechQueryKey,
  localSpeechQueryOptions,
  refreshVoiceMediaPolicy,
  visibleLocalSpeechModels,
  voiceSettingsQueryKey,
  voiceSettingsQueryOptions,
} from "@/features/voice-settings/voice-settings-queries";
import { voiceSettingsMessages as vm } from "@/features/voice-settings/voice-settings.messages";
import { useT } from "@/i18n/use-translation";

import type { SkydiveStatus } from "./skydive-bridge";
import {
  isDownloadedModelState,
  useSkydiveComputerTarget,
} from "./skydive-computer-target";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import {
  SkydiveCollapsibleRow,
  SkydiveRadioOptionRow,
  SkydiveSettingsLinkCard,
} from "./skydive-shared-ui";

function FallbackSttPanel({
  busy,
  onSetSpeechEnabled,
  speechEnabled,
  sttModel,
  sttRunning,
  voiceHref,
}: {
  busy: boolean;
  onSetSpeechEnabled: (enabled: boolean) => Promise<boolean>;
  speechEnabled: boolean;
  sttModel?: string;
  sttRunning: boolean;
  voiceHref: string;
}) {
  const t = useT();
  if (!sttModel) {
    return (
      <SkydiveSettingsLinkCard
        dataAttr="stt"
        label={t(m.openVoiceSettings)}
        to={voiceHref}
      />
    );
  }
  return (
    <div className="space-y-2.5" data-skydive-inline-stt="">
      <div
        aria-label={t(m.voiceSttRowLabel)}
        className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
        role="radiogroup"
      >
        <SkydiveRadioOptionRow
          checked={!speechEnabled}
          disabled={busy}
          label={t(m.voiceTtsOffTitle)}
          onSelect={() => {
            void onSetSpeechEnabled(false);
          }}
        />
        <SkydiveRadioOptionRow
          badge={
            speechEnabled
              ? sttRunning
                ? t(m.voiceSttInUse)
                : t(m.voiceStandby)
              : undefined
          }
          checked={speechEnabled}
          disabled={busy}
          label={sttModel}
          onSelect={() => {
            void onSetSpeechEnabled(true);
          }}
        />
      </div>
    </div>
  );
}

function InlineDownloadedSttPanel({
  busy,
  fallbackSttModel,
  onConfigChanged,
  onSetSpeechEnabled,
  speechEnabled,
  sttRunning,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  fallbackSttModel?: string;
  onConfigChanged: () => void;
  onSetSpeechEnabled: (enabled: boolean) => Promise<boolean>;
  speechEnabled: boolean;
  sttRunning: boolean;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const {
    computer,
    computerId,
    isPending: computersPending,
  } = useSkydiveComputerTarget(tenantId);

  const settingsQuery = useQuery(voiceSettingsQueryOptions(client, tenantId));
  const settings: TeamHubVoiceSettings =
    settingsQuery.data ?? DEFAULT_VOICE_SETTINGS;
  const speechQuery = useQuery({
    ...localSpeechQueryOptions(client, tenantId, computerId ?? ""),
    enabled: Boolean(computerId),
  });

  const [actionError, setActionError] = useState<string | null>(null);
  const invalidateStt = () => {
    void queryClient.invalidateQueries({
      queryKey: voiceSettingsQueryKey(tenantId),
    });
    if (computerId) {
      void queryClient.invalidateQueries({
        queryKey: localSpeechQueryKey(tenantId, computerId),
      });
    }
    void refreshVoiceMediaPolicy(client, tenantId);
    onConfigChanged();
  };

  const selectLocalMutation = useMutation({
    mutationFn: async (model: TeamHubLocalSpeechModel) => {
      if (!computerId) throw new Error("Computer unavailable");
      await activateLocalSpeechModel(
        client,
        tenantId,
        computerId,
        model.id,
        queryClient,
      );
      await onSetSpeechEnabled(true);
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: invalidateStt,
  });

  const loadLocalMutation = useMutation({
    mutationFn: async (modelId: string) => {
      if (!computerId) throw new Error("Computer unavailable");
      await actOnLocalComputerSpeech(client, tenantId, computerId, {
        action: "load",
        model_id: modelId,
        use_gpu: settings.use_gpu,
      });
      await onSetSpeechEnabled(true);
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: invalidateStt,
  });

  if (
    settingsQuery.isPending ||
    computersPending ||
    (Boolean(computerId) && speechQuery.isPending)
  ) {
    return (
      <div className="space-y-2" data-skydive-inline-stt-loading="">
        <Skeleton className="h-10 w-full rounded-lg" />
      </div>
    );
  }

  const allLocalModels = speechQuery.data?.available
    ? visibleLocalSpeechModels(speechQuery.data.models)
    : [];
  const downloadedModels = allLocalModels.filter((model) =>
    isDownloadedModelState(model.state),
  );

  if (downloadedModels.length === 0) {
    return (
      <FallbackSttPanel
        busy={busy}
        onSetSpeechEnabled={onSetSpeechEnabled}
        speechEnabled={speechEnabled}
        sttModel={fallbackSttModel}
        sttRunning={sttRunning}
        voiceHref={voiceHref}
      />
    );
  }

  const sttOffline =
    computer?.status === "offline" ||
    speechQuery.data?.computer.status === "offline";
  const canSelectLocalStt = Boolean(
    computerId && !sttOffline && speechQuery.data?.viewer_is_owner,
  );
  const canManageLocalStt = Boolean(
    canSelectLocalStt && !speechQuery.data?.remote,
  );
  const activeLocalModelId = speechEnabled
    ? (fallbackSttModel ??
      speechQuery.data?.config?.model_id ??
      downloadedModels.find((item) => item.active)?.id ??
      downloadedModels[0]?.id)
    : undefined;
  const isBusy =
    busy || selectLocalMutation.isPending || loadLocalMutation.isPending;

  return (
    <div className="space-y-3" data-skydive-inline-stt="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      <div
        aria-label={t(m.voiceSttRowLabel)}
        className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
        role="radiogroup"
      >
        <SkydiveRadioOptionRow
          checked={!speechEnabled}
          disabled={isBusy}
          label={t(m.voiceTtsOffTitle)}
          onSelect={() => {
            void onSetSpeechEnabled(false);
          }}
        />
        {downloadedModels.map((model) => {
          const checked = speechEnabled && activeLocalModelId === model.id;
          const needsLoad =
            checked && model.state === "idle" && canManageLocalStt;
          return (
            <div className="flex items-center" key={model.id}>
              <div className="min-w-0 flex-1">
                <SkydiveRadioOptionRow
                  badge={
                    checked && model.state === "loaded"
                      ? sttRunning
                        ? t(m.voiceSttInUse)
                        : t(m.voiceStandby)
                      : checked && model.state === "loading"
                        ? t(m.inlineLocalLoading)
                        : checked && !needsLoad
                          ? t(m.voiceStandby)
                          : undefined
                  }
                  checked={checked}
                  disabled={isBusy || !canSelectLocalStt}
                  label={model.name || model.id}
                  onSelect={() => selectLocalMutation.mutate(model)}
                />
              </div>
              {needsLoad ? (
                <div className="shrink-0 pr-3">
                  <Button
                    disabled={isBusy}
                    loading={loadLocalMutation.isPending}
                    onClick={() => loadLocalMutation.mutate(model.id)}
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.inlineLocalLoad)}
                  </Button>
                </div>
              ) : null}
            </div>
          );
        })}
      </div>
    </div>
  );
}

export function SkydiveSttRow({
  busy,
  canInlineConfig,
  onConfigChanged,
  onSetSpeechEnabled,
  status,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  canInlineConfig: boolean;
  onConfigChanged: () => void;
  onSetSpeechEnabled: (enabled: boolean) => Promise<boolean>;
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const diskVoice = status.configuredVoice;
  const sttRunning = diskVoice ? diskVoice.sttRunning : status.speechReady;
  const sttModel = diskVoice?.sttModel;
  const sttInstalled = Boolean(
    sttModel ||
    sttRunning ||
    (diskVoice ? diskVoice.sttInstalled : status.speechInstalled) ||
    (diskVoice?.installedSttModels?.length ?? 0) > 0,
  );
  const sttBadgeLabel = !sttInstalled
    ? t(m.modelNotConfigured)
    : !status.speechEnabled
      ? t(m.voiceTtsOffBadge)
      : sttRunning
        ? t(m.voiceReady)
        : t(m.voiceStandby);

  return (
    <SkydiveCollapsibleRow
      actions={(expanded) => (
        <>
          <SettingsStatusBadge tone="neutral">
            {sttBadgeLabel}
          </SettingsStatusBadge>
          {!sttInstalled && !expanded ? (
            <span className="text-xs font-medium text-foreground">
              {t(m.configureInModels)}
            </span>
          ) : null}
        </>
      )}
      label={t(m.voiceSttRowLabel)}
      minHeaderHeight="min-h-8"
      subtitle={
        sttInstalled && sttModel ? (
          <span className="mt-0.5 block max-w-full truncate font-mono text-xs text-muted-foreground">
            {sttModel}
          </span>
        ) : undefined
      }
    >
      {canInlineConfig ? (
        <InlineDownloadedSttPanel
          busy={busy}
          fallbackSttModel={sttModel}
          onConfigChanged={onConfigChanged}
          onSetSpeechEnabled={onSetSpeechEnabled}
          speechEnabled={status.speechEnabled}
          sttRunning={sttRunning}
          tenantId={tenantId}
          voiceHref={voiceHref}
        />
      ) : (
        <FallbackSttPanel
          busy={busy}
          onSetSpeechEnabled={onSetSpeechEnabled}
          speechEnabled={status.speechEnabled}
          sttModel={sttModel}
          sttRunning={sttRunning}
          voiceHref={voiceHref}
        />
      )}
    </SkydiveCollapsibleRow>
  );
}
