# Document Model

Document Model holds the pure, schema-versioned model of a Room Document: the BlockNote schema, Yjs assembly and validation, and deterministic state helpers, shared by Web and the Document Runtime.

Plain-text exports retain both the name and caption of media blocks. Identical names and captions appear once, and unlabeled media retains its Document Asset reference.

Commands, conventions and boundaries are in [AGENTS.md](./AGENTS.md).
