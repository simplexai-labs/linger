# Daily Sync Prompts

The single daily prompt summarizes already-generated session memory for one
local date. Formal and test runners use the same prompt with different input
collection paths.

Files:

- `daily-summary.md`: the shared daily memory sync prompt. It accepts either
  the normal Room/runtime collection or prepared conversation evidence, and
  uses the owner's selected language or infers it from that day's evidence
  when no language is set.
