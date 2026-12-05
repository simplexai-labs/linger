/**
 * Clips text at a UTF-16 length without ever leaving half of a surrogate
 * pair behind: the cut between the pair's halves backs off one unit, so a
 * clipped label stays whole characters instead of ending in a lone
 * surrogate that renders as garbage and speaks wrong.
 */
export function clipText(text: string, max: number): string {
  if (text.length <= max) return text;
  let end = max;
  if (end > 0) {
    const last = text.charCodeAt(end - 1);
    // A high surrogate at the cut lost its low half; drop the pair.
    if (last >= 0xd800 && last <= 0xdbff) end -= 1;
  }
  return text.slice(0, end);
}
