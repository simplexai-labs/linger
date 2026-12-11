# Document source normalization

`normalizeDocumentContent` converts supported local source bytes to canonical
Markdown. Source selection uses a recognized MIME essence first, then the
filename and representation format. Generic or unspecified media types retain
those fallbacks.

Text sources accept MIME metadata such as CSV's `header=present` independently
of the character encoding. Parameters use MIME quoted-string parsing, so
`charset="UTF-8"` and semicolons inside quoted values are supported. An explicit
charset must be `utf-8` or `utf8`, case-insensitively; other declared encodings
are unsupported. Regardless of metadata, text bytes must pass strict UTF-8
decoding before format-specific conversion.

HTML uses the existing Office converter to preserve inline text, links, lists,
tables and code blocks as Markdown. HTML runs in the shared bounded normalization
worker, with remote assets, image extraction and OCR disabled. Plain text and
Markdown retain their in-process path. HTML headings omit generated anchor labels
so CommonMark readers do not display them as literal text.

SVG text is read from its XML structure, including CDATA and namespaced SVG
elements. Comments and script string contents are not document text. Invalid
XML fails with `DOCUMENT_SOURCE_INVALID`. SVG parsing uses the existing jsdom
dependency with script execution and external resources disabled, inside the
normalizer's bounded worker. One lazy DOMParser host creates lightweight XML
documents for archive entries instead of retaining a browser window per SVG.
Nested titles and descriptions are extracted once, separately from visible labels.

The response announces this behavior as normalizer version 3. A version header
change does not enqueue existing Document Versions for normalization; their
stored Markdown remains until a text sync runs again.

ZIP imports keep each extracted document's indentation and trailing spaces when
adding its filename heading. Only the canonical final newline is removed before
joining sections, so indented code blocks and Markdown hard breaks stay intact.
