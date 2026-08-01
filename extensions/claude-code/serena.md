---
name: Serena
description: LSP-backed code MCP — symbols, refs, find-implementations, rename across ~12 languages
kind: mcp
category: code-intelligence
default: true
size_mb: 100
deps:
  features: [python]
install: |
  claude mcp add serena \
    --scope user \
    -- uvx --from git+https://github.com/oraios/serena@1d020b96069435310613d07211ced178e1fdaf78 serena start-mcp-server --project-from-cwd
source: https://github.com/oraios/serena
---

# Serena

Semantic code analysis MCP server, LSP-backed. Provides symbol lookup,
references, find-implementations, rename, and diagnostic inspection across
~12 languages.

## How it runs

Serena runs **inside the container**, like every other MCP in this
catalogue. The `install:` block above registers it with `claude mcp add` at
image-build time, and Claude Code spawns it per session via `uvx` from a
commit-pinned checkout.

There is no host server, no probe, and no transport switching: vibrator
used to special-case Serena with a `[integrations]` hosting mode in `.vb`
and an HTTP-with-stdio-fallback wrapper, and that machinery is gone. If you
want to run a shared Serena server on your host, point at it the same way
you would any other MCP — add your own entry to the host
`~/.claude.json`, which the entrypoint merges in.

## Why on by default

It's the workhorse MCP for any non-trivial code editing — symbol lookup
beats grep for understanding "where is X used" in unfamiliar codebases.
Python via `uv` is cheap (already in most profiles).

## Project memories

Serena writes per-project memories to `.serena/memories/`. The directory is
gitignored by default — see CLAUDE.md / project-level rules for write
guidance.
