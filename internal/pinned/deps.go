package pinned

// deps is the pinned-dependency table.
//
// BUMPING A VERSION: change Version, then re-read the checksum from
// upstream's published checksum file and update Checksums in the same
// commit. `just pinned-check` reports when a newer version exists upstream.
//
// Checksum provenance (verified 2026-07-25; ripgrep, just, syft, grype,
// osv-scanner and trivy re-read from upstream on 2026-08-01):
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
//	yq          <release>/checksums (multi-hash TABLE — SHA-256 is the
//	            column named in checksums_hashes_order, awk field 19)
//	lazygit     <release>/checksums.txt
//	watchexec   <release>/SHA256SUMS
//	kubectl     dl.k8s.io/release/v<v>/bin/linux/<arch>/kubectl.sha256
//	helm        get.helm.sh/helm-v<v>-linux-<arch>.tar.gz.sha256sum
//	k9s         <release>/checksums.sha256
//	stern       <release>/checksums.txt
//	kustomize   <release>/checksums.txt (tag is prefixed "kustomize/")
//	opencode    DERIVED — downloaded and hashed locally; upstream publishes
//	            no checksum file for the CLI release tarballs. See the
//	            provenance comment on the "opencode" entry below.
var deps = []Dep{
	{
		// arm64 uses the gnu triple: upstream publishes no aarch64 musl
		// asset. Do not "align" the two triples on a version bump.
		Name:        "ripgrep",
		Version:     "15.2.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/BurntSushi/ripgrep/releases/download/%[1]s/ripgrep-%[1]s-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "33e15bcf1624b25cdd2a55813a47a2f95dbe126268203e76aa6a585d1e7b149c",
			"arm64": "a740b91c82eaf9914cfedd353572f2791cbe0162c84101ee0951058f4dcbc90d",
		},
	},
	{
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

	{Name: "@openai/codex", Version: "0.146.0", Kind: KindNPM},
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

	{Name: "semgrep", Version: "1.172.0", Kind: KindPyPI},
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

	// ── base image: yq ──────────────────────────────────────────────────
	{
		// mikefarah's Go yq (v4 line), NOT Ubuntu's `yq` package — that one
		// is the unrelated Python jq-wrapper stuck at 3.x with incompatible
		// syntax. Bare binary, so KindBinary.
		//
		// Provenance quirk: upstream's `checksums` file is a multi-hash
		// TABLE, one column per algorithm. The SHA-256 column is index 18 in
		// the sibling `checksums_hashes_order` file, i.e. awk field 19 of the
		// row. Read it from there on a bump — do not assume field 2.
		Name:        "yq",
		Version:     "4.53.3",
		Kind:        KindBinary,
		URLTemplate: "https://github.com/mikefarah/yq/releases/download/v%[1]s/yq_linux_%[2]s",
		Checksums: map[string]string{
			"amd64": "fa52a4e758c63d38299163fbdd1edfb4c4963247918bf9c1c5d31d84789eded4",
			"arm64": "578648e463a11c1b6db6010cbf41eafed6bee79466fcffa1bb446672cf7945ea",
		},
	},

	// ── git-extras pack ─────────────────────────────────────────────────
	{
		// Upstream names the amd64 asset "x86_64" but the arm64 one "arm64" —
		// asymmetric, so the call site passes different arch strings.
		Name:        "lazygit",
		Version:     "0.63.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/jesseduffield/lazygit/releases/download/v%[1]s/lazygit_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "8e033bc78c8e192dee9510e951f6c9e154289b7198d22c924ed1d0a951b0dac1",
			"arm64": "555dbc9a8efcf2e33bc24e7fbd9463e9fa375e3c5e23cc270763733c38eeae36",
		},
	},

	// ── modern-cli pack ─────────────────────────────────────────────────
	{
		// .tar.xz, not .tar.gz — extraction needs `tar -xJf` and the archive
		// has a top-level dir, so --strip-components=1. Rust target triples.
		Name:        "watchexec",
		Version:     "2.5.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/watchexec/watchexec/releases/download/v%[1]s/watchexec-%[1]s-%[2]s-unknown-linux-musl.tar.xz",
		Checksums: map[string]string{
			"amd64": "9efabd08de720c1ee7e57b487fe11904f0966828e76146e2b5ea5deee90626be",
			"arm64": "c073887583d502fa0b393a8b847bb4460a111b3b0a199d1f70dafd5d89e71a2f",
		},
	},

	// ── k8s pack ────────────────────────────────────────────────────────
	{
		// Not a GitHub release: kubernetes publishes to dl.k8s.io with a
		// per-asset .sha256 sibling. Bare binary.
		Name:        "kubectl",
		Version:     "1.36.3",
		Kind:        KindBinary,
		URLTemplate: "https://dl.k8s.io/release/v%[1]s/bin/linux/%[2]s/kubectl",
		Checksums: map[string]string{
			"amd64": "ebbd080e7c2e275093b55915722043257eb24004363e20acb3c4d71919f88336",
			"arm64": "3d86f24401c41ae5a46ac50eef8865fe891d3647d324a0836f6c63757a126e62",
		},
	},
	{
		// Served from get.helm.sh, not GitHub. Archive has a linux-<arch>/
		// top-level dir, so --strip-components=1.
		Name:        "helm",
		Version:     "4.2.3",
		Kind:        KindArchive,
		URLTemplate: "https://get.helm.sh/helm-v%[1]s-linux-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "e9b88b4ee95b18c706839c28d3a0220e5bc470e9cd9262410c90793c45ff8b7c",
			"arm64": "21abd9354d39b2cd79a8d76be6912cd137a983cbf997193503fb8a6a6e2f2785",
		},
	},
	{
		// Capital "Linux" in the asset name, unlike every sibling here.
		Name:        "k9s",
		Version:     "0.51.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/derailed/k9s/releases/download/v%[1]s/k9s_Linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "c3752ad51a5a4015a113819c4eeb6e55a4d0e4b8e652494797532f6fc8161dd7",
			"arm64": "3ee05c82e5f9198928a4e86133608ba6a2c10a2244d6a7789e820f78319d640c",
		},
	},
	{
		Name:        "stern",
		Version:     "1.34.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/stern/stern/releases/download/v%[1]s/stern_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "7754adfa653939240f7d20fff4ada9b69cda40c9e70732301f67bb8045f1ef3e",
			"arm64": "e215cfc5e42d71e93b77d3fac8f0df7d736271f44b2d92a5b417eaa588edff3a",
		},
	},
	{
		// The kustomize repo hosts several products, so its tags are
		// PREFIXED ("kustomize/v5.8.1"). The download path carries that
		// prefix URL-encoded — %%2F renders as %2F through fmt.Sprintf.
		Name:        "kustomize",
		Version:     "5.8.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%%2Fv%[1]s/kustomize_v%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "029a7f0f4e1932c52a0476cf02a0fd855c0bb85694b82c338fc648dcb53a819d",
			"arm64": "0953ea3e476f66d6ddfcd911d750f5167b9365aa9491b2326398e289fef2c142",
		},
	},

	// audit-toolkit feature (internal/feature.go): these five were the
	// SEC-01/SEC-02 gap the rest of this table's dependencies didn't
	// cover — four downloaded a version-pinned tarball/binary with no
	// checksum verification, and trufflehog piped a script fetched from a
	// mutable branch URL (raw.githubusercontent.com/.../main/...) straight
	// into `sh`. All five now go through the same download-verify pattern
	// as ripgrep/just/uv/claude-code above.
	{
		Name:        "syft",
		Version:     "1.50.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/anchore/syft/releases/download/v%[1]s/syft_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "bf7b29ff57f06da30918266a0e1c2885a8f99784798d1bdb1628886aa015d788",
			"arm64": "887c57cbcc2d0e8c5c110a4571a3fc7150058b24d74f993ee4663516e5c8ce86",
		},
	},
	{
		Name:        "grype",
		Version:     "0.116.1",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/anchore/grype/releases/download/v%[1]s/grype_%[1]s_linux_%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "0122df7b655981abe547ad3d2190d65551dac6a2bfc80b4dc2a989b5d0587458",
			"arm64": "a8d7504a149629324eb5f4ce3dc25dfd211bbfe047e64ee2bf7844b466c3d84d",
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
		Version:     "2.4.0",
		Kind:        KindBinary,
		URLTemplate: "https://github.com/google/osv-scanner/releases/download/v%[1]s/osv-scanner_linux_%[2]s",
		Checksums: map[string]string{
			"amd64": "15314940c10d26af9c6649f150b8a47c1262e8fc7e17b1d1029b0e479e8ed8a0",
			"arm64": "44e580752910f0ff36ec99aff59af20f65df1e859aa31e5605a8f0d055b496e9",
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
		Version:     "0.72.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/aquasecurity/trivy/releases/download/v%[1]s/trivy_%[1]s_Linux-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "bbb64b9695866ce4a7a8f5c9592002c5961cab378577fa3f8a040df362b9b2ea",
			"arm64": "2ca2c023109c2db6b2b77366b6717291452d4531167377d95c79547f0c8e3467",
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
