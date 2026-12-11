# Personal Wiki Extraction Prompts

The complete extraction rules for each node type are stored separately in `personal/*.md`.
[`personal-wiki-node-types.ts`](../../src/llm-wiki/personal-wiki-node-types.ts) only registers directories, fields,
sections, relations, graph types, and `promptFile`; at generation time it reads the full Markdown file, and
[`personal-wiki-policy.ts`](../../src/llm-wiki/personal-wiki-policy.ts) assembles it into the Wiki generation request sent to the Owner Agent Runtime.
Do not compress the complete rules back into a one-sentence `instructions` in the registry, and do not edit `node_modules` directly.

## Where to View and Change

| Type    | Complete Prompt                   | Source of the original stable rules                                                                                                                                                                                                                           |
| ------- | --------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Session | [session.md](personal/session.md) | Session extraction contract paired with [session-meeting-note.md](personal/session-meeting-note.md) (v4.6.2) and [session-evidence.md](personal/session-evidence.md); the current two sections (`Meeting Notes`, `Action Items`) follow `personal/session.md` |
| Client  | [client.md](personal/client.md)   | Cross-session merging, organization identification, evidence rules, and Client body sections from Memory `sync/client-memory/client-memory.md`; Sessionly CRM filtering rules                                                                                 |
| Contact | [contact.md](personal/contact.md) | Person identification, unknown-organization handling, cross-session history, and Contact body sections from the same Client Memory template; Sessionly CRM filtering rules                                                                                    |
| Project | [project.md](personal/project.md) | Routing, grouping, continuity, project sections, and commitment rules from `sync/daily/daily.md`, referenced by Memory `sync/project/project.md` through `project-rules.ts`                                                                                   |
| Topic   | [topic.md](personal/topic.md)     | Concept/project classification boundaries from the original node registry; the old Memory had no separate Topic template, so field and section descriptions follow the current page contract                                                                  |

The original templates are in [`apps/node-services/prompts/memory/sync`](../memory/sync/). The historical templates are kept to trace migration semantics; the current Session and the separate Daily/Weekly use the Prompts of their owning services.
At runtime, no role reads another role's source code or Prompts.

Every new Prompt must explain all registered fields and sections, not just list their names. The registry and JSON Schema
still decide which fields may be written; the Markdown explains what each part should contain, how to judge it, and how to handle insufficient evidence.
When rules change, update the registry, read compatibility, tests, and user-facing documentation together; keep source attribution and degree of certainty.

## Migration Adaptation, Not Restoring the Old Pipeline

- Source-specific write paths become the pages defined by this
  `wiki_projection` and the registry; do not stuff the old multi-file output envelope into single-page JSON.
- Original evidence becomes the current raw catalog, `source_refs`, and in-page citations; links between generated Wiki pages are only for navigation.
  Do not reuse old Session file paths as source evidence, and do not invent `Daily`, person, or project identities.
- Client / Contact organization and person filtering and history merging are kept; the old "read only the CRM cache, never the transcript" restriction
  becomes verifying the authoritative Raw supplied in this run. Standards such as organization/person splitting, low-confidence contacts for unknown organizations, and not merging same-name people stay unchanged.
  Contacts include internal colleagues and external people under the same identity and ongoing-relationship criteria; shared organization membership is neither an exclusion nor sufficient evidence by itself.
  Clients remain external organizations; allowing internal Contacts does not create a Client page for the Human's own organization.
  Contact pages open with the person's relationship to the Human, then explain supported responsibilities and collaboration across interactions. Communication patterns stay scoped and attributed; forwarded text, templates, email prefixes, and copied recipients do not establish personal identity, preferences, or responsibility.
- Project keeps coarse-grained parent projects, directions, explicit anchor routing, stable names/aliases, cross-project isolation, and status continuity.
  Coarse page granularity still allows distinct stable directions within a parent project. An update may touch every supported direction; organize each around its goal, supported responsibility, current state, and outcome while keeping tasks inside those directions or core sections. Page paths, registered sections, and section budgets stay unchanged.
  Old `Next Steps` go into `Open Items`; `Related People` and background such as owner, phase, and time go into
  `Project Summary`; `Routing Notes` go into `Change Log`; `Source Links` are adapted to current source citations.
  Do not sneak old frontmatter fields into the restricted JSON Schema.
- Session uses two sections: Meeting Notes and Action Items. The model writes each section as a structured JSON value (Meeting Notes as a Markdown string, Action Items as `{text, details?, owner?, deadline?, resources?, priority?, evidence}` objects) plus a top-level `source_readable` boolean; the app renders the `Action:` / `Details:` / `Owner:` / `Deadline:` / `Resources:` / `Priority:` / `Evidence:` labels, omits absent optional attributes, and writes `None observed.` for an empty array or string.
  Do not recreate hidden CRM/Workflow cache pages, and do not modify the stable private Profile.
- Session loads the English translation of the v4.6.2 meeting notes specification in `personal/session-meeting-note.md` alongside `personal/session-evidence.md`:
  the generation instructions embed the full text of these files, and a missing or empty file fails.
  `session.md` defines the Session contract, section mapping, and identity/evidence boundaries:
  `Meeting Notes` holds the single complete working-notes body (a brief 1-2 sentence unheaded top overview paragraph for non-attendees, followed by mutually exclusive level-aligned flat `###` blocks broken out of speaking order, telegraphic single-line direct phrases with `**Label**: ...` level-1 coordinates and clean unbolded level-2 children, active voice free of filler and reporting shells, restrained ASR homophone correction, accurate certainty boundaries, paired numeric fidelity, and graceful degradation for noise or mic-check recordings).
  `Action Items` implements v4.6.2 Section 3's restrained, high-signal next steps (`text` as the concise verb-led action title, optional `details` for delivery scope/purpose/preconditions, optional explicit `owner` / `deadline` / `resources` / `priority`, and `evidence`).
  Both the opening overview paragraph and every `###` block in `Meeting Notes` (or the degraded body when no `###` heading is present) must include a nearby `[[source:<raw_ref>]]` citation; even with a single source, listing only `source_refs` is not enough. Writes and candidate page validation reject blocks missing citations, and the product reader strips rendered citations automatically so users see uncluttered working notes.
  For explicit Markdown layout that is double-escaped as a whole, the Session renderer only decodes line breaks, keeping inline code and text; ambiguous content with code fences or mixed line breaks is not processed automatically, so that format repair does not make the model re-summarize the body.
- Daily writes only the day's summary and Weekly only the week's activity; do not restore the old Daily's User/Project/Workflow write responsibilities,
  and do not restore the old Weekly's Workflow promotion. What was migrated is the content rules they owned, not the retired storage model.

## Daily / Weekly Have Two Prompt Layers

The leading Memory summaries are still generated by their owning service and keep the original JSON/source contract:

- [`daily-summary.md`](../memory/sync/daily/daily-summary.md)
- [`weekly-user.md`](../memory/sync/weekly/weekly-user.md)

These two also keep the old templates' detailed definition of each section. Daily/Weekly are generated independently by Memory's periodic report runner and published as PostgreSQL Raw sources; they are not Wiki node types, and their Prompts are not maintained in this directory.

## Validation and Deployment

- Contact Basic Info is authored as a cited `intro` plus `details`; Relationship
  Context and Collaboration Style are rewritten narratives. Project Directions
  is authored as a `directions` array with a name, current state and evidence for
  each durable work area, plus nullable goal, owner, outcome and evidence date.
  On an existing page each of these sections may be kept as it is, like any summary.
  The renderer produces the existing Markdown sections and direction headings;
  no persisted fields, page paths, or cross-process contracts change.
- A section is kept when this run's evidence adds or changes nothing it
  describes; a written section reorganizes its existing facts under the current
  rules. A rewritten summary's citations must survive in the text the write
  authored (its written summaries and the entries it added, merged or changed),
  so a fact may move to another section. Entries left as they were do not
  count, and dropping a citation needs that section's own `removed_refs`. Structural
  checks enforce authoring shapes, unique direction names and evidence references,
  not the semantic completeness of the model's grouping.
- `personal-wiki-prompts.llm-wiki.test.ts` checks that each type's complete Markdown is injected and every field/section is described,
  and locks the key semantics of the original Project, CRM, Session, Daily, and Weekly rules.
- Runtime Wiki backend tests check that the request actually sent contains the detailed rules; Memory `wiki-period-scope.test.ts`
  checks that `--wiki-only` really loads the detailed Daily/Weekly templates while keeping the original write scope.
- A missing or empty Prompt must fail; it must not silently fall back to a one-sentence description.
- Both `src/` and the compiled `dist/` read assets from `prompts/llm-wiki/` at the node-services package root.
  The Docker runtime image copies this directory explicitly; copying only `dist/` is not enough to deploy the full generation capability.
- These tests verify rule assembly and the structural contract; they do not replace quality regression on real model output.

## Pattern: Daily → Weekly

`Pattern` is a required section of the separate Daily and Weekly reports (which read raw daily conversations, transcripts, and Pocket Notes directly); with no qualifying observation the app renders `None observed.`. Session pages no longer carry a separate `Pattern` section.

- Daily: extract transferable user work principles directly from the day's raw conversations and recordings.
- Weekly: summarize repetitions, changes, withdrawals, and conflicts supported by independent evidence, keeping the original dates and scope.
- Do not infer hidden psychology, and do not automatically update the private Profile.

Newly generated Sessions must satisfy the two-section Schema (`Meeting Notes`, `Action Items`); safely published legacy history (six-, seven-, or eight-section Session pages) inherited unchanged still follows candidate validation's compatibility rules, and unrelated refreshes are not forced to rewrite history. When actually updating an old page, keep every fact that still holds in full, merge legacy summary/discussion/decisions into `Meeting Notes` without duplication, and keep focused post-meeting deliverables in `Action Items`.

Tests cover two-section writes, inheritance and post-edit validation of legacy Session pages, old and new reads of recall cards, and periodic Prompt assembly. Coverage, duplication, status accuracy, and latency of real models are compared separately on samples.
