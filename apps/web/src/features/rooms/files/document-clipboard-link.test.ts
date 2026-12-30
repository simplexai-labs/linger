// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { defineGlobalProperty } from "@/test/global-properties";

import {
  readDocumentClipboardLink,
  writeDocumentLinkClipboard,
} from "./document-clipboard-link";

describe("Document clipboard links", () => {
  it("accepts matching canonical plain text and rich Document metadata", () => {
    const url = `${window.location.origin}/t/tenant-1/documents/document-1`;
    expect(
      readDocumentClipboardLink(
        {
          getData: (type) =>
            type === "text/html"
              ? `<a href="${url}" data-linger-document-id="document-1" data-linger-tenant-id="tenant-1">Launch plan</a>`
              : url,
        },
        window.location.origin,
      ),
    ).toEqual({
      documentId: "document-1",
      tenantId: "tenant-1",
      title: "Launch plan",
      url,
    });
  });

  it("rejects rich metadata that does not match the canonical URL", () => {
    const url = `${window.location.origin}/t/tenant-1/documents/document-1`;
    expect(
      readDocumentClipboardLink(
        {
          getData: (type) =>
            type === "text/html"
              ? `<a href="${url}" data-linger-document-id="document-other" data-linger-tenant-id="tenant-1">Wrong</a>`
              : url,
        },
        window.location.origin,
      ),
    ).toBeUndefined();
  });

  describe("writeDocumentLinkClipboard", () => {
    afterEach(() => {
      vi.unstubAllGlobals();
      vi.restoreAllMocks();
    });

    it("writes both plain URL and rich HTML via desktop IPC when available without requiring browser user activation", async () => {
      const writeClipboard = vi.fn(async () => true);
      const navWriteText = vi.fn(async () => {
        throw new DOMException("Write permission denied.", "NotAllowedError");
      });
      vi.stubGlobal("lingerDesktop", {
        artifactPreview: { writeClipboard },
      });
      defineGlobalProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: navWriteText },
      });

      const url = `${window.location.origin}/t/tenant-1/documents/document-1`;
      await writeDocumentLinkClipboard({
        documentId: "document-1",
        tenantId: "tenant-1",
        title: "Q4 <Launch> & Plan",
        url,
      });

      expect(writeClipboard).toHaveBeenCalledExactlyOnceWith({
        text: url,
        html: `<a href="${url}" data-linger-document-id="document-1" data-linger-tenant-id="tenant-1">Q4 &lt;Launch&gt; &amp; Plan</a>`,
      });
      expect(navWriteText).not.toHaveBeenCalled();
    });

    it("falls back to browser clipboard when desktop IPC returns false or is absent", async () => {
      const writeClipboard = vi.fn(async () => false);
      const navWriteText = vi.fn(async () => undefined);
      vi.stubGlobal("lingerDesktop", {
        artifactPreview: { writeClipboard },
      });
      defineGlobalProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: navWriteText },
      });

      const url = `${window.location.origin}/t/tenant-1/documents/document-2`;
      await writeDocumentLinkClipboard({
        documentId: "document-2",
        tenantId: "tenant-1",
        title: "Notes",
        url,
      });

      expect(writeClipboard).toHaveBeenCalledOnce();
      expect(navWriteText).toHaveBeenCalledExactlyOnceWith(url);
    });
  });
});
