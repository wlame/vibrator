---
id: just-ci-gate
name: just ci verification gate
description: Stop hook that blocks a turn from ending until `just ci` passes
kind: tool
default: false
size_mb: 1
category: testing
deps:
  features: [python]
install: |
  # The gate lives OUTSIDE ~/.claude/hooks on purpose: that directory is a
  # read-only bind mount of the host's own hooks dir (mount D4 in
  # internal/harness/claudecode), so anything baked there is shadowed at
  # runtime by whatever the host has — including by nothing at all.
  mkdir -p "$HOME/.vibrator/hooks"
  cat > "$HOME/.vibrator/hooks/just-ci-gate.py" <<'GATE_EOF'
  #!/usr/bin/env python3
  """Stop hook: gate the end of a turn on `just ci`.

  `just ci` is defined to run exactly the gates CI enforces, which makes it the
  one check the agent can run on itself. A turn that changed code should not end
  until it passes.

  Silent unless it has something to say:
    - no justfile, or no `ci` recipe           -> exit 0
    - nothing changed since the last green run -> exit 0
    - `just ci` passes                         -> exit 0
    - `just ci` fails                          -> exit 2, failure tail on stderr
    - timeout, or `just` missing               -> exit 0 with a warning

  Env: JUST_CI_GATE=off disables; JUST_CI_GATE_TIMEOUT overrides the 180s cap.
  """

  import hashlib
  import json
  import os
  import shutil
  import subprocess
  import sys
  from pathlib import Path

  STATE_DIR = Path.home() / ".vibrator" / "state" / "just-ci-gate"
  DEFAULT_TIMEOUT = 180
  TAIL_LINES = 40

  # A failing check and a broken checker are different problems with different
  # owners. Only the first is the agent's to fix; blocking a turn because a
  # linter is mis-built just wedges the session. These match tool *startup*
  # failures specifically — never generic strings like "no such file or
  # directory", since a genuine test failure over a missing fixture prints that
  # and SHOULD block.
  TOOLING_ERRORS = (
      "can't load config",
      "cannot load config",
      "is lower than the targeted go version",
      "executable file not found",
      "command not found",
      "no configuration file found",
      "unknown linters",
      "failed to initialize",
      "toolchain not available",
      "permission denied while trying to connect to the docker daemon",
  )


  def run(args, cwd, timeout=10):
      return subprocess.run(
          args, cwd=cwd, timeout=timeout,
          stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
      )


  def find_justfile_dir(start: Path):
      """Nearest ancestor holding a justfile — `just` searches upward the same way."""
      for d in [start, *start.parents]:
          for name in ("justfile", "Justfile", ".justfile"):
              if (d / name).is_file():
                  return d
          if (d / ".git").exists():
              break
      return None


  def has_ci_recipe(root: Path) -> bool:
      try:
          p = run(["just", "--summary"], root)
      except Exception:
          return False
      return p.returncode == 0 and "ci" in p.stdout.split()


  def git(root: Path, *args):
      try:
          p = run(["git", *args], root)
          return p.stdout.strip() if p.returncode == 0 else None
      except Exception:
          return None


  def needs_check(root: Path):
      """Verify when the tree is dirty, or when HEAD moved since the last green run."""
      dirty = git(root, "status", "--porcelain")
      if dirty is None:
          return True, None                     # not a git repo — always verify
      head = git(root, "rev-parse", "HEAD") or ""
      if dirty:
          return True, head
      sf = STATE_DIR / hashlib.sha256(str(root).encode()).hexdigest()[:16]
      last = sf.read_text().strip() if sf.is_file() else ""
      return (head != last), head


  def main() -> int:
      if os.environ.get("JUST_CI_GATE", "").lower() in ("off", "0", "false"):
          return 0
      try:
          payload = json.load(sys.stdin)
      except Exception:
          return 0
      # A Stop hook that runs commands can re-trigger Stop. Bail if already inside one.
      if payload.get("stop_hook_active"):
          return 0

      cwd = Path(payload.get("cwd") or os.getcwd())
      if not cwd.is_dir():
          return 0
      root = find_justfile_dir(cwd)
      if root is None or not shutil.which("just") or not has_ci_recipe(root):
          return 0

      check, head = needs_check(root)
      if not check:
          return 0

      timeout = int(os.environ.get("JUST_CI_GATE_TIMEOUT", DEFAULT_TIMEOUT))
      try:
          proc = run(["just", "ci"], root, timeout=timeout)
      except subprocess.TimeoutExpired:
          print(f"just-ci-gate: `just ci` exceeded {timeout}s — not blocking.", file=sys.stderr)
          return 0
      except Exception as exc:
          print(f"just-ci-gate: could not run `just ci` ({exc}) — not blocking.", file=sys.stderr)
          return 0

      if proc.returncode == 0:
          if head:
              STATE_DIR.mkdir(parents=True, exist_ok=True)
              (STATE_DIR / hashlib.sha256(str(root).encode()).hexdigest()[:16]).write_text(head + "\n")
          return 0

      tail = "\n".join((proc.stdout or "").splitlines()[-TAIL_LINES:])
      broken = next((p for p in TOOLING_ERRORS if p in (proc.stdout or "").lower()), None)
      if broken:
          # The checker itself couldn't run. Say so loudly, but don't gate the
          # turn on a problem the agent didn't cause and often can't fix from
          # inside the session.
          json.dump({
              "hookSpecificOutput": {
                  "hookEventName": "Stop",
                  "additionalContext": (
                      f"`just ci` could not run properly in {root} (exit {proc.returncode}). "
                      f"This looks like a broken or misconfigured checker rather than a code "
                      f"failure — matched {broken!r}. The verification gate did NOT pass, so "
                      f"treat this code as unverified, and tell the user the toolchain needs "
                      f"fixing.\n\n--- last {TAIL_LINES} lines ---\n{tail}"
                  ),
              }
          }, sys.stdout)
          return 0

      print(
          f"`just ci` failed in {root} (exit {proc.returncode}). "
          f"Fix the failure before ending the turn — do not suppress or skip the check.\n\n"
          f"--- last {TAIL_LINES} lines ---\n{tail}",
          file=sys.stderr,
      )
      return 2


  if __name__ == "__main__":
      sys.exit(main())
  GATE_EOF
  chmod +x "$HOME/.vibrator/hooks/just-ci-gate.py"

  # Register the Stop hook. The absolute path is baked now rather than left as
  # $HOME so the entrypoint's hook guard can resolve and verify it without
  # guessing, and so a shell that doesn't expand it still finds the script.
  #
  # Written into the image's settings.json, NOT the host's: entrypoint step 6
  # snapshots baked hooks before copying host settings over and merges them
  # back per-event, so this survives the host merge instead of being clobbered.
  mkdir -p "$HOME/.claude"
  [ -f "$HOME/.claude/settings.json" ] || echo '{}' > "$HOME/.claude/settings.json"
  jq --arg cmd "python3 $HOME/.vibrator/hooks/just-ci-gate.py" \
    '.hooks.Stop = ((.hooks.Stop // []) + [{hooks: [{type: "command", command: $cmd}]}])' \
    "$HOME/.claude/settings.json" > "$HOME/.claude/settings.json.tmp" \
    && mv "$HOME/.claude/settings.json.tmp" "$HOME/.claude/settings.json"
source: https://docs.claude.com/en/docs/claude-code/hooks
---

# just ci verification gate

A `Stop` hook that blocks the turn from ending until the project's `just ci`
passes.

## Why a hook and not a rule

Rules and `CLAUDE.md` are suggestions the model usually follows. A hook is a
gate it cannot talk past — the turn does not end until the script exits 0. That
is the whole difference, and it is the reason this is worth installing for
unattended work: without a check the agent can run itself, "looks done" is the
only stop signal and you become the verification loop.

Claude Code overrides a `Stop` hook after 8 consecutive blocks, so a
mis-configured gate degrades rather than wedging the session permanently.

## When it stays out of the way

The gate is deliberately quiet. It exits 0 without running anything when:

- the workspace has no `justfile`, or no `ci` recipe in it;
- `just` isn't on `PATH`;
- the tree is clean **and** `HEAD` hasn't moved since the last green run — so
  pure question-and-answer turns cost nothing;
- it is already running inside a `Stop` hook (`stop_hook_active`).

It also refuses to block on problems that aren't the agent's: a timeout, a
missing binary, or output matching a known *toolchain* failure (a linter that
can't load its config, an unreachable Docker daemon). Those are reported as
context instead, flagged explicitly as "this code is unverified".

Set `JUST_CI_GATE=off` to disable it for a session, or
`JUST_CI_GATE_TIMEOUT=<seconds>` to change the 180-second cap.

## What it needs in the image

`python3` (declared as a feature dep, so selecting this pulls it in) and
`just` — which is always present, installed checksum-verified in the base
stage of every vibrator image regardless of profile.

If you select this on a profile without Python, the entrypoint's hook guard
disables the hook at startup and says so, rather than letting it fail on every
turn. That is the intended degradation, but it means the gate isn't running —
check the startup output.

## Scope

This gate verifies *your code*, not the image. Whether the expected language
servers and scanners resolved is checked separately, once per container, by the
entrypoint — see the startup docs. Keeping them apart means "your code fails
CI" and "your image is broken" stay distinguishable, since they have different
owners and different fixes.
