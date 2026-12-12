import type { Message } from "@/i18n/messages";
import type { Translate } from "@/i18n/language";

import { voiceChatMessages as m } from "../voice-chat.messages";

const toolNames = new Map<string, Message<string>>([
  ["read_page", m.toolReadPage],
  ["page_action", m.toolPageAction],
  ["list_tasks", m.toolListTasks],
  ["create_task", m.toolCreateTask],
  ["reply_to_task", m.toolReplyToTask],
  ["cancel_task", m.toolCancelTask],
  ["send_room_message", m.toolSendRoomMessage],
  ["search_messages", m.toolSearchMessages],
  ["read_room_messages", m.toolReadRoomMessages],
  ["read_document", m.toolReadDocument],
  ["search_documents", m.toolSearchDocuments],
  ["list_rooms", m.toolListRooms],
  ["end_voice_mode", m.toolEndVoiceMode],
]);

export function formatVoiceLiveToolName(
  toolName: string,
  t: Translate,
): string {
  const label = toolNames.get(toolName);
  if (label) return t(label);
  const cleaned = toolName.replaceAll("_", " ").trim();
  return cleaned
    ? cleaned.charAt(0).toUpperCase() + cleaned.slice(1)
    : toolName;
}
