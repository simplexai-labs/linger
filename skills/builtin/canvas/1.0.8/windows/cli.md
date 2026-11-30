# Canvas Image Tool Checks (Windows PowerShell)

Check whether ImageMagick (`magick`) is available in PowerShell (Windows PowerShell / `pwsh`) before falling back to Pillow in `./agent`:

```powershell
Get-Command magick -ErrorAction SilentlyContinue
```
