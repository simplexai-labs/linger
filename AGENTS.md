# Linger: Human and Agent collaboration centered on Rooms

Monorepo using React/Vite for Web, Go for TeamHub and the Local Computer Daemon, and TypeScript for Agent Service, Channels, Document Runtime, LLM Wiki, Memory, and Voice.

## Common Commands

- `pnpm install --frozen-lockfile --prefer-offline`: install local Node dependencies in this worktree.
- `pnpm dev`: migrate `TEAMHUB_DATABASE_URL` (PostgreSQL run by developer) and start Web, TeamHub, node-services, plus `livekit-server` and `rustxng` from `PATH` when present (no containers).
- `docker compose up --build`: build and run the full containerized stack (including PostgreSQL and LiveKit).
- `pnpm --filter @linger/web test <test-file>`: run one Web test (sets jsdom Node flags).
- `pnpm --filter @linger/node-services exec vitest run <test-file>`: run one Node Services test (including `tests/agent/`).
- `make -C apps/teamhub test`: run TeamHub unit tests.
- `pnpm contracts:generate && pnpm contracts:verify`: regenerate and verify OpenAPI consumers.
- `make check-docs`: run offline doc-link, changelog, and static repository rule checks (`scripts/check-repo-rules.mjs`).
- `make check BASE=<target-ref>`: run fast checks selected by `scripts/check-plan.mjs` since merge-base (`ALL=1` runs all; no Postgres/containers; `BASE` is required for built-in Skill immutability).
- `make check-repository-gate BASE=<target-ref>`: run migration history, commitlint, release lockfile, env inventory, changed-file format/lint/English-only, script tests, and `make check-docs`.

## Structure

- `apps/web`: React Product Client; active product data comes only from TeamHub.
- `apps/teamhub`: Go service owning Account, Room, Work Item, and persisted collaboration state; parses `SKILL.md` directly.
- `apps/node-services`: single Node process hosting `agent`, `memory`, `llm-wiki`, `document`, `voice`, and `channels` roles (`NODE_SERVICES_ROLES`). Agent, Memory, LLM Wiki, and Channels share one HTTP port; Document Runtime runs Hocuspocus/Yjs + BlockNote on its own port and persists `document_bodies` in TeamHub's DB; Voice supervises ASR, recorder, Live, and Bridge workers from `apps/voice-runtime`.
- `apps/teamhub-cli`: standalone Agent CLI calling TeamHub via generated `teamhub-agent-api` client; owns command schemas and host file helpers.
- `apps/chrome-extension`: Manifest V3 extension bridging everyday Chrome to Local Computer Daemon via Native Messaging and loopback CDP relay with per-session tab isolation and in-page overlay.
- `contracts`: authoritative cross-process OpenAPI specs and generated Go/TypeScript modules.
- `packages/document-model`: shared Room Document schema inspection and deterministic state helpers.
- `packages/service-kit`: shared isomorphic helpers (`@linger/service-kit`) and Node JSON logger / SHA-256 helpers (`@linger/service-kit/node`).
- `skills`: versioned built-in Skill assets embedded into TeamHub.
- `.agents/skills/verify-linger`: acceptance recipes and isolated real-service proof for user journeys.

## Important Conventions

- Read the nearest `AGENTS.md` for the target path; keep owning `AGENTS.md`/README aligned in the same PR when behavior, ownership, contracts, paths, permissions, lifecycle, or failure semantics change. Track progress in the issue tracker.
- Keep each checkout's `node_modules` local; never symlink or copy another checkout's tree, and never disable dependency checks.
- Implement the simplest change for the current scope, prefer existing dependencies, and delete code or abstractions made unnecessary.
- Shared configuration changes must pass fast checks for every consuming app in the same PR.
- Prefer forward and backward compatibility across upgrades, rolling deploys, mixed client/server versions (Desktop, Daemon, CLI, Web, TeamHub), and local persisted state/config/caches. Explain breaking changes and rollout impact in the PR.
- Run focused tests plus affected fast checks (`make check BASE=<target-ref>`) during development; do not run full integration, E2E, container, or reliability suites unless changing/reproducing them or proving real DB/process/concurrency/recovery semantics.
- Pre-PR fast checks per touched app:
  - Web: `make check-web`, plus `pnpm --filter @linger/web run build:assets` if adding a static import on the Room or app initial graph.
  - TeamHub: `make -C apps/teamhub fmt-check` and `go test ./tests/integration/layout -count=1`.
  - Other apps: matching `make check-<app>` or package `check`/`typecheck` from that app's `AGENTS.md`.
- Machine-enforced repository rules (`make check-docs` -> `scripts/check-repo-rules.mjs` and `scripts/check-doc-links.mjs`):
  - No cross-`apps/*` source imports (share code via `packages/` and cross-process data via `contracts/`).
  - Every deployable app under `apps/*` must have `AGENTS.md`, a `make check-<app>` target in `FAST_CHECKS`/`HEAVY_CHECKS`, and a `scripts/check-plan.mjs` entry.
  - Root `make`/`pnpm` references in docs must resolve, `skills/builtin/catalog.yaml` and `SKILL.md` frontmatter names must match disk, `AGENTS.md` files stay within size budgets, and public docs stay free of CJK/personal paths/private IPs.
- Edit `contracts/openapi/`, never `contracts/generated/`; regenerate after changes. Ordinary business files and OpenAPI components need no `Makefile` edit (a new top-level contract adds one entry to `contractEntries` in `contracts/codegen/contracts.ts`).
- PRs touching user message -> `provider_ready` must state whether they add a network round trip or file walk on the wait path, and justify it or move it off-path.
- Keep secrets in the ignored root `.env`; never commit or print credentials.
- Environment variables (`pnpm env:inventory:check`): prefer code defaults; every runtime env var must appear in `.env.example` or `scripts/env-inventory.json`. Keep `.env.example` entries active with `pnpm dev` defaults (personal keys like Composio/Soniox stay empty; comment out only host/mode-breaking keys such as `NODE_ENV`, `COMPOSE_PROJECT_NAME`). Fixed `pnpm dev` defaults live in `scripts/local-defaults.env`; `scripts/with-local-env.mjs` only merges files.
- English-only repository (enforced by `scripts/ci/check-changed-files.sh` and `scripts/check-repo-rules.mjs`): no CJK ideographs outside `apps/{web,desktop}/src/i18n/locales/` and `docs/changelog/releases.json`. Tests needing unspaced/non-ASCII text use escaped code points (`"\u4f60\u597d"`), kana, accented Latin, or emoji.

## Cross-Module Conventions

Applies to new and changed code; do not migrate untouched code solely for style.

- HTTP errors: single envelope `{"error": {"code", "message", "request_id", "details"?}}` with OpenAPI-declared codes (`UPPER_SNAKE` on Product Web API; `snake_case` on Agent/internal APIs; see `apps/teamhub-cli/AGENTS.md`). Go uses `writeError`, never bare `{"error": "..."}` or hand-built `gin.H`.
- Logging: Go uses `slog`; Node services use injected `createJsonLogger` from `@linger/service-kit/node`, never `console.*` (CLIs print plain text). Event names are `<area>.<what>` with `snake_case` fields.
- Configuration: read env once in `config.ts` / `internal/config` and pass typed values down; never read/mutate `process.env` or `os.Getenv` elsewhere. Each default lives in one place.
- Shared helpers: place guards, hashing, sleep, and IDs in `@linger/service-kit` or `internal/ids` once a second app needs them.
- Naming: `TeamHub`/`teamHub` in identifiers (`teamhub` in paths/packages/CLI); Go uses standard initialisms (`ID`, `URL`, `HTTP`).
- TypeScript: export functions as `function` declarations; object types use `interface` (lint-enforced); private class state uses `#field`.
- Comments explain why or state invariants, never restate code, PR/issue numbers, plan labels, or history. Exported Go declarations/packages require doc comments (`make -C apps/teamhub lint-go BASE=<target-ref>`).
- Drive behavior from structured fields, error codes, or model structured output—never by matching natural-language wording from users, third-party errors, models, or UI labels.
- Serve all languages via language-agnostic mechanisms (engine language settings, structured fields/output, answering in the user's language); never add per-language keyword lists, regexes, or model-facing examples.
