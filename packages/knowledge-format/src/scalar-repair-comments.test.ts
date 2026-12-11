import { expect, it } from "vitest";
import {
  normalizeOkfMarkdown,
  parseOkfFrontmatter,
  validateOkfDocument,
} from "./index.js";

it.each([
  ["title: Release # note: internal", "title", "Release"],
  [
    "resource: memory://session/1 # source: meeting",
    "resource",
    "memory://session/1",
  ],
  [
    'description: Use the literal closing quote"',
    "description",
    'Use the literal closing quote"',
  ],
  ["title: ... continued # note: draft", "title", "... continued"],
  ['description: ... quote"', "description", '... quote"'],
])(
  "preserves an already valid scalar while repairing another field: %s",
  (line, field, value) => {
    const content = `---\ntype: Memory\n${line}\ncustom: "Missing closing quote\n---\n\n# Body\n`;
    const normalized = normalizeOkfMarkdown(content);
    expect(parseOkfFrontmatter(normalized)).toMatchObject({
      fields: { [field]: value, custom: "Missing closing quote" },
      issues: [],
    });
    expect(normalized).toContain(line);
  },
);

it.each([
  '"Phase 1": kickoff',
  "'Phase 1': kickoff",
  '"Phase 1": kickoff""',
  "'Phase 1': kickoff''",
])("rejects a closed quoted value followed by mapping syntax: %s", (value) => {
  const content = `---\ntype: Memory\ntitle: ${value}\ncustom: missing: colon\n---\n`;
  const parsed = parseOkfFrontmatter(content);
  expect(parsed.fields).toBeUndefined();
  expect(parsed.issues).toMatchObject([{ code: "invalid_yaml" }]);
  expect(
    validateOkfDocument(content, { relativePath: "memory.md" }).valid,
  ).toBe(false);
  expect(normalizeOkfMarkdown(content)).toBe(content);
});

it("repairs a colon-bearing value that only parses as a standalone YAML document", () => {
  const value = '--- "a: b" # note';
  const content = `---\ntype: Memory\ntitle: ${value}\n---\n`;
  const normalized = normalizeOkfMarkdown(content);
  expect(parseOkfFrontmatter(normalized)).toMatchObject({
    fields: { title: value },
    issues: [],
  });
  expect(
    validateOkfDocument(normalized, { relativePath: "memory.md" }).valid,
  ).toBe(true);
});

it.each([
  ['"Delivery""', "Delivery"],
  ["'Delivery''", "Delivery'"],
])("retains the existing quoted-value interpretation: %s", (value, title) => {
  const content = `---\ntype: Memory\ntitle: ${value}\n---\n`;
  expect(parseOkfFrontmatter(content)).toMatchObject({
    fields: { title },
    issues: [],
  });
});

it("repairs an unclosed single-quoted value containing escaped apostrophes", () => {
  const content = "---\ntype: Memory\ntitle: 'Client''s summary\n---\n";
  const normalized = normalizeOkfMarkdown(content);
  expect(parseOkfFrontmatter(normalized)).toMatchObject({
    fields: { title: "Client''s summary" },
    issues: [],
  });
  expect(
    validateOkfDocument(normalized, { relativePath: "memory.md" }).valid,
  ).toBe(true);
  expect(normalizeOkfMarkdown(normalized)).toBe(normalized);
});
