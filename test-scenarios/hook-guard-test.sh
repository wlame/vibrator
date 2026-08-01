#!/bin/sh
# Verification gate for entrypoint.sh's hook guard (section 7c): hooks that
# cannot run inside the container get disabled, and hooks that CAN run — or
# whose runnability can't be determined — are left alone.
#
# Requires `jq` + `base64` on PATH. Run: sh test-scenarios/hook-guard-test.sh
set -u
SCRIPT_DIR=$(cd "$(dirname "$0")/.." && pwd)
ENTRY="$SCRIPT_DIR/templates/scripts/entrypoint.sh"
fail=0
check() { if [ "$2" = "$3" ] || { [ "$1" = contains ] && printf '%s' "$2" | grep -qF "$3"; }; then echo "ok: $4"; else echo "FAIL: $4 (got: $2)"; fail=1; fi; }

# Runs the entrypoint against a throwaway HOME containing the settings.json
# built from stdin, then echoes the resulting settings.json. `true` is the
# command the entrypoint exec's, so it returns instead of starting a shell.
#
# Stderr goes to $ERRLOG, a FIXED path rather than a per-run temp file:
# run_entry is called inside `$(...)`, so any variable it assigns dies with
# the subshell and can't be read by the assertions that follow.
ERRLOG=$(mktemp -d)/stderr.log
run_entry() {
    T=$(mktemp -d)
    mkdir -p "$T/.claude"
    cat > "$T/.claude/settings.json"
    # No settings.host.json on purpose: step 5's host merge must not run, so
    # the file under test reaches section 7c exactly as written above.
    env HOME="$T" \
        WORKSPACE_PATH="" \
        VIBRATOR_HARNESS=claude-code \
        sh "$ENTRY" true 2>"$ERRLOG"
    cat "$T/.claude/settings.json"
}

hookjson() {
    # $1 = command string -> a one-hook PostToolUse settings document
    jq -nc --arg c "$1" \
        '{hooks: {PostToolUse: [{matcher: "Edit", hooks: [{type: "command", command: $c}]}]}}'
}

# --- Case 1: existing script path -> hook kept -----------------------------
KEEP=$(mktemp -d)/keep.sh
mkdir -p "$(dirname "$KEEP")"
printf '#!/bin/sh\nexit 0\n' > "$KEEP"
chmod +x "$KEEP"
got=$(hookjson "sh $KEEP --check" | run_entry)
check contains "$got" "$KEEP" "existing script path: hook kept"

# --- Case 2: dangling absolute path -> hook dropped ------------------------
got=$(hookjson "python3 /nonexistent/dir/ruff_format.py" | run_entry)
n=$(printf '%s' "$got" | jq '[.hooks // {} | .[]? | .[]? | .hooks[]?] | length')
check exact "$n" "0" "dangling script path: hook dropped"
check contains "$(cat "$ERRLOG")" "script not found: /nonexistent/dir/ruff_format.py" \
    "dangling script path: reported with the resolved path"

# --- Case 2b: the whole event is pruned once its last hook goes ------------
ev=$(printf '%s' "$got" | jq -r '.hooks | has("PostToolUse")')
check exact "$ev" "false" "dangling script path: emptied event removed"

# --- Case 3: unknown program as first word -> hook dropped -----------------
got=$(hookjson "definitely-not-a-real-tool-xyz --run" | run_entry)
n=$(printf '%s' "$got" | jq '[.hooks // {} | .[]? | .[]? | .hooks[]?] | length')
check exact "$n" "0" "unknown program: hook dropped"
check contains "$(cat "$ERRLOG")" "command not found: definitely-not-a-real-tool-xyz" \
    "unknown program: reported by name"

# --- Case 4: unresolvable variable in the path -> hook KEPT ----------------
# The BIAS rule: we can't evaluate $SOME_PLUGIN_ROOT, so we must not guess.
got=$(hookjson 'python3 $SOME_PLUGIN_ROOT/hooks/fmt.py' | run_entry)
check contains "$got" 'SOME_PLUGIN_ROOT' "unresolvable variable: hook kept"

# --- Case 5: $HOME-relative path that exists -> hook kept ------------------
# Written into the throwaway HOME by the runner itself, so the path only
# resolves if the guard expands $HOME the way the shell would.
T5=$(mktemp -d)
mkdir -p "$T5/.claude/hooks"
printf '#!/bin/sh\nexit 0\n' > "$T5/.claude/hooks/fmt.sh"
ERRLOG="$T5/stderr.log"
hookjson 'sh $HOME/.claude/hooks/fmt.sh' > "$T5/.claude/settings.json"
env HOME="$T5" WORKSPACE_PATH="" VIBRATOR_HARNESS=claude-code \
    sh "$ENTRY" true 2>"$ERRLOG"
got=$(cat "$T5/.claude/settings.json")
check contains "$got" 'fmt.sh' "\$HOME-relative existing path: hook kept"

# --- Case 6: interpreter inside a wrapper -> hook dropped ------------------
# `sh -c "psql ..."`: the first token (sh) exists, so only the curated
# interpreter scan can catch this. Skipped when psql happens to be installed.
if command -v psql >/dev/null 2>&1; then
    echo "skip: psql present on this host, wrapper case not exercised"
else
    got=$(hookjson 'sh -c "psql -c select" ' | run_entry)
    n=$(printf '%s' "$got" | jq '[.hooks // {} | .[]? | .[]? | .hooks[]?] | length')
    check exact "$n" "0" "wrapped interpreter: hook dropped"
fi

# --- Case 7: a runnable hook survives alongside a broken sibling -----------
mixed=$(jq -nc --arg keep "sh $KEEP" \
    '{hooks: {PostToolUse: [
        {matcher: "Edit", hooks: [
            {type: "command", command: $keep},
            {type: "command", command: "python3 /nope/missing.py"}
        ]}
    ]}}')
got=$(printf '%s' "$mixed" | run_entry)
n=$(printf '%s' "$got" | jq '[.hooks // {} | .[]? | .[]? | .hooks[]?] | length')
check exact "$n" "1" "mixed group: only the broken hook dropped"
check contains "$got" "$KEEP" "mixed group: runnable sibling kept"

# --- Case 8: no hooks at all -> no crash, valid JSON out -------------------
got=$(echo '{}' | run_entry)
valid=$(printf '%s' "$got" | jq -e . >/dev/null 2>&1 && echo yes || echo no)
check exact "$valid" "yes" "empty settings: still valid JSON"

# --- Case 9: the entrypoint still execs the ORIGINAL command ---------------
# Regression guard. The guard tokenizes hook commands with `set --`, which at
# top level would overwrite the script's "$@" — the user's command, consumed
# by the final `exec "$@"`. The container would then launch the hook's argv
# instead of the shell. Scoping the tokenizer inside a function is what keeps
# "$@" intact, and only a test that actually inspects what got exec'd can
# catch a regression: every settings.json assertion above still passes.
T9=$(mktemp -d)
mkdir -p "$T9/.claude"
hookjson "python3 /nope/missing.py --flag" > "$T9/.claude/settings.json"
ran=$(env HOME="$T9" WORKSPACE_PATH="" VIBRATOR_HARNESS=claude-code \
    sh "$ENTRY" /bin/echo "REAL-COMMAND-RAN" 2>/dev/null)
check exact "$ran" "REAL-COMMAND-RAN" "entrypoint execs the original command, not the hook argv"

if [ "$fail" -ne 0 ]; then echo "FAILURES"; exit 1; fi
echo "all hook-guard scenarios passed"
