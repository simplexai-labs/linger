# Local channel plugins

A channel connects one private conversation to the signed-in owner's Another Me.
It creates a read-only Room in Linger. Other Agents do not get a messaging tool.
Enable local execution only for packages you trust. A local program runs with
the Computer user's permissions.

## Build a channel package

Create a directory outside the Linger checkout with a root `manifest.json`
and your implementation in `bin/channel.mjs`. For example:

```json
{
  "id": "my-channel",
  "name": "My Channel",
  "plugin_version": "1.0.0",
  "channels": [
    {
      "id": "private",
      "name": "Private chat",
      "transport": "stdio",
      "command": "channel.mjs",
      "capabilities": ["text"]
    }
  ]
}
```

The Computer launches the entry point directly. For Node.js on Unix,
start `bin/channel.mjs` with the interpreter line below. This smoke test
accepts JSON-RPC calls without linking an account or sending messages.
Replace the handlers with your provider integration before pairing.

```js
#!/usr/bin/env node
import serve from "./channel-stdio.mjs";

serve({
  "channel/pair": async () => ({ state: "failed" }),
  "channel/receive": async () => ({ state: "idle" }),
  "channel/send": async () => ({ state: "rejected" }),
});
```

The [bundler](bundle-channel.mjs) copies the [stdio helper](channel-stdio.mjs)
beside your entry point. Both paths resolve from your working directory.
From the checkout root, run the following commands.

```sh
chmod +x ../my-channel/bin/channel.mjs
node examples/plugins/bundle-channel.mjs ../my-channel /tmp/my-channel.zip
```

Import the ZIP in Settings → Plugins, configure any required fields, then
enable the plugin. Open Channels to pair the private conversation. Test with
a dedicated account. Keep live pairing codes private.

Follow the [local plugin contract](../../apps/computer/local-daemon/README.md#local-plugins)
for runtime, connector, Skill and credential declarations.

## Package contract

Supply a root `manifest.json` with an id, a name, a version and one or more
`channels` entries. Each entry names an id, a display name, the `stdio`
transport and a command bundled in `bin/`. Ask for credentials the owner must
enter, such as a bot token, while pairing. No provider registration, catalog
entry or platform-specific host code is required.

The daemon checks local consent and the package fingerprint before launch.
It supplies `LINGER_CHANNEL_HOME`, private to the plugin, channel and session.
The daemon records a successful pairing outside that home before accepting
traffic. After restart, an unconfirmed session requires a new pairing.
A new pairing can run alongside a live binding. Never share login files
across sessions. If pairing is abandoned, TeamHub requests local cleanup
after the pairing window expires, including when a reply was lost.
Use UTF-8 JSON-RPC 2.0, one object per line. Reserve stdout for responses.
Return the exact request id. Calls may overlap. The daemon owns process stop.
A pairable channel has a reviewed executable, consent and required settings.
It still needs a paired account. Pause preserves the session. Disconnect or
replacement removes only that session directory when its Computer is online.
Before that, the daemon calls `channel/disconnect` so that the plugin can end
the login at the provider. It also calls it when the owner abandons a pairing,
which may have linked the account already. The call is optional and best
effort. The daemon also calls it for each paired session before it uninstalls
the plugin. It ignores the result, waits up to 18 seconds and skips the call
when the plugin is disabled, blocked or changed. An older Linger never sends it.

A newer version from the same marketplace keeps the paired sessions once the
owner enables it. It gets the same `LINGER_CHANNEL_HOME`, so keep reading what
earlier versions saved there. An edited package, an imported ZIP or a package
from another marketplace needs a new pairing.

| Method               | Input in addition to channel_id and session                             | Result                                                                                                       |
| -------------------- | ----------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| `channel/pair`       | Optional `verify_code` and `language`                                   | `waiting` with optional `challenge`, then `paired` with `peer`, optional `account` and `cursor`, or `failed` |
| `channel/receive`    | `peer`, optional `cursor`, `accepts_media`                              | `idle` or `message` with `peer`, stable `external_id`, `text`, next `cursor` and one attachment              |
| `channel/send`       | `peer`, `text`, optional `delivery_id`                                  | `sent`, `rejected` or `unknown`                                                                              |
| `channel/typing`     | `peer`, `active`                                                        | `sent` or `rejected`                                                                                         |
| `channel/send_media` | `peer`, `filename`, `media_type`, `data_base64`, optional `delivery_id` | `sent`, `rejected` or `unknown`                                                                              |
| `channel/disconnect` | None                                                                    | `stopped`                                                                                                    |

The optional `capabilities` list defaults to `["text"]`. Every channel
requires text. Declare `typing`, `image` or `file` only if the corresponding
outbound methods work. A file can be up to 50 MiB before base64 encoding, so
accept a request line of any length. Linger waits 170 seconds for the answer to
`channel/send_media`. An older Linger sends files up to 512 KiB and waits 18
seconds. Return `rejected` for a file that the service does not take. Linger
then sends a note to open the file in Linger.
`max_text_chars` defaults to 3000 and accepts 128 through 4096.

`language` is the tag of the interface that the owner pairs from, such as `en`
or `zh-CN`. Use it for text that the plugin sends to the service itself, such as
a greeting. An older Linger does not send it. Text in a pairing view has
`translations` instead.

Inbound `text` holds up to 16,384 characters. The Computer cuts longer text,
ends it with `[truncated]` and removes U+0000. It skips a message whose `peer`
exceeds 192 bytes or whose `external_id` exceeds 256 bytes. Always return the
next `cursor` with a message, so that the channel can move past it.

When a `channel/receive` request has `accepts_media: true`, a message can carry
one attachment in `filename`, `media_type` and `data_base64`, with or without
`text`. It is limited to 1 MiB before base64 encoding. The Computer drops a
larger one and adds `[attachment too large]` to the text. An older Linger does
not send `accepts_media` and drops attachments. Describe them in `text` then.
TeamHub transcribes `audio/*` attachments with the owner's speech settings and
adds the words to the message. Without speech recognition Another Me gets only
the recording.

## Declarative pairing

The plugin owns the conversation with its provider. Return the current view
on each `channel/pair` call. The client renders components in order. For example:

```json
{
  "state": "waiting",
  "challenge": {
    "type": "view",
    "components": [
      { "type": "notice", "label": "Choose where to receive updates" },
      {
        "type": "select",
        "label": "Workspace",
        "options": [
          { "label": "Design", "value": "request1.design" },
          { "label": "Support", "value": "request1.support" }
        ]
      }
    ]
  }
}
```

Use one to eight components. A `qr` takes the QR payload in `value` (up to
2048 bytes). A `link` takes an HTTPS URL without credentials. The host shows
the destination and waits for a click. Add a `link` with the same `value` as a
`qr` when the owner can also open that address. Without it, the host offers the
code only for scanning. A `notice` displays plain text from
`label`, an optional prominent `value` and optional `tone` of `info` or `error`.
Components and options can override their default label with a
`translations` map keyed by locale (for example `{"es":"Continuar"}`).
The host does not execute HTML, CSS or scripts supplied in a view.

Passive views keep polling. Add at most one of these controls to pause
polling for an owner response:

- `input` asks for text. Use `secret: true` to mask sensitive input. Save a
  credential in `LINGER_CHANNEL_HOME`, readable only by its owner.
- `confirm` displays a label, an optional value and two options, primary first.
- `select` offers up to 32 options. An option has a label and a unique,
  non-empty opaque value of up to 128 bytes.

The next pair call carries the chosen option value or trimmed input (up to
512 bytes) in the existing `verify_code` field. The host restricts replies
to the pending action. The plugin must bind option values to the exact
request and recheck authorization before acting. Never echo an input secret.
Save only a credential that the plugin needs after a restart, never a one-time
code. Keep pending messages local until the owner approves.
Only `paired` with a non-empty `peer` creates a local binding. `peer` is the only
account whose messages Another Me accepts. If Another Me uses an account of its
own, return its name or number in `account`, up to 192 bytes. Settings shows both.

Single `qr`, `url` and `code` challenges and the legacy `qr` field remain
supported. A view requires an upgraded host and client. Replace preview
packages using the experimental sender challenge before pairing again.

Deploy the channels role before TeamHub and the client, then upgrade the
Computer before installing plugins using these additions. A server plugin
is bundled with Node Services. It provides its own manifest, pairing
handler and adapter. Its provider ID stays stable across upgrades.

Use the `state` field for the result discriminator. Keep the pairing payload
short-lived. Never return tokens or provider error bodies. Bound each poll
below the 18-second RPC deadline. Advance a durable input queue only after the
next receive request acknowledges the committed cursor. Each chunk and
attachment of a Room message has its own delivery ID.

The Computer and the agent and channels roles must be online. The two roles
share one Node Services process for the owner-scoped gateway. A new package
fingerprint requires a new pairing.
