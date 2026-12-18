import { Fragment, type ReactNode } from "react";

import { searchSpans } from "./search-text";

/** Wrap every case-insensitive occurrence of the query in <mark>. */
export function HighlightedText({
  query,
  text,
}: {
  query: string;
  text: string;
}): ReactNode {
  if (!query) return text;

  const parts: ReactNode[] = [];
  let cursor = 0;
  for (const { start: index, end } of searchSpans(text, query)) {
    if (index > cursor) parts.push(text.slice(cursor, index));
    parts.push(
      <mark
        className="rounded-sm bg-(--app-comment-highlight)/25 px-px text-foreground"
        key={`${index}-${parts.length}`}
      >
        {text.slice(index, end)}
      </mark>,
    );
    cursor = end;
  }
  if (cursor < text.length) parts.push(text.slice(cursor));
  return parts.map((part, position) => (
    <Fragment key={position}>{part}</Fragment>
  ));
}
