import {
  AlertCircleIcon,
  AudioWave01Icon,
  Cancel01Icon,
  Loading03Icon,
  Mic01Icon,
  MicOff01Icon,
  RotateLeft01Icon,
  VolumeHighIcon,
  VolumeOffIcon,
} from "@hugeicons/core-free-icons";
import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type CSSProperties,
} from "react";
import { desktopPlatform, isDesktopShell } from "@/app/desktop-shell";
import { Icon } from "@/components/ui/icon";
import { Button, buttonClassName } from "@/components/ui/button";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { desktopPermissions } from "@/features/local-computer/desktop-computer";
import type {
  TeamHubActorRef,
  TeamHubVoiceMediaPolicy,
} from "@/features/teamhub/teamhub-types";
import { LazyVoiceKeyDialog } from "@/features/rooms/voice-control/lazy-voice-key-dialog";
import { MICROPHONE_DENIED_ERROR_CODE } from "@/features/rooms/voice-control/microphone-devices";
import { useOptionalVoiceControl } from "@/features/rooms/voice-control/voice-control-context";
import {
  readAsrEnabled,
  readLiveModeEnabled,
  subscribeAsrEnabled,
  subscribeLiveModeEnabled,
  writeLiveModeEnabled,
} from "@/features/rooms/voice-control/voice-control-storage";
import { useOptionalTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { resolveLocalSpeechPolicy } from "@/features/rooms/voice-control/local-speech-policy-wait";
import { refreshVoiceMediaPolicy } from "@/features/voice-settings/voice-settings-queries";
import { voiceModeAvailable, voiceModes } from "./voice-mode-modes";
import { useT } from "@/i18n/use-translation";
import type { VoiceLivePhase } from "./live/voice-live-arbiter";
import { MacMicrophoneActions } from "./mac-microphone-actions";
import {
  VOICE_MODE_MAX_RECOVERY_ATTEMPTS,
  voiceModeStatusLabel,
} from "./voice-mode-presentation";
import type { VoiceTurnPrefix } from "./voice-mode-room-sender";
import {
  isActiveMeetingRecording,
  useOptionalVoiceModeSession,
  useVoiceModeLevel,
  type VoiceModeModes,
  type VoiceModeStartOptions,
  VoiceModeRecordingActiveError,
} from "./voice-mode-session";
import { useVoiceModeShortcuts } from "./voice-mode-shortcuts";
import { useInlineVoiceControls } from "./voice-inline-controls";
import { voiceModeMessages } from "./voice-mode.messages";
import styles from "./voice-mode.module.css";
import { openVoicePip } from "./voice-pip";
import { registerVoiceWindow, type VoiceWindowAction } from "./voice-ui-bridge";
import { voiceWindowMessages } from "./voice-window.messages";

export type { VoiceModePresentation } from "./voice-mode-presentation";

export interface VoiceModeTarget {
  roomId: string;
  tenantId: string;
  recipient?: TeamHubActorRef;
  /** Draft scope owner, so unsent words return to this Room's draft. */
  accountId?: string;
  /** Shown on the floating voice window while the Human is elsewhere. */
  roomName?: string;
}

const waveformDotCount = 40;

function formatElapsedDuration(
  startedAt: string | undefined,
  nowMs: number,
): string | undefined {
  if (!startedAt) return undefined;
  const startedMs = Date.parse(startedAt);
  if (Number.isNaN(startedMs)) return undefined;
  const totalSeconds = Math.max(0, Math.floor((nowMs - startedMs) / 1_000));
  const hours = Math.floor(totalSeconds / 3_600);
  const minutes = Math.floor((totalSeconds % 3_600) / 60);
  const seconds = totalSeconds % 60;
  const pad = (value: number) => String(value).padStart(2, "0");
  return hours > 0
    ? `${hours}:${pad(minutes)}:${pad(seconds)}`
    : `${minutes}:${pad(seconds)}`;
}

function useElapsedClock(active: boolean): number {
  const [nowMs, setNowMs] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    const sync = () => setNowMs(Date.now());
    sync();
    const timer = window.setInterval(sync, 1_000);
    return () => window.clearInterval(timer);
  }, [active]);
  return nowMs;
}

/**
 * The Room composer's view of the app-level Voice Mode session: it starts the
 * session for this Room and shows its live controls, but the session itself
 * outlives the composer when the Human navigates to another Room.
 */
export function VoiceModeControls(props: {
  target: VoiceModeTarget;
  disabled: boolean;
  empty: boolean;
  prefix: VoiceTurnPrefix;
  /** The deployment's voice support, read once by the composer. */
  policy: TeamHubVoiceMediaPolicy | undefined;
}) {
  const t = useT();
  const runtime = useOptionalTeamHubRuntime();
  const voice = useOptionalVoiceModeSession();
  const hardware = useOptionalVoiceControl();
  const { roomId, tenantId } = props.target;
  const livePreference = useSyncExternalStore(
    subscribeLiveModeEnabled,
    () => readLiveModeEnabled(tenantId),
    () => true,
  );
  const asrPreference = useSyncExternalStore(
    subscribeAsrEnabled,
    () => readAsrEnabled(tenantId),
    () => true,
  );
  // xAI makes Voice Mode a Live conversation when enabled; otherwise it uses ASR + TTS.
  const policy = props.policy;
  const modes: VoiceModeModes = voiceModes(policy, {
    asrEnabled: asrPreference,
    liveEnabled: livePreference,
  });
  const supported = modes.dictation || modes.live;
  // A deployment that runs voice offers Voice Mode before any key exists;
  // the click then asks for a Soniox or xAI key.
  const offered = supported || policy?.voice_available === true;
  const [keyDialogOpen, setKeyDialogOpen] = useState(false);
  const [pendingRecordingConfirm, setPendingRecordingConfirm] =
    useState<VoiceModeModes>();
  const [starting, setStarting] = useState(false);
  const [waitingForLocal, setWaitingForLocal] = useState(false);
  const triggerWrapRef = useRef<HTMLSpanElement>(null);
  // A click waiting for local speech belongs to this Room's empty composer:
  // leaving the Room, typing, or disabling the composer abandons it, so a late
  // answer never opens the microphone where the Human no longer is.
  const waiting = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => waiting.current?.abort(), [roomId]);
  useEffect(() => {
    if (!props.empty || props.disabled) waiting.current?.abort();
  }, [props.empty, props.disabled]);
  const [startError, setStartError] = useState<string>();
  // Once Voice Mode is offered, its code loads in the background.
  const prepare = voice?.prepare;
  useEffect(() => {
    if (supported) prepare?.();
  }, [prepare, supported]);

  const session = voice?.session;
  const here = session?.target.roomId === roomId ? session : undefined;
  const elsewhere = session && !here ? session : undefined;
  const entered = Boolean(here?.entered);
  const closing = Boolean(here?.closing);
  const activeRecording = isActiveMeetingRecording(hardware);
  const recordingStartedAt =
    hardware && "capture" in hardware.captureState
      ? hardware.captureState.capture?.created_at
      : undefined;
  const activeStatus = here?.state.status;
  const tickClock =
    Boolean(pendingRecordingConfirm) ||
    (entered && activeStatus !== "error" && activeStatus !== "closing");
  const nowMs = useElapsedClock(tickClock);

  const isMacDesktop = desktopPlatform() === "darwin";
  const desktopPerms = isMacDesktop ? desktopPermissions() : undefined;

  useVoiceModeShortcuts({
    enabled: entered && Boolean(here),
    canMute:
      Boolean(here?.state.microphoneActive) && here?.state.status !== "closing",
    canInterrupt:
      here?.live?.phase === "speaking" && Boolean(voice?.interruptReply),
    canExit: here?.state.status !== "closing",
    onToggleMute: () => {
      if (here) void voice?.setMuted(!here.muted);
    },
    onInterrupt: () => voice?.interruptReply(),
    onExit: () => voice?.exit(),
  });

  // In browsers the floating voice window unmounts while viewing the target
  // Room, so the composer controls register spoken mute/unmute directly.
  const windowControl = useRef<(action: VoiceWindowAction) => boolean>(
    () => false,
  );
  useLayoutEffect(() => {
    windowControl.current = (action) => {
      if (action === "mute" || action === "unmute") {
        void voice?.setMuted(action === "mute");
        return true;
      }
      return false;
    };
  });
  useInlineVoiceControls(entered ? roomId : undefined);
  const registerTargetRoomWindow = entered && !isDesktopShell();
  useEffect(() => {
    if (!registerTargetRoomWindow) return;
    return registerVoiceWindow((action) => windowControl.current(action));
  }, [registerTargetRoomWindow]);

  // The policy this composer read may predate the Computer reporting local
  // speech (right after Linger starts), so a click without a mode reads it
  // again, and waits for a saved local choice, before asking for a key.
  const resolve = () => {
    if (!runtime) {
      setKeyDialogOpen(true);
      return;
    }
    waiting.current?.abort();
    const wait = new AbortController();
    waiting.current = wait;
    setStarting(true);
    setStartError(undefined);
    const preferences = {
      asrEnabled: asrPreference,
      liveEnabled: livePreference,
    };
    // Local speech only dictates, so with dictation off nothing waits for it.
    const answer = asrPreference
      ? resolveLocalSpeechPolicy({
          client: runtime.client,
          tenantId,
          ready: (fresh) => voiceModeAvailable(fresh, preferences),
          signal: wait.signal,
          onWaitingForLocalSpeech: () => setWaitingForLocal(true),
        })
      : refreshVoiceMediaPolicy(runtime.client, tenantId, wait.signal);
    void answer
      .then((fresh) => {
        if (wait.signal.aborted) return;
        const next = voiceModes(fresh, preferences);
        setStarting(false);
        if (next.dictation || next.live) begin(next);
        else setKeyDialogOpen(true);
      })
      .catch(() => {
        if (wait.signal.aborted) return;
        setStarting(false);
        setKeyDialogOpen(true);
      })
      .finally(() => {
        if (waiting.current !== wait) return;
        waiting.current = undefined;
        setStarting(false);
        setWaitingForLocal(false);
      });
  };
  const enter = (next = modes) => {
    if (!voice || props.disabled || session || starting) return;
    if (!next.dictation && !next.live) {
      if (offered) resolve();
      return;
    }
    if (activeRecording) {
      setPendingRecordingConfirm(next);
      return;
    }
    begin(next);
  };
  const begin = (next: VoiceModeModes, options?: VoiceModeStartOptions) => {
    if (!voice) return;
    if (activeRecording && !options?.stopActiveRecording) {
      setPendingRecordingConfirm(next);
      return;
    }
    setStarting(true);
    setStartError(undefined);
    void voice
      .start(
        {
          accountId: props.target.accountId ?? "",
          recipient: props.target.recipient,
          roomId,
          roomName: props.target.roomName ?? "",
          tenantId,
        },
        props.prefix,
        next,
        () => openVoicePip("voice-mode"),
        options,
      )
      .catch((cause: unknown) => {
        // A recording started after this render: ask before ending it.
        if (cause instanceof VoiceModeRecordingActiveError) {
          setPendingRecordingConfirm(next);
          return;
        }
        const message =
          cause instanceof Error
            ? cause.message
            : t(voiceModeMessages.unableToStart);
        setStartError(message);
      })
      .finally(() => setStarting(false));
  };

  if (!entered && !closing && (!props.empty || !offered)) return null;
  if (!entered) {
    const coldStartHint = policy?.local_speech_available
      ? voiceModeMessages.localSpeechKeyHint
      : voiceModeMessages.keyHint;
    const idleTitle =
      startError ??
      (waitingForLocal
        ? t(voiceModeMessages.waitingForLocalSpeech)
        : undefined) ??
      (closing
        ? t(voiceModeMessages.finishingHint)
        : elsewhere
          ? elsewhere.target.roomName
            ? t(voiceModeMessages.onInRoom, {
                room: elsewhere.target.roomName,
              })
            : t(voiceModeMessages.onInAnotherRoom)
          : activeRecording
            ? t(voiceModeMessages.recordingActiveHint)
            : t(
                modes.live
                  ? voiceModeMessages.liveHint
                  : modes.dictation
                    ? voiceModeMessages.dictationHint
                    : coldStartHint,
              ));
    return (
      <>
        {waitingForLocal ? (
          // The button stays disabled for up to 15 s while the Computer
          // reconnects; say so beside it, not only in its hover hint. The
          // toolbar side does not shrink, so the status caps its own width.
          <span
            className="mr-2 inline-flex min-w-0 max-w-56 items-center gap-1.5 text-xs text-app-muted"
            role="status"
          >
            <Icon
              className="shrink-0 animate-spin motion-reduce:animate-none"
              icon={Loading03Icon}
              size={14}
            />
            <span className="truncate">
              {t(voiceModeMessages.waitingForLocalSpeech)}
            </span>
          </span>
        ) : null}
        {startError ? (
          <span
            className="mr-1.5 inline-flex min-w-0 max-w-56 items-center gap-1 rounded-md bg-app-danger/10 px-2 py-0.5 text-xs text-app-danger"
            data-voice-start-error=""
            role="alert"
          >
            <Icon className="shrink-0" icon={AlertCircleIcon} size={13} />
            <span className="truncate" title={startError}>
              {startError}
            </span>
            <button
              aria-label={t(voiceModeMessages.dismissNotice)}
              className="grid size-4 shrink-0 place-items-center rounded hover:bg-app-danger/15 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
              data-voice-close=""
              onClick={() => setStartError(undefined)}
              type="button"
            >
              <Icon icon={Cancel01Icon} size={11} />
            </button>
          </span>
        ) : null}
        <span className="relative inline-flex shrink-0" ref={triggerWrapRef}>
          <Button
            aria-label={t(
              closing ? voiceModeMessages.finishing : voiceModeMessages.start,
            )}
            title={idleTitle}
            className="message-composer-send"
            disabled={
              starting || closing || props.disabled || Boolean(elsewhere)
            }
            onClick={() => enter()}
            size="compactIcon"
            tone="primary"
          >
            <Icon icon={AudioWave01Icon} size={16} />
          </Button>
          {activeRecording ? (
            <span
              aria-hidden="true"
              className="pointer-events-none absolute -top-0.5 -right-0.5 size-2 rounded-full bg-app-danger ring-2 ring-app-surface"
              data-recording-active-dot=""
            />
          ) : null}
        </span>
        {pendingRecordingConfirm ? (
          <MeetingRecordingSwitchDialog
            duration={formatElapsedDuration(recordingStartedAt, nowMs)}
            onCancel={() => {
              setPendingRecordingConfirm(undefined);
              triggerWrapRef.current?.querySelector("button")?.focus();
            }}
            onConfirm={() => {
              const chosen = pendingRecordingConfirm;
              setPendingRecordingConfirm(undefined);
              begin(chosen, { stopActiveRecording: true });
            }}
          />
        ) : null}
        {keyDialogOpen ? (
          <LazyVoiceKeyDialog
            onClose={() => setKeyDialogOpen(false)}
            onReady={(provider, next) => {
              setKeyDialogOpen(false);
              if (provider === "xai") {
                writeLiveModeEnabled(tenantId, true);
              }
              enter(
                voiceModes(next, {
                  liveEnabled: provider === "xai" ? true : livePreference,
                }),
              );
            }}
            policy={policy}
            providers={["xai", "soniox"]}
            tenantId={tenantId}
          />
        ) : null}
      </>
    );
  }

  const state = here!.state;
  const muted = here!.muted;
  const soundOff = here!.live?.soundOff ?? here!.replySoundOff;
  const livePhase = here!.live?.phase;
  const audioPlaybackBlocked = Boolean(here!.live?.audioPlaybackBlocked);
  const recoveryAttempt = state.recoveryAttempt;
  const active = Boolean(state.microphoneActive) && !muted;
  const silentMic = active && Boolean(here!.microphoneSilent);
  const settling = state.sending || state.flushing;
  const elapsed = formatElapsedDuration(here!.startedAt, nowMs);
  const canSendNow =
    !here!.live &&
    state.status === "listening" &&
    !settling &&
    Boolean(state.text.trim());
  const canShowMicSettings = Boolean(
    state.errorCode === MICROPHONE_DENIED_ERROR_CODE && desktopPerms,
  );
  const statusChip = activeStatusChip({
    audioPlaybackBlocked,
    isLive: Boolean(here!.live),
    livePhase,
    muted,
    recoveryAttempt,
    silentMic,
    state,
    t,
  });
  const hasSecondaryBanner = Boolean(
    audioPlaybackBlocked ||
    here!.fallbackNotice ||
    silentMic ||
    state.canReconnect ||
    canShowMicSettings,
  );

  return (
    <div className="flex min-w-0 flex-1 flex-col gap-1.5">
      <div
        className={styles.panel}
        aria-label={t(voiceModeMessages.controls)}
        data-settling={settling || undefined}
        role="group"
      >
        <span className={styles.lead}>
          <Icon icon={AudioWave01Icon} size={14} />
          <span
            className={styles.label}
            data-static={statusChip.isStatic ? "true" : undefined}
            data-tone={statusChip.tone}
            data-voice-status=""
          >
            {statusChip.text}
          </span>
          {elapsed ? (
            <time
              aria-label={t(voiceModeMessages.elapsedDuration)}
              className={styles.timer}
              data-voice-elapsed=""
            >
              {elapsed}
            </time>
          ) : null}
        </span>
        <LiveVoiceWaveform
          active={livePhase === "speaking" || active}
          phase={livePhase}
        />
        {settling ? (
          <span aria-hidden="true" className={styles.settlingDots}>
            <i />
            <i />
            <i />
          </span>
        ) : null}
        <span className="sr-only" role="status">
          {voiceModeStatusLabel(
            {
              ...state,
              audioPlaybackBlocked,
              entered,
              livePhase,
              microphoneSilent: silentMic,
              mode: here!.live ? "live" : "dictation",
              muted,
              recoveryAttempt,
            },
            t,
          )}
        </span>
        {canSendNow ? (
          <Button
            data-voice-risk="never"
            onClick={() => void voice?.commit()}
            size="compact"
            title={t(voiceModeMessages.sendNowHint)}
            tone="subtle"
          >
            {t(voiceModeMessages.sendNow)}
          </Button>
        ) : null}
        {livePhase === "speaking" ? (
          <Button
            onClick={() => voice?.interruptReply()}
            size="compact"
            title={t(voiceModeMessages.interruptReplyHint)}
            tone="subtle"
          >
            {t(voiceModeMessages.interruptReply)}
          </Button>
        ) : null}
        {state.canRetry ? (
          <Button
            aria-label={t(voiceModeMessages.retry)}
            title={t(voiceModeMessages.retryHint)}
            size="compactIcon"
            tone="ghost"
            disabled={state.sending}
            onClick={() => voice?.retry()}
          >
            <Icon icon={RotateLeft01Icon} size={16} />
          </Button>
        ) : null}
        <Button
          aria-label={t(
            muted ? voiceModeMessages.unmute : voiceModeMessages.mute,
          )}
          aria-pressed={muted}
          className={styles.mute}
          disabled={!state.microphoneActive || state.status === "closing"}
          onClick={() => void voice?.setMuted(!muted)}
          size="compactIcon"
          title={t(
            muted ? voiceModeMessages.unmuteHint : voiceModeMessages.muteHint,
          )}
          tone="ghost"
        >
          {muted ? (
            <Icon icon={MicOff01Icon} size={16} />
          ) : (
            <Icon icon={Mic01Icon} size={16} />
          )}
        </Button>
        {soundOff === undefined ? null : (
          <Button
            aria-label={t(
              soundOff
                ? voiceModeMessages.replySoundOn
                : voiceModeMessages.replySoundOff,
            )}
            aria-pressed={soundOff}
            className={styles.sound}
            data-blocked={audioPlaybackBlocked ? "true" : undefined}
            onClick={() => {
              if (audioPlaybackBlocked) {
                void voice?.unlockAudio();
              } else {
                voice?.setSoundOff(!soundOff);
              }
            }}
            size="compactIcon"
            title={t(
              audioPlaybackBlocked
                ? voiceModeMessages.enableAudio
                : soundOff
                  ? voiceModeMessages.replySoundOn
                  : voiceModeMessages.replySoundOff,
            )}
            tone="ghost"
          >
            {soundOff ? (
              <Icon icon={VolumeOffIcon} size={16} />
            ) : (
              <Icon icon={VolumeHighIcon} size={16} />
            )}
          </Button>
        )}
        <Button
          aria-label={t(voiceModeMessages.exit)}
          className={styles.exit}
          disabled={state.status === "closing"}
          onClick={() => voice?.exit()}
          size="compactIcon"
          title={t(voiceModeMessages.exitHint)}
          tone="ghost"
        >
          <Icon icon={Cancel01Icon} size={16} />
        </Button>
      </div>
      {hasSecondaryBanner ? (
        <div className="flex flex-col gap-1">
          {audioPlaybackBlocked ? (
            <div
              className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-app-border bg-app-warning/10 px-2.5 py-1 text-xs text-app-ink"
              data-voice-autoplay-blocked=""
              role="alert"
            >
              <span className="flex min-w-0 items-center gap-1.5">
                <Icon
                  className="shrink-0 text-app-warning"
                  icon={VolumeOffIcon}
                  size={13}
                />
                <span>{t(voiceWindowMessages.autoplayBlocked)}</span>
              </span>
              <button
                className="shrink-0 rounded-full bg-app-warning px-2.5 py-0.5 text-[11px] font-medium text-white transition-opacity hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
                onClick={() => void voice?.unlockAudio()}
                type="button"
              >
                {t(voiceModeMessages.enableAudio)}
              </button>
            </div>
          ) : null}
          {here!.fallbackNotice ? (
            <div
              aria-live="polite"
              className="flex items-start justify-between gap-2 rounded-lg border border-app-border bg-app-warning/10 px-2.5 py-1 text-xs text-app-ink"
              data-voice-fallback-notice=""
            >
              <span className="flex min-w-0 items-start gap-1.5">
                <Icon
                  className="mt-[2px] shrink-0 text-app-warning"
                  icon={AlertCircleIcon}
                  size={12}
                />
                <span>{here!.fallbackNotice}</span>
              </span>
              <button
                aria-label={t(voiceModeMessages.dismissNotice)}
                className="grid size-4 shrink-0 place-items-center rounded text-app-muted hover:bg-app-surface-soft hover:text-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
                data-voice-close=""
                onClick={() => voice?.dismissFallbackNotice()}
                title={t(voiceModeMessages.dismissNotice)}
                type="button"
              >
                <Icon icon={Cancel01Icon} size={11} />
              </button>
            </div>
          ) : null}
          {silentMic ? (
            <div
              className="flex flex-col gap-1.5 rounded-lg border border-app-border bg-app-canvas px-2.5 py-1.5 text-xs leading-4 text-app-muted"
              data-voice-silent-mic=""
              role="alert"
            >
              <p className="flex items-start gap-1.5">
                <Icon
                  className="mt-[2px] shrink-0 text-app-warning"
                  icon={AlertCircleIcon}
                  size={12}
                />
                <span>
                  {t(
                    isMacDesktop
                      ? voiceWindowMessages.silentMicMac
                      : voiceWindowMessages.silentMicGeneral,
                  )}
                </span>
              </p>
              {desktopPerms ? (
                <div className="flex flex-wrap items-center gap-2 pl-[18px]">
                  <MacMicrophoneActions variant="button" />
                </div>
              ) : null}
            </div>
          ) : null}
          {state.canReconnect || canShowMicSettings ? (
            <div className="flex flex-wrap items-center gap-2 text-xs">
              {state.canReconnect ? (
                <Button
                  onClick={() => void voice?.reconnect()}
                  size="compact"
                  title={t(voiceModeMessages.reconnectHint)}
                  tone="secondary"
                >
                  <Icon icon={RotateLeft01Icon} size={13} />
                  <span>{t(voiceModeMessages.reconnect)}</span>
                </Button>
              ) : null}
              {canShowMicSettings ? (
                <MacMicrophoneActions variant="button" />
              ) : null}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function activeStatusChip({
  audioPlaybackBlocked,
  isLive,
  livePhase,
  muted,
  recoveryAttempt,
  silentMic,
  state,
  t,
}: {
  audioPlaybackBlocked: boolean;
  isLive: boolean;
  livePhase?: VoiceLivePhase;
  muted: boolean;
  recoveryAttempt?: number;
  silentMic: boolean;
  state: {
    microphoneActive?: boolean;
    speechLoading?: boolean;
    status: string;
  };
  t: ReturnType<typeof useT>;
}): {
  isStatic: boolean;
  text: string;
  tone?: "accent" | "danger" | "warning";
} {
  if (audioPlaybackBlocked) {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortAutoplayBlocked),
      tone: "warning",
    };
  }
  if (state.status === "connecting") {
    if (recoveryAttempt && recoveryAttempt > 0) {
      return {
        isStatic: false,
        text: t(voiceModeMessages.shortReconnecting, {
          attempt: recoveryAttempt,
          max: VOICE_MODE_MAX_RECOVERY_ATTEMPTS,
        }),
        tone: "warning",
      };
    }
    return {
      isStatic: false,
      text: t(
        state.microphoneActive
          ? voiceModeMessages.shortConnectingSpeech
          : voiceModeMessages.shortConnectingMic,
      ),
    };
  }
  if (state.status === "error") {
    return {
      isStatic: false,
      text: t(voiceWindowMessages.statusStopped),
      tone: "danger",
    };
  }
  if (state.speechLoading) {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortLoadingSpeech),
    };
  }
  if (muted) {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortMuted),
      tone: "danger",
    };
  }
  if (livePhase === "speaking") {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortSpeaking),
      tone: "accent",
    };
  }
  if (livePhase === "thinking") {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortThinking),
    };
  }
  if (silentMic) {
    return {
      isStatic: false,
      text: t(voiceModeMessages.shortSilentMic),
      tone: "warning",
    };
  }
  return {
    isStatic: true,
    text: t(
      isLive ? voiceModeMessages.liveVoice : voiceModeMessages.voiceInput,
    ),
  };
}

/**
 * Accessible confirmation guard shown when the Human starts Voice Mode while a
 * Meeting Recording is actively running or finalizing. Uses the shared
 * ModalDialog so native showModal() inertness and one-time initial focus on
 * Keep recording stay intact across elapsed-time ticks.
 */
function MeetingRecordingSwitchDialog({
  duration,
  onCancel,
  onConfirm,
}: {
  duration?: string;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const t = useT();
  const title = duration
    ? t(voiceModeMessages.confirmSwitchRecordingTitleWithDuration, { duration })
    : t(voiceModeMessages.confirmSwitchRecordingTitle);

  return (
    <ModalDialog
      closeOnBackdrop
      footer={
        <div className="flex flex-wrap justify-end gap-2">
          <button
            className={buttonClassName({ size: "default", tone: "secondary" })}
            data-autofocus=""
            onClick={onCancel}
            type="button"
          >
            {t(voiceModeMessages.keepRecording)}
          </button>
          <button
            className={buttonClassName({ size: "default", tone: "danger" })}
            data-voice-risk="confirm"
            onClick={onConfirm}
            type="button"
          >
            {t(voiceModeMessages.endRecordingAndStartVoice)}
          </button>
        </div>
      }
      onClose={onCancel}
      role="alertdialog"
      size="sm"
      title={title}
    >
      <div
        className="flex items-start gap-2.5"
        data-voice-recording-switch-dialog=""
      >
        <Icon
          className="mt-0.5 shrink-0 text-app-warning"
          icon={AlertCircleIcon}
          size={18}
        />
        <p className="text-xs leading-5 text-app-muted">
          {t(voiceModeMessages.confirmSwitchRecordingBody)}
        </p>
      </div>
    </ModalDialog>
  );
}

/**
 * A fine waveform across the whole bar. The voice level lifts all of it at
 * once (square-rooted so quiet speech still shows), each line is a little
 * taller toward the centre, and a staggered CSS ripple keeps it flowing.
 */
function LiveVoiceWaveform({
  active,
  phase,
}: {
  active: boolean;
  phase?: VoiceLivePhase;
}) {
  const micLevel = useVoiceModeLevel();
  const replyLevel = useVoiceModeLevel("replyLevel");
  return (
    <VoiceWaveform
      active={active}
      level={phase === "speaking" ? replyLevel : micLevel}
      phase={phase}
    />
  );
}

export function VoiceWaveform({
  active,
  level,
  phase,
}: {
  active: boolean;
  level: number;
  phase?: VoiceLivePhase;
}) {
  const amplitude = active ? Math.sqrt(Math.min(1, Math.max(0, level))) : 0;
  return (
    <span
      className={styles.wave}
      aria-hidden="true"
      data-phase={phase}
      style={{ "--voice-level": amplitude } as CSSProperties}
    >
      {Array.from({ length: waveformDotCount }, (_, bar) => {
        const center = (waveformDotCount - 1) / 2;
        const distance = Math.abs(bar - center) / center;
        const envelope = 0.45 + 0.55 * (1 - distance * distance);
        return (
          <i
            key={bar}
            style={
              {
                "--voice-weight": envelope,
                "--voice-delay": `${-(bar % 20) * 0.045}s`,
              } as CSSProperties
            }
          />
        );
      })}
    </span>
  );
}
