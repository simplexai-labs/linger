# Tencent iLink: constraints observed on a live bot

Notes from running a bot identity against iLink in production for several weeks.
They are recorded here because each one changes how a host should behave, and
none of them is in the public documentation. Where a number is a measurement
rather than a specification, it says so, and it says how confident the
measurement is.

## 1. A bot identity receives no group events

Scanning a QR code yields an `xxx@im.bot` identity. That identity cannot be
invited into an ordinary WeChat group as a contact would be, and the gateway
does not push group events to it. Across every inbound record collected, the
group and session identifiers were empty, so this is not a matter of the
client's policy setting: there is nothing arriving to filter.

The practical consequence is `Capabilities.groups = false`, and a host that
needs group participation cannot get it from this surface at all.

## 2. Markdown renders natively, with a hard ceiling on what it renders

Message text is rendered as Markdown in current clients: headings, lists,
tables, inline code and fenced blocks all appear as intended. A Connector can
therefore send the text it was given rather than pre-rendering it to an image.

Two limits sit on top of that:

- **A text item above 2000 characters is rejected.** Split on block boundaries
  and never inside a table or a fenced block.
- **Colour is not available to prose.** Bold text, inline code spans and table
  cells all arrive monochrome; only a fenced block is syntax-highlighted.
  Direction or sign therefore has to be carried by a glyph rather than by
  colour. Verified against a real device, not inferred from a stylesheet.

## 3. `ret -2` is a closed send window, not a rate limit

iLink will not prepare a bot-initiated send until the peer messages the bot
again. After the peer's last message the send path closes, and no number of
retries and no fresh token reopen it. Hermes' adapter documents the same
behaviour and classifies it as a stale session rather than as throttling.

**The closing time is not a fixed interval.** Sends were observed to succeed
from a few minutes to 44 minutes after the peer's message, with failures
interleaved between successes; a burst of six messages in a few minutes closed
the window early. An earlier version of these notes claimed a boundary near 22
minutes, which a later successful send at 44 minutes disproved.

So a failed send is reported as `delivered: false, reason: "session-stale"`,
the host keeps the item, and it retries when the peer writes again. A failed
attempt costs nothing that a later success does not restore, which is why
attempting a send is better than pre-emptively withholding a whole batch.

## 4. `errcode -14` is a dead token

The token itself has expired and only the owner, on their own phone, can issue
a new one. Retrying is never correct, and no amount of backoff changes it. The
host's only job is to surface it and stop.

## 5. Inbound messages are re-delivered

An unacknowledged message is redelivered, and a poll that overlaps a restart
replays its window. De-duplicate on the surface's message id. Keying on text
looks equivalent and is not: a person really does send the same short message
twice.

## 6. Media is encrypted with a key that travels separately

An inbound media item names a URL and a key; the payload is AES-128-ECB over
the ciphertext, with the key supplied base64-encoded over a hex string. The
same scheme is used outbound, which is why sending media is three legs
(reserve, encrypted PUT, then send an item that refers to the result) and not
one upload. A half-implemented upload fails in a way that looks like a
successful send of an empty attachment.

## 7. What is deliberately not here

The outbound budget a host applies to itself — items per hour, minimum gap
between sends, a burst ceiling — is a client-side policy chosen to keep the
channel healthy, not a published surface limit. Numbers of that kind belong to
the deployment, not to the Connector interface, and are not asserted here as
facts about iLink.
