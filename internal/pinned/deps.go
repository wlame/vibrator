package pinned

// deps is the pinned-dependency table.
//
// BUMPING A VERSION: change Version, then re-read the checksum from
// upstream's published checksum file and update Checksums in the same
// commit. `just pinned-check` reports when a newer version exists upstream.
//
// Checksum provenance (all verified 2026-07-25):
//   ripgrep     <release>/ripgrep-<v>-<triple>.tar.gz.sha256
//   just        <release>/SHA256SUMS
//   uv          <release>/uv-<triple>.tar.gz.sha256
//   claude-code downloads.claude.ai/claude-code-releases/<v>/manifest.json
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
		Name:        "just",
		Version:     "1.56.0",
		Kind:        KindArchive,
		URLTemplate: "https://github.com/casey/just/releases/download/%[1]s/just-%[1]s-%[2]s.tar.gz",
		Checksums: map[string]string{
			"amd64": "fa2a8ec1015d9df5330941ade12437488fc40d33f9c9f8cd4eb70a26de11b639",
			"arm64": "c8c1d656e9f47569ec1ae2bf8779af2621cdeea6bbbba3b0cacd64f951d25e2b",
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
	{Name: "@playwright/mcp", Version: "0.0.78", Kind: KindNPM},

	{Name: "semgrep", Version: "1.171.0", Kind: KindPyPI},
	{Name: "bandit", Version: "1.9.4", Kind: KindPyPI},
	{Name: "pip-audit", Version: "2.10.1", Kind: KindPyPI},
	{Name: "detect-secrets", Version: "1.5.0", Kind: KindPyPI},
	{Name: "checkov", Version: "3.3.8", Kind: KindPyPI},
}
