# Knowledge Format

Knowledge Format provides shared YAML-based parsing and serialization helpers for knowledge documents, reused by Memory, the Wiki and other knowledge code.

When repairing malformed front matter, valid mapping values keep their original spelling and comments, including plain scalars that start with YAML document-marker text. A damaged field does not turn another field's trailing comment into metadata or remove its literal closing quote. A closed quoted value followed by invalid mapping syntax remains invalid instead of losing its opening quote during repair. Escaped apostrophe pairs inside an unclosed single-quoted value do not count as a closing quote, so the existing missing-quote repair still applies.

The package has no AGENTS.md of its own; commands are the `scripts` in `package.json`, and general conventions are in the root [AGENTS.md](../../AGENTS.md).
