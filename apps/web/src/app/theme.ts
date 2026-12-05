export type Theme = "light" | "dark";

export const THEME_STORAGE_KEY = "linger.theme";

const listeners = new Set<() => void>();
let theme: Theme = "light";
let followingOtherTabs = false;

function isTheme(value: unknown): value is Theme {
  return value === "light" || value === "dark";
}

function applyTheme(next: Theme) {
  theme = next;
  if (typeof document !== "undefined") {
    document.documentElement.dataset.theme = next;
  }
  for (const listener of listeners) listener();
}

export function getTheme(): Theme {
  return theme;
}

export function subscribeToTheme(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function setTheme(next: Theme) {
  if (!isTheme(next)) return;
  applyTheme(next);
  try {
    localStorage.setItem(THEME_STORAGE_KEY, next);
  } catch {
    // The switch still holds for this session without saved preferences.
  }
}

function storedTheme(): Theme {
  try {
    const stored = localStorage.getItem(THEME_STORAGE_KEY);
    return isTheme(stored) ? stored : "light";
  } catch {
    return "light";
  }
}

/** Applies the saved theme before the first paint and follows other tabs. */
export function restoreTheme() {
  if (typeof window !== "undefined" && !followingOtherTabs) {
    followingOtherTabs = true;
    window.addEventListener("storage", (event) => {
      if (event.key !== THEME_STORAGE_KEY) return;
      applyTheme(storedTheme());
    });
  }
  applyTheme(storedTheme());
}

/** Puts the interface back to light between tests. */
export function resetThemeForTest() {
  applyTheme("light");
}
