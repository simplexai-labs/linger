// @vitest-environment jsdom
import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import { runInNewContext } from "node:vm";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  getTheme,
  resetThemeForTest,
  restoreTheme,
  setTheme,
  THEME_STORAGE_KEY,
} from "./theme";

const natureColors = [
  "sun",
  "lichen",
  "rain",
  "butter",
  "lake",
  "bubblegum",
  "grass",
  "lavender",
  "acorn",
  "bluebell",
  "fawn",
] as const;

function hexChannels(hex: string) {
  return [1, 3, 5].map(
    (offset) => Number.parseInt(hex.slice(offset, offset + 2), 16) / 255,
  );
}

function mixHex(foreground: string, background: string, amount: number) {
  const front = hexChannels(foreground);
  const back = hexChannels(background);
  return `#${front
    .map((channel, index) =>
      Math.round((channel * amount + back[index]! * (1 - amount)) * 255)
        .toString(16)
        .padStart(2, "0"),
    )
    .join("")}`;
}

function luminance(hex: string) {
  const [red, green, blue] = hexChannels(hex).map((channel) =>
    channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4,
  ) as [number, number, number];
  return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
}

function contrastRatio(foreground: string, background: string) {
  const front = luminance(foreground);
  const back = luminance(background);
  return (Math.max(front, back) + 0.05) / (Math.min(front, back) + 0.05);
}

beforeEach(() => {
  localStorage.clear();
  resetThemeForTest();
});

afterEach(() => {
  vi.restoreAllMocks();
  resetThemeForTest();
});

describe("theme", () => {
  it("defaults to light and applies it to the document root", () => {
    expect(getTheme()).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
  });

  it("switches and persists the selected theme", () => {
    setTheme("dark");
    expect(getTheme()).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe("dark");
  });

  it("applies the saved theme before the module entry loads", async () => {
    const html = await readFile(resolve(process.cwd(), "index.html"), "utf8");
    const bootstrap = html.match(/<script>([\s\S]*?)<\/script>/)?.[1];
    expect(bootstrap).toBeDefined();
    expect(html.indexOf("<script>")).toBeLessThan(
      html.indexOf('type="module"'),
    );
    localStorage.setItem(THEME_STORAGE_KEY, "dark");
    delete document.documentElement.dataset.theme;
    runInNewContext(bootstrap!, { document, localStorage });
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("restores a valid saved theme and ignores an invalid value", () => {
    localStorage.setItem(THEME_STORAGE_KEY, "dark");
    restoreTheme();
    expect(getTheme()).toBe("dark");
    localStorage.setItem(THEME_STORAGE_KEY, "sepia");
    restoreTheme();
    expect(getTheme()).toBe("light");
  });

  it("still switches when storage is unavailable", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("storage blocked");
    });
    expect(() => setTheme("dark")).not.toThrow();
    expect(getTheme()).toBe("dark");
  });

  it("backs Nature 700 utilities with readable dark theme tokens", async () => {
    const globals = await readFile(
      resolve(process.cwd(), "src/app/globals.css"),
      "utf8",
    );
    const theme = await readFile(
      resolve(process.cwd(), "src/app/visual-theme.css"),
      "utf8",
    );
    const [lightBlock = "", darkBlock = ""] = theme.split(
      ':root[data-theme="dark"]',
    );

    for (const name of natureColors) {
      expect(globals).toContain(
        `--color-${name}-700: var(--town-${name}-700);`,
      );
      const light = lightBlock.match(
        new RegExp(`--town-${name}-700:\\s*(#[0-9a-f]{6})`, "u"),
      )?.[1];
      const dark = darkBlock.match(
        new RegExp(`--town-${name}-700:\\s*(#[0-9a-f]{6})`, "u"),
      )?.[1];
      const tintBase = globals.match(
        new RegExp(`--color-${name}-500:\\s*(#[0-9a-f]{6})`, "u"),
      )?.[1];
      expect(light).toMatch(/^#[0-9a-f]{6}$/u);
      expect(dark).toMatch(/^#[0-9a-f]{6}$/u);
      expect(tintBase).toMatch(/^#[0-9a-f]{6}$/u);
      expect(
        contrastRatio(dark!, mixHex(tintBase!, "#1e1e1a", 0.1)),
      ).toBeGreaterThanOrEqual(4.5);
    }
  });

  it("keeps Town BlockNote overrides above third-party dark defaults", async () => {
    const editorCss = await readFile(
      resolve(
        process.cwd(),
        "src/features/rooms/documents/room-document-blocknote.css",
      ),
      "utf8",
    );
    const readOnlyCss = await readFile(
      resolve(process.cwd(), "src/components/read-only-blocknote-document.css"),
      "utf8",
    );

    expect(editorCss).toContain(
      ".bn-root.bn-mantine.room-document-blocknote__view {",
    );
    expect(readOnlyCss).toContain(
      ".bn-root.bn-mantine.read-only-blocknote-document__view {",
    );
  });
});
