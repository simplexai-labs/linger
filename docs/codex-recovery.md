# Recover a Codex turn

When a subscription limit interrupts work, open the Room or Thread. The
notice shows the confirmed tool count and the provider's reset time when
available. A temporary rate limit, sign-in failure and connection loss have
separate notices. An HTTP 429 alone does not establish quota exhaustion.

![A paused Codex turn with the external action check](codex-recovery/after.png)

## Resume with the original ChatGPT account

1. Select **Details**. Check the destination of each command, edit or external
   action whose result is uncertain. If you cannot verify a result, leave the
   turn paused or choose **Stop**. Saved activity remains available.
2. Select **Check login**. On the Computer running the Agent, open a terminal
   with the same Codex installation and profile. Run `codex login status` to
   check the sign-in method. If signed out, run `codex login` and choose the
   original ChatGPT account and workspace in the browser.
3. Wait until usage is available. If the reset time is unknown, check usage
   with the provider. Sign-in does not reset a quota.
4. Return to the Room. The Agent sponsor can confirm the checked effects
   and select **Resume** once. If the session or configuration changed, or the
   Agent lost access, select **Stop** and review what remains.

## Change accounts for future work

Stock Codex has no documented cross-subscription auto-rotation for an active
turn. A manual sign-in cannot transfer this recovery. For new work only,
follow your provider's terms and your workspace policy.

1. Stop the paused turn. Check for other work using the same sign-in. The
   CLI and IDE may share credentials in a file or the system credential store.
2. If you manage this profile yourself, run `codex logout`, then `codex login`.
   Select the authorized ChatGPT account and workspace in the browser. For a
   managed profile, ask its administrator to configure access.
3. Check the sign-in method with `codex login status`. Confirm the workspace
   and billing before starting a new task containing only unfinished work.
   Never copy credentials, paste tokens into chat or route around a limit.
   Linger does not change accounts or fall back to a paid API.

## Provider support and verification

The [authentication guide](https://developers.openai.com/codex/auth/) and
[CLI reference](https://developers.openai.com/codex/cli/reference/) describe
sign-in and sign-out. [App Server](https://developers.openai.com/codex/app-server/)
documents account access, usage windows and thread resume. Neither a different
`CODEX_HOME` nor a thread ID guarantees replay-safe transfer between accounts.

The command checks used Codex CLI 0.180.0 with an empty, isolated file-based
profile. Both `codex login --help` and `codex logout --help` succeeded.
`codex login status` reported a signed-out profile. No real login, logout or
billable call was made.

The CC Switch probe recognizes a synthetic custom provider configuration
with `requires_openai_auth = false`. That check establishes configuration
detection only. Verify billing with the provider before using it. Linger
cannot transfer a paused ChatGPT subscription turn through CC Switch.

## Shared client behavior

The stopped event carries `failure.code=quota_exhausted` and `failure.recovery`.
Desktop and paired Mobile Gateway clients read and post to
`/v0/rooms/{roomId}/runs/{runId}/recovery`. A POST includes `action` (`resume` or
`stop`) and `expected_revision`. Resume also requires `confirmed_effects=true`.
Repeated decisions return the same receipt. A conflicting decision returns 409. Refresh and show the recorded state. The prior Run remains terminal and
one new continuation may claim the unchanged session. A client must never
submit the earlier task again. An older service can display a generic rate
limit during rolling upgrades.
