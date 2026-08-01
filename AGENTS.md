# AGENTS.md

Orientation for LLM coding agents (Claude Code and similar) working in this
repository. This file is a committed project deliverable, kept current as
the codebase changes — not a snapshot of one development session.

`CONTRIBUTING.md` covers *process* (setup, PR checklist, commit format, how to
add an extension or a pinned dependency). This file covers *the code*: what
exists, where, and why.

## Start here

If you read three things before touching anything, read these:

1. **`internal/app/app.go`** — `Run` is the whole decision tree, numbered
   inline. Everything else hangs off it.
2. **`internal/harness/harness.go`** — the interface every agent harness
   implements. It defines what "supporting a harness" means.
3. **The [safety net](#the-safety-net-read-before-touching-internalapp) section
   below** — non-negotiable if your change goes anywhere near `internal/app`.

To see the thing actually run: `just build && ./build/vibrate --help`. A real
launch needs Docker and writes a `.vb` file into whatever workspace you point
it at, so use a throwaway directory.

## What this project is

`vibrator` is a single Go binary (`vibrate`, alias `vb`) that runs AI coding
agent harnesses (Claude Code, Codex, OpenCode, Kimi Code, Pi) inside an
isolated Docker container per project, driven by a declarative `.vb` TOML
file and a wizard that fills in whatever isn't already pinned.

The central idea: **the container is the unit of isolation, and the `.vb` file
is the unit of reproducibility.** Everything else serves those two.

## Core entities

- **`Harness`** (`internal/harness`, interface) — one implementation per
  built-in agent (`claudecode`, `codex`, `opencode`, `pi`, `kimicode`
  subpackages). Declares its ID, display name, Dockerfile install fragment,
  auth env vars, required base features, launch command, permission-bypass
  ("YOLO") args, and optional host mounts / login flow. Adding a harness
  means implementing this interface and registering it via
  `harness.Register` — reviewed Go code, not data.

- **`Pin`** (`internal/config`) — the parsed `.vb` file: harness, profile,
  feature deltas (`with`/`no`), extensions, mounts, shell, `no_yolo`, and
  more. Round-trips through TOML so a hand-edited `.vb` stays readable.

- **`Feature`** (`internal/feature`) — a named, dependency-ordered
  Dockerfile fragment (e.g. "Python 3.13", "Go toolchain"). `Registry` is
  the canonical ordered list; the resolver expands a profile's bundle plus
  a pin's `with`/`no` deltas into the final feature set.

- **`Profile`** (`internal/profile`) — a named bundle over features:
  `minimal`, `backend`, `frontend`, `full`.

- **`Extension`** (`internal/extensions`, type `Entry`) — one Markdown file
  with YAML frontmatter per catalogue item, under `extensions/<harness>/`.
  Kind is one of `plugin` / `skill` / `mcp` / `subagent` / `tool`. "Add a
  plugin" is meant to be a docs change, not a Go change.

## `internal/` package map

Kept in sync with `docs/reference/architecture.md`'s module map — update both
if you touch either.

| Package | Responsibility |
|---------|----------------|
| `cmd/vibrate` | Thin `main` — wires the Cobra root command. |
| `internal/cli` | Every subcommand in its own file (run, build, wizard, extensions, …). |
| `internal/app` | The orchestrator. `Run`'s full decision tree — see below. Topmost package; imports everything below. |
| `internal/launchtarget` | The `Target` type selecting what `vibrate` exec's inside the container: the harness's own CLI, or a plain shell. |
| `internal/volumeset` | Assembles the complete docker bind-mount set for a container launch (workspace, harness host mounts, optional auto-detected mounts, GPG agent socket, docker socket, user `--mount` entries). |
| `internal/containerenv` | Assembles the complete environment-variable set for `docker run` / `docker exec` (harness auth, LLM vars, extension auth, `[identity]` override, YOLO override). |
| `internal/containerctl` | Container-lifecycle mechanics: build the image, exec into a running container, wait for entrypoint readiness, resolve the launch argv. |
| `internal/harnesslogin` | Mechanics of a harness's `--login` flow: run the login command, scrape the OAuth URL, write auth state back to the host. |
| `internal/containeruser` | Resolves the container's Linux username and the host UID/GID at creation time. |
| `internal/wizard` | The `charmbracelet/huh` form chain with adaptive gating. |
| `internal/config` | The `.vb` TOML loader/writer and the `Pin` struct. |
| `internal/harness` | The `Harness` interface + one implementation per built-in agent. |
| `internal/feature` | Base features and the topological dependency resolver. |
| `internal/profile` | The minimal/backend/frontend/full bundles over features. |
| `internal/extensions` | Markdown + YAML-frontmatter loader for the per-harness catalogue. |
| `internal/dockerfile` | The deterministic five-stage Dockerfile generator + build context. |
| `internal/docker` | A `Client` interface over the `docker` CLI (production + mock). |
| `internal/runtime` | Docker socket auto-detection across runtimes. |
| `internal/workspace` | Variant fingerprint, image/container/hostname naming. |
| `internal/hostprobe` | Scans the host for installed harness plugins. |
| `internal/localprovider` | Ollama / LM Studio lifecycle. |
| `internal/pinned` | The single source of truth for every external download vibrator bakes into an image: exact version + hardcoded SHA-256 checksum per architecture. See "Gotchas" below. |
| `internal/mount` | Parses, validates, and fingerprints `--mount` / `.vb mounts` entries. Pure — no `internal/docker` import. |
| `internal/lockfile` | `flock(2)`-based advisory lock serializing the mutating setup phase per workspace. |
| `internal/hooktools` | Detects when a Claude Code hook shells out to a tool the resolved image won't provide. |

The catalogue (`extensions/`) and runtime scripts/shells (`templates/`) are
`embed.FS` trees compiled into the binary.

**Naming trap:** `internal/mount` and `internal/volumeset` are different
concerns. `mount` parses the user's `--mount` flags; `volumeset` assembles the
*complete* bind-mount set from six sources, of which user mounts are one.

## The `app.Run` pipeline

`internal/app.Run` (in `app.go`) is the full decision tree, numbered inline in
the source as steps 1–10, plus two lettered steps whose *ordering* is
load-bearing and explained in comments at the call site:

1. Resolve the workspace root + load an existing `.vb` pin, if any.
2. Apply CLI flag overrides on top of the pin (a workspace lock is acquired
   around the mutating setup phase before this).
3. Run the wizard for anything still unset (skipped by `--no-wizard`).
4. Validate the resolved pin.
5. Persist the pin (`.vb` + `.gitignore` update) if anything changed.
   - **5b.** Hook-tool readiness — warn when a host Claude hook needs a tool
     this image won't bake. Runs *before* spec resolution so an accepted
     "install it" answer feeds feature resolution.
6. Resolve the Dockerfile spec + workspace spec.
7. Compute the image tag + container name (SHA-256 fingerprint of the spec).
8. Print the launch plan (what's about to happen) to the user.
   - **8b.** Construct the docker client and preflight the daemon. Deliberately
     before any step that can touch docker, so a suspended Docker VM fails
     here with one clean error rather than hanging inside a later untimed
     call.
9. Ensure any configured local LLM provider (Ollama/LM Studio) is running.
10. `resolveAndLaunch`: container exists → reuse; image exists → run;
    neither → build then run (or exec into a live container).

Terminal operations (build / run / exec / login) go through indirection seams
— `buildImageFn`, `runContainerFn`, `execIntoContainerFn`, `waitForEntrypointFn`,
`runLoginStepFn`, `promptStaleRebuildFn` in `app.go` — so this decision logic is
unit-testable against a mock `docker.Client` with no real daemon. Each seam
points at a thin adapter in `launch.go` that translates the 22-field `Options`
struct into the extracted packages' narrow signatures. **`Options` deliberately
does not cross a package boundary**; if you find yourself passing it into
`internal/volumeset` or friends, that's the wrong direction.

## The safety net: read before touching `internal/app`

`internal/app/characterize_test.go` is a **behaviour lock**. It drives
`runContainer` across 11 pin/option scenarios and snapshots the fully-assembled
`docker.RunSpec` — volumes, env, labels, cmd, hostname, group-adds — into
golden files under `internal/app/testdata/characterize/`.

```bash
go test -count=1 ./internal/app/ -run TestCharacterizeRunSpec
```

**If that fails after your change, you changed observable behaviour.** That is
the entire point. The six packages listed above were extracted from
`internal/app` as a verified pure refactor precisely because this test made
"nothing behaves differently" checkable rather than merely claimed.

**Never run it with `-update-characterize` to make a failure go away.** That
flag exists to regenerate the goldens when a behaviour change is *intended*.
Using it to silence a surprise destroys the only evidence that the next
refactor is safe. If you believe a golden change is genuinely correct, say so
explicitly in your PR and explain why.

Three things it deliberately does **not** cover, so don't assume it does:

- **Order.** The renderer *sorts* `Volumes` and `Env` before comparing, so a
  reordering passes. But Docker applies mounts in order, and the YOLO env var
  must be last to override the image's baked default. Those invariants are
  pinned separately by `volumeset.TestBuild_VolumeOrder` and
  `containerenv.TestBuild_OrderMatchesRunContainer` /
  `TestBuild_NoYoloStillLast`. Keep them passing.
- **`ExecSpec`.** Only the `docker run` path is golden-locked; the `docker exec`
  re-entry path is covered by ordinary tests in `internal/containerctl`.
- **New `RunSpec` fields.** A reflection-based guard in the same file fails if
  `docker.RunSpec` gains a field the renderer doesn't serialize, so the goldens
  can't silently stop covering something.

The test runs against a **fixture `$HOME`** (`t.Setenv`), seeded with the files
each harness's `HostMounts` probes for. If you add a `HostMount` to a harness,
add the matching fixture entry or that mount silently vanishes from every
golden. Credential env vars are scrubbed per-subtest for the same reason a
real key must never reach a golden.

## Testing

`go test ./...` is the **whole** automated suite. There is no integration-test
tier and no build matrix — both were deliberately removed. End-to-end
behaviour is verified by running the real tool. Don't add a `//go:build
integration` tag expecting a runner to pick it up; there isn't one.

The one exception is `test-scenarios/*.sh` — POSIX shell gates for the parts of
`templates/scripts/` that Go can't reach: the per-harness config materializers
(`*-materialize-test.sh`), the entrypoint's hook guard (`hook-guard-test.sh`),
and its language-server readiness check (`lsp-readiness-test.sh`). They need
only `jq`, no Docker, and run in seconds.

Both entrypoint gates assert **both** directions, and in both cases the
negative half is the one that matters:

- `hook-guard-test.sh` — the guard must never remove a hook whose command it
  merely failed to parse, so a command carrying an unexpandable variable is a
  test case, not an oversight.
- `lsp-readiness-test.sh` — the thing being guarded is a *silent* failure (a
  missing language server makes Claude Code fall back to text search without
  saying so), which means a check that quietly stopped firing would be worse
  than no check. Hence a case asserting it stays quiet when servers ARE
  present, not only that it shouts when they aren't.

**Where the `internal/app` tests live** (the split is by responsibility, not
obvious from names alone):

| File | Covers |
|---|---|
| `characterize_test.go` | The behaviour lock described above |
| `resolve_launch_test.go` | `resolveAndLaunch`'s decision tree, via the `…Fn` seams |
| `app_test.go` | `Run`-level wiring and the small helpers in `app.go` |
| `pinflow_test.go` / `specs_test.go` / `plan_test.go` / `login_test.go` | Their same-named source files |
| `launch_test.go` | `runContainer` composition and the `Options` adapters |
| `lock_test.go` / `update_test.go` | Workspace locking, `vibrate update` |

`resolve_launch_test.go` depends on the `…Fn` seams. If a refactor makes you
want to edit it, first check whether an adapter wrapper would keep it untouched
instead — it survived a nine-task decomposition without a single edit, and
that's a useful signal.

## Build, test, and other entrypoints

Everything goes through `just` (see `CONTRIBUTING.md` for the full list):

```bash
just               # list every recipe
just build         # build ./build/vibrate (native platform)
just test          # unit tests with the race detector
just lint-install  # install the pinned golangci-lint (needed before lint/ci)
just ci            # fmt-check, tidy-check, lint, cover, build — what CI runs
just cover         # tests + coverage-floor gate
just pinned-check  # read-only report on pinned deps with a newer upstream release
```

`just ci` runs `cover`, not `test` — `cover` includes the race-detector run
plus the coverage floor, so a separate `test` in the chain would be redundant.

`golangci-lint` is pinned (`golangci_version` in `justfile`) and installed into
`$GOPATH/bin`, which is **not** on `PATH` by default in a fresh shell —
`export PATH="$(go env GOPATH)/bin:$PATH"` before `just lint` / `just ci`.

## Gotchas and constraints

- **800-line file ceiling.** Files should stay well under 800 lines; prefer
  many small, cohesive files over few large ones.
  `internal/dockerfile/dockerfile.go` (911 lines) currently exceeds it — a
  pre-existing condition and a reasonable candidate for its own decomposition
  cycle, following the model described below.

- **`.claude/` and `.superpowers/` are gitignored working directories, not
  project deliverables.** `.claude/` is covered by the root `.gitignore`.
  `.superpowers/sdd/` (the task-planning workspace) carries its own nested
  `.gitignore` (`*`) so everything under it stays untracked. Neither should
  ever be committed — specs, plans, task briefs, and progress notes are
  working artifacts, not shipped documentation.

- **`internal/pinned/deps.go` is the ONLY place a version or a checksum for
  a Go-templated download may live.** Every checksum-verified download in
  Stages 2-3 of the generated Dockerfile (ripgrep, just, uv, claude-code,
  the audit-toolkit binaries, and the npm-installed harnesses) is looked up
  from the `deps` table at Dockerfile-generation time (`pinned.ByName`,
  called from `internal/dockerfile`, `internal/feature`, and the harness
  packages). Nothing computes or re-fetches a checksum at build time, and
  no other Go file should hardcode a version string or a SHA-256 for one
  of these tools. See `CONTRIBUTING.md` for the exact procedure to add or
  bump an entry — the checksum must come from upstream's own published
  checksum file, never a locally-computed hash.

  Extensions (Stage 4, `extensions/<harness>/*.md`) are NOT covered by this
  table — they're plain shell, not Go, so a version/checksum for something
  an extension downloads lives inline in that extension's own `install:`
  snippet instead. `TestExtensionDownloadsAreVerified`
  (`internal/dockerfile/dockerfile_test.go`) is what enforces that every
  shipped extension's download is actually verified, since this table
  can't.

  Not every `Kind` carries a checksum, and that is deliberate: `KindNPM`,
  `KindPyPI`, and `KindGo` delegate integrity to the registry or, for
  `KindGo`, to `sum.golang.org`, which `go install` checks before building.
  Adding a hash there would duplicate a stronger guarantee. Only
  `KindArchive`/`KindBinary` — raw files fetched with `curl` — require one,
  and `TestAllFetchedDepsHaveBothArchChecksums` enforces exactly that split.

  One entry is pinned *behind* its upstream latest on purpose: `typescript`
  is held on the 5.x line because `typescript-language-server` drives the
  classic `tsserver`, so `just pinned-check` reports it as stale forever.
  That is expected — read the comment on the entry before "fixing" it.

- **Determinism matters in `internal/dockerfile`.** Same `Spec` in must
  produce byte-identical Dockerfile bytes out — golden-file tests and
  image-tag fingerprints both depend on it. Any change there needs to stay
  order-stable (extensions and feature IDs are explicitly sorted before
  being written).

- **The container is the only boundary.** Inside it, the agent runs with
  passwordless root and permission prompts bypassed by default, and the
  workspace is bind-mounted read-write at its real host path. `--no-yolo`
  restores prompts; `--dind` mounts the host docker socket and effectively
  removes the boundary. This is the design, not an oversight — see
  `SECURITY.md` before changing anything in that area.

- **Five harnesses are registered**, not four: `claude-code`, `codex`,
  `opencode`, `pi`, `kimi-code`. Claude Code is the primary, fully-exercised
  one; the other four are usable but explicitly experimental — see the
  README's caveat before assuming parity across harnesses. Catalogue depth
  varies a lot (`kimi-code` ships 3 extensions; the others 27–40), and tests
  that iterate `harness.All()` exist specifically so a new harness can't skip
  an invariant — that gap is exactly how `kimi-code` once shipped with no
  catalogue floor at all.

- **The orchestrator was decomposed out of two oversized files.** What used
  to be a 1062-line `internal/app/app.go` and a 1468-line
  `internal/app/launch.go` are now `app.go` (615 lines) and `launch.go` (191
  lines) — the rest moved into `internal/launchtarget`, `internal/volumeset`,
  `internal/containerenv`, `internal/containerctl`, `internal/harnesslogin`,
  and `internal/containeruser` (see the package map above), plus
  `internal/app/login.go`, `pinflow.go`, `plan.go`, `specs.go`, and
  `readiness.go` for what stayed in `app` itself. This was deliberately its
  own reviewed piece of work — a pure refactor, verified byte-for-byte by the
  characterization goldens — rather than folded into an unrelated fix. That's
  the model for any future decomposition: lock the behaviour first, then move
  code, and never do both in the same commit.
