# Built-in Skill assets

Versioned Skill packages embedded into TeamHub via `embed.go`; TeamHub owns persistence, lifecycle policy, and runtime authorization.

## Structure

- `builtin/catalog.yaml`: declarative catalog of built-in Skill IDs, immutable versions, bootstrap selectors, and initial Agent Type defaults.
- `builtin/<skill-name>/<version>/`: immutable Skill package version with root `SKILL.md` and optional `agents/`, `scripts/`, `references/`, or `assets/`.
- `embed.go`: sole Go API exposing the embedded filesystem to TeamHub.

## Important Conventions

- Never edit a published version in place—add a new version directory and catalog entry (enforced by `apps/teamhub/scripts/check-builtin-skill-immutability.sh` in `make check BASE=<target-ref>`). To retire a version, remove its entire directory and `package_path` entry together; retiring a whole Skill also requires deleting its DB rows in a TeamHub migration.
- Keep `builtin/catalog.yaml` entries 1:1 with version directories and `SKILL.md` frontmatter `name` equal to the parent skill directory (enforced by `make check-docs` via `scripts/check-repo-rules.mjs`).
- Keep Skill assets here and DB/Object Store logic in `apps/teamhub/internal/skill`.
- Run TeamHub unit and integration checks after catalog or package changes.
