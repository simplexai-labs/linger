export interface SettingsReturnState {
  readonly returnLabel?: string;
  readonly returnTo: string;
}

const MAX_RETURN_TO_LENGTH = 2_048;
const MAX_RETURN_LABEL_LENGTH = 80;
const CONTROL_CHAR_PATTERN = /\p{Cc}/u;

/**
 * Validates that a Settings `returnTo` destination is a safe same-origin
 * relative path (never a protocol-relative URL, external origin, backslash
 * spoof, or `/login`).
 */
export function safeSettingsReturnTo(value: unknown): string | null {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  if (
    !trimmed ||
    trimmed.length > MAX_RETURN_TO_LENGTH ||
    !trimmed.startsWith("/") ||
    trimmed.startsWith("//") ||
    trimmed.includes("\\") ||
    CONTROL_CHAR_PATTERN.test(trimmed)
  ) {
    return null;
  }
  let parsed: URL;
  try {
    parsed = new URL(trimmed, "http://localhost");
  } catch {
    return null;
  }
  if (
    parsed.origin !== "http://localhost" ||
    !parsed.pathname.startsWith("/") ||
    parsed.pathname.startsWith("//") ||
    parsed.pathname.replace(/\/+$/u, "").toLowerCase() === "/login"
  ) {
    return null;
  }
  return `${parsed.pathname}${parsed.search}${parsed.hash}`;
}

function sanitizeReturnLabel(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  if (!trimmed || CONTROL_CHAR_PATTERN.test(trimmed)) return undefined;
  return trimmed.slice(0, MAX_RETURN_LABEL_LENGTH);
}

/** Builds validated React Router state for deep links into Settings. */
export function buildSettingsReturnState(
  location: { readonly pathname: string; readonly search?: string },
  returnLabel?: string,
): SettingsReturnState | undefined {
  const safePath = safeSettingsReturnTo(
    `${location.pathname}${location.search ?? ""}`,
  );
  if (!safePath) return undefined;
  const label = sanitizeReturnLabel(returnLabel);
  return label
    ? { returnLabel: label, returnTo: safePath }
    : { returnTo: safePath };
}

/** Reads and validates contextual Settings return state from router state. */
export function readSettingsReturnState(
  locationState: unknown,
): SettingsReturnState | null {
  if (locationState && typeof locationState === "object") {
    const record = locationState as {
      readonly returnLabel?: unknown;
      readonly returnTo?: unknown;
    };
    const safePath = safeSettingsReturnTo(record.returnTo);
    if (safePath) {
      const label = sanitizeReturnLabel(record.returnLabel);
      return label
        ? { returnLabel: label, returnTo: safePath }
        : { returnTo: safePath };
    }
  }
  return null;
}
