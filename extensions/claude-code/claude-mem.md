---
id: claude-mem
name: claude-mem
kind: plugin
category: memory
default: false
size_mb: 200
deps:
  features: [node, python]
install: |
  # We deliberately bypass `npx claude-mem install`, whose non-TTY defaults
  # silently answer "No" to the "Overwrite existing installation?" prompt.
  # Everything below is the marketplace clone + the hook runtime deps.
  mkdir -p "$HOME/.claude-mem"
  mkdir -p "$HOME/.claude/plugins/marketplaces"
  git clone --depth 1 https://github.com/thedotmack/claude-mem.git \
    "$HOME/.claude/plugins/marketplaces/thedotmack"
  # Claude resolves a plugin from cache/<marketplace>/<plugin>/<version>/, and
  # claude-mem's own hooks search `cache/thedotmack/claude-mem/[0-9]*/` — a
  # version-NUMBER glob, not a git SHA. Install into the version dir read from
  # the plugin manifest so the directory we populate is the one the hooks run
  # from. (A git-short-SHA dir never matches that glob, so Claude re-fetches a
  # dependency-less copy at runtime and the worker crashes with "Cannot find
  # module 'zod/v3'".)
  CM_SRC="$HOME/.claude/plugins/marketplaces/thedotmack/plugin"
  CM_VERSION=$(jq -r '.version // empty' "$CM_SRC/.claude-plugin/plugin.json" 2>/dev/null)
  # Fall back to the 12-char short SHA if the manifest carries no version.
  # rev-parse is POSIX-safe under dash (no bash ${VAR:0:N} substring needed).
  [ -n "$CM_VERSION" ] || CM_VERSION=$(cd "$HOME/.claude/plugins/marketplaces/thedotmack" && git rev-parse --short=12 HEAD)
  CM_DEST="$HOME/.claude/plugins/cache/thedotmack/claude-mem/$CM_VERSION"
  mkdir -p "$CM_DEST"
  cp -r "$CM_SRC/." "$CM_DEST/"

  # Install the bundled-hook runtime dependencies declared in plugin/package.json
  # (zod ^4 — which provides the `zod/v3` subpath the worker imports — plus the
  # tree-sitter grammars). Without this node_modules the stop/worker hook fails
  # on every event. The plugin ships only a bun.lock, so resolve fresh from
  # package.json with npm. Native grammar builds use the python + build-essential
  # in the image; if a native build fails, retry with --ignore-scripts so the
  # pure-JS deps (zod) still land and the worker stops crashing.
  ( cd "$CM_DEST" && npm install --omit=dev --no-audit --no-fund ) \
    || ( cd "$CM_DEST" && npm install --omit=dev --no-audit --no-fund --ignore-scripts )
source: https://github.com/thedotmack/claude-mem
---

# claude-mem

Persistent memory across Claude Code sessions. Captures tool-use observations
during a session, summarizes them with an LLM in a background worker, and
re-injects relevant context at the start of subsequent sessions.

claude-mem installs as an ordinary plugin and runs entirely inside the
container, in its own default (local) runtime. Vibrator does no host-side
setup for it.

## Making memory survive the container

Everything claude-mem writes lives under `~/.claude-mem` **inside** the
container. Containers are recreated whenever the resolved image spec
changes, so by default its memory does not outlive the container — which
rather defeats the point of a memory plugin.

Vibrator no longer special-cases this with a built-in bind mount. Use the
generic per-workspace `mounts` mechanism instead, which does the same job
without claude-mem needing to be a special case:

```bash
vibrate --mount=~/.cache/vibrator/claude-mem:~/.claude-mem
```

or, equivalently, in `.vb`:

```toml
mounts = ["~/.cache/vibrator/claude-mem:~/.claude-mem"]
```

Point it at a per-project path if you want each workspace to keep its own
memory rather than sharing one store across all of them.

## Earlier versions

Vibrator used to integrate with claude-mem's **server-beta** runtime: a
host-side docker-compose stack, a DSN in `~/.config/vibrator/claude-mem.toml`,
and project-scoped API keys auto-minted into `.vb` on first `vibrate`. That
whole path is gone, along with `vibrate prereqs` and the `[prereqs]` table.
If you have a `.vb` carrying a `[prereqs.claude-mem-server-beta]` section, it
is now inert and can be deleted.
