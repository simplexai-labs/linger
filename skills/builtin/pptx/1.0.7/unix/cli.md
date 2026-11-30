# PPTX Shell Commands (Bash / POSIX)

Run commands from the Context workspace root using your non-login Bash/POSIX shell (macOS, Linux, or Bash on Windows).

## Install PptxGenJS

```bash
npm --prefix ./agent install pptxgenjs
```

## Build a deck

`scripts/deck_template.js` resolves packages from `./agent` automatically, or you can set `NODE_PATH` explicitly:

```bash
NODE_PATH="$(pwd)/agent/node_modules" node ./playground/<scope>/deck.js ./playground/<scope>/<Deck>.pptx
```

## Content and render checks

```bash
NODE_PATH="$(pwd)/agent/node_modules" node <skill folder>/scripts/check_deck.js <deck.pptx> --slides <n>
```

Check whether LibreOffice (`soffice`), Poppler (`pdftoppm`), and ImageMagick (`montage`) are available:

```bash
command -v soffice pdftoppm montage
```

Render slides and build contact sheets:

```bash
soffice --headless --convert-to pdf --outdir <dir> <deck.pptx>
pdftoppm -png -r 80 <dir>/<deck>.pdf <dir>/slide
montage <dir>/slide-*.png -tile 4x3 -geometry 400x+8+8 <dir>/sheet.png
```
