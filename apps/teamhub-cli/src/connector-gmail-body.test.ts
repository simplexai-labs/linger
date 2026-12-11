import { describe, expect, it } from "vitest";
import { decodeMail } from "./connector-mail.js";

const textPart = (mimeType: string, text: string) => ({
  mimeType,
  body: { data: Buffer.from(text).toString("base64url") },
});

describe("Gmail multipart bodies", () => {
  it.each(["text/plain", "text/html"])(
    "preserves sequential %s sections around an attachment",
    (mimeType) => {
      const mail = decodeMail("gmail", {
        id: "message_mixed",
        payload: {
          mimeType: "multipart/mixed",
          parts: [
            textPart(mimeType, "Opening section"),
            {
              ...textPart("text/plain", "Attachment content"),
              filename: "notes.txt",
            },
            textPart(mimeType, "Closing section"),
          ],
        },
      });
      expect(mail[mimeType === "text/html" ? "bodyHtml" : "bodyText"]).toBe(
        "Opening section\n\nClosing section",
      );
      expect(mail.attachments).toEqual([
        { name: "notes.txt", mimeType: "text/plain", isInline: false },
      ]);
    },
  );

  it("combines nested mixed and alternative containers in document order", () => {
    const mail = decodeMail("gmail", {
      id: "message_nested",
      payload: {
        mimeType: "multipart/mixed",
        parts: [
          {
            mimeType: "multipart/alternative",
            parts: [
              textPart("text/plain", "Plain opening"),
              textPart("text/html", "<p>HTML opening</p>"),
            ],
          },
          {
            mimeType: "multipart/mixed",
            parts: [
              {
                mimeType: "multipart/alternative",
                parts: [
                  textPart("text/plain", "Plain closing"),
                  textPart("text/html", "<p>HTML closing</p>"),
                ],
              },
              textPart("text/plain", "Final note"),
            ],
          },
        ],
      },
    });
    expect(mail.bodyText).toBe("Plain opening\n\nPlain closing\n\nFinal note");
    expect(mail.bodyHtml).toBe("<p>HTML opening</p>\n\n<p>HTML closing</p>");
  });

  it("keeps the last supported alternative of each body type", () => {
    const mail = decodeMail("gmail", {
      id: "message_alternatives",
      payload: {
        mimeType: "multipart/alternative",
        parts: [
          textPart("text/plain", "Plain version"),
          textPart("text/html", "<p>Early HTML version</p>"),
          textPart("text/html", "<p>Preferred HTML version</p>"),
        ],
      },
    });
    expect(mail.bodyText).toBe("Plain version");
    expect(mail.bodyHtml).toBe("<p>Preferred HTML version</p>");
  });

  it.each(["multipart/report", "multipart/x-sections"])(
    "retains the explanation and inline message in %s",
    (mimeType) => {
      const mail = decodeMail("gmail", {
        id: "message_report",
        payload: {
          mimeType,
          parts: [
            textPart("text/plain", "Delivery explanation"),
            textPart("message/delivery-status", "Action: failed"),
            {
              mimeType: "message/rfc822",
              parts: [textPart("text/plain", "Original message")],
            },
          ],
        },
      });
      expect(mail.bodyText).toBe("Delivery explanation\n\nOriginal message");
    },
  );

  it("keeps an attached message body out while retaining nested attachments", () => {
    const mail = decodeMail("gmail", {
      id: "message_forwarded",
      attachmentList: [{}, {}],
      payload: {
        mimeType: "multipart/mixed",
        parts: [
          textPart("text/plain", "Outer message"),
          {
            mimeType: "message/rfc822",
            filename: "forwarded.eml",
            body: { attachmentId: "forwarded", size: 200 },
            parts: [
              {
                mimeType: "multipart/alternative",
                parts: [
                  textPart("text/plain", "Attached plain text"),
                  textPart("text/html", "<p>Attached HTML</p>"),
                ],
              },
              {
                mimeType: "application/pdf",
                filename: "nested.pdf",
                body: { attachmentId: "nested", size: 12 },
              },
            ],
          },
        ],
      },
    });
    expect(mail.bodyText).toBe("Outer message");
    expect(mail).not.toHaveProperty("bodyHtml");
    expect(mail.attachments).toEqual([
      {
        attachmentId: "forwarded",
        name: "forwarded.eml",
        mimeType: "message/rfc822",
        sizeBytes: 200,
        isInline: false,
      },
      {
        attachmentId: "nested",
        name: "nested.pdf",
        mimeType: "application/pdf",
        sizeBytes: 12,
        isInline: false,
      },
    ]);
  });

  it("honors an attachment disposition even without a filename", () => {
    const mail = decodeMail("gmail", {
      id: "message_disposition",
      payload: {
        mimeType: "multipart/mixed",
        parts: [
          textPart("text/plain", "Outer message"),
          {
            ...textPart("text/html", "<p>Attached HTML</p>"),
            filename: "",
            headers: [{ name: "Content-Disposition", value: "Attachment" }],
          },
          {
            mimeType: "text/plain",
            filename: "",
            body: { attachmentId: "attachment_file", size: 12 },
            headers: [{ name: "Content-Disposition", value: "attachment" }],
          },
        ],
      },
    });
    expect(mail.bodyText).toBe("Outer message");
    expect(mail).not.toHaveProperty("bodyHtml");
    expect(mail.attachments).toEqual([
      {
        attachmentId: "attachment_file",
        mimeType: "text/plain",
        sizeBytes: 12,
        isInline: false,
      },
    ]);
  });

  it("does not use an attachment as a fallback for a missing outer body", () => {
    expect(() =>
      decodeMail("gmail", {
        id: "message_missing_body",
        payload: {
          mimeType: "multipart/mixed",
          parts: [
            {
              mimeType: "message/rfc822",
              filename: "forwarded.eml",
              parts: [textPart("text/plain", "Attached message")],
            },
          ],
        },
      }),
    ).toThrow("The mail body is incomplete.");
  });
});
