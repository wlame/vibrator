// Package docker is a thin abstraction over the `docker` CLI. The whole tool
// shells out rather than using the official Go SDK — see docs/plans for the
// rationale (binary size, CLI stability, mockability).
//
// Client is an interface so unit tests can use a stub (mock.go) instead of
// touching the real daemon. Integration tests use the real CLIClient.
//
// Spec structs (BuildSpec, RunSpec, ExecSpec) carry the user-set knobs of
// each operation. They intentionally don't expose every `docker run` flag —
// only the ones vibrator actually uses.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// jsonStdUnmarshal is a typed alias to encoding/json's Unmarshal so the
// tiny wrapper in parseDockerImageJSON/parseDockerContainerJSON doesn't
// need to import encoding/json itself.
var jsonStdUnmarshal = json.Unmarshal

// EnvVar is a host-environment value forwarded into the container.
type EnvVar struct {
	Name, Value string
}

// Volume is a single bind mount, e.g. /host/path:/container/path[:ro].
type Volume struct {
	Host      string
	Container string
	ReadOnly  bool
}

// String renders a Volume in the form docker expects on the command line.
func (v Volume) String() string {
	s := v.Host + ":" + v.Container
	if v.ReadOnly {
		s += ":ro"
	}
	return s
}

// BuildSpec describes a `docker build` invocation.
type BuildSpec struct {
	// Either DockerfilePath OR DockerfileBytes must be set. If both are set,
	// DockerfilePath wins. DockerfileBytes is for inline builds where the
	// generator hasn't (or shouldn't) write to disk.
	DockerfilePath  string
	DockerfileBytes []byte

	// ContextDir is the build context. Required.
	ContextDir string

	// Tag is the resulting image tag. Required.
	Tag string

	// BuildArgs become --build-arg flags. Iteration order is sorted at emit
	// time so two equivalent BuildSpecs produce the same command line.
	BuildArgs map[string]string

	// NoCache forces --no-cache. Drastically slows the build; reserve for
	// --rebuild user requests.
	NoCache bool

	// Labels become --label repeated, sorted for reproducible command
	// lines. Distinct from BuildArgs: labels attach metadata to the
	// resulting image (readable via `docker image inspect`/ImageLabel)
	// without becoming part of the build's ARG surface.
	Labels map[string]string

	// Stdout/Stderr stream the build output. nil = discard.
	Stdout, Stderr io.Writer
}

// RunSpec describes a `docker run` invocation. Captures the cross-section
// of flags vibrator actually uses; we don't try to mirror docker's full
// flag surface.
type RunSpec struct {
	Image         string            // image:tag — required
	ContainerName string            // --name — optional but recommended
	Interactive   bool              // -it
	Detach        bool              // -d
	Remove        bool              // --rm
	Network       string            // --network (e.g. "host" or "bridge")
	Privileged    bool              // --privileged (escape hatch only)
	Init          bool              // --init (zombie reaper)
	ShmSize       string            // --shm-size (e.g. "2g")
	SecurityOpts  []string          // --security-opt entries
	CapAdd        []string          // --cap-add (e.g. SYS_ADMIN for dind)
	GroupAdd      []string          // --group-add (e.g. host's docker GID for socket access)
	AddHosts      []string          // --add-host entries (e.g. "host.docker.internal:host-gateway")
	Volumes       []Volume          // -v repeated
	Env           []EnvVar          // -e repeated
	Labels        map[string]string // --label repeated
	WorkingDir    string            // --workdir (cwd inside the container)
	Hostname      string            // --hostname (RFC 1123 — letters, digits, hyphens; max 63 chars)
	Cmd           []string          // command + args inside the container

	// I/O streams. nil stdin/stdout/stderr connect to the real process
	// streams when Interactive is true. Otherwise nil = discard.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// ExecSpec describes a `docker exec` invocation.
type ExecSpec struct {
	Container      string
	Interactive    bool // -it: allocate PTY + keep stdin open
	NoTTY          bool // when true with Interactive, use only -i (no -t); allows stdout interception
	Env            []EnvVar
	WorkingDir     string // --workdir (cwd inside the container)
	Cmd            []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Client is the interface implemented by CLIClient (production) and Mock
// (tests). Methods take a context for cancellation and timeouts.
type Client interface {
	// Info verifies the docker daemon is reachable. Returns nil if reachable,
	// non-nil on failure. We deliberately don't return server info — most
	// callers just want a liveness check before proceeding.
	Info(ctx context.Context) error

	// Build runs `docker build`. Streams output to spec.Stdout/Stderr.
	Build(ctx context.Context, spec BuildSpec) error

	// Run starts a new container. If spec.Detach is false, blocks until the
	// container exits.
	Run(ctx context.Context, spec RunSpec) error

	// Exec runs a command in a running container.
	Exec(ctx context.Context, spec ExecSpec) error

	// Start starts a stopped container by name or ID.
	Start(ctx context.Context, nameOrID string) error

	// ImageExists reports whether an image with this tag exists locally.
	ImageExists(ctx context.Context, image string) (bool, error)

	// ContainerStatus returns the docker-reported status of a container by
	// name (e.g., "running", "exited"). Returns ("", nil) — NOT an error —
	// when the container doesn't exist. Callers should distinguish via the
	// empty-string return.
	ContainerStatus(ctx context.Context, name string) (string, error)

	// ContainerLabel returns the value of a single label on a container by
	// name. Returns ("", nil) when the container or the label is absent —
	// callers treat "missing" and "empty" identically.
	ContainerLabel(ctx context.Context, name, key string) (string, error)

	// ImageLabel returns the value of one label on an image, or "" if
	// the image has no such label.
	ImageLabel(ctx context.Context, image, key string) (string, error)

	// ListImages returns vibrator-managed images filtered by label. The
	// labelFilter is a "key=value" string passed to `--filter label=...`.
	// Used by `vibrate variants list` and by the launch orchestrator for
	// multi-variant detection.
	ListImages(ctx context.Context, labelFilter string) ([]ImageInfo, error)

	// ListContainers returns containers filtered by label. Like
	// ListImages, labelFilter is "key=value". Includes stopped containers.
	ListContainers(ctx context.Context, labelFilter string) ([]ContainerInfo, error)

	// Remove deletes an image or container by name/ID. kind selects
	// `docker image rm` vs `docker rm` (or `rm -f` when force=true).
	Remove(ctx context.Context, kind RemoveKind, nameOrID string, force bool) error
}

// ImageInfo is a minimal summary of a docker image, returned by
// ListImages.
type ImageInfo struct {
	// Tag is the human-readable tag, e.g. "vb-claude-code-full-abc12345:latest".
	Tag string

	// ID is the docker image ID (sha256 prefix). Used for force-removal
	// when tag matching is ambiguous.
	ID string

	// Labels are the image labels (parsed from `--format` JSON output).
	Labels map[string]string

	// CreatedAt is the image creation time string, as docker reports it
	// ("2 hours ago", "3 days ago"). Not parsed — used as-is in listings.
	CreatedAt string

	// SizeHuman is the docker-reported size (e.g. "1.2GB").
	SizeHuman string
}

// ContainerInfo is a minimal summary of a docker container.
type ContainerInfo struct {
	Name      string
	ID        string
	Image     string
	Status    string // "running", "exited", etc.
	Labels    map[string]string
	CreatedAt string
}

// RemoveKind selects between container and image removal.
type RemoveKind string

const (
	RemoveImage     RemoveKind = "image"
	RemoveContainer RemoveKind = "container"
)

// CLIClient is the production Client backed by `os/exec`. Construct with
// NewCLIClient(); the zero value is intentionally unusable so we can extend
// it with fields later without breaking callers.
type CLIClient struct {
	// DockerPath is the resolved path to the docker binary. Populated by
	// NewCLIClient; tests can override it to point at a stub script.
	DockerPath string
}

// NewCLIClient resolves the docker binary path and returns a CLIClient.
// Returns an error if docker isn't on $PATH.
func NewCLIClient() (*CLIClient, error) {
	path, err := exec.LookPath("docker")
	if err != nil {
		return nil, fmt.Errorf("docker CLI not found on $PATH: %w", err)
	}
	return &CLIClient{DockerPath: path}, nil
}

// --- Inspectors (return-data methods) ---

// Info shells out to `docker info` and returns nil if it succeeds. We don't
// parse the output — the success of the command is the liveness signal.
func (c *CLIClient) Info(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, c.DockerPath, "info")
	// Discard the (verbose) output; we only care about the exit code.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker info: %w", err)
	}
	return nil
}

// ImageExists uses `docker image inspect` which exits 0 if the image is
// present and 1 if it isn't. We translate exit-1 into (false, nil) so
// callers can `if exists, _ := c.ImageExists(...); !exists { ... }`.
func (c *CLIClient) ImageExists(ctx context.Context, image string) (bool, error) {
	cmd := exec.CommandContext(ctx, c.DockerPath, "image", "inspect", "--format", "{{.Id}}", image)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			// exit 1 specifically = not found
			return false, nil
		}
		return false, fmt.Errorf("docker image inspect %s: %w", image, err)
	}
	return true, nil
}

// ContainerStatus uses `docker container inspect --format {{.State.Status}}`.
// Container not found → ("", nil). Found → ("running"|"exited"|..., nil).
func (c *CLIClient) ContainerStatus(ctx context.Context, name string) (string, error) {
	cmd := exec.CommandContext(ctx, c.DockerPath,
		"container", "inspect", "--format", "{{.State.Status}}", name)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			// Inspect returns exit 1 with "No such container" on stderr
			// when the container doesn't exist. We treat that as a
			// non-error: container simply not present.
			if strings.Contains(string(ee.Stderr), "No such container") {
				return "", nil
			}
		}
		return "", fmt.Errorf("docker container inspect %s: %w", name, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ContainerLabel returns a single label's value via `docker inspect`. A
// missing container OR a missing label both resolve to ("", nil): the Go
// template `index` on an absent key prints "<no value>", which we map to
// "" so callers can't accidentally treat the sentinel as a real value.
func (c *CLIClient) ContainerLabel(ctx context.Context, name, key string) (string, error) {
	cmd := exec.CommandContext(ctx, c.DockerPath,
		"container", "inspect", "--format",
		fmt.Sprintf("{{index .Config.Labels %q}}", key), name)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if strings.Contains(string(ee.Stderr), "No such container") {
				return "", nil
			}
		}
		return "", fmt.Errorf("docker container inspect %s (label %s): %w", name, key, err)
	}
	v := strings.TrimSpace(string(out))
	if v == "<no value>" {
		return "", nil
	}
	return v, nil
}

// ImageLabel returns a single label's value via `docker image inspect`,
// mirroring ContainerLabel's semantics: a missing image OR a missing
// label both resolve to ("", nil).
func (c *CLIClient) ImageLabel(ctx context.Context, image, key string) (string, error) {
	cmd := exec.CommandContext(ctx, c.DockerPath,
		"image", "inspect", "--format",
		fmt.Sprintf("{{index .Config.Labels %q}}", key), image)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if strings.Contains(string(ee.Stderr), "No such image") {
				return "", nil
			}
		}
		return "", fmt.Errorf("docker image inspect %s (label %s): %w", image, key, err)
	}
	v := strings.TrimSpace(string(out))
	if v == "<no value>" {
		return "", nil
	}
	return v, nil
}

// --- Action methods ---

// Build runs `docker build`. Output streams to spec.Stdout/Stderr.
//
// When DockerfilePath is empty, we pipe DockerfileBytes via stdin and use
// `-f -`, which lets us build deterministically without touching disk.
func (c *CLIClient) Build(ctx context.Context, spec BuildSpec) error {
	args := []string{"build"}

	// Build args, sorted for stable command-line output.
	for _, k := range sortedMapKeys(spec.BuildArgs) {
		args = append(args, "--build-arg", k+"="+spec.BuildArgs[k])
	}
	if spec.NoCache {
		args = append(args, "--no-cache")
	}
	for _, k := range sortedMapKeys(spec.Labels) {
		args = append(args, "--label", k+"="+spec.Labels[k])
	}
	args = append(args, "-t", spec.Tag)

	// Dockerfile + context handling: either path or stdin.
	switch {
	case spec.DockerfilePath != "":
		args = append(args, "-f", spec.DockerfilePath, spec.ContextDir)
	case len(spec.DockerfileBytes) > 0:
		args = append(args, "-f", "-", spec.ContextDir)
	default:
		return errors.New("docker build: both DockerfilePath and DockerfileBytes are empty")
	}

	cmd := exec.CommandContext(ctx, c.DockerPath, args...)
	if len(spec.DockerfileBytes) > 0 {
		cmd.Stdin = strings.NewReader(string(spec.DockerfileBytes))
	}
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return cmd.Run()
}

// Run translates RunSpec into `docker run ...` arguments and execs.
func (c *CLIClient) Run(ctx context.Context, spec RunSpec) error {
	args := buildRunFlags(spec)

	// Belt-and-suspenders env delivery: name-only -e (envArgs, already in
	// args via buildRunFlags) resolves from the docker CLI's own process
	// environment, which cmd.Env below supplies. --env-file additionally
	// supplies the same values via a file docker reads directly, which
	// keeps working even when something between us and the real docker
	// client (e.g. a sudo wrapper) strips cmd.Env first. See WriteEnvFile.
	envFile, cleanup, err := WriteEnvFile(spec.Env)
	if err != nil {
		return fmt.Errorf("docker run: %w", err)
	}
	defer cleanup()
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	args = append(args, spec.Image)
	args = append(args, spec.Cmd...)

	cmd := exec.CommandContext(ctx, c.DockerPath, args...)
	if len(spec.Env) > 0 {
		// Values never touch argv (see envArgs) — they ride along in the
		// subprocess's own environment instead. os.Environ() is inherited
		// first so PATH etc. still resolve; per exec.Cmd's Env doc, when a
		// key is duplicated only the LAST value wins, so the overrides
		// safely take precedence over any same-named host var.
		cmd.Env = append(os.Environ(), envPairs(spec.Env)...)
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return wrapExit("run", cmd.Run())
}

// Exec translates ExecSpec into `docker exec ...` arguments and execs.
func (c *CLIClient) Exec(ctx context.Context, spec ExecSpec) error {
	args := []string{"exec"}
	if spec.Interactive {
		if spec.NoTTY {
			args = append(args, "-i") // stdin only; stdout remains a pipe Go can intercept
		} else {
			args = append(args, "-it")
		}
	}
	args = append(args, envArgs(spec.Env)...)
	if spec.WorkingDir != "" {
		args = append(args, "--workdir", spec.WorkingDir)
	}

	envFile, cleanup, err := WriteEnvFile(spec.Env)
	if err != nil {
		return fmt.Errorf("docker exec: %w", err)
	}
	defer cleanup()
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	args = append(args, spec.Container)
	args = append(args, spec.Cmd...)

	cmd := exec.CommandContext(ctx, c.DockerPath, args...)
	if len(spec.Env) > 0 {
		cmd.Env = append(os.Environ(), envPairs(spec.Env)...)
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return wrapExit("exec", cmd.Run())
}

// ListImages shells out to `docker images --filter label=<labelFilter>
// --format <json>` and parses the JSON-per-line output. Empty result
// when no images match — caller decides whether that's an error.
func (c *CLIClient) ListImages(ctx context.Context, labelFilter string) ([]ImageInfo, error) {
	args := []string{"images"}
	if labelFilter != "" {
		args = append(args, "--filter", "label="+labelFilter)
	}
	args = append(args, "--format", "{{json .}}")

	out, err := exec.CommandContext(ctx, c.DockerPath, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker images: %w", err)
	}
	return parseDockerImageJSON(out, c, ctx)
}

// ListContainers shells out to `docker ps -a --filter label=...
// --format json`. Includes stopped/exited containers.
func (c *CLIClient) ListContainers(ctx context.Context, labelFilter string) ([]ContainerInfo, error) {
	args := []string{"ps", "-a"}
	if labelFilter != "" {
		args = append(args, "--filter", "label="+labelFilter)
	}
	args = append(args, "--format", "{{json .}}")

	out, err := exec.CommandContext(ctx, c.DockerPath, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	return parseDockerContainerJSON(out, c, ctx)
}

// Remove deletes a container or image. When force=true, also kills
// running containers / forces image removal even when referenced.
func (c *CLIClient) Remove(ctx context.Context, kind RemoveKind, nameOrID string, force bool) error {
	var args []string
	switch kind {
	case RemoveImage:
		args = []string{"image", "rm"}
	case RemoveContainer:
		args = []string{"rm"}
	default:
		return fmt.Errorf("docker Remove: unknown kind %q", kind)
	}
	if force {
		args = append(args, "-f")
	}
	args = append(args, nameOrID)
	cmd := exec.CommandContext(ctx, c.DockerPath, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker %s rm %s: %w (output: %s)",
			kind, nameOrID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// parseDockerImageJSON parses the `--format {{json .}}` newline-
// delimited output. We fetch the labels separately via `docker image
// inspect` (the listing format doesn't include the full label map).
func parseDockerImageJSON(raw []byte, c *CLIClient, ctx context.Context) ([]ImageInfo, error) {
	type listed struct {
		Repository, Tag, ID, CreatedSince, Size string
	}
	var out []ImageInfo
	for _, line := range splitNonEmptyLines(raw) {
		var l listed
		if err := jsonUnmarshal(line, &l); err != nil {
			return nil, fmt.Errorf("parse images JSON: %w", err)
		}
		info := ImageInfo{
			Tag:       l.Repository + ":" + l.Tag,
			ID:        l.ID,
			CreatedAt: l.CreatedSince,
			SizeHuman: l.Size,
		}
		// Pull labels via inspect — best-effort; failures don't abort
		// the listing.
		if labels, err := inspectLabels(ctx, c, "image", l.ID); err == nil {
			info.Labels = labels
		}
		out = append(out, info)
	}
	return out, nil
}

// parseDockerContainerJSON parses `docker ps -a --format {{json .}}`.
func parseDockerContainerJSON(raw []byte, c *CLIClient, ctx context.Context) ([]ContainerInfo, error) {
	type listed struct {
		Names, ID, Image, Status, CreatedAt string
	}
	var out []ContainerInfo
	for _, line := range splitNonEmptyLines(raw) {
		var l listed
		if err := jsonUnmarshal(line, &l); err != nil {
			return nil, fmt.Errorf("parse ps JSON: %w", err)
		}
		info := ContainerInfo{
			Name:      l.Names,
			ID:        l.ID,
			Image:     l.Image,
			Status:    l.Status,
			CreatedAt: l.CreatedAt,
		}
		if labels, err := inspectLabels(ctx, c, "container", l.ID); err == nil {
			info.Labels = labels
		}
		out = append(out, info)
	}
	return out, nil
}

// inspectLabels runs `docker <kind> inspect --format {{json .Config.Labels}}`
// and returns the parsed label map. Used to enrich the bare listing
// output with our `vibrator.*` labels.
func inspectLabels(ctx context.Context, c *CLIClient, kind, id string) (map[string]string, error) {
	cmd := exec.CommandContext(ctx, c.DockerPath, kind, "inspect",
		"--format", "{{json .Config.Labels}}", id)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var labels map[string]string
	if err := jsonUnmarshal(strings.TrimSpace(string(out)), &labels); err != nil {
		return nil, err
	}
	return labels, nil
}

// splitNonEmptyLines splits raw into non-empty trimmed lines.
func splitNonEmptyLines(raw []byte) []string {
	var out []string
	for _, l := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(l)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// jsonUnmarshal is a tiny wrapper to avoid pulling the import into the
// public API surface; the body uses encoding/json directly.
func jsonUnmarshal(s string, dst any) error {
	return jsonStdUnmarshal([]byte(s), dst)
}

// Start starts a stopped container.
func (c *CLIClient) Start(ctx context.Context, nameOrID string) error {
	cmd := exec.CommandContext(ctx, c.DockerPath, "start", nameOrID)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker start %s: %w", nameOrID, err)
	}
	return nil
}

// buildRunArgs is split out so the mock can mirror the same flag-ordering
// logic for assertion-friendly call traces. It's a thin wrapper over
// buildRunFlags — split out so CLIClient.Run can splice a --env-file flag
// in just before the image/cmd tail (see WriteEnvFile) without fragile
// string-index math over a fully-assembled slice.
func buildRunArgs(spec RunSpec) []string {
	args := buildRunFlags(spec)
	args = append(args, spec.Image)
	args = append(args, spec.Cmd...)
	return args
}

// buildRunFlags returns every `docker run` flag EXCEPT the trailing
// image + command, i.e., everything that must precede the image argument
// on the command line.
func buildRunFlags(spec RunSpec) []string {
	args := []string{"run"}
	if spec.Remove {
		args = append(args, "--rm")
	}
	if spec.Interactive {
		args = append(args, "-it")
	} else if spec.Stdin != nil {
		// Attach stdin without allocating a pseudo-TTY. Required for
		// one-shot containers that read from a pipe (e.g. the psql
		// bootstrap): without -i the container's stdin is /dev/null even
		// when the parent process has data to send.
		args = append(args, "-i")
	}
	if spec.Detach {
		args = append(args, "-d")
	}
	if spec.Privileged {
		args = append(args, "--privileged")
	}
	if spec.Init {
		args = append(args, "--init")
	}
	if spec.ShmSize != "" {
		args = append(args, "--shm-size", spec.ShmSize)
	}
	if spec.Network != "" {
		args = append(args, "--network", spec.Network)
	}
	for _, s := range spec.SecurityOpts {
		args = append(args, "--security-opt", s)
	}
	for _, c := range spec.CapAdd {
		args = append(args, "--cap-add", c)
	}
	for _, g := range spec.GroupAdd {
		args = append(args, "--group-add", g)
	}
	for _, h := range spec.AddHosts {
		args = append(args, "--add-host", h)
	}
	if spec.ContainerName != "" {
		args = append(args, "--name", spec.ContainerName)
	}
	if spec.Hostname != "" {
		args = append(args, "--hostname", spec.Hostname)
	}
	for _, k := range sortedMapKeys(spec.Labels) {
		args = append(args, "--label", k+"="+spec.Labels[k])
	}
	args = append(args, envArgs(spec.Env)...)
	for _, v := range spec.Volumes {
		args = append(args, "-v", v.String())
	}
	if spec.WorkingDir != "" {
		args = append(args, "--workdir", spec.WorkingDir)
	}
	return args
}

// envArgs emits name-only -e flags: the docker CLI resolves each name
// against ITS OWN process environment, so secret values never appear in
// argv (visible via ps and /proc/*/cmdline). envPairs supplies those values
// to the subprocess env. Residual exposure: `docker inspect` still shows
// container env regardless of how it was passed — inherent to container env
// vars, not specific to this mechanism. See "How forwarded values reach the
// container, and their residual exposure" in
// docs/reference/environment-variables.md.
func envArgs(env []EnvVar) []string {
	var args []string
	for _, e := range env {
		args = append(args, "-e", e.Name)
	}
	return args
}

// envPairs renders env as NAME=VALUE pairs suitable for exec.Cmd.Env.
func envPairs(env []EnvVar) []string {
	var pairs []string
	for _, e := range env {
		pairs = append(pairs, e.Name+"="+e.Value)
	}
	return pairs
}

// WriteEnvFile persists env as NAME=VALUE lines in a private (mode 0600)
// temp file and returns its path plus a cleanup func that removes it.
// Returns ("", a no-op cleanup, nil) when env is empty — callers can call
// cleanup unconditionally.
//
// This exists ALONGSIDE the name-only -e mechanism (envArgs) rather than
// replacing it, because that mechanism depends on the docker CLI process
// inheriting our cmd.Env — and at least one real, reachable docker
// installation doesn't: a `docker` on $PATH that's actually
// `exec sudo docker "$@"` (common when the invoking user isn't in the
// `docker` group). sudo's default env_reset policy strips the caller's
// environment before the real docker client ever runs, so SECRETX=value
// set via cmd.Env never reaches it — even though nothing in our code did
// anything wrong. --env-file sidesteps this entirely: docker reads the
// file itself from a path we hand it, independent of whatever environment
// sudo (or any other wrapping layer) decided to preserve. Verified live
// against both `docker run` and `docker exec` in exactly that sudo-wrapped
// configuration.
//
// Exported so callers outside this package that assemble their own
// `docker run` argv directly (e.g. integration.DockerRuntime, which has no
// docker.Client of its own) can reuse this exact mechanism instead of
// duplicating tempfile-permission-and-cleanup logic.
//
// Rejects any value containing '\n': the env-file format is one NAME=VALUE
// pair per line, so an embedded newline would split a single value across
// lines — silently truncating it (and turning the remainder into a bogus,
// likely-ignored line) rather than failing loudly. Returning an error that
// names the offending variable is far preferable to shipping a corrupted or
// partially-unset secret.
func WriteEnvFile(env []EnvVar) (path string, cleanup func(), err error) {
	noop := func() {}
	if len(env) == 0 {
		return "", noop, nil
	}
	for _, e := range env {
		if strings.Contains(e.Value, "\n") {
			return "", noop, fmt.Errorf(
				"env var %s: value contains a newline, which would corrupt the docker --env-file format", e.Name)
		}
	}
	f, err := os.CreateTemp("", "vibrator-env-*")
	if err != nil {
		return "", noop, fmt.Errorf("create env file: %w", err)
	}
	cleanup = func() { _ = os.Remove(f.Name()) }
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		cleanup()
		return "", noop, fmt.Errorf("chmod env file: %w", err)
	}
	for _, pair := range envPairs(env) {
		if _, err := fmt.Fprintln(f, pair); err != nil {
			_ = f.Close()
			cleanup()
			return "", noop, fmt.Errorf("write env file: %w", err)
		}
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", noop, fmt.Errorf("close env file: %w", err)
	}
	return f.Name(), cleanup, nil
}

// sortedMapKeys returns the keys of m in lexicographic order. Used wherever
// a flag's emission order matters for reproducibility.
func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
