// Package feature defines the build-time capability layers that compose into
// a vibrator Docker image: language toolchains (python, go, node), browser
// runtime (playwright), CLIs (gh, postgres-client), and tool bundles
// (audit-toolkit).
//
// Features are coarse, image-shaping units. Extensions entries (plugins, MCP
// servers, skills — see internal/extensions) reference features as deps to
// declare "I need Node.js in the image". The Resolve function walks those
// declarations and auto-enables transitive deps with explicit warnings.
//
// Each Feature carries its Dockerfile fragment inline. Fragments may be
// arbitrary Dockerfile directives (RUN, COPY --from, ENV, ...) — not just
// RUN — because several features need multi-stage COPYs (Go, Node, Bun).
package feature

import (
	"fmt"
	"sort"

	"github.com/wlame/vibrator/internal/pinned"
)

// mustNPMSpec resolves a pinned npm dependency's `name@version` spec.
// Panics if the dependency is missing from the table — a package-init-time
// failure that surfaces immediately rather than baking an unpinned
// `npm install -g` into a generated Dockerfile.
func mustNPMSpec(name string) string {
	d, ok := pinned.ByName(name)
	if !ok {
		panic(fmt.Sprintf("feature: pinned npm dependency %q missing from the table", name))
	}
	return d.NPMSpec()
}

// mustPyPISpec resolves a pinned PyPI dependency's `name==version` spec.
// Same fail-loud reasoning as mustNPMSpec.
func mustPyPISpec(name string) string {
	d, ok := pinned.ByName(name)
	if !ok {
		panic(fmt.Sprintf("feature: pinned PyPI dependency %q missing from the table", name))
	}
	return d.PyPISpec()
}

// mustGoSpec resolves a pinned Go module's `module@version` spec.
// Same fail-loud reasoning as mustNPMSpec.
func mustGoSpec(name string) string {
	d, ok := pinned.ByName(name)
	if !ok {
		panic(fmt.Sprintf("feature: pinned Go dependency %q missing from the table", name))
	}
	return d.GoSpec()
}

// mustFetchVerifyBlock renders a download-verify shell fragment for a
// pinned KindArchive/KindBinary dependency: resolve the architecture,
// select the matching hardcoded checksum, curl the asset to destPath, and
// pipe it into `sha256sum -c -` so a mismatch fails the RUN (and so the
// layer, and so the build) rather than silently shipping a tampered
// binary. The caller appends its own extraction (tar) or activation
// (chmod) command(s) and terminates the RUN; the fragment ends with
// `&& \` for exactly that purpose.
//
// archAmd64Val / archArm64Val are the strings substituted into
// d.URLTemplate's %[2]s slot per architecture. Usually "amd64"/"arm64",
// but not always — gitleaks's release assets use "x64" for what every
// other tool in this table calls "amd64".
//
// This mirrors dockerfile.ArchiveFetchBlock's shape. internal/feature
// can't import internal/dockerfile to reuse it directly: dockerfile
// already imports feature (it walks Spec.Features to emit fragments), and
// Go disallows the import cycle that would create.
func mustFetchVerifyBlock(depName, archAmd64Val, archArm64Val, destPath string) string {
	d, ok := pinned.ByName(depName)
	if !ok {
		panic(fmt.Sprintf("feature: pinned dependency %q missing from the table", depName))
	}
	amd, amdOK := d.Checksum("amd64")
	arm, armOK := d.Checksum("arm64")
	if !amdOK || !armOK {
		panic(fmt.Sprintf("feature: pinned dependency %q missing a checksum for amd64 and/or arm64", depName))
	}

	urlAmd := fmt.Sprintf(d.URLTemplate, d.Version, archAmd64Val)
	urlArm := fmt.Sprintf(d.URLTemplate, d.Version, archArm64Val)

	return fmt.Sprintf(`ARCH=$(dpkg --print-architecture) && \
    if [ "$ARCH" = "amd64" ]; then URL=%[1]q; SUM=%[2]q; else URL=%[3]q; SUM=%[4]q; fi && \
    curl -fsSL --retry 3 --retry-delay 5 "$URL" -o %[5]s && \
    echo "${SUM}  %[5]s" | sha256sum -c - && \
`, urlAmd, amd, urlArm, arm, destPath)
}

// Feature is a single image capability layer. Identified by ID; the rest is
// documentation, image-sizing hints, and the Dockerfile fragment emitted by
// the generator when the feature is enabled.
type Feature struct {
	ID          string
	Name        string   // display label, e.g. "Python 3.13"
	Description string   // one-line summary for the wizard
	SizeMB      int      // approximate image-size impact (best-effort)
	Deps        []string // direct feature IDs required by this one

	// Dockerfile is the verbatim fragment emitted when this feature is
	// enabled. Multi-line; should be self-contained — including the
	// `&& rm -rf /var/lib/apt/lists/*` cleanup at the end of any apt-get
	// invocation. The generator appends a leading "# --- feature: X ---"
	// banner, so don't include that here.
	Dockerfile string
}

// Registry is the canonical list of features. Order is significant — it
// drives wizard rendering and explain output, and dictates the emit order
// in the generated Dockerfile. Keep dependency-friendly order: dependencies
// before their dependents (so transitive deps get installed first).
var Registry = []Feature{
	{
		ID:          "python",
		Name:        "Python 3.13",
		Description: "Python 3.13 via uv; pulls a pre-built CPython from python-build-standalone.",
		SizeMB:      100,
		Dockerfile: `# uv (Python package manager and installer) is already installed,
# checksum-verified, in the base stage — this feature just drives it to
# install the Python interpreter itself.
# Pre-create UV_PYTHON_INSTALL_DIR with 0755 so the unprivileged user
# (created in Stage 2 end) can traverse it to reach the python binary.
# Without this, ` + "`uv python find 3.13`" + ` returns a path under /root/...
# even though UV_PYTHON_INSTALL_DIR is set — uv reads the ENV but cache
# discovery walks through /root/.cache/uv as a fallback. Mkdir + chmod
# forces the install dir to exist and be world-readable before install.
RUN mkdir -p /opt/uv-python \
 && chmod 0755 /opt/uv-python \
 && uv python install 3.13 \
 && ln -sf "$(uv python find 3.13)" /usr/local/bin/python3.13 \
 && update-alternatives --install /usr/bin/python3 python3 /usr/local/bin/python3.13 100 \
 && python3 --version`,
	},
	{
		ID:          "go",
		Name:        "Go toolchain",
		Description: "Go compiler + standard library (latest stable).",
		SizeMB:      200,
		// Multi-stage copy avoids hitting go.dev/dl through dl.google.com
		// (commonly blocked in build environments). Architecture-aware via
		// the official multi-arch golang image.
		Dockerfile: `COPY --from=golang:1.26.2 /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
RUN go version`,
	},
	{
		ID:          "node",
		Name:        "Node.js + Bun",
		Description: "Node.js 22 + Bun. Required by most JS-based MCP servers (claude-mem, playwright).",
		SizeMB:      150,
		// Same multi-stage copy approach — official images are multi-arch.
		// We need npm + npx CLI shims pointing at the embedded npm script.
		Dockerfile: `COPY --from=oven/bun:1 /usr/local/bin/bun /usr/local/bin/bun
COPY --from=node:22-bookworm-slim /usr/local/bin/node /usr/local/bin/node
COPY --from=node:22-bookworm-slim /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -sf /usr/local/lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
 && ln -sf /usr/local/lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx \
 && node --version && npm --version && bun --version`,
	},
	{
		ID:          "playwright",
		Name:        "Playwright + Chromium",
		Description: "Chromium binary + Playwright MCP for browser automation.",
		SizeMB:      500,
		Deps:        []string{"node"},
		// Playwright depends on a long list of system libs for Chromium.
		// Keep the apt list current with upstream's recommendation.
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends \
      libnss3 libnspr4 libdbus-1-3 libdrm2 libxkbcommon0 libxcomposite1 \
      libxdamage1 libxfixes3 libxrandr2 libgbm1 libxshmfence1 libxss1 \
      libatk1.0-0 libatk-bridge2.0-0 libatspi2.0-0 libcups2 libpangocairo-1.0-0 \
      libpango-1.0-0 libcairo2 libasound2-data libasound2t64 \
 && rm -rf /var/lib/apt/lists/*
RUN npm install -g ` + mustNPMSpec("@playwright/mcp") + ` \
 && npx --yes playwright install chromium --with-deps || true`,
	},
	{
		ID:          "postgres-client",
		Name:        "Postgres client",
		Description: "psql, pg_dump, pg_restore — for talking to host-side Postgres (e.g., claude-mem).",
		SizeMB:      30,
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends postgresql-client \
 && rm -rf /var/lib/apt/lists/* \
 && psql --version`,
	},
	{
		ID:          "gh",
		Name:        "GitHub CLI",
		Description: "GitHub CLI for PRs, issues, releases — installs from the official apt repo.",
		SizeMB:      20,
		Dockerfile: `RUN curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg \
      | dd of=/usr/share/keyrings/githubcli-archive-keyring.gpg \
 && chmod go+r /usr/share/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
      | tee /etc/apt/sources.list.d/github-cli.list > /dev/null \
 && apt-get update && apt-get install -y --no-install-recommends gh \
 && rm -rf /var/lib/apt/lists/* \
 && gh --version`,
	},
	{
		ID:          "gopls-lsp",
		Name:        "gopls (Go LSP)",
		Description: "Go language server — symbols, references, diagnostics, rename.",
		SizeMB:      70,
		Deps:        []string{"go"},
		// GOBIN puts the binary on the shared PATH rather than in root's
		// ~/go/bin, which the unprivileged container user can't reach.
		// `go install` verifies the module against sum.golang.org, so this
		// needs no explicit checksum (see pinned.KindGo).
		//
		// The build and module caches are several hundred MB of one-shot
		// artifacts — dropping them in the same layer keeps them out of the
		// image entirely rather than merely hidden by a later deletion.
		Dockerfile: `RUN GOBIN=/usr/local/bin go install ` + mustGoSpec("golang.org/x/tools/gopls") + ` \
 && go clean -cache -modcache \
 && gopls version`,
	},
	{
		ID:          "pyright-lsp",
		Name:        "basedpyright (Python LSP)",
		Description: "Pyright-compatible Python language server; bundles its own Node, so no node feature needed.",
		SizeMB:      120,
		Deps:        []string{"python"},
		// basedpyright rather than upstream pyright: pyright's npm package
		// needs the `node` feature, which would pull ~150 MB into the
		// otherwise Node-free backend profile. basedpyright's wheel depends
		// on nodejs-wheel-binaries and ships a Node runtime inside its own
		// venv instead.
		//
		// UV_TOOL_BIN_DIR=/usr/local/bin (set in the base stage) is what
		// puts `basedpyright-langserver` — the binary an LSP client
		// actually spawns — on PATH for every user.
		Dockerfile: `RUN uv tool install ` + mustPyPISpec("basedpyright") + ` \
 && basedpyright --version \
 && command -v basedpyright-langserver`,
	},
	{
		ID:          "typescript-lsp",
		Name:        "typescript-language-server (TS/JS LSP)",
		Description: "TypeScript/JavaScript language server, plus the tsserver it drives.",
		SizeMB:      80,
		Deps:        []string{"node"},
		// typescript-language-server is a thin wrapper: it spawns tsserver
		// out of a resolved `typescript` package and fails at startup
		// without one, so both are installed. The `typescript` pin is
		// deliberately on 5.x — see internal/pinned/deps.go.
		Dockerfile: `RUN npm install -g ` + mustNPMSpec("typescript-language-server") + ` ` + mustNPMSpec("typescript") + ` \
 && typescript-language-server --version \
 && tsc --version`,
	},
	// ── tool packs ──────────────────────────────────────────────────────
	// A "pack" is just a Feature that installs several related tools. The
	// audit-toolkit below has always worked this way; these follow it. None
	// belong to a profile — they are opt-in via the wizard's pack step or
	// `--with=<pack>`, so no profile silently grows.
	{
		ID:          "net-debug",
		Name:        "Network debugging",
		Description: "mtr, tcpdump, lsof, strace, iperf3, netcat — all from apt.",
		SizeMB:      30,
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends \
      mtr-tiny tcpdump lsof strace iperf3 netcat-openbsd \
 && rm -rf /var/lib/apt/lists/* \
 && mtr --version && tcpdump --version 2>&1 | head -1 && lsof -v 2>&1 | head -1`,
	},
	{
		ID:          "shell-quality",
		Name:        "Shell quality tools",
		Description: "shellcheck, shfmt, entr, direnv, hyperfine — all from apt.",
		SizeMB:      40,
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends \
      shellcheck shfmt entr direnv hyperfine \
 && rm -rf /var/lib/apt/lists/* \
 && shellcheck --version && shfmt --version && direnv version && hyperfine --version`,
	},
	{
		ID:          "git-extras",
		Name:        "Git ecosystem",
		Description: "git-lfs, pre-commit, git-filter-repo, lazygit.",
		SizeMB:      60,
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends \
      git-lfs pre-commit git-filter-repo \
 && rm -rf /var/lib/apt/lists/* \
 && git lfs version && pre-commit --version && git filter-repo --version
# lazygit: upstream names the amd64 asset "x86_64" but the arm64 one
# "arm64" — asymmetric, hence the differing arch strings below.
RUN ` + mustFetchVerifyBlock("lazygit", "x86_64", "arm64", "/tmp/lazygit.tar.gz") + `    tar -xzf /tmp/lazygit.tar.gz -C /usr/local/bin/ lazygit && rm /tmp/lazygit.tar.gz && \
    lazygit --version`,
	},
	{
		ID:          "modern-cli",
		Name:        "Modern CLI replacements",
		Description: "sd (sed), httpie, watchexec. bat/eza/delta/fd/rg are already always-on.",
		SizeMB:      40,
		Dockerfile: `RUN apt-get update && apt-get install -y --no-install-recommends \
      sd httpie \
 && rm -rf /var/lib/apt/lists/* \
 && sd --version && http --version
# watchexec ships .tar.xz (not .tar.gz) with a top-level directory, so this
# needs -J and --strip-components rather than the usual flat extraction.
RUN ` + mustFetchVerifyBlock("watchexec", "x86_64", "aarch64", "/tmp/watchexec.tar.xz") + `    mkdir -p /tmp/wx && tar -xJf /tmp/watchexec.tar.xz -C /tmp/wx --strip-components=1 && \
    install -m 0755 /tmp/wx/watchexec /usr/local/bin/watchexec && rm -rf /tmp/wx /tmp/watchexec.tar.xz && \
    watchexec --version`,
	},
	{
		ID:          "k8s",
		Name:        "Kubernetes CLI tools",
		Description: "kubectl, helm, k9s, stern, kustomize.",
		SizeMB:      200,
		// Every tool here is a pinned download — none is packaged in Ubuntu.
		// helm's tarball nests under linux-<arch>/, so it needs --wildcards
		// plus --strip-components; the rest carry their binary at the root.
		Dockerfile: `RUN ` + mustFetchVerifyBlock("kubectl", "amd64", "arm64", "/usr/local/bin/kubectl") + `    chmod 0755 /usr/local/bin/kubectl && kubectl version --client
RUN ` + mustFetchVerifyBlock("helm", "amd64", "arm64", "/tmp/helm.tar.gz") + `    tar -xzf /tmp/helm.tar.gz -C /tmp --strip-components=1 --wildcards '*/helm' && \
    install -m 0755 /tmp/helm /usr/local/bin/helm && rm -f /tmp/helm /tmp/helm.tar.gz && helm version --short
RUN ` + mustFetchVerifyBlock("k9s", "amd64", "arm64", "/tmp/k9s.tar.gz") + `    tar -xzf /tmp/k9s.tar.gz -C /usr/local/bin/ k9s && rm /tmp/k9s.tar.gz && k9s version --short
RUN ` + mustFetchVerifyBlock("stern", "amd64", "arm64", "/tmp/stern.tar.gz") + `    tar -xzf /tmp/stern.tar.gz -C /usr/local/bin/ stern && rm /tmp/stern.tar.gz && stern --version
RUN ` + mustFetchVerifyBlock("kustomize", "amd64", "arm64", "/tmp/kustomize.tar.gz") + `    tar -xzf /tmp/kustomize.tar.gz -C /usr/local/bin/ kustomize && rm /tmp/kustomize.tar.gz && kustomize version`,
	},
	{
		ID:          "audit-toolkit",
		Name:        "Production audit toolkit",
		Description: "trivy, syft, grype, gitleaks, trufflehog, osv-scanner (binaries); semgrep, bandit, pip-audit, detect-secrets, checkov (via uv).",
		SizeMB:      400,
		Deps:        []string{"python"},
		// Pin all third-party tool versions for supply-chain stability.
		// Semgrep + the python-based tools install via uv.
		Dockerfile: `# trivy. Download verified against a hardcoded checksum before
# extraction — previously a plain curl-to-tarball with no integrity check
# at all, the one download Task 5's original SEC-01/SEC-02 cleanup missed.
# Release asset names use "64bit"/"ARM64", not "amd64"/"arm64" like every
# other tool in this table.
RUN ` + mustFetchVerifyBlock("trivy", "64bit", "ARM64", "/tmp/trivy.tar.gz") + `    tar -xzf /tmp/trivy.tar.gz -C /tmp trivy && mv /tmp/trivy /usr/local/bin/ && rm /tmp/trivy.tar.gz
# syft + grype. Downloads verified against a hardcoded checksum (see
# internal/pinned) before extraction.
RUN ` + mustFetchVerifyBlock("syft", "amd64", "arm64", "/tmp/syft.tar.gz") + `    tar -xzf /tmp/syft.tar.gz -C /tmp syft && mv /tmp/syft /usr/local/bin/ && rm /tmp/syft.tar.gz && \
    ` + mustFetchVerifyBlock("grype", "amd64", "arm64", "/tmp/grype.tar.gz") + `    tar -xzf /tmp/grype.tar.gz -C /tmp grype && mv /tmp/grype /usr/local/bin/ && rm /tmp/grype.tar.gz
# gitleaks + trufflehog + osv-scanner. Downloads verified against a
# hardcoded checksum before extraction/activation. trufflehog previously
# piped a script fetched from a mutable branch URL
# (raw.githubusercontent.com/.../main/scripts/install.sh) directly into a
# shell — replaced entirely with a tagged, checksum-verified release
# tarball. gitleaks' release assets name the amd64 build "x64", not
# "amd64" like every other tool here.
RUN ` + mustFetchVerifyBlock("gitleaks", "x64", "arm64", "/tmp/gitleaks.tar.gz") + `    tar -xzf /tmp/gitleaks.tar.gz -C /tmp gitleaks && mv /tmp/gitleaks /usr/local/bin/ && rm /tmp/gitleaks.tar.gz && \
    ` + mustFetchVerifyBlock("trufflehog", "amd64", "arm64", "/tmp/trufflehog.tar.gz") + `    tar -xzf /tmp/trufflehog.tar.gz -C /tmp trufflehog && mv /tmp/trufflehog /usr/local/bin/ && rm /tmp/trufflehog.tar.gz && \
    ` + mustFetchVerifyBlock("osv-scanner", "amd64", "arm64", "/usr/local/bin/osv-scanner") + `    chmod +x /usr/local/bin/osv-scanner
# Python-based audit tools via uv (shared venvs in ~/.local/bin)
RUN uv tool install ` + mustPyPISpec("semgrep") + ` \
 && uv tool install ` + mustPyPISpec("bandit") + ` \
 && uv tool install ` + mustPyPISpec("pip-audit") + ` \
 && uv tool install ` + mustPyPISpec("detect-secrets") + ` \
 && uv tool install ` + mustPyPISpec("checkov"),
	},
	{
		ID:          "codex-cli",
		Name:        "OpenAI Codex CLI",
		Description: "Codex binary for cross-model code review (used by /planning:exec).",
		SizeMB:      30,
		Deps:        []string{"node"},
		Dockerfile:  `RUN npm install -g ` + mustNPMSpec("@openai/codex") + ` && codex --version`,
	},
	{
		ID:          "ralphex",
		Name:        "ralphex",
		Description: "Autonomous coding loop — executes implementation plans task-by-task in fresh sessions.",
		SizeMB:      20,
		// Download verified against a hardcoded checksum (see
		// internal/pinned) before extraction — previously a plain
		// curl-to-tarball with no integrity check, the same shape as
		// trivy's pre-fix install above.
		Dockerfile: `RUN ` + mustFetchVerifyBlock("ralphex", "amd64", "arm64", "/tmp/ralphex.tar.gz") + `    tar -xzf /tmp/ralphex.tar.gz -C /tmp ralphex && mv /tmp/ralphex /usr/local/bin/ && chmod +x /usr/local/bin/ralphex && rm /tmp/ralphex.tar.gz && \
    ralphex --version`,
	},
	{
		ID:          "aider",
		Name:        "aider AI pair programming",
		Description: "aider-chat via uv tool install. Opt-in — not part of any default profile.",
		SizeMB:      80,
		Deps:        []string{"python"},
		Dockerfile:  `RUN uv tool install ` + mustPyPISpec("aider-chat"),
	},
}

// indexByID lets ByID / IsKnown / Resolve avoid linear scans.
var indexByID = func() map[string]Feature {
	m := make(map[string]Feature, len(Registry))
	for _, f := range Registry {
		m[f.ID] = f
	}
	return m
}()

// ByID returns the feature with the given ID. The bool is false when the ID
// is unknown — callers should treat that as a user error and surface the
// list of valid IDs.
func ByID(id string) (Feature, bool) {
	f, ok := indexByID[id]
	return f, ok
}

// IsKnown reports whether id is a registered feature.
func IsKnown(id string) bool {
	_, ok := indexByID[id]
	return ok
}

// IDs returns all known feature IDs in Registry order.
func IDs() []string {
	out := make([]string, len(Registry))
	for i, f := range Registry {
		out[i] = f.ID
	}
	return out
}

// ResolveResult holds the outcome of dependency resolution. AutoEnabled is
// the subset of Enabled that was implicitly turned on to satisfy a dep,
// suitable for emitting a "feature X required Y, auto-enabling" warning.
type ResolveResult struct {
	Enabled     []string // final enabled set, in Registry order
	AutoEnabled []string // IDs implicitly enabled to satisfy deps, sorted
}

// Resolve computes the final feature set from a profile's initial features
// plus user `with` additions, minus `no` removals, transitively pulling in
// any missing deps. Missing deps are auto-enabled with the AutoEnabled
// signal so the caller can warn.
//
// Conflict policy: when `--no=X --with=Y` and Y depends on X, X gets
// auto-re-enabled — auto-enabling deps is more user-friendly than
// failing. To truly disable X, the user must also pass `--no=Y`.
//
// The returned Enabled list is sorted by Registry order — so dependencies
// always emit before their dependents in the generated Dockerfile.
//
// Returns an error if any ID in initial/with/no is unknown.
func Resolve(initial, with, no []string) (ResolveResult, error) {
	// Validate all IDs up front so we can fail fast with a clear message.
	for _, set := range []struct {
		name string
		ids  []string
	}{
		{"initial", initial},
		{"with", with},
		{"no", no},
	} {
		for _, id := range set.ids {
			if !IsKnown(id) {
				return ResolveResult{}, fmt.Errorf("unknown feature %q in %s (valid: %v)",
					id, set.name, IDs())
			}
		}
	}

	// Apply user choices: start from initial, add `with`, remove `no`.
	enabled := make(map[string]bool, len(initial))
	for _, id := range initial {
		enabled[id] = true
	}
	for _, id := range with {
		enabled[id] = true
	}
	for _, id := range no {
		delete(enabled, id)
	}

	// Transitive dep resolution. We iterate until nothing new gets added,
	// because a dep may itself have deps. Track which IDs were auto-enabled
	// (i.e., not in the post-with/no set but pulled in by a dep walk).
	autoSet := make(map[string]bool)
	for {
		changed := false
		for id := range enabled {
			f := indexByID[id] // safe: validated above
			for _, dep := range f.Deps {
				if !enabled[dep] {
					enabled[dep] = true
					autoSet[dep] = true
					changed = true
				}
			}
		}
		if !changed {
			break
		}
	}

	// Emit in Registry order so dependencies always come before dependents
	// in the resulting list. The generator relies on this for deterministic,
	// dep-friendly Dockerfile output.
	var enabledOrdered []string
	for _, f := range Registry {
		if enabled[f.ID] {
			enabledOrdered = append(enabledOrdered, f.ID)
		}
	}

	return ResolveResult{
		Enabled:     enabledOrdered,
		AutoEnabled: sortedKeys(autoSet),
	}, nil
}

// sortedKeys returns the keys of m sorted lexicographically.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
