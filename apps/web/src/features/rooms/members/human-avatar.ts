/**
 * The pictures a Human without one of their own is shown as: renders of Linger
 * and its companions. Agents keep the flat drawings in `agent-avatars`, so the
 * two stay apart in a mixed row.
 */
export const HUMAN_AVATAR_SOURCES: readonly string[] = Array.from(
  { length: 14 },
  (_, index) =>
    `/human-avatars/figure_${String(index + 1).padStart(2, "0")}.jpg`,
);

/** The same person keeps the same picture everywhere. */
export function defaultHumanAvatar(seed: string): string {
  let hash = 0;
  for (const char of seed) {
    hash = (hash * 31 + (char.codePointAt(0) ?? 0)) >>> 0;
  }
  return HUMAN_AVATAR_SOURCES[hash % HUMAN_AVATAR_SOURCES.length]!;
}
