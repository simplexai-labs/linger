import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Select, SelectItem } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import {
  SettingRow,
  SettingsCard,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalTtsModel,
  TeamHubVoiceSettings,
} from "@/features/teamhub/teamhub-types";
import {
  DEFAULT_VOICE_SETTINGS,
  localTtsQueryKey,
  refreshVoiceMediaPolicy,
  updateVoiceSettings,
  voiceSettingsQueryKey,
  voiceSettingsQueryOptions,
} from "@/features/voice-settings/voice-settings-queries";
import { voiceSettingsMessages as vm } from "@/features/voice-settings/voice-settings.messages";
import {
  formatTtsVoiceLabel,
  resolveSelectedTtsModel,
  sortLocalTtsVoices,
} from "@/features/voice-settings/voice-tts-copy";
import {
  actOnLocalComputerTts,
  configureLocalComputerTts,
  localTtsQueryOptions,
  sortLocalTtsModels,
} from "@/features/voice-settings/voice-tts-queries";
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

function FallbackTtsPanel({
  activeTtsModel,
  busy,
  hasMultipleInstalled,
  onSetSpokenReplies,
  spokenRepliesEnabled,
  ttsRunning,
  voiceHref,
}: {
  activeTtsModel?: string;
  busy: boolean;
  hasMultipleInstalled: boolean;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  spokenRepliesEnabled: boolean;
  ttsRunning: boolean;
  voiceHref: string;
}) {
  const t = useT();
  if (!activeTtsModel) {
    return (
      <SkydiveSettingsLinkCard
        dataAttr="tts"
        label={t(m.openVoiceSettings)}
        to={voiceHref}
      />
    );
  }
  return (
    <div className="space-y-2.5" data-skydive-inline-tts="">
      <div
        aria-label={t(m.voiceTtsRowLabel)}
        className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
        role="radiogroup"
      >
        <SkydiveRadioOptionRow
          checked={!spokenRepliesEnabled}
          disabled={busy}
          label={t(m.voiceTtsOffTitle)}
          onSelect={() => {
            void onSetSpokenReplies(false);
          }}
        />
        <SkydiveRadioOptionRow
          badge={
            spokenRepliesEnabled
              ? ttsRunning
                ? t(m.voiceSttInUse)
                : t(m.voiceStandby)
              : undefined
          }
          checked={spokenRepliesEnabled}
          disabled={busy}
          label={activeTtsModel}
          onSelect={() => {
            void onSetSpokenReplies(true);
          }}
        />
      </div>
      {hasMultipleInstalled ? (
        <SkydiveSettingsLinkCard
          label={t(m.openVoiceSettings)}
          to={voiceHref}
        />
      ) : null}
    </div>
  );
}

function TtsVoiceSelect({
  activeVoiceId,
  disabled,
  onSelectVoice,
  voices,
}: {
  activeVoiceId: string;
  disabled: boolean;
  onSelectVoice: (voiceId: string) => void;
  voices: ReturnType<typeof sortLocalTtsVoices>;
}) {
  const t = useT();
  if (voices.length === 0) return null;
  return (
    <SettingsCard>
      <SettingRow label={t(m.voiceTtsVoiceLabel)}>
        <div className="min-w-0 sm:max-w-56">
          <Select
            align="right"
            aria-label={t(m.voiceTtsVoiceLabel)}
            disabled={disabled}
            onValueChange={(nextVoice) => {
              if (nextVoice !== activeVoiceId) onSelectVoice(nextVoice);
            }}
            value={activeVoiceId}
            variant="pill"
          >
            {voices.map((voice) => (
              <SelectItem key={voice.id} value={voice.id}>
                {formatTtsVoiceLabel(voice)}
              </SelectItem>
            ))}
          </Select>
        </div>
      </SettingRow>
    </SettingsCard>
  );
}

function InlineDownloadedTtsPanel({
  activeTtsModel,
  busy,
  hasMultipleInstalled,
  onConfigChanged,
  onSetSpokenReplies,
  spokenRepliesEnabled,
  tenantId,
  ttsRunning,
  voiceHref,
}: {
  activeTtsModel?: string;
  busy: boolean;
  hasMultipleInstalled: boolean;
  onConfigChanged: () => void;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  spokenRepliesEnabled: boolean;
  tenantId: string;
  ttsRunning: boolean;
  voiceHref: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const settingsQuery = useQuery(voiceSettingsQueryOptions(client, tenantId));
  const settings: TeamHubVoiceSettings =
    settingsQuery.data ?? DEFAULT_VOICE_SETTINGS;
  const {
    computer,
    computerId,
    isPending: computersPending,
  } = useSkydiveComputerTarget(tenantId);

  const ttsQuery = useQuery({
    ...localTtsQueryOptions(client, tenantId, computerId ?? ""),
    enabled: Boolean(computerId),
  });

  const [actionError, setActionError] = useState<string | null>(null);
  const ttsOffline =
    computer?.status === "offline" ||
    ttsQuery.data?.computer.status === "offline";
  const canManageLocalTts = Boolean(
    computerId &&
    !ttsOffline &&
    ttsQuery.data?.viewer_is_owner &&
    !ttsQuery.data?.remote,
  );

  const invalidateTts = () => {
    if (computerId) {
      void queryClient.invalidateQueries({
        queryKey: localTtsQueryKey(tenantId, computerId),
      });
    }
    void refreshVoiceMediaPolicy(client, tenantId);
    onConfigChanged();
  };

  const selectTtsMutation = useMutation({
    mutationFn: async (input: {
      readonly model: TeamHubLocalTtsModel;
      readonly voice: string | null;
    }) => {
      const updated = await updateVoiceSettings(client, tenantId, {
        ...(computerId ? { local_computer_id: computerId } : {}),
        tts_engine: "local",
        tts_model_id: input.model.id,
        tts_voice: input.voice,
      });
      queryClient.setQueryData(voiceSettingsQueryKey(tenantId), updated);
      await onSetSpokenReplies(true);
      if (canManageLocalTts && computerId) {
        await configureLocalComputerTts(
          client,
          tenantId,
          computerId,
          updated,
        ).catch(() => undefined);
        if (input.model.state === "idle") {
          await actOnLocalComputerTts(client, tenantId, computerId, {
            action: "load",
            model_id: input.model.id,
            use_gpu: updated.use_gpu,
          });
        }
      }
      return updated;
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: invalidateTts,
  });

  const loadTtsMutation = useMutation({
    mutationFn: async (modelId: string) => {
      if (!canManageLocalTts || !computerId) {
        throw new Error("Computer unavailable");
      }
      await actOnLocalComputerTts(client, tenantId, computerId, {
        action: "load",
        model_id: modelId,
        use_gpu: settings.use_gpu,
      });
      await onSetSpokenReplies(true);
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: invalidateTts,
  });

  const selectVoiceMutation = useMutation({
    mutationFn: async (input: {
      readonly modelId: string;
      readonly voice: string;
    }) => {
      const updated = await updateVoiceSettings(client, tenantId, {
        ...(computerId ? { local_computer_id: computerId } : {}),
        tts_engine: "local",
        tts_model_id: input.modelId,
        tts_voice: input.voice,
      });
      queryClient.setQueryData(voiceSettingsQueryKey(tenantId), updated);
      if (canManageLocalTts && computerId) {
        await configureLocalComputerTts(
          client,
          tenantId,
          computerId,
          updated,
        ).catch(() => undefined);
      }
      return updated;
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: invalidateTts,
  });

  if (
    settingsQuery.isPending ||
    computersPending ||
    (Boolean(computerId) && ttsQuery.isPending)
  ) {
    return (
      <div className="space-y-2" data-skydive-inline-tts-loading="">
        <Skeleton className="h-10 w-full rounded-lg" />
      </div>
    );
  }

  const allModels = sortLocalTtsModels(
    ttsQuery.data?.available ? ttsQuery.data.models : [],
  );
  const downloadedModels = allModels.filter((model) =>
    isDownloadedModelState(model.state),
  );
  const isBusy =
    busy ||
    selectTtsMutation.isPending ||
    loadTtsMutation.isPending ||
    selectVoiceMutation.isPending;

  if (downloadedModels.length === 0) {
    return (
      <FallbackTtsPanel
        activeTtsModel={activeTtsModel}
        busy={isBusy}
        hasMultipleInstalled={hasMultipleInstalled}
        onSetSpokenReplies={onSetSpokenReplies}
        spokenRepliesEnabled={spokenRepliesEnabled}
        ttsRunning={ttsRunning}
        voiceHref={voiceHref}
      />
    );
  }

  const selectedModel = resolveSelectedTtsModel(
    downloadedModels,
    activeTtsModel ?? settings.tts_model_id,
  );
  const activeVoices = sortLocalTtsVoices(selectedModel?.voices ?? []);
  const activeVoiceId =
    settings.tts_voice &&
    activeVoices.some((voice) => voice.id === settings.tts_voice)
      ? settings.tts_voice
      : (activeVoices[0]?.id ?? selectedModel?.default_voice ?? "");
  const canSelectLocalTts = Boolean(
    computerId && !ttsOffline && ttsQuery.data?.viewer_is_owner,
  );

  return (
    <div className="space-y-3" data-skydive-inline-tts="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      <div
        aria-label={t(m.voiceTtsRowLabel)}
        className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
        role="radiogroup"
      >
        <SkydiveRadioOptionRow
          checked={!spokenRepliesEnabled}
          disabled={isBusy}
          label={t(m.voiceTtsOffTitle)}
          onSelect={() => {
            void onSetSpokenReplies(false);
          }}
        />
        {downloadedModels.map((model) => {
          const checked =
            spokenRepliesEnabled && selectedModel?.id === model.id;
          const needsLoad =
            checked && model.state === "idle" && canManageLocalTts;
          return (
            <div className="flex items-center" key={model.id}>
              <div className="min-w-0 flex-1">
                <SkydiveRadioOptionRow
                  badge={
                    checked && model.state === "loaded"
                      ? t(m.voiceSttInUse)
                      : checked && model.state === "loading"
                        ? t(m.inlineLocalLoading)
                        : checked && !needsLoad
                          ? t(m.voiceStandby)
                          : undefined
                  }
                  checked={checked}
                  disabled={isBusy || !canSelectLocalTts}
                  label={model.name || model.id}
                  onSelect={() => {
                    const nextVoice =
                      (settings.tts_model_id === model.id &&
                        settings.tts_voice) ||
                      sortLocalTtsVoices(model.voices ?? [])[0]?.id ||
                      model.default_voice ||
                      null;
                    selectTtsMutation.mutate({ model, voice: nextVoice });
                  }}
                />
              </div>
              {needsLoad ? (
                <div className="shrink-0 pr-3">
                  <Button
                    disabled={isBusy}
                    loading={loadTtsMutation.isPending}
                    onClick={() => loadTtsMutation.mutate(model.id)}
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

      {spokenRepliesEnabled && selectedModel ? (
        <TtsVoiceSelect
          activeVoiceId={activeVoiceId}
          disabled={isBusy || !canSelectLocalTts}
          onSelectVoice={(voice) =>
            selectVoiceMutation.mutate({ modelId: selectedModel.id, voice })
          }
          voices={activeVoices}
        />
      ) : null}
    </div>
  );
}

export function SkydiveTtsRow({
  busy,
  canInlineConfig,
  onConfigChanged,
  onSetSpokenReplies,
  status,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  canInlineConfig: boolean;
  onConfigChanged: () => void;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const diskVoice = status.configuredVoice;
  const ttsModel = diskVoice?.ttsModel;
  const installedTtsCount = diskVoice?.installedTtsModels?.length ?? 0;
  const ttsInstalled = Boolean(
    ttsModel || diskVoice?.ttsInstalled || installedTtsCount > 0,
  );
  const ttsRunning = Boolean(diskVoice?.ttsRunning);
  const spokenRepliesPref = status.spokenRepliesEnabled !== false;
  // Pinned linger-skydive v0.3.6 only activates TTS while local speech input
  // is running; keep UI badges truthful to both user preference and sidecar readiness.
  const ttsBadgeLabel = !ttsInstalled
    ? t(m.modelNotConfigured)
    : !status.speechReady
      ? t(m.voiceTtsRequiresStt)
      : !spokenRepliesPref
        ? t(m.voiceTtsOffBadge)
        : ttsRunning
          ? t(m.voiceTtsOnBadge)
          : t(m.voiceStandby);

  return (
    <SkydiveCollapsibleRow
      actions={(expanded) => (
        <>
          <SettingsStatusBadge tone="neutral">
            {ttsBadgeLabel}
          </SettingsStatusBadge>
          {!ttsInstalled && !expanded ? (
            <span className="text-xs font-medium text-foreground">
              {t(m.configureInModels)}
            </span>
          ) : null}
        </>
      )}
      label={t(m.voiceTtsRowLabel)}
      minHeaderHeight="min-h-8"
      subtitle={
        ttsInstalled && ttsModel ? (
          <span className="mt-0.5 block max-w-full truncate font-mono text-xs text-muted-foreground">
            {ttsModel}
          </span>
        ) : undefined
      }
    >
      {!ttsInstalled ? (
        <SkydiveSettingsLinkCard
          dataAttr="tts"
          label={t(m.openVoiceSettings)}
          to={voiceHref}
        />
      ) : !status.speechReady ? (
        <div className="space-y-2.5" data-skydive-inline-tts="">
          <p className="text-xs text-muted-foreground">
            {t(m.voiceTtsRequiresSttHint)}
          </p>
          <SkydiveSettingsLinkCard
            label={t(m.openVoiceSettings)}
            to={voiceHref}
          />
        </div>
      ) : canInlineConfig ? (
        <InlineDownloadedTtsPanel
          activeTtsModel={ttsModel}
          busy={busy}
          hasMultipleInstalled={installedTtsCount > 1}
          onConfigChanged={onConfigChanged}
          onSetSpokenReplies={onSetSpokenReplies}
          spokenRepliesEnabled={spokenRepliesPref}
          tenantId={tenantId}
          ttsRunning={ttsRunning}
          voiceHref={voiceHref}
        />
      ) : (
        <FallbackTtsPanel
          activeTtsModel={ttsModel}
          busy={busy}
          hasMultipleInstalled={installedTtsCount > 1}
          onSetSpokenReplies={onSetSpokenReplies}
          spokenRepliesEnabled={spokenRepliesPref}
          ttsRunning={ttsRunning}
          voiceHref={voiceHref}
        />
      )}
    </SkydiveCollapsibleRow>
  );
}
