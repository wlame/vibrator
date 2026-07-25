---
name: Dracula theme
kind: tool
default: false
size_mb: 0
category: harness-specific
runtime_needs:
  outbound_net: true
install: |
  mkdir -p "$HOME/.config/opencode/themes"
  # Pinned to an immutable commit SHA (not the mutable "main" branch ref)
  # so the theme's byte content can never change out from under a build —
  # a git blob at a fixed commit is content-addressed and cannot drift.
  # The SHA-256 below is a second, independent check on top of that (the
  # bytes fetched must match what was verified at pin time, not just
  # "whatever main currently resolves the SHA to"). Bump both together if
  # the upstream theme changes: find the new commit with
  # `git ls-remote https://github.com/dracula/opencode main`, then
  # re-download dracula.json at that commit and re-hash it.
  DRACULA_COMMIT=e7b8ba5bff2eca780c974a241d233230e58c4e0c
  DRACULA_SHA256=9df207ddc9d75341a31572091c66204279cf1e2aac3c78be8d3191c668db20ef
  DRACULA_DEST="$HOME/.config/opencode/themes/dracula.json"
  DRACULA_URL="https://raw.githubusercontent.com/dracula/opencode/${DRACULA_COMMIT}/dracula.json"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$DRACULA_URL" -o "$DRACULA_DEST"
  else
    wget -qO "$DRACULA_DEST" "$DRACULA_URL"
  fi
  echo "${DRACULA_SHA256}  ${DRACULA_DEST}" | sha256sum -c -
  # Set as active theme in tui.json (jq-merge, idempotent).
  mkdir -p "$HOME/.config/opencode"
  jq '. + {"$schema":"https://opencode.ai/tui.json","theme":"dracula"}' \
     "$HOME/.config/opencode/tui.json" 2>/dev/null \
     > "$HOME/.config/opencode/tui.json.tmp" \
     && mv "$HOME/.config/opencode/tui.json.tmp" "$HOME/.config/opencode/tui.json" \
     || echo '{"$schema":"https://opencode.ai/tui.json","theme":"dracula"}' > "$HOME/.config/opencode/tui.json"
source: https://github.com/dracula/opencode
---

# Dracula theme

The official Dracula theme port for OpenCode — the iconic dark
purple-on-near-black palette with eye-catching pink, cyan, and yellow
accents. Same palette as Dracula for VS Code, vim, iTerm, etc.

## Install

Drops `dracula.json` into `~/.config/opencode/themes/` and sets it as
the active theme in `~/.config/opencode/tui.json`. Switch at runtime
with `/theme` if you want to flip back.

## Why off by default

Themes are personal. OpenCode's built-in `opencode` theme is a sane
neutral default; users opt into specific palettes.
