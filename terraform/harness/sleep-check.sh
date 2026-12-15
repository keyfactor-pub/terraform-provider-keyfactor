#!/bin/bash
# sleep-check.sh [--text] <start-epoch> <end-epoch>
#
# Did the machine sleep between two instants? Counts the `Sleep` events (and `Clamshell Sleep`) that
# `pmset -g log` recorded in that window (checked against the real log of a Mac: `... Sleep  Entering Sleep state
# due to 'Maintenance Sleep'`). Every entry counts, including the 'Maintenance Sleep' that ends a DarkWake: the
# machine was asleep before it, so the count can exceed the number of separate sleeps. Read-only, no root needed.
# Prints one JSON object:
#
#   {"result":"none"|"slept"|"unknown", "events":N|null, "first":"YYYY-MM-DD HH:MM:SS"|null, "last":...|null, "reason":...}
#
#   none     the log was read and holds no sleep in the window
#   slept    N >= 1 sleeps (first/last are their local times)
#   unknown  not macOS, no pmset, or the log could not be read or had no entries at all (reason says which)
#
# --text prints one human line instead (what run.sh and `make harness` show). The check is a record, not a
# verdict: a run that slept keeps its status; the line only says its connection resets and timeouts may be the
# sleep's doing.
#
# Environment:
#   HARNESS_PMSET   command to run instead of `pmset` (`$HARNESS_PMSET -g log`); a test seam. When it is set the
#                   macOS check is skipped, so the parsing is testable anywhere. Timestamps in the log are local
#                   times, so the window is compared as local-time strings (same machine, same zone).
#   HARNESS_UNAME   command to ask for the OS instead of `uname` (a test seam for the "not macOS" answer)
set -u
text=0
if [ "${1:-}" = "--text" ]; then text=1; shift; fi
[ $# -eq 2 ] || { echo "usage: sleep-check.sh [--text] <start-epoch> <end-epoch>" >&2; exit 2; }
start=$1 end=$2
case $start$end in *[!0-9]*) echo "sleep-check.sh: the window must be two epoch seconds, got '$start' '$end'" >&2; exit 2 ;; esac

emit() { # emit <result> <events|-> <first> <last> <reason>
  local json
  json=$(jq -cn --arg r "$1" --arg n "$2" --arg f "$3" --arg l "$4" --arg why "$5" \
    '{result:$r, events:(if $n == "-" then null else ($n|tonumber) end), first:(if $f == "" then null else $f end), last:(if $l == "" then null else $l end), reason:(if $why == "" then null else $why end)}')
  if [ "$text" = 1 ]; then
    jq -r 'if .result == "none" then "system sleep: none during the run"
           elif .result == "slept" then "system sleep: SLEPT \(.events) time(s) during the run (first \(.first), last \(.last)); connection resets and timeouts in its log may be the sleep'"'"'s doing"
           else "system sleep: unknown (\(.reason))" end' <<<"$json"
  else
    echo "$json"
  fi
  exit 0
}

pm=${HARNESS_PMSET:-}
if [ -z "$pm" ]; then
  [ "$(${HARNESS_UNAME:-uname} -s)" = Darwin ] || emit unknown - "" "" "not macOS"
  pm=pmset
fi
command -v "$pm" >/dev/null 2>&1 || emit unknown - "" "" "$pm not found"

local_time() { # <epoch> -> YYYY-MM-DD HH:MM:SS in the local zone (BSD date -r, else GNU date -d)
  date -r "$1" '+%Y-%m-%d %H:%M:%S' 2>/dev/null || date -d "@$1" '+%Y-%m-%d %H:%M:%S' 2>/dev/null
}
from=$(local_time "$start"); to=$(local_time "$end")
[ -n "$from" ] && [ -n "$to" ] || emit unknown - "" "" "could not format the window as local times"

log=$("$pm" -g log 2>/dev/null) || emit unknown - "" "" "$pm -g log failed"
res=$(awk -v s="$from" -v e="$to" '
  length($1) == 10 && substr($1, 5, 1) == "-" && substr($2, 3, 1) == ":" {
    seen++
    ts = $1 " " $2
    if (ts < s || ts > e) next
    if ($4 == "Sleep" || ($4 == "Clamshell" && $5 == "Sleep")) { n++; if (first == "") first = ts; last = ts }
  }
  END { printf "%d\t%d\t%s\t%s\n", seen + 0, n + 0, first, last }' <<<"$log")
IFS=$'\t' read -r seen n first last <<<"$res"
[ "${seen:-0}" -gt 0 ] || emit unknown - "" "" "$pm -g log had no timestamped entries"
if [ "$n" -gt 0 ]; then emit slept "$n" "$first" "$last" ""; fi
emit none 0 "" "" ""
