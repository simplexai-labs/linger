# Document Model

Document Model holds the pure, schema-versioned model of a Room Document: the BlockNote schema, Yjs assembly and validation, and deterministic state helpers, shared by Web and the Document Runtime.

Markdown exports render toggle summaries as inline HTML so their formatting and links remain usable inside `<details>`. Blank toggle titles use `Details`, while their child content remains in the exported body.

Commands, conventions and boundaries are in [AGENTS.md](./AGENTS.md).
