# Windows DSH elevated deployment

## Symptom

A DSH Room Run can select a model and start a `pwsh` tool activity, but the tool
subprocess exits with `3221225794 / 0xC0000142` before producing output. A
background `model_invoke` may still succeed because it does not cross the same
restricted-token tool boundary.

## Root cause

In the reported Windows deployment, the same ACL-only PowerShell probe succeeds
under an elevated administrator token and fails under the limited batch token
used by the Local Computer service. The failure is below the command text: the
restricted-token child cannot initialize in the limited batch session.
Installing PowerShell 7 alone does not change that result.

## Deployment requirements

- Keep the DSH ACL sandbox and Linger permission reviewer enabled.
- The daemon must run under an account that can launch the reviewed tool
  subprocesses. On Windows, use a dedicated administrator launcher task with the
  required run level when the limited service token cannot initialize them.
- Install PowerShell 7 and make sure DSH resolves it before Windows PowerShell
  5.1.
- Private Linger and DSH paths must be owned by the runtime account. When the
  runtime account changes, migrate the owner and remove the previous user's ACE
  from the config, Gateway credential, daemon identity, CLI credentials, Runtime
  homes, workspace CLI configs, and active bundle paths checked by the native
  TeamHub launcher.
- Keep operator-specific task names, launcher paths, and overlay locations in
  the local deployment record, not in this repository document.

The DSH provider overlay must not set `pwshPath` to the DSH launcher.

## Verification

1. Confirm `linger-computer daemon status --json` reports `running`,
   `gateway_state=connected`, and `reconciled=true`.
2. Confirm DSH is `ready` and exposes the expected models.
3. Send a Room message that requires one `pwsh` command to publish a unique
   marker with `teamhub message send`.
4. Accept only when the marker appears in the Room and the Run finishes
   `completed`. `operation.completed` alone is not proof of Room delivery.

## Rollback

Restoring the original limited batch deployment reintroduces the
`0xC0000142` tool failure. Keep the original task definition and ACL snapshots
with the local deployment record. Do not delete old bundles, images, journals,
or backups while rolling back.
