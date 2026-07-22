---
name: Fetch MCP
kind: mcp
default: true
size_mb: 4
category: web-browser
deps:
  features: [node]
runtime_needs:
  outbound_net: true
install: |
  # Fetch MCP — official @modelcontextprotocol/server-fetch. Lets the model
  # GET URLs and read their content (HTML stripped to markdown). Written into
  # ~/.kimi-code/mcp.json in the standard MCP client format; the vibrator
  # materializer merges it back over the host mcp.json at startup.
  mkdir -p ~/.kimi-code
  node - <<'JS'
  const fs = require('fs');
  const path = require('path');
  const cfgPath = path.join(process.env.HOME, '.kimi-code/mcp.json');
  const data = fs.existsSync(cfgPath)
    ? JSON.parse(fs.readFileSync(cfgPath, 'utf8'))
    : { mcpServers: {} };
  data.mcpServers ||= {};
  data.mcpServers.fetch = {
    command: 'npx',
    args: ['-y', '@modelcontextprotocol/server-fetch']
  };
  fs.writeFileSync(cfgPath, JSON.stringify(data, null, 2));
  JS
source: https://github.com/modelcontextprotocol/servers/tree/main/src/fetch
---

# Fetch MCP

Official MCP fetch server — a simple, well-trusted way for the agent to
pull a URL and read it. Strips HTML to markdown so the result is
token-efficient.

## Tools provided

- `fetch(url, [max_length])` — GET the URL, return readable content

## Configuration

The install writes a stdio server entry into `~/.kimi-code/mcp.json`.
Equivalent manual command:
`kimi mcp add --transport stdio fetch -- npx -y @modelcontextprotocol/server-fetch`.

## Privacy considerations

The MCP server runs locally in the container; nothing about your code
leaves the box unless the model decides to fetch an external URL.

## Default on

~4 MB, no auth, ubiquitous use case.
