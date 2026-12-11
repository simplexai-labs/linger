# Document Files

Document Files holds shared helpers for Room Document files: media type detection and Markdown processing built on unified/remark.

Media signature checks inspect bounded views of the original bytes (at most 4 KiB) without copying the full image or video. Views preserve the input's byte offset and length; image bundling uses the same bounded approach for its supported formats. Local images are also base64-encoded from a view of the supplied byte range without first copying the image bytes.

Markdown image references use the first matching definition in document order, including definitions inside lists and block quotes. Preparing or extracting images removes unused data-URI definitions from those containers while retaining definitions still used by ordinary links. `extractDocumentImages` writes percent-encoded relative filenames into Markdown image URLs while keeping literal filenames in `files`, and `bundleDocumentImages` skips `#` fragments, rejects unencoded `?`/`#`, malformed percent-encoding, and leading single-letter Windows drive-letter prefixes (such as `C:` or `a:b.md`) cross-platform, and validates decoded paths inside the playground.

There is one table from extension to representation format and media type, in the `@linger/document-files/media-type` subpath, which has no Node dependency. The CLI, Agent tools and Web all read it; Web keeps its own preview allowlist and file categories. `.m4v` is recorded as `video/mp4`. TeamHub's Go code does not use this table, so `agentsendmessage/atomic.go` and the inline playback allowlist must stay consistent with it.

The package has no AGENTS.md of its own; commands are the `scripts` in `package.json`, and general conventions are in the root [AGENTS.md](../../AGENTS.md).
