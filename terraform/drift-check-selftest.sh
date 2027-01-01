#!/usr/bin/env bash
#
# terraform/drift-check-selftest.sh -- offline test of drift-check.sh against the synthetic plan
# fixtures in drift-check-fixtures/ (no lab, no terraform, no network). Run via
# `make -C terraform drift-check-selftest`; exits non-zero when any case is wrong.
#
# Each case: t <name> <expected exit> <pattern>... -- with the helper's arguments in the ARGS
# array. A pattern is a fixed string that must appear in the output; one starting with '!' must
# NOT appear. Every fixture's fake secrets start with SUPERSECRET, which no case may ever print.

set -u

here=$(cd "$(dirname "$0")" && pwd)
H="$here/drift-check.sh"
F="$here/drift-check-fixtures"
bad=0
ARGS=()

t() {
  local name=$1 want=$2 out rc ok=1 p
  shift 2
  out=$("$H" ${ARGS[@]+"${ARGS[@]}"} 2>&1)
  rc=$?
  [ "$rc" -eq "$want" ] || ok=0
  for p in "$@"; do
    case "$p" in
      '!'*) if grep -qF -- "${p#!}" <<< "$out"; then ok=0; fi ;;
      *) if ! grep -qF -- "$p" <<< "$out"; then ok=0; fi ;;
    esac
  done
  if grep -qF -- 'SUPERSECRET' <<< "$out"; then
    ok=0
    name="$name [PRINTED A SECRET VALUE]"
  fi
  if [ "$ok" -eq 1 ]; then
    echo "ok   $name"
  else
    echo "BAD  $name (exit $rc, want $want)"
    sed 's/^/       | /' <<< "$out"
    bad=1
  fi
}

# --- an empty plan passes ---------------------------------------------------------------------
ARGS=(--plan-json "$F/noop.json")
t "no-op plan, strict: DRIFT 0, exit 0" 0 'DRIFT: 0 attrs not allowlisted' '!DRIFT-ATTR' '!DRIFT-RESOURCE'

# --- write-only attributes are never flagged --------------------------------------------------
ARGS=(--plan-json "$F/writeonly-only.json")
t "write-only-only plan, strict: nothing flagged, exit 0" 0 \
  'DRIFT: 0 attrs not allowlisted' 'allowlisted=15' '!DRIFT-ATTR' '!DRIFT-RESOURCE' '!KNOWN-DRIFT'

# --- documented known drift: visible, counted separately, not blocking -----------------------
ARGS=(--plan-json "$F/known-store.json" --known-file "$F/known-ok.txt" --check post-import)
t "known drift in scope (post-import): KNOWN-DRIFT lines, exit 0" 0 \
  'KNOWN-DRIFT keyfactor_certificate_store.server_use_ssl (UNFILED:store-import-server-fields) at keyfactor_certificate_store.k8s_tls[0]' \
  'KNOWN-DRIFT keyfactor_certificate_store.server_username (UNFILED:store-import-server-fields) at keyfactor_certificate_store.k8s_opaque[0]' \
  'DRIFT: 0 attrs not allowlisted' 'known=4' 'allowlisted=2' '!DRIFT-ATTR'
ARGS=(--plan-json "$F/known-store.json" --known-file "$F/known-ok.txt" --check drift-check)
t "post-import-scoped entries do not excuse the final check: strict exit 1" 1 \
  'DRIFT-ATTR keyfactor_certificate_store.k8s_tls[0].server_use_ssl (null->set)' 'DRIFT: 4 attrs' 'known=0' 'DRIFT-CHECK FAILED'
ARGS=(--plan-json "$F/known-store.json" --check post-import --mode report)
t "unlisted drift, report mode: printed, exit 0" 0 \
  'DRIFT-ATTR keyfactor_certificate_store.k8s_opaque[0].server_username (null->set)' 'DRIFT: 4 attrs' 'DRIFT-REPORT' 'mode=report' '!DRIFT-CHECK FAILED'

# --- a non-allowlisted diff -------------------------------------------------------------------
ARGS=(--plan-json "$F/drift.json")
t "non-allowlisted diff, strict: fails" 1 \
  'DRIFT-ATTR keyfactor_certificate_authority.demo.key_retention (changed)' 'DRIFT: 1 attrs' 'allowlisted=1' 'DRIFT-CHECK FAILED'
ARGS=(--plan-json "$F/drift.json" --mode report)
t "non-allowlisted diff, report: printed, exit 0" 0 \
  'DRIFT-ATTR keyfactor_certificate_authority.demo.key_retention (changed)' 'DRIFT: 1 attrs' 'mode=report' 'DRIFT-REPORT'
ARGS=(--plan-json "$F/drift.json" --known-file "$F/known-ok.txt" --check drift-check)
t "final-scoped known entry excuses it in the final check" 0 \
  'KNOWN-DRIFT keyfactor_certificate_authority.key_retention (GH-191)' 'DRIFT: 0 attrs' 'known=1'
ARGS=(--plan-json "$F/drift.json" --known-file "$F/known-ok.txt" --check post-import)
t "final-scoped known entry does not apply to post-import" 1 'DRIFT-ATTR keyfactor_certificate_authority.demo.key_retention' 'known=0'

# --- after_unknown leaves ---------------------------------------------------------------------
ARGS=(--plan-json "$F/unknown-leaf.json")
t "after_unknown true leaf counts, top level and nested" 1 \
  'DRIFT-ATTR keyfactor_certificate.csr["full"].dns_sans (known-after-apply)' \
  'DRIFT-ATTR keyfactor_certificate.csr["full"].inventory (known-after-apply)' 'DRIFT: 2 attrs' '!ip_sans'
ARGS=(--plan-json "$F/unknown-leaf.json" --known-file "$F/known-ok.txt" --check post-import)
t "a both-scoped entry covers an unknown attribute, the other still drifts" 1 \
  'KNOWN-DRIFT keyfactor_certificate.dns_sans (UNFILED:cert-import-sans-unknown)' 'DRIFT-ATTR keyfactor_certificate.csr["full"].inventory' 'DRIFT: 1 attrs' 'known=1'

# --- structural changes fail regardless of allowlists ------------------------------------------
ARGS=(--plan-json "$F/replace-allowlisted.json")
t "replace whose changed attribute is write-only still fails (strict)" 1 \
  'DRIFT-RESOURCE keyfactor_certificate.csr: delete+create' 'structural=1' 'DRIFT-CHECK FAILED'
ARGS=(--plan-json "$F/replace-allowlisted.json" --mode report)
t "replace in report mode: listed, exit 0" 0 'DRIFT-RESOURCE keyfactor_certificate.csr: delete+create' 'DRIFT: 1 attrs' 'DRIFT-REPORT'
ARGS=(--plan-json "$F/create.json")
t "create fails (strict)" 1 'DRIFT-RESOURCE keyfactor_certificate_authority.demo: create' 'structural=1'
ARGS=(--plan-json "$F/update-no-attr.json")
t "an update with no visible attribute difference still fails (strict)" 1 \
  'DRIFT-RESOURCE keyfactor_application.demo: update (no attribute-level difference found)'

# --- sensitive values are never printed -------------------------------------------------------
ARGS=(--plan-json "$F/sensitive.json")
t "sensitive and unmarked values: attribute names printed, values never" 1 \
  'DRIFT-ATTR keyfactor_certificate_authority.demo.some_credential (changed)' \
  'DRIFT-ATTR keyfactor_certificate_authority.demo.plain_note (changed)' '!BEFORE-VALUE' '!AFTER-VALUE'

# --- bad input is exit 2, not a pass ----------------------------------------------------------
ARGS=(--plan-json "$F/not-a-plan.json")
t "a state document is not a plan: exit 2" 2 'not the JSON of a saved plan'
ARGS=(--plan-json "$F/does-not-exist.json")
t "missing plan JSON: exit 2" 2 'cannot read the plan JSON'
ARGS=(--plan-json "$F/noop.json" --mode lenient)
t "unknown mode: exit 2" 2 '--mode must be strict or report'
ARGS=(--plan-json "$F/noop.json" --known-file "$F/does-not-exist.txt")
t "missing known-drift file: exit 2" 2 'known-drift file not readable'
ARGS=(--plan-json "$F/noop.json" --known-file "$F/known-no-ref.txt")
t "known-drift entry without a reference: exit 2" 2 'reference must be GH-<issue number> or UNFILED:<slug>'
ARGS=(--plan-json "$F/noop.json" --known-file "$F/known-bad-ref.txt")
t "known-drift entry with a '#185'-style reference: exit 2" 2 'reference must be GH-<issue number> or UNFILED:<slug>'
ARGS=(--plan-json "$F/noop.json" --known-file "$F/known-bad-scope.txt")
t "known-drift entry with an unknown scope: exit 2" 2 'scope must be post-import, final or both'
ARGS=(--plan-json "$F/noop.json" --known-file "$F/known-extra-text.txt")
t "known-drift entry with trailing text outside a comment: exit 2" 2 'unexpected text after the reference'

# --- every known-drift file the harness ships must parse --------------------------------------
shipped=()
for f in "$here"/known-drift/*.txt "$here"/*_demo/known-drift.txt; do
  [ -e "$f" ] && shipped+=(--known-file "$f")
done
ARGS=(--plan-json "$F/noop.json" ${shipped[@]+"${shipped[@]}"})
t "all shipped known-drift lists are valid" 0 'DRIFT: 0 attrs'

if [ "$bad" -eq 0 ]; then
  echo "drift-check-selftest: all cases ok"
else
  echo "drift-check-selftest: FAILED"
fi
exit "$bad"
