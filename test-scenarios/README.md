# test-scenarios — build matrix runner

This directory is tracked in git — the runner, its configs, and this
README are checked in so the matrix is reproducible from a clean clone.
Only its output, `test-scenarios/results/`, is gitignored (per-run logs
and summaries aren't build artifacts worth committing). It exists for
manual matrix-testing of `vibrate build` across many harness / profile /
shell / extension combinations. The intended workflow: copy this folder
to a dedicated build machine, run `./run.sh` overnight, come back to a
`failures.txt` listing every config that didn't build cleanly.

## What it does

For each non-comment line in `configs/*.txt`, the runner invokes
`vibrate build --tag=<unique> <line>`, captures stdout+stderr to a
per-variant log file, and records PASS or FAIL in a TSV summary.
On success it deletes the resulting image to keep disk bounded; on
failure it logs and moves on.

164 variants are seeded by default — enough to exercise every
default-on extension, every harness × profile × shell combo, every Pi
profile recipe, and the cross-harness MCP staples. Real builds take
2–8 min each, so a full sweep is ~6–12 hours.

## Layout

```
test-scenarios/
├── README.md                  this file
├── run.sh                     the runner (bash)
├── configs/
│   ├── 01-baseline-matrix.txt          harness × profile × shell (48)
│   ├── 02-claude-code-defaults.txt     claude-code default-ons solo + combined
│   ├── 03-codex-defaults.txt           codex default-ons solo + combined
│   ├── 04-opencode-defaults.txt        opencode default-ons solo + combined
│   ├── 05-pi-defaults.txt              pi default-ons solo + combined
│   ├── 06-cross-harness-mcps.txt       same MCP across all 4 harnesses
│   ├── 07-pi-profile-recipes.txt       pi profile-* bundles (heavy)
│   └── 08-stress-maximal.txt           large extension sets + --with/--no
└── results/                   created by the runner
    ├── summary.tsv            one row per variant: status, duration, log, variant
    ├── failures.txt           one variant per line (just the FAILs from this run)
    └── logs/
        └── build-<hash>.log   full stdout+stderr of one `vibrate build`
```

## Quick start

```bash
# 1. Build the vibrate binary (or use an installed one).
go build -o /tmp/vibrate ./cmd/vibrate

# 2. Smoke test the runner without docker — uses a fake vibrate that
#    succeeds on every call. Confirms parsing, filters, logs, summary.
VIBRATE=/tmp/some-noop SMOKE=1 STOP_AFTER=5 SKIP_PASSED=0 \
    ./run.sh

# 3. Real overnight run.
VIBRATE=/tmp/vibrate ./run.sh

# 4. Re-run after a code change — passes are skipped, only failures
#    + new variants get retried.
VIBRATE=/tmp/vibrate ./run.sh

# 5. Force a full re-run from scratch.
SKIP_PASSED=0 rm -rf results && VIBRATE=/tmp/vibrate ./run.sh
```

## Tunables (env vars)

| Var | Default | Effect |
|---|---|---|
| `VIBRATE` | `vibrate` | path to the `vibrate` binary |
| `KEEP_GOING` | `1` | `1` continues past failures; `0` stops at first FAIL |
| `SKIP_PASSED` | `1` | re-runs skip variants already PASS in summary |
| `PRUNE_EACH` | `1` | `docker image rm` after each variant; `0` keeps images for inspection |
| `NO_CACHE` | `0` | `1` adds `--no-cache` to every build (much slower, no cache pollution) |
| `ONLY_REGEX` | empty | only run variants whose argline matches this Bash regex |
| `START_AT` | `0` | skip the first N (after filtering); useful to resume in the middle |
| `STOP_AFTER` | `0` | stop after N (0 = no cap); useful for quick smoke runs |
| `SMOKE` | `0` | `1` bypasses the docker sanity check (for dry-running with a fake VIBRATE) |

### Common one-liners

```bash
# Only Pi profile recipes (the heavy ones).
ONLY_REGEX='profile-' ./run.sh

# Just baseline matrix (no extensions).
ONLY_REGEX='^--harness=[a-z-]+ --profile=[a-z]+ --shell=[a-z]+$' ./run.sh

# Stop on first failure (debugging an obvious break).
KEEP_GOING=0 ./run.sh

# Force fresh docker layers everywhere (catches caching false-PASSes).
NO_CACHE=1 ./run.sh

# Quick sanity: 10 variants only, no docker (needs SMOKE + fake vibrate).
SMOKE=1 STOP_AFTER=10 VIBRATE=/path/to/fake ./run.sh
```

## Output you'll see

While running:

```
[42/164] BUILD   --harness=claude-code --profile=full --shell=zsh --extensions=serena,context7
          → PASS (187s)
[43/164] BUILD   --harness=claude-code --profile=full --shell=zsh --extensions=claude-mem
          → FAIL (62s, exit=1) — log: results/logs/build-fa12c34a.log
```

At the end:

```
──────────────
Results: PASS=151 FAIL=11 SKIP=2  (total=164)
Summary: results/summary.tsv
Failures: results/failures.txt

Failed variants:
  --harness=pi --profile=full --shell=zsh --extensions=profile-security-pentest
  --harness=codex --profile=full --shell=zsh --extensions=composio-router
  ...
```

## After the run

Browse a failure log:

```bash
less results/logs/build-fa12c34a.log
```

Re-run just the failures after a fix:

```bash
# Generate a "failures only" config from the prior run.
cp results/failures.txt configs/99-failures.txt
SKIP_PASSED=0 ONLY_REGEX="$(cat results/failures.txt | head -1 | sed 's/[][\.|*+?]/\\&/g')" ./run.sh

# Or simpler: re-run the whole sweep with SKIP_PASSED=1 (default) —
# only the previously-failed variants attempt again.
./run.sh
```

## Adding new variants

Drop new lines in any `configs/*.txt`. Each line is:

```
--harness=<id> --profile=<id> --shell=<shell> [--extensions=a,b,c] [--with=X] [--no=Y]
```

Comments (`#`) and blank lines are ignored. The runner picks up new
files / new lines automatically — no registration needed.

## What this matrix does NOT do (yet)

- **It doesn't start containers** or verify the agent boots. Build-only
  catches install failures, dockerfile bugs, and package availability,
  but not runtime issues like missing auth or broken MCP wiring.
- **It doesn't test `vibrate update` / `vibrate shell` / `vibrate
  integrations`** — those need a built image + running container.
- **It doesn't pin image hashes** — each run pulls fresh upstream
  layers (apt updates, npm tarballs). `NO_CACHE=1` is closer to pure
  but still depends on what's reachable at run time.

These extensions are intentional future work — add a `02-runtime/`
config family + a corresponding `run-runtime.sh` when you want to
exercise container startup, MCP probes, and auth forwarding.

## When something fails

1. Open `results/logs/build-<hash>.log` for the full output.
2. Reproduce locally: `vibrate build --tag=debug <argline from the log header>`.
3. Fix in the source tree; rerun `./run.sh` — only failures get retried.

Common failure shapes:

| Symptom in log | Likely cause |
|---|---|
| `npm ERR! 404` | upstream package renamed; update the install line in the extension `.md` |
| `git clone ... failed` | repo moved / private / network outage |
| `apt-get unable to fetch` | apt mirror flake; retry usually fixes it |
| `permission denied` | install script ran as the wrong user; check user/USER position in the Dockerfile |
| `claude mcp add: command not found` | claude not installed yet at install time; check stage ordering |
| `feature %q not known` | the extension's `deps.features` lists a feature that doesn't exist (typo) |
