#!/bin/bash
# harness/test.sh: OFFLINE tests for the terraform demo harness helpers.
# No lab, no network, no terraform, no credentials. Run: make -C terraform harness-test
#
# Covers: log parser (green / red / drift / secrets fixtures), allowlist rules,
# secret redaction (stdout, summary JSON, redact.pl filter), run.sh end to end
# against a fake `make` (exit-code propagation, DRIFT_FAIL, interrupt handling,
# stdout size), classification (INVALID / drift-check verdicts), cross-worktree
# lock, dev .terraformrc generation, cleanup.sh logic, and a few makefile
# invariants (umask, per-worktree provider dir, module-mode build, fail-closed dev mode).
#
# Lab targeting (no lab, no network, no credentials): lab-preflight.sh (no default lab, required keys,
# same-lab check with an injected resolver and kubectl, plus the real kubectl against fixture
# kubeconfigs), lab-resolve.sh (CA / template / agent found by name against an injected API),
# run.sh and `make harness` refusing to start on a missing or mixed lab, the lab recorded in the
# summary, lab-env-refresh using the env file's spec, and invariants that no makefile / .tf / script
# bakes in a lab kubeconfig, host, agent or object ID.
#
# State belongs to a lab: state-lab-guard.sh (match, mismatch, legacy state without a marker, empty state, the
# HARNESS_ALLOW_LAB_MISMATCH override, scan is read-only, claim, release, dry runs), then the same through make in a
# scratch copy of terraform/ with a FAKE terraform on PATH: every lab-* step refuses another lab's state before terraform
# runs, lab-destroy drops the marker, <demo>-cleanup never destroys it, `make harness` and run.sh stop up front.
#
# Run hygiene (same seams, still no lab): the HealthCheck stop ("lab unreachable" / "not healthy"), the Command version
# handed from run.sh to the lifecycle, keep-awake.sh / lib/awake.sh (caffeinate -i -s -m -w <pid>, opt-out, inherited,
# dry run), sleep-check.sh over a pmset log fixture and its record in summary.json, harness/isolation.txt with
# plan-batches.sh / `make harness-batches` and the refusal in with-lock.sh, lab-resolve.sh role, and
# enrollment_pattern_demo's owner role (lab-update against a fake make).
#
# Release mode (test-release.sh, sourced at the end): PROVIDER_MODE=release against a fake release (curl, gh, gpg,
# terraform): fetch / verify / the post-init assertions / the override file / the harness summary and INVALID
# classification / deps-check, plus a REAL-gpg signature check when a gpg-agent can start. And the published-deps
# selftest (scripts/published-deps-selftest.sh: verify-published-deps.sh and testint-rc.sh against throwaway modules).
#
# Fixtures (fixtures/): green.log and red.log are real recorded demo runs
# (sanitized: paths/hosts rewritten, polling lines dropped); drift.log and
# secrets.log are SYNTHETIC (hand-edited / hand-written, marked on line 1), and so
# are kubeconfig-kind.yaml / kubeconfig-remote.yaml (no credentials, nothing reachable).
HERE=$(cd "$(dirname "$0")" && pwd)
TFDIR=$(dirname "$HERE")
FIX=$HERE/fixtures
T=$(mktemp -d "${TMPDIR:-/tmp}/kf-harness-test.XXXXXX")
trap 'rm -rf "$T"' EXIT
pass=0
fail=0
skip=0

ok()   { pass=$((pass + 1)); echo "ok   - $1"; }
bad()  { fail=$((fail + 1)); echo "FAIL - $1"; [ -n "${2:-}" ] && echo "       $2"; }
skp()  { skip=$((skip + 1)); echo "skip - $1"; }
check() { local d=$1; shift; if "$@" >/dev/null 2>&1; then ok "$d"; else bad "$d"; fi; }
jqok() { local d=$1 f=$2 e=$3; if jq -e "$e" "$f" >/dev/null 2>&1; then ok "$d"; else bad "$d" "jq -e '$e' on $f"; fi; }
nogrep() { local d=$1 pat=$2 f=$3; if grep -q -- "$pat" "$f"; then bad "$d" "found '$pat' in $f"; else ok "$d"; fi; }

# ---- fake make for run.sh / cleanup.sh -------------------------------------
cat > "$T/fakemake" <<'EOF'
#!/bin/bash
# FAKE_FIXTURE/FAKE_RC/FAKE_SLEEP drive run.sh tests; STATEFILE/FAKE_* drive cleanup.sh tests.
case " $* " in
  *" state-count "*) cat "$STATEFILE"; exit 0 ;;
  *" -n "*" lab-destroy "*) exit "${FAKE_NO_LABDESTROY:-0}" ;;
  *" lab-destroy "*|*" destroy "*)
    echo "unset X; TF_CLI_CONFIG_FILE=x terraform destroy -auto-approve"
    echo "Destroy complete! Resources: 3 destroyed."
    [ "${FAKE_DESTROY_RC:-0}" = "0" ] && echo 0 > "$STATEFILE"
    exit "${FAKE_DESTROY_RC:-0}" ;;
esac
if [ -n "${FAKE_SLEEP:-}" ]; then echo "starting"; sleep "$FAKE_SLEEP"; fi
[ -n "${FAKE_FIXTURE:-}" ] && cat "$FAKE_FIXTURE"
exit "${FAKE_RC:-0}"
EOF
chmod +x "$T/fakemake"

# ---- lab identity seams (lab-preflight.sh / lab-resolve.sh) ------------------------------------------
# A fake kubectl answering the two read-only queries lab-preflight.sh makes, from FAKEKUBE_CONTEXTS /
# FAKEKUBE_SERVER (a kind lab by default); a fake resolver (name -> address table); a fake Command API.
# They replace a provider, never a check. The real kubectl is exercised against the fixture kubeconfigs in
# the "lab-preflight.sh (real kubectl)" section.
cat > "$T/fakekubectl" <<'EOF'
#!/bin/bash
case " $* " in
  *" get-contexts "*) printf '%s\n' ${FAKEKUBE_CONTEXTS:-kind-kfc-lab} ;;
  *" view "*) printf '%s' "${FAKEKUBE_SERVER:-https://127.0.0.1:6443}" ;;
  *) exit 1 ;;
esac
EOF
chmod +x "$T/fakekubectl"
mkresolver() { # mkresolver <file> <host=ip>...   (a host with no entry resolves to nothing)
  local f=$1; shift
  { echo '#!/bin/bash'; echo 'case $1 in'; local kv; for kv in "$@"; do echo "  ${kv%%=*}) printf '%s\\n' ${kv#*=} ;;"; done; echo '  *) ;;'; echo 'esac'; } > "$f"
  chmod +x "$f"
}
mkresolver "$T/fakeresolver" command.remote.test=10.0.0.25 lab-api.example.test=10.0.0.25 other.test=10.0.0.99 multi.test="10.0.0.1 10.0.0.25" mapped.test=::ffff:10.0.0.25
cat > "$T/fakefetch" <<'EOF'
#!/bin/bash
[ -n "${FAKEFETCH_LOG:-}" ] && echo "$1" >> "$FAKEFETCH_LOG"
case $1 in
  /CertificateAuthority) echo '[{"Id":1,"LogicalName":"Other CA","HostName":"https://gw-a.example.test/x","CAType":0},{"Id":2,"LogicalName":"OpenBao PKI","HostName":"https://gw.example.test/AnyGatewayREST/ejbca","CAType":1}]' ;;
  /Templates) echo '[{"Id":3,"CommonName":"WebServer","TemplateName":"WebServer"},{"Id":6,"CommonName":"AnyCA_lab-role","TemplateName":"AnyCA_lab-role"},{"Id":7,"CommonName":"dup","TemplateName":"Dup"},{"Id":8,"CommonName":"Dup","TemplateName":"dup2"}]' ;;
  /Agents) echo "${FAKEFETCH_AGENTS:-[]}" ;;
  /Security/Roles*) echo "${FAKEFETCH_ROLES:-$FAKEFETCH_ROLES_DEFAULT}" ;;
  *) exit 7 ;;
esac
EOF
chmod +x "$T/fakefetch"
# roles as /Security/Roles returns them: the flags v1 carries (Enabled, Valid, Private, Immutable), a disabled and an invalid role, and a v2-style role without the flags
export FAKEFETCH_ROLES_DEFAULT='[{"Id":1,"Name":"Administrator","Enabled":true,"Valid":true,"Private":false,"Immutable":true},{"Id":2,"Name":"InstanceAdmin","Enabled":true,"Valid":true,"Private":false,"Immutable":false},{"Id":9,"Name":"Retired","Enabled":false,"Valid":true},{"Id":10,"Name":"Broken","Enabled":true,"Valid":false},{"Id":11,"Name":"V2Style"}]'
# the lab-facing HTTP seams: the HealthCheck GET (code in FAKEHEALTH_CODE, default 401 = answering, no credentials), the version lookup,
# caffeinate (logs its arguments, then stays until the pid it was told to wait for is gone, like -w) and pmset (-g log)
cat > "$T/fakehealth" <<'EOF'
#!/bin/bash
[ -n "${FAKEHEALTH_LOG:-}" ] && echo "$1" >> "$FAKEHEALTH_LOG"
echo "${FAKEHEALTH_CODE:-401}"
EOF
cat > "$T/fakever" <<'EOF'
#!/bin/bash
[ -n "${FAKEVER_NONE:-}" ] || echo "${FAKEVER:-26.9.9-fetched}"
EOF
cat > "$T/fakecaff" <<'EOF'
#!/bin/bash
[ -n "${FAKECAFF_LOG:-}" ] && echo "$*" >> "$FAKECAFF_LOG"
pid=""; while [ $# -gt 0 ]; do [ "$1" = -w ] && pid=$2; shift; done
while [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; do sleep 0.2; done
EOF
cat > "$T/fakepmset" <<'EOF'
#!/bin/bash
[ "$1 $2" = "-g log" ] || exit 1
if [ -n "${FAKEPMSET_FILE:-}" ]; then cat "$FAKEPMSET_FILE"; exit 0; fi
echo "2020-01-01 00:00:00 +0000 Sleep   	Entering Sleep state due to 'Idle Sleep'"
# FAKEPMSET_NOW_SLEEPS=N: N sleeps stamped one second ago (inside the window of a run that lasted a second)
n=${FAKEPMSET_NOW_SLEEPS:-0}; now=$(date -v-1S '+%Y-%m-%d %H:%M:%S' 2>/dev/null || date -d '1 second ago' '+%Y-%m-%d %H:%M:%S')
while [ "$n" -gt 0 ]; do echo "$now +0000 Sleep   	Entering Sleep state due to 'Idle Sleep'"; n=$((n - 1)); done
EOF
chmod +x "$T/fakehealth" "$T/fakever" "$T/fakecaff" "$T/fakepmset"
export LABPF_HEALTHCHECK="$T/fakehealth" HARNESS_CAFFEINATE="$T/fakecaff" HARNESS_PMSET="$T/fakepmset"
AGENTS_ONE='[{"AgentId":"a-1","ClientMachine":"uo-primary","Status":2,"Capabilities":["CertStores.K8SJKS.Inventory"]},{"AgentId":"a-3","ClientMachine":"win","Status":2,"Capabilities":["CertStores.JKS.Inventory"]},{"AgentId":"a-4","ClientMachine":"pending","Status":1,"Capabilities":["CertStores.K8SJKS.Inventory"]}]'
AGENTS_TWO='[{"AgentId":"a-1","ClientMachine":"uo-primary","Status":2,"Capabilities":["CertStores.K8SJKS.Inventory"]},{"AgentId":"a-2","ClientMachine":"uo-secondary","Status":2,"Capabilities":["CertStores.K8SSecret.Inventory"]}]'
# a lab env file: mkenv <file> <host> <kubeconfig fixture> <context> [extra line]
mkenv() {
  printf 'KEYFACTOR_AUTH_CLIENT_SECRET=FAKE-LITERAL-9f8e7d6c-XYZ\nKEYFACTOR_HOSTNAME=%s\nKFCLAB_KUBECONFIG=%s\nKFCLAB_KUBE_CONTEXT=%s\nKFCLAB_SPEC=%s\n%s\n' "$2" "$FIX/$3" "$4" "$FIX/$3" "${5:-}" > "$1"
  chmod 600 "$1"
}
export LABPF_KUBECTL="$T/fakekubectl" LABPF_COMMAND_VERSION=26.0.0-test

echo "== parse-log.pl"
"$HERE/parse-log.pl" "$FIX/green.log" > "$T/green.json"
jqok "green: 3 plans all clean, no failure, no drift" "$T/green.json" \
  '.plans == {total:3, clean:3, with_changes:0} and .failed == null and (.drift|length) == 0'
jqok "green: 11 steps, destroy last and destroyed" "$T/green.json" \
  '(.steps|length) == 11 and .steps[-1].cmd == "destroy" and .steps[-1].result == "destroyed"'
jqok "green: phases recovered from echoed make lines" "$T/green.json" \
  '[.steps[]|.phase] | index("drift-check") != null and index("reconcile") != null and index("import-all") != null'
jqok "green: dev-override warning counted, not an error" "$T/green.json" \
  '(.errors|length) == 0 and (.warnings["Provider development overrides are in effect"] // 0) > 0'

"$HERE/parse-log.pl" "$FIX/red.log" > "$T/red.json"
jqok "red: failing step/phase/chain identified" "$T/red.json" \
  '.failed.step == "apply" and .failed.phase == "apply" and ([.failed.chain[].target] == ["apply","lab-apply","k8s_orchestrator_demo-lifecycle"])'
jqok "red: error block resource, location, line range" "$T/red.json" \
  '.errors[0].resource == "keyfactor_certificate.demo" and .errors[0].at == "deployments.tf:9" and .errors[0].log_end > .errors[0].log_line'
jqok "red: error summary captured" "$T/red.json" \
  '.errors[0].summary | startswith("Unable to create Keyfactor Command certificate")'

"$HERE/parse-log.pl" "$FIX/drift.log" > "$T/drift.json"
jqok "drift: plan step with changes -> unexpected drift, attrs parsed" "$T/drift.json" \
  '(.drift|length) == 1 and .drift[0].phase == "drift-check" and ([.drift[0].changes[].address] | length) == 2 and (.drift[0].changes[0].attrs | index("enrollment_password") != null)'

cat > "$T/allow.ok" <<'EOF'
# phase       address                                   attrs                          reason
drift-check   keyfactor_certificate_collection.demo     description,enrollment_password   # test: expected write-only + described drift
drift-check   keyfactor_certificate_collection.other    query                          # test
EOF
"$HERE/parse-log.pl" --allowlist "$T/allow.ok" "$FIX/drift.log" > "$T/drift-allowed.json"
jqok "allowlist: fully covered plan -> drift_allowed, not drift" "$T/drift-allowed.json" \
  '(.drift|length) == 0 and (.drift_allowed|length) == 1 and .drift_allowed[0].changes[0].reason != null'

cat > "$T/allow.partial" <<'EOF'
drift-check   keyfactor_certificate_collection.demo   description,enrollment_password   # only one of the two changed resources
EOF
"$HERE/parse-log.pl" --allowlist "$T/allow.partial" "$FIX/drift.log" > "$T/drift-partial.json"
jqok "allowlist: partial coverage still reports the uncovered resource" "$T/drift-partial.json" \
  '(.drift|length) == 1 and ([.drift[0].changes[] | select(.allowlisted == null)] | length) == 1'

cat > "$T/allow.wrongattr" <<'EOF'
drift-check   keyfactor_certificate_collection.*   enrollment_password   # description is NOT covered
EOF
"$HERE/parse-log.pl" --allowlist "$T/allow.wrongattr" "$FIX/drift.log" > "$T/drift-wrongattr.json"
jqok "allowlist: every changed attr must be listed (extra attr -> still drift)" "$T/drift-wrongattr.json" \
  '(.drift|length) == 1'

cat > "$T/allow.bad" <<'EOF'
* * *   # blanket
drift-check keyfactor_certificate_collection.demo description
EOF
"$HERE/parse-log.pl" --allowlist "$T/allow.bad" "$FIX/drift.log" > "$T/drift-bad.json"
jqok "allowlist: blanket rule and rule without reason are rejected, drift stays" "$T/drift-bad.json" \
  '(.allowlist.rejected|length) == 2 and .allowlist.rules == 0 and (.drift|length) == 1'

cat > "$T/compact.log" <<'EOF'
unset KEYFACTOR_USERNAME KEYFACTOR_PASSWORD KEYFACTOR_DOMAIN; umask 077; TF_CLI_CONFIG_FILE=x terraform plan
Warnings:

- Provider development overrides are in effect

To see the full warning notes, run Terraform without -compact-warnings.

No changes. Your infrastructure matches the configuration.
EOF
"$HERE/parse-log.pl" "$T/compact.log" > "$T/compact.json"
jqok "compact-warnings bullet list counted; plan line with umask prefix parsed as a clean plan" "$T/compact.json" \
  '.warnings["Provider development overrides are in effect"] == 1 and .plans.clean == 1'

echo "== redaction"
"$HERE/parse-log.pl" "$FIX/secrets.log" > "$T/secrets.json"
printf 'FAKE-LITERAL-9f8e7d6c-XYZ\n' > "$T/values"
HARNESS_REDACT_VALUES_FILE=$T/values "$HERE/parse-log.pl" "$FIX/secrets.log" > "$T/secrets-vals.json"
FAKES='FAKE-SECRET-aaaa1111bbbb FAKE-BEARER-cccc2222dddd3333 eyJFAKEHEADER1 hvs.FAKEVAULTTOKEN0000 FAKE-PASS-eeee4444 FAKE-ENVSECRET-ffff5555 FAKE-OLD-1111aaaa FAKE-NEW-2222bbbb MIIFAKEFAKE'
for s in $FAKES; do nogrep "parser JSON does not contain $s" "$s" "$T/secrets.json"; done
nogrep "parser JSON (values file) does not contain the key-less literal" "FAKE-LITERAL" "$T/secrets-vals.json"
if grep -q "FAKE-LITERAL" "$T/secrets.json"; then ok "key-less literal is only caught via the values file (documented limit)"; else bad "expected the key-less literal to survive without a values file"; fi
HARNESS_REDACT_VALUES_FILE=$T/values "$HERE/redact.pl" < "$FIX/secrets.log" > "$T/secrets.redacted"
for s in $FAKES FAKE-LITERAL FAKE-EXPORTED-TOKEN-0000; do nogrep "redact.pl removes $s" "$s" "$T/secrets.redacted"; done
check "redact.pl keeps token_url" grep -q 'token_url=https://auth.example/token' "$T/secrets.redacted"
check "redact.pl keeps '(sensitive value)'" grep -q 'enrollment_password = (sensitive value)' "$T/secrets.redacted"
check "redact.pl collapses the PEM block" grep -q 'REDACTED PRIVATE KEY BLOCK' "$T/secrets.redacted"
check "redact.pl leaves ordinary lines alone" grep -q 'make\[3\]: \*\*\* \[apply\] Error 1' "$T/secrets.redacted"

echo "== lab-preflight.sh (fake kubectl + fake resolver; no default lab, same-lab check, fail closed)"
PF=$HERE/lab-preflight.sh
pf() { # pf <env file or ""> [args...] -> output in $T/pf.out, exit code in $pfrc
  local ef=$1; shift
  env -u KEYFACTOR_ENV_FILE KEYFACTOR_ENV_FILE="$ef" "$PF" "$@" > "$T/pf.out" 2>&1; pfrc=$?
}
pfx() { local want=$1 d=$2 pat=$3; if [ "$pfrc" -eq "$want" ] && grep -q -- "$pat" "$T/pf.out"; then ok "$d"; else bad "$d" "exit $pfrc (want $want); wanted /$pat/ in: $(head -c 300 "$T/pf.out")"; fi; }
env -u KEYFACTOR_ENV_FILE "$PF" > "$T/pf.out" 2>&1; pfrc=$?
pfx 2 "preflight: no KEYFACTOR_ENV_FILE and no --env-file refuses to run (there is no default lab)" 'no lab selected'
check "preflight: ... and says there is deliberately no default" grep -q 'deliberately no default' "$T/pf.out"
pf ""; pfx 2 "preflight: an EMPTY KEYFACTOR_ENV_FILE refuses too" 'no lab selected'
pf "$T/nonexistent.env"; pfx 2 "preflight: a missing env file is refused" 'does not exist or is not readable'
mkenv "$T/env.kind" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.kind" --json "$T/id.kind.json"; pfx 0 "preflight: kind lab (nip.io name and 127.0.0.1 API server) passes" 'command=command.127.0.0.1.nip.io (127.0.0.1)'
jqok "preflight: identity JSON names the lab, both hosts, the context, and no secret" "$T/id.kind.json" \
  '.schema == "kf-lab-identity/v1" and .label == "kind-kfc-lab" and .command_host == "command.127.0.0.1.nip.io" and .kube_server == "https://127.0.0.1:6443" and .kube_context == "kind-kfc-lab" and .same_host == true and .common_ip == "127.0.0.1" and .command_version == "26.0.0-test"'
nogrep "preflight: identity JSON holds no secret" "FAKE-LITERAL" "$T/id.kind.json"
[ "$(stat -f %Lp "$T/id.kind.json" 2>/dev/null || stat -c %a "$T/id.kind.json")" = "600" ] && ok "preflight: identity JSON is mode 600" || bad "preflight: identity JSON mode"
mkenv "$T/env.named" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab 'KFCLAB_LAB_NAME=my-kind'
pf "$T/env.named" --json "$T/id.named.json"; jqok "preflight: KFCLAB_LAB_NAME overrides the label" "$T/id.named.json" '.label == "my-kind"'
pf "$T/env.kind" --quiet; { [ "$pfrc" -eq 0 ] && [ ! -s "$T/pf.out" ]; } && ok "preflight: --quiet prints nothing on success" || bad "preflight: --quiet printed: $(cat "$T/pf.out")"
# the incident: Command on this machine (kind), kube context of the remote lab
mkenv "$T/env.mixed" command.127.0.0.1.nip.io kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 pf "$T/env.mixed"
pfx 3 "preflight: Command on 127.0.0.1 + kube on 10.0.0.25 stops the run (exit 3)" 'DIFFERENT LABS'
check "preflight: ... naming both addresses" bash -c "grep -q '127.0.0.1' '$T/pf.out' && grep -q '10.0.0.25' '$T/pf.out'"
mkenv "$T/env.mixed2" command.10.0.0.25.nip.io kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.mixed2"; pfx 3 "preflight: the other way round (Command on 10.0.0.25, kube on 127.0.0.1) stops too" 'DIFFERENT LABS'
# remote lab, Command and kube given as host names resolved through the injected resolver
mkenv "$T/env.remote" command.remote.test kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.remote" --json "$T/id.remote.json"
pfx 0 "preflight: remote lab (Command name -> 10.0.0.25, kube 10.0.0.25) passes" 'same host 10.0.0.25'
mkenv "$T/env.remote2" command.remote.test kubeconfig-remote.yaml named
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://lab-api.example.test:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.remote2"
pfx 0 "preflight: both sides given as names that resolve to the same address pass" 'same host 10.0.0.25'
mkenv "$T/env.other" other.test kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.other"
pfx 3 "preflight: names resolving to different addresses are different labs" 'DIFFERENT LABS'
mkenv "$T/env.multi" multi.test kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.multi"
pfx 0 "preflight: a Command name with several addresses passes when one is the kube address" 'same host 10.0.0.25'
mkenv "$T/env.mapped" mapped.test kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.mapped"
pfx 0 "preflight: an IPv4-mapped IPv6 address equals its IPv4 address" 'same host 10.0.0.25'
mkenv "$T/env.nx" nxdomain.test kubeconfig-remote.yaml default
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.nx"
pfx 4 "preflight: a Command host that does not resolve fails closed (exit 4)" 'does not resolve'
FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://nxdomain.test:6443 LABPF_RESOLVER="$T/fakeresolver" pf "$T/env.remote"
pfx 4 "preflight: a kube API server that does not resolve fails closed (exit 4)" 'does not resolve'
FAKEKUBE_CONTEXTS="other-ctx" pf "$T/env.kind"; pfx 2 "preflight: a kube context that is not in the kubeconfig is refused (and the contexts there are listed)" 'is not in .*Contexts there: other-ctx'
LABPF_KUBECTL="$T/no-such-kubectl" pf "$T/env.kind"; pfx 4 "preflight: no kubectl fails closed (exit 4)" 'kubectl is required'
# keys: all four must be IN the file; exported shell values do not count
printf 'KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io\n' > "$T/env.bare"
KFCLAB_KUBECONFIG="$FIX/kubeconfig-kind.yaml" KFCLAB_KUBE_CONTEXT=kind-kfc-lab KFCLAB_SPEC="$FIX/kubeconfig-kind.yaml" pf "$T/env.bare"
pfx 2 "preflight: keys exported in the shell do not satisfy the check" 'does not declare: KFCLAB_KUBECONFIG KFCLAB_KUBE_CONTEXT KFCLAB_SPEC'
printf 'KFCLAB_KUBECONFIG=%s\nKFCLAB_KUBE_CONTEXT=kind-kfc-lab\nKFCLAB_SPEC=%s\n' "$FIX/kubeconfig-kind.yaml" "$FIX/kubeconfig-kind.yaml" > "$T/env.nohost"
pf "$T/env.nohost"; pfx 2 "preflight: KEYFACTOR_HOSTNAME is required too" 'does not declare: KEYFACTOR_HOSTNAME'
printf 'KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io\nKFCLAB_KUBECONFIG="~/.kube/config"\nKFCLAB_KUBE_CONTEXT=kind-kfc-lab\nKFCLAB_SPEC=%s\n' "$FIX/kubeconfig-kind.yaml" > "$T/env.tilde"
pf "$T/env.tilde"; pfx 2 "preflight: a quoted literal ~ path is rejected, not guessed" "literal '~'"
printf 'KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io\nKFCLAB_KUBECONFIG=%s/nope.yaml\nKFCLAB_KUBE_CONTEXT=kind-kfc-lab\nKFCLAB_SPEC=%s\n' "$T" "$FIX/kubeconfig-kind.yaml" > "$T/env.nokc"
pf "$T/env.nokc"; pfx 2 "preflight: a kubeconfig that does not exist is refused" 'KFCLAB_KUBECONFIG=.*does not exist'
printf 'KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io\nKFCLAB_KUBECONFIG=%s\nKFCLAB_KUBE_CONTEXT=kind-kfc-lab\nKFCLAB_SPEC=%s/nope.yaml\n' "$FIX/kubeconfig-kind.yaml" "$T" > "$T/env.nospec"
pf "$T/env.nospec"; pfx 2 "preflight: a spec that does not exist is refused" 'KFCLAB_SPEC=.*does not exist'
# the built-in resolver (no LABPF_RESOLVER): literal addresses, localhost and nip.io / sslip.io names need no DNS
mkenv "$T/env.lit" 127.0.0.1:8443 kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.lit"; pfx 0 "preflight: Command given as host:port with a literal address passes" 'command=127.0.0.1 '
mkenv "$T/env.localhost" localhost kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.localhost"; pfx 0 "preflight: localhost is 127.0.0.1" 'same host 127.0.0.1'
mkenv "$T/env.sslip" command-127-0-0-1.sslip.io kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.sslip"; pfx 0 "preflight: a dashed sslip.io name carries its address" 'same host 127.0.0.1'
mkenv "$T/env.nip10" gw.10.0.0.25.nip.io kubeconfig-kind.yaml kind-kfc-lab
pf "$T/env.nip10"; pfx 3 "preflight: gw.10.0.0.25.nip.io against a loopback API server is two labs" 'DIFFERENT LABS'
# version: only fetched on request, and never needed to pass
KFV=$(env -u LABPF_COMMAND_VERSION -u KEYFACTOR_ENV_FILE KEYFACTOR_ENV_FILE="$T/env.kind" "$PF" --json "$T/id.nov.json" 2>&1); jqok "preflight: without --with-version the version is null (no API call)" "$T/id.nov.json" '.command_version == null'
KFV=$(env -u LABPF_COMMAND_VERSION -u KEYFACTOR_ENV_FILE KEYFACTOR_ENV_FILE="$T/env.kind" "$PF" --with-version --json "$T/id.nover.json" 2>&1); rc=$?
{ [ $rc -eq 0 ] && jq -e '.command_version == null' "$T/id.nover.json" >/dev/null 2>&1; } && ok "preflight: --with-version against an unreachable API is not fatal (version stays null)" || bad "preflight: --with-version failed hard: rc=$rc $KFV"

echo "== lab-preflight.sh --check-health: a lab that does not answer stops the run (the HealthCheck GET is stubbed)"
rm -f "$T/health.log"
FAKEHEALTH_LOG="$T/health.log" pf "$T/env.kind" --check-health; pfx 0 "health: Command answering (401 without credentials) passes and says so" 'health HTTP 401'
check "health: it asked for /Status/HealthCheck under the lab's host and the default API path" grep -qx 'https://command.127.0.0.1.nip.io/KeyfactorAPI/Status/HealthCheck' "$T/health.log"
mkenv "$T/env.apipath" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab 'KEYFACTOR_API_PATH=Keyfactor/API'
rm -f "$T/health.log"; FAKEHEALTH_LOG="$T/health.log" pf "$T/env.apipath" --check-health
check "health: KEYFACTOR_API_PATH from the env file is honoured" grep -qx 'https://command.127.0.0.1.nip.io/Keyfactor/API/Status/HealthCheck' "$T/health.log"
FAKEHEALTH_CODE=200 pf "$T/env.kind" --check-health; pfx 0 "health: HTTP 200 passes" 'health HTTP 200'
FAKEHEALTH_CODE=404 pf "$T/env.kind" --check-health; pfx 0 "health: HTTP 404 (an API without the endpoint) still means Command is answering" 'health HTTP 404'
FAKEHEALTH_CODE=000 pf "$T/env.kind" --check-health; pfx 5 "health: no answer at all is 'lab unreachable' (exit 5)" 'lab unreachable'
check "health: ... and it says nothing was started" grep -q 'Nothing was started' "$T/pf.out"
FAKEHEALTH_CODE=503 pf "$T/env.kind" --check-health; pfx 5 "health: a 503 (command-api NotReady behind the ingress) is 'lab not healthy' (exit 5)" 'lab not healthy'
FAKEHEALTH_CODE=502 pf "$T/env.kind" --check-health; pfx 5 "health: a 502 fails too" 'HTTP 502'
rm -f "$T/health.log"; FAKEHEALTH_CODE=000 FAKEHEALTH_LOG="$T/health.log" pf "$T/env.kind"
{ [ "$pfrc" -eq 0 ] && [ ! -e "$T/health.log" ]; } && ok "health: without --check-health nothing is asked (the lab may be down; the static check still passes)" || bad "health: asked without --check-health, rc=$pfrc"
FAKEHEALTH_CODE=000 FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 pf "$T/env.mixed" --check-health
pfx 3 "health: the same-host check still comes first (a mixed lab is DIFFERENT LABS, not 'unreachable')" 'DIFFERENT LABS'
mkenv "$T/env.closed" 127.0.0.1:1 kubeconfig-kind.yaml kind-kfc-lab
env -u KEYFACTOR_ENV_FILE -u LABPF_HEALTHCHECK KEYFACTOR_ENV_FILE="$T/env.closed" "$PF" --check-health > "$T/pf.out" 2>&1; pfrc=$?
pfx 5 "health: the real curl path against a closed loopback port is 'lab unreachable' too (no network used)" 'lab unreachable.*curl exit'

echo "== lab-preflight.sh: the Command version (the lookup is stubbed)"
env -u LABPF_COMMAND_VERSION -u KEYFACTOR_ENV_FILE KEYFACTOR_ENV_FILE="$T/env.kind" LABPF_VERSION_FETCH="$T/fakever" "$PF" --with-version --json "$T/id.fv.json" > "$T/pf.out" 2>&1
jqok "version: --with-version records the version the lookup returned" "$T/id.fv.json" '.command_version == "26.9.9-fetched"'
check "version: ... and the lab line shows it" grep -q 'version=26.9.9-fetched;' "$T/pf.out"
env -u LABPF_COMMAND_VERSION -u KEYFACTOR_ENV_FILE KEYFACTOR_ENV_FILE="$T/env.kind" LABPF_VERSION_FETCH="$T/fakever" FAKEVER_NONE=1 "$PF" --with-version --json "$T/id.fn.json" > "$T/pf.out" 2>&1; rc=$?
{ [ $rc -eq 0 ] && jq -e '.command_version == null' "$T/id.fn.json" >/dev/null; } && ok "version: a lookup that finds nothing is not fatal (null)" || bad "version: empty lookup rc=$rc"

echo "== lab-preflight.sh (real kubectl against the fixture kubeconfigs)"
if command -v kubectl >/dev/null 2>&1; then
  pfr() { local ef=$1; shift; env -u KEYFACTOR_ENV_FILE -u LABPF_KUBECTL KEYFACTOR_ENV_FILE="$ef" "$PF" "$@" > "$T/pf.out" 2>&1; pfrc=$?; }
  pfr "$T/env.kind"; pfx 0 "real kubectl: the kind fixture (127.0.0.1 API server) passes" 'kube=https://127.0.0.1:6443 context=kind-kfc-lab'
  pfr "$T/env.mixed"; pfx 3 "real kubectl: kind Command + the remote fixture's 10.0.0.25 API server is different labs" 'DIFFERENT LABS'
  mkenv "$T/env.remote.real" 10.0.0.25 kubeconfig-remote.yaml default
  pfr "$T/env.remote.real"; pfx 0 "real kubectl: the remote fixture (Command 10.0.0.25, API server 10.0.0.25) passes" 'same host 10.0.0.25'
  mkenv "$T/env.remote.nocontext" 10.0.0.25 kubeconfig-remote.yaml nonesuch
  pfr "$T/env.remote.nocontext"; pfx 2 "real kubectl: an unknown context is refused and the real contexts are listed" 'Contexts there: default named'
else
  echo "SKIP - kubectl is not installed: the real-kubeconfig parsing cases were not run"
fi

echo "== lab-resolve.sh (fake Command API: a lab object is found by NAME, verified, and never guessed)"
RS=$HERE/../lab-resolve.sh
rs() { env LABRES_FETCH="$T/fakefetch" "$RS" "$@" 2> "$T/rs.err" > "$T/rs.out"; rsrc=$?; }
rsx() { local want=$1 d=$2 pat=$3; if [ "$rsrc" -eq "$want" ] && cat "$T/rs.out" "$T/rs.err" | grep -q -- "$pat"; then ok "$d"; else bad "$d" "exit $rsrc (want $want); wanted /$pat/ in: $(head -c 300 "$T/rs.out" "$T/rs.err")"; fi; }
rs ca "OpenBao PKI" --field Id; rsx 0 "resolve: the CA is found by logical name (Id 2, not a baked-in default)" '^2$'
rs ca "OpenBao PKI" --export CA_ID=Id TF_VAR_host_name=HostName TF_VAR_ca_type=CAType
rsx 0 "resolve: --export prints shell-quoted export lines for the CA's id, host name and type" "export CA_ID=2"
check "resolve: ... including host name and type" bash -c "grep -q 'export TF_VAR_host_name=https://gw.example.test/AnyGatewayREST/ejbca' '$T/rs.out' && grep -q 'export TF_VAR_ca_type=1' '$T/rs.out'"
rs ca "Missing CA" --field Id; rsx 1 "resolve: a CA that does not exist fails and lists the CAs that do" 'no certificate authority.*Available: Other CA, OpenBao PKI'
rs ca "openbao pki" --field Id; rsx 1 "resolve: the CA logical name match is exact (case counts)" 'no certificate authority'
rs template AnyCA_lab-role --field Id; rsx 0 "resolve: the template is found by short name" '^6$'
rs template WebServer --field Id; rsx 0 "resolve: ... or by common name" '^3$'
rs template nonesuch --field Id; rsx 1 "resolve: a template that does not exist fails and lists the templates that do" 'no certificate template.*Available:.*WebServer'
rs template Dup --field Id; rsx 1 "resolve: a name that matches two templates is ambiguous, never picked" '2 objects match'
rs ca "OpenBao PKI" --field Nope; rsx 1 "resolve: asking for a field the object lacks fails" "no field 'Nope'"
FAKEFETCH_AGENTS=$AGENTS_ONE rs agent; rsx 0 "resolve: with one approved K8S-capable agent it is chosen without a name" 'uo-primary'
FAKEFETCH_AGENTS=$AGENTS_ONE rs agent --field AgentId; rsx 0 "resolve: ... and --field gives its GUID" '^a-1$'
FAKEFETCH_AGENTS=$AGENTS_TWO rs agent --field AgentId; rsx 1 "resolve: two candidates and no name is an error that lists both" 'uo-primary, uo-secondary'
FAKEFETCH_AGENTS=$AGENTS_TWO rs agent UO-SECONDARY --field AgentId; rsx 0 "resolve: a name picks the agent (case-insensitive)" '^a-2$'
FAKEFETCH_AGENTS=$AGENTS_ONE rs agent pending --field AgentId; rsx 1 "resolve: an agent that is not approved is refused" 'not approved'
FAKEFETCH_AGENTS=$AGENTS_ONE rs agent win --field AgentId; rsx 1 "resolve: an agent with no K8S capability is refused" 'no K8S capability'
FAKEFETCH_AGENTS=$AGENTS_ONE rs agent ghost --field AgentId; rsx 1 "resolve: an unknown agent name fails and lists the agents" 'no orchestrator agent named.*Available'
FAKEFETCH_AGENTS='[]' rs agent; rsx 1 "resolve: no agent at all fails" 'no approved K8S-capable orchestrator agent'
env LABRES_FETCH="$T/fakefetch" "$RS" bogus x > "$T/rs.out" 2> "$T/rs.err"; rsrc=$?; rsx 2 "resolve: an unknown kind is a usage error" 'unknown kind'
env -u LABRES_FETCH -u KEYFACTOR_HOSTNAME -u KEYFACTOR_AUTH_TOKEN_URL -u KEYFACTOR_AUTH_CLIENT_ID -u KEYFACTOR_AUTH_CLIENT_SECRET "$RS" ca x > "$T/rs.out" 2> "$T/rs.err"; rsrc=$?
rsx 2 "resolve: without lab credentials in the environment it refuses (no ambient lab)" 'no lab credentials'
printf '#!/bin/bash\nexit 22\n' > "$T/failfetch"; chmod +x "$T/failfetch"
env LABRES_FETCH="$T/failfetch" "$RS" ca x > "$T/rs.out" 2> "$T/rs.err"; rsrc=$?; [ $rsrc -ne 0 ] && ok "resolve: a failing API request fails the lookup" || bad "resolve: API failure exited 0"

echo "== lab-resolve.sh role (read-only lookup of a security role by name; the API has no certificate-ownership flag)"
rs role Administrator --field Id; rsx 0 "resolve role: Administrator is found by name (Id 1)" '^1$'
rs role administrator --field Id; rsx 0 "resolve role: the name match ignores case, as Command's own does" '^1$'
rs role InstanceAdmin --field Name; rsx 0 "resolve role: InstanceAdmin resolves too: nothing in a role says it may not own certificates" 'InstanceAdmin'
rs role V2Style --field Id; rsx 0 "resolve role: a response without the Enabled/Valid flags (v2 style) passes" '^11$'
rs role Retired --field Id; rsx 1 "resolve role: a disabled role is refused" 'not enabled'
rs role Broken --field Id; rsx 1 "resolve role: an invalid role is refused" 'not valid'
rs role Nonesuch --field Id; rsx 1 "resolve role: a role that does not exist fails and lists the roles that do" 'no security role named .Nonesuch.*Available: Administrator, InstanceAdmin'
rs role 'Bad"Name' --field Id; rsx 2 "resolve role: a name with a quote cannot be put in the query and is a usage error" 'quote or backslash'
rm -f "$T/ff.log"; FAKEFETCH_LOG="$T/ff.log" rs role Administrator --field Id
check "resolve role: it asks with one GET of /Security/Roles filtered by name (read-only)" grep -qx '/Security/Roles?pq.queryString=name%20-eq%20%22Administrator%22' "$T/ff.log"

echo "== run.sh end to end (fake make)"
export HARNESS_LOG_DIR=$T/logs HARNESS_RESULTS_JSONL=$T/results.jsonl
mkenv "$T/envfile" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab 'KFCLAB_LAB_NAME=testlab'
run() { # run <fixture> <rc> <demo> [extra env...]
  local fx=$1 rc=$2 demo=$3
  shift 3
  env FAKE_FIXTURE="$FIX/$fx" FAKE_RC="$rc" HARNESS_MAKE="$T/fakemake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$@" "$HERE/run.sh" "$demo"
}
run green.log 0 green_demo > "$T/out.green" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "green: run.sh exits 0" || bad "green: run.sh exit $rc"
lines=$(wc -l < "$T/out.green")
[ "$lines" -le 12 ] && ok "green: stdout is $lines lines (<= 12)" || bad "green: stdout $lines lines"
check "green: first line is HARNESS <demo> PASS" grep -q '^HARNESS green_demo PASS ' "$T/out.green"
run red.log 2 red_demo > "$T/out.red" 2>&1; rc=$?
[ $rc -eq 2 ] && ok "red: run.sh returns the lifecycle exit code (2)" || bad "red: exit $rc, want 2"
lines=$(wc -l < "$T/out.red")
[ "$lines" -le 50 ] && ok "red: stdout is $lines lines (<= 50)" || bad "red: stdout $lines lines"
check "red: stdout names the failing step, error and log range" bash -c "grep -q 'failed: step apply' '$T/out.red' && grep -q 'Unable to create Keyfactor Command certificate' '$T/out.red' && grep -q '^next: sed -n' '$T/out.red'"
run drift.log 0 drift_demo > "$T/out.drift" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "drift: DRIFT does not fail the run by default (exit 0)" || bad "drift: exit $rc"
check "drift: stdout says DRIFT and lists the unexpected resources" bash -c "grep -q '^HARNESS drift_demo DRIFT ' '$T/out.drift' && grep -q 'unexpected' '$T/out.drift'"
run drift.log 0 drift_demo DRIFT_FAIL=1 > "$T/out.drift2" 2>&1; rc=$?
[ $rc -eq 3 ] && ok "drift: DRIFT_FAIL=1 exits 3" || bad "drift: DRIFT_FAIL=1 exit $rc, want 3"
run secrets.log 2 secrets_demo > "$T/out.secrets" 2>&1
for s in $FAKES FAKE-LITERAL; do nogrep "run.sh stdout does not contain $s" "$s" "$T/out.secrets"; done
SJ=$(ls "$T"/logs/secrets_demo-*.summary.json | head -1)
for s in $FAKES FAKE-LITERAL; do nogrep "summary JSON does not contain $s" "$s" "$SJ"; done
L=$(ls "$T"/logs/secrets_demo-*.log | head -1)
check "raw log keeps the original text (owner-only file)" grep -q 'FAKE-SECRET-aaaa1111bbbb' "$L"
[ "$(stat -f %Lp "$L" 2>/dev/null || stat -c %a "$L")" = "600" ] && ok "log file mode is 600" || bad "log file mode is not 600"
[ "$(stat -f %Lp "$SJ" 2>/dev/null || stat -c %a "$SJ")" = "600" ] && ok "summary file mode is 600" || bad "summary file mode is not 600"
n=$(wc -l < "$T/results.jsonl")
[ "$n" -eq 5 ] && ok "harness-results.jsonl got one line per run ($n)" || bad "jsonl lines: $n, want 5"
jqok "jsonl lines are valid single-line JSON with status" "$T/results.jsonl" '.status != null and .demo != null'

echo "== run.sh interrupt"
HARNESS_RESULTS_TXT=$T/results.txt FAKE_SLEEP=6 FAKE_FIXTURE="$FIX/green.log" HARNESS_MAKE="$T/fakemake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$HERE/run.sh" intr_demo > "$T/out.intr" 2>&1 &
rpid=$!
sleep 1.5
kill -TERM $rpid
wait $rpid; rc=$?
[ $rc -eq 143 ] && ok "interrupt: exit 143" || bad "interrupt: exit $rc"
check "interrupt: INTERRUPTED result line recorded in results.txt" grep -q '^intr_demo,INTERRUPTED' "$T/results.txt"
check "interrupt: output captured before the kill is in the log" grep -q '^starting' "$(ls "$T"/logs/intr_demo-*.log | head -1)"
jqok "interrupt: summary status INTERRUPTED" "$(ls "$T"/logs/intr_demo-*.summary.json | head -1)" '.status == "INTERRUPTED" and .interrupted == true'

echo "== run.sh: the resolved lab is recorded; a wrong or missing lab stops the run before anything starts"
LJ=$(ls "$T"/logs/green_demo-*.summary.json | head -1)
jqok "lab identity: summary.json records the lab (label, Command host + version, kube server + context)" "$LJ" \
  '.lab.label == "testlab" and .lab.command_host == "command.127.0.0.1.nip.io" and .lab.command_version == "26.0.0-test" and .lab.kube_server == "https://127.0.0.1:6443" and .lab.kube_context == "kind-kfc-lab" and .lab.same_host == true'
check "lab identity: the printed summary shows the lab on its second line" bash -c "sed -n 2p '$T/out.green' | grep -q '^lab: testlab command=command.127.0.0.1.nip.io version=26.0.0-test kube=https://127.0.0.1:6443 context=kind-kfc-lab\$'"
jqok "lab identity: every results line carries the lab" "$T/results.jsonl" '.lab == "testlab" and .lab_command_host == "command.127.0.0.1.nip.io" and .lab_kube_context == "kind-kfc-lab"'
MARK=$T/fakemake.ran
printf '#!/bin/bash\ntouch "%s"\nexit 0\n' "$MARK" > "$T/markmake"; chmod +x "$T/markmake"
nl_before=$(ls "$T/logs" | wc -l | tr -d ' ')
rm -f "$MARK" "$T/results.nolab"
env -u KEYFACTOR_ENV_FILE HARNESS_MAKE="$T/markmake" HARNESS_MODE=dev HARNESS_RESULTS_TXT="$T/results.nolab" "$HERE/run.sh" nolab_demo > "$T/out.nolab" 2>&1; rc=$?
[ $rc -eq 6 ] && ok "no env file: run.sh exits 6 (lab preflight failed)" || bad "no env file: exit $rc, want 6"
check "no env file: it says there is no default lab" grep -q 'no lab selected' "$T/out.nolab"
[ ! -e "$MARK" ] && ok "no env file: make was never started" || bad "no env file: make ran"
[ "$(ls "$T/logs" | wc -l | tr -d ' ')" = "$nl_before" ] && ok "no env file: no log or summary was written" || bad "no env file: files were written to the log dir"
check "no env file: LAB_PREFLIGHT_FAIL is recorded in the results table" grep -q '^nolab_demo,LAB_PREFLIGHT_FAIL,' "$T/results.nolab"
mkenv "$T/envfile.mixed" command.127.0.0.1.nip.io kubeconfig-remote.yaml default
rm -f "$MARK"
env FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 HARNESS_MAKE="$T/markmake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile.mixed" "$HERE/run.sh" mixed_demo > "$T/out.mixed" 2>&1; rc=$?
[ $rc -eq 6 ] && ok "Command and kube on different hosts: run.sh exits 6" || bad "mixed: exit $rc, want 6"
check "Command and kube on different hosts: DIFFERENT LABS is reported" grep -q 'DIFFERENT LABS' "$T/out.mixed"
[ ! -e "$MARK" ] && ok "Command and kube on different hosts: make (and so terraform) was never started" || bad "mixed: make ran"
env FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 HARNESS_MAKE="$T/markmake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="~/$(basename "$T")/envfile.mixed" HOME=$(dirname "$T") "$HERE/run.sh" tilde_demo > "$T/out.tilde" 2>&1; rc=$?
[ $rc -eq 6 ] && grep -q 'DIFFERENT LABS' "$T/out.tilde" && ok "KEYFACTOR_ENV_FILE=~/... is expanded (the file is found, and judged)" || bad "tilde env file: exit $rc"

echo "== make harness: one up-front lab check, nothing runs without it"
rm -f "$MARK" "$T/harness-results.nolab"
out=$(env -u KEYFACTOR_ENV_FILE make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.nolab" HARNESS_MAKE="$T/markmake" 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'no lab selected' && ok "harness without KEYFACTOR_ENV_FILE refuses to run" || bad "harness without env file: rc=$rc"
{ [ ! -e "$MARK" ] && [ ! -e "$T/harness-results.nolab" ]; } && ok "harness without KEYFACTOR_ENV_FILE: no demo started and no results file written" || bad "harness without env file ran something"
out=$(env FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.nolab" HARNESS_MAKE="$T/markmake" KEYFACTOR_ENV_FILE="$T/envfile.mixed" 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'DIFFERENT LABS' && echo "$out" | grep -q 'NOT RUN' && ok "harness on a mixed lab (Command 127.0.0.1, kube 10.0.0.25): NOT RUN, DIFFERENT LABS" || bad "harness mixed lab: rc=$rc"
{ [ ! -e "$MARK" ] && [ ! -e "$T/harness-results.nolab" ]; } && ok "harness on a mixed lab: no demo started and no results file written" || bad "harness on a mixed lab ran something"
out=$(make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.lab" HARNESS_MAKE="$T/fakemake" KEYFACTOR_ENV_FILE="$T/envfile" FAKE_FIXTURE="$FIX/green.log" 2>&1); rc=$?
echo "$out" | grep -q '^LAB testlab: command=command.127.0.0.1.nip.io (127.0.0.1) version=26.0.0-test; kube=https://127.0.0.1:6443 context=kind-kfc-lab' && ok "harness: the resolved lab is printed first" || bad "harness: no lab banner"
echo "$out" | grep -q '^Lab: testlab: command=command.127.0.0.1.nip.io version=26.0.0-test, kube=https://127.0.0.1:6443 context=kind-kfc-lab' && ok "harness: ... and again above the results table" || bad "harness: no lab line above the table"

echo "== lock"
export KF_HARNESS_LOCK_DIR=$T/locks
"$HERE/with-lock.sh" lockdemo sleep 3 &
lpid=$!
sleep 0.7
"$HERE/with-lock.sh" lockdemo true > /dev/null 2> "$T/lock.err"; rc=$?
[ $rc -eq 75 ] && ok "lock: second run of the same demo is refused (75)" || bad "lock: exit $rc, want 75"
check "lock: refusal names the owner worktree" grep -q 'worktree=' "$T/lock.err"
"$HERE/with-lock.sh" otherdemo true && ok "lock: a different demo is not blocked" || bad "lock: other demo blocked"
wait $lpid
"$HERE/with-lock.sh" lockdemo true && ok "lock: released after the first run ends" || bad "lock: not released"
mkdir -p "$T/locks/stale.lock"
printf 'pid=999999\nworktree=/gone\n' > "$T/locks/stale.lock/owner"
"$HERE/with-lock.sh" stale true > /dev/null && ok "lock: stale lock (dead pid) is reclaimed" || bad "lock: stale lock not reclaimed"
unset KF_HARNESS_LOCK_DIR

echo "== run.sh classification (classify-log.sh, shared with make harness-classify-selftest)"
runabs() { # runabs <fixture path> <rc> <demo> [extra env...]
  local fx=$1 rc=$2 demo=$3
  shift 3
  env FAKE_FIXTURE="$fx" FAKE_RC="$rc" HARNESS_MAKE="$T/fakemake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$@" "$HERE/run.sh" "$demo"
}
# INVALID: PROVIDER_MODE=dev, but terraform installed the registry provider (the lifecycle itself exited 0)
{ printf -- '- Installing keyfactor-pub/keyfactor v2.9.2...\n'; cat "$FIX/green.log"; } > "$T/invalid.log"
runabs "$T/invalid.log" 0 invalid_demo > "$T/out.invalid" 2>&1; rc=$?
[ $rc -eq 4 ] && ok "invalid: dev mode + registry provider install exits 4 although the lifecycle exited 0" || bad "invalid: exit $rc, want 4"
check "invalid: stdout says INVALID" grep -q '^HARNESS invalid_demo INVALID ' "$T/out.invalid"
runabs "$T/invalid.log" 0 invalid_reg_demo HARNESS_MODE=registry > "$T/out.invalid.reg" 2>&1; rc=$?
[ $rc -eq 0 ] && check "invalid: the same log in registry mode is a PASS" grep -q '^HARNESS invalid_reg_demo PASS ' "$T/out.invalid.reg" || bad "invalid: registry mode exit $rc, want 0"
# a log with drift-check.sh verdict lines is judged by them (HARNESS_DRIFT_SCRAPE=verdict, the default): the
# plan text lists the write-only attributes drift-check.sh ignores, so it is not re-judged as DRIFT
{ cat "$FIX/drift.log"; printf 'DRIFT: 0 attrs not allowlisted (check=drift-check mode=strict known=0 allowlisted=2 structural=0)\n'; } > "$T/verdict.log"
runabs "$T/verdict.log" 0 verdict_demo DRIFT_FAIL=1 > "$T/out.verdict" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "verdict: by default a clean drift-check.sh verdict wins over plan-text drift (DRIFT_FAIL=1 exits 0)" || bad "verdict: exit $rc, want 0"
check "verdict: ... and the status is PASS" grep -q '^HARNESS verdict_demo PASS ' "$T/out.verdict"
runabs "$T/verdict.log" 0 verdict_demo HARNESS_DRIFT_SCRAPE=verdict DRIFT_FAIL=1 > "$T/out.verdict1" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "verdict: HARNESS_DRIFT_SCRAPE=verdict is the same as the default" || bad "verdict: explicit verdict exit $rc, want 0"
# ... and plan-text is selectable explicitly: the plan text is scraped even where verdict lines exist
runabs "$T/verdict.log" 0 verdict_demo HARNESS_DRIFT_SCRAPE=plan-text > "$T/out.verdict2" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "plan-text: DRIFT does not fail the run by default (exit 0)" || bad "plan-text: exit $rc, want 0"
check "plan-text: status is DRIFT" grep -q '^HARNESS verdict_demo DRIFT ' "$T/out.verdict2"
runabs "$T/verdict.log" 0 verdict_demo HARNESS_DRIFT_SCRAPE=plan-text DRIFT_FAIL=1 > "$T/out.verdict3" 2>&1; rc=$?
[ $rc -eq 3 ] && ok "plan-text: DRIFT_FAIL=1 exits 3" || bad "plan-text: DRIFT_FAIL=1 exit $rc, want 3"
# a log with NO verdict line is judged by its plan text whatever the setting
runabs "$FIX/drift.log" 0 noverdict_demo DRIFT_FAIL=1 > "$T/out.noverdict" 2>&1; rc=$?
[ $rc -eq 3 ] && ok "no verdict line: the plan-text scrape applies (DRIFT_FAIL=1 exits 3)" || bad "no verdict line: exit $rc, want 3"
check "no verdict line: status is DRIFT" grep -q '^HARNESS noverdict_demo DRIFT ' "$T/out.noverdict"
# report-mode drift in the verdicts is carried into the status of a log whose plan text also shows changes
{ cat "$FIX/drift.log"; printf 'DRIFT: 3 attrs not allowlisted (check=post-import mode=report known=2 allowlisted=1 structural=0)\n'; } > "$T/verdict.rep.log"
runabs "$T/verdict.rep.log" 0 verdict_rep_demo > "$T/out.verdict.rep" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "verdict: report-mode drift does not fail the run" || bad "verdict: report-mode exit $rc, want 0"
check "verdict: report-mode drift is PASS (drift: 3 attrs)" grep -q '^HARNESS verdict_rep_demo PASS (drift: 3 attrs) ' "$T/out.verdict.rep"
# a strict drift-check.sh failure is never a PASS, even if the lifecycle exited 0
{ cat "$FIX/green.log"; printf 'DRIFT: 4 attrs not allowlisted (check=drift-check mode=strict known=1 allowlisted=0 structural=0)\n'; } > "$T/strictfail.log"
runabs "$T/strictfail.log" 0 strict_demo > "$T/out.strict" 2>&1; rc=$?
[ $rc -eq 5 ] && ok "strict: a strict drift verdict with N > 0 exits 5 although the lifecycle exited 0" || bad "strict: exit $rc, want 5"
check "strict: status is FAIL, never PASS" grep -q '^HARNESS strict_demo FAIL ' "$T/out.strict"
check "strict: the summary says why" grep -q '^status: strict drift-check reported 4 attrs' "$T/out.strict"
runabs "$T/strictfail.log" 0 strict_demo HARNESS_DRIFT_SCRAPE=plan-text > "$T/out.strict2" 2>&1; rc=$?
[ $rc -eq 5 ] && check "strict: HARNESS_DRIFT_SCRAPE=plan-text does not hide it" grep -q '^HARNESS strict_demo FAIL ' "$T/out.strict2" || bad "strict (plan-text mode): exit $rc, want 5"
{ cat "$FIX/drift.log"; printf 'DRIFT: 4 attrs not allowlisted (check=drift-check mode=strict known=1 allowlisted=0 structural=0)\n'; } > "$T/strictfail.drift.log"
runabs "$T/strictfail.drift.log" 0 strict_drift_demo > "$T/out.strict4" 2>&1; rc=$?
[ $rc -eq 5 ] && check "strict: a strict failure next to plan-text drift is FAIL, not DRIFT" grep -q '^HARNESS strict_drift_demo FAIL ' "$T/out.strict4" || bad "strict + plan-text drift: exit $rc, want 5"
# report-mode drift reported by drift-check.sh on a run the parser found clean is carried into the status
{ cat "$FIX/green.log"; printf 'DRIFT: 3 attrs not allowlisted (check=post-import mode=report known=2 allowlisted=1 structural=0)\n'; } > "$T/reportdrift.log"
runabs "$T/reportdrift.log" 0 rdrift_demo > "$T/out.rdrift" 2>&1; rc=$?
[ $rc -eq 0 ] && ok "report-mode drift does not fail the run" || bad "report-mode drift: exit $rc, want 0"
check "report-mode drift: status is PASS (drift: 3 attrs)" grep -q '^HARNESS rdrift_demo PASS (drift: 3 attrs) ' "$T/out.rdrift"
# a failing lifecycle with a strict drift verdict stays FAIL with the lifecycle's own exit code
runabs "$T/strictfail.log" 2 strict2_demo > "$T/out.strict3" 2>&1; rc=$?
[ $rc -eq 2 ] && ok "strict: a failing lifecycle keeps its exit code" || bad "strict (rc 2): exit $rc, want 2"

echo "== gen-terraformrc.sh"
"$HERE/gen-terraformrc.sh" "$T/bin" "$T/rc.dev"
check "terraformrc: dev_overrides points at the given dir" grep -q "\"keyfactor-pub/keyfactor\" = \"$T/bin\"" "$T/rc.dev"
check "terraformrc: provider dir created" test -d "$T/bin"
m1=$(stat -f %m "$T/rc.dev" 2>/dev/null || stat -c %Y "$T/rc.dev")
sleep 1.1
"$HERE/gen-terraformrc.sh" "$T/bin" "$T/rc.dev"
m2=$(stat -f %m "$T/rc.dev" 2>/dev/null || stat -c %Y "$T/rc.dev")
[ "$m1" = "$m2" ] && ok "terraformrc: idempotent (not rewritten when unchanged)" || bad "terraformrc: rewritten"
[ "$(stat -f %Lp "$T/rc.dev" 2>/dev/null || stat -c %a "$T/rc.dev")" = "600" ] && ok "terraformrc: mode 600" || bad "terraformrc: mode"

echo "== cleanup.sh"
echo 3 > "$T/state"
out=$(STATEFILE=$T/state "$HERE/cleanup.sh" d1 "$T/fakemake" dev); rc=$?
[ $rc -eq 0 ] && echo "$out" | grep -q 'ran=1 destroy_exit=0 state_after=0' && ok "cleanup: state with 3 resources -> destroyed, state_after=0" || bad "cleanup: $out"
out=$(STATEFILE=$T/state "$HERE/cleanup.sh" d1 "$T/fakemake" dev)
echo "$out" | grep -q 'state_before=0 ran=0' && ok "cleanup: empty state -> nothing run" || bad "cleanup: $out"
echo 3 > "$T/state"
out=$(STATEFILE=$T/state FAKE_DESTROY_RC=1 "$HERE/cleanup.sh" d1 "$T/fakemake" dev); rc=$?
[ $rc -eq 1 ] && echo "$out" | grep -q 'destroy_exit=1 state_after=3' && ok "cleanup: failed destroy -> exit 1, resources reported as remaining" || bad "cleanup: rc=$rc $out"
out=$(STATEFILE=$T/state HARNESS_NO_CLEANUP_REASON="shared lab object" "$HERE/cleanup.sh" d1 "$T/fakemake" dev); rc=$?
[ $rc -eq 0 ] && echo "$out" | grep -q 'ran=0.*skipped="shared lab object"' && ok "cleanup: shared-object demo is never destroyed" || bad "cleanup: $out"
out=$(STATEFILE=$T/state FAKE_NO_LABDESTROY=2 "$HERE/cleanup.sh" d1 "$T/fakemake" dev)
echo "$out" | grep -q "running 'destroy'" && ok "cleanup: falls back to 'destroy' when the demo has no lab-destroy" || bad "cleanup: $out"
{ cat "$FIX/red.log"; echo 3 > "$T/state"; STATEFILE=$T/state "$HERE/cleanup.sh" d1 "$T/fakemake" dev; } > "$T/red+cleanup.log"
"$HERE/parse-log.pl" "$T/red+cleanup.log" > "$T/rc.json"
jqok "parser: cleanup result parsed; failing step unchanged by the cleanup destroy" "$T/rc.json" \
  '.cleanup.ran == "1" and .cleanup.state_after == "0" and .failed.step == "apply" and ([.steps[]|select(.cleanup == true)]|length) == 1 and ([.errors[]|select(.cleanup == true)]|length) == 0'

echo "== state-lab-guard.sh (a demo's local Terraform state is tied to the lab it was created against)"
# Terraform state is local to a worktree, not to a lab. The lab a state was created against is recorded next to it
# (.harness-lab); a run against another lab, or against state that records none, is refused before terraform runs.
# kind and remote labs are told apart by the identity lab-preflight.sh computes (Command host + kube context).
SG=$HERE/state-lab-guard.sh
unset HARNESS_ALLOW_LAB_MISMATCH
mkenv "$T/env.sg.kind" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab 'KFCLAB_LAB_NAME=kind-lab'
mkenv "$T/env.sg.kind2" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab          # same lab, another env file, no name
mkenv "$T/env.sg.ctx" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-other 'KFCLAB_LAB_NAME=kind-other-lab'   # same host, other context
mkenv "$T/env.sg.remote" 10.0.0.25 kubeconfig-remote.yaml default 'KFCLAB_LAB_NAME=remote-lab'
SG_ALLOW=""
sgk() { local m=$1; shift; env -u KEYFACTOR_ENV_FILE ${SG_ALLOW:+HARNESS_ALLOW_LAB_MISMATCH=$SG_ALLOW} KEYFACTOR_ENV_FILE="${SG_ENV:-$T/env.sg.kind}" "$SG" "$m" "$@" > "$T/sg.out" 2>&1; sgrc=$?; }
sgr() { local m=$1; shift; env -u KEYFACTOR_ENV_FILE ${SG_ALLOW:+HARNESS_ALLOW_LAB_MISMATCH=$SG_ALLOW} KEYFACTOR_ENV_FILE="$T/env.sg.remote" FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 "$SG" "$m" "$@" > "$T/sg.out" 2>&1; sgrc=$?; }
sgx() { local want=$1 d=$2 pat=${3:-}; if [ "$sgrc" -eq "$want" ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/sg.out"; }; then ok "$d"; else bad "$d" "exit $sgrc (want $want); wanted /$pat/ in: $(head -c 400 "$T/sg.out")"; fi; }
mkstate() { mkdir -p "$1"; jq -n --argjson n "$2" '{version:4, terraform_version:"1.9.0", resources:[range($n) | {mode:"managed", type:"keyfactor_certificate", name:("c\(.)"), instances:[]}]}' > "$1/terraform.tfstate"; }
mode_of() { stat -f %Lp "$1" 2>/dev/null || stat -c %a "$1"; }

# empty state: this lab is recorded
D=$T/sg/a; mkdir -p "$D"
sgk check --dir "$D"; sgx 0 "guard: empty state is taken for this lab (check)"
[ ! -s "$T/sg.out" ] && ok "guard: ... silently (recipes capture LAB_ENV's output)" || bad "guard: check printed: $(cat "$T/sg.out")"
jqok "guard: the marker records the lab identity lab-preflight computed" "$D/.harness-lab" \
  '.schema == "kf-harness-state-lab/v1" and .label == "kind-lab" and .command_host == "command.127.0.0.1.nip.io" and .kube_context == "kind-kfc-lab" and .kube_server == "https://127.0.0.1:6443" and (.recorded_utc | length) > 0'
nogrep "guard: the marker holds no secret" "FAKE-LITERAL" "$D/.harness-lab"
[ "$(mode_of "$D/.harness-lab")" = 600 ] && ok "guard: the marker is mode 600" || bad "guard: marker mode"
[ "$(ls -A "$D")" = ".harness-lab" ] && ok "guard: no temp file is left behind" || bad "guard: directory holds: $(ls -A "$D")"
# the same lab again, with state in it
mkstate "$D" 3
cp "$D/.harness-lab" "$T/sg.marker.before"; cp "$D/terraform.tfstate" "$T/sg.state.before"
sgk check --dir "$D"; sgx 0 "guard: state recorded for this lab passes"
{ [ ! -s "$T/sg.out" ] && cmp -s "$D/.harness-lab" "$T/sg.marker.before"; } && ok "guard: ... silently, marker not rewritten" || bad "guard: match changed something"
SG_ENV=$T/env.sg.kind2 sgk check --dir "$D"; sgx 0 "guard: another env file for the SAME lab (same Command host and kube context) passes"
# another lab
sgr check --dir "$D"; sgx 7 "guard: state recorded for another lab is REFUSED (exit 7)" 'REFUSING'
check "guard: ... naming both labs" bash -c "grep -q 'kind-lab' '$T/sg.out' && grep -q 'remote-lab' '$T/sg.out' && grep -q 'command.127.0.0.1.nip.io' '$T/sg.out' && grep -q '10.0.0.25' '$T/sg.out'"
check "guard: ... saying how to proceed (right env file, claim, override)" bash -c "grep -q 'env file of the lab the state belongs to' '$T/sg.out' && grep -q 'lab-state-claim' '$T/sg.out' && grep -q 'HARNESS_ALLOW_LAB_MISMATCH=1' '$T/sg.out'"
check "guard: ... counting what is at stake" grep -q '(3 resources)' "$T/sg.out"
{ cmp -s "$D/.harness-lab" "$T/sg.marker.before" && cmp -s "$D/terraform.tfstate" "$T/sg.state.before"; } && ok "guard: a refusal changes neither the marker nor the state" || bad "guard: refusal changed files"
SG_ENV=$T/env.sg.ctx FAKEKUBE_CONTEXTS=kind-other sgk check --dir "$D"; sgx 7 "guard: the SAME Command host with another kube context is another lab" 'kind-other-lab'
sgr scan --dir "$D"; sgx 7 "guard: scan refuses the same way" 'REFUSING'
# state with no recorded lab (made before the marker existed)
L=$T/sg/legacy; mkstate "$L" 2
sgk check --dir "$L"; sgx 8 "guard: state with NO recorded lab is refused (exit 8)" 'no lab recorded'
check "guard: ... saying how to record it (the make target) and how to override" bash -c "grep -q 'lab-state-claim' '$T/sg.out' && grep -q 'claim-lab' '$T/sg.out' && grep -q 'HARNESS_ALLOW_LAB_MISMATCH=1' '$T/sg.out' && grep -q 'terraform state list' '$T/sg.out'"
[ ! -e "$L/.harness-lab" ] && ok "guard: check does NOT claim state it cannot vouch for" || bad "guard: check wrote a marker for unmarked state"
sgk scan --dir "$L"; sgx 8 "guard: scan refuses unmarked state too" 'no lab recorded'
# the override
SG_ALLOW=1 sgr check --dir "$D"; sgx 0 "override: HARNESS_ALLOW_LAB_MISMATCH=1 lets a mismatch through for this run" 'WARNING'
check "override: ... warning names both labs" bash -c "grep -q 'kind-lab' '$T/sg.out' && grep -q 'remote-lab' '$T/sg.out'"
cmp -s "$D/.harness-lab" "$T/sg.marker.before" && ok "override: ... and leaves the marker as it was (it is not a claim)" || bad "override: marker changed"
SG_ALLOW=1 sgk check --dir "$L"; sgx 0 "override: it lets unmarked state through too" 'WARNING'
[ ! -e "$L/.harness-lab" ] && ok "override: ... also without writing a marker" || bad "override: wrote a marker"
for v in 0 yes true; do SG_ALLOW=$v sgr check --dir "$D"; sgx 7 "override: HARNESS_ALLOW_LAB_MISMATCH=$v is not the override (only 1 is)"; done
SG_ALLOW=""
# empty state is simply re-taken, wherever its marker pointed
E=$T/sg/emptystate; mkdir -p "$E"; cp "$D/.harness-lab" "$E/.harness-lab"; printf '{"version":4,"resources":[]}\n' > "$E/terraform.tfstate"
sgr check --dir "$E"; sgx 0 "guard: an EMPTY state is re-taken for this lab even if the marker names another" 'moves from'
jqok "guard: ... the marker now names the current lab" "$E/.harness-lab" '.label == "remote-lab" and .command_host == "10.0.0.25" and .kube_context == "default"'
# a dry run (make -n runs any recipe line that contains $(MAKE), so it runs the guard) verifies but never writes
DR=$T/sg/dry; mkdir -p "$DR"
MAKEFLAGS=n sgk check --dir "$DR"; sgx 0 "dry run (MAKEFLAGS=n): check on an empty state passes"
[ ! -e "$DR/.harness-lab" ] && ok "dry run: ... and writes no marker" || bad "dry run wrote a marker"
MAKEFLAGS=ns sgk check --dir "$DR"; [ ! -e "$DR/.harness-lab" ] && ok "dry run: MAKEFLAGS=ns is a dry run too" || bad "dry run (ns) wrote a marker"
MAKEFLAGS=n sgr check --dir "$D"; sgx 7 "dry run: a state of another lab is still refused" 'REFUSING'
MAKEFLAGS="w -- KEYFACTOR_ENV_FILE=/home/n/env --dry" sgk check --dir "$DR"; { [ "$sgrc" -eq 0 ] && [ -e "$DR/.harness-lab" ]; } && ok "not a dry run: letters-only first word decides (a path containing n in a variable does not count)" || bad "false dry-run detection"
# scan is read-only
S=$T/sg/scan; mkdir -p "$S"
sgk scan --dir "$S" --verbose; sgx 0 "scan: empty state passes" 'empty'
[ ! -e "$S/.harness-lab" ] && ok "scan: ... and writes no marker" || bad "scan wrote a marker"
env -u KEYFACTOR_ENV_FILE "$SG" scan --dir "$S" > "$T/sg.out" 2>&1; sgrc=$?; sgx 0 "scan: empty state needs no lab at all (no env file named)"
sgk scan --dir "$D" --verbose; sgx 0 "scan: state recorded for this lab passes and is listed" '^ok  '
# claim: the explicit, verified step
sgk claim --dir "$L"; sgx 0 "claim: records this lab for unmarked state" 'now recorded'
jqok "claim: ... in the marker" "$L/.harness-lab" '.label == "kind-lab"'
sgk check --dir "$L"; sgx 0 "claim: ... after which check passes"
sgr claim --dir "$D"; sgx 0 "claim: takes over state recorded for another lab, and says what it replaced" 'was recorded for'
jqok "claim: ... the marker now names the remote lab" "$D/.harness-lab" '.label == "remote-lab"'
sgr check --dir "$D"; sgx 0 "claim: ... and check from that lab passes"
# release: the marker goes when a destroy leaves the state empty
R1=$T/sg/rel1; mkdir -p "$R1"; cp "$E/.harness-lab" "$R1/.harness-lab"; printf '{"version":4,"resources":[]}\n' > "$R1/terraform.tfstate"
R2=$T/sg/rel2; mkstate "$R2" 2; cp "$E/.harness-lab" "$R2/.harness-lab"
R3=$T/sg/rel3; mkdir -p "$R3"; cp "$E/.harness-lab" "$R3/.harness-lab"; echo 'not json' > "$R3/terraform.tfstate"
R4=$T/sg/rel4; mkdir -p "$R4"; cp "$E/.harness-lab" "$R4/.harness-lab"
env -u KEYFACTOR_ENV_FILE "$SG" release --dir "$R1" --dir "$R2" --dir "$R3" --dir "$R4" --dir "$T/sg/no-such-dir" > "$T/sg.out" 2>&1; sgrc=$?
sgx 0 "release: needs no lab and ignores a directory that does not exist"
[ ! -e "$R1/.harness-lab" ] && ok "release: the marker is removed when the state is empty (resources: [])" || bad "release: marker left after an emptied state"
[ -e "$R2/.harness-lab" ] && ok "release: the marker stays while the state still holds resources" || bad "release: removed the marker of a non-empty state"
[ -e "$R3/.harness-lab" ] && ok "release: the marker stays when the state cannot be read (fail closed)" || bad "release: removed the marker of an unreadable state"
[ ! -e "$R4/.harness-lab" ] && ok "release: the marker is removed when there is no state file" || bad "release: marker left with no state"
# a state file that cannot be read counts as non-empty
U=$T/sg/unreadable; mkdir -p "$U"; echo 'not json' > "$U/terraform.tfstate"
sgk check --dir "$U"; sgx 8 "guard: an unreadable state file counts as non-empty (no marker: refused)" 'state unreadable'
cp "$E/.harness-lab" "$U/.harness-lab"; sgk check --dir "$U"; sgx 7 "guard: ... and with another lab's marker: refused"
# a marker that cannot be read
M=$T/sg/badmarker; mkstate "$M" 1; echo 'not json' > "$M/.harness-lab"
sgk check --dir "$M"; sgx 8 "guard: an unreadable marker on non-empty state is refused" 'unreadable'
M2=$T/sg/badmarker2; mkdir -p "$M2"; echo 'not json' > "$M2/.harness-lab"
sgk check --dir "$M2"; sgx 0 "guard: an unreadable marker on empty state is simply replaced"
jqok "guard: ... by a good one" "$M2/.harness-lab" '.label == "kind-lab"'
# several directories at once; absent ones are skipped, nothing is created for them
MA=$T/sg/multi-ok; mkstate "$MA" 2; cp "$T/sg/a/.harness-lab" "$MA/.harness-lab"; sgk claim --dir "$MA" > /dev/null
MB=$T/sg/multi-bad; mkstate "$MB" 4; cp "$E/.harness-lab" "$MB/.harness-lab"
sgk scan --verbose --dir "$MA" --dir "$MB" --dir "$T/sg/multi-absent"; sgx 7 "multi: one demo's state of another lab fails the whole scan (exit 7)"
check "multi: --verbose lists every directory (ok / MISMATCH / absent)" bash -c "grep -q '^ok .*multi-ok' '$T/sg.out' && grep -q '^MISMATCH .*multi-bad' '$T/sg.out' && grep -q '^absent .*multi-absent' '$T/sg.out'"
[ "$(grep -c 'MISMATCH: recorded' "$T/sg.out")" = 1 ] && ok "multi: the refusal names only the offending directory" || bad "multi: refusal lists: $(grep MISMATCH "$T/sg.out")"
[ ! -e "$T/sg/multi-absent" ] && ok "multi: a directory that does not exist is skipped, not created" || bad "multi: created a directory"
# no lab, or a lab that cannot be identified: never guess
env -u KEYFACTOR_ENV_FILE "$SG" check --dir "$L" > "$T/sg.out" 2>&1; sgrc=$?; sgx 2 "guard: no env file with state to match: refused (no default lab)" 'no lab selected'
env -u KEYFACTOR_ENV_FILE "$SG" check --dir "$T/sg/scan" > "$T/sg.out" 2>&1; sgrc=$?; sgx 2 "guard: no env file, even on empty state check cannot record a lab: refused" 'no lab selected'
SG_ENV=$T/env.mixed FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 sgk check --dir "$L"
sgx 3 "guard: Command and kube on different hosts: the preflight's exit 3 is passed through, nothing is matched" 'DIFFERENT LABS'
jqok "guard: ... and the marker is untouched" "$L/.harness-lab" '.label == "kind-lab"'
sgk check; sgx 2 "guard: no --dir is a usage error" 'at least one --dir'
sgk bogus --dir "$L"; sgx 2 "guard: an unknown mode is a usage error"

echo "== state-lab-guard through make (demo-common.mk's LAB_ENV, lab-destroy, <demo>-cleanup, harness, run.sh)"
# A scratch copy of terraform/ (scripts, makefiles, one demo's GNUmakefile) so state files can be put in demo
# directories without touching the repo, with a FAKE terraform on PATH that records what it was asked to do.
TREE=$T/tree/terraform; mkdir -p "$TREE/certificate_collection_demo" "$TREE/zz_demo"
cp -R "$HERE" "$TREE/harness"
cp "$TFDIR/GNUmakefile" "$TFDIR/demo-common.mk" "$TFDIR/release-mode.mk" "$TFDIR/lab-env-guard.mk" "$TFDIR/kf-curl-auth.mk" "$TFDIR/lab-resolve.sh" "$TREE/"
cp "$TFDIR/certificate_collection_demo/GNUmakefile" "$TREE/certificate_collection_demo/"
DM=$TREE/certificate_collection_demo
mkdir -p "$T/tfbin"
cat > "$T/tfbin/terraform" <<'EOF'
#!/bin/bash
# FAKE terraform: logs every call; apply creates one resource, destroy empties the state, `state list` lists it.
echo "$*" >> "$FAKETF_LOG"
case " $* " in
  *" destroy "*) [ "${FAKETF_DESTROY_RC:-0}" = 0 ] && printf '{"version":4,"resources":[]}\n' > terraform.tfstate; exit "${FAKETF_DESTROY_RC:-0}" ;;
  *" apply "*)   printf '{"version":4,"resources":[{"mode":"managed","type":"keyfactor_certificate","name":"a","instances":[]}]}\n' > terraform.tfstate ;;
  *" state list "*) [ -s terraform.tfstate ] && jq -r '.resources[]? | "\(.type).\(.name)"' terraform.tfstate ;;
esac
exit 0
EOF
chmod +x "$T/tfbin/terraform"
export FAKETF_LOG=$T/faketf.log
dm() { # dm <target> [make args...]   (the lab is kind unless SG_ENV says otherwise) -> $T/dm.out, $dmrc
  local tgt=$1; shift
  env PATH="$T/tfbin:$PATH" ${SG_ALLOW:+HARNESS_ALLOW_LAB_MISMATCH=$SG_ALLOW} make -C "$DM" "$tgt" KEYFACTOR_ENV_FILE="${SG_ENV:-$T/env.sg.kind}" "$@" > "$T/dm.out" 2>&1; dmrc=$?
}
dmx() { # dmx <0|fail> <description> [pattern]   (make turns a failing recipe into exit 2, so "fail" means non-zero)
  local want=$1 d=$2 pat=${3:-} good=0
  if [ "$want" = fail ]; then [ "$dmrc" -ne 0 ] && good=1; else [ "$dmrc" -eq "$want" ] && good=1; fi
  if [ $good = 1 ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/dm.out"; }; then ok "$d"; else bad "$d" "exit $dmrc (want $want); wanted /$pat/ in: $(head -c 500 "$T/dm.out")"; fi
}
tfcalled() { [ -s "$FAKETF_LOG" ] && grep -q -- "$1" "$FAKETF_LOG"; }
out=$(make -C "$DM" -n lab-plan KEYFACTOR_ENV_FILE="$T/env.sg.kind" 2>&1)
echo "$out" | grep -q 'set +a && .*state-lab-guard.sh check --env-file ".*/env.sg.kind" --dir ".*/certificate_collection_demo" .*&& *unset KEYFACTOR_USERNAME' && ok "LAB_ENV runs the state guard after sourcing the env file and before anything else (unset, terraform)" || bad "LAB_ENV lacks the guard: $out"
[ ! -e "$DM/.harness-lab" ] && ok "make -n lab-plan (a dry run that runs the guard) writes no marker" || bad "make -n wrote a marker"
rm -f "$FAKETF_LOG" "$DM"/terraform.tfstate* "$DM"/.harness-lab*
dm lab-plan; dmx 0 "lab-plan on a fresh demo directory runs terraform"
{ tfcalled 'plan' && jq -e '.label == "kind-lab"' "$DM/.harness-lab" >/dev/null 2>&1; } && ok "... and the guard recorded the lab before it did" || bad "lab-plan: no marker or no plan: $(cat "$FAKETF_LOG" 2>/dev/null)"
dm lab-apply; dmx 0 "lab-apply runs (state now holds a resource)"
jq -e '.resources | length == 1' "$DM/terraform.tfstate" >/dev/null && ok "... the fake apply created a resource" || bad "fake apply created no state"
cp "$DM/.harness-lab" "$T/dm.marker.before"
rm -f "$FAKETF_LOG"; SG_ENV=$T/env.sg.remote FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 dm lab-plan
dmx fail "lab-plan against ANOTHER lab than the state's is refused" 'REFUSING'
for t in lab-apply lab-destroy lab-import-all lab-drift-check; do
  rm -f "$FAKETF_LOG"; SG_ENV=$T/env.sg.remote FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 dm $t
  { [ "$dmrc" -ne 0 ] && grep -q 'REFUSING' "$T/dm.out" && [ ! -e "$FAKETF_LOG" ]; } && ok "$t against another lab is refused and terraform never ran" || bad "$t against another lab: rc=$dmrc, terraform log: $(cat "$FAKETF_LOG" 2>/dev/null)"
done
cmp -s "$DM/.harness-lab" "$T/dm.marker.before" && jq -e '.resources | length == 1' "$DM/terraform.tfstate" >/dev/null && ok "... and neither the state nor the marker was touched" || bad "refused steps changed the state or marker"
rm -f "$FAKETF_LOG"; SG_ALLOW=1 SG_ENV=$T/env.sg.remote FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 dm lab-plan
{ [ "$dmrc" -eq 0 ] && grep -q 'WARNING' "$T/dm.out" && tfcalled plan; } && ok "HARNESS_ALLOW_LAB_MISMATCH=1 lets one lab-plan through, with a warning" || bad "override: rc=$dmrc $(head -c 300 "$T/dm.out")"
# a failed destroy keeps the marker; a destroy that empties the state removes it
rm -f "$FAKETF_LOG"; FAKETF_DESTROY_RC=1 dm lab-destroy
{ [ "$dmrc" -ne 0 ] && [ -e "$DM/.harness-lab" ]; } && ok "lab-destroy that fails leaves the state and the marker" || bad "failed destroy: rc=$dmrc"
rm -f "$FAKETF_LOG"; dm lab-destroy; dmx 0 "lab-destroy for the matching lab runs"
{ tfcalled destroy && [ ! -e "$DM/.harness-lab" ]; } && ok "... and the marker is removed once the destroy left the state empty" || bad "destroy: marker left or destroy not run"
# unmarked (legacy) state: refused, claimed through the make target, then fine
printf '{"version":4,"resources":[{"mode":"managed","type":"keyfactor_certificate","name":"old","instances":[]}]}\n' > "$DM/terraform.tfstate"
rm -f "$FAKETF_LOG"; dm lab-plan; dmx fail "state with no recorded lab: lab-plan refuses (exit 8)" 'no lab recorded'
[ ! -e "$FAKETF_LOG" ] && ok "... terraform never ran" || bad "terraform ran against unmarked state"
dm lab-state-scan; dmx fail "lab-state-scan shows the same refusal"
dm lab-state-claim; dmx 0 "lab-state-claim records the lab for it"
dm lab-plan; dmx 0 "... and lab-plan then runs"
# <demo>-cleanup (cleanup.sh): never destroys another lab's state
rm -f "$FAKETF_LOG"; printf '{"version":4,"resources":[{"mode":"managed","type":"keyfactor_certificate","name":"mine","instances":[]}]}\n' > "$DM/terraform.tfstate"
cp "$DM/.harness-lab" "$T/dm.marker.before"
env PATH="$T/tfbin:$PATH" make -C "$TREE" certificate_collection_demo-cleanup DEMOS=certificate_collection_demo KEYFACTOR_ENV_FILE="$T/env.sg.remote" FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 > "$T/dm.out" 2>&1; dmrc=$?
{ [ "$dmrc" -ne 0 ] && grep -q 'REFUSING' "$T/dm.out" && grep -q 'HARNESS-CLEANUP: demo=certificate_collection_demo state_before=1 ran=0.*another lab' "$T/dm.out" && ! tfcalled destroy; } && ok "<demo>-cleanup against another lab's state: refused, exit 1, destroy never ran" || bad "cleanup of another lab's state: rc=$dmrc $(head -c 600 "$T/dm.out")"
cmp -s "$DM/.harness-lab" "$T/dm.marker.before" && grep -q '"mine"' "$DM/terraform.tfstate" && ok "... state and marker untouched" || bad "cleanup refusal changed files"
env PATH="$T/tfbin:$PATH" make -C "$TREE" certificate_collection_demo-cleanup DEMOS=certificate_collection_demo KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/dm.out" 2>&1; dmrc=$?
{ [ "$dmrc" -eq 0 ] && grep -q 'ran=1 destroy_exit=0 state_after=0' "$T/dm.out" && tfcalled destroy && [ ! -e "$DM/.harness-lab" ]; } && ok "<demo>-cleanup for the matching lab destroys, and the marker goes with the state" || bad "cleanup for the right lab: rc=$dmrc $(head -c 600 "$T/dm.out")"
# <demo>-claim-lab at the top level, harness-state-status, make harness
printf '{"version":4,"resources":[{"mode":"managed","type":"keyfactor_certificate","name":"old","instances":[]}]}\n' > "$DM/terraform.tfstate"; rm -f "$DM/.harness-lab"
make -C "$TREE" certificate_collection_demo-claim-lab DEMOS=certificate_collection_demo KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/dm.out" 2>&1; dmrc=$?
{ [ "$dmrc" -eq 0 ] && jq -e '.label == "kind-lab"' "$DM/.harness-lab" >/dev/null; } && ok "make <demo>-claim-lab records the lab" || bad "claim-lab: rc=$dmrc $(head -c 300 "$T/dm.out")"
printf '{"version":4,"resources":[{"mode":"managed","type":"t","name":"z","instances":[]}]}\n' > "$TREE/zz_demo/terraform.tfstate"
make -C "$TREE" harness-state-status DEMOS="certificate_collection_demo zz_demo" KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/dm.out" 2>&1; dmrc=$?
{ [ "$dmrc" -ne 0 ] && grep -q '^ok .*certificate_collection_demo' "$T/dm.out" && grep -q '^UNMARKED .*zz_demo' "$T/dm.out"; } && ok "make harness-state-status lists every demo (ok / UNMARKED) and fails on the unmarked one" || bad "harness-state-status: rc=$dmrc $(head -c 500 "$T/dm.out")"
rm -f "$MARK" "$T/harness-results.sg"
out=$(make -C "$TREE" harness DEMOS="certificate_collection_demo zz_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.sg" HARNESS_MAKE="$T/markmake" KEYFACTOR_ENV_FILE="$T/env.sg.kind" 2>&1); rc=$?
{ [ "$rc" -ne 0 ] && echo "$out" | grep -q 'no lab recorded' && echo "$out" | grep -q 'NOT RUN'; } && ok "make harness: a demo's unmarked state stops the whole run up front (NOT RUN)" || bad "harness with unmarked state: rc=$rc $(echo "$out" | head -5)"
{ [ ! -e "$MARK" ] && [ ! -e "$T/harness-results.sg" ]; } && ok "... no demo started and no results file written" || bad "harness started something"
out=$(make -C "$TREE" harness DEMOS="certificate_collection_demo zz_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.sg" HARNESS_MAKE="$T/fakemake" FAKE_FIXTURE="$FIX/green.log" KEYFACTOR_ENV_FILE="$T/env.sg.remote" FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 2>&1); rc=$?
{ [ "$rc" -ne 0 ] && echo "$out" | grep -q 'REFUSING' && [ ! -e "$T/harness-results.sg" ]; } && ok "make harness against a lab that is not the state's: refused before the first demo" || bad "harness against another lab: rc=$rc"
rm -f "$TREE/zz_demo/terraform.tfstate"
# run.sh (the quiet wrapper) checks its own demo
RS=$TREE/harness/run.sh
printf '{"version":4,"resources":[{"mode":"managed","type":"t","name":"z","instances":[]}]}\n' > "$TREE/zz_demo/terraform.tfstate"; cp "$L/.harness-lab" "$TREE/zz_demo/.harness-lab"
rm -f "$MARK" "$T/results.sg"; nl_before=$(ls "$T/logs" | wc -l | tr -d ' ')
env KEYFACTOR_ENV_FILE="$T/env.sg.remote" FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 HARNESS_MAKE="$T/markmake" HARNESS_MODE=dev HARNESS_RESULTS_TXT="$T/results.sg" "$RS" zz_demo > "$T/out.sg" 2>&1; rc=$?
[ $rc -eq 7 ] && ok "run.sh: another lab's state is exit 7" || bad "run.sh with another lab's state: exit $rc, want 7"
check "run.sh: ... it says REFUSING and LAB_STATE_MISMATCH" bash -c "grep -q 'REFUSING' '$T/out.sg' && grep -q 'LAB_STATE_MISMATCH' '$T/out.sg'"
{ [ ! -e "$MARK" ] && [ "$(ls "$T/logs" | wc -l | tr -d ' ')" = "$nl_before" ]; } && ok "run.sh: ... make never started and no log was written" || bad "run.sh started something"
check "run.sh: ... LAB_STATE_MISMATCH is recorded in the results table" grep -q '^zz_demo,LAB_STATE_MISMATCH,' "$T/results.sg"
env HARNESS_ALLOW_LAB_MISMATCH=1 FAKE_FIXTURE="$FIX/green.log" KEYFACTOR_ENV_FILE="$T/env.sg.remote" FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 HARNESS_MAKE="$T/fakemake" HARNESS_MODE=dev "$RS" zz_demo > "$T/out.sg" 2>&1; rc=$?
{ [ $rc -eq 0 ] && grep -q 'WARNING' "$T/out.sg"; } && ok "run.sh: HARNESS_ALLOW_LAB_MISMATCH=1 runs it, with the warning shown" || bad "run.sh with the override: exit $rc"
rm -f "$TREE/zz_demo/.harness-lab"; rm -f "$TREE/zz_demo/terraform.tfstate"

echo "== state-lab-guard: wiring invariants"
# every demo that runs terraform through LAB_ENV gets the guard from demo-common.mk, and its destroy drops the marker
for mk in "$TFDIR"/*_demo/GNUmakefile; do
  dn=$(basename "$(dirname "$mk")")
  grep -q 'LAB_ENV)' "$mk" || continue
  grep -q '^include ../demo-common.mk' "$mk" && ok "$dn: gets LAB_ENV (with the state guard) from demo-common.mk" || bad "$dn uses LAB_ENV without including demo-common.mk"
done
grep -q '^LAB_ENV = .*\$(LAB_STATE_GUARD)' "$TFDIR/demo-common.mk" && ok "LAB_ENV includes LAB_STATE_GUARD" || bad "LAB_ENV does not include the state guard"
for dn in application_demo ca_dcom_demo ca_ejbca_demo certificate_collection_demo certificate_csr_demo certificate_pfx_demo deployment_overwrite_demo enrollment_pattern_demo k8s_orchestrator_demo oauth_security_demo pam_provider_demo pam_provider_type_demo release_validation_demo security_identity_demo security_role_demo security_role_permissions_demo store_container_demo store_type_demo template_role_binding_demo; do
  awk '/^lab-destroy/ {f=1; next} f && /^\t/ {print; next} f {exit}' "$TFDIR/$dn/GNUmakefile" | grep -q 'LAB_STATE_RELEASE' && ok "$dn: lab-destroy releases the lab marker" || bad "$dn: lab-destroy does not release the lab marker"
done
awk '/^destroy:/ {f=1; next} f && /^\t/ {print; next} f {exit}' "$TFDIR/ca_schedule_demo/GNUmakefile" | grep -q 'LAB_STATE_RELEASE' && ok "ca_schedule_demo: destroy releases the lab marker" || bad "ca_schedule_demo: destroy does not release the lab marker"
# demos that run terraform in a second directory (with its own state) guard that one too
grep -q '^LAB_STATE_EXTRA *=.*UPGRADE_DIR' "$TFDIR/k8s_orchestrator_demo/GNUmakefile" && ok "k8s_orchestrator_demo: the .ipk-upgrade state directory is guarded too" || bad "k8s_orchestrator_demo: LAB_STATE_EXTRA"
grep -q '^LAB_STATE_EXTRA *=.*EXPIRY_DIR' "$TFDIR/certificate_csr_demo/GNUmakefile" && ok "certificate_csr_demo: the expiry_revoke_check state directory is guarded too" || bad "certificate_csr_demo: LAB_STATE_EXTRA"
# <demo>-lifecycle checks the state before it asks the lab anything (the scan precedes lab-env-check)
[ "$(grep -n 'lab-state-scan' "$TFDIR/GNUmakefile" | head -1 | cut -d: -f1)" -lt "$(grep -n 'lab-env-check' "$TFDIR/GNUmakefile" | grep -v '^[0-9]*:#' | head -1 | cut -d: -f1)" ] && ok "<demo>-lifecycle-body: lab-state-scan comes before lab-env-check" || bad "lifecycle-body order"
git -C "$TFDIR/.." check-ignore -q terraform/application_demo/.harness-lab && ok ".harness-lab is gitignored" || bad ".harness-lab is not gitignored"

echo "== make harness (streaming, results file, fake make)"
rm -f "$T/results.txt"
out=$(env FAKE_FIXTURE="$FIX/green.log" FAKE_RC=0 HARNESS_MAKE="$T/fakemake" make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.txt" HARNESS_MAKE="$T/fakemake" KEYFACTOR_ENV_FILE="$T/envfile" FAKE_FIXTURE="$FIX/green.log" 2>&1); rc=$?
[ $rc -eq 0 ] && ok "harness: exit 0 when every demo passes" || bad "harness: exit $rc"
echo "$out" | grep -q 'Apply complete' && ok "harness: demo output is streamed to stdout" || bad "harness: output not streamed"
grep -q '^stream_demo,PASS,' "$T/harness-results.txt" && ok "harness: harness-results.txt keeps the demo,status,detail format" || bad "harness: results.txt: $(cat "$T/harness-results.txt")"
out=$(make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.txt" HARNESS_MAKE="$T/fakemake" KEYFACTOR_ENV_FILE="$T/envfile" FAKE_FIXTURE="$FIX/red.log" FAKE_RC=2 2>&1); rc=$?
[ $rc -ne 0 ] && grep -q "^stream_demo,FAIL,exit 2" "$T/harness-results.txt" && ok "harness: a FAIL is recorded as 'exit 2' and fails the harness" || bad "harness: rc=$rc"
make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.txt" HARNESS_MAKE="$T/fakemake" KEYFACTOR_ENV_FILE="$T/envfile" FAKE_FIXTURE="$FIX/drift.log" FAKE_RC=0 > "$T/h.drift" 2>&1; rc=$?
[ $rc -eq 0 ] && grep -q '^stream_demo,DRIFT,' "$T/harness-results.txt" && grep -q 'NOTE: DRIFT' "$T/h.drift" && ok "harness: DRIFT shown in the table, does not fail by default" || bad "harness drift: rc=$rc"
make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev DRIFT_FAIL=1 RESULTS_FILE="$T/harness-results.txt" HARNESS_MAKE="$T/fakemake" KEYFACTOR_ENV_FILE="$T/envfile" FAKE_FIXTURE="$FIX/drift.log" FAKE_RC=0 > /dev/null 2>&1; rc=$?
[ $rc -ne 0 ] && ok "harness: DRIFT_FAIL=1 makes DRIFT fail the harness" || bad "harness DRIFT_FAIL=1: rc=$rc"

echo "== makefile invariants"
DEMOMK=$TFDIR/certificate_collection_demo
mkdump=$(make -C "$DEMOMK" -pn PROVIDER_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" 2>/dev/null)
echo "$mkdump" | grep -q '^UNSET_BASIC.*umask 077' && ok "demo-common.mk: UNSET_BASIC sets umask 077" || bad "demo-common.mk: umask missing from UNSET_BASIC"
echo "$mkdump" | grep -q '^LAB_ENV.*umask 077' && ok "demo-common.mk: LAB_ENV sets umask 077" || bad "demo-common.mk: umask missing from LAB_ENV"
echo "$mkdump" | grep -E '^(TF|PROVIDER_BIN) ' | grep -q 'go/bin' && bad "dev mode still references go/bin" || ok "dev mode does not reference ~/go/bin"
echo "$mkdump" | grep '^TF ' | grep -q "TF_CLI_CONFIG_FILE=$TFDIR/.terraformrc.dev" && ok "dev mode TF uses the generated per-worktree .terraformrc.dev" || bad "dev TF is not the generated rc"
echo "$mkdump" | grep '^PROVIDER_BIN' | grep -q "$TFDIR/.provider-bin" && ok "PROVIDER_BIN is this worktree's terraform/.provider-bin" || bad "PROVIDER_BIN not per-worktree"
echo "$mkdump" | grep '^PROVIDER_BUILD_ENV' | grep -q 'GOWORK=off GOFLAGS=-mod=readonly' && ok "dev build is module mode (GOWORK=off GOFLAGS=-mod=readonly)" || bad "dev build is not module mode"
make -C "$DEMOMK" -n build PROVIDER_MODE=dev 2>/dev/null | grep -q "GOWORK=off GOFLAGS=-mod=readonly GOBIN=$TFDIR/.provider-bin go install" && ok "make build installs into terraform/.provider-bin in module mode" || bad "make build recipe"
# fail closed: a missing provider binary stops the demo (init and every lifecycle depend on `terraformrc`)
out=$(make -C "$DEMOMK" terraformrc PROVIDER_MODE=dev PROVIDER_BIN="$T/nobin" 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'FAIL: PROVIDER_MODE=dev but there is no provider binary' && ok "dev mode fails closed when the provider binary is missing" || bad "dev mode did not fail closed: rc=$rc $out"
[ -f "$T/nobin/.terraformrc.dev" ] && ok "a PROVIDER_BIN override gets its own rc inside that dir (the default rc is not rewritten)" || bad "override rc not in the override dir"
printf '#!/bin/sh\n' > "$T/nobin/terraform-provider-keyfactor"; chmod +x "$T/nobin/terraform-provider-keyfactor"
make -C "$DEMOMK" terraformrc PROVIDER_MODE=dev PROVIDER_BIN="$T/nobin" > /dev/null 2>&1 && ok "dev mode passes once the provider binary exists" || bad "dev mode fails although the binary exists"
make -C "$DEMOMK" -n init PROVIDER_MODE=dev PROVIDER_BIN="$T/nobin" 2>/dev/null | grep -q 'there is no provider binary\|dev provider:' && ok "init depends on the fail-closed terraformrc target" || bad "init does not run terraformrc"
# fail closed: an init that installs the registry provider fails the demo
mkdir -p "$T/fakebin"
printf '#!/bin/sh\necho "Initializing provider plugins..."\necho "- Installing keyfactor-pub/keyfactor v2.9.2..."\necho "Warning: Provider development overrides are in effect"\n' > "$T/fakebin/terraform"; chmod +x "$T/fakebin/terraform"
out=$(PATH="$T/fakebin:$PATH" make -C "$DEMOMK" init PROVIDER_MODE=dev PROVIDER_BIN="$T/nobin" 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'terraform init installed keyfactor-pub/keyfactor from the registry' && ok "dev init fails when terraform installs the registry provider" || bad "init guard (registry install): rc=$rc"
printf '#!/bin/sh\necho "Initializing provider plugins..."\necho "Warning: Provider development overrides are in effect"\n' > "$T/fakebin/terraform"
out=$(PATH="$T/fakebin:$PATH" make -C "$DEMOMK" init PROVIDER_MODE=dev PROVIDER_BIN="$T/nobin" 2>&1); rc=$?
[ $rc -eq 0 ] && ok "dev init passes when the dev overrides are in effect" || bad "init guard (dev overrides): rc=$rc $out"
rm -f "$DEMOMK/.tf-init.log"
reg=$(make -C "$DEMOMK" -pn PROVIDER_MODE=registry KEYFACTOR_ENV_FILE="$T/envfile" 2>/dev/null | grep '^TF ')
echo "$reg" | grep -q 'terraformrc.registry' && ok "registry mode still uses .terraformrc.registry" || bad "registry mode changed: $reg"
make -C "$TFDIR" -n certificate_collection_demo-run 2>/dev/null | grep -q 'harness/run.sh certificate_collection_demo' && ok "make -n <demo>-run is a dry print" || bad "<demo>-run recipe"

echo "== lab targeting: no default lab, no lab-specific default left in the demos"
ROOT=$(dirname "$TFDIR")
# a target that talks to a lab stops, with the explanation, when KEYFACTOR_ENV_FILE is not given
for tgt in lab-env-check lab-env-refresh lab-preflight lab-plan; do
  out=$(env -u KEYFACTOR_ENV_FILE make -C "$DEMOMK" -n "$tgt" 2>&1); rc=$?
  [ $rc -ne 0 ] && echo "$out" | grep -q 'KEYFACTOR_ENV_FILE is not set. There is deliberately no default lab' && ok "demo target $tgt without KEYFACTOR_ENV_FILE stops ($tgt)" || bad "demo target $tgt without an env file: rc=$rc $(echo "$out" | head -2)"
done
out=$(env KEYFACTOR_ENV_FILE= make -C "$DEMOMK" -n lab-plan 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'no default lab' && ok "an EMPTY KEYFACTOR_ENV_FILE is not a lab either" || bad "empty KEYFACTOR_ENV_FILE accepted: rc=$rc"
out=$(env -u KEYFACTOR_ENV_FILE make -C "$DEMOMK" -n build PROVIDER_MODE=dev 2>&1); rc=$?
[ $rc -eq 0 ] && ok "targets that do not touch a lab (build) still work without KEYFACTOR_ENV_FILE" || bad "build needs an env file: rc=$rc"
make -C "$DEMOMK" -n lab-env-check KEYFACTOR_ENV_FILE=/x/lab.env > /dev/null 2>&1 && ok "with KEYFACTOR_ENV_FILE given, lab targets expand" || bad "lab-env-check does not expand with an env file"
for tgt in testint testint-check testunit-record api-list-cas probe-token-check probe-k8s-secrets probe-env-refresh; do
  out=$(env -u KEYFACTOR_ENV_FILE make -C "$ROOT" -n "$tgt" 2>&1); rc=$?
  [ $rc -ne 0 ] && echo "$out" | grep -q 'no default lab' && ok "root target $tgt without KEYFACTOR_ENV_FILE stops" || bad "root target $tgt without an env file: rc=$rc"
done
make -C "$ROOT" -n testunit > /dev/null 2>&1 && ok "root: testunit (no lab) is unaffected" || bad "root: testunit broke"
out=$(env -u KEYFACTOR_ENV_FILE make -C "$ROOT" -n testint 2>&1); echo "$out" | grep -q 'env_kfclab\b' && bad "root: the guard message names the old default" || ok "root: no implicit ~/.env_kfclab default"
# the lab's identity comes from the env file, never from a path baked into a makefile / terraform / script
hits=$(cd "$ROOT" && grep -rIn -e 'kfc-lab\.yaml' -e 'env_kfclab\b' -e 'KFCLAB_SPEC *?=' -e 'PROBE_SPEC' -e 'PROBE_KUBECONFIG' -e 'KUBECONFIG_LAB' -e 'examples/full/kfclab' GNUmakefile terraform --include=GNUmakefile --include='*.mk' --include='*.tf' --include='*.sh' 2>/dev/null | grep -v 'terraform/harness/test.sh' | grep -v '^[^:]*:[0-9]*: *#' | grep -v 'terraform/harness/lab-preflight.sh')
[ -z "$hits" ] && ok "no makefile / .tf / script hard-codes a lab kubeconfig, spec or ~/.env_kfclab default" || bad "lab-specific default still in code" "$hits"
hits=$(cd "$ROOT" && grep -rIn -e '10\.0\.0\.25' -e 'lab\.local' -e 'kfclab-uo-' terraform --include=GNUmakefile --include='*.mk' --include='*.tf' 2>/dev/null | grep -v '^[^:]*:[0-9]*: *#')
[ -z "$hits" ] && ok "no demo .tf / makefile names the remote lab's address, hosts or agents" || bad "lab-specific host or agent default still in a demo" "$hits"
hits=$(cd "$ROOT" && grep -rIn -E '^(CA_ID|TEMPLATE_ID)[[:space:]]*\?=[[:space:]]*[0-9]+' terraform --include=GNUmakefile)
[ -z "$hits" ] && ok "no demo bakes in a CA or template ID" || bad "a demo still defaults an object ID" "$hits"
# kube: the k8s demo takes both kubeconfig and context from the env file and runs the same-lab check first
k8s=$(make -C "$TFDIR/k8s_orchestrator_demo" -n lab-plan KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)
echo "$k8s" | grep -q 'lab-preflight.sh --env-file "/x/lab.env" --quiet' && ok "k8s_orchestrator_demo: lab recipes run the same-lab preflight first" || bad "k8s demo does not preflight"
echo "$k8s" | grep -q 'TF_VAR_k8s_credentials_file="\$KFCLAB_KUBECONFIG"' && echo "$k8s" | grep -q 'TF_VAR_k8s_context="\$KFCLAB_KUBE_CONTEXT"' && ok "k8s_orchestrator_demo: the kubernetes provider gets kubeconfig and context from the env file" || bad "k8s demo does not export the kube identity"
echo "$(make -C "$TFDIR/k8s_orchestrator_demo" -n lab-ipk-secret-keys KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)" | grep -q 'kubectl --kubeconfig "\$KFCLAB_KUBECONFIG" --context "\$KFCLAB_KUBE_CONTEXT"' && ok "k8s_orchestrator_demo: kubectl is pinned to the env file's kubeconfig and context" || bad "k8s kubectl not pinned"
grep -q 'config_context *= *var.k8s_context' "$TFDIR/k8s_orchestrator_demo/main.tf" && ok "k8s_orchestrator_demo: the kubernetes provider sets config_context" || bad "no config_context"
sed -n '/variable "k8s_credentials_file"/,/^}/p' "$TFDIR/k8s_orchestrator_demo/variables.tf" | grep -Eq '^[[:space:]]*default[[:space:]]*=' && bad "k8s_credentials_file has a default again" || ok "k8s_orchestrator_demo: k8s_credentials_file has no default"
# lab-env-refresh: the kfclab spec comes from the env file (no default spec), the file is never created, only the two OIDC lines change
cat > "$T/fakekfclab" <<'EOF'
#!/bin/bash
# records the spec it was asked about, answers like `kfclab creds -f SPEC --format json`
printf '%s\n' "$*" > "$FAKEKFCLAB_ARGS"
echo '{"apps":[{"app":"Command","credentials":[{"label":"OIDC Client ID","value":"new-id"},{"label":"OIDC Client Secret","value":"new-secret-FAKE"}]}]}'
EOF
chmod +x "$T/fakekfclab"
mkenv "$T/env.refresh" command.127.0.0.1.nip.io kubeconfig-kind.yaml kind-kfc-lab 'KEYFACTOR_AUTH_CLIENT_ID=old-id
KEYFACTOR_AUTH_CLIENT_SECRET=old-secret'
FAKEKFCLAB_ARGS="$T/kfclab.args" make -C "$DEMOMK" lab-env-refresh KFCLAB="$T/fakekfclab" KEYFACTOR_ENV_FILE="$T/env.refresh" > "$T/refresh.out" 2>&1; rc=$?
[ $rc -eq 0 ] && grep -q "KEYFACTOR_AUTH_CLIENT_ID='new-id'" "$T/env.refresh" && grep -q "KEYFACTOR_AUTH_CLIENT_SECRET='new-secret-FAKE'" "$T/env.refresh" && ok "lab-env-refresh: rewrites the OIDC client id and secret lines" || bad "lab-env-refresh: rc=$rc $(head -3 "$T/refresh.out")"
grep -q '^KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io$' "$T/env.refresh" && grep -q '^KFCLAB_KUBE_CONTEXT=kind-kfc-lab$' "$T/env.refresh" && ok "lab-env-refresh: every other line (host, lab identity) is kept" || bad "lab-env-refresh dropped lines"
grep -q "^creds -f $FIX/kubeconfig-kind.yaml --format json\$" "$T/kfclab.args" && ok "lab-env-refresh: it asked kfclab about the spec the ENV FILE names (KFCLAB_SPEC)" || bad "lab-env-refresh used another spec: $(cat "$T/kfclab.args" 2>/dev/null)"
[ "$(stat -f %Lp "$T/env.refresh" 2>/dev/null || stat -c %a "$T/env.refresh")" = "600" ] && ok "lab-env-refresh: the env file stays mode 600" || bad "lab-env-refresh: mode"
grep -q 'FAKE' "$T/refresh.out" && bad "lab-env-refresh printed a credential" || ok "lab-env-refresh: prints no credential"
printf 'KEYFACTOR_HOSTNAME=command.127.0.0.1.nip.io\nKEYFACTOR_AUTH_CLIENT_ID=old-id\n' > "$T/env.refresh.nospec"; cp "$T/env.refresh.nospec" "$T/env.refresh.nospec.before"; rm -f "$T/kfclab.args"
FAKEKFCLAB_ARGS="$T/kfclab.args" make -C "$DEMOMK" lab-env-refresh KFCLAB="$T/fakekfclab" KEYFACTOR_ENV_FILE="$T/env.refresh.nospec" > "$T/refresh2.out" 2>&1; rc=$?
{ [ $rc -ne 0 ] && [ ! -e "$T/kfclab.args" ] && cmp -s "$T/env.refresh.nospec" "$T/env.refresh.nospec.before"; } && ok "lab-env-refresh: an env file without KFCLAB_SPEC (no spec of its own to fall back on) fails before kfclab runs, file untouched" || bad "lab-env-refresh without a spec: rc=$rc"
FAKEKFCLAB_ARGS="$T/kfclab.args" make -C "$DEMOMK" lab-env-refresh KFCLAB="$T/fakekfclab" KEYFACTOR_ENV_FILE="$T/env.refresh.absent" > "$T/refresh3.out" 2>&1; rc=$?
{ [ $rc -ne 0 ] && [ ! -e "$T/env.refresh.absent" ]; } && ok "lab-env-refresh: a missing env file is not created" || bad "lab-env-refresh created/accepted a missing file: rc=$rc"
# lookups by name instead of IDs
out=$(LABRES_FETCH="$T/fakefetch" make -C "$TFDIR/certificate_authority_demo" -n lab-import-existing KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
echo "$out" | grep -q 'lab-resolve.sh ca "OpenBao PKI" --export CA_ID=Id TF_VAR_logical_name=LogicalName TF_VAR_host_name=HostName TF_VAR_ca_type=CAType' && ok "certificate_authority_demo: the CA is looked up by logical name" || bad "CA demo does not resolve by name: $out"
out=$(LABRES_FETCH="$T/fakefetch" make -C "$TFDIR/certificate_template_demo" -n lab-import-existing KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
echo "$out" | grep -q 'import-existing TEMPLATE_ID=6$' && ok "certificate_template_demo: TEMPLATE_ID is resolved from the short name (6 in this fake lab)" || bad "template demo does not resolve by name: $out"
out=$(LABRES_FETCH="$T/fakefetch" make -C "$TFDIR/certificate_template_demo" -n lab-import-existing TEMPLATE_SHORT_NAME=nonesuch KEYFACTOR_ENV_FILE="$T/envfile" 2>&1); rc=$?
[ $rc -ne 0 ] && echo "$out" | grep -q 'could not resolve the certificate template' && ok "certificate_template_demo: a template that does not exist stops the target" || bad "template demo accepted a missing template: rc=$rc"
out=$(LABRES_FETCH="$T/fakefetch" make -C "$TFDIR/certificate_template_demo" -n lab-import-existing TEMPLATE_ID=99 KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
echo "$out" | grep -q 'import-existing TEMPLATE_ID=99$' && ok "certificate_template_demo: an explicit TEMPLATE_ID skips the lookup" || bad "explicit TEMPLATE_ID ignored"
out=$(LABRES_FETCH="$T/fakefetch" FAKEFETCH_AGENTS="$AGENTS_ONE" make -C "$TFDIR/release_validation_demo" -n lab-plan KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
echo "$out" | grep -q 'lab-resolve.sh agent "\$KFCLAB_AGENT_NAME" --export TF_VAR_agent_identifier=AgentId' && ok "release_validation_demo: the agent is resolved (KFCLAB_AGENT_NAME from the env file, else by capability)" || bad "release demo does not resolve its agent: $out"
out=$(LABRES_FETCH="$T/fakefetch" FAKEFETCH_AGENTS="$AGENTS_TWO" make -C "$TFDIR/release_validation_demo" -n lab-plan AGENT_NAME=uo-primary KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
echo "$out" | grep -q 'lab-resolve.sh agent "uo-primary"' && ok "release_validation_demo: AGENT_NAME on the command line wins" || bad "AGENT_NAME ignored"
sed -n '/variable "agent_identifier"/,/^}/p' "$TFDIR/release_validation_demo/variables.tf" | grep -Eq '^[[:space:]]*default[[:space:]]*=' && bad "agent_identifier has a default again" || ok "release_validation_demo: agent_identifier has no default"

echo "== run.sh: the Command version reaches the lifecycle; a lab that does not answer starts nothing"
cat > "$T/vermake" <<'EOF'
#!/bin/bash
# a lifecycle stand-in: records what the demo's own lab-env-check / keep-awake.sh would see
{ echo "version=${LABPF_COMMAND_VERSION:-}"; echo "awake_pid=${HARNESS_AWAKE_PID:-}"; } > "$VERMAKE_OUT"
[ -z "${VERMAKE_KEEPAWAKE:-}" ] || "$VERMAKE_KEEPAWAKE" true
exit 0
EOF
chmod +x "$T/vermake"
rm -f "$T/vermake.out"
env -u LABPF_COMMAND_VERSION LABPF_VERSION_FETCH="$T/fakever" VERMAKE_OUT="$T/vermake.out" HARNESS_MAKE="$T/vermake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$HERE/run.sh" ver_demo > "$T/out.ver" 2>&1; rc=$?
{ [ $rc -eq 0 ] && grep -qx 'version=26.9.9-fetched' "$T/vermake.out"; } && ok "version: run.sh exports the version it read to the lifecycle (its lab-env-check no longer says unknown)" || bad "version: not passed on, rc=$rc: $(cat "$T/vermake.out" 2>/dev/null)"
jqok "version: ... and the summary records it" "$(ls -t "$T"/logs/ver_demo-*.summary.json | head -1)" '.lab.command_version == "26.9.9-fetched"'
check "version: ... and the printed lab line shows it" grep -q 'version=26.9.9-fetched' "$T/out.ver"
env -u LABPF_COMMAND_VERSION LABPF_VERSION_FETCH="$T/fakever" FAKEVER_NONE=1 VERMAKE_OUT="$T/vermake.out" HARNESS_MAKE="$T/vermake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$HERE/run.sh" ver2_demo > "$T/out.ver2" 2>&1
{ grep -qx 'version=' "$T/vermake.out" && jq -e '.lab.command_version == null' "$(ls -t "$T"/logs/ver2_demo-*.summary.json | head -1)" >/dev/null; } && ok "version: a version nobody could read stays unknown (null), it is not invented" || bad "version: unknown case"
rm -f "$MARK" "$T/results.down"
env FAKEHEALTH_CODE=000 HARNESS_MAKE="$T/markmake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" HARNESS_RESULTS_TXT="$T/results.down" "$HERE/run.sh" down_demo > "$T/out.down" 2>&1; rc=$?
[ $rc -eq 6 ] && grep -q 'lab unreachable' "$T/out.down" && ok "health: run.sh on a lab that does not answer exits 6 with 'lab unreachable'" || bad "health: run.sh rc=$rc"
[ ! -e "$MARK" ] && ok "health: ... and make (so terraform) was never started" || bad "health: make ran against a dead lab"
check "health: ... and LAB_PREFLIGHT_FAIL (lab unreachable) is recorded in the results table" grep -q '^down_demo,LAB_PREFLIGHT_FAIL,lab unreachable' "$T/results.down"
rm -f "$MARK" "$T/harness-results.down"
out=$(env FAKEHEALTH_CODE=000 make -C "$TFDIR" harness DEMOS="stream_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.down" HARNESS_MAKE="$T/markmake" KEYFACTOR_ENV_FILE="$T/envfile" 2>&1); rc=$?
{ [ $rc -ne 0 ] && echo "$out" | grep -q 'lab unreachable' && echo "$out" | grep -q 'NOT RUN'; } && ok "health: make harness on a lab that does not answer is NOT RUN (lab unreachable)" || bad "health: harness rc=$rc"
{ [ ! -e "$MARK" ] && [ ! -e "$T/harness-results.down" ]; } && ok "health: ... no demo started and no results file written" || bad "health: harness started something"
out=$(env FAKEHEALTH_CODE=000 make -C "$TFDIR" lab-preflight KEYFACTOR_ENV_FILE="$T/envfile" 2>&1); rc=$?
{ [ $rc -ne 0 ] && echo "$out" | grep -q 'lab unreachable'; } && ok "health: make lab-preflight checks it too" || bad "health: lab-preflight target rc=$rc"
out=$(make -C "$TFDIR" -n certificate_collection_demo-lifecycle KEYFACTOR_ENV_FILE="$T/envfile" 2>&1)
make -C "$TFDIR/certificate_collection_demo" -n lab-env-check KEYFACTOR_ENV_FILE="$T/envfile" 2>&1 | grep -q 'lab-preflight.sh --env-file .* --check-health' && ok "health: every demo's lab-env-check asks too" || bad "health: lab-env-check does not pass --check-health"

echo "== keeping the machine awake: caffeinate -i -s -m -w <pid> (the command, the OS and the sleep log are stubbed)"
KA=$HERE/keep-awake.sh
dry() { ( . "$HERE/lib/common.sh"; MAKEFLAGS="$1"; harness_is_dry_run ); }
for f in n kn "n -- A=1" " -n " "--just-print" "-k --dry-run"; do dry "$f" && ok "dry-run detection: MAKEFLAGS='$f' is a dry run" || bad "dry-run detection missed MAKEFLAGS='$f'"; done
for f in "" k "s -- DEMOS=a" "w" "DEMOS=a" "KEYFACTOR_ENV_FILE=/x/envfile PROVIDER_MODE=dev" "--no-print-directory"; do dry "$f" && bad "dry-run detection: MAKEFLAGS='$f' is NOT a dry run (a variable value with an n in it was read as the n flag)" || ok "dry-run detection: MAKEFLAGS='$f' is a real run"; done
rm -f "$T/caff.log" "$T/ka.pid"
FAKECAFF_LOG="$T/caff.log" "$KA" bash -c 'echo $$ > "$0"; sleep 0.8' "$T/ka.pid"; rc=$?
{ [ $rc -eq 0 ] && [ "$(cat "$T/caff.log" 2>/dev/null)" = "-i -s -m -w $(cat "$T/ka.pid")" ]; } && ok "keep-awake: runs caffeinate -i -s -m -w <the command's own pid> (the wrapper becomes the command, so the pid is the run's)" || bad "keep-awake: caffeinate args: '$(cat "$T/caff.log" 2>/dev/null)' vs pid $(cat "$T/ka.pid" 2>/dev/null)"
FAKECAFF_LOG="$T/caff.log" "$KA" bash -c 'exit 7'; [ $? -eq 7 ] && ok "keep-awake: the command's exit code is passed through" || bad "keep-awake: exit code lost"
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do pgrep -f "$T/fakecaff" >/dev/null 2>&1 || break; sleep 0.3; done
pgrep -f "$T/fakecaff" >/dev/null 2>&1 && bad "keep-awake: caffeinate outlived the command it waits on" || ok "keep-awake: caffeinate is gone once the command ends (-w)"
rm -f "$T/caff.log"; HARNESS_NO_CAFFEINATE=1 FAKECAFF_LOG="$T/caff.log" "$KA" true; rc=$?; sleep 0.3
{ [ $rc -eq 0 ] && [ ! -e "$T/caff.log" ]; } && ok "keep-awake: HARNESS_NO_CAFFEINATE=1 opts out (the command still runs)" || bad "keep-awake: opt-out ignored"
HARNESS_CAFFEINATE="$T/no-such-caffeinate" "$KA" bash -c 'exit 5'; [ $? -eq 5 ] && ok "keep-awake: without caffeinate (not macOS) the command runs unchanged" || bad "keep-awake: broke where there is no caffeinate"
rm -f "$T/caff.log"; MAKEFLAGS=n FAKECAFF_LOG="$T/caff.log" "$KA" true; sleep 0.3
[ ! -e "$T/caff.log" ] && ok "keep-awake: under make -n nothing is started" || bad "keep-awake: started under a dry run"
rm -f "$T/caff.log"; HARNESS_AWAKE_PID=$$ FAKECAFF_LOG="$T/caff.log" "$KA" true; sleep 0.3
[ ! -e "$T/caff.log" ] && ok "keep-awake: a parent's live caffeinate (HARNESS_AWAKE_PID) is inherited, not stacked" || bad "keep-awake: started a second caffeinate"
rm -f "$T/caff.log"; HARNESS_AWAKE_PID=999999 FAKECAFF_LOG="$T/caff.log" "$KA" true; sleep 0.3
[ "$(wc -l < "$T/caff.log" 2>/dev/null | tr -d ' ')" = "1" ] && ok "keep-awake: a dead HARNESS_AWAKE_PID is not trusted (a new caffeinate starts)" || bad "keep-awake: trusted a dead pid"
"$KA" > /dev/null 2>&1; [ $? -eq 2 ] && ok "keep-awake: no command is a usage error" || bad "keep-awake: no-command exit"
# run.sh: one caffeinate for the run, shared (inherited) by the lifecycle's own keep-awake.sh; recorded in the summary
rm -f "$T/caff.log" "$T/vermake.out"
FAKECAFF_LOG="$T/caff.log" VERMAKE_OUT="$T/vermake.out" VERMAKE_KEEPAWAKE="$KA" HARNESS_MAKE="$T/vermake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$HERE/run.sh" awake_demo > "$T/out.awake" 2>&1; sleep 0.4
{ [ "$(wc -l < "$T/caff.log" | tr -d ' ')" = "1" ] && grep -Eq '^-i -s -m -w [0-9]+$' "$T/caff.log"; } && ok "run.sh: holds exactly one caffeinate -i -s -m -w <pid> for the run (the lifecycle's keep-awake.sh shares it)" || bad "run.sh: caffeinate log: $(cat "$T/caff.log" 2>/dev/null)"
AJ=$(ls -t "$T"/logs/awake_demo-*.summary.json | head -1)
jqok "run.sh: summary.json records keep_awake (caffeinate, with its pid)" "$AJ" '.keep_awake.mode == "caffeinate" and (.keep_awake.caffeinate_pid | type) == "number"'
check "run.sh: ... and the lifecycle saw that same pid in HARNESS_AWAKE_PID" bash -c "[ \"\$(sed -n 's/^awake_pid=//p' '$T/vermake.out')\" = \"\$(jq -r .keep_awake.caffeinate_pid '$AJ')\" ]"
check "run.sh: the printed summary says how the machine was kept awake" grep -q '^keep-awake: caffeinate; system sleep: none during the run$' "$T/out.awake"
rm -f "$T/caff.log"; HARNESS_NO_CAFFEINATE=1 FAKECAFF_LOG="$T/caff.log" VERMAKE_OUT="$T/vermake.out" HARNESS_MAKE="$T/vermake" HARNESS_MODE=dev KEYFACTOR_ENV_FILE="$T/envfile" "$HERE/run.sh" noawake_demo > "$T/out.noawake" 2>&1; sleep 0.3
{ [ ! -e "$T/caff.log" ] && jq -e '.keep_awake.mode == "disabled" and .keep_awake.caffeinate_pid == null' "$(ls -t "$T"/logs/noawake_demo-*.summary.json | head -1)" >/dev/null; } && ok "run.sh: HARNESS_NO_CAFFEINATE=1 opts out and the summary says disabled" || bad "run.sh: opt-out"
# make harness: one caffeinate for the whole run, and the sleep line for the whole run
rm -f "$T/caff.log"
out=$(FAKECAFF_LOG="$T/caff.log" VERMAKE_OUT="$T/vermake.out" VERMAKE_KEEPAWAKE="$KA" make -C "$TFDIR" harness DEMOS="hawake_demo" PROVIDER_MODE=dev RESULTS_FILE="$T/harness-results.awake" HARNESS_MAKE="$T/vermake" KEYFACTOR_ENV_FILE="$T/envfile" 2>&1); rc=$?; sleep 0.4
{ [ $rc -eq 0 ] && [ "$(wc -l < "$T/caff.log" | tr -d ' ')" = "1" ]; } && ok "make harness: holds one caffeinate for the whole run (run.sh and the lifecycle inherit it)" || bad "make harness: caffeinate log: $(cat "$T/caff.log" 2>/dev/null) rc=$rc"
jqok "make harness: the demos' summaries say inherited" "$(ls -t "$T"/logs/hawake_demo-*.summary.json | head -1)" '.keep_awake.mode == "inherited"'
echo "$out" | grep -q '^Keep-awake: caffeinate; system sleep: none during the run$' && ok "make harness: the summary block records the sleep check for the whole run" || bad "make harness: no Keep-awake line: $(echo "$out" | grep -i 'keep-awake')"
make -C "$TFDIR" -n certificate_collection_demo-lifecycle KEYFACTOR_ENV_FILE="$T/envfile" 2>&1 | grep -q 'harness/keep-awake.sh .*/harness/with-lock.sh certificate_collection_demo' && ok "<demo>-lifecycle runs under keep-awake.sh (a lifecycle started by hand is covered too)" || bad "<demo>-lifecycle is not wrapped"

echo "== sleep-check.sh: sleeps between start and end from pmset -g log (the log is a fixture; TZ=UTC)"
SC=$HERE/sleep-check.sh
E0=1796000000
ts() { TZ=UTC date -r "$1" '+%Y-%m-%d %H:%M:%S' 2>/dev/null || TZ=UTC date -d "@$1" '+%Y-%m-%d %H:%M:%S'; }
{
  printf '%s +0000 Sleep   \tEntering Sleep state due to Idle Sleep\n' "$(ts $((E0 - 100)))"
  printf '%s +0000 Sleep   \tEntering Sleep state due to Idle Sleep\n' "$(ts $((E0 + 600)))"
  printf '%s +0000 Wake    \tWake from Normal Sleep [CDNVA]\n' "$(ts $((E0 + 900)))"
  printf '%s +0000 DarkWake\tDarkWake from Normal Sleep [CDNVA]\n' "$(ts $((E0 + 905)))"
  printf '%s +0000 Assertions\tPID 123 Created PreventUserIdleSystemSleep\n' "$(ts $((E0 + 1000)))"
  printf '%s +0000 Clamshell Sleep\tEntering Sleep state due to Clamshell Sleep\n' "$(ts $((E0 + 2000)))"
  printf '%s +0000 Sleep   \tEntering Sleep state due to Idle Sleep\n' "$(ts $((E0 + 4000)))"
} > "$T/pmset.slept"
sc() { env TZ=UTC FAKEPMSET_FILE="${PMSET_FILE:-$T/pmset.slept}" "$@" > "$T/sc.out" 2>&1; scrc=$?; }
sc "$SC" "$E0" $((E0 + 3600))
{ [ $scrc -eq 0 ] && jq -e --arg f "$(ts $((E0 + 600)))" --arg l "$(ts $((E0 + 2000)))" '.result == "slept" and .events == 2 and .first == $f and .last == $l' "$T/sc.out" >/dev/null; } && ok "sleep-check: counts the Sleep and Clamshell Sleep events inside the window (not before, not after, not Wake/DarkWake/Assertions)" || bad "sleep-check: slept case: $(cat "$T/sc.out")"
sc "$SC" $((E0 + 2500)) $((E0 + 3500))
jqok "sleep-check: a window with no sleep in it is none (0 events)" "$T/sc.out" '.result == "none" and .events == 0 and .first == null'
sc "$SC" --text "$E0" $((E0 + 3600))
check "sleep-check: --text says SLEPT 2 time(s) and why it matters" grep -q '^system sleep: SLEPT 2 time(s) during the run (first .*, last .*); connection resets and timeouts in its log may be the sleep.s doing$' "$T/sc.out"
sc "$SC" --text $((E0 + 2500)) $((E0 + 3500))
check "sleep-check: --text for no sleep" grep -qx 'system sleep: none during the run' "$T/sc.out"
: > "$T/pmset.empty"
PMSET_FILE="$T/pmset.empty" sc "$SC" "$E0" $((E0 + 3600))
jqok "sleep-check: a log with no timestamped entries is unknown, not none" "$T/sc.out" '.result == "unknown" and .events == null and (.reason | test("no timestamped entries"))'
sc env HARNESS_PMSET="$T/no-such-pmset" "$SC" "$E0" $((E0 + 3600))
jqok "sleep-check: no pmset is unknown" "$T/sc.out" '.result == "unknown" and (.reason | test("not found"))'
printf '#!/bin/bash\nexit 1\n' > "$T/failpmset"; chmod +x "$T/failpmset"
sc env HARNESS_PMSET="$T/failpmset" "$SC" "$E0" $((E0 + 3600))
jqok "sleep-check: a pmset that fails is unknown" "$T/sc.out" '.result == "unknown" and (.reason | test("failed"))'
printf '#!/bin/bash\necho Linux\n' > "$T/fakeuname"; chmod +x "$T/fakeuname"
env -u HARNESS_PMSET HARNESS_UNAME="$T/fakeuname" "$SC" "$E0" $((E0 + 3600)) > "$T/sc.out" 2>&1
jqok "sleep-check: not on macOS is unknown (pmset is never called)" "$T/sc.out" '.result == "unknown" and .reason == "not macOS"'
env -u HARNESS_PMSET HARNESS_UNAME="$T/fakeuname" "$SC" --text "$E0" $((E0 + 3600)) > "$T/sc.out" 2>&1
check "sleep-check: --text for unknown says why" grep -qx 'system sleep: unknown (not macOS)' "$T/sc.out"
"$SC" abc 5 > /dev/null 2>&1; [ $? -eq 2 ] && ok "sleep-check: a non-numeric window is a usage error" || bad "sleep-check: bad window accepted"
"$SC" 5 > /dev/null 2>&1; [ $? -eq 2 ] && ok "sleep-check: a missing end is a usage error" || bad "sleep-check: missing end accepted"
# run.sh records it
run green.log 0 sleepy_demo FAKE_SLEEP=1 FAKEPMSET_NOW_SLEEPS=2 > "$T/out.sleepy" 2>&1; rc=$?
SJ2=$(ls -t "$T"/logs/sleepy_demo-*.summary.json | head -1)
jqok "run.sh: a run that slept records it in summary.json (2 events) and keeps its status" "$SJ2" '.system_sleep.result == "slept" and .system_sleep.events == 2 and .status == "PASS" and .exit_code == 0'
check "run.sh: ... and the printed summary says SLEPT, so a reset in the log is read with that in mind" grep -q '^keep-awake: caffeinate; system sleep: SLEPT 2 time(s) during the run' "$T/out.sleepy"
jqok "run.sh: ... and the results line carries it" "$T/results.jsonl" 'select(.demo == null or .demo != null) | select(.system_sleep == "slept") | .system_sleep_events == 2'
run green.log 0 steady_demo > "$T/out.steady" 2>&1
jqok "run.sh: a run that did not sleep records none" "$(ls -t "$T"/logs/steady_demo-*.summary.json | head -1)" '.system_sleep.result == "none" and .system_sleep.events == 0'

echo "== batches: which demos may run at the same time (harness/isolation.txt, plan-batches.sh, make harness-batches)"
PB=$HERE/plan-batches.sh
cat > "$T/iso.txt" <<'EOF'
# test isolation file
heavy_demo     exclusive  -      heavy reason text
tpl_a_demo     group      tpl    tpl reason text
tpl_b_demo     group      tpl    tpl reason text
multi_demo     group      tpl    multi reason in tpl
multi_demo     group      other  multi reason in other
other_demo     group      other  other reason text
EOF
iso() { ( . "$HERE/lib/isolation.sh"; HARNESS_ISOLATION_FILE="$T/iso.txt" "$@" ); }
iso iso_conflict heavy_demo plain_demo && ok "isolation: an exclusive demo conflicts with any other" || bad "isolation: exclusive vs plain"
iso iso_conflict plain_demo heavy_demo && ok "isolation: ... in both directions" || bad "isolation: plain vs exclusive"
iso iso_conflict tpl_a_demo tpl_b_demo && ok "isolation: two demos of one group conflict" || bad "isolation: same group"
iso iso_conflict tpl_a_demo plain_demo && bad "isolation: a grouped demo conflicts with an unrelated one" || ok "isolation: demos of no common group do not conflict"
iso iso_conflict tpl_a_demo tpl_a_demo && bad "isolation: a demo conflicts with itself" || ok "isolation: a demo never conflicts with itself"
iso iso_conflict multi_demo other_demo && iso iso_conflict multi_demo tpl_a_demo && ok "isolation: a demo in two groups conflicts through either" || bad "isolation: second group ignored"
iso iso_conflict other_demo tpl_a_demo && bad "isolation: different groups conflict" || ok "isolation: different groups do not conflict"
[ "$(iso iso_why tpl_a_demo tpl_b_demo)" = "tpl_a_demo and tpl_b_demo share group tpl: tpl reason text" ] && ok "isolation: iso_why says which group and why" || bad "isolation: iso_why: $(iso iso_why tpl_a_demo tpl_b_demo)"
[ "$(iso iso_why plain_demo heavy_demo short)" = "heavy_demo runs alone" ] && ok "isolation: ... and the short form leaves the reason out" || bad "isolation: iso_why short"
exp=$'harness batches: 8 demo(s) in 4 batch(es) of up to 3 (DEMOS order kept)\nbatch 1: d1 d2\n  note: closed before heavy_demo (heavy_demo runs alone)\nbatch 2: heavy_demo\n  note: heavy_demo runs alone: heavy reason text\nbatch 3: d3 tpl_a_demo\n  note: closed before tpl_b_demo (tpl_a_demo and tpl_b_demo share group tpl)\nbatch 4: tpl_b_demo d4 d5'
got=$("$PB" --isolation "$T/iso.txt" -- d1 d2 heavy_demo d3 tpl_a_demo tpl_b_demo d4 d5 2>&1)
[ "$got" = "$exp" ] && ok "plan: strict order; an exclusive demo is alone; a group conflict closes the batch (with the reason)" || bad "plan: strict layout" "$got"
exp=$'harness batches: 8 demo(s) in 4 batch(es) of up to 3 (packed tightly: --fill)\nbatch 1: d1 d2 d3\nbatch 2: heavy_demo\n  note: heavy_demo runs alone: heavy reason text\nbatch 3: tpl_a_demo d4 d5\nbatch 4: tpl_b_demo'
got=$("$PB" --fill --isolation "$T/iso.txt" -- d1 d2 heavy_demo d3 tpl_a_demo tpl_b_demo d4 d5 2>&1)
[ "$got" = "$exp" ] && ok "plan --fill: later demos fill free slots; conflicts are still never together" || bad "plan: fill layout" "$got"
[ "$("$PB" --isolation "$T/iso.txt" --batch 3 -- d1 d2 heavy_demo d3 tpl_a_demo tpl_b_demo d4 d5)" = "d3 tpl_a_demo" ] && ok "plan --batch N prints only that batch's demos, on one line" || bad "plan: --batch"
[ "$("$PB" --isolation "$T/iso.txt" --size 2 -- d1 d2 d3 d4 d5 | grep -c '^batch ')" = "3" ] && ok "plan --size 2 makes batches of two" || bad "plan: --size"
"$PB" --isolation "$T/iso.txt" -- d1 d2 d3 d4 | grep -q '^batch 2: d4$' && ok "plan: with no constraint involved the batches are plain chunks of three" || bad "plan: plain chunks"
"$PB" --size 0 -- a > /dev/null 2>&1; [ $? -eq 2 ] && ok "plan: --size 0 is a usage error" || bad "plan: --size 0"
"$PB" --isolation "$T/iso.txt" --batch 9 -- a b > /dev/null 2>&1; [ $? -eq 2 ] && ok "plan: a batch that does not exist is an error" || bad "plan: --batch 9"
"$PB" --isolation "$T/iso.txt" > /dev/null 2>&1; [ $? -eq 2 ] && ok "plan: no demos is a usage error" || bad "plan: no demos"
"$PB" --isolation "$T/no-such-file" -- a > /dev/null 2>&1; [ $? -eq 2 ] && ok "plan: an unreadable isolation file is an error, not 'no constraints'" || bad "plan: missing isolation file"
# the real plan: every demo once, in DEMOS order, no batch over 3, nothing that conflicts together
DEMO_LIST=$(make -C "$TFDIR" -pn 2>/dev/null | sed -n 's/^DEMOS := //p' | head -1)
make -C "$TFDIR" -s harness-batches > "$T/batches.out" 2>&1; rc=$?
flat=$(sed -n 's/^batch [0-9]*: //p' "$T/batches.out" | tr '\n' ' ' | sed 's/ $//')
{ [ $rc -eq 0 ] && [ -n "$DEMO_LIST" ] && [ "$flat" = "$DEMO_LIST" ]; } && ok "make harness-batches: every demo exactly once, in DEMOS order" || bad "harness-batches: order/coverage" "$(head -c 600 "$T/batches.out")"
over=$(sed -n 's/^batch [0-9]*: //p' "$T/batches.out" | awk 'NF > 3' | head -1)
[ -z "$over" ] && ok "make harness-batches: no batch holds more than 3 demos" || bad "harness-batches: oversize batch: $over"
clash=""
while read -r line; do
  set -- $line
  for a in "$@"; do for b in "$@"; do
    [ "$a" = "$b" ] && continue
    if ( . "$HERE/lib/isolation.sh"; iso_conflict "$a" "$b" ); then clash="$clash $a+$b"; fi
  done; done
done < <(sed -n 's/^batch [0-9]*: //p' "$T/batches.out")
[ -z "$clash" ] && ok "make harness-batches: no two demos that conflict share a batch (harness/isolation.txt)" || bad "harness-batches: conflicting demos together:$clash"
for lone in certificate_pfx_demo ca_schedule_demo; do
  grep -qx "batch [0-9]*: $lone" "$T/batches.out" && ok "make harness-batches: $lone runs alone" || bad "harness-batches: $lone is not alone"
done
tb=$(grep -n '^batch [0-9]*:.*template_role_binding_demo' "$T/batches.out" | head -1 | cut -d: -f1); tc=$(grep -n '^batch [0-9]*:.*certificate_template_demo' "$T/batches.out" | head -1 | cut -d: -f1)
{ [ -n "$tb" ] && [ -n "$tc" ] && [ "$tb" != "$tc" ]; } && ok "make harness-batches: certificate_template_demo and template_role_binding_demo are in different batches" || bad "harness-batches: the two template demos share a batch"
[ "$(make -C "$TFDIR" -s harness-batches BATCH=2)" = "$(sed -n 's/^batch 2: //p' "$T/batches.out")" ] && ok "make harness-batches BATCH=2 prints just that batch" || bad "harness-batches: BATCH="
make -C "$TFDIR" -s harness-batches BATCH_SIZE=2 | sed -n 's/^batch [0-9]*: //p' | awk 'NF > 2 { bad = 1 } END { exit bad }' && ok "make harness-batches BATCH_SIZE=2" || bad "harness-batches: BATCH_SIZE"
fill=$(make -C "$TFDIR" -s harness-batches BATCH_FILL=1 | sed -n 's/^batch [0-9]*: //p' | tr ' ' '\n' | sort | tr '\n' ' ')
want=$(echo "$DEMO_LIST" | tr ' ' '\n' | sort | tr '\n' ' ')
[ "$fill" = "$want" ] && ok "make harness-batches BATCH_FILL=1 still places every demo exactly once" || bad "harness-batches: BATCH_FILL"
env -u KEYFACTOR_ENV_FILE make -C "$TFDIR" -s harness-batches > /dev/null 2>&1 && ok "make harness-batches needs no lab (no KEYFACTOR_ENV_FILE)" || bad "harness-batches wants a lab"
# every demo named in isolation.txt exists
for d in $(awk '$0 !~ /^[[:space:]]*(#|$)/ { print $1 }' "$HERE/isolation.txt" | sort -u); do
  { [ -d "$TFDIR/$d" ] && echo " $DEMO_LIST " | grep -q " $d "; } && ok "isolation.txt: $d is a demo in DEMOS" || bad "isolation.txt names $d, which is not a demo in DEMOS"
done

echo "== with-lock.sh: a demo refuses to start next to one it conflicts with (exit 75)"
L2=$T/locks2
wl() { env KF_HARNESS_LOCK_DIR="$L2" HARNESS_ISOLATION_FILE="$T/iso.txt" "$@"; }
wl "$HERE/with-lock.sh" heavy_demo sleep 3 &
hpid=$!
sleep 0.7
wl "$HERE/with-lock.sh" plain_demo true > "$T/iso.out" 2> "$T/iso.err"; rc=$?
[ $rc -eq 75 ] && ok "isolation lock: an unrelated demo is refused while an exclusive demo runs (75)" || bad "isolation lock: exit $rc, want 75"
check "isolation lock: ... naming the running demo, its pid and the reason" bash -c "grep -q 'HARNESS-ISOLATION: plain_demo must not run' '$T/iso.err' && grep -q 'heavy_demo is running (pid [0-9]*, worktree' '$T/iso.err' && grep -q 'heavy_demo runs alone: heavy reason text' '$T/iso.err'"
check "isolation lock: ... and points at make harness-batches" grep -q 'harness-batches' "$T/iso.err"
[ ! -e "$L2/plain_demo.lock" ] && ok "isolation lock: the refused demo gave its own lock back" || bad "isolation lock: lock left behind"
wl HARNESS_NO_ISOLATION=1 "$HERE/with-lock.sh" plain_demo true > /dev/null 2>&1 && ok "isolation lock: HARNESS_NO_ISOLATION=1 skips the check" || bad "isolation lock: bypass failed"
wl "$HERE/with-lock.sh" heavy_demo true > /dev/null 2>&1; rc=$?
[ $rc -eq 75 ] && ok "isolation lock: the same demo is still refused by the per-demo lock" || bad "isolation lock: same demo rc=$rc"
wait $hpid
wl "$HERE/with-lock.sh" plain_demo true > /dev/null 2>&1 && ok "isolation lock: once the exclusive demo is done the other starts" || bad "isolation lock: still refused after the exclusive demo ended"
wl "$HERE/with-lock.sh" tpl_a_demo sleep 3 &
apid=$!
sleep 0.7
wl "$HERE/with-lock.sh" tpl_b_demo true > /dev/null 2> "$T/iso.err"; rc=$?
{ [ $rc -eq 75 ] && grep -q 'tpl_a_demo and tpl_b_demo share group tpl' "$T/iso.err"; } && ok "isolation lock: a demo of the same group is refused (75), saying which group" || bad "isolation lock: group rc=$rc"
wl "$HERE/with-lock.sh" plain_demo true > /dev/null 2>&1 && ok "isolation lock: a demo of no common group is not blocked" || bad "isolation lock: unrelated demo blocked by a group member"
wl "$HERE/with-lock.sh" heavy_demo true > /dev/null 2>&1; rc=$?
[ $rc -eq 75 ] && ok "isolation lock: an exclusive demo will not start while anything else runs" || bad "isolation lock: exclusive started next to a running demo, rc=$rc"
wait $apid
mkdir -p "$L2/heavy_demo.lock"; printf 'pid=999999\nworktree=/gone\n' > "$L2/heavy_demo.lock/owner"
wl "$HERE/with-lock.sh" plain_demo true > /dev/null 2>&1 && ok "isolation lock: a conflicting demo whose pid is dead is ignored" || bad "isolation lock: a dead run blocked a start"
rm -rf "$L2/heavy_demo.lock"
HARNESS_NO_LOCK=1 wl "$HERE/with-lock.sh" plain_demo true > /dev/null 2>&1 && ok "isolation lock: HARNESS_NO_LOCK=1 still bypasses everything" || bad "isolation lock: NO_LOCK"

echo "== enrollment_pattern_demo: the default certificate owner role (D1), checked read-only, not InstanceAdmin"
EPD=$TFDIR/enrollment_pattern_demo
sed -n '/variable "owner_role_name"/,/^}/p' "$EPD/variables.tf" | grep -Eq '^[[:space:]]*default[[:space:]]*=[[:space:]]*"Administrator"' && ok "owner_role_name defaults to Administrator (InstanceAdmin has ownership disabled on Command 26)" || bad "owner_role_name default is not Administrator"
out=$(make -C "$EPD" -n lab-plan KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)
echo "$out" | grep -q 'TF_VAR_owner_role_name="Administrator"' && ok "lab targets export TF_VAR_owner_role_name=OWNER_ROLE (Administrator)" || bad "owner role not exported to lab targets"
out=$(make -C "$EPD" -n lab-plan OWNER_ROLE=Auditors KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)
echo "$out" | grep -q 'TF_VAR_owner_role_name="Auditors"' && ok "OWNER_ROLE=<role> on the command line wins" || bad "OWNER_ROLE override ignored"
out=$(make -C "$EPD" -n lab-owner-role-check KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)
echo "$out" | grep -q 'lab-resolve.sh role "Administrator" --field Id' && ok "lab-owner-role-check resolves the owner role by name (read-only)" || bad "lab-owner-role-check: $out"
make -C "$EPD" -n lifecycle KEYFACTOR_ENV_FILE=/x/lab.env 2>&1 | grep -n 'lab-resolve.sh role\|apply -auto-approve' | head -2 | sed -n '1p' | grep -q 'lab-resolve.sh role' && ok "lifecycle checks the owner role before the first apply" || bad "lifecycle does not check the owner role first"
# lab-update: tries OWNER_ROLE_ALT; where Command refuses it, warns and carries on with the owner unchanged (make is a fake; no lab, no terraform)
cat > "$T/fakeapply" <<'EOF'
#!/bin/bash
echo "$1 owner=${TF_VAR_owner_role_name:-<unset>}" >> "$FAKEAPPLY_LOG"
echo "$1 spare=${TF_VAR_binding_use_spare_role:-<unset>}" >> "$FAKEAPPLY_LOG.binding"
if [ "$1" = apply ] && [ -n "${FAKEAPPLY_REJECT:-}" ] && [ "${TF_VAR_owner_role_name:-}" = "$FAKEAPPLY_REJECT" ]; then echo "Error: 0xA011000F: Role has Certificate Ownership disabled"; exit 2; fi
if [ "$1" = apply ] && [ -n "${FAKEAPPLY_BOOM:-}" ]; then echo "Error: something else broke"; exit 2; fi
echo "fake $1 ok"
EOF
chmod +x "$T/fakeapply"
lu() { rm -f "$T/apply.log" "$T/apply.log.binding"; env FAKEAPPLY_LOG="$T/apply.log" "$@" make -C "$EPD" lab-update LAB_ENV='true &&' MAKE="$T/fakeapply" SUFFIX=_T KEYFACTOR_ENV_FILE=/x/lab.env > "$T/lu.out" 2>&1; lurc=$?; }
lu FAKEAPPLY_REJECT=
{ [ $lurc -eq 0 ] && [ "$(sed -n 1,2p "$T/apply.log" | tr '\n' ';')" = "apply owner=InstanceAdmin;plan owner=InstanceAdmin;" ] && ! grep -q WARNING "$T/lu.out"; } && ok "lab-update: switches the owner to OWNER_ROLE_ALT (InstanceAdmin) and plans with it when the lab allows it" || bad "lab-update: allowed case rc=$lurc: $(tr '\n' ';' < "$T/apply.log")"
{ [ $lurc -eq 0 ] && [ "$(sed -n 1,4p "$T/apply.log.binding" | tr '\n' ';')" = "apply spare=true;plan spare=true;apply spare=<unset>;plan spare=<unset>;" ]; } && ok "lab-update: switches the role binding to the demo's own spare role for the update and back for the revert" || bad "lab-update: binding switch rc=$lurc: $(tr '\n' ';' < "$T/apply.log.binding" 2>/dev/null)"
# the spare role is created by the demo, not looked up in the lab (Command 26 has only InstanceAdmin and Administrator)
{ ! grep -nE 'Security/Roles|lab-spare-role|spare_role\.txt' "$EPD/GNUmakefile" > "$T/spare.grep"; } && ok "enrollment_pattern_demo: no lab lookup of a spare role is left in the GNUmakefile" || bad "enrollment_pattern_demo: a spare role lookup is still there: $(head -3 "$T/spare.grep")"
{ grep -Eq '^resource "keyfactor_role" "spare"' "$EPD/main.tf" && grep -Eq 'role_name[[:space:]]*=[[:space:]]*keyfactor_role\.spare\.name' "$EPD/main.tf" && grep -q 'TF_VAR_second_binding_use_spare_role=true' "$EPD/GNUmakefile"; } && ok "enrollment_pattern_demo: creates keyfactor_role.spare and binds it as the second binding" || bad "enrollment_pattern_demo: spare role resource or its second binding missing"
{ sed -n '/variable "binding_use_spare_role"/,/^}/p' "$EPD/variables.tf" | grep -Eq 'default[[:space:]]*=[[:space:]]*false' && sed -n '/variable "second_binding_use_spare_role"/,/^}/p' "$EPD/variables.tf" | grep -Eq 'default[[:space:]]*=[[:space:]]*false'; } && ok "enrollment_pattern_demo: both spare-role switches default to false (a bare apply binds only the default role)" || bad "enrollment_pattern_demo: spare-role switch defaults are not false"
out=$(make -C "$EPD" -n import-all SUFFIX=_T KEYFACTOR_ENV_FILE=/x/lab.env 2>&1)
{ echo "$out" | grep -q '_export_ids.py keyfactor_role name' && echo "$out" | grep -q 'import-pairs.sh --type keyfactor_role '; } && ok "enrollment_pattern_demo: import-all re-imports the spare role by name" || bad "enrollment_pattern_demo: import-all does not import the spare role: $(echo "$out" | head -5)"
lu FAKEAPPLY_REJECT=InstanceAdmin
{ [ $lurc -eq 0 ] && [ "$(sed -n 1,3p "$T/apply.log" | tr '\n' ';')" = "apply owner=InstanceAdmin;apply owner=Administrator;plan owner=Administrator;" ]; } && ok "lab-update: Command refuses InstanceAdmin as owner -> applies and plans again with the owner unchanged (Administrator)" || bad "lab-update: refusal fallback rc=$lurc: $(tr '\n' ';' < "$T/apply.log")"
{ grep -q "^WARNING: 'InstanceAdmin' cannot own certificates on this lab" "$T/lu.out" && grep -q 'NOT exercised on this lab' "$T/lu.out"; } && ok "lab-update: ... and says loudly that the owner change was not exercised" || bad "lab-update: no warning: $(grep -c WARNING "$T/lu.out")"
lu FAKEAPPLY_BOOM=1
{ [ $lurc -ne 0 ] && [ "$(grep -c '^apply' "$T/apply.log")" = "1" ]; } && ok "lab-update: any other apply failure fails the target and is not retried" || bad "lab-update: other failure rc=$lurc: $(tr '\n' ';' < "$T/apply.log")"
lu FAKEAPPLY_REJECT=InstanceAdmin OWNER_ROLE_ALT=
{ [ $lurc -eq 0 ] && [ "$(sed -n 1,2p "$T/apply.log" | tr '\n' ';')" = "apply owner=Administrator;plan owner=Administrator;" ] && ! grep -q WARNING "$T/lu.out"; } && ok "lab-update: OWNER_ROLE_ALT= (empty) skips the owner change without trying another role" || bad "lab-update: empty ALT rc=$lurc: $(tr '\n' ';' < "$T/apply.log")"

# PROVIDER_MODE=release (fetch/verify/assert against fakes, the make wiring, classification, deps-check)
# shellcheck disable=SC1091
. "$HERE/test-release.sh"

# the published-deps checks (verify-published-deps.sh, testint-rc.sh) against throwaway modules built the right and the wrong ways
echo "== verify-published-deps.sh / testint-rc.sh (scripts/published-deps-selftest.sh: throwaway modules, a file:// proxy, no network)"
PD_SELFTEST=$(dirname "$TFDIR")/scripts/published-deps-selftest.sh
if [ -x "$PD_SELFTEST" ]; then
  "$PD_SELFTEST" > "$T/pdself.out" 2>&1; pdrc=$?
  while IFS= read -r l; do
    case $l in
      "ok   - "*)   pass=$((pass + 1)) ;;
      "FAIL - "*)   fail=$((fail + 1)) ;;
      "skip - "*)   skip=$((skip + 1)) ;;
    esac
  done < "$T/pdself.out"
  grep -E '^(ok|FAIL|skip) ' "$T/pdself.out" | sed 's/^/  | /' | grep -E 'FAIL|skip' || true
  echo "  published-deps-selftest: $(grep -c '^ok   - ' "$T/pdself.out") ok, $(grep -c '^FAIL - ' "$T/pdself.out") failed, $(grep -c '^skip - ' "$T/pdself.out") skipped (exit $pdrc)"
  [ "$pdrc" -eq 0 ] || grep -q '^FAIL - ' "$T/pdself.out" || bad "published-deps-selftest exited $pdrc without a FAIL line: $(tail -3 "$T/pdself.out")"
else
  bad "scripts/published-deps-selftest.sh is missing"
fi

echo
[ "$skip" -eq 0 ] || echo "skipped: $skip (see the skip lines above)"
echo "passed: $pass  failed: $fail"
[ "$fail" -eq 0 ]
