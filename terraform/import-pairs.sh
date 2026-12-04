#!/usr/bin/env bash
#
# terraform/import-pairs.sh -- the `state rm` + re-import loop of the demos' import-all targets.
#
# Each import-all target runs `terraform show -json > tf_state.json` and an exporter
# (_export_ids.py) that writes _import_pairs.txt (one line per managed resource instance), then
# calls this script, which removes every listed resource from state and imports it again by its
# real ID. That round trip is what the demo tests, so this script FAILS (exit 1) whenever it did
# not fully happen. Before this script existed the loops printed `FAIL:` for a failed import but
# the target still exited 0, and the lifecycle went on to report PASS.
#
# Usage (from a demo directory, after the exporter ran):
#   import-pairs.sh --type TYPE [--type TYPE]... [--typed] [--id-col N] [--import-arg ARG]... -- TF...
#
#   --type TYPE        Terraform resource type of the pairs (repeatable). Without --typed there must
#                      be exactly one, and a pairs line is `<name> <id> [...]` (address TYPE.<name>).
#   --typed            pairs lines are `<type> <name> <id>` (address <type>.<name>); every type that
#                      can appear must be given with --type, they are what the state is compared to
#   --id-col N         which pairs column is the import ID (default 2, or 3 with --typed)
#   --import-arg ARG   extra argument for `terraform import`, e.g. -var=suffix=_TF (repeatable)
#   -- TF...           the terraform command words: `$(TF)` of demo-common.mk, i.e. an optional
#                      NAME=value environment prefix followed by terraform. They are run through
#                      `env`, so `TF_CLI_CONFIG_FILE=.terraformrc terraform` works as is.
#
# Environment: PAIRS_FILE overrides the pairs file name (default _import_pairs.txt).
#
# Exit status 0 only when every listed resource was removed from state AND imported again.
# Otherwise 1, after every resource was attempted so every failure is printed:
#   * `terraform state list` fails, or the pairs file is missing or empty (nothing to import: an
#     import-all that imports nothing must not pass), or
#   * the pairs file lists a different number of resources than `state list` shows for the given
#     types (the exporter skipped one, e.g. for a missing ID). This is checked BEFORE anything is
#     removed from state, so a refused run leaves state untouched;
#   * a `state rm` failed (that resource is not imported; the others still are, so a partial run
#     does not leave the rest of the demo out of state);
#   * an import failed, or exited 0 without printing `Import successful`.
# A resource whose import failed is no longer in state but still exists on the server: the message
# says so, so it can be re-imported or cleaned up by hand.
#
# Offline test: `make -C terraform import-pairs-selftest` (fake terraform, no lab).

set -u

die() { echo "import-pairs: $*" >&2; exit 2; }

types=()
import_args=()
typed=0
id_col=""
while [ $# -gt 0 ]; do
  case "$1" in
    --type) [ $# -ge 2 ] || die "--type needs a value"; types+=("$2"); shift 2 ;;
    --typed) typed=1; shift ;;
    --id-col) [ $# -ge 2 ] || die "--id-col needs a value"; id_col=$2; shift 2 ;;
    --import-arg) [ $# -ge 2 ] || die "--import-arg needs a value"; import_args+=("$2"); shift 2 ;;
    --) shift; break ;;
    *) die "unknown argument: $1" ;;
  esac
done
tf=("$@")
[ "${#types[@]}" -ge 1 ] || die "at least one --type is required"
[ "${#tf[@]}" -ge 1 ] || die "the terraform command words must follow --"
if [ "$typed" -eq 0 ] && [ "${#types[@]}" -ne 1 ]; then die "without --typed exactly one --type is required"; fi
[ -n "$id_col" ] || { if [ "$typed" -eq 1 ]; then id_col=3; else id_col=2; fi; }
case "$id_col" in '' | *[!0-9]* | 0) die "--id-col must be a positive number" ;; esac

pairs_file=${PAIRS_FILE:-_import_pairs.txt}

# terraform is always run with stdin closed: a variable prompt must not read the pairs file.
tfrun() { env "${tf[@]}" "$@" < /dev/null; }

# How many instances of the given types does state hold? (root module, managed; `state list` shows a
# data source as data.<type>.<name> and a module's resource as module.<m>.<type>.<name>, neither of
# which the exporters list.)
if ! state_out=$(tfrun state list 2>&1); then
  echo "import-pairs: FAIL: terraform state list failed, so nothing was removed or imported:" >&2
  printf '%s\n' "$state_out" | tail -n 5 | sed 's/^/    /' >&2
  exit 1
fi
re=$(IFS='|'; echo "${types[*]}")
state_n=$(printf '%s\n' "$state_out" | awk -v re="^(${re})[.]" '$0 ~ re { n++ } END { print n + 0 }')

if [ ! -s "$pairs_file" ]; then
  echo "import-pairs: FAIL: $pairs_file is missing or empty, so there is nothing to import (state holds $state_n instance(s) of: ${types[*]})." >&2
  exit 1
fi

addrs=()
ids=()
while IFS=' ' read -r c1 c2 c3 _ || [ -n "${c1:-}" ]; do
  [ -n "${c1:-}" ] || continue
  if [ "$typed" -eq 1 ]; then addr="$c1.$c2"; cols=("$c1" "$c2" "${c3:-}")
  else addr="${types[0]}.$c1"; cols=("$c1" "${c2:-}" "${c3:-}"); fi
  id=${cols[$((id_col - 1))]:-}
  if [ -z "$id" ]; then
    echo "import-pairs: FAIL: $pairs_file line for $addr has no value in column $id_col; nothing was removed or imported." >&2
    exit 1
  fi
  addrs+=("$addr")
  ids+=("$id")
done < "$pairs_file"

if [ "${#addrs[@]}" -ne "$state_n" ]; then
  echo "import-pairs: FAIL: $pairs_file lists ${#addrs[@]} resource(s) but state holds $state_n instance(s) of: ${types[*]}. Every one must be re-imported, so nothing was removed or imported." >&2
  exit 1
fi

fail=0
rm_ok=()
echo "==> Removing from state..."
for i in "${!addrs[@]}"; do
  if out=$(tfrun state rm "${addrs[$i]}" 2>&1); then
    echo "Removed ${addrs[$i]}"
    rm_ok[i]=1
  else
    echo "FAIL (state rm): ${addrs[$i]} (ID=${ids[$i]}); it was NOT re-imported:"
    printf '%s\n' "$out" | tail -n 3 | sed 's/^/    /'
    rm_ok[i]=0
    fail=$((fail + 1))
  fi
done

echo "==> Re-importing by ID..."
imported=0
for i in "${!addrs[@]}"; do
  [ "${rm_ok[$i]}" -eq 1 ] || continue
  rc=0
  result=$(tfrun import ${import_args[@]+"${import_args[@]}"} "${addrs[$i]}" "${ids[$i]}" 2>&1) || rc=$?
  if [ "$rc" -eq 0 ] && grep -q "Import successful" <<< "$result"; then
    echo "OK: ${addrs[$i]} (ID=${ids[$i]})"
    imported=$((imported + 1))
  else
    echo "FAIL (import): ${addrs[$i]} (ID=${ids[$i]}, exit $rc); it is no longer in state but still exists on the server, re-import or clean it up by hand:"
    printf '%s\n' "$result" | tail -n 5 | sed 's/^/    /'
    fail=$((fail + 1))
  fi
done

if [ "$fail" -gt 0 ]; then
  echo "import-pairs: FAIL: $fail of ${#addrs[@]} resource(s) failed ($imported re-imported)." >&2
  exit 1
fi
echo "import-pairs: ok: ${#addrs[@]} resource(s) removed from state and re-imported."
exit 0
