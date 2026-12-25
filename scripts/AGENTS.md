# Repository Scripts: Repeatable local development automation

Scripts support existing build, generation, and verification entrypoints.

## Common Commands

- `pnpm vitest run --no-file-parallelism scripts/<test-file>`: run one script test.
- `pnpm dev:windows`: start the host development stack on Windows (no `sh`/`make` needed).
- `pnpm computer:release:windows`: build the Local Computer release served from `/install/` on Windows.
- `make check-docs`: run offline doc-link, changelog, and static repository rule gates (`scripts/check-doc-links.mjs`, `scripts/ci/changelog.mjs`, `scripts/check-repo-rules.mjs`).
- `make check-scripts-fast`: run the fast repository script gate with bounded parallelism.
- `make check-computer-release`: build and install the real Local Computer bundle.
- `make check-scripts-heavy`: run Local Computer install, package, and release tests.
- `make check-scripts`: run both script-test layers.
- `node scripts/ci/localmodels-pin-resolve.mjs --version <version>`: Ed25519-verify a `localmodels` Schema v2 `manifest.json` + `.sig`, cross-check `release.json` and `stack.{sh,ps1}` pin headers (failing closed on body changes outside pin/bootstrap markers unless `--allow-script-body-changes`), and check or update repository pins (pass `--help` for all flags).
- `node scripts/ci/localmodels-next-poll.mjs --json`: Ed25519-verify `channels/v4/next/manifest.json` + `.sig` (never `stable`), check host/distribution compatibility, and report newer releases via PEP 440 ordering for `.github/workflows/bump-localmodels-pin.yml` (pass `--help` for all flags).

## Structure

- Keep automation in small Bash or TypeScript/ESM modules with colocated tests.
- Script telemetry must be structured, bounded, and free of credentials or business payloads.
- Write transient logs and PIDs under `.linger-runtime/`.

## Important Conventions

- Scripts must be idempotent, safe to rerun, and free of secrets, database dumps, or long-lived state.
- Build Linux/macOS Local Computer archives on Unix so tar retains executable modes; on Windows pass `--targets win32-x64` or `--targets win32-arm64` to `prepare-local-computer-release.mjs`.
- Keep the PowerShell installer compatible with both Windows PowerShell 5.1 and PowerShell 7.
- `check-scripts-fast` runs `child_process`-referencing fast tests under `SCRIPT_TEST_PROCESS_TIMEOUT_MS`; pure tests keep Vitest's 5s default. `SCRIPT_TEST_PROCESS_TIMEOUT_MS` is a harness budget only—never replace internal timeout/cleanup assertions.
- Prefer existing lint, typecheck, test, or generation checks over redundant workflow gates.
- During `scripts/**` work, run the focused test then `make check-scripts-fast`; installer, uninstaller, bundle/manifest, signature, or release-image changes must also run `make check-scripts-heavy` locally. Before delivery, run `make check BASE=<target-branch>` and do not downgrade end-to-end installer/security/rollback checks to pure unit tests without documented equivalent coverage.
- Concurrent installer tests may share only immutable artifacts; each case needs a private HOME, install root, state dir, and log, cleaned up after all cases settle (`SCRIPT_TEST_INSTALLER_CONCURRENCY=1` to diagnose; no automatic retries).
- `SCRIPT_ISOLATED_PROCESS_TESTS` runs with 4 workers (`SCRIPT_FAST_PROCESS_TESTS` with 1). New process tests must use private temp dirs and `listen(0)` ports—never shared paths, fixed ports, or global Git config—and be verified at 1 and 4 workers.
- Verify dependency-scope changes in a checkout without existing `node_modules`.
