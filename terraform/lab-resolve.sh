#!/bin/bash
# lab-resolve.sh -- resolve a lab object by NAME at run time and verify it, instead of hard-coding its ID.
#
# Object IDs differ from lab to lab (CA 2 here is CA 1 there), so a demo that imports "CA 2" or
# "template 6" quietly imports a different object, or none, on another lab. The demos name the object;
# this script asks the Command API of the lab the env file points at, requires exactly one match, and
# hands back its ID. Read-only: GETs only.
#
# Usage (run with the lab env file already sourced: KEYFACTOR_HOSTNAME and the KEYFACTOR_AUTH_* values):
#   lab-resolve.sh ca       <logical name>   [--field F | --export VAR=F ...]
#   lab-resolve.sh template <short name>     [--field F | --export VAR=F ...]
#   lab-resolve.sh agent    [client machine] [--field F | --export VAR=F ...]
#   lab-resolve.sh role     <role name>      [--field F | --export VAR=F ...]
#
#   (no option)       print the matched object as one line of JSON
#   --field F         print only that field's value (e.g. --field Id)
#   --export VAR=F    print `export VAR=<value of F>` lines (shell-quoted) for `eval "$(...)"`
#
# What is matched and returned:
#   ca        GET /CertificateAuthority; LogicalName equals the name.       Id LogicalName HostName CAType
#   template  GET /Templates; TemplateName or CommonName equals the name.   Id CommonName TemplateName
#   agent     GET /Agents. With a name: ClientMachine equals it (any case). Without: the single approved
#             (Status 2) agent that has a K8S capability; none, or more than one, is an error that lists
#             them. Either way the agent must be approved and K8S-capable.  AgentId ClientMachine Status
#   role      GET /Security/Roles?pq.queryString=name -eq "<name>"; Name equals it (any case) and the role is
#             enabled and valid (a response that does not carry those flags, as v2 does not, passes).
#             Id Name Enabled Valid. It does NOT say whether the role may own certificates: the Command API has no
#             field for that (no role model, in the v1 and v2 swagger or in any recorded response, mentions
#             ownership), so a role that has ownership disabled (InstanceAdmin on Command 26) only shows up when
#             Command rejects it ("0xA011000F Role has Certificate Ownership disabled").
#
# Exit codes: 0 resolved; 1 not found / ambiguous / not eligible (a clear message on stderr);
#             2 usage or no lab credentials in the environment; 3 the API request failed.
#
# Test seam: LABRES_FETCH is an executable; `$LABRES_FETCH <api path>` prints that endpoint's JSON body.
# It replaces the HTTP call only; the matching and verification above still run.
set -u

die() { # die <rc> <message...>
  local rc=$1; shift
  echo "lab-resolve: $*" >&2
  exit "$rc"
}

[ $# -ge 1 ] || die 2 "usage: lab-resolve.sh <ca|template|agent|role> [name] [--field F | --export VAR=F ...]"
kind=$1; shift
name=""
case $kind in
  ca|template|role) [ $# -ge 1 ] && [[ $1 != --* ]] || die 2 "usage: lab-resolve.sh $kind <name> [--field F | --export VAR=F ...]"; name=$1; shift ;;
  agent) if [ $# -ge 1 ] && [[ $1 != --* ]]; then name=$1; shift; fi ;;
  *) die 2 "unknown kind '$kind' (ca, template, agent, role)" ;;
esac
field=""
exports=()
while [ $# -gt 0 ]; do
  case $1 in
    --field) field=${2-}; shift 2 || die 2 "--field needs a value" ;;
    --export)
      shift
      [ $# -ge 1 ] && [[ $1 != --* ]] || die 2 "--export needs VAR=Field arguments"
      while [ $# -gt 0 ] && [[ $1 != --* ]]; do exports+=("$1"); shift; done ;;
    *) die 2 "unknown argument: $1" ;;
  esac
done
command -v jq >/dev/null 2>&1 || die 2 "jq is required."

# --- the one HTTP seam ---------------------------------------------------------------------------
if [ -z "${LABRES_FETCH:-}" ]; then
  [ -n "${KEYFACTOR_HOSTNAME:-}" ] && [ -n "${KEYFACTOR_AUTH_TOKEN_URL:-}" ] && [ -n "${KEYFACTOR_AUTH_CLIENT_ID:-}" ] && [ -n "${KEYFACTOR_AUTH_CLIENT_SECRET:-}" ] \
    || die 2 "no lab credentials in the environment: source the lab env file first (KEYFACTOR_ENV_FILE has no default)."
  umask 077
  kf_cfg=$(mktemp "${TMPDIR:-/tmp}/lab-resolve.XXXXXX") || die 2 "could not create a temp file."
  kf_body=$(mktemp "${TMPDIR:-/tmp}/lab-resolve.XXXXXX") || die 2 "could not create a temp file."
  trap 'rm -f "$kf_cfg" "$kf_body"' EXIT
  kf_tls=()
  [ "${KEYFACTOR_SKIP_VERIFY:-}" = true ] && kf_tls+=(-k)
  [ -n "${KEYFACTOR_CA_CERT:-}" ] && kf_tls+=(--cacert "$KEYFACTOR_CA_CERT")
  kf_token=""
  kf_fetch() { # <api path> -> body on stdout
    local code
    if [ -z "$kf_token" ]; then
      printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "$KEYFACTOR_AUTH_CLIENT_ID" "$KEYFACTOR_AUTH_CLIENT_SECRET" > "$kf_cfg"
      kf_token=$(curl -s --max-time 60 ${kf_tls[@]+"${kf_tls[@]}"} -X POST "$KEYFACTOR_AUTH_TOKEN_URL" -K "$kf_cfg" 2>/dev/null | jq -r '.access_token // empty' 2>/dev/null)
      [ -n "$kf_token" ] || die 3 "could not get an OAuth token from $KEYFACTOR_AUTH_TOKEN_URL (run \`make lab-env-check\`; a stale secret needs \`make lab-env-refresh\`)."
    fi
    printf 'header = "Authorization: Bearer %s"\n' "$kf_token" > "$kf_cfg"
    code=$(curl -s --max-time 120 ${kf_tls[@]+"${kf_tls[@]}"} -K "$kf_cfg" -o "$kf_body" -w '%{http_code}' \
      -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" \
      "https://${KEYFACTOR_HOSTNAME}/${KEYFACTOR_API_PATH:-KeyfactorAPI}$1" 2>/dev/null)
    case $code in 2??) cat "$kf_body" ;; *) die 3 "GET $1 on $KEYFACTOR_HOSTNAME returned HTTP ${code:-none}." ;; esac
  }
else
  kf_fetch() { "$LABRES_FETCH" "$1"; }
fi
where=${KEYFACTOR_HOSTNAME:-the lab}

# --- lookups ------------------------------------------------------------------------------------
case $kind in
  role)
    case $name in *\"*|*\\*) die 2 "a role name with a quote or backslash cannot be looked up: $name" ;; esac
    rq=$(jq -rn --arg n "$name" '"name -eq \"" + $n + "\"" | @uri')
    body=$(kf_fetch "/Security/Roles?pq.queryString=$rq") || exit $?
    jq -e 'type == "array"' <<<"$body" >/dev/null 2>&1 || die 3 "GET /Security/Roles did not return a list."
    all=$(jq -c --arg n "$name" '[.[] | select((.Name // "" | ascii_downcase) == ($n | ascii_downcase))]' <<<"$body")
    if [ "$(jq 'length' <<<"$all")" -eq 1 ]; then
      jq -e '.[0] | .Enabled != false' <<<"$all" >/dev/null || die 1 "security role '$name' on $where is not enabled."
      jq -e '.[0] | .Valid != false' <<<"$all" >/dev/null || die 1 "security role '$name' on $where is not valid."
    fi
    matches=$(jq -c '[.[] | {Id, Name, Enabled, Valid}]' <<<"$all")
    # nothing matched: list the roles that do exist (the filtered answer would be empty)
    if [ "$(jq 'length' <<<"$all")" -eq 0 ]; then body=$(kf_fetch /Security/Roles) || body='[]'; fi
    have=$(jq -r 'if type == "array" then [.[].Name] | map(select(. != null)) | join(", ") else "" end' <<<"$body")
    what="security role named '$name'"
    ;;
  ca)
    body=$(kf_fetch /CertificateAuthority) || exit $?
    jq -e 'type == "array"' <<<"$body" >/dev/null 2>&1 || die 3 "GET /CertificateAuthority did not return a list."
    matches=$(jq -c --arg n "$name" '[.[] | select(.LogicalName == $n) | {Id, LogicalName, HostName, CAType}]' <<<"$body")
    have=$(jq -r '[.[].LogicalName] | map(select(. != null)) | join(", ")' <<<"$body")
    what="certificate authority with logical name '$name'"
    ;;
  template)
    body=$(kf_fetch /Templates) || exit $?
    jq -e 'type == "array"' <<<"$body" >/dev/null 2>&1 || die 3 "GET /Templates did not return a list."
    matches=$(jq -c --arg n "$name" '[.[] | select(.TemplateName == $n or .CommonName == $n) | {Id, CommonName, TemplateName}]' <<<"$body")
    have=$(jq -r '[.[] | .TemplateName, .CommonName] | map(select(. != null)) | unique | join(", ")' <<<"$body")
    what="certificate template with short name '$name'"
    ;;
  agent)
    body=$(kf_fetch /Agents) || exit $?
    jq -e 'type == "array"' <<<"$body" >/dev/null 2>&1 || die 3 "GET /Agents did not return a list."
    if [ -n "$name" ]; then
      all=$(jq -c --arg n "$name" '[.[] | select((.ClientMachine // "" | ascii_downcase) == ($n | ascii_downcase))]' <<<"$body")
      if [ "$(jq 'length' <<<"$all")" -eq 1 ]; then
        jq -e '.[0] | .Status == 2' <<<"$all" >/dev/null || die 1 "agent '$name' on $where is not approved (Status $(jq -r '.[0].Status' <<<"$all"); approved is 2)."
        jq -e '.[0] | [.Capabilities[]? | tostring] | any(test("K8S"))' <<<"$all" >/dev/null || die 1 "agent '$name' on $where has no K8S capability."
      fi
      matches=$(jq -c '[.[] | {AgentId, ClientMachine, Status}]' <<<"$all")
      have=$(jq -r '[.[].ClientMachine] | map(select(. != null)) | join(", ")' <<<"$body")
      what="orchestrator agent named '$name'"
    else
      matches=$(jq -c '[.[] | select(.Status == 2 and ([.Capabilities[]? | tostring] | any(test("K8S")))) | {AgentId, ClientMachine, Status}]' <<<"$body")
      have=$(jq -r '[.[] | select(.Status == 2) | .ClientMachine] | map(select(. != null)) | join(", ")' <<<"$body")
      what="approved K8S-capable orchestrator agent"
    fi
    ;;
esac

count=$(jq 'length' <<<"$matches")
if [ "$count" -eq 0 ]; then
  die 1 "no $what on $where. Available: ${have:-none}."
elif [ "$count" -gt 1 ]; then
  if [ "$kind" = agent ] && [ -z "$name" ]; then
    die 1 "more than one $what on $where: $(jq -r '[.[].ClientMachine] | join(", ")' <<<"$matches"). Say which: set AGENT_NAME=<client machine> (or KFCLAB_AGENT_NAME in the lab env file)."
  fi
  die 1 "$count objects match the $what on $where; the name must be unique: $(jq -c '.' <<<"$matches")"
fi
obj=$(jq -c '.[0]' <<<"$matches")

if [ "$kind" = ca ] || [ "$kind" = template ] || [ "$kind" = role ]; then
  jq -e '.Id | type == "number"' <<<"$obj" >/dev/null || die 1 "the $what on $where has no numeric Id: $obj"
fi
echo "lab-resolve: $what on $where -> $(jq -c . <<<"$obj")" >&2

if [ -n "$field" ]; then
  jq -e --arg f "$field" 'has($f) and .[$f] != null' <<<"$obj" >/dev/null || die 1 "the resolved object has no field '$field': $obj"
  jq -r --arg f "$field" '.[$f]' <<<"$obj"
elif [ ${#exports[@]} -gt 0 ]; then
  for pair in "${exports[@]}"; do
    var=${pair%%=*}; f=${pair#*=}
    [[ $var =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] && [ "$f" != "$pair" ] || die 2 "--export wants VAR=Field, got '$pair'"
    jq -e --arg f "$f" 'has($f) and .[$f] != null' <<<"$obj" >/dev/null || die 1 "the resolved object has no field '$f': $obj"
    printf 'export %s=%q\n' "$var" "$(jq -r --arg f "$f" '.[$f]' <<<"$obj")"
  done
else
  jq -c . <<<"$obj"
fi
