import { describe, expect, it } from "vitest";
import { decodeMail, parseAddresses } from "./connector-mail.js";

describe("Gmail recipient groups", () => {
  it("reads an undisclosed-recipient message with an empty To group", () => {
    const mail = decodeMail("gmail", {
      id: "message_group",
      payload: {
        mimeType: "text/plain",
        headers: [
          { name: "From", value: "sender@example.test" },
          { name: "To", value: "Undisclosed recipients:;" },
        ],
        body: { data: Buffer.from("Announcement").toString("base64url") },
      },
    });
    expect(mail).toMatchObject({ to: [], bodyText: "Announcement" });
  });

  it("keeps every group member and standalone mailbox in source order", () => {
    expect(
      parseAddresses(
        "Release team: Alice <alice@example.test>, Bob <bob@example.test>;, Carol <carol@example.test>, Observers: observer@example.test;",
      ),
    ).toEqual([
      { email: "alice@example.test", name: "Alice" },
      { email: "bob@example.test", name: "Bob" },
      { email: "carol@example.test", name: "Carol" },
      { email: "observer@example.test" },
    ]);
  });

  it("preserves draft Cc and Bcc members without inventing group addresses", () => {
    const draft = decodeMail(
      "gmail",
      {
        id: "draft_message",
        messageText: "Draft body",
        payload: {
          headers: [
            { name: "Cc", value: "Reviewers: reviewer@example.test;" },
            { name: "Bcc", value: "Hidden: hidden@example.test;, Empty:;" },
          ],
        },
      },
      false,
      true,
    );
    expect(draft.cc).toEqual([{ email: "reviewer@example.test" }]);
    expect(draft.bcc).toEqual([{ email: "hidden@example.test" }]);
  });

  it("removes address comments without changing a quoted local part", () => {
    const mail = decodeMail("gmail", {
      id: "message_comments",
      messageText: "Body",
      payload: {
        headers: [
          {
            name: "To",
            value:
              'Dr. Alice <alice@example.test>, (reviewer) bob (note) @example.test, "carol.smith"@example.test, café@example.test, "\u7528\u6237"@example.test, diana@example (routing).test, eric@éxample.test, frank@[127.0.0.1], grace@[IPv6:2001:db8::1]',
          },
        ],
      },
    });
    expect(mail.to).toEqual([
      { email: "alice@example.test", name: "Dr. Alice" },
      { email: "bob@example.test" },
      { email: "carol.smith@example.test" },
      { email: "café@example.test" },
      { email: "\u7528\u6237@example.test" },
      { email: "diana@example.test" },
      { email: "eric@éxample.test" },
      { email: "frank@[127.0.0.1]" },
      { email: "grace@[IPv6:2001:db8::1]" },
    ]);
  });

  it.each([
    '"alice,bob"@example.test',
    '"alice\\"bob"@example.test',
    '"alice\u0001bob"@example.test',
    '"alice "@example.test',
    '" alice"@example.test',
    '"a..b"@example.test',
  ])(
    "rejects a local part that cannot be represented safely: %j",
    (address) => {
      expect(() =>
        decodeMail("gmail", {
          id: "message_quoted",
          messageText: "Body",
          payload: { headers: [{ name: "To", value: address }] },
        }),
      ).toThrow(
        "An email address in the original message cannot be decoded safely.",
      );
    },
  );

  it.each([
    "alice@exa\u00a0mple.test",
    "alice@[a\\ b]",
    "alice@[a b]",
    "alice@[1.2.3.4,bob]",
    "alice@[\\[]",
    'alice@[a"b]',
  ])("rejects an unsafe domain without rewriting it: %j", (address) => {
    expect(() =>
      decodeMail("gmail", {
        id: "message_domain",
        messageText: "Body",
        payload: { headers: [{ name: "To", value: address }] },
      }),
    ).toThrow(
      "An email address in the original message cannot be decoded safely.",
    );
  });

  it.each([
    "Team: broken, Bob <bob@example.test>;",
    "Team: alice@example.test",
    "<alice@example.test><bob@example.test>",
  ])("rejects the complete malformed header %j", (header) => {
    expect(() => parseAddresses(header)).toThrow(
      "An email address in the original message cannot be decoded safely.",
    );
  });
});
