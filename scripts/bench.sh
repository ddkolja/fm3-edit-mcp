#!/usr/bin/env bash
# scripts/bench.sh — repeated perf measurement on a live FM3 (card 23 / E2).
#
# Everything here runs against the unit on the USB-CDC serial port; there is no
# emulator path. The point is that a second run produces the same command
# sequence and a new dated block in docs/PERF.md, with raw output only — no
# numbers are typed by hand and nothing is summarised.
#
# Slot 511 is used as the scratch slot, so it is bracketed:
#   backup /tmp/bk-test --slots 511   (before)
#   restore /tmp/bk-test --slots 511 --apply   (after)
# and the run fails unless slot 511 reads back as <EMPTY> afterwards.
#
# Usage:
#   bash scripts/bench.sh              # real run against the device
#   bash scripts/bench.sh --dry-run    # print the commands, execute nothing
#
# --dry-run goes through the same run() path as the real thing, so the printed
# list is exactly what a real run would execute.

set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT" || exit 1

CTL=./bin/fm3ctl
PRESET=internal/mcpserver/testdata/slot200-metallica-mop.syx
SCRATCH_SLOT=511
BK_TEST=/tmp/bk-test          # slot-511 bracket backup
BK_RANGE=/tmp/bench-bk        # the 195-205 range backup under measurement
VERIFY_FILE=/tmp/fm3-bench-511.syx  # readback of slot 511 after the restore
TIME=/usr/bin/time

DRY_RUN=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    -h|--help)
      printf 'usage: bash scripts/bench.sh [--dry-run]\n'
      exit 0
      ;;
    *)
      printf 'unknown argument: %s\nusage: bash scripts/bench.sh [--dry-run]\n' "$arg" >&2
      exit 2
      ;;
  esac
done

# The log is the single source of truth: it is what gets appended to docs/PERF.md.
TMP=""
LOG=""
VERIFY_LOG=""
if [ "$DRY_RUN" -eq 0 ]; then
  TMP=$(mktemp -d "${TMPDIR:-/tmp}/fm3-bench.XXXXXX") || exit 1
  LOG="$TMP/bench.log"
  VERIFY_LOG="$TMP/verify-511.log"
  : >"$LOG"
  trap 'rm -rf "$TMP" "$VERIFY_FILE"' EXIT
  rm -f "$VERIFY_FILE"
else
  LOG=/dev/null
  VERIFY_LOG=/dev/null
fi

# run CMD... — echo the command, then execute it with stdout+stderr tee'd into
# the log. In --dry-run mode it only echoes. Returns the command's status.
run() {
  printf '$ %s\n' "$*" | tee -a "$LOG"
  if [ "$DRY_RUN" -eq 1 ]; then
    return 0
  fi
  "$@" 2>&1 | tee -a "$LOG"
  return "${PIPESTATUS[0]}"
}

# ---------------------------------------------------------------------------
# 0. Preconditions (skipped in --dry-run: they need the device/binary present).
# ---------------------------------------------------------------------------
if [ "$DRY_RUN" -eq 0 ]; then
  if [ ! -x "$CTL" ]; then
    printf 'missing %s — build it with: go build -o bin/fm3ctl ./cmd/fm3ctl\n' "$CTL" >&2
    exit 1
  fi
  if [ ! -f "$PRESET" ]; then
    printf 'missing preset fixture: %s\n' "$PRESET" >&2
    exit 1
  fi
  printf '# bench.sh — %s\n# host: %s\n# slot under test: %s (scratch), range: 195-205\n\n' \
    "$(date '+%Y-%m-%d %H:%M:%S %z')" "$(uname -srm)" "$SCRATCH_SLOT" >>"$LOG"
fi

# ---------------------------------------------------------------------------
# 1. Bracket slot 511: remember whatever is in it right now.
# ---------------------------------------------------------------------------
if ! run "$CTL" backup "$BK_TEST" --slots "$SCRATCH_SLOT"; then
  printf 'FAIL: could not back up slot %s — refusing to overwrite it\n' "$SCRATCH_SLOT" >&2
  exit 1
fi

# ---------------------------------------------------------------------------
# 2. Pacing candidates: 5 x 3 runs, one JSON line per run.
# ---------------------------------------------------------------------------
run "$CTL" bench pacing

# ---------------------------------------------------------------------------
# 3. Three full writes into slot 511, wall-clock wrapped in /usr/bin/time -p.
# ---------------------------------------------------------------------------
for i in 1 2 3; do
  printf -- '--- write run %d/3 ---\n' "$i" | tee -a "$LOG"
  run "$TIME" -p "$CTL" write "$PRESET" "$SCRATCH_SLOT" --timings
done

# ---------------------------------------------------------------------------
# 4. Range backup: 195-205, real preset names expected.
# ---------------------------------------------------------------------------
run "$CTL" backup "$BK_RANGE" --slots 195-205

# ---------------------------------------------------------------------------
# 5. Put slot 511 back and prove it reads as <EMPTY> again: dump the slot to
#    /tmp, inspect that file, and fail the run unless the name says <EMPTY>.
#    `inspect` prints JSON, so the name can also arrive escaped as
#    \u003cEMPTY\u003e — both spellings count as empty.
# ---------------------------------------------------------------------------
run "$CTL" restore "$BK_TEST" --slots "$SCRATCH_SLOT" --apply

run "$CTL" dump "$SCRATCH_SLOT" "$VERIFY_FILE"
DUMP_RC=$?

run "$CTL" inspect "$VERIFY_FILE" | tee "$VERIFY_LOG" | tee -a "$LOG"
INSPECT_RC=${PIPESTATUS[0]}

if [ "$DRY_RUN" -eq 0 ]; then
  if [ "$DUMP_RC" -ne 0 ] || [ "$INSPECT_RC" -ne 0 ] ||
    ! grep -qF -e '<EMPTY>' -e '\u003cEMPTY\u003e' "$VERIFY_LOG"; then
    printf 'FAIL: slot %s does not read back as <EMPTY> after restore:\n' "$SCRATCH_SLOT" >&2
    cat "$VERIFY_LOG" >&2
    exit 1
  fi
  printf 'OK: slot %s reads back as <EMPTY>\n' "$SCRATCH_SLOT" | tee -a "$LOG"
fi

# ---------------------------------------------------------------------------
# 6. Append the dated block to docs/PERF.md. Raw log only.
# ---------------------------------------------------------------------------
if [ "$DRY_RUN" -eq 1 ]; then
  printf '$ { dated block with the raw output } >> docs/PERF.md\n'
  exit 0
fi

{
  printf '\n## Повторный замер — %s\n\n' "$(date '+%Y-%m-%d %H:%M %z')"
  printf 'Сырой вывод `bash scripts/bench.sh` на живом FM3 (fw 13.00), без правок\n'
  printf 'и без сокращений: строки и заголовки — как их печатает бинарь.\n\n'
  printf '```\n'
  cat "$LOG"
  printf '```\n'
} >>docs/PERF.md

printf 'appended %s line(s) to docs/PERF.md\n' "$(wc -l <"$LOG" | tr -d ' ')" >&2
