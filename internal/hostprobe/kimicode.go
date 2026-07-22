package hostprobe

import (
	"os"
	"path/filepath"
)

// kimiCodeProber detects Kimi Code CLI (MoonshotAI/kimi-code) installation
// state.
//
// Kimi Code keeps all of its state under a single home tree at
// ~/.kimi-code/ (config.toml, mcp.json, sessions/, OAuth credentials, ...),
// relocatable via KIMI_CODE_HOME. The directory's existence is the canonical
// "is Kimi Code installed?" signal.
//
// Plugin enumeration is intentionally not attempted yet — mirroring the
// opencode prober, we'll grow this once the extensions has enough
// kimi-code-targeted entries to warrant parsing mcp.json.
type kimiCodeProber struct{}

func (kimiCodeProber) HarnessID() string { return "kimi-code" }

func (kimiCodeProber) Probe(homeBase string) (Detected, error) {
	dir := filepath.Join(homeBase, ".kimi-code")
	d := Detected{HarnessID: "kimi-code", HomeDir: dir}
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		d.Installed = true
	}
	return d, nil
}

func init() {
	Register(kimiCodeProber{})
}
