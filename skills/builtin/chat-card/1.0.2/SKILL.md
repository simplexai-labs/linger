---
name: chat-card
description: Show something right here in the chat as a stateless live HTML card - a quick chart, visual summary, diagram, small calculator, timer, or ephemeral tool clearer drawn than written. Use it whenever the person wants to look at or try something in the conversation now ("draw it", "graph these numbers", "give me a timer"), and read it before writing any HTML fragment. Chat cards are stateless and do not persist or sync state across reloads or devices; checklists, to-do lists, or trackers people keep updating belong in a Native Document instead, and files to keep, share, print or present use the artifact skill.
---

# Chat cards

A chat card is a stateless HTML fragment sent inline in a message. The chat
renders it inside its own card frame, in the app's theme, at the width of every
other chat card. Never send this kind of piece as an .html file or a generated
image.

Chat cards run in an isolated view without persistent storage: any clicks,
toggles, or inputs reset on reload and never sync across devices.

## Card, document, or file

- Card: the person looks at it or uses it here, now, without needing saved
  state (a chart of numbers they just gave, a quick comparison, a diagram, a
  calculator, or a timer).
- Native Document (teamhub-files skill): the person will keep checking off,
  editing, or syncing items over time or across devices (a checklist, to-do
  list, shopping list, or ongoing tracker).
- File (artifact skill): the piece is for other people or for later - to
  share, print, present or keep (a poster, one-pager, report, landing page) -
  or the person asks for a file, page or link.
- When both a card and a file fit, send the card and offer the file in one
  line.

## Send it

Write the snippet to a file under your workspace, then send it:

```
teamhub message send --message '{"segments":[{"type":"fragment","title":"Weekly sales","content-path":"./playground/weekly-sales.html"}]}'
```

- `title` is one plain line of at most 120 characters. Previews and quotes show
  it; do not repeat it as a heading inside the card.
- A segment carries exactly one of `content` (inline HTML/SVG) or
  `content-path` (a UTF-8 file). Keep the whole card under 2 MiB.
- Put a one-line text segment before the fragment when the card needs a lead-in.

## Shape

- A compact HTML snippet, not a document: no `<!DOCTYPE>`, `<html>`, `<head>`
  or `<body>`. Scripts and `<style>` blocks are fine.
- Width is fixed at 500px (narrower on a phone), whatever the card shows. The
  outer element fills it with `width: 100%` and sets no `width` or `max-width`
  of its own; inner blocks share the width with flex so they narrow together.
  Use `box-sizing: border-box` and let content wrap.
- Height follows the content: no fixed height, `100vh` or overflow scrolling on
  the outer element.
- The chat already draws the frame (surface, border, rounded corners, shadow)
  but adds no padding. The outer element draws no border, border-radius,
  box-shadow or background of its own, and pads its content with
  `padding: 16px` like every other chat card. Only content meant to run edge to
  edge (a chart, an image, a full-width color band) may use 0 padding, and any
  text inside it still keeps 16px from the edge.
- UI icons are text labels or inline `currentColor` SVG, not emoji. Remote images
  need stable public URLs.

## Theme

Use the chat's injected variables for card UI chrome (surfaces, dividers,
borders, controls, body text and status labels) so widgets blend into the chat
and follow its light or dark theme. Do not hard-code `font-family`; inherit
`var(--font-sans)` and set `font: inherit` on form controls.

| Variable | Use |
|---|---|
| `--color-background-primary` | control surfaces inside the card (the card itself is already this color) |
| `--color-background-secondary` | low-emphasis blocks, tracks, chips |
| `--color-text-primary` | main text and UI icons |
| `--color-text-secondary`, `--color-text-tertiary` | secondary text, axis labels |
| `--color-border-tertiary` | dividers and borders inside the card |
| `--color-accent` | accent text, borders, indicators, progress, a single data series |
| `--color-on-accent` | text on a filled accent surface |
| `--color-text-success`, `--color-text-warning`, `--color-text-danger`, `--color-text-info` | status, and extra semantic data series |
| `--color-focus` | focus rings |
| `--shadow` | shadows |
| `--border-radius` | corners |

Background variables are never text colors.

For visual content itself — illustrations, scenes, animations, diagrams,
multi-series charts, maps, color swatches, or anything where color carries
meaning or the user asks for specific colors — use explicit colors, gradients
and palettes freely (hex, `rgb()`, `hsl()`, SVG fills/gradients). Give
illustrations and scenes their own backdrop or enough contrast to read cleanly
in both light and dark themes, while keeping surrounding UI labels and
controls on the theme variables above.

## Example

```html
<div style="width:100%;box-sizing:border-box;padding:16px;color:var(--color-text-primary)">
  <div style="display:flex;justify-content:space-between;font-size:13px;color:var(--color-text-secondary)">
    <span>3 of 5 done</span><span>60%</span>
  </div>
  <div style="height:6px;margin-top:6px;border-radius:3px;background:var(--color-background-secondary)">
    <div style="width:60%;height:100%;border-radius:3px;background:var(--color-accent)"></div>
  </div>
</div>
```
