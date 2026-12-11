# Document Model

Document Model holds the pure, schema-versioned model of a Room Document: the BlockNote schema, Yjs assembly and validation, and deterministic state helpers, shared by Web and the Document Runtime.

Markdown exports preserve nested toggle details and Document Asset labels beneath ordinary blocks. Children of bullet, numbered, and checklist items remain inside their parent list item, including empty parents and mixed list nesting.

List descendants follow the first line’s CommonMark content column, including leading spaces and tab stops after unordered and ordered markers. Empty first lines and padding wider than four columns keep the one-space marker rule.

Commands, conventions and boundaries are in [AGENTS.md](./AGENTS.md).
