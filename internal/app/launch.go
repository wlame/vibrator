package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	gort "runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containerenv"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/integration"
	"github.com/wlame/vibrator/internal/localprovider"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/volumeset"
	"github.com/wlame/vibrator/internal/workspace"
)

// buildImage generates the Dockerfile fresh and shells out to
// `docker build`. The Dockerfile is piped via stdin (-f -); the build
// context is a per-build tempdir populated by PrepareBuildContext
// (NOT the user's workspace — that mount happens at `docker run`
// time, not `docker build` time).
func buildImage(ctx context.Context, dc docker.Client,
	dfSpec dockerfile.Spec, imageTag string, opts Options,
) error {
	out, err := dockerfile.Generate(dfSpec)
	if err != nil {
		return fmt.Errorf("generate dockerfile: %w", err)
	}

	// Stamped as a --label (not a Dockerfile LABEL) so the hash never
	// becomes self-referential: it fingerprints the generated Dockerfile
	// bytes, so baking it INTO those bytes would make every build
	// change its own target hash. See dockerfile.GeneratorHash.
	genHash, err := dockerfile.GeneratorHash(dfSpec)
	if err != nil {
		return fmt.Errorf("generator hash: %w", err)
	}

	ctxDir, cleanup, err := dockerfile.PrepareBuildContext()
	if err != nil {
		return fmt.Errorf("prepare build context: %w", err)
	}
	defer cleanup()

	// Materialize the per-harness integrations manifest into the build
	// context. The dockerfile generator emits an unconditional COPY
	// for this file, so it must exist before `docker build`. See
	// internal/integration/manifest.go for the schema + buildcontext.go
	// for the writer's overall contract.
	if err := dockerfile.WriteIntegrationsManifest(ctxDir, dfSpec.Harness.ID()); err != nil {
		return fmt.Errorf("write integrations manifest: %w", err)
	}

	fmt.Fprintf(opts.Stderr, "→ Building image %s (no-cache=%v) ...\n", imageTag, opts.Rebuild)

	return dc.Build(ctx, docker.BuildSpec{
		DockerfileBytes: out,
		ContextDir:      ctxDir,
		Tag:             imageTag,
		NoCache:         opts.Rebuild,
		BuildArgs: map[string]string{
			"USERNAME": dfSpec.Username,
			"HOST_UID": fmt.Sprintf("%d", dfSpec.HostUID),
			"HOST_GID": fmt.Sprintf("%d", dfSpec.HostGID),
		},
		Labels: map[string]string{GeneratorLabelKey: genHash},
		Stdout: opts.Stdout,
		Stderr: opts.Stderr,
	})
}

// runContainer translates a workspace + pin into a `docker run`
// invocation, mounts the workspace at the same absolute path, forwards
// auth + LLM env vars, and execs.
//
// `docker run` is INTERACTIVE here (-it) because the user is dropping
// into a shell session. When they exit, docker returns and we return
// normally.
//
// enabledExts is the list of resolved Extension entries (in the same
// order as pin.Extensions). Used to forward extension-declared
// `auth.env` host values into the container — without this plumbing,
// extensions like `codex-plugin-cc` that declare `auth.env:
// OPENAI_API_KEY` would silently fail at runtime because the host's
// env value never reaches the container.
func runContainer(ctx context.Context, dc docker.Client,
	imageTag, containerName, wsDir string,
	wsSpec workspace.Spec, pin config.Pin,
	enabledExts []*extensions.Entry, opts Options,
) error {
	wsHash := workspace.Fingerprint(wsSpec)

	// User-requested extra mounts (--mount / .vb `mounts`), resolved
	// fail-fast: a bad path aborts before we create anything. Resolved
	// here (not lower) so the fingerprint can go into the labels map.
	userMounts, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return err
	}

	// Assemble the complete container environment — harness auth/LLM/
	// extension vars, the [identity] override, pin.Env, WORKSPACE_PATH,
	// the claude-mem block, and the YOLO override, in that exact order.
	// See internal/containerenv for the assembly logic; Build's doc
	// comment repeats the order and why the YOLO override must stay last.
	envVars, err := containerenv.Build(pin, enabledExts, wsDir, opts.NoYolo)
	if err != nil {
		return err
	}

	labels := map[string]string{
		"vibrator.managed":   "true",
		"vibrator.harness":   pin.Harness,
		"vibrator.workspace": wsHash,
		"vibrator.path":      wsDir,
		// Records whether this container was created with the host docker
		// socket mounted (--dind). resolveAndLaunch reads it back to decide
		// whether a later invocation with a different --dind state must
		// recreate the container (the socket mount can't be added to a
		// live container).
		dindLabelKey: strconv.FormatBool(opts.DinD),
		// Fingerprint of the [identity] override this container was created
		// with (empty when none). Lets resolveAndLaunch recreate the
		// container when the alias changes — identity is injected at run
		// time, so a live container can't be retrofitted.
		identityLabelKey: identityFingerprint(pin),
		mountsLabelKey:   mount.Fingerprint(userMounts),
	}

	// Assemble the complete bind-mount set — workspace, harness host
	// mounts, optional auto-detected mounts, GPG agent socket, docker
	// socket (DinD), and the user's own --mount entries, in that order.
	// See internal/volumeset for the assembly logic and probing; the
	// harness lookup stays here so volumeset only ever sees a resolved
	// harness.Harness (or nil), never a bare ID string.
	h, _ := harness.ByID(pin.Harness)
	vs := volumeset.Build(volumeset.Request{
		Harness:       h,
		ContainerUser: defaultUsername(opts),
		WorkspaceDir:  wsDir,
		WorkspaceHash: wsHash,
		UserMounts:    userMounts,
		DinD:          opts.DinD,
		Extensions:    pin.Extensions,
		Identity:      pin.Identity,
	}, opts.Stderr)
	volumes := vs.Volumes
	dockerGroupAdd := vs.DockerGroupAdd
	extraDirs := vs.ExtraDirs
	volumeset.Announce(opts.Stderr, userMounts, volumeset.HarnessAutoAddsDirs(pin, extraDirs))

	fmt.Fprintf(opts.Stderr, "→ Creating container %s ...\n", containerName)

	// LoginMode: start detached with a long-running no-op CMD so the
	// entrypoint runs its full setup (config merge, rules, settings) before
	// we inject the auth login exec. The harness is launched separately via
	// execIntoContainer after the login step completes.
	if opts.LoginMode {
		return dc.Run(ctx, docker.RunSpec{
			Image:         imageTag,
			ContainerName: containerName,
			Hostname:      workspace.Hostname(wsDir),
			GroupAdd:      dockerGroupAdd,
			Detach:        true,
			Init:          true,
			ShmSize:       "2g",
			Volumes:       volumes,
			Env:           envVars,
			Labels:        labels,
			AddHosts:      []string{"host.docker.internal:host-gateway"},
			WorkingDir:    wsDir,
			Cmd:           []string{"sleep", "infinity"},
		})
	}

	// What to exec inside the new container: harness CLI (default) or
	// shell (vibrate shell). We pass an explicit Cmd to override the
	// image's CMD; the Dockerfile still bakes shell as CMD so a manual
	// `docker run <image>` from someone bypassing vibrate still gets a
	// sensible default.
	launchCmd, err := resolveLaunchCmd(pin, opts, extraDirs)
	if err != nil {
		return err
	}

	// Release the setup-phase workspace lock right before this blocking
	// interactive `docker run`. This is NOT "container creation is done" —
	// dc.Run below is what actually creates the container, so releasing
	// here means container creation itself happens unlocked. That's a
	// deliberate, benign race: a second `vibrate` racing this one can only
	// reach `docker run --name <containerName>` after us, and docker itself
	// enforces name uniqueness (the second invocation fails with "name
	// already in use" rather than corrupting anything). The alternative —
	// holding the lock through the interactive attach — would block a
	// legitimate second `vibrate` joining this now-live session, which is a
	// supported workflow (see internal/lockfile).
	opts.releaseLock()

	return dc.Run(ctx, docker.RunSpec{
		Image:         imageTag,
		ContainerName: containerName,
		Hostname:      workspace.Hostname(wsDir),
		GroupAdd:      dockerGroupAdd,
		Interactive:   true,
		Cmd:           launchCmd,
		// F1: --init wires tini as PID 1 inside the container. Without
		// it, processes left behind by the user's shell (orphan node
		// servers, dead playwright children, MCP servers killed mid-
		// stream) accumulate as zombies — visible as <defunct> entries
		// in ps and a slow leak of process-table slots. tini reaps them
		// and forwards signals (Ctrl-C reaches the foreground shell
		// rather than being eaten by docker's default PID-1 shim).
		Init: true,
		// F2: docker's default /dev/shm is 64MB. Playwright / Chromium
		// crashes mid-run when shared memory fills up (the symptom is
		// a cryptic "Target.attachToBrowserTarget failed" on the first
		// page that allocates ~50MB of canvas). 2GB is comfortably
		// above any single-page workload.
		ShmSize: "2g",
		Volumes: volumes,
		Env:     envVars,
		Labels:  labels,
		// host network keeps host.docker.internal cheap and lets
		// in-container tools reach host services without --add-host.
		// We use bridge instead of host to keep Linux/macOS behavior
		// uniform; --add-host below patches in host.docker.internal.
		AddHosts: []string{"host.docker.internal:host-gateway"},
		// Land in the workspace, not the user's $HOME — the workspace
		// is mounted at the same absolute path on both sides, so this
		// mirrors what `cd <project>` on the host would put you in.
		WorkingDir: wsDir,
		Stdin:      opts.Stdin,
		Stdout:     opts.Stdout,
		Stderr:     opts.Stderr,
	})
}

// execIntoContainer runs the chosen launch target inside an already-
// running (or just-started) container. wsDir is the workspace path on
// the host (also the path inside the container, since vibrator mounts
// at the same absolute path) — used to set --workdir so re-entries
// land in the project, not the user's $HOME.
//
// The launch target (harness CLI vs shell) comes from opts.LaunchTarget.
// Both targets are wrapped with claude-exec so the session-start hooks
// (integration manifest probes, transport switching) fire on every
// re-entry, not just on first `docker run`.
func execIntoContainer(ctx context.Context, dc docker.Client,
	containerName, wsDir string, pin config.Pin, opts Options,
) error {
	userMounts, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return err
	}
	// Container-side paths for the harness's add-dir args. Computed inline
	// rather than via volumeset.Build: unlike runContainer, this re-entry
	// path doesn't recreate the container's volumes, so pulling in Build
	// here would run its (side-effecting) host/optional-mount probing for
	// no reason.
	extraDirs := make([]string, 0, len(userMounts))
	for _, r := range userMounts {
		extraDirs = append(extraDirs, r.Path)
	}
	cmd, err := resolveLaunchCmd(pin, opts, extraDirs)
	if err != nil {
		return err
	}
	volumeset.Announce(opts.Stderr, userMounts, volumeset.HarnessAutoAddsDirs(pin, extraDirs))

	// Release the setup-phase workspace lock right before the blocking
	// interactive exec. Unlike runContainer's release (see its comment —
	// dc.Run there still has to CREATE the container), the container this
	// call execs into already exists by this point: either already running/
	// started above, or just created by runContainer's detached `docker run`
	// on the LoginMode handoff path — so there's no equivalent creation race
	// here. This is also the re-entry path for an already-running container
	// (resolveAndLaunch's "running"/"exited" branches), so a plain `docker
	// exec` re-attach never stays needlessly locked either.
	opts.releaseLock()

	// Pre-flight immediately before the exec: `docker exec` reserves no
	// exit code of its own for "the exec instance couldn't reach the
	// container" the way `docker run` reserves 125/126/127 (see
	// docker.ExitError's doc comment). A missing container, a
	// created-but-not-started one, or an unreachable daemon all make
	// `docker exec` itself exit 1 — indistinguishable, by code alone, from
	// the CONTAINED command exiting 1 (the single most common exit code a
	// real command produces). Without this check that ambiguity would make
	// every exec failure either misattributed to vibrate (if we guessed
	// "tool failure") or silently swallowed (if we guessed "contained
	// command", the status quo this fix replaces). Checking status right
	// here turns it into an unambiguous, attributable error instead of an
	// ambiguous exit code.
	//
	// resolveAndLaunch already inspected the container's status once before
	// deciding to reach this function, but that check and this exec are
	// separated by mount resolution, launch-cmd resolution, and (on the
	// LoginMode path) an entire login flow — plenty of time for an external
	// `docker rm`, a second vibrate instance, or a daemon restart to change
	// the container's state. This re-check is what closes that window.
	//
	// A container that disappears in the (much smaller) gap between THIS
	// check and the dc.Exec call below remains theoretically ambiguous —
	// accepted as no worse than today rather than chased further.
	if err := verifyContainerRunning(ctx, dc, containerName); err != nil {
		return err
	}

	return dc.Exec(ctx, docker.ExecSpec{
		Container:   containerName,
		Interactive: true,
		WorkingDir:  wsDir,
		// WORKSPACE_PATH is set at original `docker run` time so it's
		// already in the container's env, but exec'd shells inherit
		// from the docker exec invocation, not from the run-time env.
		// Re-pass it here so the welcome banner shows the right path
		// on re-entry to an existing container.
		//
		// VIBRATOR_YOLO_ARGS is re-passed for the same reason: re-entering
		// an already-running container via `docker exec` gets a fresh
		// shell env from THIS invocation, not from whatever `docker run`
		// set originally — so a --no-yolo toggled on a later `vibrate`
		// call against the same live container still overrides the
		// image's baked-in default.
		Env: []docker.EnvVar{
			{Name: "WORKSPACE_PATH", Value: wsDir},
			containerenv.YoloEnvVar(pin, opts.NoYolo),
		},
		Cmd:    cmd,
		Stdin:  opts.Stdin,
		Stdout: opts.Stdout,
		Stderr: opts.Stderr,
	})
}

// verifyContainerRunning confirms containerName currently resolves to a
// running container before the caller hands off to `docker exec`. Returns a
// specific, actionable error naming the container and its actual state
// (missing vs. present-but-stopped) when it doesn't — see the pre-flight
// comment in execIntoContainer for why this check exists.
func verifyContainerRunning(ctx context.Context, dc docker.Client, containerName string) error {
	status, err := dc.ContainerStatus(ctx, containerName)
	if err != nil {
		return fmt.Errorf("check container %s before exec: %w", containerName, err)
	}
	if status == "" {
		return fmt.Errorf(
			"container %s no longer exists (removed externally?) — run vibrate again to recreate it",
			containerName)
	}
	if status != "running" {
		return fmt.Errorf(
			"container %s is not running (status: %s) — run vibrate again to start it",
			containerName, status)
	}
	return nil
}

// resolveLaunchCmd builds the argv that runs inside the container,
// based on the requested LaunchTarget:
//
//   - LaunchHarness (default): the harness's own CLI — claude, codex,
//     opencode, or pi — wrapped with claude-exec.
//   - LaunchShell:             the user's shell (pin.Shell), wrapped
//     with claude-exec.
//
// Both wrap with claude-exec so the integrations manifest is reprocessed
// on every session start — without it, host-side service changes (e.g.,
// starting the Serena host server between sessions) wouldn't get picked
// up by an exec'd harness.
//
// extraDirs are appended as harness add-dir args on the LaunchHarness path (ignored for the shell).
//
// Unless opts.NoYolo is set, the harness's PermissionBypassArgs are appended
// on the LaunchHarness path, after the harness binary and before the
// add-dir args, so the container (not a per-prompt approval) is the trust
// boundary by default.
//
// Returns an error only for the harness path, and only when the
// registered harness has no LaunchCommand (a programming bug — every
// harness must declare one).
func resolveLaunchCmd(pin config.Pin, opts Options, extraDirs []string) ([]string, error) {
	switch opts.LaunchTarget.Effective() {
	case LaunchShell:
		shell := pin.Shell
		if shell == "" {
			shell = "zsh"
		}
		return []string{"/usr/local/bin/claude-exec", "/bin/" + shell}, nil

	case LaunchHarness:
		h, ok := harness.ByID(pin.Harness)
		if !ok {
			return nil, fmt.Errorf("harness %q not registered (build error?)", pin.Harness)
		}
		argv := h.LaunchCommand()
		if len(argv) == 0 {
			return nil, fmt.Errorf("harness %q declares no LaunchCommand", pin.Harness)
		}
		if !opts.NoYolo {
			argv = append(argv, h.PermissionBypassArgs()...)
		}
		argv = append(argv, h.ExtraDirArgs(extraDirs)...)
		return append([]string{"/usr/local/bin/claude-exec"}, argv...), nil
	}

	// Unreachable — Effective() normalizes "" to LaunchHarness.
	return nil, fmt.Errorf("unknown launch target %q", opts.LaunchTarget)
}

// ─── --login machinery ───────────────────────────────────────────────────────

// entrypointReadyPath is the sentinel file the entrypoint touches just before
// exec'ing the user's command. waitForEntrypoint polls for it to avoid racing
// claude auth login against the config-merge steps (section 2 of entrypoint.sh).
const entrypointReadyPath = "/tmp/.vibrator-entrypoint-done"

// waitForEntrypoint polls the container until entrypoint.sh drops its
// readiness sentinel (or times out after ~5 s). Non-fatal on timeout —
// the login exec simply races the tail of the entrypoint, which is
// an unlikely and low-risk scenario in practice.
func waitForEntrypoint(ctx context.Context, dc docker.Client, containerName string) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := dc.Exec(ctx, docker.ExecSpec{
			Container: containerName,
			Cmd:       []string{"test", "-f", entrypointReadyPath},
			Stdout:    io.Discard,
			Stderr:    io.Discard,
		})
		if err == nil {
			return nil
		}
		// Sleep, but bail immediately if the caller cancels (Ctrl-C).
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for entrypoint ready signal in %s", containerName)
}

// authURLWriter wraps an io.Writer and scans for a harness-declared auth URL
// marker (harness.LoginFlow.URLMarker). When found, it opens the URL in the
// host browser (best-effort, non-blocking). All bytes pass through unchanged
// so the user still sees the full output.
type authURLWriter struct {
	w      io.Writer
	marker string
	buf    []byte
	done   bool
}

// newAuthURLWriter constructs an authURLWriter that scrapes for marker
// (e.g. "If the browser didn't open, visit: ") in whatever passes through w.
func newAuthURLWriter(w io.Writer, marker string) *authURLWriter {
	return &authURLWriter{w: w, marker: marker}
}

func (a *authURLWriter) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	if a.done {
		return n, err
	}
	a.buf = append(a.buf, p...)
	if idx := bytes.Index(a.buf, []byte(a.marker)); idx >= 0 {
		rest := a.buf[idx+len(a.marker):]
		if end := bytes.IndexAny(rest, " \r\n\t"); end >= 0 {
			url := strings.TrimSpace(string(rest[:end]))
			if strings.HasPrefix(url, "https://") {
				a.done = true
				go openBrowser(url)
				a.buf = nil
			}
		}
	}
	// Prevent unbounded buffer growth while scanning.
	if len(a.buf) > 8192 {
		a.buf = a.buf[len(a.buf)-4096:]
	}
	return n, err
}

// openBrowser opens url in the host's default browser. Non-blocking and
// best-effort — a failure (no browser, wrong platform) is silently ignored
// because the URL is already visible in the terminal.
func openBrowser(url string) {
	var cmd string
	var args []string
	switch gort.GOOS {
	case "darwin":
		cmd, args = "open", []string{url}
	case "linux":
		cmd, args = "xdg-open", []string{url}
	case "windows":
		cmd, args = "cmd", []string{"/c", "start", url}
	default:
		return
	}
	_ = exec.Command(cmd, args...).Start()
}

// runLoginStep runs a harness's declared login flow (harness.LoginFlow)
// interactively (stdin connected, no TTY so stdout stays a pipe Go can scan).
// When the flow declares a URLMarker, it intercepts the OAuth URL and opens
// the host browser; when it declares a Writeback, it copies the resulting
// auth state back to the host so future launches are pre-authenticated
// without --login.
//
// flow == nil means the harness has no login flow wired — a defensive
// no-op, since validateLoginTarget's gate is expected to keep --login from
// reaching a harness without one.
//
// --login always runs the auth flow. We deliberately do NOT short-circuit when
// the host is already authenticated: passing --login is an explicit request to
// (re)authenticate — e.g. to switch accounts — so we honour it every time.
// Subsequent launches without --login still pick up the saved auth via the
// entrypoint's host→container config merge.
func runLoginStep(ctx context.Context, dc docker.Client, containerName, containerUser string,
	flow *harness.LoginFlow, opts Options,
) error {
	if flow == nil {
		return nil // gate guarantees non-nil before login; defensive no-op
	}

	fmt.Fprintf(opts.Stderr, "→ Running %s (browser will open automatically)…\n", strings.Join(flow.Command, " "))

	stdout := opts.Stdout
	if flow.URLMarker != "" {
		stdout = newAuthURLWriter(opts.Stdout, flow.URLMarker)
	}
	if err := dc.Exec(ctx, docker.ExecSpec{
		Container:   containerName,
		Interactive: true,
		NoTTY:       true, // -i only; stdout is a pipe we can scan for the URL
		Cmd:         flow.Command,
		Stdin:       opts.Stdin,
		Stdout:      stdout,
		Stderr:      opts.Stderr,
	}); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(flow.Command, " "), err)
	}

	if flow.Writeback != nil {
		fmt.Fprintln(opts.Stderr, "→ Login complete — saving auth state to host…")
		if wbErr := writebackAuthToHost(ctx, dc, containerName, containerUser, flow.Writeback); wbErr != nil {
			// Non-fatal: auth still works for this session; it just won't persist.
			fmt.Fprintf(opts.Stderr, "⚠  auth writeback failed (auth works this session only): %v\n", wbErr)
		}
	}
	return nil
}

// writebackAuthToHost reads the container's auth file (wb.ContainerRel, under
// /home/<containerUser>) and merges the fields it declares back into the
// host's copy (wb.HostRel, under the host's home dir). This makes the login
// state persist across container recreations: on the next launch the
// entrypoint merges the host config into the container config (D1 mount), so
// no re-authentication is needed.
func writebackAuthToHost(ctx context.Context, dc docker.Client, containerName, containerUser string,
	wb *harness.AuthWriteback,
) error {
	hostHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home: %w", err)
	}
	hostConfigPath := filepath.Join(hostHome, wb.HostRel)

	// Read the container's auth file.
	var containerBuf bytes.Buffer
	if err := dc.Exec(ctx, docker.ExecSpec{
		Container: containerName,
		Cmd:       []string{"cat", "/home/" + containerUser + "/" + wb.ContainerRel},
		Stdout:    &containerBuf,
		Stderr:    io.Discard,
	}); err != nil {
		return fmt.Errorf("read container %s: %w", wb.ContainerRel, err)
	}

	var cConfig map[string]json.RawMessage
	if err := json.Unmarshal(containerBuf.Bytes(), &cConfig); err != nil {
		return fmt.Errorf("parse container %s: %w", wb.ContainerRel, err)
	}

	// Read (or initialise) the host config. A host file that exists but
	// fails to parse ABORTS the writeback: silently continuing would
	// rewrite the host file with only the auth fields, erasing every
	// other setting the user has (theme, keybindings, MCP servers, ...).
	var hConfig map[string]json.RawMessage
	if data, err := os.ReadFile(hostConfigPath); err == nil {
		if uerr := json.Unmarshal(data, &hConfig); uerr != nil {
			return fmt.Errorf("host %s is not valid JSON — refusing writeback so it isn't overwritten: %w",
				hostConfigPath, uerr)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read host %s: %w", hostConfigPath, err)
	}
	if hConfig == nil {
		hConfig = make(map[string]json.RawMessage)
	}

	// Merge only the declared fields — empty Fields means "merge every
	// top-level key" (sorted for a stable merge order).
	fields := wb.Fields
	if len(fields) == 0 {
		for k := range cConfig {
			fields = append(fields, k)
		}
		sort.Strings(fields)
	}
	changed := false
	for _, key := range fields {
		if v, ok := cConfig[key]; ok && string(v) != "null" {
			hConfig[key] = v
			changed = true
		}
	}
	if !changed {
		return nil // nothing to write back
	}

	updated, err := json.MarshalIndent(hConfig, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal host config: %w", err)
	}
	return os.WriteFile(hostConfigPath, updated, 0o600)
}

// runIntegrationReadiness evaluates every LaunchCheck declared by registered
// integrations. It replaces the old hard-fail runLaunchPrereqs with a
// user-friendly model:
//
//   - Each failing check prints a warning with a fix hint and the exact
//     command to run.
//   - Checks with FixNow set offer an inline "[y/N] Bootstrap now?" prompt
//     when stdin is a terminal. On confirmation the fix runs, the result is
//     merged into the pin, and the updated pin (plus a dirty flag) are
//     returned so the caller can persist it before launching.
//   - A failing check NEVER aborts the launch — the integration is simply
//     dormant. The user always reaches their container.
//
// Returns (pin, dirty, err). dirty is true when a FixNow ran successfully
// and the pin was updated; the caller should re-persist to .vb.
func runIntegrationReadiness(
	ctx context.Context,
	pin config.Pin,
	wsDir string,
	opts Options,
) (config.Pin, bool, error) {
	all := integration.All()
	if len(all) == 0 {
		return pin, false, nil
	}

	hostname, _ := os.Hostname()
	lc := integration.LaunchCheckContext{
		WsDir:        wsDir,
		ProjectName:  filepath.Base(wsDir),
		Hostname:     hostname,
		Extensions:   pin.Extensions,
		Prereqs:      pin.Prereqs,
		Integrations: pin.Integrations,
	}

	pinDirty := false

	for _, integ := range all {
		if len(integ.LaunchChecks) == 0 {
			continue
		}
		for _, check := range integ.LaunchChecks {
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			result := check.Check(probeCtx, lc)
			cancel()

			if result.OK {
				continue
			}

			// Print the warning block.
			fmt.Fprintf(opts.Stderr, "\n  ⚠  [%s] %s\n", integ.ID, result.Message)
			if result.Hint != "" {
				fmt.Fprintf(opts.Stderr, "     hint: %s\n", result.Hint)
			}
			if result.FixCmd != "" {
				fmt.Fprintf(opts.Stderr, "     run:  %s\n", result.FixCmd)
			}

			// Offer inline fix when available and stdin is a terminal.
			if result.FixNow != nil && isStdinTTY(opts.Stdin) {
				fmt.Fprintf(opts.Stderr, "     Bootstrap now? [y/N] ")
				var answer string
				_, _ = fmt.Fscanln(opts.Stdin, &answer)
				if strings.ToLower(strings.TrimSpace(answer)) == "y" {
					prereqID, res, fixErr := result.FixNow(ctx, lc)
					if fixErr != nil {
						fmt.Fprintf(opts.Stderr, "     ✗ bootstrap failed: %v\n", fixErr)
					} else if prereqID != "" {
						if pin.Prereqs == nil {
							pin.Prereqs = make(map[string]map[string]string)
						}
						pin.Prereqs[prereqID] = res
						lc.Prereqs = pin.Prereqs // keep context fresh for subsequent checks
						pinDirty = true
						fmt.Fprintf(opts.Stderr, "     ✓ bootstrap complete — key saved to .vb\n")
					}
				}
			}
		}
	}

	fmt.Fprintln(opts.Stderr) // blank line after any warnings
	return pin, pinDirty, nil
}

// isStdinTTY reports whether in is an *os.File pointing at a character
// device (a real terminal). Returns false for pipes, buffers, and nil.
func isStdinTTY(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// ensureLLMProviderRunning launches the host-side local provider if the
// pin specifies one (Ollama / LM Studio). For cloud providers this is
// a no-op.
//
// The function returns an error if the local provider can't be
// reached AND can't be auto-started — abort the launch rather than
// running a container that will immediately fail.
func ensureLLMProviderRunning(ctx context.Context, pin config.Pin, stderr io.Writer) error {
	if pin.LLM == nil {
		return nil
	}
	p, ok := localprovider.ByID(pin.LLM.Provider)
	if !ok {
		// Not a local provider — nothing to start.
		return nil
	}
	url := pin.LLM.BaseURL
	if url == "" {
		url = p.DefaultURL()
	}
	fmt.Fprintf(stderr, "→ Ensuring %s is running at %s ...\n", p.Name(), url)

	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := p.EnsureRunning(startCtx, url, pin.LLM.Model); err != nil {
		return fmt.Errorf("local provider %s not reachable: %w", p.Name(), err)
	}
	fmt.Fprintf(stderr, "  ✓ %s reachable\n", p.Name())
	return nil
}
