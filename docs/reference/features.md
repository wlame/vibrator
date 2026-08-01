# Features

Features are the build-time capability layers that compose into an image. Each carries its
own Dockerfile fragment (emitted in [Stage 2](../lifecycle/build.md#stage-2-features)) and
declares dependencies on other features. Enable/disable them with `--with` / `--no`, or via
a [profile](profiles.md). See [Profiles & features](../guides/profiles-and-features.md) for
resolution rules.

## Catalogue

Listed in registry order — which is also dependency order (dependencies before
dependents).

| ID | Name | Deps | ≈ Size | Installs |
|----|------|------|--------|----------|
| `python` | Python 3.13 | — | 100 MB | `uv` + a prebuilt CPython 3.13 (python-build-standalone); symlinked to `python3`. |
| `go` | Go toolchain | — | 200 MB | Go (v1.26.2 in the image; copied from the official `golang` image; multi-arch). |
| `node` | Node.js + Bun | — | 150 MB | Node 22 + Bun; npm/npx shims. Needed by most JS-based MCP servers. |
| `playwright` | Playwright + Chromium | `node` | 500 MB | Chromium system libs + Chromium browser + Playwright MCP. |
| `postgres-client` | Postgres client | — | 30 MB | `psql`, `pg_dump`, `pg_restore`. |
| `gh` | GitHub CLI | — | 20 MB | `gh` from the official apt repo. |
| `gopls-lsp` | gopls (Go LSP) | `go` | 70 MB | `gopls` via `go install`, into `/usr/local/bin`. |
| `pyright-lsp` | basedpyright (Python LSP) | `python` | 120 MB | `basedpyright` + `basedpyright-langserver`. Bundles its own Node, so no `node` feature needed. |
| `typescript-lsp` | typescript-language-server (TS/JS LSP) | `node` | 80 MB | `typescript-language-server` plus the `typescript` package whose `tsserver` it drives. |

!!! tip "Language servers are verified at container startup"
    Claude Code's native LSP tool only appears when the server binary is on `PATH` inside
    the container, and its absence is otherwise **silent** — the agent just falls back to
    text search. The entrypoint checks each `*-lsp` feature the image claims to ship and
    warns loudly if one doesn't resolve. See
    [Language-server readiness](../lifecycle/startup.md#language-server-readiness).
| `audit-toolkit` | Production audit toolkit | `python` | 400 MB | trivy, syft, grype, gitleaks, trufflehog, osv-scanner (binaries); semgrep, bandit, pip-audit, detect-secrets, checkov (via uv). |
| `codex-cli` | OpenAI Codex CLI | `node` | 30 MB | `@openai/codex` (used for cross-model code review). |
| `ralphex` | ralphex | — | 20 MB | Autonomous coding loop — runs plans task-by-task in fresh sessions. |
| `aider` | aider AI pair programming | `python` | 80 MB | `aider-chat` via `uv tool install`. Opt-in; in no default profile. |

## Tool packs

A **pack** is an ordinary feature that installs several related tools at once —
`audit-toolkit` has always worked this way. None belongs to a profile: they are opt-in,
offered as a single wizard step or selected with `--with=<pack>`, so no profile silently
grows.

| ID | Installs | ≈ Size |
|----|----------|--------|
| `net-debug` | mtr, tcpdump, lsof, strace, iperf3, netcat | 30 MB |
| `shell-quality` | shellcheck, shfmt, entr, direnv, hyperfine | 40 MB |
| `git-extras` | git-lfs, pre-commit, git-filter-repo, lazygit | 60 MB |
| `modern-cli` | sd, httpie, watchexec | 40 MB |
| `k8s` | kubectl, helm, k9s, stern, kustomize | 200 MB |

```bash
vibrate --with=k8s,net-debug
```

!!! tip "aider is opt-in"
    `aider` is in **no** profile. It only enters a build when you explicitly request it with
    `--with=aider`.

## Dependency behavior

- Selecting a feature **auto-enables** its transitive dependencies (e.g. `playwright` pulls
  in `node`; `audit-toolkit` pulls in `python`; `gopls-lsp` pulls in `go`).
- A feature also gets pulled in when a [harness](../guides/harnesses.md) requires it (Codex
  and Pi require `node`) or when a selected [extension](../guides/extensions.md) declares it
  in `deps.features`.
- If you `--no` a feature that something else still needs, it's **auto-re-enabled** — to
  truly drop it, also drop its dependent. See
  [the resolution subtlety](../guides/profiles-and-features.md#a-subtlety-deps-win-over-no).

!!! warning "`--no` can be silently overridden"
    Because dependencies win over `--no`, disabling a feature that a harness, extension, or
    another selected feature still requires has no effect — it stays in the image. Drop the
    dependent too if you really need it gone.

## Always-on base toolkit

Independent of features, every image includes a base layer:
`ca-certificates`, `curl`, `wget`, `git`, `gpg`, `openssh-client`, `sudo`, `vim`, `less`,
`tree`, `jq`, `sqlite3`, `dnsutils`, `unzip`, `xz-utils`, `build-essential`, `locales`,
`pv`, `parallel`, your chosen shell, **ripgrep** (`rg`), **fd**, **fzf**, **bat**, **eza**,
**delta** (git pager), **`yq`**, and the **`docker` client**
(`docker-ce-cli` plus a sudo wrapper at `/usr/local/bin/docker`). See
[Stage 1](../lifecycle/build.md#stage-1-base).

!!! warning "Two apt naming traps this image sidesteps"
    Ubuntu packages the git pager as **`git-delta`** — the `delta` package is an
    unrelated 2006-era tool. And apt's **`yq`** is a *Python* jq-wrapper stuck at 3.x
    with incompatible syntax, so vibrator installs mikefarah's Go `yq` v4 as a
    checksum-verified binary instead. Both are easy to get wrong when adding tools.

!!! note "docker is always present"
    The `docker` client binary ships in the base image of every variant and profile. It is
    not a feature, so there's no `--with`/`--no` toggle for it. The
    [`--dind`](../guides/docker-in-docker.md) flag is a run-time-only decision that
    bind-mounts the host's Docker socket so the client has a daemon to talk to.

## Related pages

- [Profiles](profiles.md) — which features each profile bundles.
- [Profiles & features](../guides/profiles-and-features.md) — using `--with`/`--no`.
- [What happens on build](../lifecycle/build.md#stage-2-features) — where fragments are
  emitted.
