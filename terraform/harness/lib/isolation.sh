# shellcheck shell=bash disable=SC2034
# Sourced by plan-batches.sh and with-lock.sh: which demos must not run at the same time as which.
# The data is harness/isolation.txt (override with HARNESS_ISOLATION_FILE); see the header there for the format.
#
#   iso_exclusive <demo>        true when the demo must run alone
#   iso_groups <demo>           the demo's group names, one per line
#   iso_reason <demo> [group]   the recorded reason (the exclusive line's, or that group's)
#   iso_conflict <a> <b>        true when a and b must not run at the same time (a != b, and either is exclusive
#                               or they share a group)
#   iso_why <a> <b> [short]     one line saying why they conflict, with the recorded reason unless short (nothing
#                               when they do not)
#   iso_running_conflicts <demo> <lockdir>
#                               one line per LIVE run in <lockdir> (with-lock.sh's per-demo locks) that conflicts
#
# Plain awk over the file on every call (bash 3.2 has no associative arrays, and the file has a handful of lines).

iso_file() { printf '%s' "${HARNESS_ISOLATION_FILE:-$(dirname "${BASH_SOURCE[0]}")/../isolation.txt}"; }

iso_rows() { # iso_rows <demo> -> "kind<TAB>value<TAB>reason" per line
  awk -v d="$1" '$0 !~ /^[[:space:]]*(#|$)/ && $1 == d {
    reason = $0; sub(/^[[:space:]]*[^[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]+[[:space:]]*/, "", reason)
    printf "%s\t%s\t%s\n", $2, $3, reason }' "$(iso_file)" 2>/dev/null
}

iso_exclusive() { iso_rows "$1" | awk -F'\t' '$1 == "exclusive" { f = 1 } END { exit !f }'; }
iso_groups() { iso_rows "$1" | awk -F'\t' '$1 == "group" { print $2 }'; }
iso_reason() { # iso_reason <demo> [group]
  if [ -n "${2:-}" ]; then iso_rows "$1" | awk -F'\t' -v g="$2" '$1 == "group" && $2 == g { print $3; exit }'
  else iso_rows "$1" | awk -F'\t' '$1 == "exclusive" { print $3; exit }'; fi
}

iso_shared_group() { # first group both demos belong to
  local g
  for g in $(iso_groups "$1"); do
    if iso_groups "$2" | grep -qxF -- "$g"; then printf '%s' "$g"; return 0; fi
  done
  return 1
}

iso_conflict() {
  [ "$1" != "$2" ] || return 1
  iso_exclusive "$1" && return 0
  iso_exclusive "$2" && return 0
  iso_shared_group "$1" "$2" >/dev/null
}

iso_why() { # iso_why <a> <b> [short]   (short: without the recorded reason)
  local g r=""
  [ "$1" != "$2" ] || return 0
  if iso_exclusive "$1"; then [ "${3:-}" = short ] || r=": $(iso_reason "$1")"; printf '%s runs alone%s' "$1" "$r"
  elif iso_exclusive "$2"; then [ "${3:-}" = short ] || r=": $(iso_reason "$2")"; printf '%s runs alone%s' "$2" "$r"
  elif g=$(iso_shared_group "$1" "$2"); then [ "${3:-}" = short ] || r=": $(iso_reason "$1" "$g")"; printf '%s and %s share group %s%s' "$1" "$2" "$g" "$r"
  fi
}

iso_running_conflicts() { # iso_running_conflicts <demo> <lockdir>
  local me=$1 root=$2 lock other pid wt
  for lock in "$root"/*.lock; do
    [ -f "$lock/owner" ] || continue
    other=$(basename "$lock" .lock)
    [ "$other" != "$me" ] || continue
    pid=$(sed -n 's/^pid=//p' "$lock/owner" 2>/dev/null)
    [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null || continue
    iso_conflict "$me" "$other" || continue
    wt=$(sed -n 's/^worktree=//p' "$lock/owner" 2>/dev/null)
    printf '%s is running (pid %s, worktree %s): %s\n' "$other" "$pid" "${wt:-?}" "$(iso_why "$other" "$me")"
  done
}
