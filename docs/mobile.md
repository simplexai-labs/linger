# Mobile Protocol and Server Support

Linger supports pairing mobile clients with a user's own computer over one
end-to-end encrypted session. TeamHub on that computer stays the single source
of truth. The session runs over a direct local-network connection when the
phone can reach the computer, and through a Relay otherwise. The Relay
(`apps/relay`) joins two outbound WebSocket connections and forwards opaque
frames; it never sees plaintext and stores no product data. The same binary
also runs the Push Service, which holds the push provider credentials.

Decision records: `docs/adr/0001`, `docs/adr/0003`, `docs/adr/0004`, and
`docs/adr/0005`.

## Parts

| Part                   | Where                                                                                   | Owns                                                                                                                                            |
| ---------------------- | --------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| Mobile Gateway         | `apps/teamhub/internal/mobilegateway`                                                   | The computer's static key, the session responder, the LAN listener, the outbound Relay link, and the dispatch of session requests into TeamHub. |
| Paired Phones          | `apps/teamhub/internal/pairedphone`                                                     | Pairing Invites, Paired Phones and their approval, device Sessions, revocation, push grants.                                                    |
| Mobile push jobs       | `apps/teamhub/internal/mobilepush`                                                      | Deciding which Room Events notify a phone and asking the Push Service to deliver them.                                                          |
| Relay and Push Service | `apps/relay`                                                                            | Host control links, splices, rate limits; push grants and delivery through Expo.                                                                |
| Voice Bridge           | `apps/voice-runtime` (`start --bridge`), proxied by node-services at `/v1/voice-bridge` | Joins the local LiveKit Room in the phone's place and moves audio and Live events both ways.                                                    |

## Keeping the computer reachable

In Linger Desktop, turn on **Keep online** in Settings > General before
leaving. Keep Linger running. Desktop
requests that the computer stay awake on battery and external power, including
while locked. Wait for setup to finish, lock the screen before closing the
lid and leave it open if Desktop reports a failure. Keep the computer well
ventilated and out of a bag. Running on battery will use more power.

- On MacBooks, Desktop renews the closed-lid request on wake and power
  changes. macOS can override it during a transition.
- On Windows, Desktop temporarily sets both lid actions to Do nothing and
  both idle sleep timers to Never. Turning off Keep online or quitting the
  last active Linger instance restores the original settings. The helper also
  attempts restoration at sign-out and shutdown. If recovery fails, restart
  Desktop to retry. If the warning persists, check the power plan manually.
  If both saved copies are damaged, Linger cannot infer the original values.
  Close Linger, correct the lid and sleep settings for both power sources,
  then move the damaged `original.json` and `original.json.bak` out of
  `%LOCALAPPDATA%\LingerKeepOnline`. Until then the warning persists on restart.
- Linux requires logind and `systemd-inhibit` or `elogind-inhibit` for lid
  protection. These locks go away when the helper exits.

Hardware, managed power policies and desktop environments can limit these
requests. Test the actual computer on battery as well as external power.
This setting does not wake a sleeping computer, provide a network route or
unlock the screen. Test the remote route from the phone on cellular data.
Turning it off releases closed-lid protection. Running tasks can still prevent
idle sleep until they finish.

## Keys and identities

- **Computer static key.** An X25519 key derived from `LINGER_SECRET_SEED`
  with the label `mobile-gateway-static-key`. Rotating the seed unpairs every
  phone: its pinned key no longer answers. The Host ID is the lowercase hex
  of the first 16 bytes of SHA-256(public key). The Gateway is off without a
  seed.
- **Phone static key.** An X25519 key the phone generates once per paired
  computer and keeps in the platform keychain
  (`AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY`, so locked-screen recording can
  reconnect). TeamHub stores its public key on the Paired Phone row.
- **Device Session.** An approved Paired Phone uses a TeamHub Session row
  whose token hash is random: no cookie can present it. The Gateway attaches
  it in process to every request it dispatches for that phone, so VoiceSession
  ownership and event-stream revalidation work as for a browser and survive
  reconnects. Retention can clear an expired or revoked Session without
  changing the pairing. On resume the Gateway creates a missing Session for
  an approved phone, or replaces the Session when less than 14 days of its
  90 remain or a password change revoked it; a password change does not
  unpair phones, because the phone key, not the password, is their
  credential. Removing the phone revokes the Session and closes its live
  sessions.

## Pairing

1. A signed-in Human opens Settings › Phones and asks for a pairing code.
   TeamHub creates a Pairing Invite: 32 random bytes, stored as a SHA-256
   digest, valid for 10 minutes, usable once.
2. The page shows a QR code for
   `linger://pair?d=<base64url(JSON)>` with:
   `{"v":1,"name":<computer name>,"channel"?:<release channel>,"host_key":<b64url>,"invite":<b64url>,
"expires_at":<RFC 3339>,"relay":<wss origin or null>,"lan":[<ws origins>]}`.
   `channel` is present only on non-stable builds (for example `"canary"` via
   `TEAMHUB_MOBILE_CHANNEL`) and omitted on stable builds.
   The Relay URL and Host ID route the connection; only the invite grants
   anything, and it travels only inside the encrypted handshake.
3. The phone scans it, creates its static key, and runs the handshake below,
   first on the LAN origins and then through the Relay, one route at a time.
   Its hello is
   `{"type":"pair","invite":<b64url>,"name":<phone name>,"platform":"ios"|"android","device_id"?:<stable device id>}`.
   `device_id` is an optional printable-ASCII identifier (at most 64 bytes)
   persisted on the phone across re-pairings.
4. The Gateway spends the invite and records a **pending** Paired Phone with a
   random six-digit confirmation code, in one transaction, and answers
   `{"type":"pending","phone_id","name","channel"?,"code"}`. Creating a pending
   record never disturbs an already-approved pairing for the same `device_id`.
   The phone shows the code.
5. Settings › Phones shows the pending phone with the same code. The Human
   compares the two and approves it; only then does TeamHub atomically retire
   any earlier approved pairing sharing the same Account and `device_id`
   (clearing its push grant/preview key, revoking its device Session, and
   disconnecting its live sessions), create the new device Session, and have
   the Gateway tell the phone `{"type":"approved"}`. Rejecting it, or 10 minutes
   passing, removes it. A phone can also unpair itself through its own session
   via `DELETE /v0/me/phone`, which clears its row, revokes its Session, and
   closes the connection after delivering `204 No Content`.
6. A phone whose reply was lost retries with `{"type":"resume"}` on the same
   key: a spent invite never pairs twice, and the pending phone answers again
   with its code.

The Gateway accepts at most 10 pairing hellos per minute, independently of
password login.

For a dedicated App Store or Google Play review demo computer, setting all three
of `TEAMHUB_MOBILE_REVIEW_INVITE_TOKEN` (32 random bytes in unpadded base64url),
`TEAMHUB_MOBILE_REVIEW_ACCOUNT_EMAIL`, and
`TEAMHUB_MOBILE_REVIEW_INVITE_EXPIRES_AT` (RFC 3339 deadline) enables a
time-bounded, reusable, auto-approving invite for that Account only. Opening
Settings › Phones › Pair a phone as that Account returns a pairing QR code and
link carrying that token and deadline; phones that pair with it before the
deadline receive `{"type":"welcome",...}` immediately without desktop approval.
When unset or expired, TeamHub uses only standard 10-minute single-use invites.

## Session protocol

- Handshake: `Noise_XK_25519_ChaChaPoly_SHA256`. The phone is the initiator
  and already knows the computer's static key from the QR code. The prologue
  is the ASCII string `linger-mobile/1` followed by the 32-byte computer
  public key.
  1. phone → computer: `e, es` with an empty payload.
  2. computer → phone: `e, ee` with an empty payload.
  3. phone → computer: `s, se` with the hello JSON as payload. The phone's key
     and hello are protected by the forward-secret keys of the first two
     messages.
- After message 3 both sides split the transport ciphers. The computer's
  first transport message is the welcome JSON (not a frame):
  `{"type":"welcome","phone_id","name","channel"?,"lan":[...],"relay"}`,
  `{"type":"pending","phone_id","name","channel"?,"code"}`, or
  `{"type":"error","code"}`
  followed by a close. Refusal codes: `PHONE_UNKNOWN`, `PHONE_REMOVED`,
  `INVITE_INVALID`, `PAIRING_EXPIRED`, `RATE_LIMITED`, `BAD_HELLO`,
  `UNAVAILABLE`.
- Transport: every later WebSocket binary message is one Noise transport
  message (at most 65,535 bytes) carrying one frame. Noise counters reject
  replayed, dropped or reordered messages; any decryption failure closes the
  socket. Application data flows only after the handshake completed.
- A new connection always runs a new handshake with fresh keys, including
  after a route change. There is no session resumption across sockets.
- A phone treats a handshake failure against its pinned key as "this computer
  changed" and asks to pair again; it never accepts a new key silently.

### Streams inside the session

Plaintext transport messages are frames:

```
u8 type | u32 stream (big endian) | payload
```

| Type | Name       | Direction        | Payload                                                    |
| ---- | ---------- | ---------------- | ---------------------------------------------------------- |
| 1    | `request`  | phone → computer | JSON `{"method","path","headers"}` opens an HTTP stream    |
| 2    | `data`     | both             | raw bytes of a body or one binary socket message           |
| 3    | `end`      | both             | empty; the sender finished its half                        |
| 4    | `response` | computer → phone | JSON `{"status","headers"}`                                |
| 5    | `reset`    | both             | JSON `{"code"}`; the stream is abandoned                   |
| 6    | `socket`   | phone → computer | JSON `{"path"}` opens a message stream to the Voice Bridge |
| 7    | `text`     | both             | one UTF-8 socket text message                              |
| 8    | `control`  | both             | JSON on stream 0: `ping`, `pong`, `approved`               |
| 9    | `window`   | both             | u32 big-endian credit for a stream                         |

- The phone opens odd stream IDs. At most 64 streams are open at once.
- Bodies travel in `data` frames of at most 60 KiB (bulk responses over a Relay
  use 16 KiB frames so control, voice, and interactive traffic preempt
  frequently). The phone may send at most 256 KiB on a stream beyond the credit
  the computer granted; the Gateway grants credit as TeamHub consumes the body,
  and closes a session that overruns it.
- Optional downlink flow control: a phone may include a positive
  `downlink_window` (bytes) in its `hello` payload. A Gateway that supports it
  clamps the value to `[64 KiB, 4 MiB]` and echoes `downlink_window` in its
  `welcome` or `pending` reply. The Gateway then bounds unacknowledged `data`
  bytes per HTTP response stream to that window and waits for the phone's
  `window` frames on that stream before sending more; late `window` frames for
  finished streams are ignored. Older phones omit `downlink_window` and keep
  working without sending `window` frames; on Relay links without negotiated
  windows, the Gateway smoothly paces bulk download traffic and adapts downward
  under socket backpressure.
- The Gateway streams a response as TeamHub writes it, so Server-Sent Events
  and downloads work unchanged. Outbound frames schedule in four tiers:
  `control` (`ping`/`pong`, `approved`) ahead of urgent frames (voice socket,
  upload `window` credits, `reset`), ahead of interactive HTTP responses and
  `text/event-stream` streams, ahead of bulk downloads (non-SSE responses past
  128 KiB, bounded to two queued frames per stream in round-robin). Resetting a
  stream immediately purges its unsent queued frames so abandoned downloads
  never keep draining into a slow socket.
- A pending phone may send only `control` frames.

### What a session may reach

The Gateway dispatches a `request` into TeamHub's own HTTP handler in process,
never through the Web host. It accepts only method and path pairs on the
Mobile API allowlist (`internal/mobilegateway/allowlist.go`), each one a
public contract operation the Mobile App uses; everything else answers 404
`NOT_AVAILABLE_ON_MOBILE` without reaching TeamHub. Sign-in, password,
logout, local identity, Computer enrollment, Document editing credentials,
pairing administration, Agent Runtime, internal and Agent API routes are not
on it. The routes that save the Composio key and a web search key are on
it, so a paired phone can save either key at any time, as the desktop can.
The app offers them only on a key decision card, where saving the key
answers the card. The drawer's swipe actions match the desktop's row menu:
pinning a chat (`PUT /v0/rooms/{roomId}/pin`), deleting a Room
(`DELETE /v0/rooms/{roomId}`) and deleting an Agent
(`DELETE /v0/tenants/{tenantId}/agents/{agentId}`) are on it, with TeamHub
checking who may delete as it does for the desktop. A phone paired with an
older TeamHub gets `NOT_AVAILABLE_ON_MOBILE` there. The Gateway removes
`Cookie`, `Authorization`, `Origin`, `Referer`, `Accept-Encoding` and
forwarding headers, then attaches the phone's device Session.
`WEB_PUBLIC_ORIGIN`, cookies and CORS are untouched because no request leaves
the process.

A paired phone can disconnect a work account through
`POST /v0/external-connections/:id/disconnects`. This stops access to the
same Connection on the computer.

The allowlist also covers the phone's single-user editing and workspace parity
workflows: Mail Canvas confirmation and decline (`GET`/`POST`
`/v0/documents/{documentId}/mail`, `/mail/decline`), single-user native Markdown
editing (`PUT /v0/documents/{documentId}/markdown`), file version uploads and
title updates (`POST /v0/documents/{documentId}/versions`, `PATCH` document and
draft title), Routines creation/deletion/manual runs, Feishu Mail setup checks
and mail auto-reminders, Library document search, chat reactions, threads,
forwarding and unconfirmed-input redelivery, Room management (rename, member
removal, participation, Room Documents, `team-md`, tenant actors), meeting
follow-up Q&A/deletion/transcript retry, Personal Profile reading and editing
(`GET /v0/tenants/{tenantId}/personal-profile`, `POST .../revisions`), and
external IM channel management (`GET /v0/channels`, `PATCH`/`DELETE`
`/v0/channels/{provider}`, `POST /v0/channels/{provider}/pairings`,
`GET /v0/channels/pairings/{pairingId}`,
`POST /v0/channels/pairings/{pairingId}/verify-code`, and
`POST /v0/tenants/{tenantId}/another-me/channels/{channel}`).

A phone answers every decision card kind. Two can only be declined there,
because what they ask happens on the computer itself: `browser_connection`
(connecting that computer's Chrome) and `computer_permission` (granting a
macOS permission on that Mac). A `connection_auth` card, and the Connect step
of an AnotherMe apps card, open the app's OAuth page in the phone's browser.
When `WEB_PUBLIC_ORIGIN` is a loopback address, TeamHub omits `callback_url`
for phone sessions so Composio renders its own completion page instead of
redirecting the phone to an unreachable `localhost` URL; TeamHub's own checks
of the pending Connection finish the card once the phone closes the browser.
When an already-granted Connection becomes active again (or a Human grants an
active Connection to the requesting Agent), TeamHub also settles pending
`connection_auth` decisions automatically while keeping the consent boundary for
ungranted Agents.

One operation narrows further for a phone. `POST /v0/mobile/relays` refuses a host that is, or resolves to, a
loopback, private or link-local address with 403
`RELAY_PRIVATE_FROM_PHONE`; only the computer adds such a node. A push grant
must name the Push Service the computer trusts,
`TEAMHUB_MOBILE_PUSH_SERVICE_URL` (by default `https://relay.heylinger.com`),
or it answers 400 `PUSH_SERVICE_NOT_ALLOWED`.

### Browser takeover

A paired phone can control a waiting task tab on a macOS, Windows, or Linux
host running both TeamHub and the Computer Daemon. Linger Desktop wires
`LINGER_BROWSER_TAKEOVER_SOCKET` and `LINGER_BROWSER_TAKEOVER_SECRET`
automatically for its local installation on macOS, Windows, and Linux once the
active daemon binary advertises support via `capabilities` (using a private
`0700` Unix socket directory on macOS/Linux, a secret-keyed HMAC-SHA256
owner-only Named Pipe `\\.\pipe\linger-bt-<32hex>` verified by server owner SID
on Windows so other local users cannot predict or squat the pipe name, and an
instance-scoped private random secret kept outside `services.env`,
`native.env`, and all Agent environments). Standalone deployments can enable
it manually by setting `LINGER_BROWSER_TAKEOVER_SOCKET` to the same private
Unix socket path (macOS/Linux) or `\\.\pipe\linger-bt-<hex>` Named Pipe name
(Windows) and supplying the same random `LINGER_BROWSER_TAKEOVER_SECRET` of at
least 32 bytes to both TeamHub and the Computer Daemon.

The phone polls `GET /v0/rooms/{roomId}/browser-takeover` inside its Noise
session. The response has a nullable `takeover` with the opaque request ID,
origin, reason, expiry, status, optional Task ID, and `hasCover` indicating
whether a read-only static cover JPEG is cached. The Computer owner must
be an active member and participate in the Room. A Thread checks the
parent Room membership and retains the Thread as the destination. A Task
accepts its work Room or its origin Room. The owner must also be an active
participant in the work Room in either case. The query excludes cancelled, retired and finished Runs. Each pending takeover
is also persisted by TeamHub's lifecycle consumer as a `browser_takeover`
Decision Card in the originating Room (or Task work Room) via
`/browser-takeover/lifecycle` / `/browser-takeover/lifecycle/wait` (deduplicated
by sequence and last ensured active ID so idle 60 s polls perform zero database
writes) and settled authoritatively via `/browser-takeover/decision-settle` /
`/browser-takeover/decision-status` (`done` / `skipped` / `expired` / `lost` /
`stopped_by_user`). `browser_takeover` decision cards are excluded from
`GetAgentLocalRunReplyDelivered` and `ListAgentLocalRunReplyInboxes` so posting
a takeover prompt never falsely marks a Meta Run reply delivered. For connected
everyday Chrome (`user_chrome`) sessions, `report_blocker` emits a
non-interactive static-cover checkpoint card (`canTakeover: false`) without
holding `desktopLane`, allowing the owner to finish in Chrome and tap Done or
Skip on the card.

When the Daemon opens a takeover prompt, it pre-captures one read-only static
cover JPEG (scaled to at most 960 px wide, quality 70, capped at 2 MiB) right
after pinning the page and before any phone viewport resize. Phones read this
cover once via `GET /v0/rooms/{roomId}/browser-takeover/{id}/cover` (with
optional `If-None-Match` / `304`) without claiming the page or polling.

The Mobile Gateway keeps one authenticated long poll on the private socket,
even without a job queue. `GET /browser-takeover/wait` includes the previous
opaque request ID in `X-Previous-Takeover` when available. A new or released
request wakes the listener immediately. After one minute it receives a
fresh snapshot even without a change. A delivery deadline can interrupt
the wait. `GET /browser-takeover/pending` returns the pending request and
Run IDs or an empty object without waiting. Older Daemons support only
this snapshot. Before each send, TeamHub
verifies that the same request is pending and that this phone can assist
the active Run. A late push grant can still receive the alert. The decision
preference covers approvals and web verification. Unless the phone opts
into alerts while active, a recent visit from that phone defers delivery
while it keeps viewing the chat. A desktop left open can defer the alert
for at most 30 seconds.

The Gateway tracks delivery per phone and request in memory. Leaving and
reopening the same request does not alert again. Explicit failures and dial
failures retry with backoff while pending. An unknown delivery is not replayed.
A Gateway restart loses this record. A Relay that rejects `verification` with
400 receives the generic `decision` kind with the same handle instead.
The handle names the Host ID, the original chat Room ID (the work Room when
no origin exists), and a fresh random event ID prefixed with `verification_`.
No request ID, Run ID or website information leaves the computer in the alert.
Tapping opens the Room and reads the live request. It never claims the page.
The phone clears matching verification alerts on hand-back, cancellation
or a successful Room check that finds no outstanding request.

`POST /v0/rooms/{roomId}/browser-takeover/{id}` takes a
`BrowserTakeoverCommand` and a fresh Idempotency-Key. The Computer grants
one `claim` lease bound to the phone and current Noise connection. In addition
to browser actions (`tap`, `drag`, `scroll`, `text`, `enter`, `backspace`),
`BrowserTakeoverCommand` supports `escape` (without re-arming `keyReady`),
`refocus` (bringing a backgrounded native desktop window forward without a
second `DESKTOP_USER_ACTIVE` confirmation), and optional `forceForeground` on
`claim`. Native desktop window takeovers (`source: "desktop_window"`,
`allowBlindKeyboard: true`, optional `desktopBusy` flag) also accept
`kind: "user_requested"` from `request_takeover` (guarded on macOS by per-app
approvals, `ProtectedMacAppBundleIDs`, and running everyday-browser exclusion)
or from an observe-mode upgrade (`originatedFromObserve: true`).

A `frame` response contains a base64 JPEG, width, height and version.
The optional `focus` string identifies the focused editable control.
A nonempty value is an opaque, transient marker. An empty string means
no editable control has focus. Older computers omit the field, leaving
focus unknown. The marker contains no field contents or labels. The
phone can use it to show the keyboard. It never sends it in commands.
For native desktop windows, the optional `inputBlocked` field reports
`window_not_front`, `secure_input`, `system_prompt`, or `elevated_window`.

Each input consumes the frame version once. Coordinates are normalized
to the page viewport. The phone reads a new frame after input, including
after a missing receipt. It never replays input. A route change cancels
undispatched work. A command already sent to the tab can finish within
eight seconds or the remaining request lifetime, whichever is shorter. The request can wait up
to 12 hours while the original operation remains active. A `release`,
five minutes without page input or 15 seconds without contact allows
a new claim. Frame reads count as contact but never extend
the input deadline. A reconnect requires a new claim too. A `return`
hands the page back for verification. A `cancel` ends the request.

For every read and command TeamHub derives the approved phone identity,
connection and authorized running contexts. It sends one private HTTP
`POST /browser-takeover` on the socket using Bearer authentication. Its
JSON body contains `phoneId`, `sessionId` (random per Noise handshake),
`roomId`, and `runs`. Each Run carries `runId`, `contextKey`, `tenantId`,
`ownerActorId`, `computerId`, `agentId` (management ID) and `taskId`
(empty for a chat). Commands also carry the request `id` and `command`.
The Daemon matches its current Operation before returning the Product API
response. The phone cannot supply these Run identities or a browser target.

HTTP 403 requires a valid lease, 409 requires a fresh frame, another
claim after the current holder releases, or a structured takeover conflict
(`409A` keep-lease codes such as `WINDOW_NOT_FRONT`, `SECURE_INPUT_BLOCKED`,
`SYSTEM_PROMPT_BLOCKED`, `ELEVATED_WINDOW_BLOCKED`, `FRAME_STALE`,
`AGENT_ACTION_IN_FLIGHT`, `TAKEOVER_BUSY`, `DESKTOP_USER_ACTIVE`; and `409B`
release-to-pending codes `DESKTOP_LOCKED` and `ACCESSIBILITY_PERMISSION_REQUIRED`
that release the active lease without collapsing a persistent chat card to
`lost`), and 410 means the request or target window is gone (`WINDOW_CLOSED`,
`BROWSER_TAKEOVER_GONE`). An unavailable Daemon returns 503. TeamHub passes
through only allowlisted structured `{ code, message }` error payloads from the
private bridge, follows no redirects, and stores no frame, lease, input or
command receipt. The only at-most-once input guard is the consumed frame version.

## Live computer viewport supervision

Paired macOS, Windows, and Linux Computers also expose read-only live computer
supervision over the same private authenticated Daemon IPC bridge (Unix socket
on macOS/Linux, owner-verified Named Pipe on Windows) and
`ListBrowserTakeoverRuns` authorization path:

- `GET /v0/rooms/{roomId}/live-viewport` returns lightweight metadata
  (`{ viewport: LiveViewportState | null, viewports: LiveViewportState[] }`)
  without capturing any screenshot frame. `viewports` lists active takeover or
  observable computer sessions in the Room ordered with active `takeover`
  first, then most recently updated `observing` sessions, then
  `ListBrowserTakeoverRuns` order; `viewport` always equals `viewports[0]` or
  `null` for backwards compatibility. When a browser-takeover blocker is
  pending or controlled for an authorized Run in the Room, `mode` switches to
  `"takeover"` and includes the current `BrowserTakeover` object (with
  `decisionId` and `hasCover`) so the phone can upgrade in place (or save the
  static cover and settle via `done`/`skipped` when `source: "user_chrome"` has
  `canTakeover: false`). `user_chrome` reports `canObserveFrame: true` once an
  extension-owned tab session is active on macOS or Windows and captures
  strictly that owned tab through the active Playwright MCP relay without
  capturing unrelated Chrome windows. Linux supports browser live viewport and
  takeover/blocker flows in graphical sessions (including Wayland sessions
  where X11 desktop automation is unavailable), while Linux native desktop
  window capture remains unsupported (`canObserveFrame: false`). When the bridge
  is unconfigured (for example on older Daemons or standalone hosts without
  paired bridge env), TeamHub returns `404`.
- `GET /v0/rooms/{roomId}/live-viewport/{sessionId}/frame?maxWidth=960&quality=70`
  captures one read-only JPEG frame on demand from the active Agent Chrome
  (ephemeral read-only CDP session that awaits `Target.detachFromTarget` and
  never modifies viewport metrics or interrupts Playwright), a connected
  everyday Chrome session (`user_chrome`, via the internal read-only in-memory
  `browser_observe_screenshot` Playwright tool strictly scoped to the Agent's
  owned extension tab, serialized under
  `holdBrowserCalls -> browserLane -> holdBrowserFocus -> viewportCaptureSlot`
  with a 10 s page-generation-keyed cache fallback while the browser lane is
  busy), a native macOS desktop window (`desktop_window`, via the bundled
  `LingerWindowShare.app` `capture_frame` ScreenCaptureKit command, gated on
  binary capability probing so older Desktop Shells degrade cleanly to
  `canObserveFrame: false`, serialized to at most 2 concurrent captures with
  screen-lock checks before and after pixel capture, and bounded with a 10 s
  waiter recycle deadline so a wedged helper recovers cleanly), or a native
  Windows desktop window (`PrintWindow(..., PW_RENDERFULLCONTENT)` with
  `flags=0` fallback, bound to the tracked PID before and after capture and
  refusing frames whenever Windows is locked or on a secure desktop). Supports
  `If-None-Match` and optional `sinceVersion` returning `304 Not Modified` when
  the frame content is unchanged, or `200 image/jpeg` with `ETag`,
  `X-Frame-Width`, `X-Frame-Height`, `X-Frame-Version`, and
  `Cache-Control: no-store`. Ended sessions return `410` and temporarily
  unobservable, mid-navigation, or takeover-active states return `409` (never
  `404`, so clients do not cache a capability downgrade).
- `POST /v0/rooms/{roomId}/live-viewport/{sessionId}/control` (with
  `Idempotency-Key` and `{ "action": "pause" | "resume" | "takeover", "forceForeground"?: boolean }`)
  toggles the Operation's cross-platform `pauseGate` (`pause`/`resume`, active
  on macOS, Windows, and Linux whenever the bridge is enabled, decoupled from
  the macOS desktop floating PiP toggle), forwards `{"paused": bool}` to
  `windowShareWatcher` on macOS for compatibility with older desktop PiP
  helpers (the current buttonless `FloatingPIP.setExternalPaused` is a no-op),
  or performs a one-step observe-to-takeover upgrade (`action: "takeover"`)
  for `agent_browser` and supported `desktop_window` viewports. An upgrade
  pauses the Agent, drains in-flight work up to 3 seconds, freezes the 10-minute
  `pauseGate` budget while controlled, skips persistent chat card creation and
  push alerts (`originatedFromObserve: true`), and returns
  `{ "paused": boolean, "pauseBudgetRemainingSec": number, "takeover"?: BrowserTakeover, "lease"?: string }`.
  Explicit `return` hands control back and resumes the Agent (preserving
  `returnedTarget` on `agent_browser` so the Agent must run `browser_snapshot`
  first); `release` destroys the temporary upgrade handle and drops back to
  paused observation. Exhausted pause budgets, busy desktops without
  `forceForeground`, or non-pausable states return `409`; ended sessions return
  `410`.

## Relay protocol

The Relay keeps no state beyond the hosts online now and its rate-limit
counters. It can see connection timing, sizes, the Host ID and client
addresses, and it can delay or drop traffic; it cannot read or alter it.

- **Host control link.** The Gateway dials `wss://<relay>/v1/host`. The Relay
  sends `{"type":"challenge","relay_key":<b64url X25519>,"nonce":<b64url>}`.
  The Gateway answers `{"type":"hello","host_key":<b64url>,"proof":<b64url>}`
  where `proof = HMAC-SHA256(X25519(host_private, relay_key),
"linger-relay-host/1" || nonce || host_key)`, and the Relay answers
  `{"type":"ready"}`. A newer link for the same Host ID replaces the older one.
- **Phone link.** The phone dials `wss://<relay>/v1/connect/<host_id>`. When
  the host is online, the Relay sends `{"type":"open","conn":<id>,"ticket":<b64url>}`
  on the control link and waits up to 10 seconds for the Gateway to dial
  `wss://<relay>/v1/host/data/<conn>?ticket=<ticket>`. It then forwards
  binary messages both ways until either side closes. Frames the phone sent
  before the splice are held, up to 256 KiB.
- **Spare data socket.** A Gateway whose hello carries `"spares":true` gets
  `{"type":"spare","conn":<id>,"ticket":<b64url>}` on the control link and
  dials `/v1/host/data/<conn>?ticket=<ticket>` at once; the Relay holds that
  socket and splices the next phone onto it without an `open`, then offers
  the next spare. The Gateway starts the handshake clock on the phone's first
  message. This saves the Gateway's dial while a phone waits (about two round
  trips to the node). A Relay that does not know `spares` ignores it, and a
  Gateway that does not send it never gets a spare.
- **Close codes.** `4404` host offline, `4408` host did not answer, `4429`
  too many links, `4413` message too large; HTTP 429 before the upgrade when
  a client address dials too often.
- **Limits.** 70,000 bytes per message, 32 open phone links per host, 60
  phone dials and 20 host dials per minute per client address, pings every
  10 seconds, a 25-second silence timeout, a 4-second open timeout (aborting
  immediately with `4404` if the host control link closes, or triggering a
  3-second active liveness probe on `4408` timeout).

### Relay nodes

TeamHub keeps one control link to every enabled node in its Relay node list
(`mobile_relay_nodes`, `internal/mobilerelay`), each reconnecting on its own
and logging `mobile.relay_connected` with its `relay`. The list holds the
official nodes, `wss://relay.heylinger.com` abroad and
`ws://120.26.232.218:7787` in mainland China, which TeamHub adds at start, and
custom nodes the Human adds. Official nodes can be turned off but not removed.
`TEAMHUB_MOBILE_RELAY_URL` adds one more node at start (a Quick Install sets it
in the instance's `user.env`); set to `off` (or empty in the process
environment), TeamHub keeps no Relay link at all.
A TeamHub on the public development seed of `pnpm dev` keeps none either:
every such checkout has the same computer key, so phones reach it on the
local network only, and a developer testing a Relay sets a private
`LINGER_SECRET_SEED`.
`GET`/`POST /v0/mobile/relays`, `PATCH /v0/mobile/relays` (the deployment-wide
Relay master switch stored in `mobile_relay_settings`), and
`PATCH`/`DELETE /v0/mobile/relays/{id}` read and change the list; a paired phone
may list, add, and remove custom nodes, while Settings › Phones on the computer
presents a single Relay status and atomic master toggle (`PATCH /v0/mobile/relays`)
that pauses or resumes outbound Relay links without mutating per-node `enabled`
flags.
A change relinks at once without touching unchanged links. The list holds at
most eight custom nodes (`409 TOO_MANY_RELAYS`). The Gateway checks the
address it actually dials, after DNS, and refuses link-local, multicast and
unspecified addresses; loopback and private addresses stay allowed for local
and LAN nodes. Each control link keeps at most one spare data socket and 32
data sockets, all closed when the control link ends.

A node forwards only end-to-end encrypted bytes and the phone pins the
computer's key, so a node on an IP address may serve plain `ws://`; the
mainland node does, because a mainland domain needs a filing.

The pairing code carries the first four enabled nodes and every welcome
carries all of them as `relays`, `{"id","url","label"}` in list order, and
`relay`, the first node's URL, for phones that know only one. An empty
`relays` means every node is off. A phone keeps reading `relay` alone from a
computer that sends no `relays`. docs/adr/0005 records why.

### Choosing a route

The LAN listener serves the same `GET /v1/connect/<host_id>` path. Its
advertised `lan` origins include both RFC 1918 private IPv4 addresses and
RFC 6598 (`100.64.0.0/10`) overlay addresses such as Tailscale, so devices on
the same tailnet connect directly without traversing a Relay. Before
the upgrade it allows each client address 30 connections a minute and holds
at most 64 at once. A phone uses one client for both routes. For an already paired phone each round dials every stored LAN
origin at once and the Relay nodes 300 ms later, and keeps the first session
that completes its handshake:

- **Automatic** (the default) dials the node with the shortest request round
  trip the phone remembers first and every other node 250 ms later, or at once
  when the first fails.
- **A pinned node** is the only Relay node dialed, while the computer still
  lists it, and the only one timed, so no other node sees the phone.

Once per launch, after its first session opens, and whenever Settings,
Relay opens, the phone opens a short session through every node and stores
the median of three `GET /v0/session` round trips per node; that is the time
Settings shows. Opening a session costs more (TCP, WebSocket and Noise
through the node), but the round trip is what every request pays. The welcome refreshes
the stored LAN origins and nodes after a change, so a new node needs no new
pairing. On iOS a denied Local Network permission only removes the LAN
route.

A session on a Relay does not stay there once the LAN is back. On a network
change, on returning to the foreground and every 30 seconds, the phone dials
only the stored LAN origins in the background, leaving the open session
alone. When one completes its handshake it becomes the session and the Relay
session closes; that close starts no new round and no backoff. A failed LAN
dial changes nothing, and only one runs at a time. While a voice call holds a
socket stream the session keeps its route. Requests cut off by the switch
fail as a closed session: queries retry, the event stream resumes from its
cursor, the outbox resends with the same `Idempotency-Key`, and an
attachment upload is sent once more with its own key.

## Voice

Dictation, Live voice mode and meeting recording keep the computer's existing
LiveKit pipeline and its workers. The phone:

1. Creates a VoiceSession through ordinary session requests
   (`POST /v0/rooms/{id}/voice-sessions` with `"client":"mobile"`) and asks
   for its connection credential
   (`POST /v0/voice-sessions/{id}/connection-credentials`). The credential
   never leaves the computer's side of the session in a form another device
   could use, and each request for it advances the publisher generation as
   for a browser.
2. Opens a `socket` stream to `/v1/voice-bridge` and sends
   `{"type":"start","voice_session_id","credential","purpose","sample_rate":24000,"resume_from"?}`.
3. Waits for `published`, then sends audio as `data` frames: a u32 big-endian
   sequence number, then 20 ms (at most 100 ms) of signed 16-bit little-endian mono PCM at
   24 kHz.

The Bridge (`apps/voice-runtime`, `start --bridge`, behind node-services) checks
that the credential is this computer's LiveKit grant for
`publisher-<voiceSessionId>` in the Room `voice-<voiceSessionId>`, joins that
Room on the computer's own `LIVEKIT_URL` (never an endpoint the phone names),
and publishes the microphone track exactly as a browser would. It replies
`{"type":"published","track_sid","generation"}`, where `generation` is the
grant's publisher generation. The phone then waits for readiness the way a
browser does: it reads `GET /v0/voice-sessions/{id}` until
`input_ready_generation` equals `generation`; there is no separate readiness
report. The Bridge plays audio at real time and acknowledges it with
`{"type":"ack","through":<seq>}` about twice a second and as soon as all
received audio has played. An ack means LiveKit's audio source has played
the audio out, not only queued it, so before
ending a dictation turn or stopping a recording the phone waits for an ack of
its last frame.

For `chat_live` the Bridge subscribes to the Live worker's reply track and
sends it back as `data` frames of raw PCM: signed 16-bit little-endian mono
at 24 kHz, 20 ms per frame, with no sequence number. It forwards Live data
packets (subtitles, turn completion, interruptions, tool requests) as `text`
frames `{"type":"live","payload":{...}}`; the phone's
`{"type":"live","payload"}` messages are published back on the same topic,
reliably. Reply audio and Live packets that arrive while no stream is
attached are dropped. `{"type":"stop"}` leaves the Room at once, discarding
audio not yet played. One Bridge participant serves one VoiceSession; a
newer stream for it replaces the older one, which the Bridge closes with
code 4001 and whose frames it ignores.

**Drops.** When the phone's stream drops, the Bridge stays in the Room. The
phone keeps every unacknowledged frame and, on a new stream with
`resume_from` and the same credential, resends them; the Bridge skips every
sequence number it already received, played or queued. Only the phone that
started the session may resume it. Dictation and recording replay at real
time, so nothing is lost or doubled and the transcript lags by the length of
the drop. The phone holds at most the newest 200 ms of Live audio before
the Bridge publishes and drops older audio, because the Bridge plays at
real time: audio held there stays as delay for the whole call. A `start`
without `resume_from` begins a new Bridge session for the VoiceSession, and
a credential of another generation makes the Bridge rejoin the Room with it.
The Bridge holds a dropped VoiceSession for 10 minutes; after that it leaves,
the computer closes the Capture as usual, and the phone, which records every
meeting to a local file as well, attaches the complete local recording to
the Another Me chat so no audio is lost.

**Live without a page.** A VoiceSession the Mobile App creates is marked
`client: "mobile"`. The Live worker then offers no page tools (`read_page`,
`page_action`) and keeps `end_voice_mode`.

Audio budgets: the phone keeps at most 10 minutes of unacknowledged audio
(about 29 MB); the Bridge queues at most 1 second for Live and 10 minutes for
dictation and recording. Past that it sends `{"type":"error","code":"BACKLOG_FULL"}`
and closes the stream; the phone resumes once acks show the queue played
down. The Bridge serves at most 8 VoiceSessions at once.

Errors arrive as `{"type":"error","code"}` before the Bridge closes the
stream: `BAD_START`, `CREDENTIAL_INVALID`, `SESSION_MISMATCH` (another phone
or purpose), `TOO_MANY_SESSIONS`, `CONNECT_FAILED`, `BACKLOG_FULL`,
`BAD_FRAME`, `ROOM_CLOSED` (the VoiceSession's Room ended) and
`SHUTTING_DOWN`.

## Push

The Push Service runs in the Relay binary only where its provider
credentials are configured; the official deployment does. A self-hosted Relay
does not need it: every phone uses the official Push Service.

1. After each session opens, the phone gets its Expo push token and asks the
   Push Service for a **push grant** for this computer:
   `POST <push>/v1/push/grants {"expo_token","host_id","language"}` →
   `{"grant","expires_at"}`. The grant is sealed with the service's key,
   names the Expo token, the Host ID, the phone's interface language and an
   expiry 30 days out, and is useless to anyone without the service. The
   phone asks again when its interface language changes; a grant without a
   language, or with one the service has no text for, gets English alerts.
   Issuing a grant also records that computer as the phone's sole active push
   host in memory (keyed by SHA-256 of the Expo token, expiring with the grant).
   When a phone switches to an offline computer, disables notifications, or
   unpairs its last computer while offline, it can update or clear (`""`) that
   active host directly without issuing a grant via
   `PUT <push>/v1/push/active-host {"expo_token","host_id"}` → `204`.
2. The phone gives the grant and the Push Service's https origin, never the
   raw token, to its computer: `PUT /v0/me/phone/push-grant
{"grant","service_url","push_public_key"?,"language"?}`. A phone that
   supports native lock-screen preview decryption generates an independent
   X25519 key pair (separate from its Noise session static key) and registers
   the 32-byte public key (`push_public_key`, 43-character unpadded base64url)
   and its interface `language`.
3. When a Message is published, a database trigger on `room_events` enqueues
   a River job (`mobile.push`) in the same transaction whenever a phone holds
   a grant. The job (`internal/mobilepush`) decides whether the Message
   qualifies, as described below, and sends `POST <service_url>/v1/push/send
{"grant","kind","handle","ciphertext"?}`. When the target phone registered
   a `push_public_key`, TeamHub seals a bounded UTF-8 JSON preview
   (`{"title","subtitle"?,"body"}`, ≤ 600 bytes) into `ciphertext` using
   ephemeral X25519 + static host X25519 + HKDF-SHA256 (`linger-push-preview/1`)
   - ChaCha20-Poly1305 with AAD `host_id|room_id|event_id|kind`. A `410` or
     `401` answer drops the grant; a `429` drops that alert.
4. The Push Service checks the grant, that its Host ID matches the handle,
   its expiry, that its Host ID matches the device's current active host in
   memory when one is recorded (returning `410 GRANT_SUPERSEDED` otherwise so
   superseded computers drop their stored grant without spending the device's
   quota), the optional `ciphertext` shape (without inspecting or logging it),
   and quotas per device, whatever grant names it (30 a minute, 300 a day),
   and sends a generic fallback alert through Expo with enhanced push security
   on. When `ciphertext` is present, the Push Service attaches it as `data.ct`
   and sets `mutableContent: true` so the phone's Notification
   Service Extension / native messaging service decrypts and replaces the alert
   locally without contacting the computer; older builds and failures fall back
   to the generic text. Message alerts set `collapseId` and Android `tag` to a
   40-byte hashed key `message:<hex(sha256(room_id + "\x00" + event_id)[:16])>`
   (within APNs's 64-byte `apns-collapse-id` limit) with `threadId` set to
   `<room_id>` so concurrent Agents stack per Room without overwriting each
   other; `decision` and `verification` alerts still collapse per
   `<kind>:<room_id>` (hashing `<room_id>` if longer than 64 bytes). A decision
   asks for `time-sensitive`, a reply `active`; iOS treats `time-sensitive` as
   `active` while the app lacks that entitlement. It is enabled by
   `RELAY_PUSH_SEAL_KEY` and `RELAY_PUSH_EXPO_ACCESS_TOKEN`
   (`apps/relay/README.md`).

| Kind           | When                                                                                                              | Alert text (English)                              |
| -------------- | ----------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- |
| `message`      | An Agent's turn ends with a non-continuing reply in the Human's direct chat, or a qualifying group/Thread message | "You have a new reply"                            |
| `decision`     | A decision card for the Human is created                                                                          | "Linger needs your decision"                      |
| `verification` | A task is waiting for its owner to verify a web page                                                              | "Your task is paused. Tap to return to the chat." |

Verification alerts use the title "Take over the web page to verify" instead
of the generic app name. Both title and body follow the grant language.
Verification alerts request time-sensitive delivery and set a maximum provider
queue lifetime of 12 hours. A stopped task can still have a delivered alert.
The Push Service also holds the same texts in Simplified Chinese
(`zh-CN`) and picks by the grant's language.

Android alerts travel through Firebase Cloud Messaging, so a phone without
Google Play services (most phones sold in mainland China) gets no alerts.
Linger does not use vendor push channels; such a phone sees new replies and
decisions only when the app is open.

A phone hears about a turn once, not about each of its messages, and not
while the Human is already looking:

- A finished reply (`continues = false`) waits 10 seconds (`ReplyDelay`) and
  then alerts only if no later non-continuing, non-decision reply superseded it
  (any later Agent reply in a direct chat, or a later reply from the same Agent
  in a group chat that still addresses every Human directly addressed by the
  earlier message), that Message's own Run (or author in the same Room/Thread
  when no `local_run_id` is recorded) is not still running without having
  replied (for up to 10 minutes), the Human is still an active participating
  member of the Room, and the Human has not read that far on any device. A
  blocking pending decision alerts at once, bypasses per-Room mute, and reaches
  only the phones of the Human it asks; non-blocking `search_key` tips
  (`setup_tip` / `quota_tip`) and already-settled or expired decision cards are
  suppressed and never fall through to reply alerts.
- Key non-message milestones (`mobile.milestone_push` River job) deliver
  zero-delay `message` alerts with sealed previews when a foreground meta Run
  fails abnormally without user cancellation, background-only visibility
  (`background_routine`, `background_proactive`, `background_callback`,
  `background_check`), or a still-current final reply (`run_failed_*`), or when
  a meeting capture finishes generating its summary (`meeting_summary_*`). When
  quick notes already settled `ready` before `ReplyDelay` elapses, `mobile.push`
  skips the completion/recovery `meeting_notes` message so the alert is not
  duplicated.
- Neither alerts while the phone's own Human looked at the Room in the last
  30 seconds; another member looking does not count.
  The Web sends `POST /v0/rooms/{id}/presence` every 20 seconds while a Room
  is visible and in use, and the phone does the same while a chat is on
  screen and the app is in front.
- Each phone chooses, in Settings, Notifications, whether to hear about
  replies and decisions, whether to hear even while the Human is looking at
  the chat elsewhere, its default group policy (`group_mode`: `mentions` by
  default, `all`, or `none`), and whether to register a `push_public_key` for
  end-to-end encrypted lock-screen previews: `GET` / `PUT
/v0/me/phone/push-preferences`. Under `mentions`, a group or Thread message
  alerts when it mentions the Human, replies to or quotes a Message authored by
  the Human, or belongs to a Thread rooted at the Human's Message. A change
  made offline is sent on the next session.
- A Human may override any collaboration Room's group push policy via
  `PUT /v0/rooms/{roomId}/push-mode` (`all`, `mentions`, `mute`, or `null` to
  follow the phone's global `group_mode`); Threads inherit their parent
  collaboration Room's override, while direct chats always alert.

The `handle` is `{"host_id","room_id","event_id"}`: tapping the alert opens
that computer and Room and reads the content through the session. Neither the
Push Service nor Expo/APNs/FCM ever sees plaintext message content. Removing
the phone or turning pushes off clears both the grant and `push_public_key`; an
old grant stops working when it expires.
