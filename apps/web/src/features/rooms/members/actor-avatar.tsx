import { useState } from "react";

import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { shellExtrasMessages } from "../shell-extras.messages";
import {
  useActorAvatarImage,
  useAgentAvatarRecord,
} from "./actor-avatar-image";
import { resolveAgentAvatarKey, type AgentAvatarKey } from "./agent-avatar";
import { AgentAvatarPortrait } from "./agent-avatar-portrait";
import { defaultHumanAvatar } from "./human-avatar";

export function ActorAvatar({
  actorId,
  animate = false,
  avatarKey,
  cheer,
  kind,
  name,
  showTitle = true,
  size = "md",
}: {
  actorId?: string;
  /** Plays an Agent figure's motion; Humans and uploaded images stay still. */
  animate?: boolean;
  avatarKey?: AgentAvatarKey | string;
  /** Each new value makes an Agent's figure lean in and smile once. */
  cheer?: number;
  kind: "agent" | "human";
  name: string;
  /** Off when a hover card already names the Actor, so no native tooltip covers it. */
  showTitle?: boolean;
  size?:
    | "card"
    | "hero"
    | "lg"
    | "md"
    | "micro"
    | "nav"
    | "rail"
    | "sm"
    | "xs"
    | "xxs";
}) {
  const sizeClass = {
    card: "size-12",
    hero: "size-36",
    lg: "size-16",
    md: "size-10",
    micro: "size-4",
    nav: "size-8",
    rail: "size-6",
    sm: "size-9",
    xs: "size-7",
    xxs: "size-5",
  }[size];
  const t = useT();
  // The fallback stays one value in code, so a nameless Agent keeps the same
  // figure and tint in every language; only the words shown follow it.
  const displayName = name.trim() || "Unknown Actor";
  const shownName = name.trim() || t(shellExtrasMessages.unknownActor);
  const title = showTitle ? shownName : undefined;
  const label = t(commonMessages.avatar, { name: shownName });
  const uploadedImage = useActorAvatarImage(actorId);
  const agentRecord = useAgentAvatarRecord(
    kind === "agent" ? actorId : undefined,
  );
  // Fade an uploaded photo in as it paints, so it does not pop in.
  const [loadedSrc, setLoadedSrc] = useState<string>();
  // Humans and Agents share one tile: the same box and the same rounded
  // square, so a mixed row of faces lines up.
  const shapeClass =
    size === "card" && kind === "human" ? "rounded-full" : "rounded-[20%]";

  if (uploadedImage && kind === "human") {
    return (
      <img
        alt={label}
        className={`shrink-0 object-cover ${shapeClass} ${sizeClass}`}
        onLoad={() => setLoadedSrc(uploadedImage)}
        src={uploadedImage}
        style={{
          opacity: loadedSrc === uploadedImage ? 1 : 0,
          transition: "opacity 200ms ease",
        }}
        title={title}
      />
    );
  }

  if (kind === "agent") {
    const key = resolveAgentAvatarKey({
      actorId,
      avatarKey,
      name: displayName,
      storedKey: agentRecord?.avatarKey,
    });
    return (
      <span
        aria-label={label}
        className={`block shrink-0 overflow-hidden ${shapeClass} ${sizeClass}`}
        role="img"
        title={title}
      >
        <AgentAvatarPortrait
          animate={animate}
          cheer={cheer}
          avatarKey={key}
          image={agentRecord?.image}
        />
      </span>
    );
  }

  return (
    <span
      aria-label={label}
      className={`block shrink-0 overflow-hidden ${shapeClass} ${sizeClass}`}
      role="img"
      title={title}
    >
      <img
        alt=""
        className="size-full"
        decoding="async"
        draggable={false}
        src={defaultHumanAvatar(actorId ?? displayName)}
      />
    </span>
  );
}
