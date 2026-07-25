#!/usr/bin/env bash
# test-scenarios/run.sh — build-only matrix runner for vibrate.
#
# For each non-comment line in configs/*.txt, run
#   $VIBRATE build --tag=<unique-tag> <line>
# (plus --no-cache when NO_CACHE=1 — see below; off by default). Capture
# stdout+stderr to results/logs/<id>.log, record PASS/FAIL in
# results/summary.tsv, remove the produced image to free disk, and
# move on to the next variant.
#
# Tunable via env vars (defaults in parens):
#   VIBRATE          (vibrate)  — path to the vibrate binary
#   KEEP_GOING       (1)        — 1 = continue past failures; 0 = stop on first failure
#   SKIP_PASSED      (1)        — 1 = on re-run, skip variants already PASS in summary.tsv
#   PRUNE_EACH       (1)        — 1 = `docker image rm` after every variant; 0 = keep
#   NO_CACHE         (0)        — 1 = add --no-cache to every build (much slower but pure)
#   ONLY_REGEX       (empty)    — only run variants whose argline matches this Bash regex
#   START_AT         (0)        — skip variants until N (1-based, after filtering)
#   STOP_AFTER       (0)        — stop after this many variants (0 = no cap)
#   SMOKE            (0)        — 1 = skip the docker sanity check (useful for dry-running
#                                 the loop logic with a fake $VIBRATE on a no-docker host)
#
# Examples:
#   ./run.sh                          # full run, resume-aware
#   SKIP_PASSED=0 ./run.sh            # force re-run of everything
#   ONLY_REGEX='pi.*profile-' ./run.sh  # only Pi profile recipes
#   VIBRATE=$(pwd)/../vibrate-bin ./run.sh
#
# Output:
#   results/summary.tsv              — TSV: status, duration_sec, log_path, variant
#   results/logs/<8-char-hash>.log   — per-variant build log
#   results/failures.txt             — one line per failed variant (regenerated each run)
#
# Exit code:
#   0  if every (non-skipped) variant passed
#   1  if any failed (when KEEP_GOING=1) or runner had to stop early
#   2  on argument/setup errors

set -u
# NOTE: we deliberately do NOT use `set -e`. Build failures are expected
# and the loop must continue. We check each invocation's exit code
# explicitly.

# ── Paths ────────────────────────────────────────────────────────────
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CONFIGS_DIR="$ROOT/configs"
RESULTS_DIR="$ROOT/results"
LOG_DIR="$RESULTS_DIR/logs"
SUMMARY="$RESULTS_DIR/summary.tsv"
FAILURES_TXT="$RESULTS_DIR/failures.txt"

mkdir -p "$LOG_DIR"

# ── Knobs ────────────────────────────────────────────────────────────
VIBRATE="${VIBRATE:-vibrate}"
KEEP_GOING="${KEEP_GOING:-1}"
SKIP_PASSED="${SKIP_PASSED:-1}"
PRUNE_EACH="${PRUNE_EACH:-1}"
NO_CACHE="${NO_CACHE:-0}"
ONLY_REGEX="${ONLY_REGEX:-}"
START_AT="${START_AT:-0}"
STOP_AFTER="${STOP_AFTER:-0}"
SMOKE="${SMOKE:-0}"

# ── Sanity checks ────────────────────────────────────────────────────
if ! command -v "$VIBRATE" >/dev/null 2>&1; then
    echo "error: VIBRATE=$VIBRATE not found on PATH" >&2
    echo "       set VIBRATE=/path/to/vibrate before re-running" >&2
    exit 2
fi
if [[ "$SMOKE" != "1" ]]; then
    if ! command -v docker >/dev/null 2>&1; then
        echo "error: docker not on PATH (set SMOKE=1 to bypass for dry-runs)" >&2
        exit 2
    fi
    if ! docker info >/dev/null 2>&1; then
        echo "error: docker daemon not reachable (set SMOKE=1 to bypass)" >&2
        exit 2
    fi
fi

# ── Load variants ────────────────────────────────────────────────────
# Strip comment lines and blanks. Keep meaningful argument lines only.
# We feed them through `printf %s\n` to handle trailing whitespace
# consistently.
mapfile -t ALL_VARIANTS < <(
    cat "$CONFIGS_DIR"/*.txt 2>/dev/null \
        | sed -e 's/[[:space:]]*$//' \
        | grep -v '^[[:space:]]*$' \
        | grep -v '^[[:space:]]*#'
)

if [[ "${#ALL_VARIANTS[@]}" -eq 0 ]]; then
    echo "error: no variants found in $CONFIGS_DIR/*.txt" >&2
    exit 2
fi

# Apply ONLY_REGEX filter if set.
if [[ -n "$ONLY_REGEX" ]]; then
    FILTERED=()
    for v in "${ALL_VARIANTS[@]}"; do
        if [[ "$v" =~ $ONLY_REGEX ]]; then
            FILTERED+=("$v")
        fi
    done
    ALL_VARIANTS=("${FILTERED[@]}")
fi

TOTAL="${#ALL_VARIANTS[@]}"
if [[ "$TOTAL" -eq 0 ]]; then
    echo "error: ONLY_REGEX=$ONLY_REGEX matched no variants" >&2
    exit 2
fi

echo "── vibrate build matrix ──"
echo "Variants:    $TOTAL"
echo "Logs:        $LOG_DIR/"
echo "Summary:     $SUMMARY"
echo "vibrate:     $VIBRATE"
echo "KEEP_GOING:  $KEEP_GOING"
echo "SKIP_PASSED: $SKIP_PASSED"
echo "PRUNE_EACH:  $PRUNE_EACH"
echo "NO_CACHE:    $NO_CACHE"
echo

# ── Resume support: load passed set from prior runs ──────────────────
declare -A PASSED
if [[ "$SKIP_PASSED" == "1" && -f "$SUMMARY" ]]; then
    while IFS=$'\t' read -r status _ _ variant; do
        [[ "$status" == "PASS" ]] && PASSED["$variant"]=1
    done < "$SUMMARY"
fi

# ── Header for new summary ───────────────────────────────────────────
if [[ ! -f "$SUMMARY" ]]; then
    printf 'status\tduration_sec\tlog\tvariant\n' > "$SUMMARY"
fi

# ── Helpers ──────────────────────────────────────────────────────────
variant_hash() {
    # 8-char stable hash of the argline, for log filenames.
    printf '%s' "$1" | shasum 2>/dev/null | awk '{print substr($1,1,8)}'
}

cleanup_image() {
    # Remove an image by tag, silently. Used after each variant when
    # PRUNE_EACH=1 to keep disk usage bounded.
    local tag="$1"
    docker image rm -f "$tag" >/dev/null 2>&1 || true
}

# ── Main loop ────────────────────────────────────────────────────────
PASS_COUNT=0
FAIL_COUNT=0
SKIP_COUNT=0
RAN_COUNT=0

# Clear the per-run failures file (we regenerate it from the summary).
: > "$FAILURES_TXT"

for i in "${!ALL_VARIANTS[@]}"; do
    variant="${ALL_VARIANTS[$i]}"
    n=$((i + 1))
    short_id="$(variant_hash "$variant")"
    log_file="$LOG_DIR/build-${short_id}.log"
    tag="vibrate-test:${short_id}"

    # Skip already-passed when resuming.
    if [[ "${PASSED[$variant]:-}" == "1" ]]; then
        printf '[%d/%d] %-7s %s\n' "$n" "$TOTAL" "SKIP" "$variant"
        SKIP_COUNT=$((SKIP_COUNT + 1))
        continue
    fi

    # START_AT / STOP_AFTER pagination.
    if [[ "$START_AT" -gt 0 && "$RAN_COUNT" -lt "$START_AT" ]]; then
        RAN_COUNT=$((RAN_COUNT + 1))
        printf '[%d/%d] %-7s %s\n' "$n" "$TOTAL" "WAIT" "$variant"
        continue
    fi
    RAN_COUNT=$((RAN_COUNT + 1))
    if [[ "$STOP_AFTER" -gt 0 && "$RAN_COUNT" -gt "$STOP_AFTER" ]]; then
        echo "STOP_AFTER=$STOP_AFTER reached."
        break
    fi

    printf '[%d/%d] %-7s %s\n' "$n" "$TOTAL" "BUILD" "$variant"

    # Compose the full vibrate command.
    cmd=("$VIBRATE" build --tag="$tag" $variant)
    if [[ "$NO_CACHE" == "1" ]]; then
        cmd+=(--no-cache)
    fi

    start_ts=$(date +%s)
    # No `eval` here — $variant is deliberately left unquoted on line 189
    # so the shell word-splits it into separate argv entries (a variant
    # line is several flags, e.g. `--profile=full --shell=zsh
    # --extensions=a,b`, not one quoted token). That word-split result
    # then goes straight into the cmd array and is expanded with the safe
    # "${cmd[@]}" form below — never re-parsed as a shell command string
    # the way eval would. Variants come from a file under our control,
    # not from user input, so the unquoted word-splitting is intentional
    # and bounded, but it is not eval.
    if "${cmd[@]}" > "$log_file" 2>&1; then
        end_ts=$(date +%s)
        dur=$((end_ts - start_ts))
        printf 'PASS\t%d\t%s\t%s\n' "$dur" "$log_file" "$variant" >> "$SUMMARY"
        PASS_COUNT=$((PASS_COUNT + 1))
        printf '          → PASS (%ds)\n' "$dur"
    else
        rc=$?
        end_ts=$(date +%s)
        dur=$((end_ts - start_ts))
        printf 'FAIL\t%d\t%s\t%s\n' "$dur" "$log_file" "$variant" >> "$SUMMARY"
        printf '%s\n' "$variant" >> "$FAILURES_TXT"
        FAIL_COUNT=$((FAIL_COUNT + 1))
        printf '          → FAIL (%ds, exit=%d) — log: %s\n' "$dur" "$rc" "$log_file"

        if [[ "$KEEP_GOING" != "1" ]]; then
            echo
            echo "Stopping (KEEP_GOING=0)."
            cleanup_image "$tag"
            exit 1
        fi
    fi

    if [[ "$PRUNE_EACH" == "1" ]]; then
        cleanup_image "$tag"
    fi
done

# ── Summary ──────────────────────────────────────────────────────────
echo
echo "──────────────"
echo "Results: PASS=$PASS_COUNT FAIL=$FAIL_COUNT SKIP=$SKIP_COUNT  (total=$TOTAL)"
echo "Summary: $SUMMARY"
if [[ "$FAIL_COUNT" -gt 0 ]]; then
    echo "Failures: $FAILURES_TXT"
    echo
    echo "Failed variants:"
    sed 's/^/  /' "$FAILURES_TXT"
    exit 1
fi
exit 0
