import {
  AlertCircleIcon,
  ArrowDown01Icon,
  Cancel01Icon,
  Mic01Icon,
  MicOff01Icon,
  RotateLeft01Icon,
  VolumeHighIcon,
  VolumeOffIcon,
} from "@hugeicons/core-free-icons";
import { useInfiniteQuery } from "@tanstack/react-query";
import { AutoHeight } from "@/components/ui/auto-height";
import { Icon, type IconSvgElement } from "@/components/ui/icon";
import {
  memo,
  use,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ComponentProps,
  type CSSProperties,
  type PointerEvent as ReactPointerEvent,
  type RefObject,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import { useMatch, useNavigate } from "react-router";

import { desktopPlatform, isDesktopShell } from "@/app/desktop-shell";
import { cn } from "@/lib/cn";
import { commonMessages } from "@/i18n/common.messages";
import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { isRunWorking } from "@/features/teamhub/run-status";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubMessage } from "@/features/teamhub/teamhub-types";
import { desktopPermissions } from "@/features/local-computer/desktop-computer";
import {
  readRoomComposerDraft,
  subscribeRoomComposerDrafts,
} from "../../room-drafts";
import { roomMessagesInfiniteQueryOptions } from "../../room-queries";
import { useRoomRunStatusCollection } from "../../runtime-status/use-room-run-statuses";
import { ActorAvatar } from "../../members/actor-avatar";
import { MacMicrophoneActions } from "./mac-microphone-actions";
import {
  formatVoiceWindowStatus,
  voiceModeStatusLabel,
} from "./voice-mode-presentation";
import styles from "./voice-mode.module.css";
import { registerVoiceWindow, type VoiceWindowAction } from "./voice-ui-bridge";
import {
  focusMainWindowFromVoicePip,
  onVoicePipClosedByHuman,
  setVoicePipBounds,
  useVoicePip,
  voicePipFramelessIsland,
  voicePipFramelessIslandInset,
} from "./voice-pip";
import { VoiceCapabilitiesContext } from "../../voice-control/voice-control-context";
import { canOfferLocalSpeechRecovery } from "../../voice-control/voice-asr-failure";
import { MICROPHONE_DENIED_ERROR_CODE } from "../../voice-control/microphone-devices";
import { VoiceLocalSpeechCtaButton } from "../../voice-control/voice-local-speech-cta";
import {
  containedVoiceWindowPosition,
  useKeptInViewport,
  VoiceWindowResizeHandles,
  type VoiceWindowBounds,
} from "./voice-window-resize";
import { FadingText } from "./fading-text";
import { showVoiceNotice, useVoiceNotice } from "./voice-notice";
import { voiceWindowMessages as m } from "./voice-window.messages";
import {
  useOptionalVoiceModeSession,
  useVoiceModeLevel,
  type VoiceModeSession,
} from "./voice-mode-session";
import { useVoiceModeShortcuts } from "./voice-mode-shortcuts";
import { useHasInlineVoiceControls } from "./voice-inline-controls";
import type { VoiceLivePhase } from "./live/voice-live-arbiter";

/** About the island's width with all its controls out. */
const islandWidth = 360;
/** The island bar's height; the conversation opens below it. */
const islandHeight = 48;
/** A floated window's height with its conversation open. */
const floatedConversationHeight = 480;
/**
 * The handset laid down, as phones draw hanging up: level and symmetric.
 * The icon set's handsets only lie askew when turned, so this one is drawn
 * here in its format.
 */
const hangUpIcon: IconSvgElement = [
  [
    "path",
    {
      d: "M2.9 15.8V11.6C2.9 9.6 7 8 12 8C17 8 21.1 9.6 21.1 11.6V15.8Q21.1 16.6 20.3 16.6H16.2Q15.4 16.6 15.4 15.8V12.9C14.3 12.5 13.2 12.3 12 12.3C10.8 12.3 9.7 12.5 8.6 12.9V15.8Q8.6 16.6 7.8 16.6H3.7Q2.9 16.6 2.9 15.8Z",
      stroke: "currentColor",
      strokeLinejoin: "round",
      strokeWidth: "1.5",
      key: "0",
    },
  ],
];
/** A status line under the conversation (a notice, pending selections). */
const statusRowHeight = 29;
// The height of the conversation below the island: never more than leaves
// the whole window 16px inside the page.
const conversationHeight = "min(480px,70dvh,100dvh - 80px)";
/** Still shows the island's controls and a few lines of the conversation. */
const minWindowSize = { height: 200, width: islandWidth };
const windowGap = 16;
const positionKey = "linger:voice-mode-window";
/** Above this level the Human is speaking, not just breathing near the mic. */
const speakingLevel = 0.08;

interface Position {
  left: number;
  top: number;
}

/**
 * The running Voice Mode session as an island: it follows the Human across
 * Rooms, folds this session's turns and the Room's replies under it, and in
 * the page can be dragged anywhere on screen and resized by its edges and
 * corners. In the desktop app it lives in that app's always-on-top window
 * instead, so it stays over other apps; browsers keep it in the page.
 * Hanging up, or closing the desktop's window, ends Voice Mode: the window
 * leaves at once while the session drains its last words in the background,
 * and the Room composer shows that finishing state.
 */
export default function VoiceModeMiniWindow({
  anotherMeActorId,
  currentActorId,
}: {
  anotherMeActorId?: string;
  currentActorId?: string;
}) {
  const voice = useOptionalVoiceModeSession();
  const session = voice?.session;
  const inlineControls = useHasInlineVoiceControls(session?.target.roomId);
  if (!voice || !session || session.closing) return null;
  // In the browser, the target Room's composer toolbar carries the live
  // controls while it is mounted; keep the floating capsule otherwise, in
  // other Rooms, and in the desktop PiP window.
  if (inlineControls && !isDesktopShell()) return null;
  return (
    <MiniWindow
      anotherMeActorId={anotherMeActorId}
      currentActorId={currentActorId}
      onDismissFallbackNotice={voice.dismissFallbackNotice}
      onExit={voice.exit}
      onInterruptReply={voice.interruptReply}
      onMute={voice.setMuted}
      onReconnect={voice.reconnect}
      onRetry={voice.retry}
      onSoundOff={voice.setSoundOff}
      onUnlockAudio={voice.unlockAudio}
      session={session}
    />
  );
}

function MiniWindow({
  anotherMeActorId,
  currentActorId,
  onDismissFallbackNotice,
  onExit,
  onInterruptReply,
  onMute,
  onReconnect,
  onRetry,
  onSoundOff,
  onUnlockAudio,
  session,
}: {
  anotherMeActorId?: string;
  currentActorId?: string;
  onDismissFallbackNotice?: () => void;
  onExit: () => void;
  onInterruptReply?: () => void;
  onMute: (muted: boolean) => Promise<void>;
  onReconnect?: () => Promise<void>;
  onRetry: () => void;
  onSoundOff: (soundOff: boolean) => void;
  onUnlockAudio?: () => Promise<void>;
  session: VoiceModeSession;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const navigate = useNavigate();
  const { recipient, roomId, tenantId } = session.target;
  // A direct Agent chat talks with that Agent; any other Room with Another Me.
  const voiceActorId =
    recipient?.kind === "agent" ? recipient.id : anotherMeActorId;
  const voiceName =
    recipient?.kind === "agent" ? recipient.display_name : "Another Me";
  const routeRoom = useMatch("/t/:tenantId/rooms/:roomId/*");
  const inVoiceRoom = routeRoom?.params.roomId === roomId;
  // The Room's composer shows the live controls, so this window steps aside.
  const inlineControls = useHasInlineVoiceControls(roomId);
  // The Room's own Chat keeps its caches live; elsewhere this window does,
  // which also lets live Voice Mode hear the Agent's replies.
  const messages = useInfiniteQuery({
    ...roomMessagesInfiniteQueryOptions(client, tenantId, roomId),
    refetchInterval: inVoiceRoom ? false : 3_000,
  });
  // Live Voice Mode shows its own transcript instead of who is replying.
  const runStatuses = useRoomRunStatusCollection({
    enabled: !inVoiceRoom && !session.live,
    roomId,
    tenantId,
  });
  const turns = sessionMessages(
    messages.data?.pages.flatMap((page) => page.items) ?? [],
    session.startedAt,
  );
  // A Run status carries no reply text, so the window shows which Agents are
  // still working; their words arrive as Messages.
  const replying = runStatuses.items.filter(isRunWorking);
  // Words already said come before the reply to them; words being said now
  // come after it. Keep an in-flight dictation turn visible here until the
  // Room's message query reflects it so the window does not shrink mid-send.
  const sending = session.entered
    ? (session.state.sendingText ?? "").trim()
    : "";
  const sendingMessageId = session.entered
    ? session.state.sendingMessageId
    : undefined;
  const heard = session.entered
    ? (session.state.heardText ?? session.state.text).trim()
    : "";
  const saying = session.entered
    ? (session.state.speakingText ?? "").trim()
    : "";
  // Reconcile the in-flight placeholder by committed message ID rather than
  // body text so repeated identical utterances stay distinct and prefixed or
  // interleaved messages still clear the placeholder the moment they land.
  const pendingSent =
    sending &&
    !(sendingMessageId && turns.some((turn) => turn.id === sendingMessageId))
      ? sending
      : "";
  const live = [pendingSent, heard, saying].filter(Boolean).join("\n");
  // Live Voice Mode shows the call as it was said, so a reply saved late or
  // an Agent answer arriving between turns never reorders it.
  const transcript = session.live?.transcript;
  const soundOff = session.live?.soundOff ?? session.replySoundOff;
  const pendingMaterials = useSyncExternalStore(
    subscribeRoomComposerDrafts,
    () =>
      readRoomComposerDraft({
        accountId: session.target.accountId,
        roomId,
        tenantId,
      }).voiceMaterials?.length ?? 0,
  );
  const notice = useVoiceNotice();
  const pip = useVoicePip("voice-mode");
  const framelessPip = Boolean(pip && voicePipFramelessIsland());
  const framelessInset = framelessPip ? voicePipFramelessIslandInset() : 0;
  // Only the desktop app floats Voice Mode, in a window with no back to tab
  // button: closing that window ends the call. Once it has floated, losing
  // the window shows nothing in the page, so no window flashes up before
  // Voice Mode ends.
  const exitRef = useRef(onExit);
  useLayoutEffect(() => {
    exitRef.current = onExit;
  });
  const [floated, setFloated] = useState(false);
  if (pip && !floated) setFloated(true);
  const leavingPip = floated && !pip;
  useEffect(
    () => onVoicePipClosedByHuman("voice-mode", () => exitRef.current()),
    [],
  );

  const state = session.state;
  const muted = session.muted;
  const policy = use(VoiceCapabilitiesContext)?.policy;
  const livePhase = session.live?.phase;
  const audioPlaybackBlocked = Boolean(session.live?.audioPlaybackBlocked);
  const recoveryAttempt = state.recoveryAttempt;
  const reconnecting =
    state.status === "connecting" &&
    Boolean(recoveryAttempt && recoveryAttempt > 0);
  const fallbackNotice = session.fallbackNotice?.trim() || undefined;
  const targetContextName = (
    recipient?.display_name ||
    session.target.roomName ||
    ""
  ).trim();
  const showTargetContext =
    Boolean(targetContextName) && (!inVoiceRoom || Boolean(pip));
  const hideInTargetRoom = inlineControls && !pip;
  // A live call wakes up until the live model itself is connected, even once
  // the microphone is heard; dictation wakes up until it listens.
  const waking =
    state.status === "connecting" ||
    state.status === "idle" ||
    Boolean(state.speechLoading) ||
    Boolean(session.live?.waking);
  const listening = Boolean(state.microphoneActive) && !muted && !waking;
  const silentMicWarning = listening && Boolean(session.microphoneSilent);
  const errorBannerMessage = state.error?.trim() || undefined;
  const showErrorBanner = Boolean(
    errorBannerMessage || state.canRetry || state.canReconnect,
  );
  const canSwitchToLocal = Boolean(
    errorBannerMessage && canOfferLocalSpeechRecovery(policy, state.errorCode),
  );
  const isMacDesktop = desktopPlatform() === "darwin";
  const desktopPerms = isMacDesktop ? desktopPermissions() : undefined;
  const canShowErrorMicSettings = Boolean(
    state.errorCode === MICROPHONE_DENIED_ERROR_CODE && desktopPerms,
  );
  const autoplayBannerHeight = audioPlaybackBlocked ? 48 : 0;
  const fallbackBannerHeight = fallbackNotice ? 48 : 0;
  const silentBannerHeight = silentMicWarning ? (desktopPerms ? 76 : 52) : 0;
  const errorBannerHeight = showErrorBanner
    ? canSwitchToLocal ||
      canShowErrorMicSettings ||
      state.canRetry ||
      state.canReconnect
      ? 76
      : 52
    : 0;
  const bannerEstimateHeight =
    autoplayBannerHeight +
    fallbackBannerHeight +
    silentBannerHeight +
    errorBannerHeight;
  const statusFooterHeight =
    (notice ? statusRowHeight : 0) + (pendingMaterials ? statusRowHeight : 0);
  const footerHeight = bannerEstimateHeight + statusFooterHeight;
  const autoplayBannerRef = useRef<HTMLDivElement>(null);
  const fallbackBannerRef = useRef<HTMLDivElement>(null);
  const silentBannerRef = useRef<HTMLDivElement>(null);
  const errorBannerRef = useRef<HTMLDivElement>(null);
  const measureCurrentBannerHeight = () =>
    measureBannerHeight([
      [autoplayBannerHeight, autoplayBannerRef.current],
      [fallbackBannerHeight, fallbackBannerRef.current],
      [silentBannerHeight, silentBannerRef.current],
      [errorBannerHeight, errorBannerRef.current],
    ]);
  const bannerExpandedPipRef = useRef<Window | undefined>(undefined);

  // Every session opens as the island alone. Its arrow opens the
  // conversation below; dragging an edge or corner of the open window gives
  // it any other size, which it keeps as the conversation closes (the width)
  // and opens again (the height). A floated window grows and shrinks with it,
  // inside the click that asked, keeping the size the Human gave it too.
  const [open, setOpen] = useState(false);
  const [resized, setResized] = useState<{ height: number; width: number }>();
  const showConversation = open;
  const floatedOpenSize = useRef<{ height: number; width: number }>(undefined);
  // A floated window's conversation is as tall as the window leaves it.
  const [floatedBody, setFloatedBody] = useState<number>();
  const boundsRequestSeqRef = useRef(0);
  useEffect(() => {
    return () => {
      boundsRequestSeqRef.current += 1;
    };
  }, [pip]);
  const openConversation = (next: boolean) => {
    if (!pip) return setOpen(next);
    if (framelessPip) {
      const requestSeq = ++boundsRequestSeqRef.current;
      const pad = framelessInset * 2;
      if (next) {
        const height = floatedConversationHeight;
        void setVoicePipBounds("voice-mode", {
          expanded: true,
          height: height + pad,
          width: islandWidth + pad,
        }).then((result) => {
          if (!result.applied || boundsRequestSeqRef.current !== requestSeq)
            return;
          bannerExpandedPipRef.current = undefined;
          const measuredHeight = result.bounds?.height ?? height + pad;
          setFloatedBody(Math.max(0, measuredHeight - pad - islandHeight));
          setOpen(true);
        });
      } else {
        const bannerHeight = measureCurrentBannerHeight();
        void setVoicePipBounds("voice-mode", {
          expanded: false,
          height: islandHeight + statusFooterHeight + bannerHeight + pad,
          width: islandWidth + pad,
        }).then((result) => {
          if (!result.applied || boundsRequestSeqRef.current !== requestSeq)
            return;
          bannerExpandedPipRef.current = bannerHeight > 0 ? pip : undefined;
          setOpen(false);
        });
      }
      return;
    }
    const collapsedExtra = next ? 0 : measureCurrentBannerHeight();
    const target = floatedTarget(
      pip,
      next,
      floatedOpenSize.current,
      collapsedExtra,
    );
    floatedOpenSize.current = target.openSize;
    if (next) {
      bannerExpandedPipRef.current = undefined;
      setFloatedBody(target.body);
      setOpen(true);
      animateFloated(pip, target.height);
    } else {
      bannerExpandedPipRef.current = collapsedExtra > 0 ? pip : undefined;
      // The window shuts over the conversation, which goes once it is hidden.
      animateFloated(pip, target.height, () => setOpen(false));
    }
  };
  // A floated window the Human resizes gives its conversation the new height;
  // the window's own open and close animation already sets it.
  const openRef = useRef(open);
  useLayoutEffect(() => {
    openRef.current = open;
  });
  useEffect(() => {
    if (!pip) return;
    const fit = () => {
      if (!floatedFrame && openRef.current)
        setFloatedBody(pip.innerHeight - framelessInset * 2 - islandHeight);
    };
    pip.addEventListener("resize", fit);
    return () => pip.removeEventListener("resize", fit);
  }, [framelessInset, pip]);
  // Keep a collapsed floating window tall enough for warning or error banners
  // and footer notices, then restore it cleanly once they clear.
  useLayoutEffect(() => {
    if (!pip || open) return;
    if (framelessPip) {
      const pad = framelessInset * 2;
      const bannerHeight = measureBannerHeight([
        [autoplayBannerHeight, autoplayBannerRef.current],
        [fallbackBannerHeight, fallbackBannerRef.current],
        [silentBannerHeight, silentBannerRef.current],
        [errorBannerHeight, errorBannerRef.current],
      ]);
      const targetHeight =
        islandHeight + statusFooterHeight + bannerHeight + pad;
      const targetWidth = islandWidth + pad;
      bannerExpandedPipRef.current = bannerHeight > 0 ? pip : undefined;
      if (pip.innerHeight !== targetHeight || pip.innerWidth !== targetWidth) {
        void setVoicePipBounds("voice-mode", {
          expanded: false,
          height: targetHeight,
          width: targetWidth,
        });
      }
      return;
    }
    if (
      typeof pip.resizeTo !== "function" ||
      typeof pip.outerHeight !== "number" ||
      typeof pip.innerHeight !== "number"
    )
      return;
    const chromeHeight = Math.max(0, pip.outerHeight - pip.innerHeight);
    if (bannerEstimateHeight > 0) {
      const bannerHeight = measureBannerHeight([
        [autoplayBannerHeight, autoplayBannerRef.current],
        [fallbackBannerHeight, fallbackBannerRef.current],
        [silentBannerHeight, silentBannerRef.current],
        [errorBannerHeight, errorBannerRef.current],
      ]);
      const targetHeight = islandHeight + bannerHeight + chromeHeight;
      bannerExpandedPipRef.current = pip;
      if (pip.outerHeight < targetHeight) animateFloated(pip, targetHeight);
      return;
    }
    if (bannerExpandedPipRef.current === pip) {
      bannerExpandedPipRef.current = undefined;
      animateFloated(pip, islandHeight + chromeHeight);
    }
  }, [
    autoplayBannerHeight,
    bannerEstimateHeight,
    errorBannerHeight,
    fallbackBannerHeight,
    framelessInset,
    framelessPip,
    open,
    pip,
    silentBannerHeight,
    statusFooterHeight,
  ]);
  const frameRef = useRef<HTMLElement>(null);
  const { consumeDrag, dragHandlers, moveTo, place, position, remember } =
    useDraggablePosition(
      resized?.width ?? islandWidth,
      frameRef,
      !pip && !leavingPip && !hideInTargetRoom,
    );
  useVoiceModeShortcuts({
    enabled: !leavingPip && !hideInTargetRoom,
    targetWindow: pip ?? (typeof window !== "undefined" ? window : null),
    canMute: Boolean(state.microphoneActive) && state.status !== "closing",
    canInterrupt: livePhase === "speaking" && Boolean(onInterruptReply),
    canExit: state.status !== "closing",
    expanded: open,
    onToggleMute: () => void onMute(!muted),
    onInterrupt: () => onInterruptReply?.(),
    onCollapse: () => openConversation(false),
    onExit,
  });
  const windowControl = useRef<(action: VoiceWindowAction) => boolean>(
    () => false,
  );
  useLayoutEffect(() => {
    windowControl.current = (action) => {
      if (action === "mute" || action === "unmute") {
        void onMute(action === "mute");
        return true;
      }
      if (hideInTargetRoom) return false;
      // Spoken expand and shrink fold the conversation as the arrow does,
      // floated or not; the desktop places its window, so only a drag moves it.
      if (action === "expand" || action === "shrink") {
        openConversation(action === "expand");
        return true;
      }
      if (pip) showVoiceNotice(translate(m.dragHint));
      else place(action === "move_left" ? "left" : "right");
      return true;
    };
  });
  useEffect(
    () => registerVoiceWindow((action) => windowControl.current(action)),
    [],
  );
  const scrollRef = useRef<HTMLDivElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);
  const followRef = useRef(true);
  /** A follow scroll is gliding down to the newest words. */
  const glidingRef = useRef(false);
  const lastTopRef = useRef(0);
  // Follows the conversation as it grows, gliding down to new lines instead
  // of snapping on every packet. A Human who scrolled up stays where they are.
  useLayoutEffect(() => {
    const scroller = scrollRef.current;
    const content = contentRef.current;
    const view = scroller?.ownerDocument.defaultView;
    if (!scroller || !content || !view || !("ResizeObserver" in view)) return;
    const pin = (glide: boolean) => {
      if (!followRef.current) return;
      const top = scroller.scrollHeight - scroller.clientHeight;
      if (top - scroller.scrollTop < 1) return;
      glidingRef.current =
        glide &&
        typeof scroller.scrollTo === "function" &&
        !view.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
      if (glidingRef.current) scroller.scrollTo({ top, behavior: "smooth" });
      else scroller.scrollTop = top;
    };
    // Opening the window, or moving it into or out of picture-in-picture,
    // shows the newest words at once; only words added afterwards glide.
    pin(false);
    const observer = new view.ResizeObserver(() => pin(true));
    observer.observe(content);
    observer.observe(scroller);
    return () => observer.disconnect();
  }, [pip, showConversation]);

  // Another Me leans in once each time the call wakes up.
  const [cheer, setCheer] = useState(0);
  const [wasWaking, setWasWaking] = useState(waking);
  if (waking !== wasWaking) {
    setWasWaking(waking);
    if (!waking) setCheer(cheer + 1);
  }
  const status = formatVoiceWindowStatus(
    { ...state, entered: session.entered },
    {
      livePhase,
      muted,
      recoveryAttempt,
      silent: silentMicWarning,
      waking: session.live?.waking,
    },
    t,
  );
  // The conversation is as tall as its words up to a preset; a dragged or
  // floated window gives it whatever its own height leaves below the island.
  const conversationSize: CSSProperties = pip
    ? {
        height:
          (floatedBody ?? floatedConversationHeight - islandHeight) -
          footerHeight,
      }
    : resized
      ? { height: resized.height - islandHeight - footerHeight }
      : { maxHeight: `calc(${conversationHeight})` };
  if (leavingPip || hideInTargetRoom) return null;
  const conversationLog = (
    <div
      aria-label={t(m.conversation)}
      aria-live="polite"
      className="workspace-scrollbar min-h-24 overflow-y-auto px-3 py-3"
      onScroll={(event) => {
        const element = event.currentTarget;
        const top = element.scrollTop;
        const atBottom = element.scrollHeight - top - element.clientHeight < 24;
        // A follow glide passes through positions short of the bottom
        // on its way down; only moving up leaves the newest words.
        if (atBottom) {
          followRef.current = true;
          glidingRef.current = false;
        } else if (!glidingRef.current || top < lastTopRef.current) {
          followRef.current = false;
          glidingRef.current = false;
        }
        lastTopRef.current = top;
      }}
      ref={scrollRef}
      role="log"
      style={conversationSize}
    >
      <div className="space-y-2" ref={contentRef}>
        {(transcript ? transcript.length : turns.length || replying.length) ||
        live ? null : (
          <p className="py-4 text-center text-xs text-app-muted">
            {t(m.empty)}
          </p>
        )}
        {transcript ? (
          <>
            {transcript.map((line) => (
              <Bubble
                agent={line.speaker !== "you"}
                author={
                  line.speaker === "you"
                    ? t(commonMessages.you)
                    : session.target.recipient?.display_name || t(m.reply)
                }
                key={line.id}
                own={line.speaker === "you"}
                pending={line.pending}
                text={line.text}
              />
            ))}
            {saying ? (
              <Bubble
                author={t(commonMessages.you)}
                key="live-saying"
                own
                pending
                text={saying}
              />
            ) : null}
          </>
        ) : (
          <>
            {turns.map((message) => (
              <Bubble
                agent={message.author.kind === "agent"}
                author={message.author.display_name}
                key={message.id}
                own={
                  currentActorId
                    ? message.author.id === currentActorId
                    : message.author.kind === "human"
                }
                text={message.raw_message}
              />
            ))}
            {replying.map((run) => (
              <Bubble
                agent
                author={run.agent.display_name}
                key={run.id}
                own={false}
                pending
                text={t(m.working)}
              />
            ))}
            {/* Keep the active dictation turn in one stable Bubble across
                speaking -> queued -> sending so committing never unmounts and
                replays the fade-in animation. */}
            {live ? (
              <Bubble
                author={t(commonMessages.you)}
                key="dictation-live"
                own
                pending
                text={live}
              />
            ) : null}
          </>
        )}
      </div>
    </div>
  );
  const windowSection = (
    <section
      aria-label={t(m.window)}
      className={
        framelessPip
          ? framelessInset > 0
            ? cn(
                // Renders inside the transparent outer shadow buffer (macOS and
                // Windows) so CSS draws the soft floating drop shadow and crisp
                // border without native OS border lines.
                "flex h-full w-full flex-col overflow-hidden rounded-3xl bg-app-voice-island shadow-lg",
                styles.islandSurface,
              )
            : // Fallback for older desktop shells that open a tight 360x48
              // frameless window without an outer shadow buffer.
              "flex h-dvh w-full flex-col overflow-hidden rounded-3xl bg-app-voice-island ring-1 ring-inset ring-app-border/60"
          : pip
            ? cn(
                // The island stays at the top, so the window can grow and
                // shrink under it without the island moving.
                "flex h-dvh w-full flex-col bg-app-voice-island",
              )
            : cn(
                // One width open or not, so nothing on the island moves; the
                // island alone is 48px tall, so 24px corners make it a pill.
                "voice-mode-window app-floating-enter fixed z-[90] flex max-h-[calc(100dvh-32px)] max-w-[calc(100vw-32px)] flex-col rounded-3xl bg-app-voice-island shadow-xl",
                styles.islandSurface,
              )
      }
      data-pip={pip ? true : undefined}
      data-size={
        resized ? "custom" : showConversation ? "conversation" : "island"
      }
      // Voice Mode finds its own window by this, whatever the language.
      data-voice-window=""
      ref={frameRef}
      style={
        pip
          ? undefined
          : resized
            ? showConversation
              ? { ...position, ...resized }
              : { ...position, width: resized.width }
            : { ...position, width: islandWidth }
      }
    >
      {/* Clips the content to the window's corners; the resize handles sit
          outside it, on the border. */}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-[inherit]">
        {/* The island is the window's draggable bar: Another Me, what the
            call is doing, the voice, and the call's controls. */}
        <header
          className={cn(
            "flex shrink-0 select-none items-center gap-1.5 bg-app-voice-island py-1.5 pl-2 pr-1.5 text-app-voice-island-ink",
            framelessPip
              ? cn(styles.pipDragRegion, "cursor-grab active:cursor-grabbing")
              : pip
                ? ""
                : "cursor-grab touch-none active:cursor-grabbing",
          )}
          style={{ height: islandHeight }}
          {...(pip ? {} : dragHandlers)}
        >
          <VoiceAvatarBeat listening={listening} waking={waking}>
            <ActorAvatar
              actorId={voiceActorId}
              cheer={cheer}
              kind="agent"
              name={voiceName}
              size="xs"
            />
          </VoiceAvatarBeat>
          <button
            className={cn(
              "min-w-0 flex-1 overflow-hidden rounded text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus",
              framelessPip && styles.pipNoDrag,
            )}
            onClick={() => {
              if (!consumeDrag()) {
                void navigate(`/t/${tenantId}/rooms/${roomId}/chat`);
                if (pip) focusMainWindowFromVoicePip();
              }
            }}
            title={t(m.openConversation)}
            type="button"
          >
            <span className="flex min-w-0 items-center gap-1.5">
              {reconnecting ? (
                <span aria-hidden="true" className={styles.reconnectingDot} />
              ) : null}
              <span
                className={cn(
                  "truncate font-semibold",
                  showTargetContext
                    ? "text-[13px] leading-4"
                    : "text-[14px] leading-5",
                )}
              >
                {status}
              </span>
            </span>
            {showTargetContext ? (
              <span
                className="block truncate text-[11px] font-normal leading-3.5 opacity-75"
                data-voice-target-room=""
              >
                {targetContextName}
              </span>
            ) : null}
          </button>
          <span className="sr-only" role="status">
            {voiceModeStatusLabel(
              {
                ...state,
                audioPlaybackBlocked,
                entered: session.entered,
                livePhase,
                microphoneSilent: silentMicWarning,
                mode: session.live ? "live" : "dictation",
                muted,
                recoveryAttempt,
              },
              t,
            )}
          </span>
          <IslandWave
            active={
              livePhase === "speaking" ||
              (listening && livePhase !== "thinking")
            }
            framelessPip={framelessPip}
            interruptLabel={t(m.interruptHint)}
            onInterrupt={
              livePhase === "speaking" ? onInterruptReply : undefined
            }
            phase={livePhase}
          />
          <span
            className={cn(
              "ml-auto flex shrink-0 items-center gap-1",
              framelessPip && styles.pipNoDrag,
            )}
            onPointerDown={(event) => event.stopPropagation()}
          >
            <span className="flex items-center gap-1">
              <IslandButton
                aria-label={t(muted ? m.unmute : m.mute)}
                aria-pressed={muted}
                disabled={!state.microphoneActive}
                onClick={() => void onMute(!muted)}
                title={t(muted ? m.unmuteHint : m.muteHint)}
                tone={muted ? "danger" : "default"}
              >
                <Icon icon={muted ? MicOff01Icon : Mic01Icon} size={15} />
              </IslandButton>
              {soundOff === undefined ? null : (
                <IslandButton
                  aria-label={t(soundOff ? m.replySoundOn : m.replySoundOff)}
                  aria-pressed={soundOff}
                  onClick={() => {
                    if (audioPlaybackBlocked && onUnlockAudio) {
                      void onUnlockAudio();
                    } else {
                      onSoundOff(!soundOff);
                    }
                  }}
                  title={t(
                    audioPlaybackBlocked
                      ? m.replySoundBlockedHint
                      : soundOff
                        ? m.replySoundOnHint
                        : m.replySoundOffHint,
                  )}
                >
                  <Icon
                    icon={soundOff ? VolumeOffIcon : VolumeHighIcon}
                    size={15}
                  />
                  {audioPlaybackBlocked ? (
                    <span
                      aria-hidden="true"
                      className="absolute top-0.5 right-0.5 size-2 rounded-full bg-app-warning ring-2 ring-app-voice-island"
                    />
                  ) : null}
                </IslandButton>
              )}
              <IslandButton
                aria-expanded={open}
                // Closing the conversation is how Voice Mode closes it.
                data-voice-close={open ? "" : undefined}
                aria-label={t(open ? m.hideConversation : m.showConversation)}
                onClick={() => openConversation(!open)}
                title={t(
                  open ? m.hideConversationHint : m.showConversationHint,
                )}
              >
                <Icon
                  className={cn(
                    "transition-transform duration-300 motion-reduce:transition-none",
                    open && "rotate-180",
                  )}
                  icon={ArrowDown01Icon}
                  size={15}
                />
              </IslandButton>
            </span>
            {/* Not marked risky: ending Voice Mode from its window is never
                confirmed, as its English name never was. */}
            <button
              aria-label={t(m.end)}
              className="grid size-9 shrink-0 place-items-center rounded-full bg-app-voice-end text-white transition-[background-color,transform] hover:bg-app-voice-end-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus active:scale-90"
              onClick={onExit}
              title={t(m.endHint)}
              type="button"
            >
              <Icon icon={hangUpIcon} size={20} />
            </button>
          </span>
        </header>
        {audioPlaybackBlocked ? (
          <div
            className="flex shrink-0 items-center justify-between gap-2 border-t border-app-border bg-app-warning/10 px-3 py-1.5 text-[12px] leading-4 text-app-ink"
            data-voice-autoplay-blocked=""
            ref={autoplayBannerRef}
            role="alert"
          >
            <span className="flex min-w-0 items-center gap-1.5">
              <Icon
                className="shrink-0 text-app-warning"
                icon={VolumeOffIcon}
                size={13}
              />
              <span className="truncate">{t(m.autoplayBlocked)}</span>
            </span>
            <button
              className="shrink-0 rounded-full bg-app-warning px-2.5 py-0.5 text-[11px] font-medium leading-4 text-white transition-opacity hover:opacity-90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
              onClick={() => void onUnlockAudio?.()}
              type="button"
            >
              {t(m.enableAudio)}
            </button>
          </div>
        ) : null}
        {fallbackNotice ? (
          <div
            aria-live="polite"
            className="flex shrink-0 items-start justify-between gap-2 border-t border-app-border bg-app-warning/10 px-3 py-1.5 text-[12px] leading-4 text-app-ink"
            data-voice-fallback-notice=""
            ref={fallbackBannerRef}
          >
            <p className="flex min-w-0 items-start gap-1.5">
              <Icon
                className="mt-[2px] shrink-0 text-app-warning"
                icon={AlertCircleIcon}
                size={12}
              />
              <span>{fallbackNotice}</span>
            </p>
            {onDismissFallbackNotice ? (
              <button
                aria-label={t(m.dismissNotice)}
                className="grid size-5 shrink-0 place-items-center rounded text-app-muted transition-colors hover:bg-app-surface-soft hover:text-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
                data-voice-close=""
                onClick={onDismissFallbackNotice}
                title={t(m.dismissNotice)}
                type="button"
              >
                <Icon icon={Cancel01Icon} size={12} />
              </button>
            ) : null}
          </div>
        ) : null}
        {silentMicWarning ? (
          <div
            className="flex shrink-0 flex-col gap-1 border-t border-app-border bg-app-canvas px-3 py-1.5 text-[12px] leading-4 text-app-muted"
            data-voice-silent-mic=""
            ref={silentBannerRef}
            role="alert"
          >
            <p className="flex items-start gap-1.5">
              <Icon
                className="mt-[2px] shrink-0 text-app-warning"
                icon={AlertCircleIcon}
                size={12}
              />
              <span>
                {t(isMacDesktop ? m.silentMicMac : m.silentMicGeneral)}
              </span>
            </p>
            {desktopPerms ? (
              <div className="flex flex-wrap items-center gap-2 pl-[18px]">
                <MacMicrophoneActions variant="link" />
              </div>
            ) : null}
          </div>
        ) : null}
        {showErrorBanner ? (
          <div
            className="flex shrink-0 flex-col gap-1.5 border-t border-app-border bg-app-canvas px-3 py-1.5 text-[12px] leading-4 text-app-danger"
            data-voice-mode-error=""
            ref={errorBannerRef}
            role="alert"
          >
            {errorBannerMessage ? (
              <p className="flex items-start gap-1.5">
                <Icon
                  className="mt-[2px] shrink-0 text-app-danger"
                  icon={AlertCircleIcon}
                  size={12}
                />
                <span>{errorBannerMessage}</span>
              </p>
            ) : null}
            {state.canRetry ||
            state.canReconnect ||
            canShowErrorMicSettings ||
            canSwitchToLocal ? (
              <div
                className={cn(
                  "flex flex-wrap items-center gap-2",
                  errorBannerMessage && "pl-[18px]",
                )}
              >
                {state.canRetry ? (
                  <button
                    aria-label={t(m.retry)}
                    className="inline-flex items-center gap-1 rounded text-[11px] font-medium leading-4 text-app-ink underline decoration-app-border underline-offset-2 hover:decoration-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus disabled:opacity-50"
                    disabled={state.sending}
                    onClick={onRetry}
                    type="button"
                  >
                    <Icon icon={RotateLeft01Icon} size={12} />
                    <span>{t(m.retryAction)}</span>
                  </button>
                ) : null}
                {state.canReconnect && onReconnect ? (
                  <button
                    className="inline-flex items-center gap-1 rounded text-[11px] font-medium leading-4 text-app-ink underline decoration-app-border underline-offset-2 hover:decoration-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus"
                    onClick={() => void onReconnect()}
                    type="button"
                  >
                    <Icon icon={RotateLeft01Icon} size={12} />
                    <span>{t(m.reconnect)}</span>
                  </button>
                ) : null}
                {canShowErrorMicSettings ? (
                  <MacMicrophoneActions variant="link" />
                ) : null}
                {canSwitchToLocal ? (
                  <VoiceLocalSpeechCtaButton
                    onAfterNavigate={() => {
                      if (state.status === "error") onExit();
                      if (pip) focusMainWindowFromVoicePip();
                    }}
                    policy={policy}
                    tenantId={tenantId}
                    variant="link"
                  />
                ) : null}
              </div>
            ) : null}
          </div>
        ) : null}
        {/* In the page the conversation slides open and shut under the
            island with the chat's own resize timing; a floated window moves
            itself, with the same timing, over a conversation that holds
            still. */}
        {pip ? (
          showConversation ? (
            <div className="bg-app-canvas">{conversationLog}</div>
          ) : null
        ) : (
          <AutoHeight className="bg-app-canvas" open={showConversation}>
            {conversationLog}
          </AutoHeight>
        )}
        {notice ? (
          <p
            className="h-[29px] shrink-0 truncate bg-app-canvas px-3 py-1.5 text-[12px] leading-4 text-app-muted"
            role="status"
          >
            {notice}
          </p>
        ) : null}
        {pendingMaterials ? (
          <p className="h-[29px] shrink-0 truncate bg-app-canvas px-3 py-1.5 text-[12px] leading-4 text-app-muted">
            {t(m.pendingSelections, { count: pendingMaterials })}
          </p>
        ) : null}
      </div>
      {pip || !showConversation ? null : (
        <VoiceWindowResizeHandles
          bounds={viewportBounds}
          label={t(m.resize)}
          min={minWindowSize}
          onResize={({ left, top, ...next }) => {
            setResized(next);
            moveTo({ left, top });
          }}
          onResizeEnd={remember}
          rect={() => frameRef.current?.getBoundingClientRect()}
        />
      )}
    </section>
  );
  return createPortal(
    framelessInset > 0 ? (
      <div
        className="h-dvh w-full"
        data-voice-window-inset={framelessInset}
        style={{ padding: framelessInset }}
      >
        {windowSection}
      </div>
    ) : (
      windowSection
    ),
    pip?.document.body ?? document.body,
  );
}

// Each line renders again only when its own words change, not on every
// packet of the line being said.
const Bubble = memo(function Bubble({
  agent = false,
  author,
  own,
  pending = false,
  text,
}: {
  agent?: boolean;
  author: string;
  own: boolean;
  pending?: boolean;
  text: string;
}) {
  // A line still being said when it first shows fades in; lines already
  // said when the window opens show at once.
  const [entering] = useState(pending);
  return (
    <div
      className={`flex flex-col ${own ? "items-end" : "items-start"} ${
        entering ? "voice-live-fade-in" : ""
      }`}
    >
      {own ? null : (
        <span className="mb-0.5 px-1 text-[12px] text-app-muted">{author}</span>
      )}
      <p
        className={`max-w-[85%] whitespace-pre-wrap break-words text-[14px] leading-5 ${
          own
            ? "rounded-2xl bg-primary px-3 py-1.5 text-primary-foreground"
            : agent
              ? "px-1 text-foreground"
              : "rounded-2xl bg-muted px-3 py-1.5 text-foreground"
        } ${pending && !own ? "opacity-70" : ""}`}
      >
        <FadingText text={text} />
      </p>
    </div>
  );
});

/** Conversation Messages sent since this session started, oldest first. */
export function sessionMessages(
  messages: readonly TeamHubMessage[],
  startedAt: string,
) {
  const since = Date.parse(startedAt);
  return messages
    .filter(
      (message) =>
        message.message_kind === "conversation" &&
        Date.parse(message.created_at) >= since &&
        message.raw_message.trim(),
    )
    .sort((left, right) => left.created_at.localeCompare(right.created_at));
}

/** Where the window is: header drag, kept whole inside the viewport and
 *  remembered per browser. `width` is the width the window is going to, which
 *  a preset eases into; its height follows its content, so it is measured. */
function useDraggablePosition(
  width: number,
  frame: RefObject<HTMLElement | null>,
  inPage: boolean,
) {
  const [position, setPosition] = useState<Position>(() =>
    clampPosition(readPosition() ?? defaultPosition(width), { width }),
  );
  const latest = useRef(position);
  useLayoutEffect(() => {
    latest.current = position;
  });
  const contained = (next: Position) =>
    clampPosition(next, { height: frame.current?.offsetHeight, width });
  // Growing the window or shrinking the viewport keeps all of it on screen.
  // A floated window is not in the page, so its size says nothing here.
  useKeptInViewport(
    frame,
    position,
    setPosition,
    viewportBounds,
    inPage,
    width,
  );
  /** Stores where the window is now for the next session. */
  const remember = () => writePosition(latest.current);
  // Window listeners follow the pointer even when it leaves the header, and a
  // small threshold keeps a plain click on the title a click.
  const dragged = useRef(false);
  const dragHandlers = {
    onPointerDown(event: ReactPointerEvent<HTMLElement>) {
      if (event.button !== 0) return;
      const start = { x: event.clientX, y: event.clientY };
      const offset = {
        dx: event.clientX - latest.current.left,
        dy: event.clientY - latest.current.top,
      };
      dragged.current = false;
      const move = (next: PointerEvent) => {
        if (
          !dragged.current &&
          Math.hypot(next.clientX - start.x, next.clientY - start.y) < 4
        )
          return;
        dragged.current = true;
        next.preventDefault();
        setPosition(
          contained({
            left: next.clientX - offset.dx,
            top: next.clientY - offset.dy,
          }),
        );
      };
      const end = () => {
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", end);
        window.removeEventListener("pointercancel", end);
        if (dragged.current) remember();
      };
      window.addEventListener("pointermove", move);
      window.addEventListener("pointerup", end);
      window.addEventListener("pointercancel", end);
    },
  };
  /** True right after a drag, so the title does not also navigate. */
  const consumeDrag = () => {
    const was = dragged.current;
    dragged.current = false;
    return was;
  };
  /** Moves the window to one side at its current height, as a drag would. */
  const place = (side: "left" | "right") => {
    const next = contained({
      left: side === "left" ? windowGap : window.innerWidth,
      top: latest.current.top,
    });
    setPosition(next);
    writePosition(next);
  };
  return {
    consumeDrag,
    dragHandlers,
    moveTo: setPosition,
    place,
    position,
    remember,
  };
}

function defaultPosition(width: number): Position {
  return { left: window.innerWidth - width - windowGap, top: 72 };
}

/** The position moved no further than keeps the whole window 16px inside the
 *  viewport. Its height is known once it is in the page. */
export function clampPosition(
  position: Position,
  { height = 0, width = islandWidth }: { height?: number; width?: number } = {},
): Position {
  return containedVoiceWindowPosition(
    position,
    { height, width },
    viewportBounds(),
  );
}

/** The part of the viewport the in-page window may cover. */
function viewportBounds(): VoiceWindowBounds {
  return {
    bottom: window.innerHeight - windowGap,
    left: windowGap,
    right: window.innerWidth - windowGap,
    top: windowGap,
  };
}

function readPosition(): Position | undefined {
  try {
    const value: unknown = JSON.parse(
      window.localStorage.getItem(positionKey) ?? "null",
    );
    if (
      value &&
      typeof value === "object" &&
      typeof (value as Position).left === "number" &&
      typeof (value as Position).top === "number"
    )
      return value as Position;
  } catch {
    // A private window or blocked storage keeps the default corner.
  }
  return undefined;
}

function writePosition(position: Position) {
  try {
    window.localStorage.setItem(positionKey, JSON.stringify(position));
  } catch {
    // Remembering the spot is a convenience only.
  }
}

function measureBannerHeight(
  banners: readonly (readonly [number, HTMLElement | null])[],
) {
  let total = 0;
  for (const [estimate, element] of banners) {
    if (estimate > 0) {
      total += Math.max(estimate, element?.offsetHeight ?? 0);
    }
  }
  return total;
}

/**
 * The height a floated window takes for the island alone or the open
 * conversation, the open size to come back to, and the conversation's own
 * height in it. The width stays the Human's.
 */
function floatedTarget(
  view: Window,
  open: boolean,
  openSize: { height: number; width: number } | undefined,
  collapsedExtraHeight = 0,
) {
  const chromeHeight = view.outerHeight - view.innerHeight;
  const opened = openSize?.height ?? floatedConversationHeight + chromeHeight;
  return {
    body: opened - chromeHeight - islandHeight,
    height: open ? opened : islandHeight + collapsedExtraHeight + chromeHeight,
    openSize: open
      ? openSize
      : { height: view.outerHeight, width: view.outerWidth },
  };
}

let floatedFrame: { view: Window; id: number } | undefined;

/**
 * Moves a floated window's height with the in-page conversation's timing
 * (`--chat-resize-duration`, `--app-out-quint`), one frame at a time, so
 * opening and closing read the same in the page and floated.
 */
function animateFloated(view: Window, height: number, done?: () => void) {
  if (floatedFrame) floatedFrame.view.cancelAnimationFrame(floatedFrame.id);
  floatedFrame = undefined;
  const to = Math.min(height, view.screen?.availHeight || height);
  const width = view.outerWidth;
  const resize = (next: number) => {
    try {
      view.resizeTo(width, Math.round(next));
    } catch {
      // The Human can still drag the window to size.
    }
  };
  const duration =
    Number.parseFloat(
      view
        .getComputedStyle?.(view.document.documentElement)
        .getPropertyValue("--chat-resize-duration") ?? "",
    ) * 1000 || 280;
  const still =
    !view.requestAnimationFrame ||
    view.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
  if (still) {
    resize(to);
    return done?.();
  }
  const from = view.outerHeight;
  const start = view.performance.now();
  const step = (now: number) => {
    const progress = Math.min(1, (now - start) / duration);
    resize(from + (to - from) * outQuint(progress));
    if (progress < 1)
      floatedFrame = { view, id: view.requestAnimationFrame(step) };
    else {
      floatedFrame = undefined;
      done?.();
    }
  };
  floatedFrame = { view, id: view.requestAnimationFrame(step) };
}

/** `--app-out-quint`, cubic-bezier(0, 0, 0.2, 1), at `progress` in [0, 1]. */
function outQuint(progress: number) {
  let s = progress;
  for (let i = 0; i < 8; i++) {
    const x = 0.6 * (1 - s) * s * s + s * s * s;
    const slope = 0.6 * (2 * s - 3 * s * s) + 3 * s * s;
    if (Math.abs(slope) < 1e-6) break;
    s = Math.min(1, Math.max(0, s - (x - progress) / slope));
  }
  return 3 * (1 - s) * s * s + s * s * s;
}

/** Only the avatar follows the microphone level, so the window stays still. */
function VoiceAvatarBeat({
  children,
  listening,
  waking,
}: {
  children: ReactNode;
  listening: boolean;
  waking: boolean;
}) {
  const level = useVoiceModeLevel();
  return (
    <span
      aria-hidden="true"
      className={styles.avatarBeat}
      data-listening={listening || undefined}
      data-speaking={(listening && level > speakingLevel) || undefined}
      data-voice-avatar
      data-waking={waking || undefined}
      style={{ "--voice-level": listening ? level : 0 } as CSSProperties}
    >
      {children}
    </span>
  );
}

function IslandButton({
  className,
  tone = "default",
  ...props
}: ComponentProps<"button"> & { tone?: "default" | "danger" }) {
  return (
    <button
      className={cn(
        "relative grid size-8 shrink-0 place-items-center rounded-full transition-colors after:absolute after:-inset-1 after:content-[''] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus disabled:opacity-40",
        tone === "danger"
          ? "bg-app-danger/15 text-app-danger hover:bg-app-danger/25 aria-pressed:bg-app-danger/20 aria-pressed:text-app-danger"
          : "bg-app-voice-island-control text-app-voice-island-ink hover:bg-app-voice-island-control-hover aria-pressed:bg-app-voice-island-ink aria-pressed:text-app-voice-island",
        className,
      )}
      type="button"
      {...props}
    />
  );
}

const islandBars = [0, 1, 2, 3];

/**
 * Four pill bars that rise from their middle with the voice. While listening
 * the bars follow the microphone; while the live assistant speaks they follow
 * the remote reply level and can be clicked to interrupt. When inactive or
 * under `prefers-reduced-motion: reduce`, bars reset to a static baseline and
 * no `requestAnimationFrame` loop is scheduled.
 */
function IslandWave({
  active,
  framelessPip = false,
  interruptLabel,
  onInterrupt,
  phase,
}: {
  active: boolean;
  framelessPip?: boolean;
  interruptLabel?: string;
  onInterrupt?: () => void;
  phase?: VoiceLivePhase;
}) {
  const micLevel = useVoiceModeLevel();
  const replyLevel = useVoiceModeLevel("replyLevel");
  const level = phase === "speaking" ? replyLevel : micLevel;
  const target = useRef(0);
  useLayoutEffect(() => {
    target.current = active ? Math.sqrt(Math.min(1, Math.max(0, level))) : 0;
  });
  const waveRef = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    const wave = waveRef.current;
    const view = wave?.ownerDocument.defaultView;
    if (!wave) return;
    const bars = [...wave.children] as HTMLElement[];
    const resetBars = () => {
      bars.forEach((bar) => {
        bar.style.height = "4px";
      });
    };
    const still = Boolean(
      view?.matchMedia?.("(prefers-reduced-motion: reduce)").matches,
    );
    if (
      !active ||
      still ||
      phase === "thinking" ||
      !view?.requestAnimationFrame
    ) {
      resetBars();
      return;
    }
    let eased = 0;
    let frame = 0;
    const draw = (now: number) => {
      const goal = target.current;
      eased = eased + (goal - eased) * (goal > eased ? 0.35 : 0.08);
      const time = now / 1000;
      bars.forEach((bar, index) => {
        const inner = index === 1 || index === 2 ? 1 : 0.7;
        const lift =
          eased < 0.04
            ? 0.04 + 0.04 * Math.sin(time * 3 + index * 0.9)
            : Math.min(
                1,
                eased *
                  inner *
                  (0.6 + 0.4 * Math.sin(time * 9 + index * 1.7)) *
                  1.15,
              );
        bar.style.height = `${4 + lift * 20}px`;
      });
      frame = view.requestAnimationFrame(draw);
    };
    frame = view.requestAnimationFrame(draw);
    return () => {
      view.cancelAnimationFrame(frame);
      resetBars();
    };
  }, [active, phase]);

  const bars = (
    <span
      aria-hidden="true"
      className={styles.islandWave}
      data-phase={phase}
      ref={waveRef}
    >
      {islandBars.map((bar) => (
        <i key={bar} />
      ))}
    </span>
  );

  if (phase === "speaking" && onInterrupt) {
    return (
      <button
        aria-label={interruptLabel}
        className={cn(
          "shrink-0 rounded-full focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-app-focus",
          framelessPip && styles.pipNoDrag,
        )}
        data-voice-interrupt=""
        onClick={onInterrupt}
        onPointerDown={(event) => event.stopPropagation()}
        title={interruptLabel}
        type="button"
      >
        {bars}
      </button>
    );
  }
  return bars;
}
