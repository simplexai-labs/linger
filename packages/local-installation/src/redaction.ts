import { stripVTControlCharacters } from "node:util";
export function redact(text: string): string {
  return (
    stripVTControlCharacters(text)
      .replace(
        // The lookbehind enters each hyphen/dot run once (linear on long runs)
        // while still matching CLI flags like --api-key= and digit-led keys
        // like 2fa-token=. Horizontal whitespace only, so a value never
        // swallows the next line of a traceback.
        /((?<![\w.-])-{0,2}(?:[A-Z0-9_][\w.-]*[._-])?(?:api[_-]?key|password|passwd|token|secret(?:[_-]seed)?|credential|authorization|cookie|set-cookie)\b["']?[ \t]*[:=][ \t]*)(?:(?:Bearer|Basic|Token|ApiKey)[ \t]+(?:"[^"\n]*"|'[^'\n]*'|[^\s"'<>)\]},;]+)|"[^"\n]*"|'[^'\n]*'|[^\s,;})<>]+)/gi,
        "$1[REDACTED]",
      )
      .replace(
        /\bBearer[ \t]+(?!\[REDACTED\])(?:"[^"\n]*"|'[^'\n]*'|[^\s"'<>)\]},;]+)/gi,
        "Bearer [REDACTED]",
      )
      // A standalone `ApiKey <token>` of 6+ characters is a credential unless
      // the whole token is a word of prose such as "ApiKey missing.": a word
      // that only starts a token (in-prod-..., a/b+c...) does not spare it.
      .replace(
        /(\bApiKey[ \t]+)(?!\[REDACTED\])(?:"[^"\n]*"|'[^'\n]*'|(?!(?:missing|invalid|required|failed|rejected|should|cannot|header|headers|authentication|provided|length|values|format|checks|parameter|option|setting|config|configuration|validation|verification|expired|mismatch|status)[.:!?]*(?:[\s"'<>)\]},;]|$))[^\s"'<>)\]},;]{6,})/gi,
        "$1[REDACTED]",
      )
      // Redact standalone HTTP Basic base64 credentials (case-sensitive lookahead
      // so lowercase English words like "basic check" or "Basic authentication"
      // and short acronyms like "Basic HTTP" stay untouched).
      .replace(
        /(\b[Bb][Aa][Ss][Ii][Cc][ \t]+)(?=[A-Za-z0-9+/=]{8,}(?:[\s"'<>)\]},;.:]|$))(?=[A-Za-z0-9+/]{0,256}(?:[0-9+/=]|[a-z][A-Z]|[A-Z]{2}))[A-Za-z0-9+/]+={0,2}/g,
        "$1[REDACTED]",
      )
      // Start once per run of scheme characters and skip its leading non-letters:
      // starting at every letter yields the same result but is quadratic on long
      // runs such as hex digests or base64.
      .replace(
        /(?<![a-z0-9+.-])([0-9+.-]*[a-z][a-z0-9+.-]*:\/\/)[^\s/@:]+:[^\s/@]+@/gi,
        "$1[REDACTED]@",
      )
  );
}
/** Caps one line of program output so it cannot fill a status message. */
export function excerptLine(line: string, limit = 240): string {
  return line.length > limit ? `${line.slice(0, limit - 1)}\u2026` : line;
}
export function lineRedactor(write: (value: string) => void) {
  let pending = "",
    discarded = false;
  const emit = (line: string) => write(redact(line) + "\n");
  return {
    write(chunk: string) {
      for (const part of chunk.split(/(?<=\n)/u)) {
        if (!discarded) pending += part;
        if (pending.length > 64 * 1024) {
          pending = "";
          discarded = true;
        }
        if (part.endsWith("\n")) {
          if (discarded) emit("[long log line hidden]");
          else emit(pending.slice(0, -1));
          pending = "";
          discarded = false;
        }
      }
    },
    flush() {
      if (discarded) emit("[long log line hidden]");
      else if (pending) emit(pending);
      pending = "";
      discarded = false;
    },
  };
}
