# What happens on start

Once an image exists, `vibrate` brings the container up and wires it into your host. There
are three layers of runtime behavior, in order:

1. The **`docker run` invocation** — flags, mounts, and forwarded environment.
2. The **entrypoint** (`entrypoint.sh`) — runs **once** when the container is created.
3. The **`claude-exec` wrapper** — runs on **every** session entry (`docker run` *and*
   every `docker exec` re-entry), then your shell's rc and the welcome banner.

```mermaid
flowchart TD
    RUN[docker run -it ...] --> EP[ENTRYPOINT: entrypoint.sh<br/>once per container]
    EP --> CE[CMD: claude-exec<br/>every session]
    CE --> RC[shell rc + welcome banner]
    RC --> AGENT([harness CLI or shell])
    EXEC[docker exec -it ...<br/>re-entry] --> CE
```

!!! important "Entrypoint vs. exec"
    `docker exec` does **not** re-run the entrypoint. That's why per-session wiring
    (workspace `cd`, trust acceptance) lives in `claude-exec` instead — so re-entering
    an already-running container still gets it.

---

## 1. The `docker run` invocation

For a normal launch the orchestrator runs the container interactively (`-it`) so you drop
into a session and control returns when you exit. The key flags:

| Flag | Value | Why |
|------|-------|-----|
| `--name` | [computed container name](../reference/naming-and-labels.md) | enables later `docker exec` re-entry |
| `--hostname` | `vibrate-<workspace-basename>` | makes the shell prompt visibly "inside a box" |
| `--workdir` | the workspace path | land in the project, not `$HOME` |
| `--init` | (tini as PID 1) | reaps zombie processes, forwards `Ctrl-C` correctly |
| `--shm-size` | `2g` | Docker's default 64 MB crashes Chromium/Playwright |
| `--add-host` | `host.docker.internal:host-gateway` | container can reach host services |
| `--label` | `vibrator.*` | discoverable by [`vibrate variants`](../reference/commands/variants.md) |

The default command is the [harness](../guides/harnesses.md) CLI (or your shell for
[`vibrate shell`](../reference/commands/launch.md#vibrate-shell)), always prefixed with
`/usr/local/bin/claude-exec` so the per-session wiring runs first.

### Mounts

| # | Host source | Container target | Mode | Condition |
|---|-------------|------------------|------|-----------|
| — | **the workspace** | same absolute path | rw | always |
| D1 | `~/.claude.json` | `~/.claude.host.json` | ro | claude-code, file exists |
| D2 | `~/.claude/settings.json` | `~/.claude/settings.host.json` | ro | claude-code, file exists |
| D3 | `~/.claude/rules/` | `~/.claude/rules-host/` | ro | claude-code, dir exists |
| D4 | `~/.claude/hooks/` | `~/.claude/hooks/` | rw | claude-code, dir exists |
| D5a | `~/.claude/projects/<encoded-cwd>/` | same (scoped) | rw | claude-code |
| D5b | `~/.claude/{file-history,sessions,tasks,paste-cache}` | same | rw | claude-code |
| D6 | `~/.aws` | `~/.aws` | ro | dir exists |
| D8 | host Docker socket | `/var/run/docker.sock` | rw | `--dind` |
| D9 | gpg-agent extra-socket | `/gpg-agent-extra` | rw | gpg `extra-socket` configured |

The workspace mount at the **same absolute path** is the foundational design choice — it
makes paths in errors, stack traces, and `pwd` identical inside and out. The Claude state
mounts (D1–D5) give you session continuity and let the entrypoint seed the container's
`~/.claude/` from your host config. The `projects/` mount is scoped to *only this
workspace's* transcript subdirectory so other projects' histories don't leak in. See
[Authentication](../guides/authentication.md) and
[Docker-in-Docker](../guides/docker-in-docker.md) for D8/D9 details.

### Forwarded environment

`WORKSPACE_PATH` is always set. On top of it, env vars are layered (later wins on
collision):

1. **Harness auth env vars** — host values for e.g. `CLAUDE_CODE_OAUTH_TOKEN`,
   `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` (forwarded only when set on the host).
2. **LLM-derived vars** from [`[llm]`](../reference/vb-file.md#llm) (for provider-agnostic
   harnesses) — the harness maps your provider/model/key into the right shape.
3. **[Extension](../guides/extensions.md) `auth.env` vars** — host values declared by selected extensions.
4. **`[env]` overrides** from `.vb` — literal values, or `$NAME` indirection resolved
   against the host environment at run time.

See the [Environment variables reference](../reference/environment-variables.md) for the
complete list.

---

## 2. The entrypoint (`entrypoint.sh`)

Runs once, as PID 1, before exec'ing your command. It is POSIX `sh`, tolerates every
input being missing, and **never blocks startup** on a failure. Set `VIBRATOR_VERBOSE=1`
to see what each step did. In order:

1. **Create the workspace parent dir** — if the workspace's parent doesn't exist, `sudo
   mkdir -p` it so `git clone ..` / `cd ..` flows work.
2. **`cd` to the workspace** — belt-and-suspenders alongside `--workdir`.
3. **Merge host Claude config** — extract the OAuth/onboarding subset from
   `~/.claude.host.json` (read-only host mount) and deep-merge it into the container's
   writable `~/.claude.json`, so the agent doesn't re-prompt onboarding.
4. **Copy host rules** — copy every `*.md` from `~/.claude/rules-host/` into
   `~/.claude/rules/`. Done on *every* start, so editing a rule on the host takes effect
   next launch with no rebuild.
5. **Generate a user-identity rule** — write `~/.claude/rules/user-identity.md` telling the
   agent to use your real username in generated code instead of `your-name` placeholders.
6. **Merge `settings.json`** — the trickiest step. Snapshot any plugin hooks baked into the
   image, copy host `settings.host.json`, rewrite macOS-style `/Users/.../​.claude/` hook
   paths to the container's `$HOME/.claude/`, then merge the baked hooks back per-event so
   both host and plugin hooks fire.
7. **Ensure baseline files** — create empty `~/.claude.json` / `~/.claude/settings.json`
   if still missing.
8. **Re-permission plugin hooks** — `chmod +x` every `*.sh` under `~/.claude/plugins/`
   (bind mounts can strip the executable bit).
9. **Link the GPG agent socket** — if `/gpg-agent-extra` is mounted, symlink it where gpg
    expects, so `git commit -S` uses your host key without it ever leaving the host.
10. **Prune per-profile MCPs** — drop `mcpServers` entries whose feature isn't in
    `VIBRATOR_FEATURES_LIST`, so a lean profile doesn't spawn them.
11. **Re-enable baked plugins** — merge plugins installed at build time back into
    `settings.json`'s `enabledPlugins` (step 6's host copy would otherwise hide them).
12. **Disable unrunnable hooks** — strip any hook this container cannot execute: a
    command not on `PATH`, or a script path that doesn't exist here. Prints one line
    naming each. See [Unrunnable hooks](#unrunnable-hooks).
13. **Check language-server readiness** — for each `*-lsp` feature in
    `VIBRATOR_FEATURES_LIST`, confirm its binary resolves on the runtime `PATH`. Warns
    loudly for any that don't. See [Language-server readiness](#language-server-readiness).
14. **Drop the readiness sentinel** — `touch /tmp/.vibrator-entrypoint-done` (used by
    [`--login`](../guides/authentication.md#vibrate-login)), then `exec "$@"`.

---

## 3. The `claude-exec` wrapper

`claude-exec` runs on *every* session entry — it's the `CMD` prefix on `docker run` and the
exec command on every `docker exec`. It refreshes anything that can change between
sessions, then execs your real command. It uses no `set -e` — nothing it does is
important enough to stop your shell from starting. In order:

1. **Accept the workspace trust dialog** — set
   `projects[<workspace>].hasTrustDialogAccepted = true` in `~/.claude.json` (the
   workspace is the whole point of the container).
2. **`cd` to the workspace** — re-applied here because `docker exec` skips the entrypoint.
3. **`exec "$@"`** — replace the wrapper with the harness CLI (or your shell).

### Shell rc and the welcome banner

After `claude-exec` execs your shell, its rc file (`~/.bashrc` / `~/.zshrc` /
`config.fish`) runs:

- History sizing, a color-coded prompt showing `you@vibrate-<workspace>`, and convenience
  aliases — notably `claude` aliased to `claude --dangerously-skip-permissions` (the
  container *is* the sandbox; `claude-safe` is the escape hatch back to the normal
  permission flow).
- `GIT_SSH_COMMAND` set to skip host-key prompts on first clone (the sandbox is ephemeral).
- Sourcing `/opt/vibrator/welcome.sh`, which prints the banner: detected harness CLIs +
  versions, auth status, profile, tools, extensions, and the workspace path. Silence it
  with `VIBRATOR_NO_BANNER=1`.

---

## Unrunnable hooks

Claude Code hooks are shell commands in `~/.claude/settings.json`. A hook that cannot run
fails on **every** matching event, and each failure lands in the agent's transcript. There
are two distinct causes:

- **Missing tool** — the command needs something the image doesn't install, e.g. a
  `node`-based formatter hook under the `minimal` [profile](../reference/profiles.md):
  `node: not found`.
- **Dangling path** — the tool exists, but the *script* doesn't. A host hook can point
  anywhere on your disk: `python3 ~/.claude/hooks/fmt.py` becomes
  `can't open file '/home/you/.claude/hooks/fmt.py'` inside the container.

Two mechanisms already rescue the recoverable cases: the entrypoint rewrites
`/Users/<you>/.claude/` hook paths to the container's `$HOME/.claude/`, and the claude-code
harness bind-mounts your `~/.claude/hooks` directory read-only (D4 above). So a hook living
under `~/.claude/` generally keeps working. What's left is the genuinely unreachable.

Vibrator handles that on two independent levels:

**At launch (host).** Before building or running, `vibrate` scans your host
`~/.claude/settings.json` for hooks that need a tool not in the resolved
[feature set](../reference/features.md). On an interactive run it prompts per gap:

```
⚠  [hooks] 2 hook(s) call `node`, installed by `node` — not in this image
     e.g. node /Users/you/.claude/hooks/format.js
     The container will skip them. Install `node` and rebuild? [y/N]
```

- **y** → adds the feature to `.vb` `with`, so the next build bakes it and the hooks run.
- **N** → records the choice in [`.vb` `[hooks]`](../reference/vb-file.md#hooks) so you're
  not asked again for that tool.
- Non-interactive runs (CI, pipes) just print a one-line warning and continue.

**At runtime (container).** The [entrypoint](#2-the-entrypoint-entrypointsh) disables any
hook it cannot run — checking real `PATH` availability (`command -v`) *and* the existence
of each path-shaped argument — then prints one line naming what went:

```
[vibrator] hooks: disabled 2 hook(s) that cannot run here:
             - script not found: /home/you/dev/tools/lint.py
             - command not found: bun
```

This layer also covers hooks installed by plugins and extensions, and non-interactive runs.

The guard is deliberately biased toward **keeping** hooks: when a token can't be resolved —
an unexpanded variable like `$MY_PLUGIN_ROOT/hook.sh`, or a shell construct — the hook is
left alone. A false positive silently removes something you wanted; a false negative just
leaves the existing noise in place.

The two layers are independent: the launch prompt offers the *install* path; the entrypoint
guard is the always-on safety net that silences the noise either way.

## Language-server readiness

Claude Code has a native LSP tool — go-to-definition, find-references, hover, workspace
symbol search — but it only appears when the language server binary resolves **on `PATH`
inside the container**. A server installed on your host is invisible to a containerized
session.

The failure mode is what makes this worth a startup check: when a server is missing the
LSP tool simply never appears, and the agent falls back to text search **without saying
so**. Nothing errors and nothing warns, so a broken image looks exactly like a working one
until somebody notices months later that navigation has been `grep` all along.

So the entrypoint checks, and is loud when it fails:

```
[vibrator] WARNING: language server(s) built into this image are NOT on PATH:
             - gopls (from feature gopls-lsp)
           Claude Code will not show its LSP tool, and the agent will fall
           back to text search WITHOUT reporting it. This is an image defect.
           Rebuild with: vibrate --rebuild
```

It is driven by `VIBRATOR_FEATURES_LIST`, so it only checks servers the image actually
claims to ship — a `frontend` image is not expected to provide `gopls`. Nothing is printed
on success unless `VIBRATOR_VERBOSE=1`, which reports each resolved path.

!!! note "Why this runs at startup and not at build time"
    Each build stage runs with a different `PATH` than the final runtime `ENV PATH` (see the
    *install-destination ENVs at the privilege boundary* invariant in the generated
    Dockerfile). A build-time `command -v` therefore proves nothing about what the agent
    will resolve at runtime — an install landing in a directory that later drops off `PATH`
    would pass every build check and still be invisible. This check runs as the real
    container user with the real runtime `PATH`, which is the only thing that answers the
    actual question.

A missing server is a **warning, not a failure** — the container still starts. A cosmetic
image defect must not become an outage.

## The `--login` variant

[`vibrate --login`](../guides/authentication.md#vibrate-login) changes the run flow: the
container starts **detached** with `sleep infinity` so the entrypoint can finish its full
setup, `vibrate` polls for the readiness sentinel, then it execs `claude auth login`,
intercepts the OAuth URL and opens it in your host browser, writes the resulting auth back
to your host `~/.claude.json`, and finally execs the harness. Every other path
(`running`, `exited`, plain `run`) gets the login step injected at the right moment.

## Related pages

- [What happens on build](build.md) — how the image being run was produced.
- [Authentication](../guides/authentication.md) — auth env vars, `--login`, GPG, AWS.
- [Environment variables](../reference/environment-variables.md) — every forwarded var.
