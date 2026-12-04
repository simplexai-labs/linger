import { useLayoutEffect, useSyncExternalStore } from "react";

// How many composers in each Room currently show the live Voice Mode
// controls. The floating capsule hides only while one is mounted, so it comes
// back whenever the composer unmounts (leaving the Room, a route error, a
// policy change) and the Human never loses Mute and Hang up.
const mounted = new Map<string, number>();
const listeners = new Set<() => void>();

function notify() {
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Marks this Room's composer as showing live controls while `roomId` is set. */
export function useInlineVoiceControls(roomId: string | undefined) {
  // Before paint, so the floating capsule never flashes beside the controls.
  useLayoutEffect(() => {
    if (!roomId) return;
    mounted.set(roomId, (mounted.get(roomId) ?? 0) + 1);
    notify();
    return () => {
      const next = (mounted.get(roomId) ?? 1) - 1;
      if (next > 0) mounted.set(roomId, next);
      else mounted.delete(roomId);
      notify();
    };
  }, [roomId]);
}

/** True while a composer in `roomId` shows the live Voice Mode controls. */
export function useHasInlineVoiceControls(roomId: string | undefined) {
  return useSyncExternalStore(
    subscribe,
    () => Boolean(roomId && mounted.has(roomId)),
    () => false,
  );
}
