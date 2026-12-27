#!/bin/sh
# token-url-host-check.sh: refuse to send the lab's OAuth client secret to a token URL that is not the lab's own.
#
# Usage: scripts/token-url-host-check.sh <token URL>
#        scripts/token-url-host-check.sh --gateway <gateway URL>
#
# Some lab targets read a token URL from a Command record (a CA's TokenURL) and send the env file's
# KEYFACTOR_AUTH_CLIENT_SECRET to it. Whoever can edit that record could otherwise point it at a host they control
# and collect the secret. This exits 0 only when the URL is https and its host equals the host of
# KEYFACTOR_AUTH_TOKEN_URL (from the env file), or is listed in KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST (also from the
# env file; hosts separated by spaces or commas). Hosts compare case-insensitively, without port or trailing dot.
# Prints nothing on success and one line on stderr on refusal; never prints a credential.
#
# With --gateway the URL is a CA gateway URL read from a Command record (a CA's HostName): it must be https and its
# host must be listed in KEYFACTOR_GATEWAY_HOST_ALLOWLIST (from the env file; hosts separated by spaces or commas).
# There is no default host, so an empty list refuses every gateway URL.

set -u
set -f

die() { printf 'token-url-host-check: refusing: %s\n' "$*" >&2; exit 1; }

# url_host <url>: print the lower-cased host of an https URL, or fail.
url_host() {
	u=$1
	case "$u" in
		*[[:space:][:cntrl:]\\]*) return 1 ;;
	esac
	scheme=$(printf '%s' "${u%%://*}" | tr '[:upper:]' '[:lower:]')
	[ "$scheme" = "https" ] || return 1
	rest=${u#*://}
	[ "$rest" != "$u" ] || return 1
	authority=${rest%%[/?#]*}
	host=${authority##*@}
	case "$host" in
		\[*\]*) host=${host%%]*}]; ;;
		*) host=${host%%:*} ;;
	esac
	host=$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')
	host=${host%.}
	[ -n "$host" ] || return 1
	printf '%s\n' "$host"
}

# in_list <host> <list>: succeed when host is one of the space- or comma-separated hosts of list.
in_list() {
	for h in $(printf '%s' "$2" | tr ',' ' '); do
		h=$(printf '%s' "$h" | tr '[:upper:]' '[:lower:]')
		h=${h%.}
		[ -n "$h" ] && [ "$1" = "$h" ] && return 0
	done
	return 1
}

if [ $# -eq 2 ] && [ "$1" = "--gateway" ]; then
	url=$2
	[ -n "$url" ] && [ "$url" != "null" ] || die "the gateway URL is empty"
	got=$(url_host "$url") || die "the gateway URL is not an https URL with a plain host"
	in_list "$got" "${KEYFACTOR_GATEWAY_HOST_ALLOWLIST:-}" && exit 0
	die "gateway host '$got' is not in KEYFACTOR_GATEWAY_HOST_ALLOWLIST (env file)"
fi

[ $# -eq 1 ] || { echo "Usage: $0 <token URL> | --gateway <gateway URL>" >&2; exit 2; }
url=$1
[ -n "$url" ] && [ "$url" != "null" ] || die "the token URL is empty"
[ -n "${KEYFACTOR_AUTH_TOKEN_URL:-}" ] || die "KEYFACTOR_AUTH_TOKEN_URL is not set (source the env file first)"

want=$(url_host "$KEYFACTOR_AUTH_TOKEN_URL") || die "KEYFACTOR_AUTH_TOKEN_URL is not an https URL with a host"
got=$(url_host "$url") || die "the token URL is not an https URL with a plain host"

[ "$got" = "$want" ] && exit 0
in_list "$got" "${KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST:-}" && exit 0
die "token URL host '$got' is not the lab's token host '$want' nor in KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST; the client secret is not sent"
