import {
  Delete02Icon,
  InformationCircleIcon,
} from "@hugeicons/core-free-icons";
import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Spinner } from "@/components/ui/spinner";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import {
  canPairChannel,
  localExecutionBlocked,
} from "@/features/local-computer/local-plugin";
import { PluginLogo } from "@/features/local-computer/local-plugin-brand";
import { Hint } from "@/features/local-computer/computer-hint";
import { useDesktopIMessage } from "@/features/local-computer/desktop-imessage";
import { DesktopIMessageDetail } from "@/features/local-computer/desktop-imessage-card";
import {
  ChannelBrandIcon,
  channelsQueryKey,
} from "@/features/rooms/channel-icon";
import { teamHubData, teamHubDone } from "@/features/teamhub/teamhub-api";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { channelName } from "@/i18n/channel-name";
import { commonMessages } from "@/i18n/common.messages";
import { getLanguage } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { writeClipboardText } from "@/lib/clipboard";

import { ChannelCard, type ChannelStatusTone } from "./channel-card";
import { channelsMessages, scanPairingMessages } from "./channels.messages";
import { ChannelPairingView } from "./channel-pairing-view";
import { SettingsCard } from "./settings-ui";

type IMChannelBinding = components["schemas"]["IMChannelBinding"];
type IMChannelListResponse = components["schemas"]["IMChannelListResponse"];
type IMChannelPairingSession = components["schemas"]["IMChannelPairingSession"];

const PAIRING_POLL_INTERVAL_MS = 1_500;
const PAIRING_START_RETRY_DELAY_MS = 1_200;
const PAIRING_START_MAX_RETRIES = 2;

function waitAbortable(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    if (signal.aborted) return reject(signal.reason);
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal.reason);
    };
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal.addEventListener("abort", onAbort, { once: true });
  });
}

interface PairingTarget {
  provider: string;
  name: string;
  pairingHint?: components["schemas"]["IMChannelPlugin"]["pairing_hint"];
  computerId?: string;
  computerName?: string;
  fingerprint?: string;
  icon?: string;
}
interface ChannelStatusMeta {
  label?: string;
  pending?: boolean;
  tone: ChannelStatusTone;
}

function channelStatusMeta(
  binding: IMChannelBinding | undefined,
  t: ReturnType<typeof useT>,
): ChannelStatusMeta {
  if (!binding) return { tone: "neutral" };
  if (!binding.enabled) {
    return { label: t(channelsMessages.statusDisconnected), tone: "neutral" };
  }
  switch (binding.runtime_status) {
    case "connected":
      return { label: t(channelsMessages.statusConnected), tone: "success" };
    case "starting":
      return {
        label: t(channelsMessages.statusStarting),
        pending: true,
        tone: "info",
      };
    case "cooldown":
      return { label: t(channelsMessages.statusCooldown), tone: "warning" };
    case "conflict":
      return { label: t(channelsMessages.statusConflict), tone: "danger" };
    case "auth_expired":
      return { label: t(channelsMessages.statusAuthExpired), tone: "danger" };
    case "disconnected":
      return { label: t(channelsMessages.statusDisconnected), tone: "neutral" };
    case "error":
      return { label: t(channelsMessages.statusError), tone: "danger" };
  }
}

function bindingErrorHint(
  binding: IMChannelBinding | undefined,
  t: ReturnType<typeof useT>,
): string | undefined {
  if (!binding || !binding.enabled) return undefined;
  if (binding.runtime_error_code === "NO_ANOTHER_ME")
    return t(channelsMessages.errorNoAnotherMe);
  switch (binding.runtime_status) {
    case "cooldown":
      return t(channelsMessages.errorCooldown);
    case "conflict":
      return t(channelsMessages.errorConflict);
    default:
      return binding.runtime_status === "error" ||
        binding.runtime_status === "auth_expired"
        ? t(channelsMessages.errorGeneric)
        : undefined;
  }
}

function awaitingConfirmation(
  status: IMChannelPairingSession["status"] | undefined,
) {
  return (
    status === "waiting" ||
    status === "waiting_scan" ||
    status === "scanned" ||
    status === "waiting_browser"
  );
}

function ChannelPairingSessionBody({
  target,
  onConnected,
  onRefresh,
}: {
  target: PairingTarget;
  onConnected: () => void;
  onRefresh: () => void;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const [session, setSession] = useState<IMChannelPairingSession | undefined>();
  const [starting, setStarting] = useState(true);
  const [error, setError] = useState(false);
  const [verifyError, setVerifyError] = useState<"invalid" | "failed" | null>(
    null,
  );
  const [verifying, setVerifying] = useState(false);
  const mountedRef = useRef(true);
  const activePairingIdRef = useRef<string | undefined>(undefined);
  const verifyControllerRef = useRef<AbortController | undefined>(undefined);

  function updateSession(next: IMChannelPairingSession) {
    activePairingIdRef.current = next.pairing_id;
    setSession(next);
  }

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      verifyControllerRef.current?.abort();
    };
  }, []);

  useEffect(() => {
    let active = true;
    const controller = new AbortController();
    const request = () =>
      teamHubData(
        client.api.POST("/v0/channels/{provider}/pairings", {
          params: {
            path: { provider: target.provider },
            ...(target.computerId
              ? {
                  query: {
                    computer_id: target.computerId,
                    fingerprint: target.fingerprint,
                    language: getLanguage(),
                  },
                }
              : {}),
          },
          signal: controller.signal,
        }),
      );
    void (async () => {
      for (let attempt = 0; ; attempt += 1) {
        try {
          const next = await request();
          if (!active) return;
          updateSession(next);
          if (next.status === "confirmed") onConnectedRef.current();
          setStarting(false);
          return;
        } catch (startError) {
          if (!active || controller.signal.aborted) return;
          if (
            !(
              startError instanceof TeamHubError && startError.status === 503
            ) ||
            attempt >= PAIRING_START_MAX_RETRIES
          ) {
            setError(true);
            setStarting(false);
            return;
          }
          await waitAbortable(PAIRING_START_RETRY_DELAY_MS, controller.signal);
        }
      }
    })().catch(() => undefined);
    return () => {
      active = false;
      controller.abort();
    };
  }, [client.api, target.provider, target.computerId, target.fingerprint]);

  const onConnectedRef = useRef(onConnected);
  useEffect(() => {
    onConnectedRef.current = onConnected;
  }, [onConnected]);

  const pairingId = session?.pairing_id;
  const pairingStatus = session?.status;
  const shouldPoll = Boolean(pairingId) && awaitingConfirmation(pairingStatus);

  useEffect(() => {
    if (!shouldPoll || !pairingId) return;
    let active = true;
    const controller = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;

    const poll = async () => {
      try {
        const next = await teamHubData(
          client.api.GET("/v0/channels/pairings/{pairingId}", {
            params: { path: { pairingId } },
            signal: controller.signal,
          }),
        );
        if (!active) return;
        updateSession(next);
        if (next.status === "confirmed") {
          onConnectedRef.current();
          return;
        }
        if (awaitingConfirmation(next.status)) {
          timer = setTimeout(() => void poll(), PAIRING_POLL_INTERVAL_MS);
        }
      } catch (pollError) {
        if (!active) return;
        const isTerminalClientError =
          pollError instanceof TeamHubError &&
          pollError.status >= 400 &&
          pollError.status < 500 &&
          pollError.status !== 408 &&
          pollError.status !== 429;
        if (isTerminalClientError) {
          setError(true);
          setSession((current) =>
            current ? { ...current, status: "failed" } : current,
          );
          return;
        }
        timer = setTimeout(() => void poll(), PAIRING_POLL_INTERVAL_MS * 2);
      }
    };

    timer = setTimeout(() => void poll(), PAIRING_POLL_INTERVAL_MS);
    return () => {
      active = false;
      controller.abort();
      if (timer) clearTimeout(timer);
    };
  }, [client.api, pairingId, shouldPoll]);

  async function submitVerification(input: string) {
    const trimmed = input.trim();
    const submittedPairingId = pairingId;
    if (!trimmed || !submittedPairingId || verifying) return false;
    verifyControllerRef.current?.abort();
    const controller = new AbortController();
    verifyControllerRef.current = controller;
    setVerifying(true);
    setVerifyError(null);
    try {
      const next = await teamHubData(
        client.api.POST("/v0/channels/pairings/{pairingId}/verify-code", {
          params: { path: { pairingId: submittedPairingId } },
          body: { verify_code: input },
          signal: controller.signal,
        }),
      );
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        activePairingIdRef.current !== submittedPairingId
      ) {
        return false;
      }
      updateSession(next);
      if (next.status === "confirmed") {
        onConnected();
      } else if (next.status === "need_verify_code") {
        setVerifyError("invalid");
      }
      return true;
    } catch (submitError) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        activePairingIdRef.current !== submittedPairingId
      ) {
        return false;
      }
      if (
        submitError instanceof TeamHubError &&
        (submitError.status === 404 || submitError.status === 409)
      ) {
        setError(true);
        setSession((current) =>
          current ? { ...current, status: "failed" } : current,
        );
      } else {
        setVerifyError("failed");
      }
      return false;
    } finally {
      if (
        mountedRef.current &&
        !controller.signal.aborted &&
        activePairingIdRef.current === submittedPairingId
      ) {
        setVerifying(false);
      }
    }
  }

  const copy =
    target.pairingHint === "scan" ? scanPairingMessages : channelsMessages;
  const showRefresh =
    error ||
    pairingStatus === "expired" ||
    pairingStatus === "failed" ||
    pairingStatus === "verify_code_blocked";

  return (
    <div className="flex flex-col items-center gap-4 px-5 pt-2 pb-5 text-center">
      {target.computerName ? (
        <span className="text-xs text-muted-foreground">
          {target.computerName}
        </span>
      ) : null}
      {starting ? (
        <div className="flex items-center gap-2 py-8 text-sm text-muted-foreground">
          <Spinner />
          <span>{t(copy.pairingStarting)}</span>
        </div>
      ) : null}

      {!starting && !showRefresh && session && pairingStatus !== "confirmed" ? (
        <ChannelPairingView
          session={session}
          name={target.name}
          busy={verifying}
          error={
            verifyError
              ? t(
                  verifyError === "invalid"
                    ? channelsMessages.pairingVerifyInvalid
                    : channelsMessages.actionFailed,
                )
              : undefined
          }
          onEdit={() => setVerifyError(null)}
          onRefresh={onRefresh}
          submit={submitVerification}
        />
      ) : null}

      {pairingStatus === "verify_code_blocked" ? (
        <p className="text-sm text-app-danger" role="alert">
          {t(copy.pairingVerifyBlocked)}
        </p>
      ) : null}

      {pairingStatus === "expired" ? (
        <p className="text-sm text-muted-foreground">
          {t(copy.pairingExpired)}
        </p>
      ) : null}

      {pairingStatus === "confirmed" ? (
        <p className="text-sm text-foreground">
          {t(channelsMessages.pairingConfirmed, { name: target.name })}
        </p>
      ) : null}

      {error || pairingStatus === "failed" ? (
        <p className="text-sm text-app-danger" role="alert">
          {t(copy.pairingFailed)}
        </p>
      ) : null}

      {showRefresh ? (
        <Button
          className="px-3"
          onClick={onRefresh}
          size="compact"
          tone="primary"
          type="button"
        >
          {t(copy.pairingRefresh)}
        </Button>
      ) : null}
    </div>
  );
}

function ChannelPairingDialog({
  target,
  onClose,
  onConnected,
}: {
  target: PairingTarget;
  onClose: () => void;
  onConnected: () => void;
}) {
  const t = useT();
  const [attempt, setAttempt] = useState(0);

  return (
    <ModalDialog
      closeOnBackdrop
      description={
        target.pairingHint === "scan"
          ? t(scanPairingMessages.pairingDescription, { name: target.name })
          : t(channelsMessages.pairingDescription)
      }
      onClose={onClose}
      size="sm"
      title={t(channelsMessages.pairingTitle, { name: target.name })}
    >
      <ChannelPairingSessionBody
        target={target}
        key={attempt}
        onConnected={onConnected}
        onRefresh={() => setAttempt((count) => count + 1)}
      />
    </ModalDialog>
  );
}

function PairedChannelCard({
  target,
  actionError,
  available,
  binding,
  busy,
  defaultOpen = false,
  disconnecting,
  loading,
  onConnect,
  onDisconnect,
  onToggle,
  status,
  statusError,
}: {
  target: PairingTarget;
  actionError: boolean;
  available: boolean;
  binding: IMChannelBinding | undefined;
  busy: boolean;
  defaultOpen?: boolean;
  disconnecting: boolean;
  loading: boolean;
  onConnect: () => void;
  onDisconnect: () => void;
  onToggle: (enabled: boolean) => void;
  status: ChannelStatusMeta;
  statusError: string | undefined;
}) {
  const t = useT();
  const hasError = Boolean(statusError || actionError);
  const [open, setOpen] = useState(defaultOpen || hasError);
  const [prevDefaultOpen, setPrevDefaultOpen] = useState(defaultOpen);
  if (prevDefaultOpen !== defaultOpen) {
    setPrevDefaultOpen(defaultOpen);
    if (defaultOpen) setOpen(true);
  }
  const [hadError, setHadError] = useState(hasError);
  if (hadError !== hasError) {
    setHadError(hasError);
    if (hasError) setOpen(true);
  }
  const enabled = Boolean(binding?.enabled);

  const notice =
    statusError || actionError ? (
      <div className="flex flex-col gap-2">
        {statusError ? (
          <FormFeedback tone="danger">{statusError}</FormFeedback>
        ) : null}
        {actionError ? (
          <FormFeedback tone="danger">
            {t(channelsMessages.actionFailed)}
          </FormFeedback>
        ) : null}
      </div>
    ) : undefined;

  return (
    <ChannelCard
      collapsible={Boolean(binding)}
      enabled={enabled}
      expanded={open}
      icon={
        target.icon ? (
          <PluginLogo size={32} iconSvg={target.icon} />
        ) : (
          <ChannelBrandIcon channel={target.provider} size={32} />
        )
      }
      notice={notice}
      onToggle={() => {
        if (
          !binding ||
          (!binding.enabled &&
            binding.computer_id &&
            binding.computer_id !== target.computerId)
        ) {
          onConnect();
          return;
        }
        const nextEnabled = !binding.enabled;
        setOpen(nextEnabled);
        onToggle(nextEnabled);
      }}
      onToggleExpanded={() => setOpen((current) => !current)}
      statusLabel={status.label}
      statusPending={status.pending}
      statusTone={status.tone}
      subtitle={binding?.linked_account_id ?? target.computerName}
      switchDisabled={
        binding
          ? busy || (!binding.enabled && !available)
          : !available || loading || busy
      }
      switchLabel={t(channelsMessages.useChannel, { name: target.name })}
      title={target.name}
    >
      {binding?.linked_account_id ? (
        <AccountRow
          label={t(channelsMessages.linkedAccount)}
          id={binding.linked_account_id}
        />
      ) : null}
      {binding?.remote_user_id ? (
        <AccountRow
          label={t(channelsMessages.allowedSender)}
          id={binding.remote_user_id}
        />
      ) : null}

      <div className="flex items-center justify-between gap-3">
        <div className="min-w-0">
          <p className="text-sm font-medium text-foreground">
            {t(channelsMessages.reconnect)}
          </p>
          <p className="mt-0.5 text-xs text-muted-foreground">
            {target.computerName
              ? t(channelsMessages.reconnectOnComputerDescription, {
                  computer: target.computerName,
                })
              : t(
                  target.pairingHint === "scan"
                    ? scanPairingMessages.reconnectDescription
                    : channelsMessages.reconnectDescription,
                )}
          </p>
        </div>
        <Button
          className="shrink-0 px-3"
          disabled={!available || busy}
          onClick={onConnect}
          size="compact"
          tone="subtle"
          type="button"
        >
          {t(channelsMessages.reconnect)}
        </Button>
      </div>

      <div className="flex items-center justify-between gap-3">
        <div className="min-w-0">
          <p className="text-sm font-medium text-foreground">
            {t(channelsMessages.disconnect)}
          </p>
          <p className="mt-0.5 text-xs text-muted-foreground">
            {target.pairingHint === "scan"
              ? t(scanPairingMessages.disconnectDescription, {
                  name: target.name,
                })
              : t(channelsMessages.disconnectDescription)}
          </p>
        </div>
        <Button
          className="shrink-0 border-transparent"
          data-voice-risk="never"
          disabled={busy}
          loading={disconnecting}
          onClick={onDisconnect}
          size="compact"
          tone="danger"
          type="button"
        >
          <Icon icon={Delete02Icon} size={13} />
          {disconnecting
            ? t(channelsMessages.disconnecting)
            : t(channelsMessages.disconnect)}
        </Button>
      </div>
    </ChannelCard>
  );
}

/** One account on the external service, which the owner can copy. */
function AccountRow({ label, id }: { label: string; id: string }) {
  const t = useT();
  const labelId = useId();
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 1_500);
    return () => window.clearTimeout(timer);
  }, [copied]);

  return (
    <div className="flex items-center justify-between gap-3">
      <div className="min-w-0">
        <p className="text-sm font-medium text-foreground" id={labelId}>
          {label}
        </p>
        <p className="mt-0.5 truncate font-mono text-xs text-muted-foreground">
          {id}
        </p>
      </div>
      <Button
        aria-describedby={labelId}
        className="shrink-0 px-3"
        onClick={() => {
          void writeClipboardText(id)
            .then(() => setCopied(true))
            .catch(() => undefined);
        }}
        size="compact"
        tone="subtle"
        type="button"
      >
        {copied
          ? t(channelsMessages.pairingLinkCopied)
          : t(channelsMessages.copyId)}
      </Button>
    </div>
  );
}

/** Settings › Channels: external messaging channels bridged to Another Me. */
export function ChannelsSettingsPage() {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const [searchParams] = useSearchParams();
  const [pairing, setPairing] = useState<PairingTarget>();
  const [disconnectTarget, setDisconnectTarget] = useState<PairingTarget>();
  const { tenantId } = useParams();
  const { data: computers } = useQuery({
    ...localComputersQueryOptions(client, tenantId ?? ""),
    enabled: Boolean(tenantId),
    refetchInterval: tenantId ? 10000 : false,
  });
  const [errorProvider, setErrorProvider] = useState<string>();
  const imessage = useDesktopIMessage();
  const imessageStatus = imessage?.status;

  const openParam = searchParams.get("open");
  const openIMessage = openParam === "imessage";

  const channelsQuery = useQuery<IMChannelListResponse>({
    queryFn: () => teamHubData(client.api.GET("/v0/channels")),
    queryKey: channelsQueryKey,
    refetchInterval: (query) =>
      query.state.data?.bindings.some(
        (binding) => binding.enabled && binding.runtime_status === "starting",
      )
        ? PAIRING_POLL_INTERVAL_MS
        : false,
    retry: false,
  });

  const toggleMutation = useMutation({
    mutationFn: ({
      enabled,
      provider,
    }: {
      enabled: boolean;
      provider: string;
    }) =>
      teamHubData(
        client.api.PATCH("/v0/channels/{provider}", {
          params: { path: { provider } },
          body: { enabled },
        }),
      ),
    onMutate: () => setErrorProvider(undefined),
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: channelsQueryKey }),
    onError: (_, { provider }) => setErrorProvider(provider),
  });

  const disconnectMutation = useMutation({
    mutationFn: (provider: string) =>
      teamHubDone(
        client.api.DELETE("/v0/channels/{provider}", {
          params: { path: { provider } },
        }),
      ),
    onMutate: () => setErrorProvider(undefined),
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: channelsQueryKey }),
    onError: (_, provider) => setErrorProvider(provider),
  });

  const handleConnected = useCallback(() => {
    setPairing(undefined);
    void queryClient.invalidateQueries({ queryKey: channelsQueryKey });
  }, [queryClient]);

  const data = channelsQuery.data;
  const targets = new Map<string, PairingTarget>();
  for (const provider of data?.supported_providers ?? []) {
    const plugin = data?.plugins?.find((p) => p.id === provider);
    targets.set(provider, {
      provider,
      name: channelName(t, provider, plugin?.name ?? provider),
      pairingHint: plugin?.pairing_hint,
      ...(plugin?.icon_svg ? { icon: plugin.icon_svg } : {}),
    });
  }
  for (const computer of computers?.items ?? []) {
    if (computer.status !== "online") continue;
    for (const plugin of computer.local_plugins ?? []) {
      if (!plugin.fingerprint || localExecutionBlocked(computer, plugin))
        continue;
      for (const channel of plugin.channels ?? []) {
        if (!canPairChannel(plugin, channel)) continue;
        const provider = "plugin." + plugin.id + "." + channel.id;
        const binding = data?.bindings.find(
          (item) => item.provider === provider,
        );
        // A deep link pins only its channel. Otherwise prefer the bound Computer
        // over the first available target, without moving the binding on read.
        const pinned = openParam === provider && searchParams.get("computer");
        if (pinned && pinned !== computer.computer_id) continue;
        if (
          targets.has(provider) &&
          binding?.computer_id !== computer.computer_id
        )
          continue;
        targets.set(provider, {
          provider,
          name: channel.name,
          computerId: computer.computer_id,
          computerName: computer.display_name || computer.computer_id,
          fingerprint: plugin.fingerprint,
          ...(plugin.icon_svg ? { icon: plugin.icon_svg } : {}),
        });
      }
    }
  }
  for (const binding of data?.bindings ?? [])
    if (!targets.has(binding.provider))
      targets.set(binding.provider, {
        provider: binding.provider,
        name:
          binding.display_label ||
          binding.provider.split(".")[1] ||
          binding.provider,
      });
  const busy = toggleMutation.isPending || disconnectMutation.isPending;

  return (
    <main className="mx-auto flex min-h-0 w-full max-w-(--app-settings-width) flex-col pb-10">
      <header className="flex items-center gap-2">
        <h1 className="text-2xl text-foreground">
          {t(channelsMessages.title)}
        </h1>
        <Hint
          align="start"
          className="rounded-full"
          focusable
          placement="bottom"
          text={t(channelsMessages.hint)}
        >
          <span className="inline-flex text-muted-foreground/55 transition-colors hover:text-muted-foreground">
            <Icon icon={InformationCircleIcon} size={15} />
          </span>
        </Hint>
      </header>

      <div className="mt-6 flex min-w-0 flex-col gap-4">
        {channelsQuery.isError ? (
          <FormFeedback tone="danger">
            {t(channelsMessages.loadFailed)}
          </FormFeedback>
        ) : null}

        {data && !data.available ? (
          <p className="rounded-2xl bg-card px-4 py-3 text-xs text-muted-foreground shadow-outline">
            {t(channelsMessages.unavailable)}
          </p>
        ) : null}

        <SettingsCard>
          {imessage && imessageStatus ? (
            <DesktopIMessageDetail
              defaultAdding={openIMessage}
              defaultOpen={openIMessage}
              imessage={imessage}
              status={imessageStatus}
            />
          ) : null}

          {Array.from(targets.values(), (target) => {
            const { provider } = target;
            const binding = data?.bindings.find(
              (item) => item.provider === provider,
            );
            const local = provider.startsWith("plugin.");
            const available = Boolean(
              data?.available &&
              (local
                ? target.computerId
                : data.supported_providers.includes(provider)),
            );
            return (
              <PairedChannelCard
                key={provider}
                target={target}
                actionError={errorProvider === provider}
                available={available}
                binding={binding}
                busy={busy}
                defaultOpen={openParam === provider}
                disconnecting={
                  disconnectMutation.isPending &&
                  disconnectMutation.variables === provider
                }
                loading={channelsQuery.isPending}
                onConnect={() => setPairing(target)}
                onDisconnect={() => setDisconnectTarget(target)}
                onToggle={(enabled) =>
                  toggleMutation.mutate({ provider, enabled })
                }
                status={channelStatusMeta(binding, t)}
                statusError={
                  local
                    ? binding?.runtime_status === "error"
                      ? t(channelsMessages.localError)
                      : undefined
                    : bindingErrorHint(binding, t)
                }
              />
            );
          })}
        </SettingsCard>
      </div>

      {pairing ? (
        <ChannelPairingDialog
          target={pairing}
          onClose={() => setPairing(undefined)}
          onConnected={handleConnected}
        />
      ) : null}

      {disconnectTarget ? (
        <ModalDialog
          onClose={() => setDisconnectTarget(undefined)}
          size="sm"
          title={t(channelsMessages.disconnectConfirmTitle, {
            name: disconnectTarget.name,
          })}
          footer={
            <>
              <Button
                data-autofocus
                data-voice-close
                onClick={() => setDisconnectTarget(undefined)}
              >
                {t(commonMessages.cancel)}
              </Button>
              <Button
                data-voice-risk="never"
                disabled={busy}
                onClick={() => {
                  const { provider } = disconnectTarget;
                  setDisconnectTarget(undefined);
                  disconnectMutation.mutate(provider);
                }}
                tone="danger"
              >
                {t(channelsMessages.disconnect)}
              </Button>
            </>
          }
        >
          <p className="px-5 py-3 text-sm text-muted-foreground">
            {t(channelsMessages.disconnectConfirmDescription, {
              name: disconnectTarget.name,
            })}
          </p>
        </ModalDialog>
      ) : null}
    </main>
  );
}
