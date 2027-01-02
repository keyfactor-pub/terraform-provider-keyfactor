# harness/test-release.sh -- the PROVIDER_MODE=release tests of harness/test.sh. SOURCED by test.sh (it needs
# test.sh's helpers ok/bad/check/jqok, its scratch dir $T, $HERE, $TFDIR, $FIX and the scratch tree $TREE/$DM it
# builds in the "state-lab-guard through make" section); do not run it by itself.
#
# No network, no registry, no real provider. The release's sources are FAKES the way test.sh fakes make, kubectl and
# the lab API: a fake curl serves a fixture "release" (a zip with a stand-in provider binary, SHA256SUMS, a
# signature) and the registry's signing-key JSON from a directory; a fake gpg decides GOOD/BAD from the fixture
# signature (`fakesig:<sha256 of the signed file>`) so a tampered SHA256SUMS is a BAD signature, as with the real
# thing; a fake terraform "installs" the provider by unpacking the mirror's zip the way terraform does, honouring
# the override file's version. They replace a source, never a check. The signature check against a REAL gpg and a
# throwaway key runs in its own section at the end when a gpg-agent can start (it cannot inside some sandboxes).
echo "== release mode: release-provider.sh fetch / verify (fake curl, fake gpg: no network, no real keys)"
REL=$T/rel; WEB=$REL/web; mkdir -p "$REL" "$WEB" "$T/relbin"
RV=2.10.0-rc.9
RZIP=terraform-provider-keyfactor_${RV}_linux_amd64.zip
RSUMS=terraform-provider-keyfactor_${RV}_SHA256SUMS
RP=$TREE/harness/release-provider.sh
RKEYID=98970F90A263F58E
RFPR=A685AFC765D428302B0F0ACD98970F90A263F58E

cat > "$T/relbin/fakecurl" <<'EOF'
#!/bin/bash
# FAKE curl: serves FAKECURL_ROOT; logs every URL; FAKECURL_FAIL=<substring of a URL> makes that URL a 404.
out=""; url=""
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    --proto|--proto-redir|--retry|--connect-timeout|--max-time) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
echo "$url" >> "$FAKECURL_LOG"
if [ -n "${FAKECURL_FAIL:-}" ]; then case $url in *"$FAKECURL_FAIL"*) echo "curl: (22) The requested URL returned error: 404" >&2; exit 22 ;; esac; fi
case $url in
  */v1/providers/*)         src=$FAKECURL_ROOT/registry.json ;;
  */releases/download/v*/*) src=$FAKECURL_ROOT/${url##*/} ;;
  *) echo "fakecurl: unexpected URL $url" >&2; exit 6 ;;
esac
[ -f "$src" ] || { echo "curl: (22) The requested URL returned error: 404 ($url)" >&2; exit 22; }
cp "$src" "$out"
EOF
cat > "$T/relbin/fakegh" <<'EOF'
#!/bin/bash
# FAKE gh: `gh release download <tag> -R <repo> -p <asset> -O <dest> --clobber`, served from FAKECURL_ROOT.
echo "gh $*" >> "$FAKEGH_LOG"
asset=""; dest=""
while [ $# -gt 0 ]; do case $1 in -p) asset=$2; shift 2 ;; -O) dest=$2; shift 2 ;; *) shift ;; esac; done
[ -f "$FAKECURL_ROOT/$asset" ] || { echo "gh: release asset not found: $asset" >&2; exit 1; }
cp "$FAKECURL_ROOT/$asset" "$dest"
EOF
cat > "$T/relbin/fakegpg" <<'EOF'
#!/bin/bash
# FAKE gpg: refuses to run without an isolated GNUPGHOME; --import records the key; --verify <sig> <data> says GOOD
# when the sig file is `fakesig:<sha256 of data>` (so tampered data is BAD), made by FAKEGPG_FPR.
# FAKEGPG_MODE=good|bad|expired.
echo "GNUPGHOME=${GNUPGHOME:-unset} args=$*" >> "${FAKEGPG_LOG:-/dev/null}"
[ -n "${GNUPGHOME:-}" ] && [ -d "$GNUPGHOME" ] || { echo "fakegpg: no isolated GNUPGHOME" >&2; exit 2; }
case " $* " in
  *" --import "*) f=${@: -1}; grep -q "BEGIN PGP PUBLIC KEY BLOCK" "$f" || exit 2; [ "${FAKEGPG_IMPORT:-}" = fail ] && exit 2; echo imported > "$GNUPGHOME/imported"; [ "${FAKEGPG_IMPORT:-}" = noagent ] && { echo "gpg: can't connect to the gpg-agent: IPC connect call failed" >&2; exit 2; }; exit 0 ;;
esac
sig=${@: -2:1}; data=${@: -1}
[ -f "$GNUPGHOME/imported" ] || { echo "[GNUPG:] NO_PUBKEY 98970F90A263F58E"; exit 2; }
fpr=${FAKEGPG_FPR:-A685AFC765D428302B0F0ACD98970F90A263F58E}
want=$(sed 's/^fakesig://' "$sig"); have=$(shasum -a 256 "$data" | cut -d' ' -f1)
case ${FAKEGPG_MODE:-good} in
  expired) echo "[GNUPG:] EXPKEYSIG ${fpr: -16} Keyfactor"; echo "[GNUPG:] VALIDSIG $fpr 2026-01-01 1 0 4 0 1 10 00 $fpr"; exit 0 ;;
  bad)     echo "[GNUPG:] BADSIG ${fpr: -16} Keyfactor"; exit 1 ;;
esac
if [ "$want" = "$have" ]; then echo "[GNUPG:] GOODSIG ${fpr: -16} Keyfactor"; echo "[GNUPG:] VALIDSIG $fpr 2026-01-01 1 0 4 0 1 10 00 $fpr"; exit 0; fi
echo "[GNUPG:] BADSIG ${fpr: -16} Keyfactor"; exit 1
EOF
cat > "$T/relbin/terraform" <<'EOF'
#!/bin/bash
# FAKE terraform for release mode. init: the version comes from the override file (an override REPLACES the demo's
# `~> 2.9`; without it terraform would pick 2.9.2), the package from the filesystem mirror named in
# TF_CLI_CONFIG_FILE, unpacked like terraform does; writes the lock file; prints what terraform prints.
# FAKETF_INSTALL_VERSION installs another version, FAKETF_DEVOVERRIDE=1 prints the dev_overrides warning,
# FAKETF_TAMPER=1 changes the installed binary. version -json answers from the lock file.
echo "terraform $* (TF_CLI_CONFIG_FILE=${TF_CLI_CONFIG_FILE:-unset}) in $(pwd)" >> "${FAKETF_LOG:-/dev/null}"
sub=$1
case $sub in
  init)
    ver=2.9.2
    [ -f zz_release_provider_override.tf ] && ver=$(awk '$1 == "version" { gsub(/"/, "", $3); print $3 }' zz_release_provider_override.tf)
    inst=${FAKETF_INSTALL_VERSION:-$ver}
    echo "Initializing provider plugins..."
    echo "- Finding keyfactor-pub/keyfactor versions matching \"$ver\"..."
    echo "- Installing keyfactor-pub/keyfactor v$inst..."
    mirror=$(sed -n 's/.*path *= *"\(.*\)".*/\1/p' "${TF_CLI_CONFIG_FILE:-/dev/null}" | head -1)
    zip=$(ls "$mirror"/registry.terraform.io/keyfactor-pub/keyfactor/*_linux_amd64.zip 2>/dev/null | head -1)
    dest=.terraform/providers/registry.terraform.io/keyfactor-pub/keyfactor/$inst/linux_amd64
    mkdir -p "$dest"
    [ -n "$zip" ] && unzip -qo "$zip" -d "$dest"
    [ -z "${FAKETF_TAMPER:-}" ] || echo tampered >> "$dest/terraform-provider-keyfactor"
    echo "- Installed keyfactor-pub/keyfactor v$inst (unauthenticated)"
    [ -z "${FAKETF_DEVOVERRIDE:-}" ] || echo "Warning: Provider development overrides are in effect"
    { [ -f .terraform.lock.hcl ] && awk '/^provider "registry.terraform.io\/keyfactor-pub\/keyfactor" \{/ { skip = 1; next } skip && /^\}/ { skip = 0; next } !skip { print }' .terraform.lock.hcl; } > .lock.new 2>/dev/null
    printf 'provider "registry.terraform.io/keyfactor-pub/keyfactor" {\n  version     = "%s"\n  constraints = "%s"\n  hashes = [\n    "h1:fake=",\n  ]\n}\n' "$inst" "$ver" >> .lock.new
    mv .lock.new .terraform.lock.hcl
    exit 0 ;;
  version)
    v=$(awk '/^provider "registry.terraform.io\/keyfactor-pub\/keyfactor"/ { inb = 1 } inb && $1 == "version" { gsub(/"/, "", $3); print $3; exit }' .terraform.lock.hcl 2>/dev/null)
    [ -z "${FAKETF_DEVOVERRIDE:-}" ] || echo "Warning: Provider development overrides are in effect" >&2
    printf '{"terraform_version":"1.17.3","platform":"linux_amd64","provider_selections":{"registry.terraform.io/keyfactor-pub/keyfactor":"%s"}}\n' "$v"
    exit 0 ;;
  state) exit 0 ;;
  *) echo "fake terraform: $*"; exit 0 ;;
esac
EOF
chmod +x "$T/relbin/fakecurl" "$T/relbin/fakegh" "$T/relbin/fakegpg" "$T/relbin/terraform"

mkrelzip() { # mkrelzip <abs out> <binary content> [extra zip entry name to add as ../evil style: "name"]
  local out=$1 content=$2 d
  d=$(mktemp -d "$T/z.XXXXXX")
  printf '%s\n' "$content" > "$d/terraform-provider-keyfactor"; chmod +x "$d/terraform-provider-keyfactor"
  printf 'MIT\n' > "$d/LICENSE"; printf 'readme\n' > "$d/README.md"
  rm -f "$out"; ( cd "$d" && zip -q "$out" terraform-provider-keyfactor LICENSE README.md )
  rm -rf "$d"
}
mkrelweb() { # mkrelweb <dir> <zip> [sha256 to list for the zip]: SHA256SUMS (+ decoy platforms), its fake signature, the registry's key JSON
  local dir=$1 z=$2 sha=${3:-$(shasum -a 256 "$2" | cut -d' ' -f1)}
  mkdir -p "$dir"; cp "$z" "$dir/$RZIP"
  { printf '%s  %s\n' "$sha" "$RZIP"
    printf '%064d  terraform-provider-keyfactor_%s_windows_amd64.zip\n' 7 "$RV"
    printf '%064d  terraform-provider-keyfactor_%s_manifest.json\n' 8 "$RV"; } > "$dir/$RSUMS"
  printf 'fakesig:%s\n' "$(shasum -a 256 "$dir/$RSUMS" | cut -d' ' -f1)" > "$dir/$RSUMS.sig"
  jq -n --arg id "$RKEYID" '{signing_keys: {gpg_public_keys: [{key_id: $id, ascii_armor: "-----BEGIN PGP PUBLIC KEY BLOCK-----\nfake\n-----END PGP PUBLIC KEY BLOCK-----"}]}}' > "$dir/registry.json"
}
RBIN1="stand-in provider binary #1 for $RV"
mkrelzip "$REL/good.zip" "$RBIN1"
mkrelweb "$WEB" "$REL/good.zip"
RBIN1_SHA=$(printf '%s\n' "$RBIN1" | shasum -a 256 | cut -d' ' -f1)
RZIP_SHA=$(shasum -a 256 "$REL/good.zip" | cut -d' ' -f1)

relenv() { # relenv <command...>: the release-provider seams pointed at the fakes; linux/amd64 whatever the host is
  env PATH="$T/relbin:$PATH" RELEASE_OS=linux RELEASE_ARCH=amd64 RELEASE_CURL="$T/relbin/fakecurl" RELEASE_GH="$T/relbin/fakegh" RELEASE_GPG="$T/relbin/fakegpg" \
      FAKECURL_ROOT="${FAKEWEB:-$WEB}" FAKECURL_LOG="$REL/curl.log" FAKEGH_LOG="$REL/gh.log" FAKEGPG_LOG="$REL/gpg.log" FAKETF_LOG="$REL/tf.log" "$@"
}
rpx() { # rpx <want exit> <description> [pattern] -- <release-provider.sh args...>   (output in $T/rp.out)
  local want=$1 d=$2 pat=$3; shift 4
  relenv "$RP" "$@" > "$T/rp.out" 2>&1; local rc=$?
  if [ "$rc" -eq "$want" ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/rp.out"; }; then ok "$d"; else bad "$d" "exit $rc (want $want); wanted /$pat/ in: $(head -c 700 "$T/rp.out")"; fi
}
R1=$REL/root1
: > "$REL/curl.log"; : > "$REL/gpg.log"
rpx 0 "fetch: a good release downloads, verifies and is laid out" 'HARNESS-RELEASE-PROVIDER-FETCH: ok' -- fetch --version "$RV" --root "$R1"
MZ=$R1/$RV/mirror/registry.terraform.io/keyfactor-pub/keyfactor/$RZIP
check "fetch: the zip is in the packed filesystem-mirror layout (<mirror>/registry.terraform.io/keyfactor-pub/keyfactor/terraform-provider-keyfactor_<v>_<os>_<arch>.zip)" test -f "$MZ"
jqok "fetch: release.json records version, platform, zip sha256 and the binary's sha256" "$R1/$RV/release.json" ".version == \"$RV\" and .os == \"linux\" and .arch == \"amd64\" and .zip_sha256 == \"$RZIP_SHA\" and .binary_sha256 == \"$RBIN1_SHA\" and .tag == \"v$RV\""
jqok "fetch: ... and the signing key it was verified with (the registry's key id and fingerprint)" "$R1/$RV/release.json" ".signing_key_id == \"$RKEYID\" and .signing_fingerprint == \"$RFPR\""
check "fetch: the mirror zip is byte-identical to the download" cmp -s "$MZ" "$REL/good.zip"
RC1=$R1/$RV/terraformrc
check "fetch: the CLI config installs keyfactor from the mirror (filesystem_mirror, include = keyfactor only)" bash -c "grep -q 'filesystem_mirror' '$RC1' && grep -q 'path    = \"$R1/$RV/mirror\"' '$RC1' && grep -q 'include = \[\"registry.terraform.io/keyfactor-pub/keyfactor\"\]' '$RC1'"
check "fetch: ... and from nowhere else (direct { exclude = keyfactor })" bash -c "grep -q 'exclude = \[\"registry.terraform.io/keyfactor-pub/keyfactor\"\]' '$RC1'"
nogrep "fetch: ... with no dev_overrides" dev_overrides "$RC1"
check "fetch: the signing key came from the registry's download API for the host's os/arch" grep -q 'registry.terraform.io/v1/providers/keyfactor-pub/keyfactor/2.9.2/download/linux/amd64' "$REL/curl.log"
check "fetch: the release assets came from the GitHub release of that tag" grep -q "github.com/keyfactor-pub/terraform-provider-keyfactor/releases/download/v$RV/$RZIP" "$REL/curl.log"
gh_dirs=$(sed -n 's/^GNUPGHOME=\([^ ]*\) .*/\1/p' "$REL/gpg.log" | sort -u)
{ [ -n "$gh_dirs" ] && ! echo "$gh_dirs" | grep -q "$HOME/.gnupg" && ! echo "$gh_dirs" | while read -r g; do [ -e "$g" ] && echo present; done | grep -q present; } && ok "fetch: gpg ran only in throwaway GNUPGHOME directories (never ~/.gnupg), and they are gone afterwards" || bad "gpg homes: $gh_dirs"
nz=$(grep -c "$RZIP" "$REL/curl.log")
rpx 0 "fetch again: unchanged remote -> verified, zip not downloaded again" 'unchanged since the last fetch' -- fetch --version "$RV" --root "$R1"
[ "$(grep -c "$RZIP" "$REL/curl.log")" = "$nz" ] && ok "fetch again: no second zip download" || bad "zip downloaded again"
rpx 0 "verify: the laid-out release re-verifies offline" 'verified offline' -- verify --version "$RV" --root "$R1"

# tamper with each thing verify checks, one at a time (and put it back)
tamper() { # tamper <description> <file> <cmd that damages it> <verify output pattern>
  local d=$1 f=$2 cmd=$3 pat=$4
  cp "$f" "$f.keep"; eval "$cmd"
  relenv "$RP" verify --version "$RV" --root "$R1" > "$T/rp.out" 2>&1; local rc=$?
  mv "$f.keep" "$f"
  if [ "$rc" -ne 0 ] && grep -q -- "$pat" "$T/rp.out"; then ok "verify: $d"; else bad "verify: $d" "exit $rc, wanted /$pat/ in: $(head -c 500 "$T/rp.out")"; fi
}
tamper "a mirror zip changed after verification is refused" "$MZ" "echo x >> '$MZ'" "sha256"
tamper "a CLI config with dev_overrides added is refused" "$RC1" "printf 'provider_installation {\n  dev_overrides {\n    \"keyfactor-pub/keyfactor\" = \"/x\"\n  }\n}\n' > '$RC1'" "CLI config"
tamper "a SHA256SUMS changed after verification is refused (its signature no longer holds)" "$R1/$RV/download/$RSUMS" "echo '$(printf '%064d' 1)  other.zip' >> '$R1/$RV/download/$RSUMS'" "SHA256SUMS\|signature"
tamper "a release.json that claims another zip sha is refused" "$R1/$RV/release.json" "jq '.zip_sha256 = \"$(printf '%064d' 5)\"' '$R1/$RV/release.json' > '$R1/$RV/release.json.n' && mv '$R1/$RV/release.json.n' '$R1/$RV/release.json'" "sha256"
rpx 0 "verify: ... and all of it is back to good" 'verified offline' -- verify --version "$RV" --root "$R1"

# failures: nothing may be laid out
FAILROOT=$REL/rootf; rm -rf "$FAILROOT"
nolay() { [ ! -e "$FAILROOT/$RV" ] && ok "$1" || bad "$1" "$(ls "$FAILROOT" 2>&1 | head -3)"; }
# a zip whose checksum is not the signed one
mkrelzip "$REL/other.zip" "a different binary"; mkrelweb "$REL/web_badsum" "$REL/other.zip" "$RZIP_SHA"
FAKEWEB=$REL/web_badsum rpx 1 "fetch: a zip that does not match the signed SHA256SUMS is refused" 'checksum mismatch' -- fetch --version "$RV" --root "$FAILROOT"
nolay "... and nothing is laid out"
FAKEGPG_MODE=bad rpx 1 "fetch: a bad signature is refused" 'not a good signature' -- fetch --version "$RV" --root "$FAILROOT"
nolay "... and nothing is laid out"
FAKEGPG_FPR=1111111111111111111111111111111111111111 rpx 1 "fetch: a good signature by a key that is NOT the registry's signing key is refused" 'not the signing key the registry lists' -- fetch --version "$RV" --root "$FAILROOT"
nolay "... and nothing is laid out"
FAKEGPG_MODE=expired rpx 1 "fetch: a signature by an expired key is refused" 'not a good signature by a valid key' -- fetch --version "$RV" --root "$FAILROOT"
RELEASE_PIN_KEY_ID=0000000000000000 rpx 1 "fetch: RELEASE_PIN_KEY_ID that the registry does not list is refused" 'is not among the signing keys the registry lists' -- fetch --version "$RV" --root "$FAILROOT"
RELEASE_PIN_KEY_ID=98970f90a263f58e rpx 0 "fetch: RELEASE_PIN_KEY_ID naming the registry's key (any case) is accepted" 'signature: GOOD' -- fetch --version "$RV" --root "$REL/root_pin"
FAKEGPG_IMPORT=fail rpx 1 "fetch: a signing key that cannot be imported leaves nothing to verify with: refused" 'not a good signature by a valid key' -- fetch --version "$RV" --root "$FAILROOT"
FAKEGPG_IMPORT=noagent rpx 0 "fetch: gpg --import exiting non-zero only because no gpg-agent is reachable (a sandbox) is not fatal: the verification decides" 'signature: GOOD' -- fetch --version "$RV" --root "$REL/root_noagent"
# SHA256SUMS changed after it was signed: the fake signature is bound to the content, as a real one is
cp "$WEB/$RSUMS" "$REL/sums.keep"; echo "$(printf '%064d' 3)  extra.zip" >> "$WEB/$RSUMS"
rpx 1 "fetch: a SHA256SUMS that does not match its signature is refused" 'not a good signature' -- fetch --version "$RV" --root "$FAILROOT"
cp "$REL/sums.keep" "$WEB/$RSUMS"
grep -v "$RZIP" "$WEB/$RSUMS" > "$REL/web_nolist"; mkdir -p "$REL/web_nolist.d"; cp "$WEB"/* "$REL/web_nolist.d/"; cp "$REL/web_nolist" "$REL/web_nolist.d/$RSUMS"
printf 'fakesig:%s\n' "$(shasum -a 256 "$REL/web_nolist.d/$RSUMS" | cut -d' ' -f1)" > "$REL/web_nolist.d/$RSUMS.sig"
FAKEWEB=$REL/web_nolist.d rpx 1 "fetch: a SHA256SUMS that does not list this host's zip is refused" 'lists .* 0 times' -- fetch --version "$RV" --root "$FAILROOT"
FAKECURL_FAIL=/v1/providers rpx 1 "fetch: no signing key from the registry -> refused" 'cannot fetch the signing key' -- fetch --version "$RV" --root "$FAILROOT"
RELEASE_FETCH_TOOL=curl FAKECURL_FAIL=SHA256SUMS.sig rpx 1 "fetch: the signature file cannot be downloaded -> refused" 'cannot download' -- fetch --version "$RV" --root "$FAILROOT"
RELEASE_FETCH_TOOL=curl FAKECURL_FAIL=.zip rpx 1 "fetch: the zip cannot be downloaded -> refused" 'cannot download' -- fetch --version "$RV" --root "$FAILROOT"
nolay "... and nothing is laid out after any of these failures"
: > "$REL/gh.log"
FAKECURL_FAIL=/releases/ rpx 0 "fetch: curl cannot get the release (a draft?) -> gh release download is used" 'HARNESS-RELEASE-PROVIDER-FETCH: ok' -- fetch --version "$RV" --root "$REL/root_gh"
check "fetch: ... and gh was asked for the three assets of that tag in that repo" bash -c "grep -c 'release download v$RV -R keyfactor-pub/terraform-provider-keyfactor' '$REL/gh.log' | grep -q '^3\$'"
RELEASE_FETCH_TOOL=curl FAKECURL_FAIL=/releases/ rpx 1 "fetch: RELEASE_FETCH_TOOL=curl never falls back to gh" 'cannot download' -- fetch --version "$RV" --root "$REL/root_nogh"
# the package itself
d=$(mktemp -d "$T/z.XXXXXX"); mkdir -p "$d/x"; printf 'x\n' > "$d/terraform-provider-keyfactor"; printf 'evil\n' > "$d/evil"; ( cd "$d/x" && zip -q "$d/unsafe.zip" ../evil ../terraform-provider-keyfactor 2>/dev/null )
mkrelweb "$REL/web_unsafe" "$d/unsafe.zip"
FAKEWEB=$REL/web_unsafe rpx 1 "fetch: a zip with a path that could escape its directory is refused" 'unsafe path' -- fetch --version "$RV" --root "$FAILROOT"
d2=$(mktemp -d "$T/z.XXXXXX"); printf 'MIT\n' > "$d2/LICENSE"; ( cd "$d2" && zip -q "$d2/nobin.zip" LICENSE ); mkrelweb "$REL/web_nobin" "$d2/nobin.zip"
FAKEWEB=$REL/web_nobin rpx 1 "fetch: a zip with no provider binary is refused" 'no terraform-provider-keyfactor binary' -- fetch --version "$RV" --root "$FAILROOT"
nolay "... and nothing is laid out"
# a tag that was re-cut (a new zip behind the same tag) replaces what was fetched
mkrelzip "$REL/recut.zip" "stand-in provider binary #2 for $RV"; mkrelweb "$REL/web_recut" "$REL/recut.zip"
nz=$(grep -c "$RZIP" "$REL/curl.log")
FAKEWEB=$REL/web_recut rpx 0 "fetch: a re-cut tag (new zip, same version) is fetched again and replaces the old one" 'HARNESS-RELEASE-PROVIDER-FETCH: ok' -- fetch --version "$RV" --root "$R1"
{ [ "$(grep -c "$RZIP" "$REL/curl.log")" -gt "$nz" ] && jq -e ".zip_sha256 == \"$(shasum -a 256 "$REL/recut.zip" | cut -d' ' -f1)\"" "$R1/$RV/release.json" >/dev/null; } && ok "fetch: ... release.json now describes the new zip" || bad "re-cut tag not replaced"
rpx 0 "verify: the replaced release verifies" 'verified offline' -- verify --version "$RV" --root "$R1"

echo "== release mode: PROVIDER_VERSION is validated and required"
for badv in v2.10.0-rc.9 2.10 2.10.0+meta '2.10.0;touch x' '../x' ''; do
  relenv "$RP" fetch --version "$badv" --root "$FAILROOT" > "$T/rp.out" 2>&1; rc=$?
  { [ $rc -eq 2 ] && { [ -z "$badv" ] || [ ! -e "$FAILROOT/$badv" ]; }; } && ok "release-provider.sh fetch refuses --version '$badv' (exit 2, nothing fetched)" || bad "fetch --version '$badv': rc=$rc $(head -c 200 "$T/rp.out")"
done
relenv "$RP" fetch --root "$FAILROOT" > "$T/rp.out" 2>&1; [ $? -eq 2 ] && grep -q 'PROVIDER_VERSION is empty' "$T/rp.out" && ok "release-provider.sh fetch without --version is a usage error" || bad "fetch without --version"
[ -z "$(relenv "$RP" check-version 2.10.0-rc.9)" ] && [ -z "$(relenv "$RP" check-version 2.10.0)" ] && [ -n "$(relenv "$RP" check-version v2.10.0)" ] && ok "check-version: x.y.z[-pre] passes, a leading v does not" || bad "check-version"
mm() { make -C "$1" "${@:2}" > "$T/mm.out" 2>&1; mmrc=$?; }
mmx() { local want=$1 d=$2 pat=$3; if { [ "$want" = fail ] && [ "$mmrc" -ne 0 ]; } || { [ "$want" != fail ] && [ "$mmrc" -eq "$want" ]; }; then if [ -z "$pat" ] || grep -q -- "$pat" "$T/mm.out"; then ok "$d"; return; fi; fi; bad "$d" "exit $mmrc (want $want); wanted /$pat/ in: $(head -c 500 "$T/mm.out")"; }
mm "$TREE" harness PROVIDER_MODE=release KEYFACTOR_ENV_FILE="$T/env.sg.kind";                          mmx fail "make harness PROVIDER_MODE=release without PROVIDER_VERSION stops at once" 'needs PROVIDER_VERSION'
mm "$DM" init PROVIDER_MODE=release KEYFACTOR_ENV_FILE="$T/env.sg.kind";                                mmx fail "a demo's make init in release mode without PROVIDER_VERSION stops at once" 'needs PROVIDER_VERSION'
mm "$TREE" harness PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE="$T/env.sg.kind";                    mmx fail "PROVIDER_VERSION without PROVIDER_MODE=release is refused (it would silently test another provider)" 'only PROVIDER_MODE=release uses it'
mm "$TREE" harness PROVIDER_MODE=release PROVIDER_VERSION=v2.10.0 KEYFACTOR_ENV_FILE="$T/env.sg.kind"; mmx fail "a leading v in PROVIDER_VERSION is refused" 'is not a release version'
mm "$TREE" harness PROVIDER_MODE=release 'PROVIDER_VERSION=2.10.0;touch /tmp/pwned' KEYFACTOR_ENV_FILE="$T/env.sg.kind"; mmx fail "shell metacharacters in PROVIDER_VERSION are refused before anything is expanded" 'characters other than'
mm "$TREE" harness PROVIDER_MODE=relase PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE="$T/env.sg.kind"; mmx fail "a misspelt PROVIDER_MODE is refused, not taken for registry" 'is not one of registry, dev, release'
mm "$TREE" release-provider-fetch;                                                                       mmx 2 "make release-provider-fetch without PROVIDER_VERSION is a usage error" 'PROVIDER_VERSION=.* is required'
mm "$DM" build PROVIDER_MODE=release PROVIDER_VERSION=2.10.0-rc.9;                                       mmx fail "make build in release mode refuses: nothing is built locally" 'never builds the provider'

echo "== release mode through make: fetch, init, the exact version, the post-init assertions"
cp "$TFDIR"/certificate_collection_demo/*.tf "$DM/"
cmp -s "$TFDIR/certificate_collection_demo/main.tf" "$DM/main.tf" && grep -q 'version = "~> 2.9"' "$DM/main.tf" && ok "the demo under test keeps the committed constraint (~> 2.9)" || bad "demo main.tf"
rm -rf "$TREE/.provider-release" "$DM/.terraform" "$DM/.terraform.lock.hcl" "$DM/.tf-init.log" "$DM"/terraform.tfstate* "$DM"/.harness-lab*
: > "$REL/curl.log"
mkdir -p "$(dirname "$TREE")/scripts"; cp "$(dirname "$TFDIR")/scripts/verify-published-deps.sh" "$(dirname "$TREE")/scripts/"
relmake() { relenv make -C "$@" > "$T/mm.out" 2>&1; mmrc=$?; }
relmake "$TREE" release-provider-fetch PROVIDER_VERSION=$RV;  mmx 0 "make release-provider-fetch PROVIDER_VERSION=... fetches and verifies" 'HARNESS-RELEASE-PROVIDER-FETCH: ok'
check "... into terraform/.provider-release/<version>/ (gitignored)" test -f "$TREE/.provider-release/$RV/release.json"
check ".gitignore keeps the fetched releases, the override file and the marker out of git" bash -c "cd '$TFDIR/..' && git check-ignore -q terraform/.provider-release/$RV/release.json && git check-ignore -q terraform/certificate_collection_demo/zz_release_provider_override.tf && git check-ignore -q terraform/certificate_collection_demo/.harness-release-provider"
relmake "$TREE" release-provider-verify PROVIDER_VERSION=$RV; mmx 0 "make release-provider-verify re-verifies offline" 'verified offline'

# init: good
RIN=(PROVIDER_MODE=release PROVIDER_VERSION=$RV)
rm -f "$REL/tf.log"
relmake "$DM" init "${RIN[@]}"; mmx 0 "make init in release mode: terraform installs the verified release and the assertions pass" 'HARNESS-RELEASE-PROVIDER: ok version='"$RV"' source=filesystem-mirror'
check "... the assertion line carries the zip's sha256 and the installed binary's sha256 (the same as the verified binary's)" grep -q "zip_sha256=$(jq -r .zip_sha256 "$TREE/.provider-release/$RV/release.json") binary_sha256=$(jq -r .binary_sha256 "$TREE/.provider-release/$RV/release.json") " "$T/mm.out"
check "... terraform ran with the release CLI config (no dev_overrides rc)" grep -q "terraform init.*TF_CLI_CONFIG_FILE=.*/terraform/.provider-release/$RV/terraformrc" "$REL/tf.log"
check "... through the exact-version override file" bash -c "grep -q 'version = \"$RV\"' '$DM/zz_release_provider_override.tf' && grep -q 'source  = \"keyfactor-pub/keyfactor\"' '$DM/zz_release_provider_override.tf'"
cmp -s "$TFDIR/certificate_collection_demo/main.tf" "$DM/main.tf" && ok "... and the committed demo .tf is untouched" || bad "main.tf changed"
check "... the lock file pins exactly the release" grep -q "version     = \"$RV\"" "$DM/.terraform.lock.hcl"
check "... a marker records that this directory ran in release mode" test -f "$DM/.harness-release-provider"
# the assertions fail closed
rm -rf "$DM/.terraform" "$DM/.terraform.lock.hcl"
FAKETF_INSTALL_VERSION=2.9.2 relmake "$DM" init "${RIN[@]}"; mmx fail "init that installs another version than PROVIDER_VERSION fails" 'HARNESS-RELEASE-PROVIDER-INVALID: version='"$RV"'.* instead of v'"$RV"
rm -rf "$DM/.terraform" "$DM/.terraform.lock.hcl"
FAKETF_DEVOVERRIDE=1 relmake "$DM" init "${RIN[@]}"; mmx fail "init under a leaked dev_overrides CLI config fails (\"Provider development overrides are in effect\")" 'HARNESS-RELEASE-PROVIDER-INVALID:.*development overrides'
rm -rf "$DM/.terraform" "$DM/.terraform.lock.hcl"
FAKETF_TAMPER=1 relmake "$DM" init "${RIN[@]}"; mmx fail "init whose installed binary is not the verified one fails (sha256 mismatch)" 'HARNESS-RELEASE-PROVIDER-INVALID:.*not the one in the verified zip'
# a stale lock entry / installed copy of another version cannot survive an init
rm -rf "$DM/.terraform" "$DM/.terraform.lock.hcl"; mkdir -p "$DM/.terraform/providers/registry.terraform.io/keyfactor-pub/keyfactor/2.9.2/linux_amd64"
printf 'provider "registry.terraform.io/keyfactor-pub/keyfactor" {\n  version     = "2.9.2"\n  constraints = "~> 2.9"\n  hashes = [\n    "h1:old=",\n  ]\n}\n\nprovider "registry.terraform.io/hashicorp/tls" {\n  version     = "4.0.5"\n  hashes = [\n    "h1:tls=",\n  ]\n}\n' > "$DM/.terraform.lock.hcl"
relmake "$DM" init "${RIN[@]}"; mmx 0 "init after a registry-mode run (lock entry 2.9.2, installed 2.9.2): re-installs from the release mirror" 'HARNESS-RELEASE-PROVIDER: ok'
check "... the other providers' lock entries are kept" grep -q 'registry.terraform.io/hashicorp/tls' "$DM/.terraform.lock.hcl"
[ ! -e "$DM/.terraform/providers/registry.terraform.io/keyfactor-pub/keyfactor/2.9.2" ] && ok "... and no installed copy of another version is left" || bad "2.9.2 still installed"
# a mirror that was changed after verification stops everything, init included
RMZ=$TREE/.provider-release/$RV/mirror/registry.terraform.io/keyfactor-pub/keyfactor/$RZIP
cp "$RMZ" "$RMZ.keep"; echo x >> "$RMZ"
relmake "$DM" init "${RIN[@]}"; mmx fail "init refuses a mirror that no longer verifies, before terraform runs" 'sha256'
mv "$RMZ.keep" "$RMZ"

# state belongs to a lab: the guard works in release mode
echo "== release mode keeps the state-lab guard"
rm -f "$FAKETF_LOG"; rm -f "$DM"/terraform.tfstate* "$DM"/.harness-lab*
dm lab-apply; dmx 0 "(setup) a kind-lab apply creates state and marker"
rm -f "$REL/tf.log"
relenv env FAKEKUBE_CONTEXTS="default named" FAKEKUBE_SERVER=https://10.0.0.25:6443 make -C "$DM" lab-plan "${RIN[@]}" KEYFACTOR_ENV_FILE="$T/env.sg.remote" > "$T/mm.out" 2>&1; mmrc=$?
{ [ "$mmrc" -ne 0 ] && grep -q 'REFUSING' "$T/mm.out" && ! grep -q ' plan' "$REL/tf.log" 2>/dev/null; } && ok "release mode: lab-plan against ANOTHER lab than the state's is refused and terraform never ran" || bad "release-mode guard: rc=$mmrc $(head -c 300 "$T/mm.out")"
rm -f "$DM"/terraform.tfstate* "$DM"/.harness-lab*

echo "== release mode: the override file is removed, and leftovers are cleaned in other modes"
check "(the override is still there after the init above)" test -f "$DM/zz_release_provider_override.tf"
relenv "$RP" override-remove --demo "$DM"
{ [ ! -e "$DM/zz_release_provider_override.tf" ] && [ -f "$DM/.harness-release-provider" ] && [ -f "$DM/main.tf" ]; } && ok "override-remove deletes the override file only (marker and the demo's own files stay)" || bad "override-remove"
printf '{"version":4,"resources":[{"mode":"managed","type":"keyfactor_certificate","name":"mine","instances":[]}]}\n' > "$DM/terraform.tfstate"
env PATH="$T/relbin:$PATH" RELEASE_OS=linux RELEASE_ARCH=amd64 FAKETF_LOG="$REL/tf.log" make -C "$TREE" certificate_collection_demo-cleanup DEMOS=certificate_collection_demo "${RIN[@]}" KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/mm.out" 2>&1
check "<demo>-cleanup in release mode runs the demo's cleanup through the release terraform" grep -q 'HARNESS-CLEANUP: demo=certificate_collection_demo' "$T/mm.out"
{ [ ! -e "$DM/zz_release_provider_override.tf" ]; } && ok "... and leaves no override file behind" || bad "cleanup left the override"
rm -f "$DM"/terraform.tfstate* "$DM"/.harness-lab*
dry=$(make -C "$TREE" -n certificate_collection_demo-lifecycle-body "${RIN[@]}" KEYFACTOR_ENV_FILE="$T/env.sg.kind" DEMOS=certificate_collection_demo 2>&1)
echo "$dry" | grep -q 'release-provider.sh fetch --version "2.10.0-rc.9"' && echo "$dry" | grep -q 'RELEASE_PROVIDER_PREPARED' && ok "lifecycle (standalone): fetches and verifies the release first unless a harness did (dry run)" || bad "lifecycle fetch wiring: $(echo "$dry" | head -c 300)"
echo "$dry" | grep -q 'release-provider.sh deps-check --version "2.10.0-rc.9"' && ok "... and checks the release binary's dependencies against its tag" || bad "lifecycle deps-check wiring"
[ "$(echo "$dry" | grep -c 'release-provider.sh override-remove --demo ".*/certificate_collection_demo"')" -ge 2 ] && ok "... and removes the override after a failed init and after the lifecycle (twice in the recipe)" || bad "override-remove wiring: $(echo "$dry" | grep -c override-remove)"
# release-clean and the clean-up of a release run's leftovers in another mode
relenv "$RP" override-write --version "$RV" --demo "$DM"
mkdir -p "$DM/.terraform/providers/registry.terraform.io/keyfactor-pub/keyfactor/$RV/linux_amd64" "$DM/.terraform/providers/registry.terraform.io/hashicorp/tls/4.0.5"
printf 'provider "registry.terraform.io/keyfactor-pub/keyfactor" {\n  version     = "%s"\n  hashes = [\n    "h1:x=",\n  ]\n}\n\nprovider "registry.terraform.io/hashicorp/tls" {\n  version     = "4.0.5"\n  hashes = [\n    "h1:tls=",\n  ]\n}\n' "$RV" > "$DM/.terraform.lock.hcl"
make -C "$DM" terraformrc PROVIDER_MODE=registry > "$T/mm.out" 2>&1; mmrc=$?
{ [ $mmrc -eq 0 ] && [ ! -e "$DM/zz_release_provider_override.tf" ] && [ ! -e "$DM/.harness-release-provider" ] && ! grep -q 'keyfactor-pub/keyfactor' "$DM/.terraform.lock.hcl" && grep -q 'hashicorp/tls' "$DM/.terraform.lock.hcl" && [ ! -e "$DM/.terraform/providers/registry.terraform.io/keyfactor-pub/keyfactor" ] && [ -d "$DM/.terraform/providers/registry.terraform.io/hashicorp/tls" ]; } \
  && ok "a registry-mode run in a directory a release run touched removes the override, marker, keyfactor lock entry and installed copy, and keeps other providers" || bad "registry-mode cleanup: rc=$mmrc $(cat "$DM/.terraform.lock.hcl" 2>&1 | head -5)"
relenv "$RP" override-write --version "$RV" --demo "$DM"
make -C "$DM" release-clean > "$T/mm.out" 2>&1
{ [ ! -e "$DM/zz_release_provider_override.tf" ] && [ ! -e "$DM/.harness-release-provider" ]; } && ok "make release-clean removes the override and the marker" || bad "release-clean"
rm -rf "$DM/.terraform" "$DM/.terraform.lock.hcl" "$DM/.tf-init.log"
make -C "$TREE" release-clean-all DEMOS="certificate_collection_demo zz_demo" > "$T/mm.out" 2>&1 && ok "make release-clean-all runs over the demos (a no-op where no release run happened)" || bad "release-clean-all"

echo "== release mode: make harness (fetch first, nothing starts when the release is bad), summary, classification"
grep -v "Provider development overrides are in effect" "$FIX/green.log" > "$REL/rel.green.log"
printf '%s\n' "- Installing keyfactor-pub/keyfactor v$RV..." "- Installed keyfactor-pub/keyfactor v$RV (unauthenticated)" "HARNESS-RELEASE-PROVIDER: ok version=$RV source=filesystem-mirror zip_sha256=$RZIP_SHA binary_sha256=$RBIN1_SHA installed=/x/terraform-provider-keyfactor" >> "$REL/rel.green.log"
rm -rf "$TREE/.provider-release" "$MARK" "$T/results.jsonl"; rm -f "$T"/logs/relpass-* "$T"/logs/certificate_collection_demo-* "$T/harness-results.rel"
relenv make -C "$TREE" harness DEMOS=certificate_collection_demo "${RIN[@]}" RELEASE_DEPS_CHECK=0 RESULTS_FILE="$T/harness-results.rel" HARNESS_MAKE="$T/fakemake" FAKE_FIXTURE="$REL/rel.green.log" KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/mm.out" 2>&1; mmrc=$?
{ [ $mmrc -eq 0 ] && grep -q 'HARNESS-RELEASE-PROVIDER-FETCH: ok' "$T/mm.out" && grep -q "^certificate_collection_demo,PASS" "$T/harness-results.rel"; } && ok "make harness PROVIDER_MODE=release: fetches the release first, then runs the demos (here a fake lifecycle) and records PASS" || bad "harness release: rc=$mmrc $(tail -c 500 "$T/mm.out")"
check "harness: RELEASE_DEPS_CHECK=0 is announced, never silent" grep -q 'WARNING: RELEASE_DEPS_CHECK=0' "$T/mm.out"
check "harness: the closing summary names the provider (release version, zip sha256, binary sha256, signing key)" grep -q "^Provider: release v$RV, ONLY from the GitHub release tag (zip sha256 $RZIP_SHA, binary sha256 $RBIN1_SHA, signed by key $RKEYID)" "$T/mm.out"
SUMJ=$(ls -t "$T"/logs/*.summary.json 2>/dev/null | head -1)
jqok "summary.json records the provider mode, version, zip sha256 and binary sha256" "$SUMJ" ".mode == \"release\" and .provider.mode == \"release\" and .provider.version == \"$RV\" and .provider.zip_sha256 == \"$RZIP_SHA\" and .provider.binary_sha256 == \"$RBIN1_SHA\" and .provider.tag == \"v$RV\""
jqok "... and the run's status is PASS" "$SUMJ" '.status == "PASS"'
jq -e ".provider_version == \"$RV\" and .provider_zip_sha256 == \"$RZIP_SHA\" and .mode == \"release\"" "$T/results.jsonl" >/dev/null 2>&1 && ok "harness-results.jsonl carries provider_version and provider_zip_sha256" || bad "jsonl: $(tail -1 "$T/results.jsonl" | head -c 300)"
"$TREE/harness/format-summary.sh" "$SUMJ" 2>/dev/null | grep -q "provider: release v$RV zip sha256:${RZIP_SHA:0:12} binary sha256:${RBIN1_SHA:0:12}" && ok "the printed run summary names the release and the sha256s" || bad "format-summary"
# a release that cannot be fetched: NOTHING starts
rm -rf "$TREE/.provider-release" "$MARK" "$T/harness-results.rel2"
relenv env FAKECURL_FAIL=/v1/providers make -C "$TREE" harness DEMOS=certificate_collection_demo "${RIN[@]}" RESULTS_FILE="$T/harness-results.rel2" HARNESS_MAKE="$T/markmake" KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/mm.out" 2>&1; mmrc=$?
{ [ $mmrc -ne 0 ] && grep -q 'NOT RUN. The release provider 2.10.0-rc.9 could not be fetched and verified' "$T/mm.out" && [ ! -e "$MARK" ] && [ ! -e "$T/harness-results.rel2" ]; } && ok "make harness: a release that cannot be fetched and verified stops everything up front (NOT RUN, no demo started, no results file)" || bad "harness bad release: rc=$mmrc $(tail -c 400 "$T/mm.out")"
rm -rf "$TREE/.provider-release" "$MARK" "$T/harness-results.rel3"
relenv env RELEASE_REPO_URL="file://$REL/norepo" make -C "$TREE" harness DEMOS=certificate_collection_demo "${RIN[@]}" RESULTS_FILE="$T/harness-results.rel3" HARNESS_MAKE="$T/markmake" KEYFACTOR_ENV_FILE="$T/env.sg.kind" > "$T/mm.out" 2>&1; mmrc=$?
{ [ $mmrc -ne 0 ] && grep -q 'NOT RUN. The release binary.s dependencies do not match' "$T/mm.out" && [ ! -e "$MARK" ]; } && ok "make harness: without RELEASE_DEPS_CHECK=0 the dependency check runs (here it cannot: no tag repo) and, failing, nothing starts" || bad "harness deps-check gate: rc=$mmrc $(tail -c 400 "$T/mm.out")"

# classification through run.sh: the log must prove the release
RS=$TREE/harness/run.sh
relrun() { # relrun <fixture> <rc> <demo> [env...]
  local fx=$1 rc=$2 demo=$3; shift 3
  env FAKE_FIXTURE="$fx" FAKE_RC="$rc" HARNESS_MAKE="$T/fakemake" HARNESS_MODE=release HARNESS_PROVIDER_VERSION="$RV" HARNESS_RELEASE_ROOT="$R1" KEYFACTOR_ENV_FILE="$T/env.sg.kind" "$@" "$RS" "$demo"
}
# $R1 holds the re-cut release (zip sha differs from RZIP_SHA); the INVALID cases do not depend on it
relrun "$REL/rel.green.log" 0 relpass > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 0 ] && grep -q '^HARNESS relpass PASS ' "$T/out.rel"; } && ok "run.sh release: a log that proves the release (install lines + the ok line) is a PASS" || bad "release PASS: rc=$rc $(head -c 300 "$T/out.rel")"
{ printf -- "- Installing keyfactor-pub/keyfactor v2.9.2...\n"; grep -v "Provider development overrides are in effect" "$FIX/green.log"; } > "$REL/rel.wrongver.log"
relrun "$REL/rel.wrongver.log" 0 relwrong > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 4 ] && grep -q '^HARNESS relwrong INVALID ' "$T/out.rel"; } && ok "run.sh release: terraform installing another keyfactor version is INVALID (exit 4)" || bad "release wrong version: rc=$rc $(head -c 300 "$T/out.rel")"
{ cat "$REL/rel.green.log"; echo 'Warning: Provider development overrides are in effect'; } > "$REL/rel.dev.log"
relrun "$REL/rel.dev.log" 0 reldev > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 4 ] && grep -q '^HARNESS reldev INVALID ' "$T/out.rel"; } && ok "run.sh release: a leaked dev_overrides is INVALID (exit 4)" || bad "release dev overrides: rc=$rc"
grep -v "Provider development overrides are in effect" "$FIX/green.log" > "$REL/rel.noproof.log"
relrun "$REL/rel.noproof.log" 0 relnoproof > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 4 ] && grep -q '^HARNESS relnoproof INVALID ' "$T/out.rel" && grep -q 'unproven' "$T/out.rel"; } && ok "run.sh release: a green lifecycle whose log never proved the release is INVALID, not PASS" || bad "release no proof: rc=$rc $(head -c 300 "$T/out.rel")"
printf 'HARNESS-RELEASE-PROVIDER-INVALID: version=%s the installed provider binary (sha256 aa) is not the one in the verified zip (sha256 bb)\n' "$RV" > "$REL/rel.invalid.log"
relrun "$REL/rel.invalid.log" 1 relinvalid > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 1 ] && grep -q '^HARNESS relinvalid INVALID ' "$T/out.rel"; } && ok "run.sh release: the assertion's INVALID marker is INVALID even though the lifecycle failed (exit code kept)" || bad "release invalid marker: rc=$rc"
printf 'FAIL: something else broke\n' > "$REL/rel.fail.log"
relrun "$REL/rel.fail.log" 2 relfail > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 2 ] && grep -q '^HARNESS relfail FAIL ' "$T/out.rel"; } && ok "run.sh release: an ordinary failure before the provider was proved stays FAIL" || bad "release FAIL: rc=$rc"
env FAKE_FIXTURE="$REL/rel.green.log" HARNESS_MAKE="$T/fakemake" HARNESS_MODE=release KEYFACTOR_ENV_FILE="$T/env.sg.kind" "$RS" relnover > "$T/out.rel" 2>&1; rc=$?
{ [ $rc -eq 2 ] && grep -q 'needs HARNESS_PROVIDER_VERSION' "$T/out.rel"; } && ok "run.sh release without HARNESS_PROVIDER_VERSION: refused, nothing started" || bad "run.sh without version: rc=$rc"
make -C "$TFDIR" harness-classify-selftest > "$T/cls.out" 2>&1 && grep -q 'ok   mode=release exit=0 -> INVALID' "$T/cls.out" && ok "make harness-classify-selftest covers release mode" || bad "classify selftest: $(grep -c BAD "$T/cls.out") BAD lines"

echo "== release mode: deps-check (the release binary's dependencies vs its tag's go.mod/go.sum and commit; fake go, real git)"
if ! command -v go >/dev/null 2>&1 || ! command -v git >/dev/null 2>&1; then skp "deps-check needs git and go on PATH"; else
RGIT=$REL/tagrepo; rm -rf "$RGIT"; mkdir -p "$RGIT"
( cd "$RGIT" && git init -q . && printf 'module example.test/app\n\ngo 1.20\n\nrequire example.test/dep v1.0.0\n' > go.mod && printf 'example.test/dep v1.0.0 h1:FAKEDEPSUM=\nexample.test/dep v1.0.0/go.mod h1:FAKEMODSUM=\n' > go.sum \
  && git add -A && git -c user.name=t -c user.email=t@t.invalid commit -qm tag && git tag "v$RV" ) >/dev/null 2>&1
RTAGREV=$(git -C "$RGIT" rev-parse HEAD)
cat > "$T/relbin/fakego" <<'EOF'
#!/bin/bash
# FAKE `go version -m <file>`: the build information of a binary built from the tag repo's commit (FAKEGO_REV)
[ "$1 $2" = "version -m" ] || exit 1
printf '%s: go1.99\n\tpath\texample.test/app\n\tmod\texample.test/app\t(devel)\t\n\tdep\texample.test/dep\t%s\t%s\n\tbuild\tvcs=git\n\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=%s\n' "$3" "${FAKEGO_DEPVER:-v1.0.0}" "${FAKEGO_DEPSUM-h1:FAKEDEPSUM=}" "${FAKEGO_REV:-$RTAGREV}" "${FAKEGO_MODIFIED:-false}"
EOF
chmod +x "$T/relbin/fakego"
rm -rf "$REL/rootd"; relenv "$RP" fetch --version "$RV" --root "$REL/rootd" > /dev/null 2>&1
dc() { relenv env RELEASE_REPO_URL="${DC_REPO:-file://$RGIT}" GO="$T/relbin/fakego" RTAGREV="$RTAGREV" "$@"; }
dcx() { local want=$1 d=$2 pat=$3; shift 3; dc "$RP" deps-check --version "$RV" --root "$REL/rootd" "$@" > "$T/rp.out" 2>&1; local rc=$?; if [ "$rc" -eq "$want" ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/rp.out"; }; then ok "$d"; else bad "$d" "exit $rc (want $want); wanted /$pat/ in: $(head -c 600 "$T/rp.out")"; fi; }
dcx 0 "deps-check: the binary's deps match the tag's go.mod/go.sum and it was built from the tag's commit" 'HARNESS-RELEASE-PROVIDER-DEPS: ok'
jqok "deps-check: the result is recorded next to the release (deps, tag, commit)" "$REL/rootd/$RV/deps-check.json" ".ok == true and .deps == 1 and .tag == \"v$RV\" and .tag_commit == \"$RTAGREV\""
relenv "$RP" deps-summary --version "$RV" --root "$REL/rootd" | grep -q "^ok: 1 dependencies" && ok "deps-summary prints one line for the harness summary" || bad "deps-summary"
FAKEGO_DEPSUM= dcx 1 "deps-check: a binary whose dependency has no h1 sum (a vendored build) is refused" 'has no h1: sum'
FAKEGO_DEPVER=v1.1.0 dcx 1 "deps-check: a binary built with another dependency version than the tag's go.mod is refused" 'not at the version'
FAKEGO_REV=0123456789abcdef0123456789abcdef01234567 dcx 1 "deps-check: a binary built from another commit than the tag's is refused" 'not the expected'
FAKEGO_MODIFIED=true dcx 0 "deps-check: vcs.modified=true (release pipelines that go mod tidy) is a warning, not a failure" 'warn vcs.modified=true'
relenv "$RP" deps-check --version 9.9.9 --root "$REL/rootd" > "$T/rp.out" 2>&1; [ $? -ne 0 ] && grep -q 'not fetched' "$T/rp.out" && ok "deps-check: a release that was not fetched is refused" || bad "deps-check, unfetched"
DC_REPO=file://$REL/norepo dc "$RP" deps-check --version "$RV" --root "$REL/rootd" > "$T/rp.out" 2>&1; [ $? -ne 0 ] && grep -q 'cannot fetch tag' "$T/rp.out" && ok "deps-check: a tag that cannot be fetched is refused" || bad "deps-check, no tag: $(head -c 200 "$T/rp.out")"
fi

echo "== release mode: the signature against a REAL gpg and throwaway keys (needs a gpg-agent; skipped without one)"
RG=$(mktemp -d "${TMPDIR:-/tmp}/kf-realgpg.XXXXXX") && chmod 700 "$RG"
rg() { GNUPGHOME=$RG gpg --batch --no-tty --pinentry-mode loopback --passphrase '' "$@"; }
if command -v gpg >/dev/null 2>&1 && rg --quick-gen-key 'Release Test Signer <rt@test.invalid>' ed25519 sign never >/dev/null 2>&1; then
  RGFPR=$(rg --list-keys --with-colons rt@test.invalid 2>/dev/null | awk -F: '/^fpr/ { print $10; exit }'); RGID=${RGFPR: -16}
  rg --quick-gen-key 'Other Signer <os@test.invalid>' ed25519 sign never >/dev/null 2>&1
  OFPR=$(rg --list-keys --with-colons os@test.invalid 2>/dev/null | awk -F: '/^fpr/ { print $10; exit }')
  RGW=$REL/web_realgpg; mkdir -p "$RGW"; cp "$REL/good.zip" "$RGW/$RZIP"
  printf '%s  %s\n' "$RZIP_SHA" "$RZIP" > "$RGW/$RSUMS"
  rg --detach-sign --yes -u "$RGFPR" -o "$RGW/$RSUMS.sig" "$RGW/$RSUMS" 2>/dev/null
  jq -n --arg id "$RGID" --arg armor "$(rg --armor --export "$RGFPR")" '{signing_keys: {gpg_public_keys: [{key_id: $id, ascii_armor: $armor}]}}' > "$RGW/registry.json"
  rgfetch() { env PATH="$T/relbin:$PATH" RELEASE_OS=linux RELEASE_ARCH=amd64 RELEASE_CURL="$T/relbin/fakecurl" FAKECURL_ROOT="${1}" FAKECURL_LOG="$REL/curl.log" "$RP" fetch --version "$RV" --root "$2" > "$T/rp.out" 2>&1; }
  rgfetch "$RGW" "$REL/root_real"; rc=$?
  { [ $rc -eq 0 ] && grep -q 'signature: GOOD, made by' "$T/rp.out"; } && ok "real gpg: a genuine signature by the registry's key verifies, in a throwaway GNUPGHOME" || bad "real gpg good: rc=$rc $(head -c 500 "$T/rp.out")"
  RGB=$REL/web_realgpg_bad; rm -rf "$RGB"; cp -R "$RGW" "$RGB"; echo "$(printf '%064d' 9)  extra.zip" >> "$RGB/$RSUMS"
  rgfetch "$RGB" "$REL/root_real_bad"; rc=$?
  { [ $rc -ne 0 ] && grep -q 'not a good signature' "$T/rp.out" && [ ! -e "$REL/root_real_bad/$RV" ]; } && ok "real gpg: SHA256SUMS changed after signing -> BAD signature, refused" || bad "real gpg tampered: rc=$rc $(head -c 500 "$T/rp.out")"
  RGO=$REL/web_realgpg_other; rm -rf "$RGO"; cp -R "$RGW" "$RGO"; rg --detach-sign -u "$OFPR" --yes -o "$RGO/$RSUMS.sig" "$RGO/$RSUMS" 2>/dev/null
  rgfetch "$RGO" "$REL/root_real_other"; rc=$?
  { [ $rc -ne 0 ] && [ ! -e "$REL/root_real_other/$RV" ]; } && ok "real gpg: a valid signature by a key the registry does not list is refused (no such key / not the registry's)" || bad "real gpg other key: rc=$rc $(head -c 500 "$T/rp.out")"
else
  skp "real gpg: no gpg-agent could start here (a sandbox?); the fake-gpg tests above cover the flow, the real-key check did not run"
fi
GNUPGHOME=$RG gpgconf --kill all >/dev/null 2>&1; rm -rf "$RG"
rm -rf "$TREE/.provider-release" "$DM"/*.tf "$DM/.terraform" "$DM/.terraform.lock.hcl"
