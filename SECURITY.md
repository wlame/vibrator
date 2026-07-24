# Security Policy

## Supported versions

Only the **latest GitHub release** is supported with security fixes. There is
no long-term-support branch — upgrade to the newest release to pick up a fix.

## Reporting a vulnerability

Please report security issues **privately**, using
[GitHub's private vulnerability reporting](https://github.com/wlame/vibrator/security/advisories/new)
on `wlame/vibrator` (Security tab → "Report a vulnerability"). Do not open a
public issue for a suspected vulnerability.

Include what you'd include in any good bug report: the affected version, a
reproduction (a `.vb` file and the command you ran is usually enough), and
what you expected vs. observed.

You should expect an initial response within **5 business days**. This is a
single-maintainer project, so please be patient with follow-up turnaround —
you will be kept in the loop as the report is triaged.

## Trust model — read this before relying on the isolation

Vibrator's isolation boundary is **the container**, not the process running
inside it. There is deliberately no second boundary between the agent and the
container it runs in. Concretely:

- **The container user has passwordless root.** Every generated image creates
  the unprivileged user with `NOPASSWD:ALL` sudo
  (`internal/dockerfile/dockerfile.go`, `writeUserCreation`):

  ```
  echo "${USERNAME} ALL=(root) NOPASSWD:ALL" > /etc/sudoers.d/${USERNAME}
  ```

  Anything the agent (or a tool it invokes) runs inside the container can
  become root inside that container with a bare `sudo`, no password prompt.
  This is what lets the always-present `docker` CLI wrapper reach the
  bind-mounted Docker socket regardless of group-membership mapping across
  VM-based runtimes (Colima, Rancher Desktop) — see the `docker` wrapper
  comment in `dockerfile.go`.

- **The harness runs with permission prompts bypassed by default.** Unless
  you pass `--no-yolo`, the harness's own permission-bypass flags (e.g.
  Claude Code's `--dangerously-skip-permissions`) are appended to every
  launch (`internal/app/launch.go`, `resolveLaunchCmd` /
  `yoloEnvVar`). `--no-yolo` (or `no_yolo = true` in `.vb`) restores the
  harness's normal interactive permission prompts.

- **Your workspace is mounted read-write at its real host path.** The
  workspace bind mount is `{Host: wsDir, Container: wsDir}` — the same
  absolute path on both sides, read-write (`internal/app/launch.go`,
  `runContainer`). The agent, running as the passwordless-root-capable
  container user, can create, modify, or delete any file under that path
  exactly as if it were running on your host directly.

- **`--dind` is host-root-equivalent.** `--dind` bind-mounts the host's
  Docker socket into the container (`internal/app/launch.go`,
  `buildDockerSocketMount`). The code's own comment calls this out directly:
  mounting the host socket is "a security-sensitive choice (effectively
  equivalent to host root once you can `docker run --privileged`)" (the "D8"
  comment in `internal/app/launch.go`). It is opt-in via `--dind` and off by
  default.

**In short:** the container is the blast-radius boundary. Treat "run
vibrator in this directory" the same way you'd treat "give this agent a
throwaway VM with read-write access to this directory" — because that is
what it is. Don't point it at a workspace, and don't combine it with
`--dind`, unless you're comfortable with everything under that path (and,
with `--dind`, the host itself) being reachable by the agent. If you need a
harder boundary, run vibrator itself inside a VM or a more restrictive
sandbox, and keep `--no-yolo` on for anything you don't fully trust.
