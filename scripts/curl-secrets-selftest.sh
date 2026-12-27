#!/bin/sh
# curl-secrets-selftest.sh: prove that no make target or script puts a credential on a curl command line.
#
# An argument of a curl command line is visible to every local user in `ps`, so the OAuth client secret and the
# bearer token must reach curl another way (a curl config on stdin, or a mode-600 config file). Two checks, both
# offline (no lab, no network; hosts are *.invalid and curl is a stub):
#
#   1. static: no make file or script writes `client_secret=$VAR` or `Authorization: Bearer $VAR` into a command.
#      The safe spellings use printf formats (`client_secret=%s`, `Bearer %s`) and are not matched.
#   2. dynamic: real api-* targets of the root GNUmakefile run against a stub curl that records every argument it is
#      given. The stub must see a client secret and a token that were handed to it on stdin and in a config file
#      (so the targets really did authenticate) and must never see either in its arguments. The config file must be
#      mode 600 and gone once the target has finished.
#   3. host check: scripts/token-url-host-check.sh accepts only the lab's own token host (or an allowlisted one), over
#      https, for the targets that send the client secret to a token URL read from a Command CA record.
#
# Usage: scripts/curl-secrets-selftest.sh      (or: make curl-secrets-selftest)
# ROOT=<dir> checks another tree (a copy of the repository root) instead of the one this script is in.

set -u

ROOT=${ROOT:-$(cd "$(dirname "$0")/.." && pwd)}
cd "$ROOT" || { echo "curl-secrets-selftest: cannot cd to $ROOT" >&2; exit 2; }

fail=0
note() { printf '%s\n' "$*"; }
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }

# ---------------------------------------------------------------------------------------------------------------
# 1. static
# ---------------------------------------------------------------------------------------------------------------
files=$(find GNUmakefile terraform scripts githooks -type f \( -name GNUmakefile -o -name '*.mk' -o -name '*.sh' -o -name '*.pl' -o -name '*.pm' \) \
	! -path '*/fixtures/*' ! -path '*/.terraform/*' ! -name curl-secrets-selftest.sh 2>/dev/null | sort)
[ -n "$files" ] || { echo "curl-secrets-selftest: found no files to scan under $ROOT" >&2; exit 2; }

# shellcheck disable=SC2086
hits=$(grep -nE 'client_secret=\$|Authorization: *Bearer *\$' $files 2>/dev/null | cut -c1-200)
if [ -n "$hits" ]; then
	bad "a credential is expanded into a command (use KF_API_TOKEN / KF_CURL_AUTH or a printf | curl -K - config):"
	printf '%s\n' "$hits" >&2
else
	note "static: ok ($(printf '%s\n' "$files" | wc -l | tr -d ' ') files scanned)"
fi

# ---------------------------------------------------------------------------------------------------------------
# 2. dynamic
# ---------------------------------------------------------------------------------------------------------------
work=$(mktemp -d "${TMPDIR:-/tmp}/curl-secrets-selftest.XXXXXX") || exit 2
trap 'rm -rf "$work"' EXIT

SECRET=SENTINEL-CLIENT-SECRET-4f9a7c
TOKEN_VALUE=SENTINEL-BEARER-TOKEN-b21d85

mkdir "$work/bin"
cat > "$work/bin/curl" <<'STUB'
#!/bin/sh
# stub curl: record every argument, answer the token request, never touch the network.
{ printf 'ARGV:'; for a in "$@"; do printf ' [%s]' "$a"; done; printf '\n'; } >> "$STUB_ARGV_LOG"
prev=""; url=""; headers=""; outfile=""; wfmt=""
for a in "$@"; do
	[ "$a" = "-i" ] && headers=1
	[ "$prev" = "-o" ] && outfile="$a"
	[ "$prev" = "-w" ] && wfmt=1
	if [ "$prev" = "-K" ]; then
		if [ "$a" = "-" ]; then
			cat >> "$STUB_STDIN_LOG"
		else
			{ printf 'MODE %s\n' "$(ls -ld "$a" | cut -c1-10)"; cat "$a"; } >> "$STUB_CFG_LOG"
			printf '%s\n' "$a" >> "$STUB_CFG_PATHS"
		fi
	fi
	case "$a" in https://*) url="$a" ;; esac
	prev="$a"
done
[ -n "$headers" ] && printf 'HTTP/1.1 200 OK\nAllow: GET\n\n'
case "$url" in
	*/token) body=$(printf '{"access_token":"%s"}' "$STUB_TOKEN") ;;
	*/CertificateAuthority/*) body=${STUB_CA_JSON:-'{}'} ;;
	*) body='{}' ;;
esac
if [ -n "$outfile" ]; then printf '%s' "$body" > "$outfile"; else printf '%s' "$body"; fi
[ -n "$wfmt" ] && printf '200'
exit 0
STUB
chmod +x "$work/bin/curl"

cat > "$work/lab.env" <<ENVFILE
export KEYFACTOR_HOSTNAME=lab.invalid
export KEYFACTOR_AUTH_TOKEN_URL=https://auth.invalid/token
export KEYFACTOR_AUTH_CLIENT_ID=selftest-client
export KEYFACTOR_AUTH_CLIENT_SECRET=$SECRET
export KEYFACTOR_GATEWAY_HOST_ALLOWLIST=gw.invalid
ENVFILE

# target + arguments. They cover an inline token request, a token request from the shared enrollment block, a bearer
# header used from a shell function, and two curl calls in one recipe line.
run_target() {
	name=$1; shift
	: > "$work/argv.log"; : > "$work/stdin.log"; : > "$work/cfg.log"; : > "$work/cfg.paths"
	if ! STUB_ARGV_LOG="$work/argv.log" STUB_STDIN_LOG="$work/stdin.log" STUB_CFG_LOG="$work/cfg.log" STUB_CFG_PATHS="$work/cfg.paths" \
		STUB_TOKEN="$TOKEN_VALUE" PATH="$work/bin:$PATH" \
		make --no-print-directory "$name" KEYFACTOR_ENV_FILE="$work/lab.env" "$@" > "$work/out.log" 2>&1; then
		bad "$name: make failed (see below)"; sed 's/^/    /' "$work/out.log" | head -20 >&2; return
	fi
	if grep -qF -e "$SECRET" "$work/argv.log"; then bad "$name: the client secret is on a curl command line"; return; fi
	if grep -qF -e "$TOKEN_VALUE" "$work/argv.log"; then bad "$name: the bearer token is on a curl command line"; return; fi
	if grep -qF -e "$SECRET" -e "$TOKEN_VALUE" "$work/out.log"; then bad "$name: a credential reached the output"; return; fi
	# The targets must really have authenticated: the secret arrives on stdin, the token in a config file.
	if ! grep -qF -e "$SECRET" "$work/stdin.log"; then bad "$name: the token request did not carry the client secret on stdin"; return; fi
	if ! grep -qF -e "$TOKEN_VALUE" "$work/cfg.log"; then bad "$name: the API request did not carry the bearer token in a config file"; return; fi
	if grep -v '^MODE -rw-------$' "$work/cfg.log" | grep -q '^MODE '; then bad "$name: the bearer config file is not mode 600"; return; fi
	while IFS= read -r p; do
		[ -e "$p" ] && { bad "$name: the bearer config file $p was left behind"; return; }
	done < "$work/cfg.paths"
	note "dynamic: ok  $name"
}

run_target api-list-applications
run_target api-get-cert-store STORE_ID=00000000-0000-0000-0000-000000000000
run_target api-check-cert-key CERT_ID=1
run_target api-options-application APP_ID=1
run_target api-list-stores-without-schedule
run_target api-enroll-pfx-rsa-2048

# api-ca-gateway-trust sends the lab's client secret to the TokenURL of a CA record: only to the lab's own token
# host (scripts/token-url-host-check.sh), never to one the record names.
export STUB_CA_JSON='{"HostName":"https://gw.invalid","TokenURL":"https://AUTH.invalid./realms/lab/token","Scope":"s"}'
run_target api-ca-gateway-trust CA_ID=1
export STUB_CA_JSON='{"HostName":"https://gw.invalid","TokenURL":"https://auth.invalid@evil.invalid/token","Scope":"s"}'
: > "$work/argv.log"
if STUB_ARGV_LOG="$work/argv.log" STUB_STDIN_LOG="$work/stdin.log" STUB_CFG_LOG="$work/cfg.log" STUB_CFG_PATHS="$work/cfg.paths" \
	STUB_TOKEN="$TOKEN_VALUE" PATH="$work/bin:$PATH" \
	make --no-print-directory api-ca-gateway-trust CA_ID=1 KEYFACTOR_ENV_FILE="$work/lab.env" > "$work/out.log" 2>&1; then
	bad "api-ca-gateway-trust: ran with a CA TokenURL on a foreign host"
elif grep -q 'evil\.invalid' "$work/argv.log"; then
	bad "api-ca-gateway-trust: contacted the foreign token host"
elif grep -qF -e "$SECRET" "$work/out.log"; then
	bad "api-ca-gateway-trust: a credential reached the output"
elif ! grep -q "is not the lab's token host" "$work/out.log"; then
	bad "api-ca-gateway-trust: failed, but not by the host check:"; sed 's/^/    /' "$work/out.log" | head -10 >&2
else
	note "dynamic: ok  api-ca-gateway-trust refuses a foreign TokenURL"
fi
unset STUB_CA_JSON

# api-ca-gateway-trust with a CA Scope that holds a line break, a double quote and a space: it reaches the token
# request URL-encoded, on the one line of the request's curl config.
export STUB_CA_JSON='{"HostName":"https://gw.invalid","TokenURL":"https://auth.invalid/token","Scope":"a\nb\"c d"}'
run_target api-ca-gateway-trust CA_ID=1
if ! grep -qF 'scope=a%0Ab%22c%20d"' "$work/stdin.log"; then
	bad "api-ca-gateway-trust: the CA Scope is not URL-encoded in the token request"
elif grep -q '^b' "$work/stdin.log"; then
	bad "api-ca-gateway-trust: the CA Scope is not on one line of the token request"
else
	note "dynamic: ok  api-ca-gateway-trust encodes the CA Scope"
fi
unset STUB_CA_JSON

# api-ca-gateway-trust uses a CA HostName only over https and on a host of KEYFACTOR_GATEWAY_HOST_ALLOWLIST.
gateway_refused() {
	label=$1 hostname=$2
	export STUB_CA_JSON="{\"HostName\":\"$hostname\",\"TokenURL\":\"https://auth.invalid/token\",\"Scope\":\"s\"}"
	: > "$work/argv.log"; : > "$work/stdin.log"
	if STUB_ARGV_LOG="$work/argv.log" STUB_STDIN_LOG="$work/stdin.log" STUB_CFG_LOG="$work/cfg.log" STUB_CFG_PATHS="$work/cfg.paths" \
		STUB_TOKEN="$TOKEN_VALUE" PATH="$work/bin:$PATH" \
		make --no-print-directory api-ca-gateway-trust CA_ID=1 KEYFACTOR_ENV_FILE="$work/lab.env" > "$work/out.log" 2>&1; then
		bad "api-ca-gateway-trust: ran with $label"
	elif grep -q 'other\.invalid' "$work/argv.log"; then
		bad "api-ca-gateway-trust: contacted the gateway of $label"
	elif grep -q 'grant_type=client_credentials.*scope=s"' "$work/stdin.log"; then
		bad "api-ca-gateway-trust: requested a token for $label"
	elif grep -qF -e "$SECRET" "$work/out.log"; then
		bad "api-ca-gateway-trust: a credential reached the output"
	elif ! grep -q "KEYFACTOR_GATEWAY_HOST_ALLOWLIST\|not an https URL" "$work/out.log"; then
		bad "api-ca-gateway-trust: failed, but not by the gateway check:"; sed 's/^/    /' "$work/out.log" | head -10 >&2
	else
		note "dynamic: ok  api-ca-gateway-trust refuses $label"
	fi
	unset STUB_CA_JSON
}
gateway_refused "a HostName not in the allowlist" 'https://other.invalid'
gateway_refused "an http HostName" 'http://gw.invalid'
gateway_refused "a HostName with userinfo" 'https://gw.invalid@other.invalid'

# ---------------------------------------------------------------------------------------------------------------
# 3. token URL host check (scripts/token-url-host-check.sh), offline
# ---------------------------------------------------------------------------------------------------------------
host_case() {
	want=$1 url=$2 allow=$3
	if KEYFACTOR_AUTH_TOKEN_URL=https://Auth.Lab.invalid:8443/realms/lab/protocol/openid-connect/token \
		KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST="$allow" scripts/token-url-host-check.sh "$url" 2>/dev/null; then got=accept; else got=refuse; fi
	[ "$got" = "$want" ] || bad "token-url-host-check: expected $want for '$url' (allowlist '$allow'), got $got"
}
host_case accept 'https://auth.lab.invalid/realms/other/token' ''
host_case accept 'https://AUTH.LAB.INVALID.:443/t' ''
host_case accept 'https://gw.invalid/t' 'x.invalid, GW.invalid'
host_case refuse 'https://evil.invalid/t' ''
host_case refuse 'https://auth.lab.invalid@evil.invalid/t' ''
host_case refuse 'https://auth.lab.invalid.evil.invalid/t' ''
host_case refuse 'https://evil.invalid#@auth.lab.invalid/t' ''
host_case refuse 'https://evil.invalid?q=@auth.lab.invalid/t' ''
host_case refuse 'https://evil.invalid\@auth.lab.invalid/t' ''
host_case refuse 'http://auth.lab.invalid/t' ''
host_case refuse 'null' ''
host_case refuse '' ''
host_case refuse 'https://evil.invalid/t' 'auth.lab.invalid'
if KEYFACTOR_AUTH_TOKEN_URL= scripts/token-url-host-check.sh https://auth.lab.invalid/t 2>/dev/null; then
	bad "token-url-host-check: accepted with KEYFACTOR_AUTH_TOKEN_URL unset"
fi
# Both callers must keep the check.
grep -q 'token-url-host-check.sh "$$TOK"' GNUmakefile || bad "api-ca-gateway-trust no longer runs token-url-host-check.sh"
grep -q 'token-url-host-check.sh "$$LIVE_TOK"' terraform/ca_secret_probe/GNUmakefile || bad "ca_secret_probe live_env no longer runs token-url-host-check.sh"

# Gateway URLs (--gateway): https, and a host of KEYFACTOR_GATEWAY_HOST_ALLOWLIST; no default host.
gw_case() {
	want=$1 url=$2 allow=$3
	if KEYFACTOR_AUTH_TOKEN_URL=https://gw.invalid/t KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST=gw.invalid \
		KEYFACTOR_GATEWAY_HOST_ALLOWLIST="$allow" scripts/token-url-host-check.sh --gateway "$url" 2>/dev/null; then got=accept; else got=refuse; fi
	[ "$got" = "$want" ] || bad "token-url-host-check --gateway: expected $want for '$url' (allowlist '$allow'), got $got"
}
gw_case accept 'https://gw.invalid' 'gw.invalid'
gw_case accept 'https://GW.invalid.:8443/AnyGateway' 'x.invalid, gw.invalid'
gw_case refuse 'https://gw.invalid' ''
gw_case refuse 'http://gw.invalid' 'gw.invalid'
gw_case refuse 'https://other.invalid' 'gw.invalid'
gw_case refuse 'https://gw.invalid@other.invalid' 'gw.invalid'
gw_case refuse 'https://other.invalid#@gw.invalid' 'gw.invalid'
gw_case refuse 'https://gw.invalid.other.invalid' 'gw.invalid'
gw_case refuse 'https://other.invalid\@gw.invalid' 'gw.invalid'
gw_case refuse 'null' 'gw.invalid'
gw_case refuse '' 'gw.invalid'
gw_case refuse 'https://other.invalid' '*'
grep -q 'token-url-host-check.sh --gateway "$$GWHOST"' GNUmakefile || bad "api-ca-gateway-trust no longer runs the gateway check"
grep -q 'token-url-host-check.sh --gateway "$$LIVE_HOST"' terraform/ca_secret_probe/GNUmakefile || bad "ca_secret_probe live_env no longer runs the gateway check"
[ "$fail" -eq 0 ] && note "host-check: ok"

if [ "$fail" -ne 0 ]; then
	echo "curl-secrets-selftest: FAIL" >&2
	exit 1
fi
echo "curl-secrets-selftest: PASS"
