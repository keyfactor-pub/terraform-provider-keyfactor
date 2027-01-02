#!/bin/bash
# state-lab-guard.sh -- keep a demo's Terraform state tied to the lab it was created against.
#
# Demo state is LOCAL: terraform/<demo>/terraform.tfstate belongs to a worktree, not to a lab. Run a demo
# against one lab, then against another from the same worktree, and Terraform happily refreshes the first
# lab's object IDs against the second. IDs are small integers, so they can match unrelated objects there, and
# the next plan, apply, import, cleanup or destroy would change or delete them (revoke certificates, delete
# stores). This script makes that impossible by default.
#
# The lab is recorded in a marker next to the state, terraform/<demo>/.harness-lab (gitignored, mode 600), as
# the identity lab-preflight.sh computes from the env file: the Command host (KEYFACTOR_HOSTNAME) and the kube
# context (KFCLAB_KUBE_CONTEXT) decide whether two runs are the same lab; the label and the kube server are
# recorded for the messages. Per directory:
#
#   state empty or absent  -> check records this lab in the marker and goes on
#   state recorded for this lab -> ok
#   state recorded for another lab -> REFUSED (exit 7), nothing is touched
#   state with no marker at all (made before the marker existed, or the marker is unreadable) -> REFUSED (exit 8)
#
# "State" is the resources in <dir>/terraform.tfstate (managed and data); a state file that cannot be read counts
# as non-empty (fail closed).
#
# Usage:
#   state-lab-guard.sh <mode> [--env-file FILE] --dir DIR [--dir DIR]... [--verbose]
#     check    the guard every `$(LAB_ENV)` step runs (terraform/demo-common.mk): verify, and record this lab
#              on an empty state. Silent on success; stdout stays clean because recipes capture it.
#     scan     the same verdicts, read-only: never writes a marker (cleanup.sh, run.sh, `make harness` use it,
#              and `make harness-state-status`). --verbose prints one line per directory on stdout.
#     claim    record this lab as the owner of the state in every DIR, whatever the marker said. The explicit
#              "I checked, this state is on this lab" step: `make lab-state-claim` / `make <demo>-claim-lab`.
#     release  remove the marker of every DIR whose state is empty (after a destroy). Needs no lab.
#   --env-file FILE   the lab env file (default: $KEYFACTOR_ENV_FILE); `~/` is expanded. Not used by release.
#   --dir DIR         a directory that holds Terraform state (repeatable). One that does not exist is skipped.
#
# Override: HARNESS_ALLOW_LAB_MISMATCH=1 turns a refusal (exit 7 or 8) into a loud warning and lets the run
# continue. It is for one run, on purpose: the marker is NOT changed. To make the choice permanent use claim.
#
# Exit codes: 0 ok; 2 usage, or the lab cannot be identified (lab-preflight.sh's own 2/3/4 are passed through);
#             7 state belongs to another lab; 8 state has no recorded lab.
#
# Test seams: those of lab-preflight.sh (LABPF_RESOLVER, LABPF_KUBECTL, LABPF_COMMAND_VERSION).
set -u
umask 077

HERE=$(cd "$(dirname "$0")" && pwd)
MARKER=.harness-lab
SCHEMA=kf-harness-state-lab/v1

die() { # die <exit code> <message...>
  local rc=$1; shift
  echo "state-lab-guard: $*" >&2
  exit "$rc"
}

mode=${1:-}
case $mode in
  check|scan|claim|release) shift ;;
  -h|--help) sed -n '2,/^set -u/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
  *) die 2 "usage: state-lab-guard.sh check|scan|claim|release [--env-file FILE] --dir DIR [--dir DIR]... [--verbose]" ;;
esac

envfile=${KEYFACTOR_ENV_FILE:-}
verbose=0
dirs=()
while [ $# -gt 0 ]; do
  case $1 in
    --env-file) envfile=${2-}; shift 2 || die 2 "--env-file needs a value" ;;
    --dir) [ -n "${2-}" ] || die 2 "--dir needs a value"; dirs+=("$2"); shift 2 ;;
    --verbose) verbose=1; shift ;;
    *) die 2 "unknown argument: $1" ;;
  esac
done
[ ${#dirs[@]} -gt 0 ] || die 2 "needs at least one --dir"
command -v jq >/dev/null 2>&1 || die 2 "jq is required."
case $envfile in "~/"*) envfile=$HOME/${envfile#"~/"} ;; esac

# `make -n` still RUNS a recipe line that contains $(MAKE), and every demo's lab-* line does. A dry run must not
# write a marker, so under make -n `check` only verifies (it is `scan`); a refusal still stops the line.
dry=0
case " ${MAKEFLAGS:-} " in *" -n "*|*" --just-print "*|*" --dry-run "*|*" --recon "*) dry=1 ;; esac
mf_first=${MAKEFLAGS:-}; mf_first=${mf_first%% *}
case $mf_first in *[!a-zA-Z]*) ;; *n*) dry=1 ;; esac    # the short flags come first, letters only (e.g. "ns")
[ "$dry" = 1 ] && [ "$mode" = check ] && mode=scan

# ---- the state in a directory -----------------------------------------------------------------------
count_resources() { # <dir> -> number of resources in <dir>/terraform.tfstate, or "unknown" when it cannot be read
  local f=$1/terraform.tfstate n
  [ -s "$f" ] || { echo 0; return; }
  n=$(jq -r '[.resources[]?] | length' "$f" 2>/dev/null) || n=""
  case $n in ''|*[!0-9]*) echo unknown ;; *) echo "$n" ;; esac
}

# ---- the marker -------------------------------------------------------------------------------------
# marker_load <dir>: sets ms to none | unreadable | ok, and for ok the recorded lab: m_label m_host m_ctx m_utc
ms=none; m_label=""; m_host=""; m_ctx=""; m_utc=""
marker_load() {
  local f=$1/$MARKER
  ms=none; m_label=""; m_host=""; m_ctx=""; m_utc=""
  [ -e "$f" ] || return 0
  if ! jq -e --arg s "$SCHEMA" '.schema == $s and ((.command_host // "") != "") and ((.kube_context // "") != "")' "$f" >/dev/null 2>&1; then
    ms=unreadable; return 0
  fi
  m_label=$(jq -r '.label // ""' "$f"); m_host=$(jq -r '.command_host' "$f"); m_ctx=$(jq -r '.kube_context' "$f")
  m_utc=$(jq -r '.recorded_utc // ""' "$f")
  ms=ok
}

# ---- this run's lab (lab-preflight.sh's identity) ---------------------------------------------------
cur_label=""; cur_host=""; cur_ctx=""; cur_server=""
ident_loaded=0
load_identity() {
  [ "$ident_loaded" = 1 ] && return
  [ -n "$envfile" ] || die 2 "no lab selected: KEYFACTOR_ENV_FILE is not set and there is deliberately no default lab (name the env file of the lab you mean to run against)."
  local idjson rc
  idjson=$(mktemp "${TMPDIR:-/tmp}/state-lab-guard.XXXXXX") || die 2 "cannot create a temporary file."
  "$HERE/lab-preflight.sh" --env-file "$envfile" --quiet --json "$idjson"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    rm -f "$idjson"
    die "$rc" "cannot tell which lab this run is against (the lab check above failed), so the state in $(basename "${dirs[0]}") cannot be matched to it. Nothing was run."
  fi
  cur_label=$(jq -r '.label' "$idjson"); cur_host=$(jq -r '.command_host' "$idjson")
  cur_ctx=$(jq -r '.kube_context' "$idjson"); cur_server=$(jq -r '.kube_server' "$idjson")
  rm -f "$idjson"
  ident_loaded=1
}
fmt_lab() { printf '"%s" (command=%s, kube context %s)' "$1" "$2" "$3"; }
same_lab() { [ "$m_host" = "$cur_host" ] && [ "$m_ctx" = "$cur_ctx" ]; }

write_marker() { # <dir>: record the current lab (atomic)
  local d=$1 tmp
  tmp=$(mktemp "$d/$MARKER.XXXXXX") || die 2 "cannot write a marker in $d."
  if jq -n --arg schema "$SCHEMA" --arg label "$cur_label" --arg host "$cur_host" --arg ctx "$cur_ctx" --arg srv "$cur_server" \
        --arg env "$envfile" --arg utc "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --arg wt "$(cd "$HERE/../.." && pwd)" \
        '{schema:$schema, label:$label, command_host:$host, kube_context:$ctx, kube_server:$srv, env_file:$env, recorded_utc:$utc, worktree:$wt}' > "$tmp"; then
    chmod 600 "$tmp"; mv -f "$tmp" "$d/$MARKER"
  else
    rm -f "$tmp"; die 2 "cannot write a marker in $d."
  fi
}

# ---- release: needs no lab --------------------------------------------------------------------------
if [ "$mode" = release ]; then
  for d in "${dirs[@]}"; do
    [ -d "$d" ] || continue
    [ -e "$d/$MARKER" ] || continue
    [ "$(count_resources "$d")" = 0 ] && rm -f "$d/$MARKER"
  done
  exit 0
fi

# ---- evaluate every directory -----------------------------------------------------------------------
n_mismatch=0; n_unmarked=0
problems=""       # one line per directory that is refused (or accepted by the override)
verdicts=""       # --verbose table
for d in "${dirs[@]}"; do
  name=$(basename "$d")
  [ -d "$d" ] || { verdicts="$verdicts$(printf '%-9s %-34s %s' absent "$name" '(no such directory)')"$'\n'; continue; }
  n=$(count_resources "$d")
  shown="$n resources"; [ "$n" = unknown ] && shown="state unreadable"
  marker_load "$d"

  if [ "$mode" = claim ]; then
    load_identity
    if [ "$ms" = ok ] && ! same_lab; then
      echo "state-lab-guard: $name: the state was recorded for $(fmt_lab "$m_label" "$m_host" "$m_ctx") ${m_utc:+(recorded $m_utc)}; it is now recorded for $(fmt_lab "$cur_label" "$cur_host" "$cur_ctx")." >&2
    fi
    write_marker "$d"
    echo "state-lab-guard: $name: $shown, now recorded for lab $(fmt_lab "$cur_label" "$cur_host" "$cur_ctx")"
    continue
  fi

  if [ "$n" = 0 ]; then
    # empty (or no) state: nothing to protect; check takes the directory for this lab, scan only reports
    if [ "$mode" = check ]; then
      load_identity
      if [ "$ms" != ok ] || ! same_lab; then
        if [ "$ms" = ok ]; then
          echo "state-lab-guard: $name: the state is empty, so its lab moves from $(fmt_lab "$m_label" "$m_host" "$m_ctx") to $(fmt_lab "$cur_label" "$cur_host" "$cur_ctx")." >&2
        fi
        write_marker "$d"
      fi
    fi
    verdicts="$verdicts$(printf '%-9s %-34s %s' empty "$name" '0 resources')"$'\n'
    continue
  fi

  load_identity
  if [ "$ms" = ok ] && same_lab; then
    verdicts="$verdicts$(printf '%-9s %-34s %s' ok "$name" "$shown, lab $(fmt_lab "$m_label" "$m_host" "$m_ctx")")"$'\n'
  elif [ "$ms" = ok ]; then
    n_mismatch=$((n_mismatch + 1))
    problems="$problems  $d  ($shown)  MISMATCH: recorded for $(fmt_lab "$m_label" "$m_host" "$m_ctx")${m_utc:+, $m_utc}"$'\n'
    verdicts="$verdicts$(printf '%-9s %-34s %s' MISMATCH "$name" "$shown, state is for $(fmt_lab "$m_label" "$m_host" "$m_ctx")")"$'\n'
  else
    n_unmarked=$((n_unmarked + 1))
    why="no lab recorded (the state predates the lab marker)"
    [ "$ms" = unreadable ] && why="the lab marker $MARKER is unreadable"
    problems="$problems  $d  ($shown)  UNMARKED: $why"$'\n'
    verdicts="$verdicts$(printf '%-9s %-34s %s' UNMARKED "$name" "$shown, $why")"$'\n'
  fi
done

[ "$verbose" = 1 ] && printf '%s' "$verdicts"
[ "$mode" = claim ] && exit 0
[ $((n_mismatch + n_unmarked)) -eq 0 ] && exit 0

# ---- something belongs to another lab, or to none ----------------------------------------------------
first=${dirs[0]}
if [ "${HARNESS_ALLOW_LAB_MISMATCH:-}" = 1 ]; then
  {
    echo "state-lab-guard: WARNING: HARNESS_ALLOW_LAB_MISMATCH=1, so this run goes on with Terraform state that is not recorded for this lab:"
    printf '%s' "$problems"
    echo "  this run is against: $(fmt_lab "$cur_label" "$cur_host" "$cur_ctx")  (env file $envfile)"
    echo "  Terraform will refresh and may change or destroy those objects BY ID on THIS lab. The marker is left as it was."
  } >&2
  exit 0
fi
{
  echo "state-lab-guard: REFUSING to use Terraform state that belongs to a different lab, or to none. Nothing was run."
  printf '%s' "$problems"
  echo "  this run is against: $(fmt_lab "$cur_label" "$cur_host" "$cur_ctx")  (env file $envfile)"
  echo "  Terraform would refresh and then plan, apply, import or DESTROY those objects by ID on this lab, where the same"
  echo "  IDs can be unrelated objects (certificates, stores, roles). To proceed, pick one:"
  echo "    * run with the env file of the lab the state belongs to (KEYFACTOR_ENV_FILE=...);"
  if [ "$n_unmarked" -gt 0 ]; then
    echo "    * no lab recorded: check which lab those resources are on (terraform state list / show), and if it is THIS lab,"
    echo "      record it:  make -C $first lab-state-claim KEYFACTOR_ENV_FILE=$envfile"
    echo "      (from terraform/: make $(basename "$first")-claim-lab KEYFACTOR_ENV_FILE=$envfile)"
  fi
  if [ "$n_mismatch" -gt 0 ]; then
    echo "    * if the recorded lab is gone or the state is stale, discard it first (make -C $first clean, or move"
    echo "      terraform.tfstate* aside) after checking that nothing real is left behind on that lab; if both env files are"
    echo "      really this one lab, record it:  make -C $first lab-state-claim KEYFACTOR_ENV_FILE=$envfile"
  fi
  echo "    * accept it for this one run, knowingly:  HARNESS_ALLOW_LAB_MISMATCH=1 make ...   (the marker is not changed)"
} >&2
[ "$n_mismatch" -gt 0 ] && exit 7
exit 8
