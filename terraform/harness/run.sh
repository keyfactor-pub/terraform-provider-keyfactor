#!/bin/bash
# run.sh <demo>
#
# Quiet wrapper around `make <demo>-lifecycle`: same behaviour, same exit code,
# but the full output goes to a log file and only a compact, secret-redacted
# summary reaches stdout. Invoked by `make <demo>-run`, `make harness` and
# `make harness-run` (terraform/GNUmakefile); see harness/README.md.
#
# Environment (all optional):
#   HARNESS_MODE          PROVIDER_MODE to run with (dev|registry|release; default registry)
#   HARNESS_PROVIDER_VERSION  PROVIDER_VERSION of a release-mode run (required when HARNESS_MODE=release; the
#                         release under test, e.g. 2.10.0-rc.9). The summary records the provider mode, version, zip
#                         sha256 and binary sha256 (from terraform/.provider-release/<version>/release.json), and the
#                         classifier marks a run INVALID when the log does not prove that exact release was installed
#   HARNESS_RELEASE_ROOT  where the fetched releases are (default terraform/.provider-release; a test seam)
#   HARNESS_SUFFIX        SUFFIX in effect (recorded in the summary only; a
#                         SUFFIX given on the make command line already
#                         reaches the demo through MAKEFLAGS)
#   HARNESS_MAKE          make binary (default: make)
#   HARNESS_VERBOSE=1     also stream the full output to stdout (legacy
#                         `make harness` behaviour) and print only a one-line
#                         verdict plus paths afterwards
#   HARNESS_LOG_DIR       log/summary dir (default terraform/.harness-logs, mode 700)
#   HARNESS_RESULTS_JSONL one-line-per-run file (default terraform/harness-results.jsonl)
#   HARNESS_RESULTS_TXT   append a "demo,STATUS,detail" CSV line here
#   DRIFT_FAIL=1          exit 3 when the lifecycle passed but a plan showed
#                         unexpected (non-allowlisted) changes (status DRIFT)
#   HARNESS_DRIFT_SCRAPE  verdict (default): a log that has drift-check.sh `DRIFT: N attrs`
#                         verdict lines is judged by them (PASS, PASS (drift: N attrs),
#                         FAIL for a strict N > 0); they ignore the write-only attributes
#                         that plan text lists. A log with no verdict line is judged by
#                         scraping its plan text (status DRIFT). plan-text: always scrape
#                         the plan text, even where verdict lines exist
#   KEYFACTOR_ENV_FILE    REQUIRED, no default: the lab env file. It names the lab (it must declare
#                         KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT, KFCLAB_SPEC; see ../lab-env.example),
#                         and its secret-looking values are scrubbed from anything printed.
#   LABPF_COMMAND_VERSION the Command version to record (make harness reads it once and passes it on);
#                         without it each run asks the API once. Either way it is exported to the demo's
#                         lifecycle, so its own lab-env-check shows the version instead of "unknown".
#                         LABPF_RESOLVER / LABPF_KUBECTL / LABPF_HEALTHCHECK are lab-preflight.sh's test seams.
#   HARNESS_NO_CAFFEINATE=1  do not hold a macOS `caffeinate -i -s -m -w <pid>` for the length of the run
#                         (lib/awake.sh; HARNESS_CAFFEINATE names another command, a test seam)
#   HARNESS_PMSET         command to read the sleep log with instead of `pmset` (sleep-check.sh; a test seam)
#
# Sleep. A laptop that sleeps mid-run freezes it and resets the lab's connections, so the run holds caffeinate
# (above), and the summary records whether the machine slept anyway: `keep_awake` (how it was kept awake) and
# `system_sleep` (sleeps found in `pmset -g log` between start and end: result none|slept|unknown, events, first,
# last). A run that slept keeps its status; the printed summary says its failures may be the sleep's doing.
#
# Before anything starts, lab-preflight.sh checks the env file names ONE consistent lab (Command and the
# kube API server resolve to the same host) and that the lab answers (one short HealthCheck GET); a failure
# is exit 6 with nothing run and no log written.
# The resolved identity (label, Command host/version, kube server/context) goes into the summary.json
# (`lab`), the results line and the first lines of the printed summary.
#
# Then state-lab-guard.sh checks that the demo's local Terraform state (terraform/<demo>/terraform.tfstate) was
# created against THIS lab; state of another lab, or with no recorded lab, is exit 7 (status LAB_STATE_MISMATCH)
# with nothing run and no log written. HARNESS_ALLOW_LAB_MISMATCH=1 accepts it for one run. See harness/README.md.
#
# Quiet flags exported to terraform (each verified against `terraform <cmd>
# -help` on 1.17): TF_IN_AUTOMATION=1; -no-color and -input=false everywhere
# they exist; -compact-warnings on plan/apply/destroy. They are injected with
# TF_CLI_ARGS_<cmd>, so no makefile edit is needed and an explicit -no-color
# in a recipe is harmless.
#
# Exit code: the lifecycle's own exit code; 130/143 when interrupted;
# 3 for DRIFT under DRIFT_FAIL=1; 4 for INVALID (dev mode, but terraform
# installed the registry provider; release mode, but the log does not prove the verified release was installed) and 5 for a strict drift-check.sh failure
# (`DRIFT: N attrs ... mode=strict`, N > 0), both when the lifecycle itself exited 0; 6 when the lab
# preflight failed (no env file named, identity keys missing, Command and kube on different hosts, the lab
# does not answer); 7 when the demo's local Terraform state belongs to another lab or records none
# (LAB_STATE_MISMATCH).
umask 077
demo=${1:?usage: run.sh <demo>}
HERE=$(cd "$(dirname "$0")" && pwd)
TFDIR=$(dirname "$HERE")
WORKTREE=$(cd "$TFDIR/.." && pwd)
MAKE_BIN=${HARNESS_MAKE:-make}
# shellcheck disable=SC1091
. "$HERE/lib/awake.sh"
harness_keep_awake $$
mode=${HARNESS_MODE:-registry}
provider_version=${HARNESS_PROVIDER_VERSION:-}
release_root=${HARNESS_RELEASE_ROOT:-$TFDIR/.provider-release}
# release mode runs against ONE named release; without its version nothing can be checked, so nothing starts
if [ "$mode" = "release" ] && [ -z "$provider_version" ]; then
  echo "HARNESS $demo: PROVIDER_MODE=release needs HARNESS_PROVIDER_VERSION (PROVIDER_VERSION=<x.y.z[-rc.n]>); not run, nothing was started." >&2
  exit 2
fi
suffix=${HARNESS_SUFFIX:-_TF}
verbose=${HARNESS_VERBOSE:-0}
envfile=${KEYFACTOR_ENV_FILE:-}
case $envfile in "~/"*) envfile=$HOME/${envfile#"~/"} ;; esac

tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/kf-harness-run.XXXXXX")
vals=$tmpdir/redact-values
fifo=$tmpdir/out.fifo
labjson=$tmpdir/lab.json
trap 'rm -rf "$tmpdir"' EXIT

# Which lab is this? Fail closed BEFORE a log is created or anything is started: there is no default env
# file, and it must declare one consistent lab (lab-preflight.sh).
if ! pf_msg=$("$HERE/lab-preflight.sh" --env-file "$envfile" --with-version --check-health --quiet --json "$labjson" 2>&1); then
  printf '%s\n' "$pf_msg" >&2
  echo "HARNESS $demo LAB_PREFLIGHT_FAIL: not run; nothing was started and no log was written." >&2
  if [ -n "${HARNESS_RESULTS_TXT:-}" ]; then
    echo "$demo,LAB_PREFLIGHT_FAIL,$(printf '%s' "$pf_msg" | head -1 | sed 's/^lab-preflight: FAIL: //' | tr ',' ';' | cut -c1-160)" >> "$HARNESS_RESULTS_TXT"
  fi
  exit 6
fi

# Whose state is in the demo's directory? Terraform state is local to this worktree, not to a lab: state left by a
# run against ANOTHER lab (or by one that never recorded its lab) would be refreshed and changed by ID on this
# lab. state-lab-guard.sh scans it read-only and explains; exit 7 with nothing started and no log written.
# HARNESS_ALLOW_LAB_MISMATCH=1 lets one run through (the guard warns).
sg_rc=0
sg_msg=$("$HERE/state-lab-guard.sh" scan --env-file "$envfile" --dir "$TFDIR/$demo" 2>&1) || sg_rc=$?
if [ "$sg_rc" -ne 0 ]; then
  printf '%s\n' "$sg_msg" >&2
  echo "HARNESS $demo LAB_STATE_MISMATCH: not run; nothing was started and no log was written." >&2
  if [ -n "${HARNESS_RESULTS_TXT:-}" ]; then
    echo "$demo,LAB_STATE_MISMATCH,local Terraform state belongs to another lab or records none" >> "$HARNESS_RESULTS_TXT"
  fi
  exit 7
fi
[ -z "$sg_msg" ] || printf '%s\n' "$sg_msg" >&2

# Hand the Command version on to the lifecycle: the demo's lab-env-check prints the lab line again and would
# otherwise say version=unknown (it does not ask the API itself).
if [ -z "${LABPF_COMMAND_VERSION:-}" ]; then
  lab_version=$(jq -r '.command_version // empty' "$labjson" 2>/dev/null)
  [ -z "$lab_version" ] || export LABPF_COMMAND_VERSION=$lab_version
fi

logdir=${HARNESS_LOG_DIR:-$TFDIR/.harness-logs}
results_jsonl=${HARNESS_RESULTS_JSONL:-$TFDIR/harness-results.jsonl}
mkdir -p "$logdir"
chmod 700 "$logdir"
ts=$(date -u +%Y%m%dT%H%M%SZ)
log=$logdir/$demo-$ts.log
sumfile=$logdir/$demo-$ts.summary.json
: > "$log"

# Literal secret values from the env file (never printed) for the redactor.
# shellcheck disable=SC1090
( set -a; [ -r "$envfile" ] && . "$envfile" >/dev/null 2>&1; set +a
  env | grep -E '^[A-Za-z0-9_]*(SECRET|PASSWORD|PASSWD|TOKEN|PRIVATE_KEY|API_KEY)[A-Za-z0-9_]*=' | sed 's/^[^=]*=//'
) > "$vals" 2>/dev/null
chmod 600 "$vals"
export HARNESS_REDACT_VALUES_FILE=$vals

export TF_IN_AUTOMATION=1
export TF_CLI_ARGS_init="-no-color -input=false"
export TF_CLI_ARGS_validate="-no-color"
export TF_CLI_ARGS_plan="-no-color -compact-warnings -input=false"
export TF_CLI_ARGS_apply="-no-color -compact-warnings -input=false"
export TF_CLI_ARGS_destroy="-no-color -compact-warnings -input=false"
export TF_CLI_ARGS_import="-no-color -input=false"
export TF_CLI_ARGS_show="-no-color"
export TF_CLI_ARGS_output="-no-color"

started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
t0=$(date +%s)

mkfifo "$fifo"
# tee ignores INT so a Ctrl-C still lets it flush the log (make gets the signal)
if [ "$verbose" = "1" ]; then ( trap "" INT; exec tee "$log" < "$fifo" ) & else ( trap "" INT; exec tee "$log" < "$fifo" > /dev/null ) & fi
teepid=$!
mode_args=(PROVIDER_MODE="$mode")
[ "$mode" != "release" ] || mode_args+=(PROVIDER_VERSION="$provider_version")
"$MAKE_BIN" --no-print-directory -C "$TFDIR" "$demo-lifecycle" "${mode_args[@]}" > "$fifo" 2>&1 &
pid=$!

interrupted=0
on_signal() { interrupted=$1; kill -TERM "$pid" 2>/dev/null; }
trap 'on_signal 130' INT
trap 'on_signal 143' TERM HUP
rc=0
while true; do
  wait "$pid"; rc=$?
  kill -0 "$pid" 2>/dev/null || break
done
wait "$teepid" 2>/dev/null
[ "$interrupted" != "0" ] && rc=$interrupted
trap - INT TERM HUP

t1=$(date +%s)
dur=$((t1 - t0))
sleepjson=$("$HERE/sleep-check.sh" "$t0" "$t1" 2>/dev/null)
[ -n "$sleepjson" ] || sleepjson='{"result":"unknown","events":null,"first":null,"last":null,"reason":"sleep-check.sh failed"}'

# Tighten any state/plan artifacts the run left in the demo dir (belt and
# braces on top of umask 077 in demo-common.mk; also fixes files from old runs).
chmod -f 600 "$TFDIR/$demo"/tf_state.json "$TFDIR/$demo"/terraform.tfstate* "$TFDIR/$demo"/*.tfplan "$TFDIR/$demo"/tfplan* 2>/dev/null

allow=()
[ -r "$TFDIR/$demo/drift-allowlist.txt" ] && allow=(--allowlist "$TFDIR/$demo/drift-allowlist.txt")
parsed=$("$HERE/parse-log.pl" "${allow[@]}" "$log")
if [ -z "$parsed" ]; then parsed='{"log_lines":0,"steps":[],"plans":{"total":0,"clean":0,"with_changes":0},"failed":null,"errors":[],"warnings":{},"plain_errors":["parse-log.pl failed"],"harness_fail":[],"skipped":null,"auth_preflight":null,"provider":{},"cleanup":null,"drift":[],"drift_allowed":[],"allowlist":{"rejected":[]}}'; fi

head=$(git -C "$WORKTREE" rev-parse --short HEAD 2>/dev/null || echo unknown)
dirty=false
git -C "$WORKTREE" diff --quiet HEAD 2>/dev/null || dirty=true
provider_bin=${PROVIDER_BIN:-$TFDIR/.provider-bin}/terraform-provider-keyfactor
prov_sha=""
[ "$mode" = "dev" ] && [ -f "$provider_bin" ] && prov_sha=$(shasum -a 256 "$provider_bin" | cut -c1-12)
# release mode: what was verified (release.json) and the dependency check of the release binary (deps-check.json),
# recorded as the run's provider. Absent (the fetch never happened) is recorded as such; the classifier decides.
relinfo='{}'
if [ "$mode" = "release" ]; then
  depsj=$(jq -c . "$release_root/$provider_version/deps-check.json" 2>/dev/null); [ -n "$depsj" ] || depsj=null
  relinfo=$(jq -c --arg v "$provider_version" --argjson d "$depsj" '
    {mode: "release", version: $v, tag: .tag, repo: .repo, zip_name: .zip_name, zip_sha256: .zip_sha256, binary_sha256: .binary_sha256,
     sha256: (.binary_sha256[:12]), path: .mirror, signing_key_id: .signing_key_id, signing_fingerprint: .signing_fingerprint,
     deps_check: $d}' "$release_root/$provider_version/release.json" 2>/dev/null)
  [ -n "$relinfo" ] || relinfo=$(jq -nc --arg v "$provider_version" '{mode: "release", version: $v, unverified: true}')
fi

jq -n --argjson p "$parsed" --slurpfile lab "$labjson" --argjson relinfo "$relinfo" \
  --arg demo "$demo" --arg mode "$mode" --arg suffix "$suffix" \
  --arg worktree "$WORKTREE" --arg head "$head" --argjson dirty "$dirty" \
  --arg started "$started" --argjson dur "$dur" --argjson rc "$rc" \
  --argjson interrupted "$interrupted" --arg log "$log" --arg sumfile "$sumfile" \
  --arg provbin "$provider_bin" --arg provsha "$prov_sha" \
  --argjson sleep "$sleepjson" --arg awake "${HARNESS_AWAKE_MODE:-unavailable}" --arg awakepid "${HARNESS_AWAKE_PID:-}" \
  --argjson driftfail "$([ "${DRIFT_FAIL:-0}" = "1" ] && echo true || echo false)" '
  $p
  | .provider |= (if $mode == "release" then $relinfo
                  elif (.path // "") == "" and $mode == "dev" then {path: $provbin, sha256: $provsha}
                  elif .sha256 == null and $provsha != "" then . + {sha256: $provsha} else . end)
  | . + {
      schema: "kf-harness-summary/v1",
      lab: $lab[0],
      demo: $demo, mode: $mode, suffix: $suffix, worktree: $worktree,
      head: $head, dirty: $dirty,
      started_utc: $started, duration_s: $dur,
      exit_code: $rc, interrupted: ($interrupted != 0),
      drift_fail_enabled: $driftfail,
      keep_awake: {mode: $awake, caffeinate_pid: (if $awakepid == "" then null else ($awakepid | tonumber) end)},
      system_sleep: $sleep,
      log: $log, summary: $sumfile,
      status: (
        if $interrupted != 0 then "INTERRUPTED"
        elif $rc != 0 and .auth_preflight != null then "AUTH_PREFLIGHT_FAIL"
        elif $rc != 0 then "FAIL"
        elif .skipped != null then "SKIP"
        elif (.drift | length) > 0 then "DRIFT"
        else "PASS" end)
    }
  | .failed_step = (.failed.step // null)
' > "$sumfile"

status=$(jq -r .status "$sumfile")

# Status. The parser's (the statuses above: INTERRUPTED / AUTH_PREFLIGHT_FAIL / FAIL / SKIP / DRIFT / PASS)
# is the default. classify-log.sh, which `make harness-classify-selftest` also runs (sourced: reads mode,
# logfile, exit_code; sets status, detail), adds what the parser cannot know and overrides it only here:
#   INVALID           PROVIDER_MODE=dev but terraform installed the registry provider: the run did not test
#                     this checkout, whatever the exit code or the parser found
#   FAIL              a drift-check.sh STRICT check reported N > 0 attrs yet the lifecycle exited 0: a strict
#                     drift failure is never a PASS (the strict check normally fails the lifecycle itself)
# and supplies the detail column (known-drift counts) and, for a run the parser found clean,
# `PASS (drift: N attrs)` when a report-mode drift-check.sh check listed N unlisted attributes.
# The parser's DRIFT (a plan step with changes the demo's drift-allowlist.txt does not cover) applies to a log
# with no drift-check.sh verdict line. Where drift-check.sh printed verdict lines they decide (plan text also
# lists the write-only attributes drift-check.sh ignores), unless HARNESS_DRIFT_SCRAPE=plan-text.
parser_status=$status
logfile=$log
exit_code=$rc
release_version=$provider_version
# shellcheck disable=SC1091
. "$HERE/classify-log.sh"
classified_status=$status
classified_detail=$detail
has_verdicts=false
grep -q '^DRIFT: [0-9][0-9]* attrs' "$log" && has_verdicts=true
status=$parser_status
detail=$classified_detail
case $parser_status in
    INTERRUPTED|AUTH_PREFLIGHT_FAIL)
        detail=$parser_status ;;
    *)
        if [ "$classified_status" = "INVALID" ]; then
            status=INVALID
        elif [ "$classified_status" = "FAIL" ] && [ "$rc" -eq 0 ]; then
            status=FAIL
        elif [ "$parser_status" = "DRIFT" ] && ! { [ "${HARNESS_DRIFT_SCRAPE:-verdict}" = "verdict" ] && $has_verdicts; }; then
            status=DRIFT
            detail="$(jq -r '.drift | length' "$sumfile") drifting plan step(s)${classified_detail:+; $classified_detail}"
        elif [ "$parser_status" = "DRIFT" ] || { [ "$parser_status" = "PASS" ] && [ "${classified_status#PASS (drift}" != "$classified_status" ]; }; then
            status=$classified_status
        fi ;;
esac
tmpsum=$(mktemp "$sumfile.XXXXXX")
jq --arg s "$status" --arg d "$detail" '. + {parser_status: .status, status: $s, status_detail: $d}' "$sumfile" > "$tmpsum" && mv "$tmpsum" "$sumfile"
rm -f "$tmpsum"

# One compact line per run for trend/triage tooling (gitignored).
jq -c '{schema, demo, status, exit_code, started_utc, duration_s, mode, suffix, head, dirty,
        lab: .lab.label, lab_command_host: .lab.command_host, lab_command_version: .lab.command_version,
        lab_kube_server: .lab.kube_server, lab_kube_context: .lab.kube_context,
        keep_awake: .keep_awake.mode, system_sleep: .system_sleep.result, system_sleep_events: .system_sleep.events,
        provider_sha256: .provider.sha256, provider_version: .provider.version, provider_zip_sha256: .provider.zip_sha256, failed_step, failed_phase: .failed.phase,
        errors: [.errors[] | select(.cleanup | not) | .summary], plans,
        drift: (.drift | length), drift_allowed: (.drift_allowed | length),
        cleanup, log, summary}' "$sumfile" >> "$results_jsonl"

# status / detail were settled above (classify-log.sh, or the parser's for INTERRUPTED / AUTH_PREFLIGHT_FAIL / DRIFT).
if [ -n "${HARNESS_RESULTS_TXT:-}" ]; then echo "$demo,$status,$detail" >> "$HARNESS_RESULTS_TXT"; fi

if [ "$verbose" = "1" ]; then
  echo ">>> $demo: $status${detail:+ ($detail)}"
  echo "    log: $log"
  echo "    summary: $sumfile"
else
  "$HERE/format-summary.sh" "$sumfile" | "$HERE/redact.pl"
fi

if [ "$status" = "DRIFT" ] && [ "${DRIFT_FAIL:-0}" = "1" ]; then exit 3; fi
# INVALID and a strict drift failure fail the run like FAIL does, even though the lifecycle itself exited 0.
if [ "$status" = "INVALID" ] && [ "$rc" -eq 0 ]; then exit 4; fi
if [ "$status" = "FAIL" ] && [ "$rc" -eq 0 ]; then exit 5; fi
exit "$rc"
