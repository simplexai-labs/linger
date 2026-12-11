import { BlockNoteEditor, type PartialBlock } from "@blocknote/core";
import { blocksToYXmlFragment } from "@blocknote/core/yjs";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { describe, expect, it } from "vitest";
import * as Y from "yjs";
import {
  exportRoomDocumentRevision,
  fingerprintRoomDocumentState,
  inspectRoomDocumentState,
} from "./index.js";

const markdownParser = unified().use(remarkParse);

describe("nested Markdown exports", () => {
  it.each([
    "paragraph",
    "heading",
    "bulletListItem",
    "numberedListItem",
    "checkListItem",
  ] as const)("retains media and toggle semantics below a %s", async (type) => {
    const input = exportInput([
      {
        id: "block_parent",
        type,
        content: "Parent",
        children: [
          {
            id: "block_file",
            type: "file",
            props: {
              url: "document-asset:asset_file",
              name: "report.pdf",
              caption: "Attachment summary",
            },
          },
          {
            id: "block_toggle",
            type: "toggleListItem",
            content: "Expandable",
            children: [
              { id: "block_detail", type: "paragraph", content: "Detail text" },
            ],
          },
        ],
      },
    ]);
    const original = input.state.stateBytes.slice();
    const result = await exportRoomDocumentRevision(input);
    const markdown = new TextDecoder().decode(result.bytes);
    expect(markdown).toContain(
      "[Attachment summary (application/pdf)](document-asset:asset_file)",
    );
    expect(markdown).toContain("<summary>Expandable</summary>");
    expect(markdown).toContain("Detail text");
    if (type.endsWith("ListItem")) {
      const tree = markdownParser.parse(markdown);
      expect(tree.children).toHaveLength(1);
      const list = tree.children[0];
      expect(list?.type).toBe("list");
      if (list?.type !== "list") throw new Error("Expected one parent list");
      expect(list.children).toHaveLength(1);
      expect(
        list.children[0]!.children.some(
          (node) => node.type === "html" && node.value.includes("<details>"),
        ),
      ).toBe(true);
    }
    expect(result.completeReferences.documentAssetIds).toEqual(["asset_file"]);
    expect(await exportRoomDocumentRevision(input)).toEqual(result);
    expect(input.state.stateBytes).toEqual(original);
  });

  it.each([
    { type: "bulletListItem" },
    { type: "numberedListItem", props: { start: 10 } },
  ] as const)(
    "keeps descendants inside a $type with first-line padding",
    async (parentBlock) => {
      const contents = [
        " Parent",
        "  Parent",
        "   Parent",
        "\tParent",
        "    Parent",
        "",
        [
          { type: "text" as const, text: " ", styles: {} },
          {
            type: "text" as const,
            text: "Parent",
            styles: { bold: true as const },
          },
        ],
      ];
      for (const content of contents) {
        const result = await exportRoomDocumentRevision(
          exportInput([
            {
              id: "block_padded_parent",
              ...parentBlock,
              content,
              children: [
                { id: "block_child", type: "bulletListItem", content: "Child" },
                {
                  id: "block_file",
                  type: "file",
                  props: {
                    url: "document-asset:asset_file",
                    name: "report.pdf",
                    caption: "Attachment summary",
                  },
                },
                {
                  id: "block_toggle",
                  type: "toggleListItem",
                  content: "Expandable",
                  children: [
                    {
                      id: "block_detail",
                      type: "paragraph",
                      content: "Detail text",
                    },
                  ],
                },
              ],
            },
          ]),
        );
        const tree = markdownParser.parse(
          new TextDecoder().decode(result.bytes),
        );
        expect(tree.children).toHaveLength(1);
        const parent = tree.children[0];
        if (parent?.type !== "list")
          throw new Error("Expected the parent list");
        expect(parent.children).toHaveLength(1);
        const descendants = parent.children[0]!.children;
        expect(descendants.some((node) => node.type === "list")).toBe(true);
        expect(
          descendants.some(
            (node) =>
              node.type === "paragraph" &&
              node.children.some(
                (child) =>
                  child.type === "link" &&
                  child.url === "document-asset:asset_file",
              ),
          ),
        ).toBe(true);
        expect(
          descendants.some(
            (node) => node.type === "html" && node.value.includes("<details>"),
          ),
        ).toBe(true);
      }
    },
  );

  it("keeps custom children inside an empty parent list item", async () => {
    const input = exportInput([
      {
        id: "block_empty_parent",
        type: "bulletListItem",
        content: "",
        children: [
          {
            id: "block_toggle",
            type: "toggleListItem",
            content: "Expandable",
            children: [
              { id: "block_detail", type: "paragraph", content: "Detail text" },
            ],
          },
        ],
      },
    ]);
    const result = await exportRoomDocumentRevision(input);
    const tree = markdownParser.parse(new TextDecoder().decode(result.bytes));
    expect(tree.children).toHaveLength(1);
    const parent = tree.children[0];
    if (parent?.type !== "list") throw new Error("Expected the parent list");
    expect(parent.children).toHaveLength(1);
    expect(
      parent.children[0]!.children.some(
        (node) => node.type === "html" && node.value.includes("<details>"),
      ),
    ).toBe(true);
  });

  it("keeps a deeply nested toggle inside its ordered and unordered parents", async () => {
    const input = exportInput([
      {
        id: "block_outer",
        type: "bulletListItem",
        content: "Outer",
        children: [
          {
            id: "block_inner",
            type: "numberedListItem",
            content: "Inner",
            children: [
              {
                id: "block_toggle",
                type: "toggleListItem",
                content: "Expandable",
                children: [
                  {
                    id: "block_code",
                    type: "codeBlock",
                    props: { language: "text" },
                    content: "  indented\n\nlast line",
                  },
                ],
              },
            ],
          },
        ],
      },
    ]);
    const result = await exportRoomDocumentRevision(input);
    const tree = markdownParser.parse(new TextDecoder().decode(result.bytes));
    expect(tree.children).toHaveLength(1);
    const outer = tree.children[0];
    if (outer?.type !== "list") throw new Error("Expected the outer list");
    const inner = outer.children[0]!.children.find(
      (node) => node.type === "list",
    );
    expect(inner?.ordered).toBe(true);
    const contents = inner?.children[0]?.children ?? [];
    expect(
      contents.some(
        (node) => node.type === "html" && node.value.includes("<details>"),
      ),
    ).toBe(true);
    expect(contents.find((node) => node.type === "code")?.value).toBe(
      "  indented\n\nlast line",
    );
  });
});

function exportInput(blocks: PartialBlock[]) {
  const document = new Y.Doc({ gc: true });
  const editor = BlockNoteEditor.create({ initialContent: blocks });
  try {
    blocksToYXmlFragment(
      editor,
      editor.document,
      document.getXmlFragment("prosemirror"),
    );
    const stateBytes = Y.encodeStateAsUpdate(document);
    const inspection = inspectRoomDocumentState(stateBytes);
    const stateHash = fingerprintRoomDocumentState(document);
    return {
      revisionId: "revision_nested_markdown",
      schemaVersion: 1,
      state: {
        stateBytes,
        bytesSha256: stateHash,
        stateVector: Y.encodeStateVector(document),
        stateHash,
        stateHashVersion: 1 as const,
        completeReferences: inspection.completeReferences,
        warnings: [],
      },
      assetManifest: inspection.completeReferences.documentAssetIds.map(
        (id) => ({
          id,
          mediaType: "application/pdf",
          sizeBytes: 1,
          sha256: "a".repeat(64),
        }),
      ),
      format: "markdown" as const,
    };
  } finally {
    editor.unmount();
    document.destroy();
  }
}
