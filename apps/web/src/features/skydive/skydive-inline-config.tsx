import {
  ArrowRight01Icon,
  ViewIcon,
  ViewOffIcon,
} from "@hugeicons/core-free-icons";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FormEvent,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Select, SelectItem } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { useDesktopComputer } from "@/features/local-computer/desktop-computer";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { ModelBrandIcon } from "@/features/local-models/local-model-brand-icon";
import {
  actionErrorCopy,
  modelErrorCopy,
} from "@/features/local-models/local-models-copy";
import {
  actOnLocalComputerModel,
  invalidateOfflineComputer,
  localModelActionMutationKey,
  localModelsQueryKey,
  localModelsQueryOptions,
  type LocalModel,
  type LocalModelActionInput,
} from "@/features/local-models/local-models-queries";
import {
  downloadStopped,
  modelBaseName,
  modelEntries,
} from "@/features/local-models/local-models-rules";
import { useVoiceMediaPolicy } from "@/features/rooms/voice-control/use-voice-media-policy";
import {
  cloudLiveSelection,
  cloudLiveStorageKey,
  readCloudLiveProvider,
  writeStorage,
} from "@/features/rooms/voice-control/voice-control-storage";
import {
  SettingRow,
  SettingsCard,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputer,
  TeamHubLocalSpeechModel,
  TeamHubLocalTtsModel,
  TeamHubVoiceSettings,
} from "@/features/teamhub/teamhub-types";
import {
  activateLocalSpeechModel,
  DEFAULT_VOICE_SETTINGS,
  localSpeechQueryKey,
  localSpeechQueryOptions,
  localTtsQueryKey,
  refreshVoiceMediaPolicy,
  updateVoiceSettings,
  visibleLocalSpeechModels,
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
import { cn } from "@/lib/cn";

import type {
  SkydiveByokOverridePatch,
  SkydiveConfiguredModelSummary,
} from "./skydive-settings-page";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

type ByokWireProtocol = "openai-chat" | "openai-responses" | "anthropic";

const BYOK_ENDPOINTS: Record<ByokWireProtocol, string> = {
  anthropic: "/messages",
  "openai-chat": "/chat/completions",
  "openai-responses": "/responses",
};

function defaultByokUrlValue(
  configuredByok: SkydiveConfiguredModelSummary | undefined,
): string {
  if (!configuredByok?.baseUrl) return "";
  const base = configuredByok.baseUrl.replace(/\/+$/, "");
  const ep = configuredByok.endpoint?.trim();
  if (!ep || !ep.startsWith("/")) return base;
  if (base.toLowerCase().endsWith(ep.toLowerCase())) return base;
  return `${base}${ep}`;
}

function inferProtocolFromUrl(
  rawUrl: string,
  fallback: ByokWireProtocol,
): ByokWireProtocol {
  const lower = rawUrl.trim().replace(/\/+$/, "").toLowerCase();
  if (lower.endsWith("/messages")) return "anthropic";
  if (lower.endsWith("/responses")) return "openai-responses";
  if (lower.endsWith("/chat/completions")) return "openai-chat";
  return fallback;
}

function parseEditableHttpUrl(rawUrl: string): URL | null {
  const trimmed = rawUrl.trim();
  if (!trimmed || /[\s?#\\]/.test(trimmed)) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      return null;
    }
    if (parsed.username || parsed.password || parsed.search || parsed.hash) {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

function sameOriginUrl(a: string | undefined, b: string | undefined): boolean {
  const ua = a ? parseEditableHttpUrl(a) : null;
  const ub = b ? parseEditableHttpUrl(b) : null;
  return Boolean(ua && ub && ua.origin === ub.origin);
}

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

function useSkydiveComputerTarget(tenantId: string) {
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

function isVisionLocalModel(model: LocalModel): boolean {
  return (
    model.vision === true ||
    Boolean(model.capabilities?.some((cap) => cap === "vision"))
  );
}

function matchesActiveLocalKey(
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

function isDownloadedModelState(state: string): boolean {
  return state === "loaded" || state === "idle" || state === "loading";
}

function RadioOptionRow({
  badge,
  checked,
  disabled,
  label,
  onSelect,
}: {
  badge?: string;
  checked: boolean;
  disabled?: boolean;
  label: string;
  onSelect: () => void;
}) {
  return (
    <button
      aria-checked={checked}
      className="flex w-full cursor-pointer items-center justify-between gap-3 px-3.5 py-2.5 text-left transition-colors hover:bg-muted/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default disabled:opacity-60"
      disabled={disabled}
      onClick={() => {
        if (!checked) onSelect();
      }}
      role="radio"
      type="button"
    >
      <span className="flex min-w-0 flex-1 items-center gap-3">
        <span
          aria-hidden="true"
          className={cn(
            "size-4 shrink-0 rounded-full transition-[border-width,border-color] duration-150 motion-reduce:transition-none",
            checked
              ? "border-[5px] border-primary"
              : "border-[1.5px] border-border",
          )}
        />
        <span className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">
          {label}
        </span>
      </span>
      {badge ? (
        <span className="inline-flex shrink-0 items-center gap-1.5 text-xs font-medium text-app-success">
          <span
            aria-hidden="true"
            className="size-1.5 rounded-full bg-app-success"
          />
          {badge}
        </span>
      ) : null}
    </button>
  );
}

/**
 * Decoupled Skydive-only BYOK form.
 * Pre-populates from `configuredByok` (which inherits Settings -> Models by default)
 * and persists edits strictly to Skydive prefs without mutating Settings -> Models.
 */
export function SkydiveInlineByokForm({
  active,
  busy,
  configuredByok,
  modelsByokConfigured,
  onResetOverride,
  onSaveOverride,
}: {
  active: boolean;
  busy: boolean;
  configuredByok?: SkydiveConfiguredModelSummary;
  modelsByokConfigured: boolean;
  onResetOverride: () => Promise<boolean>;
  onSaveOverride: (patch: SkydiveByokOverridePatch) => Promise<boolean>;
}) {
  const t = useT();
  const ids = useId();
  const initialProtocol: ByokWireProtocol =
    configuredByok?.protocol ??
    (configuredByok?.provider === "anthropic" ? "anthropic" : "openai-chat");
  const initialUrl = defaultByokUrlValue(configuredByok);
  const initialModel = configuredByok?.model ?? "";
  const sourceSignature = `${configuredByok?.isOverride ? "1" : "0"}|${initialProtocol}|${initialUrl}|${initialModel}|${configuredByok?.apiKeySaved ? "1" : "0"}`;

  const [draftState, setDraftState] = useState<{
    readonly signature: string;
    readonly urlValue: string;
    readonly apiKey: string;
    readonly modelId: string;
    readonly protocol: ByokWireProtocol;
  } | null>(null);
  const [apiKeyVisible, setApiKeyVisible] = useState(false);

  const current =
    draftState?.signature === sourceSignature
      ? draftState
      : {
          signature: sourceSignature,
          urlValue: initialUrl,
          apiKey: "",
          modelId: initialModel,
          protocol: initialProtocol,
        };

  function updateDraft(
    patch: Partial<{
      urlValue: string;
      apiKey: string;
      modelId: string;
      protocol: ByokWireProtocol;
    }>,
  ) {
    setDraftState({
      ...current,
      ...patch,
      signature: sourceSignature,
    });
  }

  const parsedUrl = parseEditableHttpUrl(current.urlValue);
  const urlInvalid = current.urlValue.trim() !== "" && !parsedUrl;
  const trimmedModel = current.modelId.trim();
  const canReuseSavedKey = Boolean(
    configuredByok?.apiKeySaved &&
    sameOriginUrl(configuredByok.baseUrl, current.urlValue),
  );
  const dirty =
    current.urlValue.trim() !== initialUrl ||
    current.modelId.trim() !== initialModel ||
    current.protocol !== initialProtocol ||
    current.apiKey.trim() !== "";
  const canSubmit = Boolean(
    parsedUrl && trimmedModel && (dirty || !configuredByok),
  );

  async function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (!parsedUrl || !trimmedModel || busy) return;
    const preserveCustomEndpoint =
      current.urlValue.trim() === initialUrl &&
      current.protocol === initialProtocol &&
      Boolean(configuredByok?.endpoint);
    const ok = await onSaveOverride({
      baseUrl: preserveCustomEndpoint
        ? configuredByok!.baseUrl
        : current.urlValue.trim(),
      endpoint: preserveCustomEndpoint
        ? configuredByok!.endpoint
        : BYOK_ENDPOINTS[current.protocol],
      model: trimmedModel,
      protocol: current.protocol,
      ...(current.apiKey.trim()
        ? { apiKey: current.apiKey.trim() }
        : canReuseSavedKey
          ? { reuseSavedKey: true }
          : {}),
    });
    if (ok) {
      setDraftState(null);
      setApiKeyVisible(false);
    }
  }

  async function handleReset() {
    if (busy) return;
    const ok = await onResetOverride();
    if (ok) {
      setDraftState(null);
      setApiKeyVisible(false);
    }
  }

  return (
    <form
      aria-label={t(m.sourceByok)}
      className="space-y-3"
      data-skydive-inline-byok=""
      onSubmit={(e) => void handleSubmit(e)}
    >
      <SettingsCard>
        <div className="flex min-h-14 flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-center sm:justify-between">
          <label
            className="text-sm font-medium text-foreground"
            htmlFor={`${ids}-protocol`}
          >
            {t(m.byokProtocolLabel)}
          </label>
          <div className="min-w-0 sm:w-[24rem] sm:flex sm:justify-end">
            <Select
              align="right"
              aria-label={t(m.byokProtocolLabel)}
              disabled={busy}
              id={`${ids}-protocol`}
              onValueChange={(value) => {
                if (
                  value === "openai-chat" ||
                  value === "openai-responses" ||
                  value === "anthropic"
                ) {
                  updateDraft({ protocol: value });
                }
              }}
              value={current.protocol}
              variant="pill"
            >
              <SelectItem value="openai-chat">
                {t(m.byokProtocolOpenAiChat)}
              </SelectItem>
              <SelectItem value="openai-responses">
                {t(m.byokProtocolOpenAiResponses)}
              </SelectItem>
              <SelectItem value="anthropic">
                {t(m.byokProtocolAnthropic)}
              </SelectItem>
            </Select>
          </div>
        </div>

        <div className="flex min-h-14 flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-center sm:justify-between">
          <label
            className="text-sm font-medium text-foreground"
            htmlFor={`${ids}-url`}
          >
            {t(m.byokBaseUrlLabel)}
          </label>
          <div className="w-full shrink-0 sm:w-[24rem]">
            <input
              aria-invalid={urlInvalid || undefined}
              autoComplete="off"
              className="ui-field-control ui-field-quiet w-full text-sm"
              disabled={busy}
              id={`${ids}-url`}
              inputMode="url"
              onChange={(event) => {
                const nextUrl = event.target.value;
                updateDraft({
                  protocol: inferProtocolFromUrl(nextUrl, current.protocol),
                  urlValue: nextUrl,
                });
              }}
              placeholder="https://api.openai.com/v1/chat/completions"
              spellCheck={false}
              value={current.urlValue}
            />
            {urlInvalid ? (
              <p className="mt-1 text-xs text-app-danger">
                {t(m.byokUrlInvalid)}
              </p>
            ) : null}
          </div>
        </div>

        <div className="flex min-h-14 flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-center sm:justify-between">
          <label
            className="text-sm font-medium text-foreground"
            htmlFor={`${ids}-key`}
          >
            {t(m.byokApiKeyLabel)}
          </label>
          <div className="relative w-full shrink-0 sm:w-[24rem]">
            <input
              autoComplete="new-password"
              className="ui-field-control ui-field-quiet w-full pr-9 text-sm"
              disabled={busy}
              id={`${ids}-key`}
              onChange={(event) => updateDraft({ apiKey: event.target.value })}
              placeholder={
                canReuseSavedKey
                  ? t(m.byokKeySavedHint)
                  : t(m.byokKeyPlaceholder)
              }
              type={apiKeyVisible ? "text" : "password"}
              value={current.apiKey}
            />
            {current.apiKey ? (
              <button
                aria-label={t(
                  apiKeyVisible ? m.byokHideApiKey : m.byokShowApiKey,
                )}
                aria-pressed={apiKeyVisible}
                className="absolute inset-y-0 right-1 my-auto grid size-7 place-items-center rounded-md text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                disabled={busy}
                onClick={() => setApiKeyVisible((visible) => !visible)}
                type="button"
              >
                <Icon icon={apiKeyVisible ? ViewOffIcon : ViewIcon} size={14} />
              </button>
            ) : null}
          </div>
        </div>

        <div className="flex min-h-14 flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-center sm:justify-between">
          <label
            className="text-sm font-medium text-foreground"
            htmlFor={`${ids}-model`}
          >
            {t(m.byokModelLabel)}
          </label>
          <div className="w-full shrink-0 sm:w-[24rem]">
            <input
              autoComplete="off"
              className="ui-field-control ui-field-quiet w-full text-sm"
              disabled={busy}
              id={`${ids}-model`}
              onChange={(event) => updateDraft({ modelId: event.target.value })}
              placeholder="gpt-5.4"
              spellCheck={false}
              value={current.modelId}
            />
          </div>
        </div>
      </SettingsCard>

      <div className="flex items-center justify-between gap-2">
        <div>
          {configuredByok?.isOverride && modelsByokConfigured ? (
            <Button
              data-voice-risk="confirm"
              disabled={busy}
              onClick={() => void handleReset()}
              size="compact"
              tone="ghost"
              type="button"
            >
              {t(m.byokResetToModels)}
            </Button>
          ) : null}
        </div>
        <div className="flex items-center gap-2">
          {dirty && configuredByok ? (
            <Button
              disabled={busy}
              onClick={() => {
                setDraftState(null);
                setApiKeyVisible(false);
              }}
              size="compact"
              tone="ghost"
              type="button"
            >
              {t(m.byokCancel)}
            </Button>
          ) : null}
          <Button
            disabled={busy || !canSubmit}
            loading={busy}
            size="compact"
            tone="primary"
            type="submit"
          >
            {t(active && configuredByok ? m.byokSave : m.byokSaveAndUse)}
          </Button>
        </div>
      </div>
    </form>
  );
}

/**
 * Downloaded-only local vision model picker for Skydive.
 * Never lists catalog downloads or exposes Unload/Delete library controls.
 */
export function InlineLocalVisionPanel({
  activeLocalKey,
  activeSource,
  busy,
  configuredLocalModels,
  modelsHref,
  onConfigChanged,
  onSelectLocalModel,
  tenantId,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  modelsHref: string;
  onConfigChanged: () => void;
  onSelectLocalModel: (localModelId: string) => void;
  tenantId: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const {
    computer,
    computerId,
    isPending: computersPending,
  } = useSkydiveComputerTarget(tenantId);

  const modelsQuery = useQuery({
    ...localModelsQueryOptions(client, tenantId, computerId ?? ""),
    enabled: Boolean(computerId),
  });

  const [actionError, setActionError] = useState<string | null>(null);
  const [pendingModels, setPendingModels] = useState<ReadonlySet<string>>(
    () => new Set(),
  );

  const actionMutation = useMutation({
    mutationKey: computerId
      ? localModelActionMutationKey(tenantId, computerId)
      : ["skydive-inline-local-noop"],
    mutationFn: (input: LocalModelActionInput) => {
      if (!computerId) {
        return Promise.reject(new Error("Computer unavailable"));
      }
      return actOnLocalComputerModel(client, tenantId, computerId, input);
    },
    onMutate: (variables) => {
      setActionError(null);
      setPendingModels((prev) => {
        const next = new Set(prev);
        next.add(variables.modelId);
        return next;
      });
    },
    onError: (err) => {
      const code = err instanceof TeamHubError ? err.code : undefined;
      if (code === "LOCAL_COMPUTER_OFFLINE" && computerId) {
        void invalidateOfflineComputer(queryClient, tenantId, computerId);
      }
      setActionError(actionErrorCopy(code, t));
    },
    onSettled: (_data, _error, variables) => {
      setPendingModels((prev) => {
        if (!prev.has(variables.modelId)) return prev;
        const next = new Set(prev);
        next.delete(variables.modelId);
        return next;
      });
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localModelsQueryKey(tenantId, computerId),
        });
      }
      onConfigChanged();
    },
  });

  // Only show vision models that are ALREADY downloaded on this computer.
  const downloadedEntries = useMemo(() => {
    const view = modelsQuery.data;
    if (!view || !view.available) return [];
    return modelEntries(view).filter(
      (entry) =>
        isVisionLocalModel(entry.model) &&
        (entry.status === "loaded" ||
          entry.status === "idle" ||
          entry.status === "loading" ||
          (entry.status === "failed" && !downloadStopped(entry.model))),
    );
  }, [modelsQuery.data]);

  const diskStatusSignature = useMemo(() => {
    if (!modelsQuery.data) return null;
    return downloadedEntries
      .filter((entry) => entry.status === "loaded" || entry.status === "idle")
      .map((entry) => `${entry.model.id}:${entry.status}`)
      .join(",");
  }, [downloadedEntries, modelsQuery.data]);

  const prevStatusSigRef = useRef<string | null>(null);
  useEffect(() => {
    if (diskStatusSignature === null) return;
    if (prevStatusSigRef.current === null) {
      prevStatusSigRef.current = diskStatusSignature;
      return;
    }
    if (prevStatusSigRef.current !== diskStatusSignature) {
      prevStatusSigRef.current = diskStatusSignature;
      onConfigChanged();
    }
  }, [diskStatusSignature, onConfigChanged]);

  if (computersPending || (computerId && modelsQuery.isPending)) {
    return (
      <div className="space-y-2.5" data-skydive-inline-local-loading="">
        <Skeleton className="h-4 w-44" />
        <Skeleton className="h-10 w-full rounded-lg" />
      </div>
    );
  }

  const view = modelsQuery.data;
  const offline =
    computer?.status === "offline" || view?.computer.status === "offline";

  if (!computerId || !view || !view.available) {
    if (configuredLocalModels.length > 0) {
      return (
        <ul className="divide-y divide-border/40" data-skydive-inline-local="">
          {configuredLocalModels.map((item) => {
            const itemKey = item.id ?? item.model;
            const itemRunnable = Boolean(item.baseUrl) && item.loaded !== false;
            const itemActive =
              activeSource === "local-downloaded" &&
              itemRunnable &&
              itemKey === activeLocalKey;
            const itemTitle = item.displayName ?? item.model;
            return (
              <li
                className="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0"
                key={itemKey}
              >
                <div className="min-w-0 flex-1">
                  <span className="truncate text-xs font-medium text-foreground">
                    {itemTitle}
                  </span>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                  <SettingsStatusBadge tone="neutral">
                    {itemRunnable ? t(m.modelLoaded) : t(m.modelNotLoaded)}
                  </SettingsStatusBadge>
                  {itemRunnable ? (
                    <Button
                      aria-label={
                        itemActive
                          ? t(m.modelActiveNamed, { name: itemTitle })
                          : t(m.modelUseNamed, { name: itemTitle })
                      }
                      aria-pressed={itemActive}
                      disabled={busy}
                      onClick={() => {
                        if (!itemActive) onSelectLocalModel(itemKey);
                      }}
                      size="compact"
                      tone={itemActive ? "primary" : "secondary"}
                    >
                      {itemActive ? t(m.modelActive) : t(m.modelUse)}
                    </Button>
                  ) : null}
                </div>
              </li>
            );
          })}
        </ul>
      );
    }
    return (
      <Link
        className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
        data-skydive-inline-local=""
        to={modelsHref}
      >
        <span>{t(m.openModels)}</span>
        <Icon
          className="text-muted-foreground/70"
          icon={ArrowRight01Icon}
          size={14}
        />
      </Link>
    );
  }

  if (downloadedEntries.length === 0) {
    return (
      <Link
        className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
        data-skydive-inline-local=""
        to={modelsHref}
      >
        <span>{t(m.openModels)}</span>
        <Icon
          className="text-muted-foreground/70"
          icon={ArrowRight01Icon}
          size={14}
        />
      </Link>
    );
  }

  const canManage = view.viewer_is_owner && !offline;

  return (
    <div className="space-y-3" data-skydive-inline-local="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      <ul className="divide-y divide-border/40 rounded-xl bg-card px-3 shadow-outline">
        {downloadedEntries.map((entry) => {
          const { model, status } = entry;
          const title = modelBaseName(model);
          const isPending = pendingModels.has(model.id);
          const isLoaded = status === "loaded";
          const isActive =
            activeSource === "local-downloaded" &&
            isLoaded &&
            matchesActiveLocalKey(model, activeLocalKey);
          const failedErrorText =
            status === "failed" && model.error
              ? modelErrorCopy(model.error, t)
              : undefined;

          const statusLabel =
            status === "loaded"
              ? t(m.modelLoaded)
              : status === "loading"
                ? t(m.inlineLocalLoading)
                : t(m.modelNotLoaded);

          return (
            <li
              className="flex flex-wrap items-center justify-between gap-2.5 py-2.5"
              key={model.id}
            >
              <div className="flex min-w-0 flex-1 items-center gap-2.5">
                <ModelBrandIcon model={model} />
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
                    <span className="truncate text-xs font-medium text-foreground">
                      {title}
                    </span>
                    {model.quant ? (
                      <span className="shrink-0 font-mono text-[11px] text-muted-foreground">
                        {model.quant}
                      </span>
                    ) : null}
                  </div>
                  {failedErrorText ? (
                    <p className="mt-0.5 text-[11px] text-app-danger">
                      {failedErrorText}
                    </p>
                  ) : null}
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <SettingsStatusBadge
                  tone={status === "failed" ? "danger" : "neutral"}
                >
                  {statusLabel}
                </SettingsStatusBadge>

                {isLoaded ? (
                  <Button
                    aria-label={
                      isActive
                        ? t(m.modelActiveNamed, { name: title })
                        : t(m.modelUseNamed, { name: title })
                    }
                    aria-pressed={isActive}
                    disabled={busy || offline}
                    onClick={() => {
                      if (!isActive) onSelectLocalModel(model.id);
                    }}
                    size="compact"
                    tone={isActive ? "primary" : "secondary"}
                  >
                    {isActive ? t(m.modelActive) : t(m.modelUse)}
                  </Button>
                ) : status === "idle" && canManage ? (
                  <Button
                    disabled={isPending}
                    loading={isPending}
                    onClick={() =>
                      actionMutation.mutate({
                        action: "load",
                        modelId: model.id,
                      })
                    }
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.inlineLocalLoad)}
                  </Button>
                ) : status === "failed" && canManage ? (
                  <Button
                    disabled={isPending}
                    loading={isPending}
                    onClick={() =>
                      actionMutation.mutate({
                        action: "load",
                        modelId: model.id,
                      })
                    }
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.inlineLocalRetry)}
                  </Button>
                ) : null}
              </div>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/**
 * Downloaded-only Speech Input (STT) picker for Skydive.
 * Shows only already-downloaded local STT models (and configured cloud providers if present).
 * Never shows Download, Delete, or Language management controls.
 */
export function InlineDownloadedSttPanel({
  onCloudProviderChange,
  onConfigChanged,
  tenantId,
  voiceHref,
}: {
  onCloudProviderChange: () => void;
  onConfigChanged: () => void;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const policy = useVoiceMediaPolicy(tenantId, true);
  const localSpeech = policy?.local_speech_enabled === true;

  const settingsQuery = useQuery(voiceSettingsQueryOptions(client, tenantId));
  const settings: TeamHubVoiceSettings =
    settingsQuery.data ?? DEFAULT_VOICE_SETTINGS;

  const {
    computer,
    computerId,
    isPending: computersPending,
  } = useSkydiveComputerTarget(tenantId);

  const speechQuery = useQuery({
    ...localSpeechQueryOptions(client, tenantId, computerId ?? ""),
    enabled: localSpeech && Boolean(computerId),
  });

  const [actionError, setActionError] = useState<string | null>(null);
  const [selectedCloudPref, setSelectedCloudPref] = useState<"xai" | "openai">(
    () => readCloudLiveProvider(tenantId),
  );

  const selectLocalMutation = useMutation({
    mutationFn: async (model: TeamHubLocalSpeechModel) => {
      if (!computerId) throw new Error("Computer unavailable");
      return activateLocalSpeechModel(
        client,
        tenantId,
        computerId,
        model.id,
        queryClient,
      );
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: voiceSettingsQueryKey(tenantId),
      });
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localSpeechQueryKey(tenantId, computerId),
        });
      }
      onConfigChanged();
    },
  });

  const selectCloudMutation = useMutation({
    mutationFn: async (provider: "xai" | "openai") => {
      if (settings.speech_provider !== "cloud") {
        const updated = await updateVoiceSettings(client, tenantId, {
          speech_provider: "cloud",
        });
        queryClient.setQueryData(voiceSettingsQueryKey(tenantId), updated);
        await refreshVoiceMediaPolicy(client, tenantId);
      }
      writeStorage(cloudLiveStorageKey(tenantId), provider);
      setSelectedCloudPref(provider);
      return provider;
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: () => {
      onCloudProviderChange();
    },
  });

  if (
    policy === undefined ||
    settingsQuery.isPending ||
    (localSpeech &&
      (computersPending || (Boolean(computerId) && speechQuery.isPending)))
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
  const sttOffline =
    computer?.status === "offline" ||
    speechQuery.data?.computer.status === "offline";
  const canSelectLocalStt = Boolean(
    computerId && !sttOffline && speechQuery.data?.viewer_is_owner,
  );

  const xaiConfigured = (policy.xai_key?.source ?? "none") !== "none";
  const openaiConfigured = (policy.openai_key?.source ?? "none") !== "none";
  const cloudProviders: Array<{
    readonly id: "xai" | "openai";
    readonly label: string;
  }> = [
    ...(xaiConfigured ? [{ id: "xai" as const, label: "xAI (Grok)" }] : []),
    ...(openaiConfigured ? [{ id: "openai" as const, label: "OpenAI" }] : []),
  ];

  const isCloudActive =
    !localSpeech ||
    settings.speech_provider === "cloud" ||
    (settings.speech_provider !== "local" &&
      policy.active_speech_provider === "cloud");
  const activeCloudSelection = cloudLiveSelection(
    policy,
    selectedCloudPref,
  ).selected;
  const activeLocalModelId = !isCloudActive
    ? settings.local_model_id ||
      speechQuery.data?.config?.model_id ||
      downloadedModels.find((item) => item.active)?.id ||
      downloadedModels[0]?.id
    : undefined;

  if (downloadedModels.length === 0 && cloudProviders.length === 0) {
    return (
      <Link
        className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
        data-skydive-inline-stt=""
        to={voiceHref}
      >
        <span>{t(m.openVoiceSettings)}</span>
        <Icon
          className="text-muted-foreground/70"
          icon={ArrowRight01Icon}
          size={14}
        />
      </Link>
    );
  }

  const busy = selectLocalMutation.isPending || selectCloudMutation.isPending;

  return (
    <div className="space-y-3" data-skydive-inline-stt="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      {downloadedModels.length > 0 ? (
        <div
          aria-label={t(m.voiceSttRowLabel)}
          className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
          role="radiogroup"
        >
          {downloadedModels.map((model) => {
            const checked = !isCloudActive && activeLocalModelId === model.id;
            const label = model.name || model.id;
            return (
              <RadioOptionRow
                badge={checked ? t(m.voiceSttInUse) : undefined}
                checked={checked}
                disabled={busy || !canSelectLocalStt}
                key={model.id}
                label={label}
                onSelect={() => selectLocalMutation.mutate(model)}
              />
            );
          })}
        </div>
      ) : null}

      {cloudProviders.length > 0 ? (
        <div
          aria-label={t(m.voiceCloudBadge)}
          className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
          role="radiogroup"
        >
          {cloudProviders.map((provider) => {
            const checked =
              isCloudActive && activeCloudSelection === provider.id;
            return (
              <RadioOptionRow
                badge={checked ? t(m.voiceSttInUse) : undefined}
                checked={checked}
                disabled={busy}
                key={provider.id}
                label={provider.label}
                onSelect={() => selectCloudMutation.mutate(provider.id)}
              />
            );
          })}
        </div>
      ) : null}
    </div>
  );
}

/**
 * Downloaded-only Voice Reply (TTS) picker for Skydive.
 * Selecting any downloaded TTS model activates it AND enables spoken replies by default.
 * Selecting "Off" disables spoken voice replies for Skydive.
 */
export function InlineDownloadedTtsPanel({
  busy,
  fallbackTtsModel,
  fallbackTtsModels,
  onConfigChanged,
  onSetSpokenReplies,
  spokenRepliesEnabled,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  fallbackTtsModel?: string;
  fallbackTtsModels: readonly string[];
  onConfigChanged: () => void;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  spokenRepliesEnabled: boolean;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const policy = useVoiceMediaPolicy(tenantId, true);
  const localSpeech = policy?.local_speech_enabled === true;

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
    enabled: localSpeech && Boolean(computerId),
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
          }).catch(() => undefined);
        }
      }
      await onSetSpokenReplies(true);
      return updated;
    },
    onError: () => setActionError(t(vm.errorSettingsSave)),
    onMutate: () => setActionError(null),
    onSuccess: () => {
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localTtsQueryKey(tenantId, computerId),
        });
      }
      void refreshVoiceMediaPolicy(client, tenantId);
      onConfigChanged();
    },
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
    onSuccess: () => {
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localTtsQueryKey(tenantId, computerId),
        });
      }
      void refreshVoiceMediaPolicy(client, tenantId);
      onConfigChanged();
    },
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
    onSuccess: () => {
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localTtsQueryKey(tenantId, computerId),
        });
      }
      void refreshVoiceMediaPolicy(client, tenantId);
      onConfigChanged();
    },
  });

  if (
    policy === undefined ||
    settingsQuery.isPending ||
    (localSpeech &&
      (computersPending || (Boolean(computerId) && ttsQuery.isPending)))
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
    if (fallbackTtsModels.length > 0 || spokenRepliesEnabled) {
      return (
        <div className="space-y-3" data-skydive-inline-tts="">
          <div
            aria-label={t(m.voiceTtsRowLabel)}
            className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
            role="radiogroup"
          >
            <RadioOptionRow
              checked={!spokenRepliesEnabled}
              disabled={isBusy}
              label={t(m.voiceTtsOffTitle)}
              onSelect={() => {
                void onSetSpokenReplies(false);
              }}
            />
            {fallbackTtsModels.map((modelId) => {
              const checked =
                spokenRepliesEnabled &&
                (fallbackTtsModel === modelId ||
                  fallbackTtsModels.length === 1);
              return (
                <RadioOptionRow
                  badge={checked ? t(m.voiceSttInUse) : undefined}
                  checked={checked}
                  disabled={isBusy}
                  key={modelId}
                  label={modelId}
                  onSelect={() => {
                    void onSetSpokenReplies(true);
                  }}
                />
              );
            })}
          </div>
        </div>
      );
    }
    return (
      <Link
        className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
        data-skydive-inline-tts=""
        to={voiceHref}
      >
        <span>{t(m.openVoiceSettings)}</span>
        <Icon
          className="text-muted-foreground/70"
          icon={ArrowRight01Icon}
          size={14}
        />
      </Link>
    );
  }

  const selectedModel = resolveSelectedTtsModel(
    downloadedModels,
    settings.tts_model_id,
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
        <RadioOptionRow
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
          const label = model.name || model.id;
          const needsLoad =
            checked && model.state === "idle" && canManageLocalTts;
          return (
            <div className="flex items-center" key={model.id}>
              <div className="min-w-0 flex-1">
                <RadioOptionRow
                  badge={
                    checked && model.state === "loaded"
                      ? t(m.voiceSttInUse)
                      : checked && model.state === "loading"
                        ? t(m.inlineLocalLoading)
                        : checked && !needsLoad
                          ? t(m.voiceSttInUse)
                          : undefined
                  }
                  checked={checked}
                  disabled={isBusy || !canSelectLocalTts}
                  label={label}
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

      {spokenRepliesEnabled && selectedModel && activeVoices.length > 0 ? (
        <SettingsCard>
          <SettingRow label={t(m.voiceTtsVoiceLabel)}>
            <div className="min-w-0 sm:max-w-56">
              <Select
                align="right"
                aria-label={t(m.voiceTtsVoiceLabel)}
                disabled={isBusy || !canSelectLocalTts}
                onValueChange={(nextVoice) => {
                  if (nextVoice === activeVoiceId) return;
                  selectVoiceMutation.mutate({
                    modelId: selectedModel.id,
                    voice: nextVoice,
                  });
                }}
                value={activeVoiceId}
                variant="pill"
              >
                {activeVoices.map((voice) => (
                  <SelectItem key={voice.id} value={voice.id}>
                    {formatTtsVoiceLabel(voice)}
                  </SelectItem>
                ))}
              </Select>
            </div>
          </SettingRow>
        </SettingsCard>
      ) : null}
    </div>
  );
}
