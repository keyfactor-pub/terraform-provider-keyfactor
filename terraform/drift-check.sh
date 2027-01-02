#!/usr/bin/env bash
#
# terraform/drift-check.sh -- strict / report-mode analysis of a saved Terraform plan.
#
# A plain `terraform plan` exits 0 whether or not it found changes, so a drift-check built on it
# passes on a non-empty plan. This script reads the JSON of a saved plan
# (`terraform show -json <planfile>`) and decides whether the plan is empty enough. demo-common.mk's
# drift_check_sh macro runs `plan -out`, `show -json` and then this script; call it by hand with
# any plan JSON.
#
# Usage:
#   drift-check.sh --plan-json FILE [--mode strict|report] [--check NAME] [--known-file FILE]...
#
#   --plan-json FILE   `terraform show -json <planfile>` output (required)
#   --mode strict      (default) exit 1 when anything counts as drift
#   --mode report      print the same lines but always exit 0 (post-import-check's default)
#   --check NAME       label used in the output. `post-import` selects the post-import (and both)
#                      scopes of the known-drift files; any other NAME selects the final (and both)
#                      scopes.
#   --known-file FILE  a documented known-drift list (repeatable); format below
#
# What counts, per resource in the plan that is managed and not a no-op:
#   * create, delete, replace (and any other action but update) always count, one per resource,
#     whatever the allowlists say: the resource itself is missing, extra or being rebuilt;
#   * an in-place update counts per top-level attribute. An attribute is changed when its
#     before and after values differ OR when after_unknown holds a true leaf anywhere under it
#     (a "(known after apply)" value). An update in which no attribute difference can be found
#     counts as one, so a non-empty plan can never pass by accident.
#   Each changed attribute is then classified:
#     allowlisted  its name is on the write-only list below (any resource type): ignored;
#     known        a known-drift entry in scope matches resource_type.attribute: printed as
#                  KNOWN-DRIFT, counted separately, never fails;
#     drift        everything else: printed as DRIFT-ATTR, counts, fails in strict mode.
#   Data sources, outputs and refresh-only notes (resource_drift) are not looked at.
#
# Output (stable, greppable; values are NEVER printed, only names and the kind of change, so a
# sensitive value is never printed):
#   DRIFT-RESOURCE <address>: <actions>
#   DRIFT-ATTR <address>.<attribute> (known-after-apply|null->set|set->null|changed)
#   KNOWN-DRIFT <resource_type>.<attribute> (<reference>) at <address>
#   ALLOWLISTED write-only: <resource_type>.<attribute> xN, ...
#   DRIFT: <N> attrs not allowlisted (check=<c> mode=<m> known=<K> allowlisted=<W> structural=<S>)
# N = drifting attributes + structural resources. terraform/GNUmakefile's CLASSIFY_LOG sums the N
# and K of every DRIFT: line in a demo's log to put "PASS (drift: N attrs)" in the harness CSV.
#
# Exit status: 0 nothing to report (or report mode), 1 drift in strict mode, 2 bad usage / known-
# drift file / plan JSON, 3 is reserved for the caller (demo-common.mk) when plan or show failed.
#
# Known-drift file format (one entry per line, `#` starts a comment, blank lines ignored):
#   <scope> <resource_type>.<attribute> <reference>      # why / where it is documented
#   scope      post-import (a gap import-all leaves that reconcile settles), final (still there
#              at the final drift-check) or both
#   reference  GH-<issue number>  an existing GitHub issue, or
#              UNFILED:<slug>     a gap that has no issue yet (the slug names it until one exists)
# An entry without a valid reference is an error: undocumented drift cannot be listed.
#
# Write-only allowlist. Matched on the top-level attribute NAME, whatever the resource type.
# Citations are keyfactor/<file>:<line> in this repository.
#   Named in CLAUDE.md / the D7 plan:
#     csr                   resource_keyfactor_certificate.go:263
#     key_password          resource_keyfactor_certificate.go:269 (and _certificate_deploy.go:255)
#     private_key           resource_keyfactor_certificate.go:523
#     enrollment_password   resource_keyfactor_certificate.go:530
#     jks, pfx, zip         resource_keyfactor_certificate.go:546, :553, :560
#     store_password        resource_keyfactor_certificate_store.go:124, import comment :1133-1135
#     param_values          resource_keyfactor_pam_provider.go:51 (secret values write-only, :53/:69)
#     auth_certificate      resource_keyfactor_certificate_authority.go:291
#   Added here, each declared write-only by its own schema (CA schema text at
#   resource_keyfactor_certificate_authority.go:24 lists the four secrets):
#     client_secret         resource_keyfactor_certificate_authority.go:378 ("Write-only; cannot be read back")
#     force_save            resource_keyfactor_certificate_authority.go:430 ("Write-only: not returned by the server")
#     auth_certificate_password  resource_keyfactor_certificate_authority.go:297 ("Write-only.")
#     explicit_password     resource_keyfactor_certificate_authority.go:283 ("Write-only ...")
#     server_password       resource_keyfactor_certificate_store.go:136; the import comment at :1133-1135
#                           names ServerPassword among the fields "write-only in the Command API ...
#                           never returned"
#   Deliberately NOT listed (visible as drift or known drift instead): server_username,
#   server_use_ssl, query, certificate_enrollment_pattern, use_cn_as_friendly_name.
#
# Needs bash (3.2 is fine) and jq (1.6 or later).

set -euo pipefail

WRITE_ONLY_ATTRS="enrollment_password csr key_password pfx jks zip private_key store_password param_values auth_certificate client_secret force_save auth_certificate_password explicit_password server_password"

die() {
  echo "drift-check: $*" >&2
  exit 2
}

mode=strict
check=drift-check
plan_json=""
known_files=()

while [ $# -gt 0 ]; do
  case "$1" in
    --mode)
      [ $# -ge 2 ] || die "--mode needs a value"
      mode=$2
      shift 2
      ;;
    --check)
      [ $# -ge 2 ] || die "--check needs a value"
      check=$2
      shift 2
      ;;
    --plan-json)
      [ $# -ge 2 ] || die "--plan-json needs a value"
      plan_json=$2
      shift 2
      ;;
    --known-file)
      [ $# -ge 2 ] || die "--known-file needs a value"
      known_files+=("$2")
      shift 2
      ;;
    -h | --help)
      sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      die "unknown argument: $1 (see --help)"
      ;;
  esac
done

case "$mode" in
  strict | report) ;;
  *) die "--mode must be strict or report, got: $mode" ;;
esac
[ -n "$plan_json" ] || die "--plan-json is required"
[ -r "$plan_json" ] || die "cannot read the plan JSON: $plan_json"
jq -e 'type == "object" and has("format_version") and (has("resource_changes") or has("planned_values"))' "$plan_json" > /dev/null 2>&1 \
  || die "not the JSON of a saved plan (expected 'terraform show -json <planfile>' output): $plan_json"

if [ "$check" = post-import ]; then
  scopes="post-import both"
else
  scopes="final both"
fi

# --- known-drift files -> newline-separated "type.attr=ref" lines in scope --------------------
re_entry='^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$'
re_ref='^(GH-[0-9]+|UNFILED:[a-z0-9][a-z0-9-]*)$'
known_lines=""
for kf in ${known_files[@]+"${known_files[@]}"}; do
  [ -r "$kf" ] || die "known-drift file not readable: $kf"
  lineno=0
  while IFS= read -r raw || [ -n "$raw" ]; do
    lineno=$((lineno + 1))
    line=${raw%%#*}
    scope="" entry="" ref="" extra=""
    read -r scope entry ref extra <<< "$line" || true
    [ -n "$scope" ] || continue
    [ -z "$extra" ] || die "$kf:$lineno: unexpected text after the reference (notes go after a '#')"
    case "$scope" in
      post-import | final | both) ;;
      *) die "$kf:$lineno: scope must be post-import, final or both, got: $scope" ;;
    esac
    [[ $entry =~ $re_entry ]] || die "$kf:$lineno: entry must look like resource_type.attribute, got: ${entry:-<missing>}"
    [[ $ref =~ $re_ref ]] || die "$kf:$lineno: reference must be GH-<issue number> or UNFILED:<slug>, got: ${ref:-<missing>}"
    case " $scopes " in
      *" $scope "*) known_lines="${known_lines}${entry}=${ref}"$'\n' ;;
    esac
  done < "$kf"
done

known_json=$(printf '%s' "$known_lines" | jq -R -s -c '
  split("\n") | map(select(length > 0) | split("=")
    | {type: (.[0] | split(".")[0]), attr: (.[0] | split(".")[1]), ref: .[1]})') \
  || die "could not build the known-drift list"
wo_json=$(printf '%s\n' $WRITE_ONLY_ATTRS | jq -R . | jq -s -c .)

# --- classification ------------------------------------------------------------------------
read -r -d '' JQ_PROG << 'JQ' || true
def changed_attrs($ch):
  ($ch.before // {}) as $b | ($ch.after // {}) as $a | ($ch.after_unknown // {}) as $u
  | ((($b | keys) + ($a | keys) + ($u | keys)) | unique) as $keys
  | [ $keys[] as $k
      | (([$u[$k]? | .. | select(. == true)] | length) > 0) as $unk
      | select($unk or ($b[$k] != $a[$k]))
      | { attr: $k,
          kind: (if $unk then "known-after-apply"
                 elif $b[$k] == null then "null->set"
                 elif $a[$k] == null then "set->null"
                 else "changed" end) } ];

. as $plan
| [ ($plan.resource_changes // [])[]
    | select(.mode == "managed" and .change.actions != ["no-op"]) ] as $rcs
| [ $rcs[] | select(.change.actions == ["update"]) | {rc: ., ca: changed_attrs(.change)} ] as $upd
| {
    structural:
      ( [ $rcs[] | select(.change.actions != ["update"])
          | {address, type, what: (.change.actions | join("+"))} ]
      + [ $upd[] | select((.ca | length) == 0)
          | {address: .rc.address, type: .rc.type, what: "update (no attribute-level difference found)"} ] ),
    attrs:
      [ $upd[] | .rc as $rc | .ca[] | . + {address: $rc.address, type: $rc.type}
        | . as $x
        | ( if (($wo | map(select(. == $x.attr)) | length) > 0) then {class: "allowlisted"}
            else ( ($kn | map(select(.type == $x.type and .attr == $x.attr)) | .[0]) as $k
                   | if $k != null then {class: "known", ref: $k.ref} else {class: "drift"} end )
            end ) as $c
        | . + $c ]
  }
JQ

report=$(jq -c --argjson wo "$wo_json" --argjson kn "$known_json" "$JQ_PROG" "$plan_json") \
  || die "could not analyse the plan JSON (jq failed): $plan_json"

counts=$(printf '%s' "$report" | jq -r '[
  (.attrs | map(select(.class == "drift")) | length),
  (.attrs | map(select(.class == "known")) | length),
  (.attrs | map(select(.class == "allowlisted")) | length),
  (.structural | length)] | @tsv')
IFS=$'\t' read -r n_drift n_known n_allow n_struct <<< "$counts"
n_total=$((n_drift + n_struct))

printf '%s' "$report" | jq -r '
  (.structural | sort_by(.address)[] | "DRIFT-RESOURCE \(.address): \(.what)"),
  (.attrs | sort_by(.address, .attr)[] | select(.class == "drift") | "DRIFT-ATTR \(.address).\(.attr) (\(.kind))"),
  (.attrs | sort_by(.address, .attr)[] | select(.class == "known") | "KNOWN-DRIFT \(.type).\(.attr) (\(.ref)) at \(.address)"),
  (.attrs | map(select(.class == "allowlisted")) | group_by(.type + "." + .attr)
    | map("\(.[0].type).\(.[0].attr) x\(length)")
    | if length > 0 then "ALLOWLISTED write-only: " + join(", ") else empty end)'

echo "DRIFT: $n_total attrs not allowlisted (check=$check mode=$mode known=$n_known allowlisted=$n_allow structural=$n_struct)"

if [ "$n_total" -gt 0 ]; then
  if [ "$mode" = strict ]; then
    echo "DRIFT-CHECK FAILED (strict, check=$check): $n_total item(s) above are neither write-only attributes nor documented known drift."
    exit 1
  fi
  echo "DRIFT-REPORT (report mode, check=$check): $n_total item(s) above are neither write-only attributes nor documented known drift; not failing."
fi
exit 0
