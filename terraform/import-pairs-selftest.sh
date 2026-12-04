#!/usr/bin/env bash
#
# terraform/import-pairs-selftest.sh -- offline test of import-pairs.sh with a FAKE terraform on PATH
# (no lab, no real terraform, no network, no state file). Run via
# `make -C terraform import-pairs-selftest`; exits non-zero when any case is wrong.
#
# The fake terraform (written to a temp dir) logs every call to $FAKE_LOG and is steered by:
#   FAKE_STATE_LIST       text `state list` prints (default: empty)
#   FAKE_STATE_LIST_FAIL  1: `state list` exits 1
#   FAKE_RM_FAIL          space-separated addresses whose `state rm` exits 1
#   FAKE_IMPORT_FAIL      space-separated addresses whose `import` exits 1
#   FAKE_IMPORT_SILENT    space-separated addresses whose `import` exits 0 WITHOUT "Import successful"
#
# Each case: t <name> <expected exit> <pattern>... -- run in a fresh temp dir holding the case's
# _import_pairs.txt. A pattern is a fixed string that must appear in the combined output or in the
# call log; one starting with '!' must NOT appear.

set -u

here=$(cd "$(dirname "$0")" && pwd)
H="$here/import-pairs.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
export FAKE_LOG="$work/calls.log"
export PATH="$work/bin:$PATH"

cat > "$work/bin/terraform" <<'EOF'
#!/bin/bash
# fake terraform: record the call, behave per the FAKE_* variables
echo "terraform $* [rc=${TF_CLI_CONFIG_FILE-unset}]" >> "$FAKE_LOG"
has() { local w; for w in $1; do [ "$w" = "$2" ] && return 0; done; return 1; }
case "$1 $2" in
  "state list")
    [ "${FAKE_STATE_LIST_FAIL:-0}" = 1 ] && { echo "No state file was found!" >&2; exit 1; }
    [ -n "${FAKE_STATE_LIST:-}" ] && printf '%s\n' "$FAKE_STATE_LIST"
    exit 0 ;;
  "state rm")
    has "${FAKE_RM_FAIL:-}" "$3" && { echo "Error: no matching objects for $3" >&2; exit 1; }
    echo "Removed $3"; exit 0 ;;
esac
if [ "$1" = import ]; then
  addr=${@: -2:1}
  has "${FAKE_IMPORT_FAIL:-}" "$addr" && { echo "Error: Cannot import $addr" >&2; exit 1; }
  has "${FAKE_IMPORT_SILENT:-}" "$addr" && { echo "(nothing)"; exit 0; }
  echo "Import successful!"; exit 0
fi
exit 0
EOF
chmod +x "$work/bin/terraform"

bad=0
ARGS=()
PAIRS=""

t() {
  local name=$1 want=$2 out rc ok=1 p log
  shift 2
  mkdir -p "$work/run" && : > "$FAKE_LOG"
  printf '%s' "$PAIRS" > "$work/run/_import_pairs.txt"
  [ "$PAIRS" = "@missing" ] && rm -f "$work/run/_import_pairs.txt"
  out=$(cd "$work/run" && "$H" ${ARGS[@]+"${ARGS[@]}"} 2>&1)
  rc=$?
  log=$(cat "$FAKE_LOG")
  [ "$rc" -eq "$want" ] || ok=0
  for p in "$@"; do
    case "$p" in
      '!'*) if grep -qF -- "${p#!}" <<< "$out
$log"; then ok=0; fi ;;
      *) if ! grep -qF -- "$p" <<< "$out
$log"; then ok=0; fi ;;
    esac
  done
  if [ "$ok" -eq 1 ]; then
    echo "ok   $name"
  else
    echo "BAD  $name (exit $rc, want $want)"
    sed 's/^/       out| /' <<< "$out"
    sed 's/^/       log| /' <<< "$log"
    bad=1
  fi
}

TFW=(-- TF_CLI_CONFIG_FILE=.terraformrc terraform)
ARGS=(--type keyfactor_application --import-arg -var=suffix=_TF "${TFW[@]}")
STATE3=$'keyfactor_application.a\nkeyfactor_application.b\nkeyfactor_application.c\ndata.keyfactor_application.x\nkeyfactor_role.r\nmodule.m.keyfactor_application.z'
PAIRS=$'a 1\nb 2\nc 3\n'

# --- all good ---------------------------------------------------------------------------------
export FAKE_STATE_LIST="$STATE3" FAKE_STATE_LIST_FAIL=0 FAKE_RM_FAIL="" FAKE_IMPORT_FAIL="" FAKE_IMPORT_SILENT=""
t "all imports ok: exit 0, 3 removed, 3 imported" 0 \
  'OK: keyfactor_application.a (ID=1)' 'OK: keyfactor_application.c (ID=3)' 'import-pairs: ok: 3 resource(s)' \
  'terraform state rm keyfactor_application.b' 'terraform import -var=suffix=_TF keyfactor_application.b 2 [rc=.terraformrc]' \
  '!FAIL'

# --- an import fails: all attempted, nonzero ---------------------------------------------------
FAKE_IMPORT_FAIL="keyfactor_application.b"
t "one import fails: all three attempted, FAIL line, exit 1" 1 \
  'FAIL (import): keyfactor_application.b (ID=2, exit 1)' 'still exists on the server' \
  'OK: keyfactor_application.a (ID=1)' 'OK: keyfactor_application.c (ID=3)' \
  'terraform import -var=suffix=_TF keyfactor_application.c 3' 'import-pairs: FAIL: 1 of 3'

FAKE_IMPORT_FAIL="keyfactor_application.a keyfactor_application.c"
t "two imports fail: both reported, exit 1" 1 \
  'FAIL (import): keyfactor_application.a' 'FAIL (import): keyfactor_application.c' 'OK: keyfactor_application.b' 'import-pairs: FAIL: 2 of 3'

FAKE_IMPORT_FAIL="" FAKE_IMPORT_SILENT="keyfactor_application.c"
t "import exits 0 without 'Import successful': exit 1" 1 \
  'FAIL (import): keyfactor_application.c (ID=3, exit 0)' 'OK: keyfactor_application.a (ID=1)'

# --- a state rm fails ---------------------------------------------------------------------------
FAKE_IMPORT_SILENT="" FAKE_RM_FAIL="keyfactor_application.b"
t "state rm fails: exit 1, that one is not imported, the others still are" 1 \
  'FAIL (state rm): keyfactor_application.b (ID=2)' 'terraform import -var=suffix=_TF keyfactor_application.a 1' \
  'terraform import -var=suffix=_TF keyfactor_application.c 3' '!terraform import -var=suffix=_TF keyfactor_application.b' \
  'import-pairs: FAIL: 1 of 3'

# --- nothing to import / mismatch ---------------------------------------------------------------
FAKE_RM_FAIL=""
PAIRS=""
t "empty pairs file but state holds the resources: exit 1, state untouched" 1 \
  'is missing or empty' 'state holds 3 instance(s)' '!terraform state rm' '!terraform import'

PAIRS="@missing"
t "missing pairs file: exit 1, state untouched" 1 'is missing or empty' '!terraform state rm' '!terraform import'

PAIRS=""
FAKE_STATE_LIST=""
t "empty pairs AND empty state: still exit 1 (imports nothing)" 1 'is missing or empty' 'state holds 0 instance(s)' '!terraform import'

PAIRS=$'a 1\nb 2\n'
FAKE_STATE_LIST="$STATE3"
t "pairs lists 2 but state holds 3: exit 1 before anything is removed" 1 \
  'lists 2 resource(s) but state holds 3' 'nothing was removed or imported' '!terraform state rm' '!terraform import'

PAIRS=$'a 1\nb 2\nc 3\n'
FAKE_STATE_LIST_FAIL=1
t "state list fails: exit 1, nothing removed" 1 'terraform state list failed' '!terraform state rm' '!terraform import'
FAKE_STATE_LIST_FAIL=0

PAIRS=$'a 1\nb\nc 3\n'
t "a pairs line without an ID: exit 1, nothing removed" 1 'has no value in column 2' '!terraform state rm'

# --- count / for_each instance addresses ----------------------------------------------------------
PAIRS=$'k[0] 7\nk["full"] 8\n'
FAKE_STATE_LIST=$'keyfactor_application.k[0]\nkeyfactor_application.k["full"]'
t "instance addresses keep their index" 0 \
  'terraform state rm keyfactor_application.k[0]' 'terraform import -var=suffix=_TF keyfactor_application.k["full"] 8' 'import-pairs: ok: 2'

# --- --type with --id-col (store_type layout: name id short_name, import by short_name) ---------------
ARGS=(--type keyfactor_certificate_store_type --id-col 3 "${TFW[@]}")
PAIRS=$'one 11 SNone\ntwo 12 SNtwo\n'
FAKE_STATE_LIST=$'keyfactor_certificate_store_type.one\nkeyfactor_certificate_store_type.two'
t "--id-col 3 imports by the third column, no import args" 0 \
  'terraform import keyfactor_certificate_store_type.one SNone' 'terraform import keyfactor_certificate_store_type.two SNtwo' 'import-pairs: ok: 2'

# --- --typed (release_validation layout: type name id) -------------------------------------------------
ARGS=(--typed --type keyfactor_certificate --type keyfactor_certificate_store --import-arg -var=suffix=_TF "${TFW[@]}")
PAIRS=$'keyfactor_certificate c1 100\nkeyfactor_certificate_store s1 200\n'
FAKE_STATE_LIST=$'keyfactor_certificate.c1\nkeyfactor_certificate_store.s1\nkeyfactor_certificate_deployment.d1'
t "--typed: two types, a third (deployment) type in state is not counted" 0 \
  'terraform import -var=suffix=_TF keyfactor_certificate.c1 100' 'terraform import -var=suffix=_TF keyfactor_certificate_store.s1 200' 'import-pairs: ok: 2'

FAKE_STATE_LIST=$'keyfactor_certificate.c1\nkeyfactor_certificate.c2\nkeyfactor_certificate_store.s1'
t "--typed: an exporter-skipped certificate (state 3, pairs 2): exit 1" 1 'lists 2 resource(s) but state holds 3'

# --- usage errors ----------------------------------------------------------------------------------------
ARGS=(--type keyfactor_application)
t "no terraform command words: exit 2" 2 'must follow --'
ARGS=("${TFW[@]}")
t "no --type: exit 2" 2 'at least one --type'
ARGS=(--type a --type b "${TFW[@]}")
t "two --type without --typed: exit 2" 2 'exactly one --type'

if [ "$bad" -eq 0 ]; then
  echo "import-pairs-selftest: all cases ok"
else
  echo "import-pairs-selftest: FAILED"
fi
exit "$bad"
