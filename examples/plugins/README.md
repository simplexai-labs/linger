# Local channel plugins

A channel connects one private conversation to the signed-in owner's Another Me.
It creates a read-only Room in Linger. Other Agents do not get a messaging tool.
Enable local execution only for packages you trust. A local program runs with
the Computer user's permissions.

## Package contract

Supply a root `manifest.json` with an id, a name, a version and one or more
`channels` entries. Each entry names an id, a display name, the `stdio`
transport and a command bundled in `bin/`. Use `allowed_env` for required
credentials. No provider registration, catalog entry or platform-specific
host code is required.

The daemon checks local consent and the package fingerprint before launch.
It supplies `LINGER_CHANNEL_HOME`, private to the plugin, channel and session.
Use UTF-8 JSON-RPC 2.0, one object per line. Reserve stdout for responses.
Return the exact request id. Calls may overlap. The daemon owns process stop.

| Method               | Input in addition to channel_id and session                             | Result                                                                                            |
| -------------------- | ----------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- |
| `channel/pair`       | Optional `verify_code`                                                  | `waiting` with optional `challenge`, then `paired` with `peer` and optional `cursor`, or `failed` |
| `channel/receive`    | `peer`, optional `cursor`                                               | `idle` or `message` with `peer`, stable `external_id`, `text` and next `cursor`                   |
| `channel/send`       | `peer`, `text`, optional `delivery_id`                                  | `sent`, `rejected` or `unknown`                                                                   |
| `channel/typing`     | `peer`, `active`                                                        | `sent` or `rejected`                                                                              |
| `channel/send_media` | `peer`, `filename`, `media_type`, `data_base64`, optional `delivery_id` | `sent`, `rejected` or `unknown`                                                                   |

The optional `capabilities` list defaults to `["text"]`. Every channel
requires text. Declare `typing`, `image` or `file` only if the corresponding
outbound methods work. Images and files are limited to 512 KiB before
base64 encoding per local call. Inbound local messages are text only.
`max_text_chars` defaults to 3000 and accepts 128 through 4096.

A pairing poll can change the challenge. Use `{"type":"qr","value":"..."}`
for a QR payload, `{"type":"url","value":"https://..."}` for an explicit
browser action or `{"type":"code"}` for verification. The next pair call
carries the submitted code. Do not persist codes. Legacy `qr` is accepted.
For example, a browser approval can be followed by a verification code.
Only `paired` with a non-empty `peer` creates a local binding.

Deploy the channels role before TeamHub and the client, then upgrade the
Computer before installing plugins using these additions. A server plugin
is bundled with Node Services. It provides its own manifest, pairing
handler and adapter. Its provider ID stays stable across upgrades.

Use the `state` field for the result discriminator. Keep the pairing payload
short-lived. Never return tokens or provider error bodies. Bound each poll
below the 18-second RPC deadline. Advance a durable input queue only after the
next receive request acknowledges the committed cursor. A delivery ID can
refer to several chunks of the same Room message.

The Computer and the agent and channels roles must be online. The two roles
share one Node Services process for the owner-scoped gateway. A new package
fingerprint requires a new pairing.
