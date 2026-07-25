# Contributing

Thanks for considering a contribution to vibrator. This project uses
[`just`](https://just.systems) as its single development entrypoint — there
is no separate build script or Makefile to learn.

## Setup

```bash
git clone https://github.com/wlame/vibrator.git
cd vibrator
just              # list every recipe
```

## Before opening a PR

Install the pinned linter once, then run the same check CI runs:

```bash
just lint-install   # installs the pinned golangci-lint into $GOPATH/bin
just ci              # fmt-check, tidy-check, lint, cover, build — what CI runs
```

`just ci` must pass locally before you open a PR. A few other recipes worth
knowing about while you work:

```bash
just build        # build ./build/vibrate (native platform)
just build-all     # cross-compile every supported platform
just test          # unit tests with the race detector
just test-cover    # unit tests + coverage.out
just cover          # tests + a coverage-floor gate (see coverage_min in justfile)
just fmt            # gofmt -w the tree
just vet            # go vet
just tidy           # go mod tidy
just pinned-check   # read-only: reports pinned deps with a newer upstream release
just run -- <args>  # build, then run the binary with arbitrary args
```

`just vuln` runs `govulncheck` against dependencies and the toolchain; it
needs network access to `vuln.go.dev` and isn't part of `just ci`.

## Commit messages

Commit messages follow one convention, no exceptions:

- **Exactly one sentence.** No body, no bullet list.
- Starts with a **capital letter**.
- Ends with a **full stop**.
- **Imperative mood** — a call to action, not a description: "Add X." /
  "Fix Y." / "Correct Z.", not "adding X" or "fixed Y".
- **No conventional-commit prefixes** — never `feat:`, `fix:`, `chore:`,
  `docs:`, etc. Just the sentence.
- **No trailers** — no `Signed-off-by`, no `Co-Authored-By`, nothing after
  the sentence.

```
Correct README and comment drift.
```

is a correctly-formed commit message; `fix: README drift` or a message with
a explanatory paragraph underneath is not.

## Adding an extension

An extension (MCP server, skill, subagent, or tool) is a **Markdown file
with YAML frontmatter**, not Go code. Drop a new `.md` file under
`extensions/<harness>/`, one file per entry, named `<id>.md` — the ID is
taken from the filename (or must match an explicit `id:` in the
frontmatter, if present). See any existing file under `extensions/` (e.g.
`extensions/claude-code/serena.md`) for the shape: frontmatter fields
include `name`, `description`, `kind` (`plugin` / `skill` / `mcp` /
`subagent` / `tool`), `default`, `size_mb`, optional `deps.features`, an
`install:` shell snippet, and an optional `source:` URL, followed by
Markdown body content shown in `vibrate extensions show <id>`.

## Adding a pinned dependency

Every binary vibrator's own Go code downloads and bakes into an image —
Stages 2-3 of the generated Dockerfile (feature and harness installs),
everything except `npm`/`uv tool` installs — is checksum-verified against a
table in `internal/pinned/deps.go`. There is no other place a version or a
checksum for one of *those* downloads may live; nothing is fetched or
hashed at build/generate time.

Extensions (Stage 4, `extensions/<harness>/*.md`) are a separate surface —
plain shell, not templated through `internal/pinned` (see "Adding an
extension" above). An extension whose `install:` snippet downloads a
binary or archive must verify it itself: inline
`curl ... -o file && echo "<sha256>  file" | sha256sum -c -`, the same
pattern `internal/pinned` uses for Go-side installs (see
`extensions/claude-code/coderabbit-review.md` for a worked example), or —
for a config/text asset served from GitHub — pin the raw URL to an
immutable commit SHA rather than a mutable branch ref (see
`extensions/opencode/opencode-theme-dracula.md`). `TestExtensionDownloadsAreVerified`
in `internal/dockerfile/dockerfile_test.go` generates a Dockerfile with
every shipped extension selected and fails the build if any install
snippet pipes a downloaded script to a shell, or fetches an archive/binary
with no checksum check in the same `RUN` block.

To add (or bump) a pinned dependency in `internal/pinned/deps.go`:

1. Add (or edit) a `Dep{...}` entry in the `deps` slice in
   `internal/pinned/deps.go`: `Name`, exact `Version` (never a range or
   `latest`), `Kind` (`KindArchive` for a tarball, `KindBinary` for a bare
   executable, `KindNPM` / `KindPyPI` for registry installs with no local
   checksum), and — for `KindArchive`/`KindBinary` — the `URLTemplate` and a
   `Checksums` map keyed by `amd64`/`arm64`.
2. **Read the checksum from upstream's own published checksum file** for
   that release (a `SHA256SUMS`, a per-asset `.sha256`, a release manifest,
   etc. — see the provenance table at the top of `deps.go` for the exact
   file each existing dependency uses). Never compute it by downloading the
   asset yourself and hashing it locally, and never fetch it at build time —
   both defeat the point of pinning.
3. Run `just pinned-check` to confirm the table is internally consistent,
   then `just ci`.

`just pinned-check` is read-only and only *reports* when a newer upstream
version exists — it never edits the table for you.

## Code review

This project uses `code-reviewer`/`security-reviewer`-style scrutiny on
every change — read through your own diff for the usual things before
opening a PR: no hardcoded secrets, explicit error handling, no dead code,
tests for new behavior, and files that stay under the repo's size ceiling
(see `AGENTS.md` for that and other conventions this repo follows).
