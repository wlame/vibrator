package pinned

// deps is the pinned-dependency table.
//
// BUMPING A VERSION: change Version, then re-read the checksum from
// upstream's published checksum file and update Checksums in the same
// commit. `just pinned-check` reports when a newer version exists upstream.
//
// Checksum provenance (all verified 2026-07-25):
//
//	ripgrep     <release>/ripgrep-<v>-<triple>.tar.gz.sha256
//	just        <release>/SHA256SUMS
//	uv          <release>/uv-<triple>.tar.gz.sha256
//	claude-code downloads.claude.ai/claude-code-releases/<v>/manifest.json
//	syft        <release>/syft_<v>_checksums.txt
//	grype       <release>/grype_<v>_checksums.txt
//	gitleaks    <release>/gitleaks_<v>_checksums.txt
//	osv-scanner <release>/osv-scanner_SHA256SUMS (no version in the filename)
//	trufflehog  <release>/trufflehog_<v>_checksums.txt
//	trivy       <release>/trivy_<v>_checksums.txt
//	ralphex     <release>/ralphex_1.0.1_checksums.txt
//	opencode    DERIVED — downloaded and hashed locally; upstream publishes
//	            no checksum file for the CLI release tarballs. See the
//	            provenance comment on the "opencode" entry below.
var deps = []Dep{
	{
		// arm64 uses the gnu triple: upstream publishes no aarch64 musl
		// asset. Do not "align" the two triples on a version bump.
		Name:        "ripgrep",
		Version:     "15.1.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/BurntSushi/ripgrep/releases/download/%[1]s/ripgrep-%[1]s-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "1c9297be4a084eea7ecaedf93eb03d058d6faae29bbc57ecdaf5063921491599",
			"arm64": "2b661c6ef508e902f388e9098d9c4c5aca72c87b55922d94abdba830b4dc885e",
		},
	},
	{
		// Checksums re-read from upstream's SHA256SUMS on the 1.57.0 bump
		// (2026-08-01), superseding this table's 2026-07-25 blanket date.
		Name:        "just",
		Version:     "1.57.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/casey/just/releases/download/%[1]s/just-%[1]s-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "45b548094283cb9739af8f13273b8cddeee869f5b4ef2bb631b1f311cb566155",
			"arm64": "f225044a81adea6e0b3a8b9370aaf374e6af76c8735ae263ac993df55fd137ec",
		},
	},
	{
		// Replaces `curl -LsSf https://astral.sh/uv/install.sh | sh`.
		Name:        "uv",
		Version:     "0.11.32",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/astral-sh/uv/releases/download/%[1]s/uv-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "aab924fd522efd06f1c5f3b93a243864fc453132c94b2dc49f1371b528a4b967",
			"arm64": "4d4fa08d95b06642e5800df6a22bd71455f23f988269e18da2847971d8c0bf31",
		},
	},
	{
		// Replaces `curl -fsSL https://claude.ai/install.sh | bash`. The
		// installer verifies its own download, but its own bytes were never
		// verified — that was the actual hole. Checksums here come from the
		// release manifest, read once at pin time and hardcoded, so the
		// build never re-fetches a checksum from the host serving the file.
		// Platform keys in the manifest are linux-x64 / linux-arm64.
		Name:        "claude-code",
		Version:     "2.1.212",
		Kind:        KindBinary,
		URLTemplate: "https://downloads.claude.ai/claude-code-releases/%[1]s/%[2]s/claude",
		Checksums: map[string]string{
			"amd64": "044a88cf3a5180776617fd3da1238dcbf9141ddec449a39cf7d2af1ac78e684e",
			"arm64": "66e88634a8573a002702e6a9de0d80cb9bb7c9072f9e6f4486778539057dfd3c",
		},
	},

	{Name: "@openai/codex", Version: "0.145.0", Kind: KindNPM},
	{Name: "@moonshot-ai/kimi-code", Version: "0.27.0", Kind: KindNPM},
	{Name: "@earendil-works/pi-coding-agent", Version: "0.80.6", Kind: KindNPM},
	{Name: "@playwright/mcp", Version: "0.0.78", Kind: KindNPM},

	// typescript-lsp feature. typescript-language-server spawns tsserver
	// out of a resolved `typescript` package, so both are installed.
	{Name: "typescript-language-server", Version: "5.3.0", Kind: KindNPM},
	// DELIBERATELY on the 5.x line, not npm's `latest` (7.x). TypeScript 7
	// is the Go-native compiler port; typescript-language-server 5.3.0
	// predates it and drives the classic tsserver. `just pinned-check` will
	// therefore always report this entry as stale — that is expected. Only
	// bump past 5.x together with a language-server release that documents
	// TS 7 support.
	{Name: "typescript", Version: "5.9.3", Kind: KindNPM},

	{Name: "semgrep", Version: "1.171.0", Kind: KindPyPI},
	{Name: "bandit", Version: "1.9.4", Kind: KindPyPI},
	{Name: "pip-audit", Version: "2.10.1", Kind: KindPyPI},
	{Name: "detect-secrets", Version: "1.5.0", Kind: KindPyPI},
	{Name: "checkov", Version: "3.3.8", Kind: KindPyPI},
	{Name: "aider-chat", Version: "0.86.2", Kind: KindPyPI},

	// pyright-lsp feature. basedpyright rather than upstream pyright: both
	// are TypeScript programs needing a Node runtime, but basedpyright's
	// wheel depends on nodejs-wheel-binaries and so ships its own. That
	// keeps a Python language server installable in the `backend` profile
	// without dragging the whole `node` feature (~150 MB) into it.
	{Name: "basedpyright", Version: "1.39.9", Kind: KindPyPI},

	// gopls-lsp feature. KindGo: `go install` verifies the module against
	// sum.golang.org, so no checksum is carried here.
	{Name: "golang.org/x/tools/gopls", Version: "v0.23.0", Kind: KindGo},

	// audit-toolkit feature (internal/feature.go): these five were the
	// SEC-01/SEC-02 gap the rest of this table's dependencies didn't
	// cover — four downloaded a version-pinned tarball/binary with no
	// checksum verification, and trufflehog piped a script fetched from a
	// mutable branch URL (raw.githubusercontent.com/.../main/...) straight
	// into `sh`. All five now go through the same download-verify pattern
	// as ripgrep/just/uv/claude-code above.
	{
		Name:        "syft",
		Version:     "1.44.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/anchore/syft/releases/download/v%[1]s/syft_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "0e91737aee2b5baf1d255b959630194a302335d848ff97bb07921eb6205b5f5a",
			"arm64": "6f6cdcdc695721d91ce756e3b5bc3e3416599c464101f5e32e9c3f33054ee6d9",
		},
	},
	{
		Name:        "grype",
		Version:     "0.111.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/anchore/grype/releases/download/v%[1]s/grype_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "2bc0bc60f1f4e10b0429f5e84517ec4cf0d769d2ef66875c64fc6640e136fd8f",
			"arm64": "ba126117fbe14ad9797a3080812f4398742dfad91208c87ce8d44717f6e1fbc5",
		},
	},
	{
		// arm64's checksum is (deliberately) the same asset naming quirk
		// as amd64: upstream calls the amd64 asset "x64", not "amd64" —
		// the %[2]s value passed at the call site must be "x64" for amd64
		// and "arm64" for arm64, not the raw dpkg architecture string.
		Name:        "gitleaks",
		Version:     "8.30.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/gitleaks/gitleaks/releases/download/v%[1]s/gitleaks_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb",
			"arm64": "e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080",
		},
	},
	{
		// Bare executable — no tarball, nothing to extract.
		Name:        "osv-scanner",
		Version:     "2.3.6",
		Kind:        KindBinary,
		URLTemplate: "https://github.com/google/osv-scanner/releases/download/v%[1]s/osv-scanner_linux_%[2]s",
		Checksums: map[string]string{
			"amd64": "f689e183ef0d573d2459738aae457d411a26241ae58b5088de1af288b3355604",
			"arm64": "e6ab0955cc906f308704575a608d28e55068d00c7fa7f47797131c89b30c0373",
		},
	},
	{
		// Replaces `curl -sSfL raw.githubusercontent.com/.../main/scripts/install.sh
		// | sh -s -- -b /usr/local/bin` — a piped script fetched from a
		// mutable branch ref, the actual SEC-01/SEC-02 finding. A tagged
		// release tarball, checksum-verified, replaces it entirely.
		Name:        "trufflehog",
		Version:     "3.96.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/trufflesecurity/trufflehog/releases/download/v%[1]s/trufflehog_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "7105f1cd6577f058a9e39d0578f1a99c8a1e481e4d3512cd8a09acfe22a0fdc0",
			"arm64": "50acd4c7a3b8ebfe5083d8350956057030c44be3515dedd55b45263495c490b2",
		},
	},
	{
		// The one download Task 5's original cleanup missed — trivy still
		// shipped as a plain `curl ... -o trivy.tar.gz && tar -xzf ...`
		// with no integrity check, because the test guarding this table
		// only asserted "no piped shell", never "is verified". Same
		// download-verify pattern as syft/grype/gitleaks/trufflehog above.
		//
		// trivy's release asset names do NOT use "amd64"/"arm64" like every
		// other tool in this table — they're "64bit"/"ARM64". The call site
		// in internal/feature/feature.go passes those literal strings as
		// mustFetchVerifyBlock's archAmd64Val/archArm64Val, not the raw
		// dpkg architecture.
		Name:        "trivy",
		Version:     "0.70.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/aquasecurity/trivy/releases/download/v%[1]s/trivy_%[1]s_Linux-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "8b4376d5d6befe5c24d503f10ff136d9e0c49f9127a4279fd110b727929a5aa9",
			"arm64": "2f6bb988b553a1bbac6bdd1ce890f5e412439564e17522b88a4541b4f364fc8d",
		},
	},
	{
		// The ralphex feature (internal/feature/feature.go): the other
		// download Task 5's original SEC-01/SEC-02 cleanup missed — same
		// plain `curl ... -o ralphex.tar.gz && tar -xzf ...` shape as
		// trivy above, with no integrity check. Same download-verify
		// pattern as the rest of this table.
		Name:        "ralphex",
		Version:     "1.0.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/umputun/ralphex/releases/download/v%[1]s/ralphex_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "81147b7552f8e4b5b0f1ea27f4b27c5b5adaec61f0d275c9eb0ab4f2cc2857c6",
			"arm64": "2ba0d947049892b10614831be5a4c8494e67b586ca02bc99a3e2f50c5af1d4d3",
		},
	},
	{
		// The opencode harness (internal/harness/opencode/opencode.go):
		// the third download Task 5's original SEC-01/SEC-02 cleanup
		// missed — same unverified `curl ... -o opencode.tar.gz && tar
		// -xzf ...` shape as trivy/ralphex above.
		//
		// PROVENANCE — weaker than every other entry in this table:
		// upstream (anomalyco/opencode) publishes no checksum file for
		// its CLI release tarballs, unlike every other GitHub-hosted
		// tool pinned here. These two SHA-256 values were DERIVED by
		// downloading opencode-linux-x64.tar.gz and
		// opencode-linux-arm64.tar.gz for v1.17.18 and hashing them
		// directly, not read from an upstream-published checksums file.
		// A future version bump must re-derive both checksums the same
		// way (download the new release assets and sha256sum them) —
		// there is no upstream file to diff against.
		//
		// Asset naming: the amd64 release asset is
		// "opencode-linux-x64.tar.gz", NOT "...-amd64...". There is
		// also an "opencode-linux-arm64-musl.tar.gz" asset — this
		// checksum is for the non-musl "opencode-linux-arm64.tar.gz";
		// do not switch to the musl asset without re-deriving.
		Name:        "opencode",
		Version:     "1.17.18",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/anomalyco/opencode/releases/download/v%[1]s/opencode-linux-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "e149d32ee5667c0cd5fb84d0bf8393b312e93782eeb4d74d29bbb0392de7133c",
			"arm64": "db9b53eae485da969a0a855bca465f9901dd84676384f724f320e3ccc5a9b107",
		},
	},
}
