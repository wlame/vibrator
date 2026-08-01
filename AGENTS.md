# AGENTS.md

Orientation for LLM coding agents (Claude Code and similar) working in this
repository. This file is a committed project deliverable, kept current as
the codebase changes — not a snapshot of one development session.

## What this project is

`vibrator` is a single Go binary (`vibrate`, alias `vb`) that runs AI coding
agent harnesses (Claude Code, Codex, OpenCode, Kimi Code, Pi) inside an
isolated Docker container per project, driven by a declarative `.vb` TOML
file and a wizard that fills in whatever isn't already pinned.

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

- **`Integration`** (`internal/integration`) — a host-side service
  descriptor (Serena, claude-mem, …) with runtimes (process / docker /
  compose), a probe, and `LaunchCheck`s that the pipeline runs before
  attaching, so a half-configured integration degrades to a warning instead
  of blocking the launch.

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
| `internal/integration` | Integration registry + runtimes (process / docker / compose) + Serena/claude-mem. |
| `internal/hostprobe` | Scans the host for installed harness plugins. |
| `internal/prereq` | Host-side prereq verifiers/bootstrappers (HTTP/command/file probes; claude-mem). |
| `internal/localprovider` | Ollama / LM Studio lifecycle. |
| `internal/pinned` | The single source of truth for every external download vibrator bakes into an image: exact version + hardcoded SHA-256 checksum per architecture. See "Gotchas" below. |
| `internal/mount` | Parses, validates, and fingerprints `--mount` / `.vb mounts` entries. Pure — no `internal/docker` import. |
| `internal/lockfile` | `flock(2)`-based advisory lock serializing the mutating setup phase per workspace. |
| `internal/hooktools` | Detects when a Claude Code hook shells out to a tool the resolved image won't provide. |

The catalogue (`extensions/`) and runtime scripts/shells (`templates/`) are
`embed.FS` trees compiled into the binary.

## The `app.Run` pipeline

`internal/app.Run` (in `app.go`) is the full decision tree, numbered inline
in the source as steps 1–11:

1. Resolve the workspace root + load an existing `.vb` pin, if any.
2. Apply CLI flag overrides on top of the pin (a workspace lock is acquired
   around the mutating setup phase before this).
3. Run the wizard for anything still unset (skipped by `--no-wizard`).
4. Validate the resolved pin.
5. Persist the pin (`.vb` + `.gitignore` update) if anything changed.
6. Resolve the Dockerfile spec + workspace spec.
7. Compute the image tag + container name (SHA-256 fingerprint of the spec).
8. Print the launch plan (what's about to happen) to the user.
9. Run integration readiness checks — warns and offers inline bootstrap for
   fixable gaps; never aborts the launch.
10. Ensure any configured local LLM provider (Ollama/LM Studio) is running.
11. `resolveAndLaunch`: container exists → reuse; image exists → run;
    neither → build then run (or exec into a live container).

Terminal operations (build / run / exec / login) are indirection seams
(`buildImageFn`, `runContainerFn`, etc. in `app.go`) so this decision logic
is unit-testable against a mock `docker.Client` with no real daemon.

## Build, test, and other entrypoints

Everything goes through `just` (see `CONTRIBUTING.md` for the full list):

```bash
just              # list every recipe
just build        # build ./build/vibrate (native platform)
just test         # unit tests with the race detector
just lint-install  # install the pinned golangci-lint (needed before `just lint`/`just ci`)
just ci            # fmt-check, tidy-check, lint, cover, build — what CI runs
just cover          # tests + coverage-floor gate
just pinned-check   # read-only report on pinned deps with a newer upstream release
```

`golangci-lint` is pinned (`golangci_version` in `justfile`) and installed
into `$GOPATH/bin`, which is **not** on `PATH` by default in a fresh shell —
`export PATH="$(go env GOPATH)/bin:$PATH"` before `just lint`/`just ci` if
`lint-install` was just run in the same session.

## Gotchas and constraints

- **800-line file ceiling.** Files should stay well under 800 lines; prefer
  many small, cohesive files over few large ones. `internal/dockerfile/dockerfile.go`
  (911 lines) currently exceeds it — a pre-existing condition unrelated to
  the app-orchestrator decomposition below.

- **`.claude/` and `.superpowers/` are gitignored working directories, not
  project deliverables.** `.claude/` is covered by the root `.gitignore`.
  `.superpowers/sdd/` (this project's task-planning workspace) carries its
  own nested `.gitignore` (`*`) so everything under it stays untracked.
  Neither should ever be committed — specs, plans, task briefs, and
  progress notes are working artifacts, not shipped documentation.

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
  snippet instead (see `CONTRIBUTING.md`'s "Adding a pinned dependency"
  section). `TestExtensionDownloadsAreVerified`
  (`internal/dockerfile/dockerfile_test.go`) is what enforces that every
  shipped extension's download is actually verified, since this table
  can't.

- **The orchestrator was decomposed out of two oversized files.** What used
  to be a 1062-line `internal/app/app.go` and a 1468-line
  `internal/app/launch.go` are now `app.go` (613 lines) and `launch.go` (187
  lines) — the rest moved into `internal/launchtarget`, `internal/volumeset`,
  `internal/containerenv`, `internal/containerctl`, `internal/harnesslogin`,
  and `internal/containeruser` (see the package map above), plus
  `internal/app/login.go`, `pinflow.go`, `plan.go`, `specs.go`, and
  `readiness.go` for what stayed in `app` itself. This was deliberately its
  own reviewed piece of work — a verified pure refactor — rather than folded
  into an unrelated fix; that's the model for any future decomposition too.

- **Determinism matters in `internal/dockerfile`.** Same `Spec` in must
  produce byte-identical Dockerfile bytes out — golden-file tests and
  image-tag fingerprints both depend on it. Any change there needs to stay
  order-stable (extensions and feature IDs are explicitly sorted before
  being written).

- **Five harnesses are registered**, not four: `claude-code`, `codex`,
  `opencode`, `pi`, `kimi-code`. Claude Code is the primary, fully-exercised
  one; the other four are usable but explicitly experimental — see the
  README's caveat before assuming parity across harnesses.
