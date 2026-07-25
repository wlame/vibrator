# test-scenarios — materializer verification gates

Shell gates for the per-harness config **materializers** in
`templates/scripts/`. Each materializer runs inside the container at startup
and reconciles the user's host config (bind-mounted as a `.host` sidecar) with
the extension artifacts vibrator baked into the image. Getting that merge wrong
silently loses either the user's own settings or vibrator's wiring, and none of
it is reachable from Go — hence these.

## Running them

```sh
sh test-scenarios/codex-materialize-test.sh
sh test-scenarios/opencode-materialize-test.sh
sh test-scenarios/pi-materialize-test.sh
sh test-scenarios/kimicode-materialize-test.sh
```

Requires `jq`. **No Docker, no image build** — each runs in seconds against a
temp directory. Every check prints `ok:` or `FAIL:`, and a script exits
non-zero if any of its checks failed.

## What they assert

One gate per harness that has a materializer, each covering the same three
behaviours:

- **Host wins on conflict** — a setting the user defined in their own config
  survives the merge intact.
- **Baked artifacts are restored** — the MCP servers, agents, and skills
  vibrator put in the image reappear even when the host config knows nothing
  about them.
- **A malformed host file never blocks startup** — the materializers
  deliberately run without `set -e` so a broken host config degrades to a
  warning rather than a container that won't boot.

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
