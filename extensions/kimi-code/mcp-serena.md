---
name: Serena MCP
kind: mcp
default: true
size_mb: 80
category: code-intelligence
deps:
  features: [python, node]
install: |
  # Serena (oraios/serena) provides semantic, LSP-backed code retrieval and
  # editing via MCP — the model gets "Find Usages" / "Go to Definition"
  # instead of line-based grep. Pinned to a verified revision for
  # reproducible builds. Registered as a stdio server in
  # ~/.kimi-code/mcp.json; the vibrator materializer merges it back over the
  # host mcp.json at startup.
  pip install --user uv
  uvx --from git+https://github.com/oraios/serena@1d020b96069435310613d07211ced178e1fdaf78 serena-mcp-server --help >/dev/null
  mkdir -p ~/.kimi-code
  node - <<'JS'
  const fs = require('fs');
  const path = require('path');
  const cfgPath = path.join(process.env.HOME, '.kimi-code/mcp.json');
  const data = fs.existsSync(cfgPath)
    ? JSON.parse(fs.readFileSync(cfgPath, 'utf8'))
    : { mcpServers: {} };
  data.mcpServers ||= {};
  data.mcpServers.serena = {
    command: 'uvx',
    args: [
      '--from',
      'git+https://github.com/oraios/serena@1d020b96069435310613d07211ced178e1fdaf78',
      'serena-mcp-server'
    ]
  };
  fs.writeFileSync(cfgPath, JSON.stringify(data, null, 2));
  JS
source: https://github.com/oraios/serena
---

# Serena MCP

[Serena](https://github.com/oraios/serena) is a free, open-source coding
agent toolkit by `oraios`. It hooks into existing language servers
(pyright, gopls, rust-analyzer, typescript-language-server, etc.) and
exposes symbol-level code retrieval and editing through MCP.

## Why it's high-signal

Kimi Code's built-in search is line-based. Serena adds **semantic**
operations:

- `find_symbol`, `find_referencing_symbols`
- `get_symbols_overview` (project + file scopes)
- `replace_symbol_body` (atomic, type-aware edits)
- `insert_before_symbol` / `insert_after_symbol`
- `find_declaration`, `find_implementations`

The model uses these instead of fishing through full file contents,
which both saves tokens and avoids wrong-edit mistakes.

## Per-project priming

Serena indexes the project on first activation. Expect a 10-60s lag on
first invocation depending on project size; subsequent calls are fast.

## Default on

Semantic search beats ripgrep for any non-trivial refactor, so vibrator
turns it on by default. Disable it if you want a leaner image (~80 MB).
