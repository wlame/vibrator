#!/bin/sh
# Vibrator opencode config materializer — runs at container startup (called
# by entrypoint.sh, gated on VIBRATOR_HARNESS=opencode). Reconciles the
# user's host ~/.config/opencode directory with vibrator's baked extension
# artifacts using jq — the same tool the extensions bake with.
#
# Strategy:
#   1. Seed (guarded on the sidecar dir): restore the pristine baked
#      snapshot into ~/.config/opencode, then copy the read-only host
#      sidecar's files over it — host wins per-file.
#   2. Merge: jq deep-merge (baked * host) the two extension-managed JSON
#      files, config.json and tui.json — host wins per-key, baked .mcp
#      entries and theme keys survive unless the host names the same key.
#      Keep jq's -c (compact) output: the verification gate matches
#      compact substrings against the merged files.
#
# Restart semantics: the merge base is always the snapshot, never a prior
# merge result, so container restarts are idempotent; in-container edits
# under ~/.config/opencode are rebuilt from snapshot x host on each start
# when a host sidecar exists (same behavior as the codex/claude seeds).
#
# Env: XDG_CONFIG_HOME (config root; default ~/.config),
# VIBRATOR_OPENCODE_BAKED (snapshot dir; default ~/.vibrator-opencode-baked).
#
# POSIX sh, no `set -e` — a materialization failure must never abort
# container startup (see entrypoint.sh's `log` rationale for the same rule).

command -v jq >/dev/null 2>&1 || exit 0
# Refuse to run with no home anchor at all — CONF_DIR would otherwise
# resolve to /.config/opencode and the seed would rm -rf a root-level path.
[ -n "${XDG_CONFIG_HOME:-}${HOME:-}" ] || exit 0

CONF_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/opencode"
HOST_DIR="$CONF_DIR.host"
BAKED="${VIBRATOR_OPENCODE_BAKED:-$HOME/.vibrator-opencode-baked}"

_vb_log() { [ -n "${VIBRATOR_VERBOSE:-}" ] && printf '[vibrator] %s\n' "$*" >&2; return 0; }

# --- 1. Seed from the host sidecar (armed only once the mount provides it) ---
seeded=false
if [ -d "$HOST_DIR" ]; then
    rm -rf "$CONF_DIR"
    if [ -d "$BAKED" ]; then
        cp -a "$BAKED" "$CONF_DIR" 2>/dev/null
    fi
    mkdir -p "$CONF_DIR"
    cp -a "$HOST_DIR/." "$CONF_DIR/" 2>/dev/null
    seeded=true
    _vb_log "opencode: seeded config dir from host sidecar"
fi

# --- 2. jq deep-merge the extension-managed JSON files -----------------------
# `*` is jq's recursive object merge: host wins per-key, baked keys survive.
# On jq failure (malformed host JSON) the step-1 host copy stays in place —
# host-wins degradation, never a broken half-write (tmp + mv).
_vb_merge_json() {
    f="$1"
    { [ -f "$BAKED/$f" ] && [ -f "$HOST_DIR/$f" ]; } || return 0
    if jq -cs '.[0] * .[1]' "$BAKED/$f" "$HOST_DIR/$f" > "$CONF_DIR/$f.tmp" 2>/dev/null; then
        mv "$CONF_DIR/$f.tmp" "$CONF_DIR/$f"
        _vb_log "opencode: merged $f (baked * host)"
    else
        rm -f "$CONF_DIR/$f.tmp"
    fi
    return 0
}
if [ "$seeded" = true ]; then
    _vb_merge_json config.json
    _vb_merge_json tui.json
fi

exit 0
