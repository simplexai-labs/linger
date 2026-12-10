import type { TeamHubVoiceLiveRuntimeEvent } from "@/features/teamhub/teamhub-types";

/** Source linkage for a background Task, Handoff, or Alert spoken update. */
export interface VoiceLiveLineSource {
  kind: "task" | "handoff" | "alert";
  taskId?: string;
  roomId?: string;
  messageId?: string;
  label?: string;
}

export function voiceLiveLineSource(
  entry: NonNullable<TeamHubVoiceLiveRuntimeEvent["sources"]>[number],
): VoiceLiveLineSource {
  return {
    kind: entry.source_kind,
    ...(entry.task_id ? { taskId: entry.task_id } : {}),
    ...(entry.source_room_id ? { roomId: entry.source_room_id } : {}),
    ...(entry.source_message_id ? { messageId: entry.source_message_id } : {}),
    ...(entry.source_label ? { label: entry.source_label } : {}),
  };
}
