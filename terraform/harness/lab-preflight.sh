#!/bin/bash
# lab-preflight.sh -- "which lab is this, and is it ONE lab?" Fails closed, before any terraform.
#
# The lab env file is the single source of lab identity. It must declare (see ../lab-env.example):
#   KEYFACTOR_HOSTNAME     Command host (and the usual OAuth credentials)
#   KFCLAB_KUBECONFIG      kubeconfig of the lab's Kubernetes cluster (absolute path, or ~/ unquoted)
#   KFCLAB_KUBE_CONTEXT    context inside that kubeconfig
#   KFCLAB_SPEC            kfclab spec file of the lab (used by lab-env-refresh and the probes)
#   KFCLAB_LAB_NAME        (optional) short label for reports; defaults to KFCLAB_KUBE_CONTEXT
#
# There is deliberately NO default env file: with KEYFACTOR_ENV_FILE unset (and no --env-file) this
# script refuses to run. The checks, in order, each stop the run with a message and a non-zero exit:
#   1. the env file is given explicitly and readable;
#   2. it declares the four required keys (read from the file only: keys already exported in the
#      caller's shell are ignored, so a stale export cannot satisfy the check);
#   3. the kubeconfig and the spec exist, and the kube context exists in that kubeconfig;
#   4. KEYFACTOR_HOSTNAME and the context's API server resolve to a common IP address. Command on
#      127.0.0.1 with kube on 10.0.0.25 is two different labs and stops the run.
# Nothing here changes the lab. With --with-version it additionally makes ONE authenticated GET
# (/Status/Endpoints) to read the x-keyfactor-product-version header; a failure there is not fatal.
#
# Usage:
#   lab-preflight.sh [--env-file FILE] [--json OUT] [--quiet] [--with-version]
#     --env-file FILE   lab env file (default: $KEYFACTOR_ENV_FILE)
#     --json OUT        write the resolved identity (kf-lab-identity/v1, mode 600) to OUT
#     --quiet           print nothing on success
#     --with-version    fetch the Command version (skipped when LABPF_COMMAND_VERSION is set)
#
# Exit codes: 0 ok; 2 not configured (no env file, missing key/file, unknown context);
#             3 DIFFERENT LABS (Command and kube resolve to different addresses);
#             4 cannot check (kubectl missing, a host does not resolve).
#
# Test seams (never needed in normal use; they replace a provider, they do not skip a check):
#   LABPF_RESOLVER         executable: `$LABPF_RESOLVER <host>` prints that host's IPs, one per line
#   LABPF_KUBECTL          kubectl replacement (default: kubectl)
#   LABPF_COMMAND_VERSION  Command version to record instead of asking the API
set -u

envfile=${KEYFACTOR_ENV_FILE:-}
json_out=""
quiet=0
with_version=0
while [ $# -gt 0 ]; do
  case $1 in
    --env-file) envfile=${2-}; shift 2 || { echo "lab-preflight: --env-file needs a value" >&2; exit 2; } ;;
    --json) json_out=${2-}; shift 2 || { echo "lab-preflight: --json needs a value" >&2; exit 2; } ;;
    --quiet) quiet=1; shift ;;
    --with-version) with_version=1; shift ;;
    -h|--help) sed -n '2,/^set -u/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "lab-preflight: unknown argument: $1" >&2; exit 2 ;;
  esac
done

die() { # die <exit code> <message...>
  local rc=$1; shift
  echo "lab-preflight: FAIL: $*" >&2
  exit "$rc"
}

# ---- 1. an explicit, readable env file ---------------------------------------------------------
if [ -z "$envfile" ]; then
  die 2 "no lab selected. KEYFACTOR_ENV_FILE is not set and there is deliberately no default lab.
  Name the env file of the lab you mean to run against, for example:
      make <target> KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
  and declare the lab's identity in it (KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT, KFCLAB_SPEC): see terraform/lab-env.example."
fi
case $envfile in "~/"*) envfile=$HOME/${envfile#"~/"} ;; esac
[ -r "$envfile" ] || die 2 "env file $envfile does not exist or is not readable."
command -v jq >/dev/null 2>&1 || die 4 "jq is required."

# ---- 2. the identity keys, read from the file alone ---------------------------------------------
ident=$(
  unset KEYFACTOR_HOSTNAME KFCLAB_KUBECONFIG KFCLAB_KUBE_CONTEXT KFCLAB_SPEC KFCLAB_LAB_NAME
  set +e; set -a; . "$envfile" >/dev/null 2>&1; set +a
  jq -n --arg host "${KEYFACTOR_HOSTNAME:-}" --arg kc "${KFCLAB_KUBECONFIG:-}" --arg ctx "${KFCLAB_KUBE_CONTEXT:-}" \
        --arg spec "${KFCLAB_SPEC:-}" --arg name "${KFCLAB_LAB_NAME:-}" \
        '{host:$host, kubeconfig:$kc, context:$ctx, spec:$spec, name:$name}'
) || die 2 "could not read $envfile."
host=$(jq -r .host <<<"$ident")
kubeconfig=$(jq -r .kubeconfig <<<"$ident")
context=$(jq -r .context <<<"$ident")
spec=$(jq -r .spec <<<"$ident")
label=$(jq -r .name <<<"$ident")

missing=""
[ -n "$host" ] || missing="$missing KEYFACTOR_HOSTNAME"
[ -n "$kubeconfig" ] || missing="$missing KFCLAB_KUBECONFIG"
[ -n "$context" ] || missing="$missing KFCLAB_KUBE_CONTEXT"
[ -n "$spec" ] || missing="$missing KFCLAB_SPEC"
if [ -n "$missing" ]; then
  die 2 "$envfile does not declare:$missing
  The env file is the single source of the lab's identity: every key above must be set IN that file
  (see terraform/lab-env.example). A value exported in your shell does not count."
fi
for kv in "KFCLAB_KUBECONFIG=$kubeconfig" "KFCLAB_SPEC=$spec"; do
  case ${kv#*=} in
    "~"*) die 2 "${kv%%=*}=${kv#*=} in $envfile starts with a literal '~'. Write it unquoted (${kv%%=*}=~/...) so the shell expands it when the file is sourced, or use \$HOME/..." ;;
  esac
done
[ -n "$label" ] || label=$context

# ---- 3. files and the kube context ---------------------------------------------------------------
[ -r "$kubeconfig" ] || die 2 "KFCLAB_KUBECONFIG=$kubeconfig (from $envfile) does not exist or is not readable."
[ -r "$spec" ] || die 2 "KFCLAB_SPEC=$spec (from $envfile) does not exist or is not readable."
kubectl_bin=${LABPF_KUBECTL:-kubectl}
command -v "$kubectl_bin" >/dev/null 2>&1 || die 4 "kubectl is required to check the kube context ($kubectl_bin not found)."
contexts=$("$kubectl_bin" --kubeconfig "$kubeconfig" config get-contexts -o name 2>/dev/null) \
  || die 2 "kubectl could not read $kubeconfig (KFCLAB_KUBECONFIG in $envfile)."
if ! grep -qxF -- "$context" <<<"$contexts"; then
  die 2 "kube context '$context' (KFCLAB_KUBE_CONTEXT in $envfile) is not in $kubeconfig. Contexts there: $(tr '\n' ' ' <<<"$contexts")"
fi
kube_server=$("$kubectl_bin" --kubeconfig "$kubeconfig" config view --minify --context "$context" -o 'jsonpath={.clusters[0].cluster.server}' 2>/dev/null)
[ -n "$kube_server" ] || die 2 "context '$context' in $kubeconfig has no cluster server URL."

# ---- 4. same lab: Command and the kube API server resolve to a common address -------------------
host_of() { # <host[:port] | scheme://[user@]host[:port][/path]> -> bare host
  local h=$1
  h=${h#*://}; h=${h%%/*}; h=${h##*@}
  case $h in
    \[*) h=${h#\[}; h=${h%%\]*} ;;
    *:*:*) ;;                      # bare IPv6 literal
    *) h=${h%%:*} ;;
  esac
  printf '%s' "$h" | tr 'A-Z' 'a-z'
}
is_ipv4() { [[ $1 =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]] && [ "${BASH_REMATCH[1]}" -le 255 ] && [ "${BASH_REMATCH[2]}" -le 255 ] && [ "${BASH_REMATCH[3]}" -le 255 ] && [ "${BASH_REMATCH[4]}" -le 255 ]; }
resolve_ips() { # <bare host> -> IPs, one per line
  local h=$1 ip
  # Names that carry their own address are read, never looked up: literal addresses, localhost, and
  # nip.io / sslip.io names. Only then is DNS (or the LABPF_RESOLVER seam) asked.
  if [ "$h" = localhost ]; then echo 127.0.0.1; return; fi
  if is_ipv4 "$h" || [[ $h == *:* ]]; then echo "$h"; return; fi
  # (127.0.0.1.nip.io, command.10.0.0.25.nip.io, command-10-0-0-25.nip.io: the name is the address)
  if [[ $h =~ (^|[.-])([0-9]{1,3}(\.[0-9]{1,3}){3})\.(nip|sslip)\.io$ ]]; then ip=${BASH_REMATCH[2]}; is_ipv4 "$ip" && { echo "$ip"; return; }; fi
  if [[ $h =~ (^|[.-])([0-9]{1,3}(-[0-9]{1,3}){3})\.(nip|sslip)\.io$ ]]; then ip=${BASH_REMATCH[2]//-/.}; is_ipv4 "$ip" && { echo "$ip"; return; }; fi
  if [ -n "${LABPF_RESOLVER:-}" ]; then "$LABPF_RESOLVER" "$h"; return; fi
  perl -MSocket=getaddrinfo,getnameinfo,SOCK_STREAM,NI_NUMERICHOST,NIx_NOSERV -e '
    my ($err, @res) = getaddrinfo($ARGV[0], "", { socktype => SOCK_STREAM });
    exit 0 if $err;
    my %s;
    for my $r (@res) { my ($e, $ip) = getnameinfo($r->{addr}, NI_NUMERICHOST, NIx_NOSERV); next if $e; $ip =~ s/%.*//; $s{$ip} = 1; }
    print "$_\n" for sort keys %s;' "$h" 2>/dev/null
}
norm_ip() { # all loopback forms are one address; IPv4-mapped IPv6 is its IPv4 address
  local ip
  ip=$(printf '%s' "$1" | tr 'A-Z' 'a-z')
  case $ip in
    127.*|::1) echo 127.0.0.1 ;;
    ::ffff:*) echo "${ip#::ffff:}" ;;
    *) echo "$ip" ;;
  esac
}
ips_of() { # <bare host> -> normalized, de-duplicated IPs, one per line
  local line
  resolve_ips "$1" | while IFS= read -r line; do [ -n "$line" ] && norm_ip "$line"; done | sort -u
}

joinl() { printf '%s' "$1" | tr '\n' ' ' | sed 's/ $//'; }
command_host=$(host_of "$host")
kube_host=$(host_of "$kube_server")
[ -n "$command_host" ] && [ -n "$kube_host" ] || die 4 "could not extract a host from KEYFACTOR_HOSTNAME=$host or the kube server $kube_server."
command_ips=$(ips_of "$command_host")
kube_ips=$(ips_of "$kube_host")
[ -n "$command_ips" ] || die 4 "KEYFACTOR_HOSTNAME=$host (from $envfile) does not resolve to an address, so it cannot be matched to the kube cluster. Fix DNS / the hostname."
[ -n "$kube_ips" ] || die 4 "the kube API server $kube_server (context '$context' in $kubeconfig) does not resolve to an address, so it cannot be matched to Command."
same=""
while IFS= read -r a; do
  grep -qxF -- "$a" <<<"$kube_ips" && same=$a
done <<<"$command_ips"
if [ -z "$same" ]; then
  die 3 "DIFFERENT LABS. Command and Kubernetes in $envfile are not the same host:
  Command  KEYFACTOR_HOSTNAME=$host -> $(joinl "$command_ips")
  Kube     context '$context' in $kubeconfig, API server $kube_server -> $(joinl "$kube_ips")
  Anything this run creates in Kubernetes would land on a different lab than the Command objects.
  Fix KFCLAB_KUBECONFIG / KFCLAB_KUBE_CONTEXT in $envfile, or use the env file of the lab you meant."
fi

# ---- optional: Command version (one authenticated GET; never fatal) ---------------------------------
version=${LABPF_COMMAND_VERSION:-}
if [ -z "$version" ] && [ "$with_version" = 1 ]; then
  version=$(
    unset KEYFACTOR_HOSTNAME KEYFACTOR_AUTH_TOKEN_URL KEYFACTOR_AUTH_CLIENT_ID KEYFACTOR_AUTH_CLIENT_SECRET KEYFACTOR_API_PATH KEYFACTOR_SKIP_VERIFY KEYFACTOR_CA_CERT
    set +e; set -a; . "$envfile" >/dev/null 2>&1; set +a
    umask 077
    tls=(); [ "${KEYFACTOR_SKIP_VERIFY:-}" = true ] && tls+=(-k); [ -n "${KEYFACTOR_CA_CERT:-}" ] && tls+=(--cacert "$KEYFACTOR_CA_CERT")
    cfg=$(mktemp "${TMPDIR:-/tmp}/lab-preflight.XXXXXX"); hdr=$(mktemp "${TMPDIR:-/tmp}/lab-preflight.XXXXXX"); trap 'rm -f "$cfg" "$hdr"' EXIT
    printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "${KEYFACTOR_AUTH_CLIENT_ID:-}" "${KEYFACTOR_AUTH_CLIENT_SECRET:-}" > "$cfg"
    tok=$(curl -s --max-time 15 ${tls[@]+"${tls[@]}"} -X POST "${KEYFACTOR_AUTH_TOKEN_URL:-}" -K "$cfg" 2>/dev/null | jq -r '.access_token // empty' 2>/dev/null)
    [ -n "$tok" ] || exit 0
    printf 'header = "Authorization: Bearer %s"\n' "$tok" > "$cfg"
    curl -s --max-time 15 ${tls[@]+"${tls[@]}"} -o /dev/null -D "$hdr" -K "$cfg" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" \
      "https://${KEYFACTOR_HOSTNAME}/${KEYFACTOR_API_PATH:-KeyfactorAPI}/Status/Endpoints" 2>/dev/null
    tr -d '\r' < "$hdr" | awk -F': *' 'tolower($1)=="x-keyfactor-product-version" {print $2; exit}'
  )
fi

# ---- identity -----------------------------------------------------------------------------------
cips=$(jq -Rn '[inputs | select(length > 0)]' <<<"$command_ips")
kips=$(jq -Rn '[inputs | select(length > 0)]' <<<"$kube_ips")
identity=$(jq -n --arg label "$label" --arg env "$envfile" --arg host "$command_host" --argjson cips "$cips" --arg ver "$version" \
  --arg ks "$kube_server" --arg kh "$kube_host" --argjson kips "$kips" --arg ctx "$context" --arg kc "$kubeconfig" --arg spec "$spec" --arg same "$same" \
  '{schema:"kf-lab-identity/v1", label:$label, env_file:$env, command_host:$host, command_ips:$cips,
    command_version:(if $ver == "" then null else $ver end),
    kube_server:$ks, kube_host:$kh, kube_ips:$kips, kube_context:$ctx, kubeconfig:$kc, spec:$spec,
    same_host:true, common_ip:$same}')
if [ -n "$json_out" ]; then
  ( umask 077; printf '%s\n' "$identity" > "$json_out" ) || die 2 "could not write $json_out."
fi
if [ "$quiet" != 1 ]; then
  echo "LAB $label: command=$command_host ($(tr '\n' ',' <<<"$command_ips" | sed 's/,$//')) version=${version:-unknown}; kube=$kube_server context=$context; same host $same"
fi
exit 0
