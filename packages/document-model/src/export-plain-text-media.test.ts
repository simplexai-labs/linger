import { BlockNoteEditor } from "@blocknote/core";
import { blocksToYXmlFragment } from "@blocknote/core/yjs";
import { describe, expect, it } from "vitest";
import * as Y from "yjs";
import {
  exportRoomDocumentRevision,
  fingerprintRoomDocumentState,
  inspectRoomDocumentState,
} from "./index.js";

type MediaType = "image" | "file" | "video" | "audio";

describe("plain-text media exports", () => {
  it.each(["image", "file", "video", "audio"] as const)(
    "retains both the %s name and its distinct caption",
    async (type) => {
      expect(
        await exportMedia(type, "Source file", "Results exclude refunds"),
      ).toBe("Source file\nResults exclude refunds\nChild explanation");
    },
  );

  it.each([
    ["Same label", "Same label", "Same label"],
    ["", "Caption only", "Caption only"],
    ["", "", "document-asset:asset_media"],
  ])(
    "keeps the label fallback for name %j and caption %j",
    async (name, caption, expected) => {
      expect(await exportMedia("file", name, caption)).toBe(
        `${expected}\nChild explanation`,
      );
    },
  );
});

async function exportMedia(type: MediaType, name: string, caption: string) {
  const document = new Y.Doc({ gc: true });
  const editor = BlockNoteEditor.create({
    initialContent: [
      {
        id: "block_media",
        type,
        props: { name, caption, url: "document-asset:asset_media" },
        children: [
          {
            id: "block_child",
            type: "paragraph",
            content: "Child explanation",
          },
        ],
      },
    ],
  });
  try {
    blocksToYXmlFragment(
      editor,
      editor.document,
      document.getXmlFragment("prosemirror"),
    );
    const stateBytes = Y.encodeStateAsUpdate(document);
    const original = stateBytes.slice();
    const inspection = inspectRoomDocumentState(stateBytes);
    const stateHash = fingerprintRoomDocumentState(document);
    const result = await exportRoomDocumentRevision({
      revisionId: "revision_plain_media",
      schemaVersion: 1,
      state: {
        stateBytes,
        bytesSha256: stateHash,
        stateVector: Y.encodeStateVector(document),
        stateHash,
        stateHashVersion: 1,
        completeReferences: inspection.completeReferences,
        warnings: [],
      },
      assetManifest: [
        {
          id: "asset_media",
          mediaType: {
            image: "image/png",
            file: "text/plain",
            video: "video/mp4",
            audio: "audio/mpeg",
          }[type],
          sizeBytes: 1,
          sha256: "a".repeat(64),
        },
      ],
      format: "plain_text",
    });
    expect(result.completeReferences.documentAssetIds).toEqual(["asset_media"]);
    expect(stateBytes).toEqual(original);
    return new TextDecoder().decode(result.bytes);
  } finally {
    editor.unmount();
    document.destroy();
  }
}
