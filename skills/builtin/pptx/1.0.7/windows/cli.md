# PPTX Shell Commands (Windows PowerShell)

Run commands from the Context workspace root using PowerShell (`powershell`). Never use bash syntax such as `command -v`, `NODE_PATH="$(pwd)/..."`, or `<<'EOF'`.

## Install PptxGenJS

```powershell
npm --prefix ./agent install pptxgenjs
```

## Build a deck

`scripts/deck_template.js` resolves packages from `./agent` directly when invoked with `node`, or you can set `$env:NODE_PATH`:

```powershell
node .\playground\<scope>\deck.js .\playground\<scope>\<Deck>.pptx
```

```powershell
$env:NODE_PATH = "$PWD\agent\node_modules"; node .\playground\<scope>\deck.js .\playground\<scope>\<Deck>.pptx
```

## Content and render checks

```powershell
node <skill folder>\scripts\check_deck.js <deck.pptx> --slides <n>
```

Check whether LibreOffice (`soffice`), Poppler (`pdftoppm`), and ImageMagick (`montage`) are available:

```powershell
Get-Command soffice, pdftoppm, montage -ErrorAction SilentlyContinue
```

Render slides and build contact sheets:

```powershell
soffice --headless --convert-to pdf --outdir <dir> <deck.pptx>
pdftoppm -png -r 80 <dir>\<deck>.pdf <dir>\slide
montage <dir>\slide-*.png -tile 4x3 -geometry 400x+8+8 <dir>\sheet.png
```
