# justfile for vibrator (Go rewrite).
#
# Run `just` (no args) to list available recipes.
# Run `just <recipe>` to execute one. Use `just --show <recipe>` to see its
# source.
#
# Conventions:
#   - All recipes assume the repo root as cwd.
#   - VERSION defaults to "dev"; override with `VERSION=x.y.z just build`.
#   - The `integration` recipe requires a real docker daemon and is skipped
#     unless INTEGRATION=1 is set in the environment.

# --- Settings ---

# Recipe arguments are passed to the shell as positional args ($1, $2, ...).
# Lets shebang recipes (#!/usr/bin/env bash) use "$@" naturally.
set positional-arguments

# Use bash for linewise recipes — POSIX `sh` would force us to lose
# `[[ ]]` and a few other niceties. Shebang recipes ignore this and pick
# their own interpreter.
set shell := ["bash", "-cu"]

# --- Variables ---

go      := "go"
bin_dir := "build"
binary  := bin_dir / "vibrate"
pkg     := "github.com/wlame/vibrator"
cmd     := "./cmd/vibrate"

# VERSION baked into the binary via -ldflags. Defaults to "dev"; release
# builds should pass `VERSION=0.2.0 just build` or set it in CI.
version := env("VERSION", "dev")
ldflags := "-s -w -X " + pkg + "/internal/cli.Version=" + version

# Space-separated GOOS/GOARCH targets cross-compiled by `build-all` and `dist`
# (kept in one place so the two recipes and the release workflow can't drift).
# Windows is intentionally excluded — the code uses Unix-only syscalls
# (syscall.Setsid, syscall.Stat_t) and does not cross-compile to windows/*;
# Windows users run the linux/amd64 binary under WSL2.
platforms := "linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

# Minimum total statement coverage. Ratchet UP as coverage improves; never
# down. Set to the measured floor, not an aspirational target — a gate that
# cannot pass gets disabled, which is how coverage stopped being enforced.
coverage_min := "51"

# --- Recipes ---

# Default recipe — show the list of recipes when `just` is invoked bare.
default:
    @just --list --list-heading $'vibrator (Go) — Just recipes\n'

# Build the vibrate binary into ./build/ (native host platform only)
build:
    @mkdir -p {{bin_dir}}
    {{go}} build -trimpath -ldflags '{{ldflags}}' -o {{binary}} {{cmd}}
    @echo "Built: {{binary}} ({{version}})"

# Cross-compile the binary for every supported platform into ./build/.
# A quick "does it still build everywhere?" check for local development —
# outputs build/vibrate_<os>_<arch> per target, no checksums. For the actual
# release artifacts CI attaches (with checksums.txt), use `just dist` instead.
build-all:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p {{bin_dir}}
    for p in {{platforms}}; do
      goos="${p%/*}"
      goarch="${p#*/}"
      ext=""
      [[ "$goos" == "windows" ]] && ext=".exe"
      out="{{bin_dir}}/vibrate_${goos}_${goarch}${ext}"
      echo "Building ${out}"
      CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
        {{go}} build -trimpath -ldflags '{{ldflags}}' -o "${out}" {{cmd}}
    done
    echo "✓ Built all platforms into {{bin_dir}}/ (version: {{version}})"

# Run unit tests with the race detector
test:
    {{go}} test -race -timeout=60s ./...

# Run unit tests with coverage profile written to coverage.out
test-cover:
    {{go}} test -race -timeout=60s -coverprofile=coverage.out ./...
    @echo "Coverage profile: coverage.out (use 'go tool cover -html=coverage.out')"

# Run tests with coverage and fail below coverage_min.
cover:
    #!/usr/bin/env bash
    set -euo pipefail
    {{go}} test -race -timeout=60s -coverprofile=coverage.out ./...
    total=$({{go}} tool cover -func=coverage.out | awk '/^total:/ {gsub(/%/,"",$3); print $3}')
    # If `go tool cover`'s output ever fails to parse, $total is empty and
    # the comparison below becomes `awk "BEGIN {exit !( < 51)}"` — an awk
    # syntax error. Run as the condition of an `if`, that error is exempt
    # from `set -e` (conditions are always checked, never left to trigger
    # it) and simply evaluates as "false", so the `if` body's `exit 1`
    # never runs and the recipe exits 0 — the gate silently PASSES on a
    # coverage number it never actually checked. Fail loudly here instead.
    if [[ -z "$total" ]]; then
      echo "error: could not parse total coverage from 'go tool cover -func' output — refusing to report a pass." >&2
      exit 1
    fi
    echo "Total coverage: ${total}% (minimum {{coverage_min}}%)"
    if awk "BEGIN {exit !($total < {{coverage_min}})}"; then
      echo "error: coverage ${total}% is below the {{coverage_min}}% minimum." >&2
      exit 1
    fi

# Run gofmt -w on the tree
fmt:
    {{go}} fmt ./...

# Verify every file is gofmt-clean without modifying anything. Prints the
# offending paths and fails; `just fmt` fixes them.
fmt-check:
    #!/usr/bin/env bash
    set -euo pipefail
    unformatted=$(gofmt -l .)
    if [[ -n "$unformatted" ]]; then
      echo "error: these files are not gofmt-clean:" >&2
      echo "$unformatted" >&2
      echo "Run \`just fmt\` to fix." >&2
      exit 1
    fi

# Run go vet
vet:
    {{go}} vet ./...

# golangci-lint version installed by `just lint-install` and by CI. Pinned:
# a gate that installs @latest can change behaviour with no commit.
golangci_version := "v2.12.2"

# Install the pinned golangci-lint into $GOPATH/bin.
lint-install:
    {{go}} install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@{{golangci_version}}

# Run go vet + golangci-lint. Fails when the linter is missing — a gate that
# silently skips itself is worse than no gate.
lint: vet
    #!/usr/bin/env bash
    set -euo pipefail
    if ! command -v golangci-lint >/dev/null 2>&1; then
      echo "error: golangci-lint is not installed — refusing to report a passing lint." >&2
      echo "Install the pinned version with:  just lint-install" >&2
      exit 1
    fi
    golangci-lint run ./...

# Scan for known vulnerabilities in dependencies AND the toolchain.
# govulncheck reports only vulnerabilities on reachable call paths, so a
# finding here is actionable rather than advisory.
#
# @latest is deliberate here and is the one exception to the pinning rule
# (see golangci_version above): a vulnerability scanner pinned to an old
# version stops seeing newly-published CVEs, which inverts its purpose.
vuln:
    {{go}} run golang.org/x/vuln/cmd/govulncheck@latest ./...

# Run integration tests (real docker daemon required; set INTEGRATION=1).
#
# Guards against reporting a false pass: `go test -tags=integration` succeeds
# happily when NO file carries the tag, which reads as "integration tests
# passed" while testing nothing. The tag check below removes itself as a
# problem the moment the first tagged test lands.
integration:
    #!/usr/bin/env bash
    set -euo pipefail
    if [[ -z "${INTEGRATION:-}" ]]; then
      echo "Integration tests skipped (set INTEGRATION=1 to enable)"
      exit 0
    fi
    # Anchored on the line-start comment marker so this matches a real
    # //go:build directive (or the legacy // +build form) with "integration"
    # as a constraint token in any position — not the phrase merely
    # appearing in prose, a docstring, or a string literal. \b keeps it from
    # matching "integration" as part of a longer identifier. testdata/ and
    # vendor/ are excluded because `go test ./...` never looks inside them,
    # so a tagged file living there would satisfy the grep while remaining
    # invisible to the actual test run below.
    if ! grep -rlqE '^[[:blank:]]*//go:build.*\bintegration\b|^[[:blank:]]*//[[:blank:]]*\+build.*\bintegration\b' --include='*.go' --exclude-dir=testdata --exclude-dir=vendor .; then
      echo "error: no integration-tagged tests exist yet." >&2
      echo "This gate is a placeholder — it must not report a pass." >&2
      echo "Add a test with '//go:build integration' to activate it." >&2
      exit 1
    fi
    {{go}} test -race -tags=integration -timeout=10m ./...

# Run go mod tidy
tidy:
    {{go}} mod tidy

# Verify go.mod/go.sum are tidy without modifying them. `-diff` exits non-zero
# and prints the needed changes; nothing on disk is touched.
tidy-check:
    {{go}} mod tidy -diff

# Install the binary system-wide with a `vb` short alias + shell completion.
#
# Usage:
#   just install                  # → /usr/local/bin (uses sudo if needed)
#   just install ~/.local/bin     # → user-local, no sudo
#
# If `dest` is writable by the current user (e.g., ~/.local/bin),
# sudo is skipped and completion goes to user-level paths
# (~/.local/share/bash-completion/completions, ~/.zsh/completions,
# ~/.config/fish/completions). Otherwise sudo is used and completion
# lands in system locations.
#
# Detects $SHELL to pick which shell's completion to install. Pass
# --shell=name as an env override if your $SHELL doesn't match what
# you actually use (e.g., `SHELL=zsh just install`).
install dest="/usr/local/bin": build
    #!/usr/bin/env bash
    set -euo pipefail
    DEST="{{dest}}"
    # Expand a leading ~ since the shell here is invoked with -u and
    # tilde expansion happens at unquoted-arg parse time — values
    # forwarded as variables don't get expanded.
    DEST="${DEST/#\~/$HOME}"
    mkdir -p "$DEST" 2>/dev/null || true
    if [[ -w "$DEST" ]]; then
      SUDO=""
      USER_LEVEL=1
    else
      SUDO="sudo"
      USER_LEVEL=0
      echo "→ Destination $DEST is not user-writable; using sudo"
    fi

    # --- Binary + alias ---
    $SUDO install {{binary}} "$DEST/"
    $SUDO ln -sf "$DEST/vibrate" "$DEST/vb"
    echo "✓ Installed: $DEST/vibrate (alias: vb)"

    # --- Shell completion ---
    SHELL_NAME="$(basename "${SHELL:-}")"
    case "$SHELL_NAME" in
      bash)
        if [[ $USER_LEVEL -eq 1 ]]; then
          COMP_DIR="$HOME/.local/share/bash-completion/completions"
        else
          COMP_DIR="/etc/bash_completion.d"
        fi
        COMP_FILE="vibrate"
        ;;
      zsh)
        if [[ $USER_LEVEL -eq 1 ]]; then
          COMP_DIR="$HOME/.zsh/completions"
        else
          COMP_DIR="/usr/local/share/zsh/site-functions"
        fi
        COMP_FILE="_vibrate"
        ;;
      fish)
        if [[ $USER_LEVEL -eq 1 ]]; then
          COMP_DIR="$HOME/.config/fish/completions"
        else
          COMP_DIR="/usr/local/share/fish/vendor_completions.d"
        fi
        COMP_FILE="vibrate.fish"
        ;;
      *)
        echo "  (shell '$SHELL_NAME' has no auto-completion support — skipping)"
        echo "  Run \`vibrate completion <shell>\` manually to generate one."
        exit 0
        ;;
    esac

    $SUDO mkdir -p "$COMP_DIR"
    # Pipe through tee so the redirect happens under the correct
    # privilege level (sudo if needed). > redirection wouldn't.
    "$DEST/vibrate" completion "$SHELL_NAME" | $SUDO tee "$COMP_DIR/$COMP_FILE" > /dev/null
    echo "✓ Installed $SHELL_NAME completion: $COMP_DIR/$COMP_FILE"

    # zsh user-level completions only work if $COMP_DIR is in $fpath.
    # bash and fish auto-discover from the standard XDG paths.
    if [[ "$SHELL_NAME" == "zsh" && $USER_LEVEL -eq 1 ]]; then
      echo
      echo "  zsh note: ensure $COMP_DIR is in your fpath. Add to ~/.zshrc:"
      echo "    fpath=(\$HOME/.zsh/completions \$fpath)"
      echo "    autoload -U compinit && compinit"
    fi

# Remove the installed binary + alias + completion from `dest`.
# Same dest semantics as `install` — pass the same arg you installed with.
uninstall dest="/usr/local/bin":
    #!/usr/bin/env bash
    set -euo pipefail
    DEST="{{dest}}"
    DEST="${DEST/#\~/$HOME}"
    if [[ -w "$DEST" ]]; then
      SUDO=""
      USER_LEVEL=1
    else
      SUDO="sudo"
      USER_LEVEL=0
    fi

    $SUDO rm -f "$DEST/vibrate" "$DEST/vb"
    echo "✓ Removed: $DEST/vibrate and $DEST/vb"

    # Remove completion for whichever shell we'd have installed for.
    SHELL_NAME="$(basename "${SHELL:-}")"
    case "$SHELL_NAME" in
      bash)
        if [[ $USER_LEVEL -eq 1 ]]; then COMP="$HOME/.local/share/bash-completion/completions/vibrate"; else COMP="/etc/bash_completion.d/vibrate"; fi
        ;;
      zsh)
        if [[ $USER_LEVEL -eq 1 ]]; then COMP="$HOME/.zsh/completions/_vibrate"; else COMP="/usr/local/share/zsh/site-functions/_vibrate"; fi
        ;;
      fish)
        if [[ $USER_LEVEL -eq 1 ]]; then COMP="$HOME/.config/fish/completions/vibrate.fish"; else COMP="/usr/local/share/fish/vendor_completions.d/vibrate.fish"; fi
        ;;
      *)
        exit 0
        ;;
    esac
    if [[ -e "$COMP" ]]; then
      $SUDO rm -f "$COMP"
      echo "✓ Removed completion: $COMP"
    fi

# Composite check — what CI runs on every PR. `cover` runs the full test
# suite (with the race detector) plus the coverage-floor gate, so a bare
# `test` target would be redundant here.
ci: fmt-check tidy-check lint cover build

# Build the release artifacts locally — the exact raw per-platform binaries +
# checksums.txt that CI attaches to a published GitHub Release (see
# .github/workflows/release.yml). Outputs to ./dist/. Nothing is tagged or
# pushed. Pass VERSION (without a leading "v") to stamp a real version:
#   VERSION=0.3.0 just dist
dist:
    #!/usr/bin/env bash
    set -euo pipefail
    rm -rf dist && mkdir -p dist
    # Same targets, ldflags, and naming as the release workflow. Pure-Go
    # (CGO disabled) cross-compiles cleanly from any host. Target list comes
    # from the shared {{platforms}} variable (Windows omitted — see its note).
    for p in {{platforms}}; do
      goos="${p%/*}"
      goarch="${p#*/}"
      ext=""
      [[ "$goos" == "windows" ]] && ext=".exe"
      out="dist/vibrate_{{version}}_${goos}_${goarch}${ext}"
      echo "Building ${out}"
      CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
        {{go}} build -trimpath -ldflags '{{ldflags}}' -o "${out}" {{cmd}}
    done
    ( cd dist && sha256sum vibrate_* > checksums.txt )
    echo "✓ Release artifacts in ./dist/ (version: {{version}})"

# Remove build artifacts
clean:
    rm -rf {{bin_dir}} coverage.out dist/

# Build then run the binary with arbitrary args, e.g.:
#   just run runtime detect
#   just run --help
run *args: build
    {{binary}} {{args}}

# Print the versions of toolchain components — helps debug "works on my machine"
versions:
    @echo "just:     $(just --version)"
    @echo "go:       $({{go}} version)"
    @echo "vibrator: {{version}}"

# Report when a pinned dependency (internal/pinned) has a newer upstream
# release. Read-only: it never edits the table. Bumping a version is a
# deliberate follow-up commit that must also re-derive the checksum from
# upstream in the same commit — see the "BUMPING A VERSION" comment at
# the top of internal/pinned/deps.go.
pinned-check:
    {{go}} run ./internal/pinned/cmd/pinned-check
