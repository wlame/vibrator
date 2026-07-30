// Package volumeset assembles the complete set of docker bind mounts for a
// container launch: the workspace itself, a harness's declarative host
// mounts, auto-detected optional mounts, the GPG agent socket, the docker
// socket (DinD), and the user's own --mount entries. It is the one place
// that does the filesystem probing this assembly requires; harnesses
// themselves return pure data (see harness.HostMounts).
package volumeset

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/runtime"
)

// Request bundles the narrow set of inputs Build needs to assemble a
// container's complete volume set — a replacement for threading the whole
// 22-field Options/config.Pin god-structs through the mount-assembly code.
type Request struct {
	// Harness is the resolved harness for this launch, or nil when
	// pin.Harness didn't resolve via harness.ByID (Build treats nil as "no
	// harness host mounts").
	Harness       harness.Harness
	ContainerUser string
	WorkspaceDir  string
	WorkspaceHash string
	UserMounts    []mount.Resolved
	DinD          bool
	Extensions    []string
	Identity      *config.Identity
}

// Result is the assembled output: the volumes to pass to docker.RunSpec,
// the container-side paths to hand the harness as add-dir args, and any
// GIDs to pass via --group-add (currently only the docker socket's owning
// group, for DinD).
type Result struct {
	Volumes        []docker.Volume
	ExtraDirs      []string
	DockerGroupAdd []string
}

// Build assembles the complete set of bind mounts for a container, in the
// order docker will apply them:
//
//  1. the workspace itself, at the same absolute path on both sides
//  2. the harness's declarative host config/auth/session mounts
//  3. optional auto-detected mounts (AWS credentials, claude-mem cache)
//  4. the GPG agent socket, when the host has an extra-socket configured
//  5. the docker socket, when DinD is requested
//  6. the user's own --mount entries
//
// It performs the filesystem probing on behalf of every harness; harnesses
// themselves return pure data (see harness.HostMounts).
func Build(req Request, stderr io.Writer) Result {
	var out Result

	out.Volumes = append(out.Volumes, docker.Volume{
		Host: req.WorkspaceDir, Container: req.WorkspaceDir,
	})
	if req.Harness != nil {
		out.Volumes = append(out.Volumes,
			hostMountsToVolumes(req.Harness, req.ContainerUser, req.WorkspaceDir, stderr)...)
	}
	out.Volumes = append(out.Volumes,
		buildOptionalMounts(req.ContainerUser, req.Extensions, req.Identity, req.WorkspaceHash, stderr)...)
	if v, ok := buildGPGAgentMount(); ok {
		out.Volumes = append(out.Volumes, v)
	}
	// D8: Docker-in-Docker. Opt-in via --dind because mounting the
	// host's docker socket is a security-sensitive choice (effectively
	// equivalent to host root once you can `docker run --privileged`).
	// When enabled, mount the auto-detected socket and pass the host
	// docker group's GID via --group-add so the unprivileged user can
	// actually use the socket without sudo.
	if req.DinD {
		if v, gid, ok := buildDockerSocketMount(stderr); ok {
			out.Volumes = append(out.Volumes, v)
			if gid != "" {
				out.DockerGroupAdd = append(out.DockerGroupAdd, gid)
			}
		} else {
			fmt.Fprintf(stderr,
				"vibrate: warning: --dind requested but no docker socket found on host; continuing without DinD\n")
		}
	}
	out.Volumes = append(out.Volumes, mountVolumes(req.UserMounts)...)
	out.ExtraDirs = MountDirs(req.UserMounts)
	return out
}

// mountVolumes maps validated user mounts into docker bind mounts. Each
// binds at the same absolute path on host and container.
func mountVolumes(rs []mount.Resolved) []docker.Volume {
	out := make([]docker.Volume, 0, len(rs))
	for _, r := range rs {
		out = append(out, docker.Volume{Host: r.Path, Container: r.Path, ReadOnly: r.ReadOnly})
	}
	return out
}

// MountDirs returns just the container paths, for the harness's add-dir
// args. All mounts (ro and rw alike) are exposed to the agent. Exported so
// containerctl.ExecInto's re-entry path can compute the identical add-dir
// argument set without pulling in Build (see ExecInto's doc comment for why
// it doesn't call Build directly).
func MountDirs(rs []mount.Resolved) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Path)
	}
	return out
}

// HarnessAutoAddsDirs reports whether the pin's harness will be handed the
// extra mounted dirs as launch args (e.g. Claude Code's --add-dir). Used to
// decide whether Announce appends the "add them manually" hint.
func HarnessAutoAddsDirs(pin config.Pin, extraDirs []string) bool {
	h, ok := harness.ByID(pin.Harness)
	return ok && len(h.ExtraDirArgs(extraDirs)) > 0
}

// Announce prints a one-line notice of the extra mounted folders and
// their modes. When the harness can't auto-add them (autoAdded == false),
// it appends a hint that the user must add them inside the agent.
func Announce(stderr io.Writer, rs []mount.Resolved, autoAdded bool) {
	if len(rs) == 0 {
		return
	}
	parts := make([]string, len(rs))
	for i, r := range rs {
		mode := "rw"
		if r.ReadOnly {
			mode = "ro"
		}
		parts[i] = fmt.Sprintf("%s (%s)", r.Path, mode)
	}
	fmt.Fprintf(stderr, "→ Mounted %d extra folder(s): %s\n", len(rs), strings.Join(parts, ", "))
	if !autoAdded {
		fmt.Fprintf(stderr, "  (this harness can't auto-add them — add the paths inside the agent if needed)\n")
	}
}

// hostMountsToVolumes resolves a harness's declarative HostMounts into
// concrete docker volumes. This is the one place that touches the
// filesystem on behalf of every harness: it expands each mount's
// host-relative path against the host home and its container-relative
// path against /home/<containerUser>, probes (or creates) the source per
// MountKind, and rejects any descriptor whose cleaned path escapes its
// home root.
//
// A harness with no host persistence returns no HostMounts and this
// yields no volumes — no special-casing anywhere.
func hostMountsToVolumes(h harness.Harness, containerUser, wsDir string, stderr io.Writer) []docker.Volume {
	var out []docker.Volume

	hostHome, err := os.UserHomeDir()
	if err != nil || hostHome == "" {
		return out
	}
	containerHome := "/home/" + containerUser

	for _, m := range h.HostMounts(harness.HostMountContext{WorkspaceDir: wsDir}) {
		hostPath, hostOK := joinUnderRoot(hostHome, m.HostRel)
		containerPath, ctrOK := joinUnderRoot(containerHome, m.ContainerRel)
		if !hostOK || !ctrOK {
			// A descriptor that escapes home is a programming bug in the
			// harness, not user input — skip it loudly rather than mount
			// something outside the intended root.
			fmt.Fprintf(stderr, "vibrate: warning: skipping host mount %q→%q for %s (path escapes home)\n",
				m.HostRel, m.ContainerRel, h.ID())
			continue
		}

		switch m.Kind {
		case harness.MountFileIfExists:
			if !isRegularFile(hostPath) {
				continue
			}
		case harness.MountDirIfExists:
			if !isDir(hostPath) {
				continue
			}
		case harness.MountDirEnsure:
			if !isDir(hostPath) {
				if err := os.MkdirAll(hostPath, 0o755); err != nil {
					// Non-fatal: a failed mkdir usually means odd host
					// perms, not a vibrator bug. Log and skip the mount.
					fmt.Fprintf(stderr, "vibrate: warning: couldn't create %s for session persistence: %v\n",
						hostPath, err)
					continue
				}
			}
		}

		out = append(out, docker.Volume{
			Host:      hostPath,
			Container: containerPath,
			ReadOnly:  m.ReadOnly,
		})
	}
	return out
}

// joinUnderRoot joins a forward-slash relative path onto an absolute
// root, returning (cleanedAbsolutePath, true) only when the result stays
// within root. A rel that climbs out via ".." yields ("", false). This
// is the guard that keeps a harness's HostMount descriptors from naming
// a path outside the user's (or container's) home dir.
func joinUnderRoot(root, rel string) (string, bool) {
	joined := filepath.Join(root, filepath.FromSlash(rel))
	cleaned := filepath.Clean(joined)
	if cleaned != root && !strings.HasPrefix(cleaned, root+string(os.PathSeparator)) {
		return "", false
	}
	return cleaned, true
}

// isRegularFile reports whether path exists and is a regular file (not a
// directory or socket). Same "any error = skip" semantics as isDir.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// buildOptionalMounts produces volumes that aren't tied to the claude
// state directory but are still useful when the corresponding host
// resource exists or the workspace's extensions ask for them:
//
//   - D6 (~/.aws → ~/.aws:ro): auto-mounts when the host has AWS
//     credentials. Read-only so a buggy container can't corrupt them.
//   - D7 (claude-mem per-workspace cache): only mounted when the
//     workspace's extensions include claude-mem. The cache lives at
//     ~/.cache/vibrator/claude-mem/<wsHash> on the host so each
//     workspace gets its own state — different workspaces don't share
//     vector embeddings, summaries, or temp files.
//
// Both are silent no-ops when their preconditions aren't met (no
// extensions claude-mem, no ~/.aws on host). `wsHash` scopes the
// claude-mem cache per workspace.
func buildOptionalMounts(containerUser string, extensions []string, identity *config.Identity, wsHash string, stderr io.Writer) []docker.Volume {
	var out []docker.Volume

	hostHome, err := os.UserHomeDir()
	if err != nil || hostHome == "" {
		return out
	}
	containerHome := "/home/" + containerUser

	// D6: AWS credentials passthrough. Read-only — the container
	// inherits host creds but can't rotate or wipe them.
	if hostAws := filepath.Join(hostHome, ".aws"); isDir(hostAws) {
		out = append(out, docker.Volume{
			Host:      hostAws,
			Container: containerHome + "/.aws",
			ReadOnly:  true,
		})
	}

	// D6b: host global git config passthrough. Read-only — the container's
	// global git config IS the host's, so when the agent runs `git init`
	// and `git commit` in a fresh repo it commits with the user's real
	// name + email instead of a bogus container default. Only the standard
	// ~/.gitconfig is forwarded; git reads it for identity (user.name /
	// user.email) without needing to write to it.
	//
	// Suppressed when [identity] is set: the whole point of an alias is to
	// keep the real email off the wire, so we must NOT mount a host
	// gitconfig that carries it. Identity instead flows in via the
	// GIT_*/EMAIL env vars and the entrypoint's git-config write.
	identitySet := identity != nil && (identity.Email != "" || identity.Name != "")
	if hostGitconfig := filepath.Join(hostHome, ".gitconfig"); !identitySet && isRegularFile(hostGitconfig) {
		out = append(out, docker.Volume{
			Host:      hostGitconfig,
			Container: containerHome + "/.gitconfig",
			ReadOnly:  true,
		})
	}

	// D7: claude-mem per-workspace cache. Only when claude-mem is
	// actually selected for this workspace.
	if hasExtension(extensions, "claude-mem") {
		// ~/.cache/vibrator/claude-mem/<wsHash> on the host. Living
		// under ~/.cache (XDG base spec) means a `rm -rf ~/.cache` by
		// the user wipes vibrator state along with everything else —
		// the right behavior for a cache directory.
		hostCache := filepath.Join(hostHome, ".cache", "vibrator", "claude-mem", wsHash)
		if !isDir(hostCache) {
			if err := os.MkdirAll(hostCache, 0o755); err != nil {
				fmt.Fprintf(stderr, "vibrate: warning: couldn't create %s for claude-mem cache: %v\n",
					hostCache, err)
				return out
			}
		}
		out = append(out, docker.Volume{
			Host:      hostCache,
			Container: containerHome + "/.claude-mem/cache",
			ReadOnly:  false,
		})
	}

	return out
}

// hasExtension reports whether `id` is in the workspace's extensions
// list. Membership check — extensions IDs are case-sensitive and the
// list is small enough that a linear scan is fine.
func hasExtension(extensions []string, id string) bool {
	for _, e := range extensions {
		if e == id {
			return true
		}
	}
	return false
}

// socketGroupGID returns the owning group GID of a unix socket file,
// formatted as a decimal string for `--group-add`. Returns "" on any
// failure (stat error, unsupported syscall.Stat_t cast, etc.) — the
// caller treats empty as "couldn't determine, skip group-add".
//
// Implemented as a `syscall.Stat_t` cast which is darwin/linux only
// (the only platforms vibrator supports — Windows would need a
// different approach but isn't on the roadmap).
func socketGroupGID(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d", st.Gid)
}

// dockerSocketCandidates lists host paths to probe for a docker socket,
// in priority order. Earlier entries win. Covers the common
// Mac/Linux/desktop-VM setups; users with exotic configs can override
// via $DOCKER_HOST (handled first in buildDockerSocketMount).
//
//	Docker Desktop:   ~/.docker/run/docker.sock
//	OrbStack:         ~/.orbstack/run/docker.sock
//	Colima default:   ~/.colima/default/docker.sock
//	Rancher Desktop:  ~/.rd/docker.sock
//	Native Linux:     /var/run/docker.sock
//
// All are unix domain sockets; we stat the path to confirm it really
// IS a socket before mounting.
var dockerSocketCandidates = []string{
	"~/.docker/run/docker.sock",
	"~/.orbstack/run/docker.sock",
	"~/.colima/default/docker.sock",
	"~/.rd/docker.sock",
	"/var/run/docker.sock",
}

// buildDockerSocketMount discovers the host docker socket and returns
// a (mount, group GID, true) when one is reachable. The container side
// is always `/var/run/docker.sock` — that's what every docker CLI
// looks for by default, so the user doesn't need to set DOCKER_HOST
// inside the container.
//
// Returns ("", "", false) when no socket is found. Side-effect-free.
//
// The group GID lets the launch code add the container user to a
// group with the same GID as the socket's owning group on the host —
// the standard "let the unprivileged user talk to docker without
// sudo" pattern. Empty string means "couldn't determine, skip the
// group-add" (the user falls back to `sudo docker ...`).
func buildDockerSocketMount(stderr io.Writer) (docker.Volume, string, bool) {
	candidates := []string{}
	// $DOCKER_HOST takes top priority. Format is `unix:///path/to/sock`
	// so strip the prefix when present. Clean the path and require it
	// to be absolute — a relative or dot-segment path would make the
	// bind-mount source depend on the current working directory.
	if dh := os.Getenv("DOCKER_HOST"); strings.HasPrefix(dh, "unix://") {
		p := filepath.Clean(strings.TrimPrefix(dh, "unix://"))
		if filepath.IsAbs(p) {
			candidates = append(candidates, p)
		}
	}
	home, _ := os.UserHomeDir()
	for _, c := range dockerSocketCandidates {
		// Expand leading "~/" — Go's filepath functions don't do shell
		// expansion automatically, so we handle it here for the
		// `~/.docker/run/docker.sock` style entries.
		if strings.HasPrefix(c, "~/") && home != "" {
			c = filepath.Join(home, c[2:])
		}
		candidates = append(candidates, c)
	}

	for _, path := range candidates {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		// Confirm it's actually a socket, not a regular file or
		// directory that happens to share the name.
		if info.Mode()&os.ModeSocket == 0 {
			continue
		}
		gid := socketGroupGID(path)

		// For VM-based runtimes (Colima, Rancher Desktop), the macOS socket
		// path is a proxy socket that only listens on the macOS side. Containers
		// run inside the Linux VM and cannot connect to a socket that only exists
		// in the macOS address space. Use /var/run/docker.sock as the host path
		// instead — Docker daemon (inside the VM) resolves that path to its own
		// actual socket, so the bind mount lands the real socket in the container.
		// The base image's sudo wrapper for docker handles group access.
		mountHostPath := path
		if det, err := runtime.Detect(runtime.Options{}); err == nil {
			if det.Runtime == runtime.Colima || det.Runtime == runtime.RancherDesktop {
				mountHostPath = "/var/run/docker.sock"
				gid = "" // GID is irrelevant: docker uses a sudo wrapper
			}
		}

		return docker.Volume{
			Host:      mountHostPath,
			Container: "/var/run/docker.sock",
			ReadOnly:  false,
		}, gid, true
	}
	return docker.Volume{}, "", false
}

// buildGPGAgentMount probes the host for a forwardable gpg-agent socket
// and returns the bind mount when one is available.
//
// "Forwardable" here means the user has configured `extra-socket` in
// `~/.gnupg/gpg-agent.conf` — that's gpg's standard mechanism for
// exposing a socket safe to pass into a container or remote session.
// The path is reported by `gpgconf --list-dirs agent-extra-socket`.
//
// The CONTAINER side gets the socket at `/gpg-agent-extra` by
// convention. The entrypoint script (step C5) symlinks
// from there to wherever gpg-inside-container expects its socket — so
// `git commit -S`, `gpg --sign`, etc. all "just work" with the host
// key without that key ever leaving the host.
//
// Returns (_, false) when gpgconf isn't installed, when the user hasn't
// configured an extra-socket, or when the socket isn't actually present
// (gpg-agent not running). All three are normal "no GPG forwarding"
// states — never an error.
func buildGPGAgentMount() (docker.Volume, bool) {
	gpgconf, err := exec.LookPath("gpgconf")
	if err != nil {
		return docker.Volume{}, false
	}
	out, err := exec.Command(gpgconf, "--list-dirs", "agent-extra-socket").Output()
	if err != nil {
		return docker.Volume{}, false
	}
	socket := strings.TrimSpace(string(out))
	if socket == "" {
		return docker.Volume{}, false
	}
	// Stat to confirm the socket exists and IS a socket (gpgconf
	// reports the expected path even when the agent isn't running, so
	// we can't trust the output alone).
	info, err := os.Stat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return docker.Volume{}, false
	}
	return docker.Volume{
		Host:      socket,
		Container: "/gpg-agent-extra",
		ReadOnly:  false,
	}, true
}

// isDir reports whether path is a directory. Any stat failure means
// "skip this mount".
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
