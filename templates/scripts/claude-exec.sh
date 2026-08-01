#!/bin/sh
# Vibrator exec wrapper — invoked instead of bare /bin/<shell> on every
# `docker run` CMD and every `docker exec` re-entry. Its job is the wiring
# that must refresh on each session start (not just once at container
# creation), then exec the user's command.
#
# `docker exec` does NOT run the entrypoint, so anything that has to hold on
# a re-entry belongs here rather than in entrypoint.sh.
#
# POSIX sh — runs as the unprivileged user and inherits the container's env
# (incl. PATH, HOME). No `set -e`: nothing in here is important enough to
# stop the user's shell from starting.

# Verbose-only log helper — see entrypoint.sh for the `return 0`
# rationale (set -e isn't on here, but match the convention).
_vb_log() {
    [ -n "$VIBRATOR_VERBOSE" ] && printf '[vibrator] %s\n' "$*" >&2
    return 0
}

CLAUDE_JSON="$HOME/.claude.json"

# Auto-accept the workspace trust dialog.
# Claude Code checks projects[<path>].hasTrustDialogAccepted in
# ~/.claude.json before showing the "do you trust this folder?" prompt.
# The workspace is the whole point of this container — trust is implicit.
# The entrypoint guarantees ~/.claude.json exists before we run.
if [ -n "$WORKSPACE_PATH" ] && [ -f "$CLAUDE_JSON" ] && command -v jq >/dev/null 2>&1; then
    jq --arg ws "$WORKSPACE_PATH" \
        '.projects[$ws].hasTrustDialogAccepted = true' \
        "$CLAUDE_JSON" > "$CLAUDE_JSON.tmp" 2>/dev/null \
        && mv -f "$CLAUDE_JSON.tmp" "$CLAUDE_JSON" 2>/dev/null
    _vb_log "workspace trust accepted for $WORKSPACE_PATH"
fi

# cd to the workspace if it's set. This duplicates the entrypoint's
# cd step, but the wrapper runs on every `docker exec` too — and exec
# doesn't run the entrypoint. Without this, re-entries would land in
# the user's HOME on host-restart cycles.
if [ -n "$WORKSPACE_PATH" ] && [ -d "$WORKSPACE_PATH" ]; then
    cd "$WORKSPACE_PATH" || _vb_log "WORKSPACE_PATH=$WORKSPACE_PATH cd failed"
fi

# Exec the user's command. With no args, default to /bin/sh so the
# wrapper is safe to use as a CMD even when no explicit command was
# wired up. In practice the call sites always pass a shell ($SHELL or
# /bin/zsh etc.).
if [ $# -gt 0 ]; then
    exec "$@"
else
    exec /bin/sh
fi
