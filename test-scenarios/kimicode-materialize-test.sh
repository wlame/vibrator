#!/bin/sh
# Verification gate for kimicode-materialize.sh. Requires `jq` on PATH.
# Run: sh test-scenarios/kimicode-materialize-test.sh
set -u
SCRIPT_DIR=$(cd "$(dirname "$0")/.." && pwd)
MAT="$SCRIPT_DIR/templates/scripts/kimicode-materialize.sh"
fail=0
check() { if [ "$2" = "$3" ] || { [ "$1" = contains ] && printf '%s' "$2" | grep -qF "$3"; }; then echo "ok: $4"; else echo "FAIL: $4 (got: $2)"; fail=1; fi; }

# Build one fixture world per case: a fake baked snapshot + a fake host
# sidecar dir, both under a temp HOME so the materializer resolves the
# same paths it would at container startup (KIMI_DIR defaults to
# $HOME/.kimi-code, HOST_DIR is always $HOME/.kimi-code.host).
make_baked() { # $1 = dir
    mkdir -p "$1/extensions"
    printf '%s' '{"mcpServers":{"context7":{"command":"npx","args":["-y","@upstash/context7-mcp"]},"shared-mcp":{"command":"baked-cmd"}}}' > "$1/mcp.json"
    printf 'baked-toml-content\n' > "$1/config.toml"
    echo 'baked extension artifact' > "$1/extensions/note.txt"
}
make_host() { # $1 = dir
    mkdir -p "$1/sessions"
    printf '%s' '{"mcpServers":{"user-thing":{"command":"user-cmd"},"shared-mcp":{"command":"host-cmd"}}}' > "$1/mcp.json"
    printf 'host-toml-content\n' > "$1/config.toml"
    echo 'host session (must never be copied)' > "$1/sessions/host-session.jsonl"
}
setup_world() { # $1 = temp root; container ~/.kimi-code = baked image state
    export HOME="$1/home"
    export VIBRATOR_KIMICODE_BAKED="$1/baked"
    export VIBRATOR_MANIFEST="$1/none.json"
    export VIBRATOR_HARNESS=kimi-code
    mkdir -p "$HOME"
    echo '[]' > "$VIBRATOR_MANIFEST"
    make_baked "$VIBRATOR_KIMICODE_BAKED"
    make_baked "$HOME/.kimi-code"
    mkdir -p "$HOME/.kimi-code/sessions"
    echo 'container session (must never be touched)' > "$HOME/.kimi-code/sessions/live.jsonl"
}

# --- Case 1: host sidecar + baked snapshot -> union, host wins on conflict ---
T=$(mktemp -d); setup_world "$T"
mkdir -p "$VIBRATOR_KIMICODE_BAKED/sessions"
echo 'baked session (must never be copied)' > "$VIBRATOR_KIMICODE_BAKED/sessions/baked-session.jsonl"
make_host "$HOME/.kimi-code.host"
mkdir -p "$HOME/.kimi-code.host/sessions"
echo 'host session (must never be copied)' > "$HOME/.kimi-code.host/sessions/host-session.jsonl"
sh "$MAT"
MCP="$HOME/.kimi-code/mcp.json"
check contains "$(cat "$MCP")" 'context7'   "baked MCP survives"
check contains "$(cat "$MCP")" 'user-thing' "host MCP present"
check exact "$(jq -r '.mcpServers["shared-mcp"].command' "$MCP")" 'host-cmd' "host wins per-key in mcp.json"
check exact "$(cat "$HOME/.kimi-code/config.toml")" 'host-toml-content' "host wins whole-file copy for non-JSON artifacts"
[ -f "$HOME/.kimi-code/extensions/note.txt" ] && echo "ok: baked extension artifact present" || { echo "FAIL: baked extension artifact missing"; fail=1; }
check exact "$(cat "$HOME/.kimi-code/sessions/live.jsonl")" 'container session (must never be touched)' "sessions carve-out: pre-existing container session untouched"
[ -f "$HOME/.kimi-code/sessions/host-session.jsonl" ] && { echo "FAIL: host session leaked into sessions/"; fail=1; } || echo "ok: host sessions/* never copied"
[ -f "$HOME/.kimi-code/sessions/baked-session.jsonl" ] && { echo "FAIL: baked session leaked into sessions/"; fail=1; } || echo "ok: baked sessions/* never copied"

# --- Case 2: no host sidecar -> baked artifacts still materialize untouched --
T2=$(mktemp -d); setup_world "$T2"
before=$(cat "$HOME/.kimi-code/mcp.json")
sh "$MAT"; rc=$?
check exact "$rc" '0' "no host sidecar: exits 0"
check exact "$(cat "$HOME/.kimi-code/mcp.json")" "$before" "no host sidecar: baked mcp.json left untouched"

# --- Case 3: malformed host mcp.json -> materializer never aborts startup ---
T3=$(mktemp -d); setup_world "$T3"
mkdir -p "$HOME/.kimi-code.host"
printf '%s' '{"mcpServers": this is not valid json' > "$HOME/.kimi-code.host/mcp.json"
sh "$MAT"; rc=$?
check exact "$rc" '0' "malformed host mcp.json: materializer exits 0 (never aborts startup)"
check exact "$(cat "$HOME/.kimi-code/mcp.json")" '{"mcpServers": this is not valid json' "malformed host mcp.json: step-1 host-wins copy stays in place (no half-written merge)"

[ "$fail" = 0 ] && echo "ALL PASS" || echo "FAILURES PRESENT"
exit "$fail"
