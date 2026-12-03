# Windows DSH elevated deployment

## Symptom

A DSH Room Run can select a model and start a `pwsh` tool activity, but the tool
subprocess exits with `3221225794 / 0xC0000142` before producing output. A
background `model_invoke` may still succeed because it does not cross the same
restricted-token tool boundary.

## Root cause

On this host, the same ACL-only PowerShell probe succeeds under the
`Administrator` token and fails under the `linger` limited batch token. The
failure is therefore below the command text: the restricted-token child cannot
initialize in the limited batch session. Installing PowerShell 7 alone does not
change that result.

## Accepted deployment

- Run the Local Computer Daemon as `Administrator` with task RunLevel `Highest`.
- Keep the DSH ACL sandbox and Linger permission reviewer enabled.
- Install PowerShell 7 at `C:\Program Files\PowerShell\7`; DSH resolves it before
  Windows PowerShell 5.1.
- Use `Wandao-Linger-Computer-Recovered` with the action
  `cmd.exe /c C:\Users\Public\linger-setup\linger-daemon-admin.cmd`.
- Keep the original `Wandao-Linger-Computer` task disabled; its Password
  credential was lost while testing the RunLevel change.
- Private Linger and DSH paths must be owned by the runtime account. When the
  runtime account changes, migrate the owner and remove the previous user's ACE
  from the config, Gateway credential, daemon identity, CLI credentials, Runtime
  homes, workspace CLI configs, and the active bundle paths checked by the
  native TeamHub launcher.

The stable DSH overlay remains
`C:\Program Files\DeepSeek Harness\linger-bifrost-overlay.yml`; it must not set
`pwshPath` to the DSH launcher.

## Verification

1. Confirm `linger-computer daemon status --json` reports `running`,
   `gateway_state=connected`, `reconciled=true`, and 16 ready Runners.
2. Confirm DSH is `ready` and exposes 8 models.
3. Send a Room message that requires one `pwsh` command to publish a unique
   marker with `teamhub message send`.
4. Accept only when the marker appears in the Room and the Run finishes
   `completed`. `operation.completed` alone is not proof of Room delivery.

Accepted markers from 2026-12-03:

- `DSH_STEPFUN_ROOM_ADMIN6_OK`, Room sequence 794.
- `DSH_STEPFUN_ROOM_ADMIN7_OK`, Room sequence 805.

## Rollback notes

The ACL-before snapshots and the original task XML are kept with the task
archive. Do not delete old bundles, images, journals, or backups. Restoring the
original limited batch deployment reintroduces the `0xC0000142` tool failure.
