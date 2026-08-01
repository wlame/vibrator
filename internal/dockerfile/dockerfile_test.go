package dockerfile_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	vibrator "github.com/wlame/vibrator"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/feature"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/pinned"
	"github.com/wlame/vibrator/internal/profile"
)

// updateGolden lets `go test -update` rewrite the expected golden files
// after a deliberate change. Off by default; keep CI green.
var updateGolden = flag.Bool("update", false, "rewrite golden files instead of comparing")

// helper: load N features by ID in Registry order.
func feats(t *testing.T, ids ...string) []feature.Feature {
	t.Helper()
	out := make([]feature.Feature, 0, len(ids))
	for _, id := range ids {
		f, ok := feature.ByID(id)
		if !ok {
			t.Fatalf("feature %q not in registry", id)
		}
		out = append(out, f)
	}
	return out
}

// helper: resolve a harness by ID or fail the test.
func hrn(t *testing.T, id string) harness.Harness {
	t.Helper()
	h, ok := harness.ByID(id)
	if !ok {
		t.Fatalf("harness %q not registered", id)
	}
	return h
}

func TestGenerate_RejectsUnknownShell(t *testing.T) {
	_, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "tcsh",
	})
	if err == nil {
		t.Errorf("expected error for unsupported shell, got nil")
	}
}

func TestGenerate_RejectsMissingHarness(t *testing.T) {
	_, err := dockerfile.Generate(dockerfile.Spec{Shell: "zsh"})
	if err == nil {
		t.Errorf("expected error for missing harness, got nil")
	}
}

func TestGenerate_Deterministic(t *testing.T) {
	spec := dockerfile.Spec{
		Harness:  hrn(t, "claude-code"),
		Profile:  "minimal",
		Shell:    "zsh",
		HostUID:  1000,
		HostGID:  1000,
		Username: "vibrate",
	}

	a, err := dockerfile.Generate(spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	b, err := dockerfile.Generate(spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if string(a) != string(b) {
		t.Errorf("two Generate calls with the same spec produced different output")
	}
}

func TestGenerate_ContainsExpectedSections(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Profile: "full",
		Shell:   "zsh",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)

	mustContain(t, s, "FROM ubuntu:24.04 AS base")
	mustContain(t, s, "FROM base AS features")
	mustContain(t, s, "FROM features AS harness")
	mustContain(t, s, "FROM harness AS extensions")
	mustContain(t, s, "FROM extensions AS runtime")
	mustContain(t, s, "downloads.claude.ai/claude-code-releases")
	mustContain(t, s, "sha256sum -c -")
	mustContain(t, s, "CMD [\"/usr/local/bin/claude-exec\", \"/bin/zsh\"]")
	mustContain(t, s, "LABEL vibrator.harness=\"claude-code\"")
	// htop, the docker CLI, and the latest git are baked into the base for
	// EVERY image.
	mustContain(t, s, "htop")
	mustContain(t, s, "docker-ce-cli")
	mustContain(t, s, "ppa:git-core/ppa")
}

func TestGenerate_ShellAffectsCMDAndUserShell(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		t.Run(sh, func(t *testing.T) {
			out, err := dockerfile.Generate(dockerfile.Spec{
				Harness: hrn(t, "claude-code"),
				Shell:   sh,
			})
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			mustContain(t, string(out), "CMD [\"/usr/local/bin/claude-exec\", \"/bin/"+sh+"\"]")
			mustContain(t, string(out), "useradd -m -s /bin/"+sh)
		})
	}
}

// Regression: USER switch + WORKDIR must happen BEFORE the harness stage
// so claude (Stage 3) and extension entries (Stage 4) install into the
// unprivileged user's home, not /root. Failure mode if this drifts:
// `claude: permission denied` after build, plugins invisible to the user.
func TestGenerate_UserCreationHappensBeforeHarnessStage(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
		Profile: "backend",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)

	userIdx := strings.Index(s, "USER ${USERNAME}")
	harnessIdx := strings.Index(s, "FROM features AS harness")
	if userIdx < 0 || harnessIdx < 0 {
		t.Fatalf("missing markers: userIdx=%d harnessIdx=%d in:\n%s", userIdx, harnessIdx, s)
	}
	if userIdx > harnessIdx {
		t.Errorf("USER switch (idx=%d) must precede harness stage (idx=%d) — "+
			"otherwise claude installs as root and is unreachable from the user.",
			userIdx, harnessIdx)
	}
}

// Regression: shell rc files for all three shells must be COPY'd into
// /etc/skel/ regardless of which shell is the default, so:
//   - useradd -m later copies them into the unprivileged user's home
//   - any shell invocation (bash, zsh, fish) gets the vibrator PS1 +
//     aliases + welcome banner
//   - zsh-newuser-install never fires (an empty .zshrc would suffice;
//     a real one is strictly better)
//
// Plus the welcome banner script must be installed in a stable
// system-wide location so each rc file can source it.
func TestGenerate_AllShellRcFilesAreCopiedRegardlessOfDefault(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		t.Run("default="+sh, func(t *testing.T) {
			out, err := dockerfile.Generate(dockerfile.Spec{
				Harness: hrn(t, "claude-code"),
				Shell:   sh,
			})
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			s := string(out)
			// Each rc file lands in /etc/skel/.
			mustContain(t, s, "COPY shells/bashrc /etc/skel/.bashrc")
			mustContain(t, s, "COPY shells/zshrc /etc/skel/.zshrc")
			mustContain(t, s, "COPY shells/config.fish /etc/skel/.config/fish/config.fish")
			// Welcome banner lands in a stable system-wide location.
			mustContain(t, s, "COPY scripts/welcome.sh /opt/vibrator/welcome.sh")
		})
	}
}

// Regression: install-destination ENVs set in Stages 1-2 (as root,
// pointing at system paths) MUST be overridden after the USER switch
// to point at user-writable paths. Otherwise extension installs in
// Stage 4 hit EACCES on /usr/local/* paths. Failure mode is silent
// until an extension actually tries to install a tool that respects
// the env var.
//
// Concretely today: UV_TOOL_BIN_DIR is set to /usr/local/bin in Stage 1
// (correct for root-stage uv tool installs in audit-toolkit feature)
// and MUST be re-set to a user path after USER switch (so a
// 'uv tool install' in an extension at Stage 4 doesn't fail). Same
// shape for NPM_CONFIG_PREFIX.
//
// If you add a new install-direction ENV to Stage 1 without an override
// here, extension installs that depend on that tool will break. Document
// it in the INVARIANT block in writeUserCreation and extend this test.
func TestGenerate_InstallEnvsOverriddenAtUserSwitch(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)

	userIdx := strings.Index(s, "USER ${USERNAME}")
	if userIdx < 0 {
		t.Fatalf("USER switch not found in generated Dockerfile")
	}
	postUser := s[userIdx:]

	requiredOverrides := []struct {
		envName  string
		userHome string
	}{
		{"NPM_CONFIG_PREFIX", "/home/${USERNAME}/.npm-global"},
		{"UV_TOOL_BIN_DIR", "/home/${USERNAME}/.local/bin"},
	}
	for _, want := range requiredOverrides {
		needle := "ENV " + want.envName + "=" + want.userHome
		if !strings.Contains(postUser, needle) {
			t.Errorf("missing post-USER override: %q\n"+
				"Without this, any extension that uses the corresponding tool "+
				"will fail with EACCES when writing to its system path.",
				needle)
		}
	}
}

// Regression: the welcome banner reads VIBRATOR_PROFILE / FEATURES_LIST /
// EXTENSIONS_LIST from the container's env at runtime — these must be set
// as ENV (not just LABEL) so they're visible to /bin/sh.
func TestGenerate_VariantMetadataIsEmittedAsEnv(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
		Profile: "backend",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	mustContain(t, s, `ENV VIBRATOR_PROFILE="backend"`)
	// FEATURES_LIST is emitted even when empty (consistent shape for
	// banner scripts) — value will be "" but the key is present.
	mustContain(t, s, "ENV VIBRATOR_FEATURES_LIST=")
	mustContain(t, s, "ENV VIBRATOR_EXTENSIONS_LIST=")
}

func TestGenerate_FeaturesEmitInGivenOrder(t *testing.T) {
	// feat list is the dep-resolved Registry-order slice. Generator must
	// preserve that order so deps emit before dependents.
	spec := dockerfile.Spec{
		Harness:  hrn(t, "claude-code"),
		Profile:  "full",
		Shell:    "zsh",
		Features: feats(t, "node", "playwright"),
	}
	out, err := dockerfile.Generate(spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	nodeIdx := strings.Index(s, "# --- feature: node")
	pwIdx := strings.Index(s, "# --- feature: playwright")
	if nodeIdx < 0 || pwIdx < 0 {
		t.Fatalf("missing feature banners in output:\n%s", s)
	}
	if nodeIdx > pwIdx {
		t.Errorf("node banner should precede playwright banner: node@%d pw@%d", nodeIdx, pwIdx)
	}
}

func TestGenerate_NoFeaturesProducesEmptyFeaturesStage(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Profile: "minimal",
		Shell:   "bash",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	mustContain(t, string(out), "(no features enabled — minimal profile)")
}

func TestGenerate_ExtensionsEmitAlphabetically(t *testing.T) {
	// Pass two extension entries in non-alphabetical order; the generator
	// should still emit them sorted by ID.
	entries := []*extensions.Entry{
		{Harness: "claude-code", ID: "zebra", Kind: extensions.KindPlugin, Install: "RUN echo zebra"},
		{Harness: "claude-code", ID: "alpha", Kind: extensions.KindPlugin, Install: "RUN echo alpha"},
	}
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness:    hrn(t, "claude-code"),
		Profile:    "full",
		Shell:      "zsh",
		Extensions: entries,
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	alphaIdx := strings.Index(s, "# --- extensions/claude-code/alpha")
	zebraIdx := strings.Index(s, "# --- extensions/claude-code/zebra")
	if alphaIdx < 0 || zebraIdx < 0 {
		t.Fatalf("missing extensions banners:\n%s", s)
	}
	if alphaIdx > zebraIdx {
		t.Errorf("alpha should precede zebra in output (got alpha@%d zebra@%d)",
			alphaIdx, zebraIdx)
	}
}

func TestGenerate_HeaderIncludesReproductionCommand(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness:  hrn(t, "claude-code"),
		Profile:  "backend",
		Shell:    "zsh",
		Features: feats(t, "python", "go"),
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	mustContain(t, string(out), "# Reproduce this Dockerfile with:")
	mustContain(t, string(out), "vibrate build-dockerfile")
	mustContain(t, string(out), "--harness=claude-code")
	mustContain(t, string(out), "--profile=backend")
	mustContain(t, string(out), "--shell=zsh")
}

// --- Golden file tests ---

func TestGolden(t *testing.T) {
	cases := []struct {
		name     string
		spec     dockerfile.Spec
		filename string
	}{
		{
			name: "minimal-claude-code-bash",
			spec: dockerfile.Spec{
				Harness:         hrn(t, "claude-code"),
				Profile:         "minimal",
				Shell:           "bash",
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "minimal-claude-code-bash.dockerfile",
		},
		{
			name: "backend-codex-zsh",
			spec: dockerfile.Spec{
				Harness:         hrn(t, "codex"),
				Profile:         "backend",
				Shell:           "zsh",
				Features:        feats(t, "python", "go", "node", "postgres-client", "gh", "gopls-lsp", "pyright-lsp", "ralphex"),
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "backend-codex-zsh.dockerfile",
		},
		{
			// Plain minimal/zsh variant — no extra features. Confirms the
			// always-on base substrate (docker client, htop, …) is present
			// even on the leanest image; docker is no longer a feature.
			name: "minimal-claude-code-zsh",
			spec: dockerfile.Spec{
				Harness:         hrn(t, "claude-code"),
				Profile:         "minimal",
				Shell:           "zsh",
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "minimal-claude-code-zsh.dockerfile",
		},
		{
			name: "full-claude-code-with-extensions",
			spec: dockerfile.Spec{
				Harness:  hrn(t, "claude-code"),
				Profile:  "full",
				Shell:    "fish",
				Features: feats(t, "python", "node", "ralphex"),
				Extensions: []*extensions.Entry{
					{Harness: "claude-code", ID: "context7", Kind: extensions.KindMCP,
						Source:  "https://github.com/upstash/context7",
						Install: "claude mcp add context7 --scope user --transport http https://mcp.context7.com/mcp"},
					{Harness: "claude-code", ID: "sequential-thinking", Kind: extensions.KindMCP,
						Source:  "https://github.com/modelcontextprotocol/servers",
						Install: "npm install -g @modelcontextprotocol/server-sequential-thinking\nclaude mcp add sequential-thinking --scope user --transport stdio -- mcp-server-sequential-thinking"},
				},
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "full-claude-code-with-extensions.dockerfile",
		},
		{
			// OpenCode installs from a pinned GitHub Releases tarball
			// (multi-line RUN). Golden guards against the generator
			// mangling that fragment.
			name: "frontend-opencode-bash",
			spec: dockerfile.Spec{
				Harness:         hrn(t, "opencode"),
				Profile:         "frontend",
				Shell:           "bash",
				Features:        feats(t, "node", "playwright", "typescript-lsp"),
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "frontend-opencode-bash.dockerfile",
		},
		{
			// Pi installs via npm and verifies `pi --version` (no
			// `|| true`). Golden guards the harness fragment.
			name: "minimal-pi-zsh",
			spec: dockerfile.Spec{
				Harness:         hrn(t, "pi"),
				Profile:         "minimal",
				Shell:           "zsh",
				Features:        feats(t, "node"),
				HostUID:         1000,
				HostGID:         1000,
				Username:        "vibrate",
				VibratorVersion: "test-1.0",
			},
			filename: "minimal-pi-zsh.dockerfile",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dockerfile.Generate(tc.spec)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			goldPath := filepath.Join("testdata", "golden", tc.filename)

			if *updateGolden {
				if err := os.MkdirAll(filepath.Dir(goldPath), 0o755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				if err := os.WriteFile(goldPath, got, 0o644); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				return
			}

			want, err := os.ReadFile(goldPath)
			if err != nil {
				t.Fatalf("ReadFile %s: %v (run `go test -update` to create)", goldPath, err)
			}
			if string(got) != string(want) {
				t.Errorf("Dockerfile diverges from golden — rerun with -update if change is intentional.\n"+
					"--- got ---\n%s\n--- want ---\n%s", got, want)
			}
		})
	}
}

// Every generated Dockerfile must verify what it downloads. This is the
// regression test for SEC-01/SEC-02: a `curl | bash` or an unverified
// tarball anywhere in the generated output fails the build.
//
// Profile alone doesn't gate any output — Spec.Features does (see
// writeFeaturesStage's `len(spec.Features) == 0` check) — so this must
// resolve each profile's actual feature set via profile.Resolve and pass
// the result as Spec.Features. A spec with Profile set but Features left
// nil silently generates a Dockerfile with NO feature blocks at all,
// which made an earlier version of this test pass green while
// audit-toolkit's trufflehog install (only reachable through the
// backend/full profiles) piped an unverified script to a shell.
func TestGeneratedDockerfileVerifiesEveryDownload(t *testing.T) {
	for _, p := range profile.All {
		result, err := p.Resolve(nil, nil)
		if err != nil {
			t.Fatalf("profile %s: Resolve: %v", p.ID, err)
		}
		features := make([]feature.Feature, 0, len(result.Enabled))
		for _, id := range result.Enabled {
			f, ok := feature.ByID(id)
			if !ok {
				t.Fatalf("profile %s: resolved feature %q not in the feature registry", p.ID, id)
			}
			features = append(features, f)
		}

		for _, h := range harness.All() {
			spec := dockerfile.Spec{
				Harness:  h,
				Shell:    "zsh",
				Profile:  p.ID,
				Features: features,
			}
			out, err := dockerfile.Generate(spec)
			if err != nil {
				t.Fatalf("Generate(%s, profile=%s): %v", h.ID(), p.ID, err)
			}
			got := string(out)

			for _, line := range strings.Split(got, "\n") {
				if linePipesToShell(line) {
					t.Errorf("%s/%s: generated Dockerfile pipes a downloaded script to a shell: %s",
						h.ID(), p.ID, strings.TrimSpace(line))
				}
				if unpinned := npmInstallUnpinnedPackages(line); len(unpinned) > 0 {
					t.Errorf("%s/%s: npm install with no pinned version (%s): %s",
						h.ID(), p.ID, strings.Join(unpinned, ", "), strings.TrimSpace(line))
				}
			}

			assertEveryDownloadIsVerified(t, h.ID()+"/"+p.ID, got)
		}
	}
}

// TestExtensionDownloadsAreVerified closes the gap
// TestGeneratedDockerfileVerifiesEveryDownload leaves open: that test's
// Spec never sets Extensions, so Stage 4 (extension install snippets —
// plain shell from extensions/<harness>/<id>.md, not templated through
// internal/pinned like Stages 2-3) is never inspected by any test. A
// download-verification bug in an extension's `install:` field — a
// `curl | sh`, or a `curl -o file` with no checksum — passed every test
// in the tree.
//
// This loads the REAL shipped catalogue (extensions.LoadAll against the
// embedded vibrator.ExtensionsFS, not synthetic Entry literals) and
// generates one Dockerfile per harness with every one of that harness's
// extensions selected at once, then runs the same
// linePipesToShell / assertEveryDownloadIsVerified checks Stage
// 2-3 already gets. Any extension added later with an unverified
// download fails this test the same way a bad feature or harness install
// would.
func TestExtensionDownloadsAreVerified(t *testing.T) {
	all, err := extensions.LoadAll(vibrator.ExtensionsFS)
	if err != nil {
		t.Fatalf("extensions.LoadAll: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("extensions.LoadAll returned no entries — catalogue failed to load")
	}

	for _, h := range harness.All() {
		entries, err := extensions.LoadForHarness(vibrator.ExtensionsFS, h.ID())
		if err != nil {
			t.Fatalf("LoadForHarness(%s): %v", h.ID(), err)
		}
		if len(entries) == 0 {
			continue
		}

		spec := dockerfile.Spec{
			Harness:    h,
			Shell:      "zsh",
			Profile:    "full",
			Extensions: entries,
		}
		out, err := dockerfile.Generate(spec)
		if err != nil {
			t.Fatalf("Generate(%s, all extensions): %v", h.ID(), err)
		}
		got := string(out)

		for _, line := range strings.Split(got, "\n") {
			if linePipesToShell(line) {
				t.Errorf("%s/extensions: generated Dockerfile pipes a downloaded script to a shell: %s",
					h.ID(), strings.TrimSpace(line))
			}
		}
		assertEveryDownloadIsVerified(t, h.ID()+"/extensions", got)
	}
}

// exemptDownloadURLs are the two apt GPG-keyring fetches (Docker's and
// GitHub CLI's official apt repos): trust-on-first-use is the vendor
// -documented pattern for both — apt itself verifies every package it
// subsequently installs against the fetched key, so hardcoding a checksum
// for the key bytes would only move the trust problem one step earlier
// without adding real protection. Exempted by exact URL match, not a broad
// "contains gpg" rule, so a genuinely new unverified download that happens
// to mention "gpg" still fails loudly.
var exemptDownloadURLs = []string{
	"https://download.docker.com/linux/ubuntu/gpg",
	"https://cli.github.com/packages/githubcli-archive-keyring.gpg",
}

// assertEveryDownloadIsVerified is the assertion
// TestGeneratedDockerfileVerifiesEveryDownload was missing: the existing
// checks only rule out a downloaded script being piped straight into a
// shell and an unpinned `npm install -g`. Neither one notices a `curl ... -o
// file.tar.gz && tar -xzf ...` with no `sha256sum -c` anywhere — exactly the
// shape trivy's install took in internal/feature/feature.go, and exactly
// why it survived Task 5's original SEC-01/SEC-02 cleanup untouched.
//
// Walks every RUN instruction in the generated Dockerfile (both the
// ordinary backslash-continued form and the heredoc form extensions use)
// and requires that any RUN block containing a real curl/wget invocation —
// not merely a mention of the words in an apt package list — also contains
// `sha256sum -c` somewhere in that same block, unless every download in the
// block is one of the two apt-keyring exemptions above.
func assertEveryDownloadIsVerified(t *testing.T, label, dockerfile string) {
	t.Helper()
	for _, block := range extractRunBlocks(dockerfile) {
		var invocations []string
		for _, line := range strings.Split(block, "\n") {
			if !invokesDownloadTool(line) || isExemptDownloadLine(line) {
				continue
			}
			invocations = append(invocations, strings.TrimSpace(line))
		}
		if len(invocations) == 0 || strings.Contains(block, "sha256sum -c") {
			continue
		}
		// Report the whole block, not just the matched curl/wget line: the
		// invocation line alone (e.g. "curl -fsSL --retry 3 --retry-delay
		// 5 \") rarely names what's being fetched — the URL and -o
		// destination live on the following continuation lines. Printing
		// the block lets a reader (or CI log) identify the offending
		// download by its filename/URL at a glance.
		t.Errorf("%s: unverified download — RUN block invokes curl/wget (%s) with no "+
			"`sha256sum -c` anywhere in the block:\n%s", label, strings.Join(invocations, "; "), block)
	}
}

// extractRunBlocks splits a generated Dockerfile into its individual RUN
// instructions, each as the verbatim multi-line text of that instruction
// (so callers can search within "the same RUN block"). Handles both forms
// the generator emits:
//   - backslash-continued: a RUN line and every subsequent line ending in
//     `\`, up to and including the first line that doesn't;
//   - heredoc: `RUN <<'DELIM'` through the line that is exactly `DELIM`
//     (used by writeExtensions for extension install scripts).
//
// Non-RUN lines (COPY, ENV, comments, ...) are simply skipped — this test
// only cares about what happens inside a RUN.
func extractRunBlocks(dockerfile string) []string {
	lines := strings.Split(dockerfile, "\n")
	var blocks []string
	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed != "RUN" && !strings.HasPrefix(trimmed, "RUN ") && !strings.HasPrefix(trimmed, "RUN<<") {
			i++
			continue
		}

		if delim, ok := heredocDelimiter(trimmed); ok {
			block := []string{lines[i]}
			i++
			for i < len(lines) {
				block = append(block, lines[i])
				done := strings.TrimSpace(lines[i]) == delim
				i++
				if done {
					break
				}
			}
			blocks = append(blocks, strings.Join(block, "\n"))
			continue
		}

		block := []string{lines[i]}
		for strings.HasSuffix(strings.TrimRight(lines[i], " \t"), `\`) && i+1 < len(lines) {
			i++
			block = append(block, lines[i])
		}
		i++
		blocks = append(blocks, strings.Join(block, "\n"))
	}
	return blocks
}

// heredocDelimiter reports whether a (trimmed) RUN line opens a heredoc —
// `RUN <<'DELIM'` or `RUN <<DELIM` — and if so returns DELIM with any
// quoting stripped.
func heredocDelimiter(trimmedRunLine string) (string, bool) {
	rest := strings.TrimSpace(strings.TrimPrefix(trimmedRunLine, "RUN"))
	if !strings.HasPrefix(rest, "<<") {
		return "", false
	}
	delim := strings.Trim(strings.TrimPrefix(rest, "<<"), `'"`)
	delim = strings.TrimSpace(delim)
	return delim, delim != ""
}

// invokesDownloadTool reports whether line actually *runs* curl or wget, as
// opposed to merely mentioning the word — e.g. the base stage's
// `ca-certificates curl wget \` apt package list, which must NOT count.
// A line invokes one of them when, after splitting on the shell operators
// that can chain commands together on one Dockerfile line (&&, ||, |, ;),
// some segment's leading word is exactly "curl" or "wget".
func invokesDownloadTool(line string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(line), "RUN ")
	for _, segment := range splitShellSegments(trimmed) {
		segment = strings.TrimSpace(segment)
		if hasLeadingWord(segment, "curl") || hasLeadingWord(segment, "wget") {
			return true
		}
	}
	return false
}

// splitShellSegments splits a shell line on the operators that chain
// separate commands together (&&, ||, |, ;). It's intentionally crude —
// good enough for this generator's own output, not a general shell parser.
func splitShellSegments(s string) []string {
	replacer := strings.NewReplacer("&&", "\x00", "||", "\x00", "|", "\x00", ";", "\x00")
	return strings.Split(replacer.Replace(s), "\x00")
}

// hasLeadingWord reports whether s starts with word as a whole token (not
// as a prefix of a longer word, e.g. "curl" must not match "curl-config").
func hasLeadingWord(s, word string) bool {
	if !strings.HasPrefix(s, word) {
		return false
	}
	rest := s[len(word):]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t'
}

// npmInstallUnpinnedPackages returns every package argument on an `npm
// install -g ...` shell segment of line that lacks an explicit pinned
// version — no "@version" at all (`npm install -g foo`), or an explicit
// "@latest". Scoped packages ("@scope/name") have their leading "@"
// stripped first, since that "@" names the scope, not a version pin —
// naively looking for the last "@" without doing this would treat
// "@openai/codex" (no version) as if "openai" were a version.
//
// Operates per shell segment (splitShellSegments), not the whole line, so
// a chained command on the same line (`npm install -g X@1.0.0 && codex
// --version`) or a line-continuation backslash isn't itself mistaken for
// an unpinned package argument.
func npmInstallUnpinnedPackages(line string) []string {
	const marker = "npm install -g"
	trimmedLine := strings.TrimSpace(line)
	if strings.HasPrefix(trimmedLine, "#") {
		return nil // a comment merely mentioning the phrase (e.g. documenting an ENV), not a real invocation
	}
	var unpinned []string
	for _, segment := range splitShellSegments(strings.TrimPrefix(trimmedLine, "RUN ")) {
		idx := strings.Index(segment, marker)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(segment[idx+len(marker):])
		rest = strings.TrimSpace(strings.TrimSuffix(rest, `\`))
		for _, tok := range strings.Fields(rest) {
			if strings.HasPrefix(tok, "-") {
				continue // an npm flag (-g already consumed by marker), not a package arg
			}
			name := tok
			if strings.HasPrefix(name, "@") {
				if slash := strings.Index(name, "/"); slash >= 0 {
					name = name[slash+1:]
				}
			}
			at := strings.LastIndex(name, "@")
			if at < 0 || name[at+1:] == "" || name[at+1:] == "latest" {
				unpinned = append(unpinned, tok)
			}
		}
	}
	return unpinned
}

// isExemptDownloadLine reports whether line's download target is one of
// exemptDownloadURLs.
func isExemptDownloadLine(line string) bool {
	for _, u := range exemptDownloadURLs {
		if strings.Contains(line, u) {
			return true
		}
	}
	return false
}

// linePipesToShell reports whether a single line contains a `| bash` or
// `| sh` pipeline — a downloaded script executed unverified.
//
// A plain strings.Contains(line, "| sh") false-positives on the very fix
// this test guards: `echo "$SUM  file" | sha256sum -c -` legitimately
// contains "sh" as a substring of "sha256sum". Tokenizing the line and
// requiring "sh"/"bash" to be a standalone word right after a "|" token
// avoids that collision while still catching `| sh -s -- ...` (the
// trufflehog-style pattern) and `| bash`.
func linePipesToShell(line string) bool {
	fields := strings.Fields(line)
	for i, tok := range fields {
		if tok != "|" || i+1 >= len(fields) {
			continue
		}
		if next := fields[i+1]; next == "sh" || next == "bash" {
			return true
		}
	}
	return false
}

func mustContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Errorf("output missing %q\n--- output ---\n%s", needle, haystack)
	}
}

// TestGenerate_EmitsVibratorHarnessEnv asserts the runtime stage sets
// VIBRATOR_HARNESS — claude-exec.sh reads this env to filter the
// integration manifest at session-start time.
func TestGenerate_EmitsVibratorHarnessEnv(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
		Profile: "minimal",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	mustContain(t, string(out), `ENV VIBRATOR_HARNESS="claude-code"`)
}

// /etc/vibrator holds the build-ID marker that `vibrate variants` and
// manual debugging read. The mkdir must survive even though nothing else
// is COPYed into that directory any more.
func TestGenerate_CreatesVibratorEtcDir(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
		Profile: "minimal",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	mustContain(t, s, "RUN mkdir -p /etc/vibrator")
	mustContain(t, s, "/etc/vibrator/build")
}

// TestGenerate_BakesYoloEnv pins the two build-time defaults that drive the
// in-container shell alias: VIBRATOR_LAUNCH_BIN (the harness's own binary,
// from LaunchCommand()[0]) and VIBRATOR_YOLO_ARGS (the harness's joined
// PermissionBypassArgs). Baking both from the harness interface — rather
// than hardcoding "claude --dangerously-skip-permissions" in the shell rc
// templates — is what lets the alias and the direct-launch argv
// (internal/containerctl's ResolveLaunchCmd) share a single source of
// truth and never diverge.
func TestGenerate_BakesYoloEnv(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "claude-code"),
		Shell:   "zsh",
		Profile: "minimal",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	mustContain(t, s, `ENV VIBRATOR_LAUNCH_BIN="claude"`)
	mustContain(t, s, `ENV VIBRATOR_YOLO_ARGS="--dangerously-skip-permissions"`)
}

// TestGenerate_BakesYoloEnvEmptyForNoBypassHarness covers a harness with no
// PermissionBypassArgs (opencode returns nil): VIBRATOR_YOLO_ARGS must bake
// as an empty string so the shell alias stays suppressed by default, rather
// than the ENV line being omitted entirely (which would leave the shell
// variable unset instead of empty — a subtly different condition the rc
// templates key off of with `-n "$VIBRATOR_YOLO_ARGS"`).
func TestGenerate_BakesYoloEnvEmptyForNoBypassHarness(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{
		Harness: hrn(t, "opencode"),
		Shell:   "zsh",
		Profile: "minimal",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(out)
	mustContain(t, s, `ENV VIBRATOR_LAUNCH_BIN="opencode"`)
	mustContain(t, s, `ENV VIBRATOR_YOLO_ARGS=""`)
}

// TestGenerate_CodexBakedMCPSnapshot pins the codex-only snapshot step that
// captures the MCP servers extensions baked into ~/.codex/config.toml, as
// replayable JSON. Without it, the runtime materializer has nothing to
// replay once the host config mount shadows the baked config.toml. Other
// harnesses have no equivalent config to snapshot, so the line must not
// appear for them.
func TestGenerate_CodexBakedMCPSnapshot(t *testing.T) {
	codexSpec := dockerfile.Spec{Harness: hrn(t, "codex"), Shell: "zsh", Profile: "backend"}
	out, err := dockerfile.Generate(codexSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), ".vibrator-codex-baked-mcp.json") {
		t.Error("codex Dockerfile missing the baked-MCP snapshot step")
	}

	claudeSpec := dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"}
	cout, err := dockerfile.Generate(claudeSpec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), ".vibrator-codex-baked-mcp.json") {
		t.Error("non-codex Dockerfile should not contain the codex snapshot step")
	}
}

// TestGenerate_CodexMaterializeCopy pins the codex-only COPY of
// codex-materialize.sh (the runtime script that reconciles the host
// config.host.toml sidecar with vibrator's baked MCP servers). Other
// harnesses have no codex config to materialize, so the COPY must not
// appear for them.
func TestGenerate_CodexMaterializeCopy(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "codex"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "codex-materialize") {
		t.Error("codex Dockerfile missing the materializer COPY")
	}

	cout, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), "codex-materialize") {
		t.Error("non-codex Dockerfile should not COPY the codex materializer")
	}
}

// TestGenerate_OpencodeLiveReleasePin pins the opencode download source to
// the canonical anomalyco/opencode repo and a release that still exists.
// The original sst/opencode v0.5.0 tag was deleted when the project moved,
// so images pinned to it fail to build with a curl 404.
func TestGenerate_OpencodeLiveReleasePin(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "opencode"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `OPENCODE_VERSION="1.17.18"`) {
		t.Error("opencode Dockerfile not pinned to 1.17.18")
	}
	if !strings.Contains(s, "github.com/anomalyco/opencode/releases/download") {
		t.Error("opencode Dockerfile should download from the canonical anomalyco/opencode repo")
	}
	if !strings.Contains(s, `OC_ARCH="x64"`) || !strings.Contains(s, `OC_ARCH="arm64"`) {
		t.Error("opencode Dockerfile missing the x64/arm64 asset-arch mapping")
	}
	// NOTE: don't assert on bare "x86_64"/"aarch64" — the base stage's
	// ripgrep install legitimately uses those triples in every Dockerfile.
	if strings.Contains(s, "sst/opencode") || strings.Contains(s, `OC_ARCH="x86_64"`) || strings.Contains(s, `OC_ARCH="aarch64"`) {
		t.Error("opencode Dockerfile still references the dead sst/opencode release naming")
	}
}

// TestGenerate_OpencodeBakedConfigSnapshot pins the opencode-only snapshot
// step that copies the pristine baked ~/.config/opencode directory (MCPs in
// config.json plus agent/, themes/, tui.json baked by extensions) aside for
// the runtime materializer. Without it the materializer has no deterministic
// merge base once the host sidecar seeds the container config. Other
// harnesses must not carry the line.
func TestGenerate_OpencodeBakedConfigSnapshot(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "opencode"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), ".vibrator-opencode-baked") {
		t.Error("opencode Dockerfile missing the baked-config snapshot step")
	}

	cout, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), ".vibrator-opencode-baked") {
		t.Error("non-opencode Dockerfile should not contain the opencode snapshot step")
	}
}

// TestGenerate_OpencodeMaterializeCopy pins the opencode-only COPY of
// opencode-materialize.sh (the runtime script that reconciles the host
// .config/opencode.host sidecar dir with the baked extension artifacts).
// Other harnesses have no opencode config to materialize, so the COPY must
// not appear for them.
func TestGenerate_OpencodeMaterializeCopy(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "opencode"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "opencode-materialize") {
		t.Error("opencode Dockerfile missing the materializer COPY")
	}

	cout, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), "opencode-materialize") {
		t.Error("non-opencode Dockerfile should not COPY the opencode materializer")
	}
}

// TestGenerate_PiMaintainedPackagePin pins the pi install source to the
// maintained @earendil-works package at a verified release. The legacy
// @mariozechner package froze at 0.73.1 when the project rebranded, so
// images pinned to it silently stop receiving fixes and `vibrate update`
// inside a pi container can never advance.
func TestGenerate_PiMaintainedPackagePin(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "pi"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "@earendil-works/pi-coding-agent@0.80.6") {
		t.Error("pi Dockerfile not pinned to @earendil-works/pi-coding-agent@0.80.6")
	}
	if strings.Contains(s, "@mariozechner/pi-coding-agent") {
		t.Error("pi Dockerfile still references the frozen legacy package")
	}
}

// TestGenerate_PiBakedConfigSnapshot pins the pi-only snapshot step that
// copies the pristine baked ~/.pi tree (agent/mcp.json MCPs, the
// agent/settings.json extension registry, providers/, themes/, prompts/
// baked by extensions) aside for the runtime materializer. Without it the
// materializer has no deterministic merge base once the host sidecar seeds
// the container tree. Other harnesses must not carry the line.
func TestGenerate_PiBakedConfigSnapshot(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "pi"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), ".vibrator-pi-baked") {
		t.Error("pi Dockerfile missing the baked-config snapshot step")
	}

	cout, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), ".vibrator-pi-baked") {
		t.Error("non-pi Dockerfile should not contain the pi snapshot step")
	}
}

// TestGenerate_PiMaterializeCopy pins the pi-only COPY of pi-materialize.sh
// (the runtime script that reconciles the host .pi.host sidecar tree with
// the baked extension artifacts). Other harnesses have no pi config to
// materialize, so the COPY must not appear for them.
func TestGenerate_PiMaterializeCopy(t *testing.T) {
	out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "pi"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "pi-materialize") {
		t.Error("pi Dockerfile missing the materializer COPY")
	}

	cout, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "claude-code"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cout), "pi-materialize") {
		t.Error("non-pi Dockerfile should not COPY the pi materializer")
	}
}

// TestGenerate_CodexStripPinnedModels pins the opt-in build step that
// strips model pins from vendored subagent TOMLs. It must appear ONLY for
// codex specs that set StripPinnedModels — never by default and never for
// other harnesses (the flag is meaningless there today).
func TestGenerate_CodexStripPinnedModels(t *testing.T) {
	on, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "codex"), Shell: "zsh", Profile: "backend", StripPinnedModels: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(on), "model_reasoning_effort") {
		t.Error("codex+strip Dockerfile missing the pin-strip sed step")
	}

	off, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "codex"), Shell: "zsh", Profile: "backend"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(off), "model_reasoning_effort") {
		t.Error("codex without strip must not contain the pin-strip step")
	}

	oc, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, "opencode"), Shell: "zsh", Profile: "backend", StripPinnedModels: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(oc), "model_reasoning_effort") {
		t.Error("non-codex Dockerfile must not contain the pin-strip step even with the flag set")
	}
}

// TestGenerate_JustInBaseStage pins the always-on just install: stage 1 is
// shared by every harness, so the pinned casey/just release line must
// appear in every generated Dockerfile regardless of harness or profile.
//
// The version is read from the pinned table rather than written here as a
// literal. The invariant under test is "every base stage installs just from
// the pinned casey/just release", not "the pin is currently 1.57.0" — so a
// version bump should touch internal/pinned/deps.go and the goldens, and
// leave this test alone.
func TestGenerate_JustInBaseStage(t *testing.T) {
	just, ok := pinned.ByName("just")
	if !ok {
		t.Fatal("just missing from the pinned table")
	}
	for _, id := range []string{"claude-code", "codex", "kimi-code", "opencode", "pi"} {
		t.Run(id, func(t *testing.T) {
			out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, id), Shell: "zsh", Profile: "minimal"})
			if err != nil {
				t.Fatal(err)
			}
			s := string(out)
			if !strings.Contains(s, "just-"+just.Version+"-") {
				t.Errorf("base stage missing the pinned just install (want just-%s-)", just.Version)
			}
			if !strings.Contains(s, "github.com/casey/just/releases/download/"+just.Version+"/") {
				t.Errorf("just must install from the pinned casey/just release %s", just.Version)
			}
		})
	}
}

// TestGenerate_BaseToolCompletions pins the completions block for the
// always-on GitHub-release tools (rg, just): self-generated at build so
// they always match the installed versions, written to all three shells'
// standard lookup dirs. Stage 1 is shared, so every harness gets them.
func TestGenerate_BaseToolCompletions(t *testing.T) {
	targets := []string{
		"/usr/local/share/zsh/site-functions/_rg",
		"/usr/share/bash-completion/completions/rg",
		"/usr/share/fish/vendor_completions.d/rg.fish",
		"/usr/local/share/zsh/site-functions/_just",
		"/usr/share/bash-completion/completions/just",
		"/usr/share/fish/vendor_completions.d/just.fish",
	}
	for _, id := range []string{"claude-code", "codex", "kimi-code", "opencode", "pi"} {
		t.Run(id, func(t *testing.T) {
			out, err := dockerfile.Generate(dockerfile.Spec{Harness: hrn(t, id), Shell: "zsh", Profile: "minimal"})
			if err != nil {
				t.Fatal(err)
			}
			s := string(out)
			for _, target := range targets {
				if !strings.Contains(s, target) {
					t.Errorf("base stage missing completion target %s", target)
				}
			}
		})
	}
}
