import fs from "node:fs/promises";
import type postgres from "postgres";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  mailHeader,
  syncMyPagesChunkSources,
} from "../../src/memory/my-pages-chunk-sources.js";
import { contentHash } from "../../src/memory/search/source-store.js";

const identity = {
  agent_id: "agent_1",
  tenant_id: "tenant_1",
  user_artifact_owner_actor_id: "human_1",
};
const markdown = "# Document\n\nUnchanged original evidence.\n";
const document = {
  document_id: "document_1",
  text_source_kind: "file_version",
  text_source_id: "version_1",
  title: "Document",
  filename: "document.md",
  media_type: "text/markdown",
  origin_kind: "my_pages",
  folder_path: "Personal",
  markdown_sha256: contentHash(markdown),
  // 01:00 on 2026-09-30 in the tests' time zone, still 2026-09-29 in UTC.
  created_at: new Date("2026-09-29T17:00:00Z"),
};
const scanStartedAt = new Date("2026-09-29T00:00:00Z");

afterEach(() => vi.restoreAllMocks());

function fixture(cached = false, documents = [document], text = markdown) {
  const sql = vi.fn(async (parts: TemplateStringsArray) => {
    const query = parts.join("?");
    if (query.includes("clock_timestamp() AS scan_started_at"))
      return [{ ...identity, scan_started_at: scanStartedAt }];
    if (query.includes("memory_source.personal_documents(")) return documents;
    if (query.includes("memory_source.personal_document_markdown("))
      return documents.map((entry) => ({
        document_id: entry.document_id,
        markdown: text,
      }));
    if (query.includes("version.content"))
      return cached
        ? [{ document_id: document.document_id, content: markdown }]
        : [];
    return [];
  });
  Object.assign(sql, { json: (value: unknown) => value });
  const ingest = vi.fn(async () => true);
  return {
    sql,
    ingest,
    options: {
      agentId: identity.agent_id,
      ingest,
      sql: sql as unknown as postgres.Sql,
    },
  };
}

function queries(test: ReturnType<typeof fixture>): string[] {
  return test.sql.mock.calls.map(([parts]) => parts.join("?"));
}

describe("read-only Document chunk ingestion", () => {
  it("indexes TeamHub's normalized Markdown without writing files", async () => {
    const writes = [
      vi.spyOn(fs, "writeFile"),
      vi.spyOn(fs, "rename"),
      vi.spyOn(fs, "unlink"),
      vi.spyOn(fs, "rm"),
      vi.spyOn(fs, "mkdir"),
    ];
    const test = fixture();
    await expect(syncMyPagesChunkSources(test.options)).resolves.toMatchObject({
      indexed: 1,
      retired: 0,
    });
    expect(test.ingest).toHaveBeenCalledWith(
      expect.objectContaining({
        identity,
        sourceVersion: "version_1",
        contentHash: contentHash(markdown),
        // The version's local date, not its UTC date.
        date: "2026-09-30",
        metadata: expect.objectContaining({ document_id: "document_1" }),
      }),
      markdown,
    );
    for (const write of writes) expect(write).not.toHaveBeenCalled();
  });

  it("indexes imported mail as its own origin", async () => {
    const test = fixture(false, [
      { ...document, origin_kind: "mail", folder_path: "" },
    ]);
    await expect(syncMyPagesChunkSources(test.options)).resolves.toMatchObject({
      indexed: 1,
    });
    const [source] = test.ingest.mock.calls[0]! as unknown as [
      { originKind: string; metadata: Record<string, string> },
    ];
    expect(source.originKind).toBe("mail");
    expect(source.metadata).not.toHaveProperty("folder_path");
  });

  it("dates and names imported mail by its own header, not the import", async () => {
    const message = [
      "# Re: Atlas statement of work",
      "",
      "- Provider: gmail",
      "- Message ID: `m1`",
      "- Thread ID: `t1`",
      // 23:30 in UTC is already Jul 3 in the tests' time zone.
      "- Timestamp: Thu, 2 Jul 2026 15:30:00 -0800",
      "- Direction: inbound (received by mailbox owner)",
      "- From: Tom <tom@example.test>",
      "",
      "# Not the subject",
      "",
      "Please send the revised plan next Tuesday.",
      "",
    ].join("\n");
    const test = fixture(
      false,
      [
        {
          ...document,
          origin_kind: "mail",
          folder_path: "",
          title: "gmail-message-1.md",
          filename: "gmail-message-1.md",
          markdown_sha256: contentHash(message),
        },
      ],
      message,
    );
    await syncMyPagesChunkSources(test.options);
    expect(test.ingest).toHaveBeenCalledWith(
      expect.objectContaining({
        originKind: "mail",
        date: "2026-07-03",
        title: "Re: Atlas statement of work",
      }),
      message,
    );
  });

  it("keeps the import time and file name when the mail header has neither", async () => {
    const message = "# \n\n- Timestamp: unknown\n\nBody.\n";
    const test = fixture(
      false,
      [
        {
          ...document,
          origin_kind: "mail",
          folder_path: "",
          title: "gmail-message-2.md",
          markdown_sha256: contentHash(message),
        },
      ],
      message,
    );
    await syncMyPagesChunkSources(test.options);
    expect(test.ingest).toHaveBeenCalledWith(
      expect.objectContaining({
        date: "2026-09-30",
        title: "gmail-message-2.md",
      }),
      message,
    );
  });

  it("reads the mail header only from imported mail", async () => {
    const page = "# My notes\n\n- Timestamp: Thu, 2 Jul 2026 15:30:00 +0800\n";
    const test = fixture(
      false,
      [{ ...document, markdown_sha256: contentHash(page) }],
      page,
    );
    await syncMyPagesChunkSources(test.options);
    expect(test.ingest).toHaveBeenCalledWith(
      expect.objectContaining({ date: "2026-09-30", title: "Document" }),
      page,
    );
  });

  it("reads no Markdown for a Document whose indexed text is current", async () => {
    const test = fixture(true);
    await syncMyPagesChunkSources(test.options);
    expect(
      queries(test).some((query) =>
        query.includes("memory_source.personal_document_markdown("),
      ),
    ).toBe(false);
    expect(test.ingest).toHaveBeenCalledWith(expect.anything(), markdown);
  });

  it("defers a Document published between its inventory and Markdown reads", async () => {
    const replacement = "# Document\n\nA newly published revision.\n";
    const racing = fixture(false, [document], replacement);
    await expect(syncMyPagesChunkSources(racing.options)).resolves.toEqual({
      identity,
      indexed: 0,
      retired: 0,
      skipped: 1,
    });
    expect(racing.ingest).not.toHaveBeenCalled();

    const settled = fixture(
      false,
      [
        {
          ...document,
          text_source_id: "version_2",
          markdown_sha256: contentHash(replacement),
        },
      ],
      replacement,
    );
    await syncMyPagesChunkSources(settled.options);
    expect(settled.ingest).toHaveBeenCalledWith(
      expect.objectContaining({
        sourceVersion: "version_2",
        sourceUri: "teamhub://documents/document_1/versions/version_2",
        contentHash: contentHash(replacement),
      }),
      replacement,
    );
  });

  it("does not relabel cached old text as the new Version when Markdown disappears", async () => {
    const replacement = "# Document\n\nA newly published revision.\n";
    const test = fixture(true, [
      {
        ...document,
        text_source_id: "version_2",
        markdown_sha256: contentHash(replacement),
      },
    ]);
    const read = test.sql.getMockImplementation()!;
    test.sql.mockImplementation(async (parts: TemplateStringsArray) =>
      parts.join("").includes("memory_source.personal_document_markdown(")
        ? []
        : read(parts),
    );

    await expect(syncMyPagesChunkSources(test.options)).resolves.toMatchObject({
      indexed: 0,
      skipped: 1,
    });
    expect(test.ingest).not.toHaveBeenCalled();
    expect(
      queries(test).find((query) =>
        query.includes("DELETE FROM memory_index.sources"),
      ),
    ).toContain("<> ALL(");
  });

  it("keeps indexing unchanged and independently stable Documents while one publication moves", async () => {
    const moved = { ...document, document_id: "document_2" };
    const test = fixture(true, [document, moved]);
    const read = test.sql.getMockImplementation()!;
    test.sql.mockImplementation(async (parts: TemplateStringsArray) =>
      parts.join("").includes("memory_source.personal_document_markdown(")
        ? [
            {
              document_id: moved.document_id,
              markdown: "# Document\n\nChanged during the read.\n",
            },
          ]
        : read(parts),
    );

    await expect(syncMyPagesChunkSources(test.options)).resolves.toMatchObject({
      indexed: 1,
      skipped: 1,
    });
    expect(test.ingest).toHaveBeenCalledTimes(1);
    expect(test.ingest).toHaveBeenCalledWith(
      expect.objectContaining({
        sourceUri: "teamhub://documents/document_1/versions/version_1",
      }),
      markdown,
    );
  });

  it("names a native Document by its body without a Version", async () => {
    const test = fixture(false, [
      { ...document, text_source_kind: "native_body", text_source_id: "12" },
    ]);
    await syncMyPagesChunkSources(test.options);
    const [source] = test.ingest.mock.calls[0]! as unknown as [
      { sourceUri: string; sourceVersion: string },
    ];
    expect(source).toMatchObject({
      sourceUri: "teamhub://documents/document_1",
      sourceVersion: "12",
    });
  });

  it("deletes scoped sources of documents missing from the authoritative inventory", async () => {
    const test = fixture(false, []);
    await syncMyPagesChunkSources(test.options);
    const deletes = queries(test).filter((query) =>
      query.includes("DELETE FROM memory_index.sources"),
    );
    expect(deletes).toHaveLength(1);
    expect(deletes[0]).toContain("updated_at <");
    expect(deletes[0]).toContain("origin_kind IN ('my_pages', 'mail')");
  });

  it("reports an ingestion failure without deleting the source", async () => {
    const test = fixture();
    test.ingest.mockRejectedValueOnce(new Error("database unavailable"));
    await expect(syncMyPagesChunkSources(test.options)).rejects.toThrow(
      "My Pages Chunk ingestion failed for 1 source(s)",
    );
    const deletes = queries(test).filter((query) =>
      query.includes("DELETE FROM memory_index.sources"),
    );
    expect(deletes[0]).toContain("<> ALL(");
  });

  it("does nothing for an Agent that is not an Another Me", async () => {
    const sql = vi.fn(async () => []);
    Object.assign(sql, { json: (value: unknown) => value });
    const ingest = vi.fn(async () => true);
    await expect(
      syncMyPagesChunkSources({
        agentId: "agent_unknown",
        ingest,
        sql: sql as unknown as postgres.Sql,
      }),
    ).resolves.toEqual({ indexed: 0, retired: 0, skipped: 0 });
    expect(ingest).not.toHaveBeenCalled();
  });
});

describe("mail header", () => {
  it("reads RFC 2822 and RFC 3339 send times and ignores unreadable ones", () => {
    for (const [stamp, iso] of [
      ["Sun, 4 Oct 2026 08:11:23 -0700 (MST)", "2026-10-04T15:11:23.000Z"],
      ["Tue, 20 Oct 2026 03:44:40 -0500", "2026-10-20T08:44:40.000Z"],
      ["2026-11-09T06:05:12Z", "2026-11-09T06:05:12.000Z"],
    ] as const)
      expect(
        mailHeader(
          `# Subject\n\n- Timestamp: ${stamp}\n`,
        ).sentAt?.toISOString(),
      ).toBe(iso);
    expect(mailHeader("# Subject\n\n- Timestamp: unknown\n")).toEqual({
      title: "Subject",
    });
  });
});
