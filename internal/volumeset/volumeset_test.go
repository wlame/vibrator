package volumeset

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/mount"
)

// ─── test helpers ───────────────────────────────────────────────────────────

func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

// testHarness is a minimal harness.Harness stub for exercising
// hostMountsToVolumes and Build without depending on a registered
// harness's real HostMounts declarations. Only ID and HostMounts matter
// to the code under test; every other method returns a zero value
// purely to satisfy the interface.
type testHarness struct {
	id         string
	hostMounts []harness.HostMount
}

func (h testHarness) ID() string         { return h.id }
func (h testHarness) Name() string       { return h.id }
func (h testHarness) Dockerfile() string { return "" }
func (h testHarness) AuthEnvVars() []string {
	return nil
}
func (h testHarness) RequiredFeatures() []string { return nil }
func (h testHarness) SupportsLLMProvider() bool  { return false }
func (h testHarness) UpdateCommand() []string    { return nil }
func (h testHarness) LaunchCommand() []string    { return nil }
func (h testHarness) ExtraDirArgs(dirs []string) []string {
	return nil
}
func (h testHarness) HostMounts(harness.HostMountContext) []harness.HostMount {
	return h.hostMounts
}
func (h testHarness) LLMEnvVars(provider, model, baseURL, apiKey string) map[string]string {
	return nil
}
func (h testHarness) PermissionBypassArgs() []string { return nil }
func (h testHarness) LoginFlow() *harness.LoginFlow  { return nil }

// claudeEncoded mirrors claudecode.encodedProjectDir (the "/"→"-" path
// encoding) so the test can predict the scoped projects mount name
// without importing the unexported helper.
func claudeEncoded(wsDir string) string { return strings.ReplaceAll(wsDir, "/", "-") }

// claudeSessionDirs is the D5b contract the test asserts against; it
// mirrors claudecode.sessionPersistDirs.
var claudeSessionDirs = []string{"file-history", "sessions", "tasks", "paste-cache"}

func claudeHarness(t *testing.T) harness.Harness {
	t.Helper()
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("claude-code harness not registered")
	}
	return h
}

// restoreCandidates temporarily replaces the package-level
// dockerSocketCandidates probe list with candidates, restoring the
// original on test cleanup. Needed because the real list's last entry
// (/var/run/docker.sock) is an unconditional absolute path that HOME
// redirection can't hide — on any host that happens to have a real
// docker daemon (including this repo's own dev/CI sandbox), the
// production candidate list would always find it, making the "no
// socket present" case impossible to exercise deterministically any
// other way.
func restoreCandidates(t *testing.T, candidates []string) {
	t.Helper()
	orig := dockerSocketCandidates
	dockerSocketCandidates = candidates
	t.Cleanup(func() { dockerSocketCandidates = orig })
}

// ─── hostMountsToVolumes (claude-code harness) ────────────────────────────

func TestHostMountsToVolumes_SkipsMissingPaths(t *testing.T) {
	// HOME points at an empty tempdir → no host-state files exist → no
	// config/settings/rules/hooks mounts. Session-persist dirs DO get
	// auto-created (D5 contract), so we still see those mounts.
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	const wsDir = "/home/alice/project"
	var stderr bytes.Buffer
	got := hostMountsToVolumes(claudeHarness(t), "alice", wsDir, &stderr)

	mounts := make(map[string]docker.Volume, len(got))
	for _, v := range got {
		mounts[v.Container] = v
	}
	for _, c := range []string{
		"/home/alice/.claude.host.json",
		"/home/alice/.claude/settings.host.json",
		"/home/alice/.claude/rules-host",
		"/home/alice/.claude/hooks",
	} {
		if _, present := mounts[c]; present {
			t.Errorf("unexpected mount %s on bare HOME — should only mount when host source exists", c)
		}
	}

	// projects/ must be scoped to the workspace's encoded-cwd subdir, not the whole dir.
	wantProjectsContainer := "/home/alice/.claude/projects/" + claudeEncoded(wsDir)
	if _, present := mounts[wantProjectsContainer]; !present {
		t.Errorf("missing scoped projects mount %s — D5a contract requires auto-create", wantProjectsContainer)
	}
	if _, present := mounts["/home/alice/.claude/projects"]; present {
		t.Errorf("unexpected full projects/ mount — should be scoped to workspace subdir")
	}

	// Remaining session-persist dirs (D5b) are still mounted wholesale.
	for _, name := range claudeSessionDirs {
		c := "/home/alice/.claude/" + name
		if _, present := mounts[c]; !present {
			t.Errorf("missing session-persist mount %s — D5b contract requires auto-create", c)
		}
	}
}

func TestHostMountsToVolumes_MountsExistingHostState(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	mustWriteFile(t, filepath.Join(tmp, ".claude.json"), `{"oauthAccount":"x"}`)
	mustMkdirAll(t, filepath.Join(tmp, ".claude"))
	mustWriteFile(t, filepath.Join(tmp, ".claude", "settings.json"), `{}`)
	mustMkdirAll(t, filepath.Join(tmp, ".claude", "rules"))
	mustMkdirAll(t, filepath.Join(tmp, ".claude", "hooks"))

	const wsDir = "/home/alice/project"
	var stderr bytes.Buffer
	got := hostMountsToVolumes(claudeHarness(t), "alice", wsDir, &stderr)

	mounts := make(map[string]docker.Volume, len(got))
	for _, v := range got {
		mounts[v.Container] = v
	}

	cases := []struct {
		container string
		wantHost  string
		wantRO    bool
	}{
		{"/home/alice/.claude.host.json", filepath.Join(tmp, ".claude.json"), true},
		{"/home/alice/.claude/settings.host.json", filepath.Join(tmp, ".claude", "settings.json"), true},
		{"/home/alice/.claude/rules-host", filepath.Join(tmp, ".claude", "rules"), true},
		// hooks is now READ-ONLY (container-escape hardening).
		{"/home/alice/.claude/hooks", filepath.Join(tmp, ".claude", "hooks"), true},
	}
	for _, c := range cases {
		v, ok := mounts[c.container]
		if !ok {
			t.Errorf("missing mount %s", c.container)
			continue
		}
		if v.Host != c.wantHost {
			t.Errorf("mount %s host = %q, want %q", c.container, v.Host, c.wantHost)
		}
		if v.ReadOnly != c.wantRO {
			t.Errorf("mount %s ReadOnly = %v, want %v", c.container, v.ReadOnly, c.wantRO)
		}
	}
}

// A MountFileIfExists descriptor must NOT mount when the host source is a
// directory (and vice versa) — the kind guards against type confusion.
func TestHostMountsToVolumes_FileKindIgnoresDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	// Create ~/.claude.json as a DIRECTORY — a MountFileIfExists mount
	// must skip it rather than bind a dir where a file is expected.
	mustMkdirAll(t, filepath.Join(tmp, ".claude.json"))

	var stderr bytes.Buffer
	got := hostMountsToVolumes(claudeHarness(t), "alice", "/home/alice/project", &stderr)
	for _, v := range got {
		if v.Container == "/home/alice/.claude.host.json" {
			t.Errorf("MountFileIfExists bound a directory source: %+v", v)
		}
	}
}

// A harness declaring no HostMounts yields no volumes at all — the "no
// special-casing" contract Build's doc comment promises: a harness with
// no host persistence just returns nothing, and hostMountsToVolumes has
// no per-harness branch to skip.
func TestHostMountsToVolumes_NoHostMounts(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	var stderr bytes.Buffer
	got := hostMountsToVolumes(testHarness{id: "stub"}, "alice", "/home/alice/project", &stderr)
	if len(got) != 0 {
		t.Errorf("harness with no HostMounts: want 0 volumes, got %d: %+v", len(got), got)
	}
	if stderr.Len() != 0 {
		t.Errorf("expected no warnings for a harness with no HostMounts, got %q", stderr.String())
	}
}

// A descriptor whose HostRel climbs out of the host home root must be
// skipped (never mounted) and logged loudly — this is a harness bug, not
// user input, so silently dropping it would hide the mistake.
func TestHostMountsToVolumes_DescriptorEscapesHome_SkippedWithWarning(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	h := testHarness{
		id: "escapist",
		hostMounts: []harness.HostMount{
			{HostRel: "../../etc/passwd", ContainerRel: "escaped", Kind: harness.MountFileIfExists},
		},
	}
	var stderr bytes.Buffer
	got := hostMountsToVolumes(h, "alice", "/home/alice/project", &stderr)
	if len(got) != 0 {
		t.Errorf("expected the escaping descriptor to be skipped, got %+v", got)
	}
	if !strings.Contains(stderr.String(), "path escapes home") {
		t.Errorf("expected an escape warning on stderr, got %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), "escapist") {
		t.Errorf("expected the warning to name the offending harness, got %q", stderr.String())
	}
}

// ─── joinUnderRoot ─────────────────────────────────────────────────────────

// joinUnderRoot must reject a descriptor that climbs out of its home root.
func TestJoinUnderRoot_RejectsEscape(t *testing.T) {
	root := "/home/alice"
	if _, ok := joinUnderRoot(root, "../bob/.ssh"); ok {
		t.Error("joinUnderRoot accepted a path escaping root")
	}
	if p, ok := joinUnderRoot(root, ".claude/settings.json"); !ok || p != "/home/alice/.claude/settings.json" {
		t.Errorf("joinUnderRoot(%q) = (%q, %v), want (/home/alice/.claude/settings.json, true)", ".claude/settings.json", p, ok)
	}
}

// ─── buildOptionalMounts (D6 + D7) ─────────────────────────────────────────

func TestBuildOptionalMounts_NoAWSNoExtension_ReturnsEmpty(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", nil, nil, "abc12345", &stderr)
	if len(got) != 0 {
		t.Errorf("bare HOME + no extensions: want 0 mounts, got %d: %+v", len(got), got)
	}
}

func TestBuildOptionalMounts_AWSDirMountsReadOnly(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	mustMkdirAll(t, filepath.Join(tmp, ".aws"))

	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", nil, nil, "abc12345", &stderr)

	var found *docker.Volume
	for i := range got {
		if got[i].Container == "/home/alice/.aws" {
			found = &got[i]
		}
	}
	if found == nil {
		t.Fatalf("expected /home/alice/.aws mount, got %+v", got)
	}
	if found.Host != filepath.Join(tmp, ".aws") {
		t.Errorf("host path = %q, want %q", found.Host, filepath.Join(tmp, ".aws"))
	}
	if !found.ReadOnly {
		t.Error("AWS creds mount must be read-only — container should not be able to rotate or wipe them")
	}
}

func TestBuildOptionalMounts_GitconfigMountsReadOnly(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	// A host ~/.gitconfig carrying identity + default branch.
	mustWriteFile(t, filepath.Join(tmp, ".gitconfig"),
		"[user]\n  name = Alice\n  email = alice@example.com\n[init]\n  defaultBranch = main\n")

	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", nil, nil, "abc12345", &stderr)

	var found *docker.Volume
	for i := range got {
		if got[i].Container == "/home/alice/.gitconfig" {
			found = &got[i]
		}
	}
	if found == nil {
		t.Fatalf("expected /home/alice/.gitconfig mount, got %+v", got)
	}
	if found.Host != filepath.Join(tmp, ".gitconfig") {
		t.Errorf("host path = %q, want %q", found.Host, filepath.Join(tmp, ".gitconfig"))
	}
	if !found.ReadOnly {
		t.Error("gitconfig mount must be read-only — git only reads identity/config from it")
	}
}

// A missing host ~/.gitconfig yields no mount (the agent falls back to
// git's own defaults rather than a dangling bind).
func TestBuildOptionalMounts_NoGitconfigNoMount(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", nil, nil, "abc12345", &stderr)
	for _, v := range got {
		if v.Container == "/home/alice/.gitconfig" {
			t.Errorf("did not expect a gitconfig mount when host has none: %+v", v)
		}
	}
}

// When an [identity] alias is set, the host gitconfig must NOT be mounted —
// it carries the real email the alias is meant to keep off the wire.
func TestBuildOptionalMounts_IdentitySuppressesGitconfigMount(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	mustWriteFile(t, filepath.Join(tmp, ".gitconfig"), "[user]\n  email = real@private.tld\n")

	identity := &config.Identity{Email: "alias@example.com"}
	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", nil, identity, "abc12345", &stderr)
	for _, v := range got {
		if v.Container == "/home/alice/.gitconfig" {
			t.Errorf("host gitconfig must not be mounted when an identity alias is set: %+v", v)
		}
	}
}

func TestBuildOptionalMounts_ClaudeMemExtensionMountsCacheRW(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	var stderr bytes.Buffer
	got := buildOptionalMounts("alice", []string{"claude-mem"}, nil, "abc12345", &stderr)

	wantHost := filepath.Join(tmp, ".cache", "vibrator", "claude-mem", "abc12345")
	wantContainer := "/home/alice/.claude-mem/cache"

	var found *docker.Volume
	for i := range got {
		if got[i].Container == wantContainer {
			found = &got[i]
		}
	}
	if found == nil {
		t.Fatalf("expected %s mount, got %+v", wantContainer, got)
	}
	if found.Host != wantHost {
		t.Errorf("host = %q, want %q", found.Host, wantHost)
	}
	if found.ReadOnly {
		t.Error("claude-mem cache mount must be RW — the plugin writes to it")
	}
	// The mount-creation helper must have auto-created the host dir;
	// otherwise the docker mount would silently create it as root and
	// the unprivileged container user couldn't write there.
	if !isDir(wantHost) {
		t.Errorf("buildOptionalMounts should have created host cache dir %s", wantHost)
	}
}

// ─── mountVolumes / mountDirs ───────────────────────────────────────────────

func TestMountVolumesAndDirs(t *testing.T) {
	rs := []mount.Resolved{
		{Path: "/data/refs", ReadOnly: true},
		{Path: "/work/lib", ReadOnly: false},
	}
	vols := mountVolumes(rs)
	if len(vols) != 2 {
		t.Fatalf("got %d volumes, want 2", len(vols))
	}
	if vols[0].Host != "/data/refs" || vols[0].Container != "/data/refs" || !vols[0].ReadOnly {
		t.Fatalf("vol0 = %+v", vols[0])
	}
	if vols[1].ReadOnly {
		t.Fatalf("vol1 should be writable: %+v", vols[1])
	}
	dirs := mountDirs(rs)
	if len(dirs) != 2 || dirs[0] != "/data/refs" || dirs[1] != "/work/lib" {
		t.Fatalf("dirs = %v", dirs)
	}
}

// ─── HarnessAutoAddsDirs ─────────────────────────────────────────────────────

// claude-code declares ExtraDirArgs (--add-dir per path), so a non-empty
// extraDirs list means it auto-adds them.
func TestHarnessAutoAddsDirs_ClaudeCodeWithDirs(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	if !HarnessAutoAddsDirs(pin, []string{"/extra"}) {
		t.Error("claude-code should auto-add extra dirs via --add-dir")
	}
}

// An empty extraDirs list means ExtraDirArgs returns nothing to add,
// regardless of the harness's capability.
func TestHarnessAutoAddsDirs_NoExtraDirs(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	if HarnessAutoAddsDirs(pin, nil) {
		t.Error("no extra dirs → ExtraDirArgs is empty → should report false")
	}
}

// An unregistered harness ID short-circuits to false via harness.ByID's
// ok==false, rather than panicking on a nil harness.
func TestHarnessAutoAddsDirs_UnknownHarness(t *testing.T) {
	pin := config.Pin{Harness: "definitely-not-registered"}
	if HarnessAutoAddsDirs(pin, []string{"/extra"}) {
		t.Error("unknown harness should report false, not attempt ExtraDirArgs on a nil Harness")
	}
}

// ─── Announce ────────────────────────────────────────────────────────────────

func TestAnnounce_NoMounts_NoOutput(t *testing.T) {
	var stderr bytes.Buffer
	Announce(&stderr, nil, true)
	if stderr.Len() != 0 {
		t.Errorf("expected no output for zero mounts, got %q", stderr.String())
	}
}

func TestAnnounce_AutoAdded_NoManualHint(t *testing.T) {
	var stderr bytes.Buffer
	Announce(&stderr, []mount.Resolved{{Path: "/data", ReadOnly: true}}, true)
	out := stderr.String()
	if !strings.Contains(out, "/data (ro)") {
		t.Errorf("expected the mount line to name the path and mode, got %q", out)
	}
	if strings.Contains(out, "can't auto-add") {
		t.Errorf("autoAdded=true should not print the manual-add hint, got %q", out)
	}
}

func TestAnnounce_NotAutoAdded_PrintsManualHint(t *testing.T) {
	var stderr bytes.Buffer
	Announce(&stderr, []mount.Resolved{{Path: "/data", ReadOnly: false}}, false)
	out := stderr.String()
	if !strings.Contains(out, "/data (rw)") {
		t.Errorf("expected the mount line to name the path and mode, got %q", out)
	}
	if !strings.Contains(out, "can't auto-add") {
		t.Errorf("autoAdded=false should print the manual-add hint, got %q", out)
	}
}

// ─── socketGroupGID ──────────────────────────────────────────────────────────

func TestSocketGroupGID_NonexistentPath(t *testing.T) {
	if got := socketGroupGID("/definitely/does/not/exist/socket"); got != "" {
		t.Errorf("socketGroupGID(missing) = %q, want empty", got)
	}
}

// ─── buildGPGAgentMount ──────────────────────────────────────────────────────

func TestBuildGPGAgentMount_NoGpgconfOnPath(t *testing.T) {
	t.Setenv("PATH", "")
	if v, ok := buildGPGAgentMount(); ok {
		t.Errorf("expected no GPG mount when gpgconf isn't on PATH, got %+v", v)
	}
}

// ─── buildDockerSocketMount ──────────────────────────────────────────────────

// See restoreCandidates' doc for why the real candidate list can't be used
// to exercise the "not found" branch deterministically.
func TestBuildDockerSocketMount_NoSocketFound(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	restoreCandidates(t, []string{filepath.Join(tmp, "no-such-socket")})

	var stderr bytes.Buffer
	v, gid, ok := buildDockerSocketMount(&stderr)
	if ok {
		t.Errorf("expected no socket found, got volume=%+v gid=%q", v, gid)
	}
}

func TestBuildDockerSocketMount_FindsSocket(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	sockPath := filepath.Join(tmp, "docker.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("create fake docker socket: %v", err)
	}
	defer ln.Close()
	restoreCandidates(t, []string{sockPath})

	var stderr bytes.Buffer
	v, _, ok := buildDockerSocketMount(&stderr)
	if !ok {
		t.Fatal("expected the fake docker socket to be found")
	}
	if v.Container != "/var/run/docker.sock" {
		t.Errorf("Container = %q, want /var/run/docker.sock", v.Container)
	}
	if v.Host == "" {
		t.Error("expected a non-empty Host path")
	}
}

// ─── Build ─────────────────────────────────────────────────────────────────

// A harness declaring no host mounts leaves Build's output to just the
// workspace bind (plus whatever the always-on optional-mount probing
// finds, which is nothing under an isolated, empty HOME).
func TestBuild_HarnessWithNoHostMounts(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	wsDir := t.TempDir()

	var stderr bytes.Buffer
	res := Build(Request{
		Harness:       testHarness{id: "stub"},
		ContainerUser: "alice",
		WorkspaceDir:  wsDir,
		WorkspaceHash: "hash1",
	}, &stderr)

	if len(res.Volumes) != 1 || res.Volumes[0].Host != wsDir || res.Volumes[0].Container != wsDir {
		t.Errorf("Volumes = %+v, want exactly the workspace bind", res.Volumes)
	}
	if len(res.DockerGroupAdd) != 0 {
		t.Errorf("DockerGroupAdd = %v, want empty without DinD", res.DockerGroupAdd)
	}
	if len(res.ExtraDirs) != 0 {
		t.Errorf("ExtraDirs = %v, want empty without user mounts", res.ExtraDirs)
	}
}

// A nil Harness (the "ID didn't resolve" case runContainer hands Build)
// must not panic and must simply skip the host-mounts step.
func TestBuild_NilHarness(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	wsDir := t.TempDir()

	var stderr bytes.Buffer
	res := Build(Request{WorkspaceDir: wsDir, WorkspaceHash: "hash1"}, &stderr)
	if len(res.Volumes) != 1 {
		t.Errorf("Volumes = %+v, want exactly the workspace bind for a nil harness", res.Volumes)
	}
}

// DinD requested but no docker socket reachable: Build must warn on
// stderr, add no docker-socket volume, and leave DockerGroupAdd empty —
// it must NOT fail the whole launch.
func TestBuild_DinDRequestedButNoSocket_WarnsAndContinues(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	restoreCandidates(t, []string{filepath.Join(tmp, "no-such-socket")})

	wsDir := t.TempDir()
	var stderr bytes.Buffer
	res := Build(Request{ContainerUser: "alice", WorkspaceDir: wsDir, DinD: true}, &stderr)

	if !strings.Contains(stderr.String(), "no docker socket found on host") {
		t.Errorf("expected the DinD warning on stderr, got %q", stderr.String())
	}
	if len(res.DockerGroupAdd) != 0 {
		t.Errorf("DockerGroupAdd = %v, want empty when no socket found", res.DockerGroupAdd)
	}
	for _, v := range res.Volumes {
		if v.Container == "/var/run/docker.sock" {
			t.Errorf("unexpected docker socket volume: %+v", v)
		}
	}
}

// mount.ResolveAll already drops a user mount equal to the workspace
// itself (see its doc comment); Build must not end up double-mounting
// the workspace path as a result of appending UserMounts afterward.
func TestBuild_UserMountsExcludeWorkspaceDuplicate(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	wsDir := t.TempDir()

	resolved, err := mount.ResolveAll([]string{wsDir}, wsDir)
	if err != nil {
		t.Fatalf("mount.ResolveAll: %v", err)
	}
	if len(resolved) != 0 {
		t.Fatalf("mount.ResolveAll should drop the workspace duplicate, got %v", resolved)
	}

	var stderr bytes.Buffer
	res := Build(Request{ContainerUser: "alice", WorkspaceDir: wsDir, UserMounts: resolved}, &stderr)

	count := 0
	for _, v := range res.Volumes {
		if v.Host == wsDir {
			count++
		}
	}
	if count != 1 {
		t.Errorf("workspace volume appears %d times in Volumes, want exactly 1: %+v", count, res.Volumes)
	}
}

// TestBuild_VolumeOrder pins the append order Build's doc comment
// promises: workspace, harness host mounts, optional mounts, [GPG],
// DinD socket, then user mounts. Docker applies bind mounts in argv
// order, so a reordering here is a real behaviour change — unlike the
// internal/app characterization test, whose renderRunSpec sorts Volumes
// before comparing and so would NOT catch a swap of this kind.
func TestBuild_VolumeOrder(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("DOCKER_HOST", "")
	mustMkdirAll(t, filepath.Join(tmp, ".aws")) // gives the optional-mounts step something to add

	wsDir := t.TempDir()
	h := testHarness{
		id: "ordered",
		hostMounts: []harness.HostMount{
			{HostRel: "state", ContainerRel: "state", Kind: harness.MountDirEnsure},
		},
	}

	sockPath := filepath.Join(tmp, "docker.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("create fake docker socket: %v", err)
	}
	defer ln.Close()
	restoreCandidates(t, []string{sockPath})

	userDir := t.TempDir()
	userMounts := []mount.Resolved{{Path: userDir, ReadOnly: true}}

	var stderr bytes.Buffer
	res := Build(Request{
		Harness:       h,
		ContainerUser: "alice",
		WorkspaceDir:  wsDir,
		WorkspaceHash: "hash1",
		UserMounts:    userMounts,
		DinD:          true,
	}, &stderr)

	gotOrder := make([]string, 0, len(res.Volumes))
	for _, v := range res.Volumes {
		gotOrder = append(gotOrder, v.Container)
	}
	// No GPG entry expected: this sandbox either has no gpgconf on PATH,
	// or gpgconf resolves an agent-extra-socket path under the isolated
	// $HOME above that doesn't actually exist as a socket — both leave
	// buildGPGAgentMount's "ok" false, so step 4 (GPG) never fires.
	wantOrder := []string{
		wsDir,                  // 1. workspace
		"/home/alice/state",    // 2. harness host mount
		"/home/alice/.aws",     // 3. optional mount (D6 AWS)
		"/var/run/docker.sock", // 4. DinD docker socket
		userDir,                // 5. user mount
	}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("Volumes order = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Errorf("Volumes[%d].Container = %q, want %q (full order: %v)", i, gotOrder[i], wantOrder[i], gotOrder)
		}
	}
}
