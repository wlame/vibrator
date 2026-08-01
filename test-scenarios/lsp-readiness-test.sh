#!/bin/sh
# Verification gate for entrypoint.sh's language-server readiness check
# (section 13): every LSP server the image CLAIMS to ship must resolve on the
# runtime PATH, and a miss must be loud.
#
# Why this gate exists at all: the failure it guards against is silent. When a
# language server is absent, Claude Code's LSP tool simply never appears and
# the agent falls back to text search without saying so. A check that itself
# fails silently would be worse than no check, so both directions are asserted
# — warns when missing, stays quiet when present.
#
# Requires `jq`. Run: sh test-scenarios/lsp-readiness-test.sh
set -u
SCRIPT_DIR=$(cd "$(dirname "$0")/.." && pwd)
ENTRY="$SCRIPT_DIR/templates/scripts/entrypoint.sh"
fail=0
check() { if [ "$2" = "$3" ] || { [ "$1" = contains ] && printf '%s' "$2" | grep -qF "$3"; }; then echo "ok: $4"; else echo "FAIL: $4 (got: $2)"; fail=1; fi; }

# A throwaway HOME + a fake bin dir we can put stub servers into.
T=$(mktemp -d)
mkdir -p "$T/.claude" "$T/bin"
echo '{}' > "$T/.claude/settings.json"

stub() { printf '#!/bin/sh\nexit 0\n' > "$T/bin/$1"; chmod +x "$T/bin/$1"; }

# $1 = VIBRATOR_FEATURES_LIST, $2 = extra env assignments (may be empty).
# Echoes the entrypoint's stderr. PATH is scoped so only the stubs we created
# for a given case are visible as language servers.
run_entry() {
    env HOME="$T" WORKSPACE_PATH="" VIBRATOR_HARNESS=claude-code \
        PATH="$T/bin:$PATH" \
        VIBRATOR_FEATURES_LIST="$1" \
        ${2:+VIBRATOR_VERBOSE=1} \
        sh "$ENTRY" true 2>&1
}

# --- Case 1: image claims a server it does not have -> loud warning --------
got=$(run_entry "go,gopls-lsp" "")
check contains "$got" "WARNING: language server(s)" "missing server: warns"
check contains "$got" "gopls (from feature gopls-lsp)" "missing server: names the binary and its feature"
check contains "$got" "image defect" "missing server: says it is an image defect, not a user error"
check contains "$got" "vibrate --rebuild" "missing server: gives the fix command"

# --- Case 2: several missing -> all reported, not just the first -----------
got=$(run_entry "gopls-lsp,pyright-lsp,typescript-lsp" "")
n=$(printf '%s' "$got" | grep -c "from feature ")
check exact "$n" "3" "all missing servers reported, not just the first"

# --- Case 3: server present -> silent --------------------------------------
stub gopls
got=$(run_entry "go,gopls-lsp" "")
if printf '%s' "$got" | grep -q "WARNING: language server"; then
    echo "FAIL: present server still warned"; fail=1
else
    echo "ok: present server: no warning"
fi

# --- Case 4: feature absent from the image -> not checked at all -----------
# An image without the pyright-lsp feature is not expected to ship
# basedpyright-langserver; warning there would be pure noise.
got=$(run_entry "python,gh" "")
if printf '%s' "$got" | grep -q "WARNING: language server"; then
    echo "FAIL: warned about a feature not in the image"; fail=1
else
    echo "ok: feature not in image: not checked"
fi

# --- Case 5: partial — one present, one missing ----------------------------
got=$(run_entry "gopls-lsp,typescript-lsp" "")
check contains "$got" "typescript-language-server (from feature typescript-lsp)" \
    "partial: reports the missing one"
if printf '%s' "$got" | grep -q "gopls (from feature"; then
    echo "FAIL: partial: reported the present one as missing"; fail=1
else
    echo "ok: partial: does not report the present one"
fi

# --- Case 6: verbose names the resolved path -------------------------------
got=$(run_entry "gopls-lsp" verbose)
check contains "$got" "lsp: gopls resolved" "verbose: reports resolution"

# --- Case 7: the check never blocks startup --------------------------------
# A missing server is a warning, not a failure: the container must still come
# up and exec the user's command, or a cosmetic image defect becomes an outage.
ran=$(env HOME="$T" WORKSPACE_PATH="" VIBRATOR_HARNESS=claude-code \
    VIBRATOR_FEATURES_LIST="gopls-lsp,pyright-lsp,typescript-lsp" \
    sh "$ENTRY" /bin/echo "STARTUP-COMPLETED" 2>/dev/null)
check exact "$ran" "STARTUP-COMPLETED" "missing servers do not block container startup"

if [ "$fail" -ne 0 ]; then echo "FAILURES"; exit 1; fi
echo "all lsp-readiness scenarios passed"
