# Memory Kit Plugin Bundle

Composite `.zip` plugin bundle demonstrating a **Connector (MCP)** + **Skill** plugin running natively on Linger's Local Computer — with zero custom bridge code.

## Contents

- `manifest.json`: registers the `memory-graph` MCP connector (`stdio`, `@modelcontextprotocol/server-memory@2.2.3`, automatically provisioned under `~/.linger/harnesses/memory-kit/runtime/` on import when `Allow unverified local plugins` is enabled).
- `skills/memory-curator/SKILL.md`: registers the `/memory-curator` skill projected across all 5 Local Computer Runtimes (`Codex`, `Claude Code`, `Pi`, `Antigravity`, and external ACP harnesses).
- `icon.svg`: static brand icon rendered via isolated `data:image/svg+xml` URLs.

## Packaging & Importing

1. Build the `.zip` archive:
   ```sh
   (cd examples/plugins && zip -r memory-kit.zip memory-kit/manifest.json memory-kit/icon.svg memory-kit/skills)
   ```
2. In Linger Desktop, open **Settings › Plugins**, enable **Allow unverified local plugins** if you want Desktop to auto-provision community `stdio` MCP packages, click **+ Import plugin**, and select `memory-kit.zip`.
3. Once enabled:
   - `Memory Graph` appears automatically under **Connected Apps › Plugin connectors** and **Agent Info › Connectors**, and its MCP tools are bound into every Agent Operation on that Computer.
   - `/memory-curator` appears under **Agent Info › Details › Plugin skills** and is active for all Runtimes on that Computer.
