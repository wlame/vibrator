# test-scenarios — container-startup shell gates

Shell gates for the startup logic in `templates/scripts/`, none of which is
reachable from Go.

Two groups:

- **Per-harness config materializers.** Each runs inside the container at
  startup and reconciles the user's host config (bind-mounted as a `.host`
  sidecar) with the extension artifacts vibrator baked into the image. Getting
  that merge wrong silently loses either the user's own settings or vibrator's
  wiring.
- **The entrypoint hook guard** (`hook-guard-test.sh`), covering
  `entrypoint.sh` section 12 — which disables Claude hooks that cannot run in
  this container. Getting *that* wrong is bidirectionally bad: too lax and the
  agent's transcript fills with per-event failures, too eager and a hook the
  user wanted disappears without warning.
- **The language-server readiness check** (`lsp-readiness-test.sh`), covering
  `entrypoint.sh` section 13. It guards a *silent* failure — a missing LSP
  server makes Claude Code fall back to text search without saying so — so a
  check that itself failed quietly would be worse than none.

## Running them

```sh
sh test-scenarios/codex-materialize-test.sh
sh test-scenarios/opencode-materialize-test.sh
sh test-scenarios/pi-materialize-test.sh
sh test-scenarios/kimicode-materialize-test.sh
sh test-scenarios/hook-guard-test.sh
sh test-scenarios/lsp-readiness-test.sh
```

Requires `jq`. **No Docker, no image build** — each runs in seconds against a
temp directory. Every check prints `ok:` or `FAIL:`, and a script exits
non-zero if any of its checks failed.

## What they assert

**Materializers** — one gate per harness that has one, each covering the same
three behaviours:

- **Host wins on conflict** — a setting the user defined in their own config
  survives the merge intact.
- **Baked artifacts are restored** — the MCP servers, agents, and skills
  vibrator put in the image reappear even when the host config knows nothing
  about them.
- **A malformed host file never blocks startup** — the materializers
  deliberately run without `set -e` so a broken host config degrades to a
  warning rather than a container that won't boot.

**Hook guard** — both directions of the decision, since only asserting the
"drop it" half would let an over-eager guard through:

- **Dropped**: a dangling script path, an unknown program, and an interpreter
  named inside a wrapper (`sh -c "…"`) that the first-token check can't see.
- **Kept**: an existing script path, a `$HOME`-relative path that resolves,
  and — most importantly — any command carrying a variable the guard cannot
  expand. That last one is the bias rule: an unresolvable token must never be
  read as a broken one.

It drives the real `entrypoint.sh` against a throwaway `$HOME` with no
`settings.host.json`, so section 5's host merge stays out of the way and the
document under test reaches section 7c exactly as written.

## Conventions

POSIX `sh`, `set -u` **only** — never `set -e`. A failed check must record and
continue, so one run reports every failure rather than stopping at the first.

Each gate resolves `SCRIPT_DIR` two levels up, points `MAT` at its materializer
under `templates/scripts/`, and accumulates into `fail`, which becomes the exit
code.

## Adding a gate

A new harness with a materializer needs one here. Copy the closest existing
gate, then read that harness's materializer to learn which environment
variables it reads and which tree it writes — don't assume they match a
sibling's.

## Scope

These are the only shell-level tests in the repo. There is no integration-test
tier and no build matrix: `go test ./...` is the automated suite, and
end-to-end behaviour is verified by running the real tool.
