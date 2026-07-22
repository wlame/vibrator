---
name: Context7 MCP
kind: mcp
default: true
size_mb: 5
category: documentation
deps:
  features: [node]
runtime_needs:
  outbound_net: true
install: |
  # Context7 by Upstash — fetches current library documentation. Written
  # into ~/.kimi-code/mcp.json in the standard MCP client format; Kimi Code
  # discovers stdio servers declared there. The vibrator materializer
  # snapshots this file at build and jq-merges it back over the host's
  # mcp.json at startup (host wins per-server), so this baked entry survives.
  mkdir -p ~/.kimi-code
  node - <<'JS'
  const fs = require('fs');
  const path = require('path');
  const cfgPath = path.join(process.env.HOME, '.kimi-code/mcp.json');
  const data = fs.existsSync(cfgPath)
    ? JSON.parse(fs.readFileSync(cfgPath, 'utf8'))
    : { mcpServers: {} };
  data.mcpServers ||= {};
  data.mcpServers.context7 = {
    command: 'npx',
    args: ['-y', '@upstash/context7-mcp']
  };
  fs.writeFileSync(cfgPath, JSON.stringify(data, null, 2));
  JS
source: https://github.com/upstash/context7
---

# Context7 MCP

[Context7](https://github.com/upstash/context7) by Upstash gives the
model **current** library documentation — it resolves your specific
library version and fetches API references on demand. Solves the chronic
"the model is using a deprecated API" problem.

## What it adds

Two tools:

- `resolve-library-id` — turns "react" into the canonical
  `facebook/react@19.0.0` id
- `query-docs` — pulls the documentation for that exact version

The model invokes these automatically when a user asks about a library,
framework, SDK, or CLI tool.

## Configuration

The install writes a stdio server entry into `~/.kimi-code/mcp.json`
using the standard `mcpServers` format. You can also add it interactively
with `kimi mcp add --transport stdio context7 -- npx -y @upstash/context7-mcp`
or via `/mcp-config` in the TUI.

## Default on

Cheap (~5 MB), high-value, no auth required — defaults to on.
