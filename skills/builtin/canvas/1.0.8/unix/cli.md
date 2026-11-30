# Canvas Image Tool Checks (Bash / POSIX)

Check whether ImageMagick (`magick`) is available in Bash/POSIX (macOS, Linux, or Bash on Windows) before falling back to Pillow in `./agent`:

```bash
command -v magick
```
