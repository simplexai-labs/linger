import type {
  DesktopUpdateFailureCode,
  DesktopUpdateFailurePhase,
  DesktopUpdateState,
} from "@/features/auth/desktop-update";

export type FailedDesktopUpdateState = Extract<
  DesktopUpdateState,
  { readonly kind: "failed" }
>;

export function resolveDesktopUpdateFailurePhase(
  state: FailedDesktopUpdateState,
): DesktopUpdateFailurePhase {
  return state.phase === "check" ? "check" : "install";
}

export function resolveDesktopUpdateFailureCode(
  state: FailedDesktopUpdateState,
): DesktopUpdateFailureCode {
  if (
    state.errorCode === "network" ||
    state.errorCode === "server" ||
    state.errorCode === "locked" ||
    state.errorCode === "disk_full" ||
    state.errorCode === "permission" ||
    state.errorCode === "unknown"
  ) {
    return state.errorCode;
  }
  // Older Desktop shells that omit structured classification fall back to
  // generic localized copy without ever parsing or displaying raw error prose.
  return "unknown";
}

export function resolveDesktopUpdateLockingApps(
  state: FailedDesktopUpdateState,
): readonly string[] {
  if (!Array.isArray(state.lockingApps)) return [];
  const names: string[] = [];
  const seen = new Set<string>();
  for (const item of state.lockingApps) {
    if (typeof item !== "string") continue;
    const trimmed = item.trim();
    if (!trimmed) continue;
    const key = trimmed.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    names.push(trimmed);
    if (names.length >= 3) break;
  }
  return names;
}
