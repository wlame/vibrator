#!/bin/sh
# Vibrator kimi-code config materializer — runs at container startup (called by
# entrypoint.sh, gated on VIBRATOR_HARNESS=kimi-code). Reconciles the user's
# host ~/.kimi-code tree with vibrator's baked extension artifacts using jq.
#
# Kimi Code keeps everything under one home tree (~/.kimi-code/: config.toml,
# mcp.json, sessions/, credentials, ...). The host tree mounts read-only at
# ~/.kimi-code.host (see kimicode.go HostMounts) so it can't shadow the baked
# artifacts; this script merges the two. Modeled on pi-materialize.sh.
#
# Strategy:
#   1. Seed (guarded on the sidecar dir, NON-destructive): copy the baked
#      snapshot's files over ~/.kimi-code, then the read-only host sidecar's
#      files over that (host wins per-file). NO rm -rf: sessions/ is a live rw
#      bind mount INSIDE ~/.kimi-code — a destructive reset would fail on the
#      mount root and could delete host session data through the bind. Both
#      copies skip sessions/*.
#   2. Merge mcp.json: jq deep-merge (host wins per-server, baked extension
#      MCPs survive). mcp.json is the standard MCP format
#      ({"mcpServers": {...}}), so a recursive `*` merge is format-stable —
#      no TOML processor needed. config.toml is left host-wins from step 1
#      (vibrator's kimi-code extensions bake MCPs into mcp.json, never
#      config.toml, precisely so this stays a plain JSON merge).
#   3. Replay manifest: apply integration-manifest kimi-code entries to
#      .mcpServers (off removes; other modes with an http url add). Gated on
#      the seed. No kimi-code integration wiring ships today -> no-op.
#
# Restart semantics: the merge always recomputes from snapshot x host (never a
# prior merge result), so restarts are deterministic. Because the seed is
# non-destructive, container-created files outside sessions/ may linger across
# restarts; containers are recreated on config change, so this is acceptable.
#
# Env: VIBRATOR_KIMICODE_BAKED (snapshot dir; default ~/.vibrator-kimicode-baked),
# VIBRATOR_MANIFEST (integration manifest; default
# /etc/vibrator/integrations.json). Test isolation is via HOME + KIMI_CODE_HOME.
#
# POSIX sh, no `set -e` — a materialization failure must never abort container
# startup (see entrypoint.sh's `log` rationale for the same rule).

command -v jq >/dev/null 2>&1 || exit 0
[ -n "${HOME:-}" ] || exit 0

KIMI_DIR="${KIMI_CODE_HOME:-$HOME/.kimi-code}"
HOST_DIR="$HOME/.kimi-code.host"
BAKED="${VIBRATOR_KIMICODE_BAKED:-$HOME/.vibrator-kimicode-baked}"
MANIFEST="${VIBRATOR_MANIFEST:-/etc/vibrator/integrations.json}"

_vb_log() { [ -n "${VIBRATOR_VERBOSE:-}" ] && printf '[vibrator] %s\n' "$*" >&2; return 0; }

# _vb_copy_tree SRC — copy regular files and symlinks from SRC over $KIMI_DIR,
# creating parent dirs as needed. Skips sessions/* (a live rw bind mount) so
# the materializer never writes through the mount to the host.
_vb_copy_tree() {
    src="$1"
    [ -d "$src" ] || return 0
    (cd "$src" && find . \( -type f -o -type l \) 2>/dev/null) | while IFS= read -r rel; do
        rel="${rel#./}"
        case "$rel" in
            sessions/*) continue ;;
        esac
        mkdir -p "$KIMI_DIR/$(dirname "$rel")" 2>/dev/null
        cp -a "$src/$rel" "$KIMI_DIR/$rel" 2>/dev/null
    done
    return 0
}

# --- 1. Seed from the host sidecar (armed only once the mount provides it) ---
seeded=false
if [ -d "$HOST_DIR" ]; then
    mkdir -p "$KIMI_DIR"
    _vb_copy_tree "$BAKED"
    _vb_copy_tree "$HOST_DIR"
    seeded=true
    _vb_log "kimi-code: seeded .kimi-code tree from baked snapshot + host sidecar"
fi

# --- 2. jq merge of mcp.json (baked x host, host wins per-server) ------------
# Only when BOTH baked and host copies exist (otherwise step 1's host-wins copy
# already left the right file in place). tmp + mv, never a half-write; on jq
# failure (malformed host JSON) the step-1 host copy stays in place.
if [ "$seeded" = true ] && [ -f "$BAKED/mcp.json" ] && [ -f "$HOST_DIR/mcp.json" ]; then
    if jq -cs '.[0] * .[1]' "$BAKED/mcp.json" "$HOST_DIR/mcp.json" > "$KIMI_DIR/mcp.json.tmp" 2>/dev/null; then
        mv "$KIMI_DIR/mcp.json.tmp" "$KIMI_DIR/mcp.json"
        _vb_log "kimi-code: merged mcp.json (baked x host)"
    else
        rm -f "$KIMI_DIR/mcp.json.tmp"
    fi
fi

# --- 3. Replay integration manifest (kimi-code/* entries; no-op today) -------
# Gated on the seed: an unseeded baked config is never mutated, so an `off`
# entry can never delete a baked MCP from a fresh-host image.
if [ "$seeded" = true ] && [ -f "$MANIFEST" ]; then
    HARNESS_ID="${VIBRATOR_HARNESS:-kimi-code}"
    CFG="$KIMI_DIR/mcp.json"
    [ -f "$CFG" ] || printf '{"mcpServers":{}}' > "$CFG"
    jq -c --arg h "$HARNESS_ID" '.[]? | select(.harness == $h or .harness == "*")' "$MANIFEST" 2>/dev/null | while IFS= read -r entry; do
        name=$(printf '%s' "$entry" | jq -r '.mcp.name // empty')
        [ -z "$name" ] && continue
        var="VIBRATOR_INTEGRATION_MODE_$(printf '%s' "$name" | tr 'a-z-' 'A-Z_')"
        eval "mode=\${$var:-auto}"
        http_url=$(printf '%s' "$entry" | jq -r '.mcp.http.url // empty')
        case "$mode" in
            off)
                jq -c --arg n "$name" 'del(.mcpServers[$n])' "$CFG" > "$CFG.tmp" 2>/dev/null \
                    && mv "$CFG.tmp" "$CFG" || rm -f "$CFG.tmp"
                _vb_log "kimi-code: manifest removed MCP $name"
                ;;
            *)
                [ -n "$http_url" ] || continue
                jq -c --arg n "$name" --arg u "$http_url" '.mcpServers[$n] = {"url":$u}' "$CFG" > "$CFG.tmp" 2>/dev/null \
                    && mv "$CFG.tmp" "$CFG" || rm -f "$CFG.tmp"
                _vb_log "kimi-code: manifest registered MCP $name"
                ;;
        esac
    done
fi

exit 0
