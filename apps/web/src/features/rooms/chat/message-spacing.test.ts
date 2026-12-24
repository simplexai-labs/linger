// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { beforeEach, describe, expect, it } from "vitest";

const css = readFileSync(
  resolve(import.meta.dirname, "message-markdown.css"),
  "utf8",
);

beforeEach(() => {
  const style = document.createElement("style");
  style.textContent = css;
  document.head.append(style);
  document.documentElement.dataset.hanFont = "sc";
});

describe("Chinese message spacing", () => {
  it("increases ordinary message spacing without changing activity typography", () => {
    const message = document.createElement("div");
    message.className = "message-markdown";
    message.innerHTML = "<p>Message</p><ul><li>Item</li></ul>";
    document.body.append(message);
    expect(getComputedStyle(message.querySelector("p")!).lineHeight).toBe(
      "26px",
    );
    expect(getComputedStyle(message.querySelector("li")!).lineHeight).toBe(
      "26px",
    );

    message.dataset.variant = "activity-thought";
    expect(getComputedStyle(message.querySelector("p")!).lineHeight).toBe(
      "20px",
    );
    expect(getComputedStyle(message.querySelector("li")!).lineHeight).toBe(
      "20px",
    );

    message.dataset.variant = "activity-output";
    expect(getComputedStyle(message).lineHeight).toBe("1.66");
    expect(getComputedStyle(message.querySelector("p")!).lineHeight).not.toBe(
      "26px",
    );
  });
});
