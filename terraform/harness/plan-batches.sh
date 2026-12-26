#!/bin/bash
# plan-batches.sh [--size N] [--fill] [--batch K] [--isolation FILE] [--] <demo>...
#
# Lays the demos out in batches of up to N (default 3) that may run at the same time, and prints the plan.
# The demos are taken in the order given (terraform/GNUmakefile's DEMOS: cheap, read-mostly demos first, the
# certificate-issuing and K8S-heavy ones last), and no two demos in a batch conflict (harness/isolation.txt:
# an `exclusive` demo runs alone; demos of one `group` never share a batch).
#
#   default   strict order. Demos are added to the current batch in turn; a demo that does not fit (the batch is
#             full, or it conflicts with one already in it) closes the batch and starts the next. A batch is never
#             filled with a demo from further down the list, so nothing runs ahead of a demo that precedes it.
#   --fill    tighter packing: each batch starts with the first demo not yet placed, then takes the next ones that
#             fit, skipping those that do not. Fewer batches, but a demo can run in an earlier batch than its place
#             in the list (a heavy one too).
#   --batch K print only batch K's demos on one line (for scripts: `$(plan-batches.sh --batch 3 -- ...)`)
#
# Output (the "batch N:" lines are the contract; the indented notes say why a batch stopped short):
#   harness batches: 21 demos in 10 batches of up to 3 (DEMOS order kept)
#   batch 1: oauth_security_demo pam_provider_type_demo pam_provider_demo
#   batch 3: template_role_binding_demo certificate_authority_demo
#     note: closed before certificate_template_demo: template_role_binding_demo and certificate_template_demo share group shared-template: ...
#
# Exit: 0 ok; 2 usage.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$HERE/lib/isolation.sh"

size=3 fill=0 only=""
while [ $# -gt 0 ]; do
  case $1 in
    --size) size=${2-}; shift 2 || { echo "plan-batches: --size needs a value" >&2; exit 2; } ;;
    --fill) fill=1; shift ;;
    --batch) only=${2-}; shift 2 || { echo "plan-batches: --batch needs a value" >&2; exit 2; } ;;
    --isolation) export HARNESS_ISOLATION_FILE=${2-}; shift 2 || { echo "plan-batches: --isolation needs a value" >&2; exit 2; } ;;
    --) shift; break ;;
    -*) echo "plan-batches: unknown option $1" >&2; exit 2 ;;
    *) break ;;
  esac
done
case $size in ''|*[!0-9]*|0) echo "plan-batches: --size must be a positive integer, got '$size'" >&2; exit 2 ;; esac
case ${only:-1} in *[!0-9]*|0) echo "plan-batches: --batch must be a positive integer, got '$only'" >&2; exit 2 ;; esac
[ $# -gt 0 ] || { echo "plan-batches: no demos given" >&2; exit 2; }
[ -r "$(iso_file)" ] || { echo "plan-batches: isolation file $(iso_file) is not readable" >&2; exit 2; }

demos=("$@")
n=${#demos[@]}
placed=()      # placed[i]=1 once demos[i] is in a batch
i=0; while [ $i -lt $n ]; do placed[$i]=0; i=$((i + 1)); done

batch_demos=()  # one space-joined string per batch
batch_notes=()  # one note (or empty) per batch

# fits <candidate> <members...>: the candidate may join a batch that already holds the members
conflict_with=""
fits() {
  local cand=$1 m; shift
  conflict_with=""
  for m in "$@"; do
    if iso_conflict "$cand" "$m"; then conflict_with=$m; return 1; fi
  done
  return 0
}

if [ "$fill" = 1 ]; then
  first=0
  while :; do
    while [ $first -lt $n ] && [ "${placed[$first]}" = 1 ]; do first=$((first + 1)); done
    [ $first -lt $n ] || break
    members=("${demos[$first]}"); placed[$first]=1
    j=$((first + 1))
    while [ $j -lt $n ] && [ ${#members[@]} -lt "$size" ]; do
      if [ "${placed[$j]}" = 0 ] && fits "${demos[$j]}" "${members[@]}"; then members+=("${demos[$j]}"); placed[$j]=1; fi
      j=$((j + 1))
    done
    note=""
    left=0; k=0; while [ $k -lt $n ]; do [ "${placed[$k]}" = 0 ] && left=1; k=$((k + 1)); done
    if [ ${#members[@]} -lt "$size" ] && [ $left = 1 ]; then note="not filled: none of the demos still to come fits next to ${members[*]}"; fi
    batch_demos+=("${members[*]}"); batch_notes+=("$note")
  done
else
  members=()
  note=""
  i=0
  while [ $i -lt $n ]; do
    d=${demos[$i]}
    if [ ${#members[@]} -gt 0 ]; then
      if [ ${#members[@]} -ge "$size" ]; then
        batch_demos+=("${members[*]}"); batch_notes+=("$note"); members=(); note=""
      elif ! fits "$d" "${members[@]}"; then
        batch_demos+=("${members[*]}"); batch_notes+=("closed before $d ($(iso_why "$conflict_with" "$d" short))"); members=(); note=""
      fi
    fi
    members+=("$d")
    i=$((i + 1))
  done
  batch_demos+=("${members[*]}"); batch_notes+=("$note")
fi

nb=${#batch_demos[@]}
# a batch that is one exclusive demo says why it is alone, whatever else closed it
b=0
while [ $b -lt $nb ]; do
  set -- ${batch_demos[$b]}
  if [ $# -eq 1 ] && iso_exclusive "$1"; then batch_notes[$b]="$1 runs alone: $(iso_reason "$1")"; fi
  b=$((b + 1))
done
if [ -n "$only" ]; then
  [ "$only" -le "$nb" ] || { echo "plan-batches: there is no batch $only (the plan has $nb)" >&2; exit 2; }
  echo "${batch_demos[$((only - 1))]}"
  exit 0
fi
echo "harness batches: $n demo(s) in $nb batch(es) of up to $size ($([ "$fill" = 1 ] && echo 'packed tightly: --fill' || echo 'DEMOS order kept'))"
b=0
while [ $b -lt $nb ]; do
  echo "batch $((b + 1)): ${batch_demos[$b]}"
  [ -z "${batch_notes[$b]}" ] || echo "  note: ${batch_notes[$b]}"
  b=$((b + 1))
done
