import { ViewIcon, ViewOffIcon } from "@hugeicons/core-free-icons";
import { BYOK_PROTOCOL_ENDPOINTS } from "@linger/service-kit/byok-endpoint";
import { type FormEvent, type ReactNode, useId, useState } from "react";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { Select, SelectItem } from "@/components/ui/select";
import {
  normalizeByokFullUrl,
  parseByokFullUrl,
} from "@/features/local-models/byok-endpoint";
import {
  SettingsCard,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import type {
  SkydiveByokOverridePatch,
  SkydiveConfiguredModelSummary,
} from "./skydive-bridge";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import { SkydiveCollapsibleRow } from "./skydive-shared-ui";

type ByokWireProtocol = "openai-chat" | "openai-responses" | "anthropic";

function protocolBadgeLabel(model: SkydiveConfiguredModelSummary): string {
  if (model.provider === "anthropic" || model.protocol === "anthropic") {
    return "Anthropic";
  }
  if (model.protocol === "openai-responses") {
    return "OpenAI Responses";
  }
  return "OpenAI";
}

function defaultByokUrlValue(
  configuredByok: SkydiveConfiguredModelSummary | undefined,
): string {
  if (!configuredByok?.baseUrl) return "";
  const base = normalizeByokFullUrl(configuredByok.baseUrl);
  const ep = configuredByok.endpoint?.trim();
  if (!ep || !ep.startsWith("/")) return base;
  if (base.toLowerCase().endsWith(ep.toLowerCase())) return base;
  return `${base}${ep}`;
}

function ByokFieldRow({
  children,
  htmlFor,
  label,
}: {
  children: ReactNode;
  htmlFor: string;
  label: string;
}) {
  return (
    <div className="flex min-h-14 flex-col gap-2 px-4 py-2.5 sm:flex-row sm:items-center sm:justify-between">
      <label className="text-sm font-medium text-foreground" htmlFor={htmlFor}>
        {label}
      </label>
      {children}
    </div>
  );
}

/**
 * Decoupled Skydive-only BYOK form.
 * Pre-populates from `configuredByok` (inheriting Settings -> Models by default)
 * and persists edits strictly to Skydive prefs without mutating Settings -> Models.
 */
function SkydiveInlineByokForm({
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
    setDraftState({ ...current, ...patch, signature: sourceSignature });
  }

  const parsedUrl = parseByokFullUrl(current.urlValue);
  const urlInvalid = current.urlValue.trim() !== "" && !parsedUrl;
  const trimmedModel = current.modelId.trim();
  const savedOrigin = configuredByok?.baseUrl
    ? parseByokFullUrl(configuredByok.baseUrl)?.origin
    : undefined;
  const canReuseSavedKey = Boolean(
    configuredByok?.apiKeySaved &&
    savedOrigin &&
    parsedUrl?.origin === savedOrigin,
  );
  const dirty =
    current.urlValue.trim() !== initialUrl ||
    trimmedModel !== initialModel ||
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
        : normalizeByokFullUrl(current.urlValue),
      endpoint: preserveCustomEndpoint
        ? configuredByok!.endpoint
        : BYOK_PROTOCOL_ENDPOINTS[current.protocol],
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
        <ByokFieldRow
          htmlFor={`${ids}-protocol`}
          label={t(m.byokProtocolLabel)}
        >
          <div className="min-w-0 sm:flex sm:w-[24rem] sm:justify-end">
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
        </ByokFieldRow>

        <ByokFieldRow htmlFor={`${ids}-url`} label={t(m.byokBaseUrlLabel)}>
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
                const parsed = parseByokFullUrl(nextUrl);
                updateDraft({
                  protocol: parsed?.explicitEndpoint
                    ? parsed.protocol
                    : current.protocol,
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
        </ByokFieldRow>

        <ByokFieldRow htmlFor={`${ids}-key`} label={t(m.byokApiKeyLabel)}>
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
        </ByokFieldRow>

        <ByokFieldRow htmlFor={`${ids}-model`} label={t(m.byokModelLabel)}>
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
        </ByokFieldRow>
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

export function SkydiveByokRow({
  active,
  busy,
  configuredByok,
  modelsByokConfigured,
  onResetOverride,
  onSaveOverride,
  onSelect,
}: {
  active: boolean;
  busy: boolean;
  configuredByok?: SkydiveConfiguredModelSummary;
  modelsByokConfigured: boolean;
  onResetOverride: () => Promise<boolean>;
  onSaveOverride: (patch: SkydiveByokOverridePatch) => Promise<boolean>;
  onSelect: () => void;
}) {
  const t = useT();

  return (
    <SkydiveCollapsibleRow
      actions={(expanded) =>
        configuredByok ? (
          <>
            {!expanded ? (
              <SettingsStatusBadge tone="neutral">
                {protocolBadgeLabel(configuredByok)}
              </SettingsStatusBadge>
            ) : null}
            <Button
              aria-pressed={active}
              className="relative z-10"
              disabled={busy}
              onClick={() => {
                if (!active) onSelect();
              }}
              size="compact"
              tone={active ? "primary" : "secondary"}
            >
              {active ? t(m.modelActive) : t(m.modelUse)}
            </Button>
          </>
        ) : (
          <>
            <SettingsStatusBadge tone="neutral">
              {t(m.modelNotConfigured)}
            </SettingsStatusBadge>
            {!expanded ? (
              <span className="text-xs font-medium text-foreground">
                {t(m.configureInModels)}
              </span>
            ) : null}
          </>
        )
      }
      label={t(m.sourceByok)}
      subtitle={
        configuredByok ? (
          <span className="mt-0.5 block max-w-full truncate font-mono text-xs text-muted-foreground">
            {configuredByok.model}
          </span>
        ) : undefined
      }
    >
      <SkydiveInlineByokForm
        active={active}
        busy={busy}
        configuredByok={configuredByok}
        modelsByokConfigured={modelsByokConfigured}
        onResetOverride={onResetOverride}
        onSaveOverride={onSaveOverride}
      />
    </SkydiveCollapsibleRow>
  );
}
