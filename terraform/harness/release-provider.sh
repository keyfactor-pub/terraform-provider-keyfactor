#!/bin/bash
# release-provider.sh <command> [options]
#
# PROVIDER_MODE=release helper (see terraform/release-mode.mk and harness/README.md, "Release mode"): gets a
# keyfactor provider from a GitHub RELEASE TAG ONLY, verifies it, lays it out so that Terraform can install it from
# nowhere else, and checks afterwards that it did. Nothing is built, vendored or taken from the registry's provider.
#
# Commands
#   check-version <v>      print an error line when <v> is not x.y.z[-pre] (nothing when it is); always exit 0
#   fetch                  download + verify + lay out the release (idempotent; re-checks the remote every time)
#   verify [--quiet]       re-verify what fetch laid out, OFFLINE (signature, zip, binary, CLI config)
#   deps-check             run scripts/verify-published-deps.sh on the binary of the verified zip against the
#                          go.mod/go.sum and commit of the release TAG (needs git + go; network to github.com)
#   override-write         write the exact-version override file into a demo directory (idempotent)
#   override-remove        remove it again (and nothing else)
#   pre-init               before `terraform init`: forget a previous keyfactor install and lock entry
#   assert                 after `terraform init`: the installed provider IS the verified release
#   clean                  undo everything release mode left in a demo directory (override, marker, lock
#                          entry, installed keyfactor copy); used when the demo is run in another mode
#   field <name>           print a field of release.json (jq path, e.g. zip_sha256)
#   deps-summary           one line: the result of the last deps-check ("not run" when there is none)
#
# Options: --version <x.y.z[-pre]> (required except for check-version), --root <dir> (default
# terraform/.provider-release), --demo <demo dir>, --init-log <file> (assert), --quiet (verify).
#
# fetch, in order, failing CLOSED at every step (nothing is laid out unless all of them pass):
#   1. the version is x.y.z[-pre] (no leading v, nothing else), os/arch are the host's;
#   2. SHA256SUMS and SHA256SUMS.sig of the release are downloaded (curl by default; `gh release download` when
#      curl cannot get them, e.g. a draft release; RELEASE_FETCH_TOOL=curl|gh|auto);
#   3. the provider's signing key is fetched from the registry (the key the registry lists for
#      keyfactor-pub/keyfactor $RELEASE_KEY_VERSION, default 2.9.2) and imported into a THROWAWAY GNUPGHOME
#      (the user's keyring is never read or written);
#   4. the signature over SHA256SUMS must be GOOD, made by that key (the signing fingerprint's key id must be the
#      registry's key_id), and neither expired nor revoked;
#   5. SHA256SUMS lists the zip for this host exactly once; the downloaded zip's sha256 must be that value;
#   6. the zip holds exactly one provider binary and no path that could escape its directory; the binary's sha256
#      is recorded;
#   7. the zip is copied into a packed filesystem mirror
#        <root>/<version>/mirror/registry.terraform.io/keyfactor-pub/keyfactor/terraform-provider-keyfactor_<v>_<os>_<arch>.zip
#      with a generated CLI config <root>/<version>/terraformrc (filesystem_mirror for keyfactor only, `direct`
#      excluding keyfactor, no dev_overrides) and <root>/<version>/release.json recording what was verified.
# When <root>/<version> already verifies and the remote SHA256SUMS still names the same zip, the zip is not
# downloaded again; a re-cut tag (new zip behind the same tag) is replaced.
#
# Test seams (environment): RELEASE_CURL, RELEASE_GH, RELEASE_GPG, RELEASE_TERRAFORM, RELEASE_GIT replace the
# commands; RELEASE_DOWNLOAD_BASE, RELEASE_REGISTRY_URL, RELEASE_REPO, RELEASE_REPO_URL replace the sources;
# RELEASE_KEY_VERSION picks the registry version whose signing key is used; RELEASE_OS/RELEASE_ARCH replace the
# host platform (the zip for another platform can be fetched; Terraform can only run the host's).
#
# Exit codes: 0 ok, 1 a check failed (the reason is on stderr), 2 usage.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
TFDIR=$(dirname "$HERE")
ROOT_REPO=$(dirname "$TFDIR")

REPO=${RELEASE_REPO:-keyfactor-pub/terraform-provider-keyfactor}
DL_BASE=${RELEASE_DOWNLOAD_BASE:-https://github.com/$REPO/releases/download}
REGISTRY=${RELEASE_REGISTRY_URL:-https://registry.terraform.io}
KEY_PROVIDER=${RELEASE_KEY_PROVIDER:-keyfactor-pub/keyfactor}
KEY_VERSION=${RELEASE_KEY_VERSION:-2.9.2}
REPO_URL=${RELEASE_REPO_URL:-https://github.com/$REPO.git}
CURL=${RELEASE_CURL:-curl}
GH=${RELEASE_GH:-gh}
GPG=${RELEASE_GPG:-gpg}
TERRAFORM=${RELEASE_TERRAFORM:-terraform}
GIT=${RELEASE_GIT:-git}
FETCH_TOOL=${RELEASE_FETCH_TOOL:-auto}
OVERRIDE_NAME=zz_release_provider_override.tf
MARKER_NAME=.harness-release-provider
PROVIDER_ADDR=registry.terraform.io/keyfactor-pub/keyfactor

die()  { echo "release-provider: FAIL: $*" >&2; exit 1; }
warn() { echo "release-provider: $*" >&2; }
say()  { echo "$*"; }
usage() { sed -n '2,38p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }

sha256_of() { if command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | cut -d' ' -f1; else sha256sum "$1" | cut -d' ' -f1; fi; }

version_ok() { [[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$ ]]; }
check_version_msg() {
  if [ -z "$1" ]; then echo "PROVIDER_VERSION is empty"; return; fi
  version_ok "$1" || echo "PROVIDER_VERSION='$1' is not a release version: use x.y.z or x.y.z-pre (e.g. 2.10.0-rc.9) WITHOUT a leading v, and no build metadata"
}

host_os()   { case $(uname -s) in Darwin) echo darwin ;; Linux) echo linux ;; *) echo unsupported ;; esac; }
host_arch() { case $(uname -m) in x86_64|amd64) echo amd64 ;; arm64|aarch64) echo arm64 ;; *) echo unsupported ;; esac; }

# ---- options ---------------------------------------------------------------------------------------------
cmd=${1:-}
[ -n "$cmd" ] || usage
shift
if [ "$cmd" = check-version ]; then check_version_msg "${1:-}"; exit 0; fi
VERSION=""; ROOT=$TFDIR/.provider-release; DEMO=""; INIT_LOG=""; QUIET=0; FIELD=""
while [ $# -gt 0 ]; do
  case $1 in
    --version)  VERSION=${2:-}; shift 2 ;;
    --root)     ROOT=${2:-}; shift 2 ;;
    --demo)     DEMO=${2:-}; shift 2 ;;
    --init-log) INIT_LOG=${2:-}; shift 2 ;;
    --quiet)    QUIET=1; shift ;;
    -h|--help)  usage ;;
    *) if [ "$cmd" = field ] && [ -z "$FIELD" ]; then FIELD=$1; shift; else echo "release-provider: unknown option: $1" >&2; exit 2; fi ;;
  esac
done
case $cmd in
  fetch|verify|deps-check|deps-summary|override-write|pre-init|assert|field|override-remove|clean) ;;
  *) echo "release-provider: unknown command: $cmd" >&2; usage ;;
esac
if [ "$cmd" != clean ] && [ "$cmd" != override-remove ]; then
  msg=$(check_version_msg "$VERSION")
  [ -z "$msg" ] || { echo "release-provider: $msg" >&2; exit 2; }
fi
OS=${RELEASE_OS:-$(host_os)}
ARCH=${RELEASE_ARCH:-$(host_arch)}
[[ $OS =~ ^[a-z0-9]+$ ]] && [ "$OS" != unsupported ] || die "unsupported host OS '$OS' (set RELEASE_OS)"
[[ $ARCH =~ ^[a-z0-9_]+$ ]] && [ "$ARCH" != unsupported ] || die "unsupported host architecture '$ARCH' (set RELEASE_ARCH)"
ZIP=terraform-provider-keyfactor_${VERSION}_${OS}_${ARCH}.zip
SUMS=terraform-provider-keyfactor_${VERSION}_SHA256SUMS
SIG=$SUMS.sig
VDIR=$ROOT/$VERSION
MIRROR=$VDIR/mirror
MIRROR_ZIP=$MIRROR/registry.terraform.io/keyfactor-pub/keyfactor/$ZIP
RC=$VDIR/terraformrc

need() { local t; for t in "$@"; do command -v "$t" >/dev/null 2>&1 || die "'$t' is required but was not found on PATH"; done; }

# ---- CLI config ------------------------------------------------------------------------------------------
# keyfactor comes ONLY from the mirror; every other provider installs the usual way. No dev_overrides.
expected_rc() {
  case $MIRROR in *[\"\\\$%]*|*$'\n'*) die "the mirror path '$MIRROR' has characters that cannot go into the CLI config (quote, backslash, \$, %, newline)";; esac
  printf 'provider_installation {\n  filesystem_mirror {\n    path    = "%s"\n    include = ["%s"]\n  }\n  direct {\n    exclude = ["%s"]\n  }\n}\n' "$MIRROR" "$PROVIDER_ADDR" "$PROVIDER_ADDR"
}

# ---- signature -------------------------------------------------------------------------------------------
WORK=""
cleanup() { [ -z "$WORK" ] || rm -rf "$WORK"; release_lock_drop; }
trap cleanup EXIT

# gpg_verify <armored key file> <sig> <data> <allowed key ids (space separated, 16 hex)>
# Verifies <sig> over <data> against a keyring that holds only that key, in a THROWAWAY GNUPGHOME created for this
# call and removed before it returns (the user's keyring is never read or written). Sets SIG_FPR (primary
# fingerprint) and SIG_KEYID and returns 0 only for GOODSIG + VALIDSIG by an allowed key that is neither expired
# nor revoked; otherwise it says why on stderr and returns 1.
gpg_verify() {
  local keyfile=$1 sig=$2 data=$3 allowed=$4 home base st err imp line fpr id k ok=0 rc
  command -v "$GPG" >/dev/null 2>&1 || { warn "'$GPG' is required but was not found on PATH"; return 1; }
  base=${TMPDIR:-/tmp}
  [ "${#base}" -le 50 ] || base=/tmp   # the agent's socket path must stay short
  home=$(mktemp -d "$base/kf-gpg.XXXXXX") || { warn "cannot create a temporary GNUPGHOME"; return 1; }
  chmod 700 "$home"
  err=$home/.err; st=$home/.status; imp=$home/.imp
  SIG_FPR=""; SIG_KEYID=""
  rc=1
  # The import's own exit status is not what decides: gpg exits non-zero from --import when it cannot reach a
  # gpg-agent (a sandbox) although the public key IS imported. If the key is not in the keyring the verification
  # below has no key to verify with (NO_PUBKEY) and fails closed; its result alone decides.
  GNUPGHOME=$home "$GPG" --batch --no-tty --import "$keyfile" >"$imp" 2>&1
  GNUPGHOME=$home "$GPG" --batch --no-tty --status-fd 1 --verify "$sig" "$data" >"$st" 2>"$err"; rc=$?
  if grep -qE '^\[GNUPG:\] (BADSIG|ERRSIG|EXPSIG|EXPKEYSIG|REVKEYSIG|NO_PUBKEY|KEYEXPIRED|KEYREVOKED) ' "$st"; then
    grep -E '^\[GNUPG:\] (BADSIG|ERRSIG|EXPSIG|EXPKEYSIG|REVKEYSIG|NO_PUBKEY|KEYEXPIRED|KEYREVOKED) ' "$st" | sed 's/^/  gpg status: /' >&2
    grep -q '^\[GNUPG:\] NO_PUBKEY ' "$st" && sed 's/^/  gpg import: /' "$imp" >&2
    warn "the signature on $(basename "$data") is not a good signature by a valid key"; rc=1
  elif [ "$rc" -ne 0 ]; then
    sed 's/^/  gpg: /' "$err" >&2; warn "gpg --verify of $(basename "$sig") failed (exit $rc)"; rc=1
  elif ! grep -q '^\[GNUPG:\] GOODSIG ' "$st"; then
    warn "gpg reported no GOODSIG for $(basename "$sig")"; rc=1
  else
    line=$(grep '^\[GNUPG:\] VALIDSIG ' "$st" | head -1)
    fpr=$(printf '%s' "$line" | awk '{ print $NF }' | tr 'a-f' 'A-F')
    if [ -z "$line" ]; then warn "gpg reported no VALIDSIG for $(basename "$sig")"; rc=1
    elif ! [[ $fpr =~ ^[0-9A-F]{40}$ ]]; then warn "unexpected fingerprint '$fpr' in gpg's VALIDSIG line"; rc=1
    else
      id=${fpr: -16}
      for k in $allowed; do [ "$k" = "$id" ] && ok=1; done
      if [ "$ok" = 1 ]; then SIG_FPR=$fpr; SIG_KEYID=$id; rc=0
      else warn "the signature was made by key $id (fingerprint $fpr), which is not the signing key the registry lists for $KEY_PROVIDER ($allowed)"; rc=1; fi
    fi
  fi
  if command -v gpgconf >/dev/null 2>&1; then GNUPGHOME=$home gpgconf --kill all >/dev/null 2>&1 || true; fi
  rm -rf "$home"
  return "$rc"
}

# ---- sources ---------------------------------------------------------------------------------------------
download_asset() { # <asset name> <dest>
  local name=$1 dest=$2 errf=$2.err
  if [ "$FETCH_TOOL" != gh ]; then
    if "$CURL" -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --retry 2 --connect-timeout 20 --max-time 900 -o "$dest" "$DL_BASE/v$VERSION/$name" 2>"$errf"; then rm -f "$errf"; return 0; fi
    if [ "$FETCH_TOOL" = curl ]; then sed 's/^/  curl: /' "$errf" >&2; return 1; fi
  fi
  if command -v "$GH" >/dev/null 2>&1; then
    if "$GH" release download "v$VERSION" -R "$REPO" -p "$name" -O "$dest" --clobber >/dev/null 2>"$errf"; then rm -f "$errf"; return 0; fi
  fi
  [ ! -s "$errf" ] || sed 's/^/  download: /' "$errf" >&2
  return 1
}

fetch_signing_keys() { # <dest dir> -> key files key-N.asc, sets KEY_IDS
  local d=$1 json=$1/registry.json n i
  "$CURL" -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 --retry 2 --connect-timeout 20 --max-time 120 -o "$json" \
    "$REGISTRY/v1/providers/$KEY_PROVIDER/$KEY_VERSION/download/$OS/$ARCH" 2>"$json.err" \
    || { sed 's/^/  curl: /' "$json.err" >&2; die "cannot fetch the signing key from the registry ($REGISTRY, $KEY_PROVIDER $KEY_VERSION)"; }
  n=$(jq -r '.signing_keys.gpg_public_keys | length' "$json" 2>/dev/null)
  [[ $n =~ ^[0-9]+$ ]] && [ "$n" -ge 1 ] || die "the registry lists no GPG signing key for $KEY_PROVIDER $KEY_VERSION"
  KEY_IDS=""
  for ((i = 0; i < n; i++)); do
    jq -r ".signing_keys.gpg_public_keys[$i].ascii_armor" "$json" > "$d/key-$i.asc"
    local kid; kid=$(jq -r ".signing_keys.gpg_public_keys[$i].key_id" "$json" | tr 'a-f' 'A-F')
    [[ $kid =~ ^[0-9A-F]{16}$ ]] || die "the registry's signing key #$i has an unusable key_id '$kid'"
    grep -q 'BEGIN PGP PUBLIC KEY BLOCK' "$d/key-$i.asc" || die "the registry's signing key #$i is not an armored public key"
    KEY_IDS="$KEY_IDS $kid"
  done
  KEY_IDS=${KEY_IDS# }
  # Optional pin: the registry is the root of trust for the key (as it is for terraform's own provider installs);
  # RELEASE_PIN_KEY_ID=<16 hex> additionally requires that exact key id to be among the registry's.
  if [ -n "${RELEASE_PIN_KEY_ID:-}" ]; then
    local pin; pin=$(printf '%s' "$RELEASE_PIN_KEY_ID" | tr 'a-f' 'A-F')
    case " $KEY_IDS " in *" $pin "*) KEY_IDS=$pin ;; *) die "RELEASE_PIN_KEY_ID=$pin is not among the signing keys the registry lists ($KEY_IDS)" ;; esac
  fi
  cat "$d"/key-*.asc > "$d/signing-key.asc"
}

# ---- zip -------------------------------------------------------------------------------------------------
# zip_binary_entry <zip>: the one provider binary in it, after refusing any path that could escape.
zip_binary_entry() {
  local z=$1 names n found=""
  names=$(unzip -Z1 "$z" 2>/dev/null) || { warn "'$z' is not a readable zip"; return 1; }
  while IFS= read -r n; do
    case $n in /*|*..*|*\\*) warn "the zip has an unsafe path: $n"; return 1 ;; esac
    case $n in
      terraform-provider-keyfactor|terraform-provider-keyfactor_v$VERSION)
        [ -z "$found" ] || { warn "the zip holds more than one provider binary"; return 1; }
        found=$n ;;
    esac
  done <<< "$names"
  [ -n "$found" ] || { warn "the zip holds no terraform-provider-keyfactor binary"; return 1; }
  printf '%s\n' "$found"
}
# zip_binary_sha <zip> -> sha256 of the provider binary inside (and extracts nothing outside a temp file)
zip_binary_sha() {
  local z=$1 entry tmp sha
  entry=$(zip_binary_entry "$z") || return 1
  tmp=$(mktemp "${TMPDIR:-/tmp}/kf-relbin.XXXXXX") || return 1
  if ! unzip -p "$z" "$entry" > "$tmp" 2>/dev/null || [ ! -s "$tmp" ]; then rm -f "$tmp"; warn "cannot extract $entry from the zip"; return 1; fi
  sha=$(sha256_of "$tmp"); rm -f "$tmp"
  printf '%s\n' "$sha"
}
# sums_line_sha <SHA256SUMS> <zip name> -> the one sha256 listed for exactly that file name
sums_line_sha() {
  local n shas
  shas=$(awk -v f="$2" '$2 == f || $2 == "*" f { print $1 }' "$1")
  n=$(printf '%s\n' "$shas" | grep -c .)
  [ "$n" -eq 1 ] || { warn "SHA256SUMS lists $2 $n times (want exactly once)"; return 1; }
  [[ $shas =~ ^[0-9a-f]{64}$ ]] || { warn "SHA256SUMS has a malformed checksum for $2"; return 1; }
  printf '%s\n' "$shas"
}

# ---- lock (one fetch/refresh at a time per version) --------------------------------------------------------
LOCKDIR=""
release_lock_take() {
  mkdir -p "$ROOT" || die "cannot create $ROOT"
  LOCKDIR=$ROOT/.lock.$VERSION
  local i=0 pid
  until mkdir "$LOCKDIR" 2>/dev/null; do
    pid=$(cat "$LOCKDIR/pid" 2>/dev/null)
    if [ -n "$pid" ] && ! kill -0 "$pid" 2>/dev/null; then rm -rf "$LOCKDIR"; continue; fi
    i=$((i + 1)); [ "$i" -le 900 ] || { LOCKDIR=""; die "another fetch of $VERSION holds $ROOT/.lock.$VERSION (pid ${pid:-?}); gave up after 15 minutes"; }
    sleep 1
  done
  echo $$ > "$LOCKDIR/pid"
}
release_lock_drop() { [ -z "$LOCKDIR" ] || { rm -rf "$LOCKDIR"; LOCKDIR=""; }; }

# ---- verify (offline) ------------------------------------------------------------------------------------
# verify_dir: every check fetch made that does not need the network. Prints reasons on stderr; returns 1.
verify_dir() {
  local j=$VDIR/release.json zsha want bsha sumsha
  [ -f "$j" ] || { warn "release $VERSION is not fetched ($j is missing): run 'make -C terraform release-provider-fetch PROVIDER_VERSION=$VERSION'"; return 1; }
  jq -e --arg v "$VERSION" --arg os "$OS" --arg arch "$ARCH" '.schema == "kf-release-provider/v1" and .version == $v and .os == $os and .arch == $arch' "$j" >/dev/null 2>&1 \
    || { warn "$j does not describe release $VERSION for $OS/$ARCH"; return 1; }
  [ -f "$MIRROR_ZIP" ] || { warn "the mirror zip $MIRROR_ZIP is missing"; return 1; }
  zsha=$(sha256_of "$MIRROR_ZIP")
  [ "$zsha" = "$(jq -r .zip_sha256 "$j")" ] || { warn "the mirror zip's sha256 ($zsha) is not the verified one ($(jq -r .zip_sha256 "$j")); it was changed after verification"; return 1; }
  [ -f "$VDIR/download/$SUMS" ] && [ -f "$VDIR/download/$SIG" ] && [ -f "$VDIR/download/signing-key.asc" ] || { warn "the downloaded SHA256SUMS/signature/key is missing from $VDIR/download"; return 1; }
  sumsha=$(sums_line_sha "$VDIR/download/$SUMS" "$ZIP") || return 1
  [ "$sumsha" = "$zsha" ] || { warn "SHA256SUMS lists $sumsha for $ZIP, the mirror zip is $zsha"; return 1; }
  [ "$(sha256_of "$VDIR/download/$SUMS")" = "$(jq -r .sha256sums_sha256 "$j")" ] || { warn "SHA256SUMS changed after verification"; return 1; }
  want=$(jq -r .signing_key_id "$j")
  gpg_verify "$VDIR/download/signing-key.asc" "$VDIR/download/$SIG" "$VDIR/download/$SUMS" "$want" \
    && [ "$SIG_FPR" = "$(jq -r .signing_fingerprint "$j")" ] \
    || { warn "the signature on SHA256SUMS does not verify (offline) against the recorded signing key"; return 1; }
  bsha=$(zip_binary_sha "$MIRROR_ZIP") || return 1
  [ "$bsha" = "$(jq -r .binary_sha256 "$j")" ] || { warn "the provider binary in the mirror zip is not the verified one"; return 1; }
  [ -f "$RC" ] && [ "$(cat "$RC")" = "$(expected_rc)" ] || { warn "the CLI config $RC is missing or differs from the generated one"; return 1; }
  return 0
}

cmd_verify() {
  verify_dir || die "release $VERSION failed offline verification"
  if [ "$QUIET" != 1 ]; then say "release-provider: $VERSION ($OS/$ARCH) verified offline: zip sha256 $(jq -r .zip_sha256 "$VDIR/release.json" | cut -c1-12), binary sha256 $(jq -r .binary_sha256 "$VDIR/release.json" | cut -c1-12), key $(jq -r .signing_key_id "$VDIR/release.json")"; fi
}

# ---- fetch -----------------------------------------------------------------------------------------------
cmd_fetch() {
  need jq unzip
  [ "$FETCH_TOOL" = curl ] || [ "$FETCH_TOOL" = gh ] || [ "$FETCH_TOOL" = auto ] || die "RELEASE_FETCH_TOOL must be curl, gh or auto"
  need "$CURL"
  release_lock_take
  WORK=$(mktemp -d "$ROOT/.tmp.$VERSION.XXXXXX") || die "cannot create a work directory under $ROOT"
  local dl=$WORK/stage/download
  mkdir -p "$dl"

  say "==> release-provider: fetching v$VERSION ($OS/$ARCH) from $REPO"
  fetch_signing_keys "$dl"
  say "    signing key from the registry ($KEY_PROVIDER $KEY_VERSION): $KEY_IDS"
  download_asset "$SUMS" "$dl/$SUMS" || die "cannot download $SUMS of release v$VERSION from $DL_BASE"
  download_asset "$SIG"  "$dl/$SIG"  || die "cannot download $SIG of release v$VERSION from $DL_BASE"
  gpg_verify "$dl/signing-key.asc" "$dl/$SIG" "$dl/$SUMS" "$KEY_IDS" || die "the signature on $SUMS of release v$VERSION does not verify"
  say "    signature: GOOD, made by $SIG_KEYID (fingerprint $SIG_FPR), a registry signing key"
  local want_zip; want_zip=$(sums_line_sha "$dl/$SUMS" "$ZIP") || die "SHA256SUMS does not list exactly one $ZIP"

  # Unchanged since the last fetch? Then the (large) zip is not downloaded again.
  if [ -f "$VDIR/release.json" ] && [ "$(jq -r .zip_sha256 "$VDIR/release.json" 2>/dev/null)" = "$want_zip" ] \
     && [ "$(jq -r .signing_fingerprint "$VDIR/release.json" 2>/dev/null)" = "$SIG_FPR" ] && verify_dir 2>/dev/null; then
    say "    zip sha256 $want_zip (unchanged since the last fetch; not downloaded again)"
    cmd_report
    return 0
  fi

  download_asset "$ZIP" "$dl/$ZIP" || die "cannot download $ZIP of release v$VERSION from $DL_BASE"
  local got; got=$(sha256_of "$dl/$ZIP")
  [ "$got" = "$want_zip" ] || die "checksum mismatch for $ZIP: SHA256SUMS says $want_zip, the download is $got"
  say "    zip sha256: $got (matches the signed SHA256SUMS)"
  local bsha; bsha=$(zip_binary_sha "$dl/$ZIP") || die "the zip is not a valid provider package"

  # lay out: download/ (kept for offline re-verification), mirror/ (what terraform installs from), terraformrc, release.json
  local stage=$WORK/stage
  mkdir -p "$stage/mirror/registry.terraform.io/keyfactor-pub/keyfactor"
  mv "$dl/$ZIP" "$stage/mirror/registry.terraform.io/keyfactor-pub/keyfactor/$ZIP"
  rm -f "$dl"/key-*.asc "$dl/registry.json" "$dl"/*.err
  chmod 644 "$stage/mirror/registry.terraform.io/keyfactor-pub/keyfactor/$ZIP"
  expected_rc > "$stage/terraformrc"
  jq -n --arg v "$VERSION" --arg os "$OS" --arg arch "$ARCH" --arg repo "$REPO" --arg tag "v$VERSION" --arg zip "$ZIP" \
        --arg zsha "$got" --arg bsha "$bsha" --arg ssha "$(sha256_of "$dl/$SUMS")" --arg kid "$SIG_KEYID" --arg fpr "$SIG_FPR" \
        --arg keyver "$KEY_VERSION" --arg mirror "$MIRROR" --arg rc "$RC" --arg when "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '
    {schema: "kf-release-provider/v1", version: $v, tag: $tag, repo: $repo, os: $os, arch: $arch,
     zip_name: $zip, zip_sha256: $zsha, binary_sha256: $bsha, sha256sums_sha256: $ssha,
     signing_key_id: $kid, signing_fingerprint: $fpr, signing_key_from: "registry keyfactor-pub/keyfactor \($keyver)",
     mirror: $mirror, cli_config: $rc, verified_utc: $when}' > "$stage/release.json"

  if [ -e "$VDIR" ]; then mv "$VDIR" "$WORK/old" || die "cannot move the previous $VDIR aside"; fi
  mv "$stage" "$VDIR" || die "cannot move the verified release into $VDIR"
  cmd_report
}

cmd_report() {
  say "    mirror:     $MIRROR_ZIP"
  say "    cli config: $RC"
  say "HARNESS-RELEASE-PROVIDER-FETCH: ok version=$VERSION os=$OS arch=$ARCH zip_sha256=$(jq -r .zip_sha256 "$VDIR/release.json") binary_sha256=$(jq -r .binary_sha256 "$VDIR/release.json") signing_key=$(jq -r .signing_key_id "$VDIR/release.json")"
}

# ---- deps-check ------------------------------------------------------------------------------------------
cmd_deps_check() {
  need "$GIT" go jq
  verify_dir || die "release $VERSION failed offline verification; not checking its dependencies"
  local vpd=$ROOT_REPO/scripts/verify-published-deps.sh
  [ -x "$vpd" ] || die "$vpd not found"
  rm -f "$VDIR/deps-check.json"   # a result of an earlier run must never stand in for this one
  WORK=$(mktemp -d "${TMPDIR:-/tmp}/kf-depscheck.XXXXXX") || die "cannot create a work directory"
  local tag=v$VERSION entry rev
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
  "$GIT" init -q --bare "$WORK/repo" || die "git init failed"
  "$GIT" -C "$WORK/repo" fetch -q --depth=1 "$REPO_URL" "refs/tags/$tag:refs/tags/$tag" 2>"$WORK/git.err" \
    || { sed 's/^/  git: /' "$WORK/git.err" >&2; die "cannot fetch tag $tag from $REPO_URL"; }
  rev=$("$GIT" -C "$WORK/repo" rev-parse "refs/tags/$tag^{commit}") || die "tag $tag has no commit"
  "$GIT" -C "$WORK/repo" show "refs/tags/$tag:go.mod" > "$WORK/go.mod" 2>/dev/null || die "tag $tag has no go.mod"
  "$GIT" -C "$WORK/repo" show "refs/tags/$tag:go.sum" > "$WORK/go.sum" 2>/dev/null || die "tag $tag has no go.sum"
  entry=$(zip_binary_entry "$MIRROR_ZIP") || die "the verified zip has no provider binary"
  unzip -p "$MIRROR_ZIP" "$entry" > "$WORK/terraform-provider-keyfactor" || die "cannot extract the provider binary"
  chmod 700 "$WORK/terraform-provider-keyfactor"
  say "==> release-provider: dependencies of the v$VERSION binary vs go.mod/go.sum and commit of tag $tag ($rev)"
  "$vpd" --binary "$WORK/terraform-provider-keyfactor" --gomod "$WORK/go.mod" --gosum "$WORK/go.sum" --expect-rev "$rev" --json "$WORK/deps.json"
  local rc=$?
  if [ -f "$WORK/deps.json" ]; then
    # written whole, then moved into place: demos started side by side may read it while another is writing it
    jq --arg v "$VERSION" --arg tag "$tag" --arg rev "$rev" '. + {version: $v, tag: $tag, tag_commit: $rev}' "$WORK/deps.json" > "$VDIR/deps-check.json.tmp.$$" 2>/dev/null \
      && mv "$VDIR/deps-check.json.tmp.$$" "$VDIR/deps-check.json"
  fi
  [ "$rc" -eq 0 ] || exit 1
  say "HARNESS-RELEASE-PROVIDER-DEPS: ok version=$VERSION tag_commit=$rev"
}

# ---- demo directory: override, pre-init, assert, clean -----------------------------------------------------
need_demo() { [ -n "$DEMO" ] && [ -d "$DEMO" ] || die "--demo <demo directory> is required (got '$DEMO')"; }

override_text() {
  printf '# GENERATED by terraform/harness/release-provider.sh for PROVIDER_MODE=release. Never commit this file.\n# It replaces the demo'"'"'s own version constraint for keyfactor with the exact release under test.\nterraform {\n  required_providers {\n    keyfactor = {\n      source  = "keyfactor-pub/keyfactor"\n      version = "%s"\n    }\n  }\n}\n' "$VERSION"
}
cmd_override_write() {
  need_demo
  local f=$DEMO/$OVERRIDE_NAME
  if [ ! -f "$f" ] || [ "$(cat "$f")" != "$(override_text)" ]; then
    override_text > "$f.tmp.$$" && mv "$f.tmp.$$" "$f" || die "cannot write $f"
  fi
  printf '%s\n' "$VERSION" > "$DEMO/$MARKER_NAME"
}
cmd_override_remove() { need_demo; rm -f "$DEMO/$OVERRIDE_NAME"; }

drop_keyfactor_lock() {
  local lock=$DEMO/.terraform.lock.hcl
  [ -f "$lock" ] || return 0
  awk '/^provider "registry.terraform.io\/keyfactor-pub\/keyfactor" \{/ { skip = 1; next } skip && /^\}/ { skip = 0; next } !skip { print }' "$lock" > "$lock.tmp.$$" \
    && mv "$lock.tmp.$$" "$lock"
}
cmd_pre_init() {
  need_demo
  drop_keyfactor_lock
  rm -rf "$DEMO/.terraform/providers/$PROVIDER_ADDR"
}
cmd_clean() {
  need_demo
  rm -f "$DEMO/$OVERRIDE_NAME"
  if [ -f "$DEMO/$MARKER_NAME" ]; then
    drop_keyfactor_lock
    rm -rf "$DEMO/.terraform/providers/$PROVIDER_ADDR"
    rm -f "$DEMO/$MARKER_NAME"
    say "release-provider: removed the release-mode override, lock entry and installed copy from $DEMO"
  fi
}

# fail_invalid <reason>: the provider that would run is not the verified release. The marker line is what the
# harness classifier turns into INVALID.
fail_invalid() {
  echo "HARNESS-RELEASE-PROVIDER-INVALID: version=$VERSION $*"
  echo "FAIL: PROVIDER_MODE=release: $*" >&2
  exit 1
}
cmd_assert() {
  need_demo; need jq
  verify_dir || fail_invalid "the release $VERSION on disk no longer verifies (see above)"
  local j=$VDIR/release.json zsha bsha inst plat files nfiles sha
  zsha=$(jq -r .zip_sha256 "$j"); bsha=$(jq -r .binary_sha256 "$j")

  # 1. the CLI config in force has no dev_overrides, and is the generated one
  grep -q 'dev_overrides' "$RC" && fail_invalid "the CLI config $RC contains dev_overrides"
  # 2. what terraform said while installing
  if [ -n "$INIT_LOG" ]; then
    [ -f "$INIT_LOG" ] || fail_invalid "the init log $INIT_LOG does not exist"
    grep -qF 'Provider development overrides are in effect' "$INIT_LOG" && fail_invalid "terraform init reports 'Provider development overrides are in effect': a dev_overrides CLI config leaked into this run"
    local other
    other=$(awk '/Installing keyfactor-pub\/keyfactor v/ { sub(/.*keyfactor v/, ""); sub(/\.\.\..*/, ""); print }' "$INIT_LOG" | sort -u | grep -vxF "$VERSION" | head -3 | tr '\n' ' ')
    [ -z "$other" ] || fail_invalid "terraform init installed keyfactor-pub/keyfactor v${other% } instead of v$VERSION"
    grep -qE "Installed keyfactor-pub/keyfactor v$VERSION( |\$)" "$INIT_LOG" || fail_invalid "the init log does not show keyfactor-pub/keyfactor v$VERSION being installed"
  fi
  # 3. terraform's own view: the selected provider version, and no dev_overrides warning on any command
  local vjson vout verr
  vout=$(mktemp "${TMPDIR:-/tmp}/kf-tfver.XXXXXX"); verr=$vout.err
  ( cd "$DEMO" && TF_CLI_CONFIG_FILE=$RC "$TERRAFORM" version -json >"$vout" 2>"$verr" ) || { rm -f "$vout" "$verr"; fail_invalid "'terraform version -json' failed in $DEMO"; }
  if grep -qF 'Provider development overrides are in effect' "$vout" "$verr"; then rm -f "$vout" "$verr"; fail_invalid "terraform reports 'Provider development overrides are in effect' with the release CLI config"; fi
  vjson=$(jq -r --arg a "$PROVIDER_ADDR" '.provider_selections[$a] // empty' "$vout" 2>/dev/null); rm -f "$vout" "$verr"
  [ "$vjson" = "$VERSION" ] || fail_invalid "terraform selected keyfactor-pub/keyfactor '${vjson:-none}' (terraform version -json), want $VERSION"
  # 4. the lock file pins exactly this version
  awk -v a="$PROVIDER_ADDR" -v v="$VERSION" '$0 ~ "^provider \"" a "\" \\{" { inb = 1; next } inb && /^\}/ { inb = 0 } inb && $1 == "version" { gsub(/"/, "", $3); if ($3 == v) ok = 1 } END { exit ok ? 0 : 1 }' "$DEMO/.terraform.lock.hcl" 2>/dev/null \
    || fail_invalid "$DEMO/.terraform.lock.hcl does not pin keyfactor-pub/keyfactor to exactly $VERSION"
  # 5. what is installed: only this version, and the binary is byte for byte the one in the verified zip
  inst=$DEMO/.terraform/providers/$PROVIDER_ADDR
  [ -d "$inst" ] || fail_invalid "no keyfactor provider is installed under $inst"
  [ "$(ls "$inst")" = "$VERSION" ] || fail_invalid "installed keyfactor versions: $(ls "$inst" | tr '\n' ' ')(want only $VERSION)"
  plat=$inst/$VERSION/${OS}_${ARCH}
  files=$(find "$plat" -maxdepth 1 -name 'terraform-provider-keyfactor*' \( -type f -o -type l \) 2>/dev/null)
  nfiles=$(printf '%s\n' "$files" | grep -c .)
  [ "$nfiles" -eq 1 ] || fail_invalid "$plat holds $nfiles provider binaries (want 1)"
  sha=$(sha256_of "$files")
  [ "$sha" = "$bsha" ] || fail_invalid "the installed provider binary (sha256 $sha) is not the one in the verified zip (sha256 $bsha)"
  for h in "$HOME/.terraformrc" "$HOME/terraform.rc"; do
    if [ -f "$h" ] && grep -v '^[[:space:]]*#' "$h" | grep -q 'dev_overrides'; then
      warn "NOTE: $h has dev_overrides; it is NOT in effect here (TF_CLI_CONFIG_FILE=$RC replaces it) and the checks above found no sign of it"
    fi
  done
  say "HARNESS-RELEASE-PROVIDER: ok version=$VERSION source=filesystem-mirror zip_sha256=$zsha binary_sha256=$sha installed=$files"
}

cmd_field() { [ -n "$FIELD" ] || usage; jq -r ".$FIELD // empty" "$VDIR/release.json"; }

cmd_deps_summary() {
  local f=$VDIR/deps-check.json
  if [ ! -f "$f" ]; then echo "not run (no deps-check result for $VERSION)"; return 0; fi
  jq -r 'if .ok then "ok: \(.deps) dependencies, all with h1 sums matching the tag go.mod/go.sum, no replace, built from tag commit \(.tag_commit[:12])\(if (.warnings | length) > 0 then " (warnings: " + (.warnings | join("; ")) + ")" else "" end)" else "FAILED: " + (.failures | join("; ")) end' "$f"
}

case $cmd in
  fetch)           cmd_fetch ;;
  verify)          cmd_verify ;;
  deps-check)      cmd_deps_check ;;
  override-write)  cmd_override_write ;;
  override-remove) cmd_override_remove ;;
  pre-init)        cmd_pre_init ;;
  assert)          cmd_assert ;;
  clean)           cmd_clean ;;
  field)           cmd_field ;;
  deps-summary)    cmd_deps_summary ;;
esac
