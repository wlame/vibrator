#!/bin/sh
# Vibrator entrypoint — runs once on `docker run`, before exec'ing the
# user's command (usually their shell). Performs the runtime wiring that
# makes the container feel like an extension of the host:
#
#   - cd to the workspace
#   - Merge host Claude config (~/.claude.json) — OAuth + onboarding state
#   - Copy host Claude rules into the container's rules dir
#   - Generate a "user-identity" rule so Claude uses the real username
#     in generated code (not "user" or "your-name" placeholders)
#   - Merge host Claude settings.json with macOS-path rewrite, preserving
#     any plugin hooks an extension baked into the image
#   - Disable hooks that can't run in this container (missing tool or
#     dangling script path), so they don't fail on every event
#
# The numbered section banners below are in execution order and match the
# step list in docs/lifecycle/startup.md — renumber both together.
#
# POSIX sh — no bash-isms (this script is executed via Docker ENTRYPOINT
# which uses /bin/sh, typically dash on debian-family bases). Tools
# assumed installed in the base image: jq, sed, cp, mkdir, mv.
#
# All steps tolerate missing inputs (host files not mounted, jq missing,
# malformed JSON) — entrypoint never blocks container startup.
# Set VIBRATOR_VERBOSE=1 to see what was applied.

set -e

log() {
    # The explicit `return 0` is REQUIRED. Without it, this function
    # returns the exit status of `[ -n "$VIBRATOR_VERBOSE" ] && printf`
    # — which is non-zero whenever VIBRATOR_VERBOSE is unset (the
    # common case). Combined with `set -e` at the top of the script,
    # that means the FIRST `log` call silently kills the entire
    # entrypoint with exit 1 and no output. Classic shell gotcha;
    # symptom is "container exits immediately with no logs".
    [ -n "$VIBRATOR_VERBOSE" ] && printf '[vibrator] %s\n' "$*" >&2
    return 0
}
log_err() {
    printf '[vibrator] %s\n' "$*" >&2
    return 0
}

# --- 1. workspace parent dir creation (C11) --------------------------------
# Docker creates intermediate parents automatically when materializing
# bind mounts, but only as root with mode 0755. That works for traversal
# but not for tools that want to *write* sibling paths (e.g. `git clone`
# into the workspace's parent dir, or `cd ..` then mkdir). If the parent
# is missing entirely (the workspace mount is the only thing under
# /Users/wlame/), pre-create it so those flows don't blow up.
if [ -n "$WORKSPACE_PATH" ]; then
    WORKSPACE_PARENT=$(dirname "$WORKSPACE_PATH")
    if [ ! -d "$WORKSPACE_PARENT" ]; then
        # sudo because the parent path is typically /Users/<user>/...
        # which the unprivileged container user can't mkdir directly.
        # `|| true` because failure here is non-fatal — the container
        # still works for in-workspace operations.
        sudo mkdir -p "$WORKSPACE_PARENT" 2>/dev/null || true
        log "workspace: created parent dir $WORKSPACE_PARENT"
    fi
fi

# --- 2. cd to workspace ----------------------------------------------------
# WORKSPACE_PATH is forwarded by `docker run -e`; we also set --workdir,
# so this is belt-and-suspenders for sub-invocations that reset PWD.
if [ -n "$WORKSPACE_PATH" ] && [ -d "$WORKSPACE_PATH" ]; then
    cd "$WORKSPACE_PATH" || log_err "WORKSPACE_PATH=$WORKSPACE_PATH cd failed"
fi

# --- 3. Host Claude config merge (~/.claude.json) --------------------------
# Read the OAuth/onboarding subset from the read-only host mount and
# merge it into the container's writable copy. Without this, claude
# inside the container thinks the user hasn't authenticated/onboarded
# and re-prompts for everything on first launch.
HOST_CLAUDE_JSON="$HOME/.claude.host.json"
CONTAINER_CLAUDE_JSON="$HOME/.claude.json"

if [ -f "$HOST_CLAUDE_JSON" ] && command -v jq >/dev/null 2>&1; then
    # The keys that carry auth + onboarding state — extracted with jq
    # rather than blanket-copied so we don't drag in host-specific paths
    # or settings the container shouldn't inherit. Null-valued keys are
    # filtered out so they don't overwrite container-set values.
    HOST_SUBSET=$(jq -c '{
        oauthAccount,
        hasSeenTasksHint,
        userID,
        hasCompletedOnboarding,
        lastOnboardingVersion,
        subscriptionNoticeCount,
        hasAvailableSubscription,
        s1mAccessCache,
        bypassPermissionsModeAccepted: true
    } | with_entries(select(.value != null))' "$HOST_CLAUDE_JSON" 2>/dev/null || echo "")

    if [ -n "$HOST_SUBSET" ] && [ "$HOST_SUBSET" != "null" ] && [ "$HOST_SUBSET" != "{}" ]; then
        if [ -f "$CONTAINER_CLAUDE_JSON" ]; then
            jq ". * $HOST_SUBSET" "$CONTAINER_CLAUDE_JSON" \
                > "$CONTAINER_CLAUDE_JSON.tmp" \
                && mv "$CONTAINER_CLAUDE_JSON.tmp" "$CONTAINER_CLAUDE_JSON"
        else
            echo "$HOST_SUBSET" | jq . > "$CONTAINER_CLAUDE_JSON"
        fi
        log "Claude config: merged auth/onboarding state from host"
    fi
fi

# --- 3b. Identity override ([identity] in .vb) -----------------------------
# When the user sets an alias, force it everywhere the agent might read a
# "contact" email so the real Anthropic-account email never reaches git
# commits or outbound HTTP headers:
#   - rewrite oauthAccount.emailAddress/displayName in ~/.claude.json (the
#     field the model reads and reuses), and
#   - pin git's global identity (commits already use the GIT_*_EMAIL env
#     vars vibrator forwards; this makes `git config user.email` agree).
if [ -n "$VIBRATOR_IDENTITY_EMAIL" ]; then
    if [ -f "$CONTAINER_CLAUDE_JSON" ] && command -v jq >/dev/null 2>&1; then
        jq --arg email "$VIBRATOR_IDENTITY_EMAIL" --arg name "$VIBRATOR_IDENTITY_NAME" '
            if .oauthAccount then
                .oauthAccount.emailAddress = $email
                | (if $name != "" then .oauthAccount.displayName = $name else . end)
            else . end
        ' "$CONTAINER_CLAUDE_JSON" > "$CONTAINER_CLAUDE_JSON.tmp" \
            && mv "$CONTAINER_CLAUDE_JSON.tmp" "$CONTAINER_CLAUDE_JSON"
        log "Identity: rewrote Claude account email/display name to the configured alias"
    fi
    if command -v git >/dev/null 2>&1; then
        git config --global user.email "$VIBRATOR_IDENTITY_EMAIL"
        [ -n "$VIBRATOR_IDENTITY_NAME" ] && git config --global user.name "$VIBRATOR_IDENTITY_NAME"
        log "Identity: pinned git global user.email/user.name to the configured alias"
    fi
fi

# --- 4. Host rules → container rules ---------------------------------------
# Host's ~/.claude/rules/ is mounted read-only at ~/.claude/rules-host;
# copy each *.md into the writable container rules dir. Done on every
# entrypoint run, so editing rules on the host takes effect on the next
# `vibrate` (no rebuild needed).
mkdir -p "$HOME/.claude/rules"

if [ -d "$HOME/.claude/rules-host" ]; then
    # 'cp *.md' fails noisily when the glob matches nothing; the
    # `2>/dev/null || true` guards both the missing-files case and any
    # individual copy failure (we don't want a permission glitch on one
    # rule to abort container startup).
    cp "$HOME/.claude/rules-host/"*.md "$HOME/.claude/rules/" 2>/dev/null || true
    RULES_COUNT=$(ls -1 "$HOME/.claude/rules-host/"*.md 2>/dev/null | wc -l | tr -d ' ')
    log "Claude rules: copied $RULES_COUNT from host"
fi

# --- 5. Auto user-identity rule --------------------------------------------
# Tell Claude to use the real host username in generated code instead
# of "user"/"your-name" placeholders. Regenerated on every entry so a
# manual edit (or upstream rule changes) get a fresh copy.
USERNAME=$(whoami 2>/dev/null || echo "")
if [ -n "$USERNAME" ]; then
    cat > "$HOME/.claude/rules/user-identity.md" <<RULE
# User Identity

The user's system username is: $USERNAME

Use "$USERNAME" whenever a username, login, author name, or owner is
needed in generated code — for example in package.json "author", Go
module paths, GitHub references, shebang comments, copyright headers,
git config examples, or placeholder values. Never use generic
placeholders like "user", "username", "your-name", or "your-username"
when this real username is available.
RULE
    log "Claude rules: generated user-identity rule for $USERNAME"
fi

# --- 6. Settings.json merge with macOS-path rewrite ------------------------
# This is the trickiest step. The image's settings.json may carry baked
# plugin hooks (an extension's `claude plugin install` can register
# several). A wholesale copy from the host would wipe those.
#
# Sequence:
#   a. Snapshot baked hooks into a variable BEFORE the copy
#   b. Copy host settings.json verbatim
#   c. Rewrite macOS-style absolute hook paths (/Users/.../.claude/) to
#      the container's $HOME/.claude/ — otherwise hooks point at host
#      paths that don't exist inside the container
#   d. Merge baked hooks back in per-event (so both host hooks AND
#      plugin hooks fire on the same event)
HOST_SETTINGS="$HOME/.claude/settings.host.json"
CONTAINER_SETTINGS="$HOME/.claude/settings.json"
mkdir -p "$HOME/.claude"

if [ -f "$HOST_SETTINGS" ] && command -v jq >/dev/null 2>&1; then
    BAKED_HOOKS="{}"
    if [ -f "$CONTAINER_SETTINGS" ]; then
        BAKED_HOOKS=$(jq -c '.hooks // {}' "$CONTAINER_SETTINGS" 2>/dev/null || echo "{}")
    fi

    cp "$HOST_SETTINGS" "$CONTAINER_SETTINGS"
    # `sed -i` here uses GNU semantics (no backup-suffix arg) — fine
    # because Ubuntu's coreutils ship GNU sed. If you test this script
    # on macOS host, BSD sed needs `sed -i ''` instead and will fail
    # silently here (the `|| true` swallows it). End-to-end test in
    # the actual container, not on macOS.
    sed -i "s|/Users/[^/]*/.claude/|$HOME/.claude/|g" "$CONTAINER_SETTINGS" 2>/dev/null || true

    if [ "$BAKED_HOOKS" != "{}" ] && [ "$BAKED_HOOKS" != "null" ]; then
        # Concatenate per-event arrays: result[event] = baked[event] + host[event]
        # Both arrays preserved so both sets of handlers fire.
        jq --argjson baked "$BAKED_HOOKS" '
            .hooks = (
                (.hooks // {}) as $host |
                (($baked + $host) | keys) as $all_keys |
                reduce $all_keys[] as $k ({};
                    .[$k] = (($baked[$k] // []) + ($host[$k] // []))
                )
            )
        ' "$CONTAINER_SETTINGS" > "$CONTAINER_SETTINGS.tmp" \
            && mv "$CONTAINER_SETTINGS.tmp" "$CONTAINER_SETTINGS"
        log "Settings: merged host settings with baked plugin hooks"
    else
        log "Settings: copied from host (no baked hooks to preserve)"
    fi
fi

# --- 7. baseline files -----------------------------------------------------
# Make sure the bare minimum exists so claude doesn't bail on first run
# (an entirely empty home is a rare case but possible if no host mounts).
[ -f "$CONTAINER_CLAUDE_JSON" ] || echo '{"mcpServers":{}}' > "$CONTAINER_CLAUDE_JSON"
[ -f "$CONTAINER_SETTINGS" ] || echo '{}' > "$CONTAINER_SETTINGS"

# --- 8. Plugin hook re-permission (C9) -------------------------------------
# Host-installed plugins (mounted into ~/.claude/plugins or copied from
# host settings) often lose the +x bit when they travel through bind
# mounts — macOS APFS preserves it, but the way Docker projects the
# mount can strip it in some edge cases (network-mounted homes, certain
# bind-propagation modes). Hooks are SHELL SCRIPTS that claude invokes
# via fork+exec, so without +x they fail silently — the user sees
# "hooks didn't run" with no log line explaining why.
#
# Blanket chmod on every entry: cheap (find walks a few dirs) and
# self-healing.
if [ -d "$HOME/.claude/plugins" ]; then
    find "$HOME/.claude/plugins" -name "*.sh" -exec chmod +x {} \; 2>/dev/null || true
    log "Plugins: re-permissioned hook scripts under ~/.claude/plugins"
fi

# --- 9. GPG agent socket symlink (C5) --------------------------------------
# Vibrator's launch helper bind-mounts the host's gpg-agent extra-socket
# (when configured) to /gpg-agent-extra. gpg-inside-the-container looks
# for its socket at a different path — typically
# /run/user/<uid>/gnupg/S.gpg-agent or ~/.gnupg/S.gpg-agent depending
# on gpg version + distro defaults. Use `gpgconf --list-dirs
# agent-socket` to ask gpg itself where to put the symlink, then make
# it point at the mounted host socket.
#
# Effect: `git commit -S`, `gpg --sign`, etc. inside the container
# transparently use the HOST's private key without that key ever
# crossing the container boundary.
if [ -S "/gpg-agent-extra" ] && command -v gpgconf >/dev/null 2>&1; then
    EXPECTED_SOCKET=$(gpgconf --list-dirs agent-socket 2>/dev/null)
    if [ -n "$EXPECTED_SOCKET" ]; then
        # mkdir + chmod 700: gpg refuses to use a socket dir with
        # permissions wider than 700 (security paranoia is the whole
        # point of gpg). 2>/dev/null because the dir may already exist.
        mkdir -p "$(dirname "$EXPECTED_SOCKET")" 2>/dev/null || true
        chmod 700 "$(dirname "$EXPECTED_SOCKET")" 2>/dev/null || true
        ln -sf /gpg-agent-extra "$EXPECTED_SOCKET"
        log "GPG: agent socket linked at $EXPECTED_SOCKET"
    else
        # Fallback: gpgconf returned nothing useful (rare, but possible
        # on broken installs). Symlink to the default location.
        mkdir -p "$HOME/.gnupg" && chmod 700 "$HOME/.gnupg"
        ln -sf /gpg-agent-extra "$HOME/.gnupg/S.gpg-agent"
        log "GPG: agent socket linked at ~/.gnupg/S.gpg-agent (fallback)"
    fi
fi

# --- 10. Per-profile MCP pruning (C7) --------------------------------------
# The image bakes mcpServers entries for the FULL feature set (every
# MCP an extension might want). Host settings.json can carry yet more.
# When the active profile is a subset (e.g. "backend" without playwright),
# Claude would still spawn those MCPs at session-start — wasting startup
# time and surfacing tools the user didn't ask for.
#
# Read VIBRATOR_FEATURES_LIST (comma-separated, baked into the image at
# build time) and delete any mcpServers entry whose feature isn't in
# the list. The pair table maps a feature ID to the mcpServers key it
# registered as. Extend it when new MCP-bearing features land.
_vb_feature_on() {
    # VIBRATOR_FEATURES_LIST is comma-separated (the Go generator's
    # featureIDsCSV format). Surround both haystack and needle with
    # commas so substring matching can't false-match (e.g. "node" must
    # not match "nodemon").
    case ",${VIBRATOR_FEATURES_LIST:-}," in
        *",$1,"*) return 0 ;;
        *)        return 1 ;;
    esac
}

if command -v jq >/dev/null 2>&1 && [ -f "$CONTAINER_CLAUDE_JSON" ]; then
    for _pair in \
            "playwright|playwright"; do
        _feat="${_pair%|*}"
        _mcp_key="${_pair#*|}"
        _vb_feature_on "$_feat" && continue
        # Only rewrite the file if the key is actually present — avoids
        # a spurious file mutation (and the resulting mtime bump) when
        # there's nothing to prune.
        if jq -e --arg k "$_mcp_key" '.mcpServers[$k]' "$CONTAINER_CLAUDE_JSON" >/dev/null 2>&1; then
            jq --arg k "$_mcp_key" 'del(.mcpServers[$k])' "$CONTAINER_CLAUDE_JSON" \
                > "$CONTAINER_CLAUDE_JSON.tmp" \
                && mv "$CONTAINER_CLAUDE_JSON.tmp" "$CONTAINER_CLAUDE_JSON"
            log "MCP: pruned '$_mcp_key' (feature '$_feat' not in profile)"
        fi
    done
fi

# --- 11. Re-enable baked plugins (C10) -------------------------------------
# Claude tracks "which plugins are enabled" in settings.json
# `.enabledPlugins`. The host's settings.json has no knowledge of
# plugins baked into THIS image (installed by extensions in Stage 4)
# — so step 6's wholesale copy from host
# silently disables them.
#
# Re-read the image's installed_plugins.json (written by `claude plugin
# install` at build time) and merge each plugin name back into
# settings.json's enabledPlugins map. Existing entries from host
# settings.json are preserved (the `+` merge is host-side wins on
# duplicates, but baked plugins won't appear in host so it's additive).
INSTALLED_PLUGINS_JSON="$HOME/.claude/plugins/installed_plugins.json"
if [ -f "$INSTALLED_PLUGINS_JSON" ] && command -v jq >/dev/null 2>&1; then
    # `.plugins | keys` yields the plugin IDs as an array; map to
    # {id: true} objects and combine into one — that's the shape
    # .enabledPlugins expects. Null guard for malformed inputs.
    BAKED_PLUGINS=$(jq -r '.plugins // {} | keys | map({(.): true}) | add // {}' \
        "$INSTALLED_PLUGINS_JSON" 2>/dev/null || echo "{}")

    if [ -n "$BAKED_PLUGINS" ] && [ "$BAKED_PLUGINS" != "null" ] && [ "$BAKED_PLUGINS" != "{}" ]; then
        jq --argjson p "$BAKED_PLUGINS" \
            '.enabledPlugins = ((.enabledPlugins // {}) + $p)' \
            "$CONTAINER_SETTINGS" > "$CONTAINER_SETTINGS.tmp" \
            && mv "$CONTAINER_SETTINGS.tmp" "$CONTAINER_SETTINGS"
        log "Plugins: re-enabled baked plugins in settings.json"
    fi
fi

# --- 12. Disable hooks that cannot run in this container (C12) -------------
# A Claude hook that can't run fails on EVERY matching event, and the error
# lands in the agent's transcript each time. Two distinct causes:
#
#   1. Missing tool — `node ...` on an image without node: "node: not found".
#   2. Dangling path — `python3 ~/.claude/hooks/fmt.py` where python3 exists
#      but the script does not: "can't open file '...': No such file".
#
# Cause 2 is the common one, because a host hook can point anywhere on the
# host's disk. Two mechanisms already rescue the recoverable cases: step 5
# rewrites /Users/<u>/.claude/ paths to the container's $HOME/.claude/, and
# the claude-code harness bind-mounts the host's ~/.claude/hooks read-only
# (D4 in internal/harness/claudecode). What reaches this block is the
# genuinely unreachable — a script outside ~/.claude, or a tool this profile
# doesn't install. Neither can be fixed at runtime, so we drop the hook and
# report it once instead of letting it fail on every event.
#
# BIAS: keep the hook whenever a token can't be resolved (an unexpanded
# variable, a shell construct). A false positive silently removes something
# the user wanted; a false negative merely leaves today's noise in place.
#
# The host-side launch prompt (internal/app/hooks.go) offers to INSTALL a
# missing tool instead; this guard is the always-on safety net that also
# covers plugin-installed hooks and non-interactive (CI) runs. Keep the tool
# list in sync with internal/hooktools.toolFeature.
# _vb_hook_reason prints why $1 cannot run here, or nothing if it can.
#
# MUST stay a function: it uses `set --` to tokenize, and inside a function
# that rewrites the FUNCTION's positional parameters, not the script's. The
# script's "$@" is the user's command, consumed by the final `exec "$@"` —
# tokenizing at top level would silently replace it and the container would
# launch the hook's argv instead of the user's shell.
_vb_hook_reason() {
    _cmd="$1"
    _why=''

    # Tokenize on whitespace with globbing OFF, so a token like *.py is
    # never expanded against the current directory.
    set -f
    # shellcheck disable=SC2086
    set -- $_cmd
    set +f

    _first=1
    for _tok in "$@"; do
        case "$_tok" in
            -*) _first=0; continue ;;   # a flag: neither program nor path
        esac

        case "$_tok" in
            */*|'~'*)
                # Path-shaped. Resolve the two variables we can resolve.
                _p=$_tok
                case "$_p" in
                    '~/'*) _p="$HOME/${_p#'~/'}" ;;
                esac
                _p=$(printf '%s' "$_p" | sed \
                    -e "s|\${HOME}|$HOME|g" -e "s|\$HOME|$HOME|g" \
                    -e "s|\${CLAUDE_PROJECT_DIR}|${WORKSPACE_PATH:-}|g" \
                    -e "s|\$CLAUDE_PROJECT_DIR|${WORKSPACE_PATH:-}|g")
                case "$_p" in
                    # Still unresolved, or a shell construct we can't
                    # evaluate — leave the hook alone (see BIAS above).
                    *'$'*|*'*'*|*'('*|*'`'*) : ;;
                    *) [ -e "$_p" ] || _why="script not found: $_p" ;;
                esac
                ;;
            *)
                # A bare word. Only the FIRST is the program being run;
                # later bare words are its arguments, not tools.
                if [ "$_first" = 1 ]; then
                    command -v "$_tok" >/dev/null 2>&1 \
                        || _why="command not found: $_tok"
                fi
                ;;
        esac
        _first=0
        # An `if` rather than `[ … ] && break`: under `set -e` a bare
        # AND-list whose test fails is the exact footgun documented on
        # log() at the top of this file. Not worth re-litigating per shell.
        if [ -n "$_why" ]; then
            break
        fi
    done

    # Curated interpreter names ANYWHERE in the command. Catches wrappers
    # the first-token check can't see through, e.g. `sh -c "node x.js"`.
    if [ -z "$_why" ]; then
        for _t in $(printf '%s' "$_cmd" \
                | grep -oE '\b(node|npm|npx|bun|python3?|pip3?|uvx?|go|gh|psql|pg_dump|pg_restore|aider|ralphex|codex|playwright|gopls|basedpyright-langserver|typescript-language-server)\b' \
                | sort -u); do
            command -v "$_t" >/dev/null 2>&1 || { _why="command not found: $_t"; break; }
        done
    fi

    printf '%s' "$_why"
    return 0
}

if command -v jq >/dev/null 2>&1 && [ -f "$CONTAINER_SETTINGS" ]; then
    # Distinct hook commands, base64'd one per line, so a command containing
    # spaces or newlines survives the read loop intact.
    _vb_cmds=$(jq -r '[.hooks // {} | .[]? | .[]? | .hooks[]? | .command // empty]
                      | unique | .[] | @base64' \
        "$CONTAINER_SETTINGS" 2>/dev/null || true)

    _vb_bad='[]'      # JSON array of unrunnable command strings
    _vb_report=''     # human-readable "why" lines

    for _vb_b64 in $_vb_cmds; do
        _vb_cmd=$(printf '%s' "$_vb_b64" | base64 -d 2>/dev/null) || continue
        [ -n "$_vb_cmd" ] || continue

        _vb_why=$(_vb_hook_reason "$_vb_cmd")
        if [ -n "$_vb_why" ]; then
            _vb_bad=$(printf '%s' "$_vb_bad" | jq -c --arg c "$_vb_cmd" '. + [$c]')
            _vb_report="$_vb_report
             - $_vb_why"
        fi
    done

    if [ "$_vb_bad" != '[]' ]; then
        # Drop inner hooks whose exact command is in the bad set, then prune
        # now-empty groups and events. Leaves settings untouched if jq errors
        # (malformed input) — never block startup over a hook.
        if jq --argjson bad "$_vb_bad" '
            .hooks = (
                (.hooks // {})
                | with_entries(.value |= (
                      # Bind the command BEFORE piping into index(): inside
                      # `$bad | index(X)`, `.` is $bad, not the hook object.
                      map(.hooks = ((.hooks // [])
                          | map(select((.command // "") as $c
                                       | ($bad | index($c)) | not))))
                      | map(select((.hooks | length) > 0))
                  ))
                | with_entries(select((.value | length) > 0))
            )
        ' "$CONTAINER_SETTINGS" > "$CONTAINER_SETTINGS.tmp" 2>/dev/null; then
            mv "$CONTAINER_SETTINGS.tmp" "$CONTAINER_SETTINGS"
            printf '[vibrator] hooks: disabled %s hook(s) that cannot run here:%s\n' \
                "$(printf '%s' "$_vb_bad" | jq 'length')" "$_vb_report" >&2
        else
            rm -f "$CONTAINER_SETTINGS.tmp" 2>/dev/null || true
        fi
    fi
fi

# --- 13. Language-server readiness (LSP) -----------------------------------
# Claude Code has a native LSP tool, but it only appears when the language
# server binary is resolvable ON PATH INSIDE THIS CONTAINER. A server
# installed on the host is invisible here.
#
# The failure is SILENT and that is the whole problem: the LSP tool simply
# never appears, the agent falls back to grep without saying so, and nobody
# notices for months. So this check is deliberately loud on failure.
#
# Why here and not at build time: the image's build stages run with a
# different PATH than the final runtime ENV PATH (see the "INVARIANT —
# install-destination ENVs at the privilege boundary" block in the generated
# Dockerfile). A build-time `command -v` therefore proves nothing about what
# the agent will actually resolve. This runs as the real user, with the real
# runtime PATH — the only check that answers the real question.
#
# Data-driven off VIBRATOR_FEATURES_LIST: a feature that is not in the image
# is not expected to provide a binary, so only the servers this image claims
# to ship are checked. Keep the table in sync with internal/feature.Registry.
_vb_lsp_missing=''
for _pair in \
        "gopls-lsp|gopls" \
        "pyright-lsp|basedpyright-langserver" \
        "typescript-lsp|typescript-language-server"; do
    _feat="${_pair%|*}"
    _bin="${_pair#*|}"
    _vb_feature_on "$_feat" || continue
    if command -v "$_bin" >/dev/null 2>&1; then
        log "lsp: $_bin resolved ($(command -v "$_bin"))"
    else
        _vb_lsp_missing="$_vb_lsp_missing
             - $_bin (from feature $_feat)"
    fi
done

if [ -n "$_vb_lsp_missing" ]; then
    printf '[vibrator] WARNING: language server(s) built into this image are NOT on PATH:%s\n' \
        "$_vb_lsp_missing" >&2
    printf '           Claude Code will not show its LSP tool, and the agent will fall\n' >&2
    printf '           back to text search WITHOUT reporting it. This is an image defect.\n' >&2
    printf '           Rebuild with: vibrate --rebuild\n' >&2
fi

# --- 14. Codex config materialization ---------------------------------------
# Codex mounts the host config.toml to a .host sidecar; reconcile it with the
# vibrator-baked MCP servers here (see codex-materialize.sh). Gated on the
# harness + the script's presence (only codex images ship it), so this is a
# silent no-op on every other harness.
if [ "$VIBRATOR_HARNESS" = "codex" ] && [ -x /usr/local/bin/codex-materialize ]; then
    /usr/local/bin/codex-materialize
    log "codex: config materialized"
fi

# --- 15. OpenCode config materialization ------------------------------------
# OpenCode mounts the host ~/.config/opencode to a .host sidecar dir;
# reconcile it with the baked extension artifacts here (see
# opencode-materialize.sh). Gated on the harness + the script's presence
# (only opencode images ship it), so this is a silent no-op elsewhere.
if [ "$VIBRATOR_HARNESS" = "opencode" ] && [ -x /usr/local/bin/opencode-materialize ]; then
    /usr/local/bin/opencode-materialize
    log "opencode: config materialized"
fi

# --- 16. Pi config materialization ------------------------------------------
# Pi mounts the host ~/.pi to a .host sidecar tree (with rw carve-outs for
# agent/auth.json and agent/sessions); reconcile it with the baked extension
# artifacts here (see pi-materialize.sh). Gated on the harness + the
# script's presence (only pi images ship it), so this is a silent no-op
# elsewhere.
if [ "$VIBRATOR_HARNESS" = "pi" ] && [ -x /usr/local/bin/pi-materialize ]; then
    /usr/local/bin/pi-materialize
    log "pi: config materialized"
fi

# --- 17. Kimi Code config materialization -----------------------------------
# Kimi Code mounts the host ~/.kimi-code to a .host sidecar tree (with a rw
# carve-out for sessions/); reconcile it with the baked extension artifacts
# here (see kimicode-materialize.sh). Gated on the harness + the script's
# presence (only kimi-code images ship it), so this is a silent no-op
# elsewhere.
if [ "$VIBRATOR_HARNESS" = "kimi-code" ] && [ -x /usr/local/bin/kimicode-materialize ]; then
    /usr/local/bin/kimicode-materialize
    log "kimi-code: config materialized"
fi

# --- 18. readiness signal ---------------------------------------------------
# Drop a sentinel file so `vibrate --login` can poll-wait for the full
# entrypoint setup (config merge, rules copy, settings merge) to finish
# before injecting `claude auth login` via docker exec. Without this,
# there is a small race between the login exec and the config-merge step
# above. The file is created just before exec so only one process ever
# writes it, and exec replaces us anyway so it is effectively immutable.
touch /tmp/.vibrator-entrypoint-done 2>/dev/null || true

# --- exec the user's command -----------------------------------------------
# `exec "$@"` replaces the entrypoint shell with the user's process so
# the container's PID 1 is the user's shell, not us — required for
# proper signal handling (Ctrl-C reaches the shell, not a wrapper).
exec "$@"
