---
name: CodeRabbit Review
kind: plugin
default: false
size_mb: 25
category: testing
deps:
  features: [node]
auth:
  env: CODERABBIT_API_KEY
runtime_needs:
  third_party_api: "CodeRabbit"
  outbound_net: true
install: |
  # The CodeRabbit plugin requires the coderabbit CLI on PATH first —
  # the plugin shells out to it for the actual review pass.
  #
  # Upstream's own installer (`curl https://cli.coderabbit.ai/install.sh |
  # sh`) fetches an unpinned "latest" build with no published checksum to
  # verify against — the same unverified-piped-script shape this
  # project's SEC-01/SEC-02 remediation eliminated elsewhere. Fixed here
  # by downloading the exact release asset ourselves, pinned to
  # CODERABBIT_VERSION, and verifying it against a SHA-256 this project
  # derived by downloading that exact release once and hashing it —
  # upstream publishes no checksum file for these assets (confirmed
  # 2026-07-26: cli.coderabbit.ai/releases/<v>/*.sha256 and checksums.txt
  # both 404, same gap as the "opencode" harness install in
  # internal/pinned/deps.go). That means this defends against transit
  # corruption and a future silent swap of THIS version's asset, not
  # against a compromised upstream release itself — the same caveat the
  # opencode entry documents. Bumping CODERABBIT_VERSION requires
  # re-deriving both checksums the same way: download the new
  # coderabbit-linux-x64.zip / coderabbit-linux-arm64.zip and sha256sum
  # them.
  #
  # Installs to ~/.local/bin (already on PATH in the base image) with a
  # `cr` alias, matching what the official installer does — reimplemented
  # here instead of delegating to install.sh so the download can be
  # checksum-verified before anything from the archive runs.
  CODERABBIT_VERSION=0.7.0
  CR_ARCH=$(dpkg --print-architecture)
  if [ "$CR_ARCH" = "amd64" ]; then
    CR_OS_ARCH=x64
    CR_SHA256=a37038e6efa5cc5913af6aced550a582d9c9cdb91b4a0486f9d350ef04faaaac
  else
    CR_OS_ARCH=arm64
    CR_SHA256=3e3def15da7f17d601ff90e3d1d81ed93b4989c6ae7509e05926d606698158d4
  fi
  CR_TMP=$(mktemp -d)
  trap 'rm -rf "$CR_TMP"' EXIT
  CR_ZIP="$CR_TMP/coderabbit-linux-${CR_OS_ARCH}.zip"
  curl -fsSL --retry 3 --retry-delay 5 \
    "https://cli.coderabbit.ai/releases/${CODERABBIT_VERSION}/coderabbit-linux-${CR_OS_ARCH}.zip" \
    -o "$CR_ZIP"
  echo "${CR_SHA256}  ${CR_ZIP}" | sha256sum -c -
  mkdir -p "$HOME/.local/bin"
  unzip -q "$CR_ZIP" -d "$CR_TMP"
  mv "$CR_TMP/coderabbit" "$HOME/.local/bin/coderabbit"
  chmod +x "$HOME/.local/bin/coderabbit"
  ln -sf "$HOME/.local/bin/coderabbit" "$HOME/.local/bin/cr"
  coderabbit --version
  # Refresh the marketplace cache so the plugin is discoverable, then
  # install it from the Anthropic official marketplace. The cache
  # update is the step most one-liner guides skip — without it the
  # plugin name resolves to "not found".
  claude plugin marketplace add anthropics/claude-plugins-official 2>/dev/null || true
  claude plugin marketplace update 2>/dev/null || true
  claude plugin install coderabbit@claude-plugins-official
source: https://github.com/coderabbitai/claude-plugin
---

# CodeRabbit Review

External code-review validation via CodeRabbit's hosted analyzer.
Registers a `/coderabbit:review` slash command (and an autonomously
triggered review skill) that runs the working diff through 40+
analyzers — security patterns, dead code, style consistency,
performance smells — then surfaces structured findings in the chat.

## How it differs from Anthropic's `code-review`

Anthropic's `code-review` plugin is an LLM-only review pass. CodeRabbit
is **LLM + static analyzers**: it actually runs SAST tooling against
the diff and folds the findings into the review. Stronger signal,
slower, costs money beyond the free tier.

The two compose well — chain them: `code-review` for the high-level
"is this the right approach" pass, then `coderabbit-review` for the
"what bugs did the analyzers find" pass before merge.

## Auth

Requires the `coderabbit` CLI to be authenticated. After first
`vibrate`, run `coderabbit login` inside the container — it'll open
the OAuth flow in your browser. The credentials persist in
`$HOME/.config/coderabbit/` and survive between sessions.

For non-interactive setups, set `CODERABBIT_API_KEY` directly.

## Why opt-in

Needs a CodeRabbit account, an interactive auth step, and outbound
network. None of that is reasonable to force on every user.

## Free-tier limits

CodeRabbit's free tier covers reasonable individual usage but caps
weekly review volume. Paid tiers unlock team workspaces and richer
analyzer coverage. See <https://coderabbit.ai/pricing>.
