# Applications: Independently runnable process boundaries

Each directory under `apps/` owns one deployable process.

## Common Commands

- `pnpm --filter <package-name> typecheck`: typecheck one TypeScript app.
- `pnpm --filter <package-name> test`: test one TypeScript app.

## Structure

- Each app owns its entrypoints, runtime configuration, tests, and deployment files.
- Move shared in-process behavior to `packages/` only after a real second caller exists.

## Important Conventions

- Do not import source from another `apps/*` directory (enforced by `make check-docs` via `scripts/check-repo-rules.mjs`); consume cross-process contracts from `contracts/`.
- Every deployable app registers `AGENTS.md`, a `make check-<app>` target in `FAST_CHECKS`/`HEAVY_CHECKS`, and a `scripts/check-plan.mjs` entry (enforced by `scripts/check-repo-rules.mjs`).
- Do not commit build output, logs, runtime state, or app-local `node_modules`.
