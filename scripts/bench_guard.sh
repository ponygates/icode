#!/usr/bin/env bash
# ============================================================================
# iCode bench guard — regression gate over `go test -bench` output.
#
# Usage:
#   go test ./internal/llm/tokenopt/ ./internal/mcp/ ./internal/tui/ \
#       -run xxx -bench . -benchtime 1s -count 6 > new.txt
#   scripts/bench_guard.sh new.txt benchmarks/baseline_windows.txt
#
# Compares the MEDIAN ns/op of every benchmark present in both files.
# Medians (not means) because CI runners and laptops both produce
# multi-second scheduler hiccups that a mean would amplify; -count 6 with
# a median eats one or two bad samples per benchmark.
#
# Threshold: BENCH_REGRESSION_MAX (default 1.30 = +30%). Noise on shared
# runners routinely swings 20%+, so anything tighter fails on weather, not
# on code. Run the guard on the SAME machine as the baseline when possible.
#
# Baselines are per-OS (benchmarks/baseline_<os>.txt) because absolute
# numbers are meaningless across machines — only the RATIO between a
# baseline and a new run from the same box means anything.
#
# Workflow (see benchmarks/README.md):
#   1. first run: record `new.txt` as the baseline for your machine class
#   2. later runs: scripts/bench_guard.sh new.txt <baseline>
#   3. a regression >30% fails the gate — fix it, or re-record the baseline
#      WITH a justification in the commit message
#
# Exit codes: 0 = pass / baseline missing, 1 = regression found, 2 = bad input.
# ============================================================================
set -euo pipefail

NEW="${1:?usage: bench_guard.sh <new.txt> [baseline.txt]}"
BASELINE="${2:-}"
THRESHOLD="${BENCH_REGRESSION_MAX:-1.30}"

if [ ! -s "$NEW" ]; then
    echo "bench guard: '$NEW' is missing or empty (bench run failed?)" >&2
    exit 2
fi

# median_ns <file> <BenchmarkName-without-proc-suffix>
# Extracts all `name ... Ns/op` lines for the benchmark, prints the median
# ns/op. Empty output when the benchmark is absent.
median_ns() {
    awk -v want="$2" '
        $1 ~ ("^" want "-[0-9]+$") {
            for (i = 2; i <= NF; i++) {
                if ($i == "ns/op") { print $(i-1); break }
            }
        }
    ' "$1" | sort -n | awk '
        { v[NR] = $1 }
        END {
            if (NR == 0) { exit 0 }
            if (NR % 2 == 1) { print v[(NR + 1) / 2] }
            else { printf "%.1f\n", (v[NR/2] + v[NR/2 + 1]) / 2 }
        }
    '
}

# Benchmark names present in a bench output (proc suffix stripped, unique).
bench_names() {
    awk '/^Benchmark/ {
        name = $1
        sub(/-[0-9]+$/, "", name)
        if (!seen[name]++) print name
    }' "$1"
}

if [ -z "$BASELINE" ] || [ ! -s "$BASELINE" ]; then
    echo "bench guard: no baseline given (or empty) — recording run only."
    echo "  Save this file as a per-machine baseline, then re-run with:"
    echo "  scripts/bench_guard.sh <new.txt> benchmarks/baseline_\$(uname -s).txt"
    exit 0
fi

echo "──────── iCode bench guard (threshold +${THRESHOLD}x median ns/op) ────────"
FAIL=0
CHECKED=0

for name in $(bench_names "$NEW"); do
    base_ns="$(median_ns "$BASELINE" "$name")"
    new_ns="$(median_ns "$NEW" "$name")"
    if [ -z "$base_ns" ] || [ -z "$new_ns" ]; then
        continue # absent from one side — handled by the summary below
    fi
    CHECKED=$((CHECKED + 1))
    ratio="$(awk -v a="$new_ns" -v b="$base_ns" 'BEGIN { printf "%.3f", a / b }')"
    verdict="$(awk -v r="$ratio" -v t="$THRESHOLD" 'BEGIN { print (r > t) ? "REGRESSION" : "ok" }')"
    printf "%-42s baseline %12s ns/op   new %12s ns/op   x%s  %s\n" \
        "$name" "$base_ns" "$new_ns" "$ratio" "$verdict"
    if [ "$verdict" = "REGRESSION" ]; then
        FAIL=1
    fi
done

# Coverage diff: benchmarks that exist in only one file.
for name in $(bench_names "$BASELINE"); do
    if [ -z "$(median_ns "$NEW" "$name")" ]; then
        echo "warn : $name is in the baseline but missing from this run (package not benched?)"
    fi
done
for name in $(bench_names "$NEW"); do
    if [ -z "$(median_ns "$BASELINE" "$name")" ]; then
        echo "note : $name is new — refresh the baseline to start guarding it"
    fi
done

if [ "$CHECKED" -eq 0 ]; then
    echo "bench guard: no common benchmarks between the two files — wrong baseline?" >&2
    exit 2
fi

if [ "$FAIL" -ne 0 ]; then
    echo "bench guard: FAILED — a hot path got ${THRESHOLD}x slower. Fix it, or" >&2
    echo "re-record the baseline with a justification in the commit message." >&2
    exit 1
fi
echo "bench guard: PASSED ($CHECKED benchmarks compared)"
