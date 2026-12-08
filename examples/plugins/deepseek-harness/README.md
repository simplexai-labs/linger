# DeepSeek Harness Plugin Bundle

Thin declarative plugin bundle for running `@deepseek-ai/dsh` (`dsh --profile acp`) directly on Linger's native ACP 1.0 runner — with zero JavaScript bridge code.

## Contents

- `manifest.json`: declarative ACP harness registration (`id: "dsh"`, `command: "dsh"`, `args: ["--profile", "acp"]`, `npm_package: "@deepseek-ai/dsh@0.2.2-rc.5"`, allowlisted `DEEPSEEK_API_KEY` and `DEEPSEEK_BASE_URL`).
- `icon.svg`: static brand icon rendered via isolated `data:image/svg+xml` URLs.

## Packaging & Importing

1. Build the `.zip` archive:
   ```sh
   (cd examples/plugins && zip -r deepseek-harness.zip deepseek-harness/manifest.json deepseek-harness/icon.svg)
   ```
2. In Linger Desktop, open **Settings › Plugins**, click **+ Import plugin**, select `deepseek-harness.zip`, and click **Configure** to save your `DEEPSEEK_API_KEY` locally on your Computer (`0600`). If `dsh` is not already installed on `PATH`, Linger Desktop automatically provisions `@deepseek-ai/dsh` under `~/.linger/harnesses/dsh/runtime/`.
