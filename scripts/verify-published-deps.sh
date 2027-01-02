#!/bin/bash
# verify-published-deps.sh --binary <file> --expect-rev <sha> [options]
#
# Proves, from the build information Go embeds in a binary (`go version -m`), that the binary was built from PUBLISHED
# modules at a known commit: no vendor/ directory, no `replace` (a local checkout of go-client / go-client-sdk /
# kfc-auth symlinked in by vendor_dev.sh, a go.work), nothing but what go.mod and go.sum name. Fails CLOSED: any
# doubt is a failure. Used by `make verify-published-deps`, by `make testint-rc` (scripts/testint-rc.sh) and by
# PROVIDER_MODE=release (terraform/harness/release-provider.sh deps-check, on the binary of a GitHub release).
#
# Fails unless ALL of these hold:
#   1. every `dep` line has an `h1:` sum. A vendored build (-mod=vendor) records no sums, a build against a
#      local replace has none either, so a missing sum fails.
#   2. no `=>` line: a replace directive was in force for some dependency.
#   3. every dependency is at exactly the version go.mod requires, and `<path> <version> <sum>` is a line of
#      go.sum (so the module that was compiled is the one the checksum database would vouch for).
#   4. go.mod has no `replace` directive.
#   5. `-mod=vendor` appears nowhere in the build information.
#   6. the main module's vcs.revision is --expect-rev (a prefix of at least 7 hex digits is accepted).
#      A binary with no vcs.revision fails, except with --allow-missing-vcs, which is for `go test -c` binaries
#      (Go stamps no VCS information on those; the caller must establish the commit another way).
#   vcs.modified=true is a WARNING (the release pipeline's own `go mod tidy` can leave the tree dirty), a failure with
#   --require-clean.
#
# Options: --gomod <file> (default go.mod), --gosum <file> (default go.sum), --json <file> (write the result),
# --quiet (print only failures and the verdict). Environment: GO (default go).
# Exit: 0 verified, 1 not verified, 2 usage.
set -u
BINARY=""; EXPECT_REV=""; GOMOD=go.mod; GOSUM=go.sum; ALLOW_MISSING_VCS=0; REQUIRE_CLEAN=0; JSON=""; QUIET=0
GO=${GO:-go}
usage() { sed -n '2,29p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
while [ $# -gt 0 ]; do
  case $1 in
    --binary)            BINARY=${2:-}; shift 2 ;;
    --expect-rev)        EXPECT_REV=${2:-}; shift 2 ;;
    --gomod)             GOMOD=${2:-}; shift 2 ;;
    --gosum)             GOSUM=${2:-}; shift 2 ;;
    --allow-missing-vcs) ALLOW_MISSING_VCS=1; shift ;;
    --require-clean)     REQUIRE_CLEAN=1; shift ;;
    --json)              JSON=${2:-}; shift 2 ;;
    --quiet)             QUIET=1; shift ;;
    -h|--help)           usage ;;
    *) echo "verify-published-deps: unknown option: $1" >&2; exit 2 ;;
  esac
done
[ -n "$BINARY" ]     || { echo "verify-published-deps: --binary <file> is required" >&2; exit 2; }
[ -n "$EXPECT_REV" ] || { echo "verify-published-deps: --expect-rev <commit sha> is required (the commit the binary must have been built from)" >&2; exit 2; }
[[ $EXPECT_REV =~ ^[0-9a-fA-F]{7,40}$ ]] || { echo "verify-published-deps: --expect-rev '$EXPECT_REV' is not a commit sha (7 to 40 hex digits)" >&2; exit 2; }
[ -f "$BINARY" ] || { echo "verify-published-deps: FAIL: $BINARY does not exist" >&2; exit 1; }
[ -f "$GOMOD" ]  || { echo "verify-published-deps: FAIL: $GOMOD does not exist" >&2; exit 1; }
[ -f "$GOSUM" ]  || { echo "verify-published-deps: FAIL: $GOSUM does not exist" >&2; exit 1; }
command -v "$GO" >/dev/null 2>&1 || { echo "verify-published-deps: FAIL: '$GO' is required" >&2; exit 1; }

T=$(mktemp -d "${TMPDIR:-/tmp}/kf-vpd.XXXXXX") || exit 1
trap 'rm -rf "$T"' EXIT
fails=$T/fails; warns=$T/warns; : > "$fails"; : > "$warns"
say()  { [ "$QUIET" = 1 ] || echo "$*"; }
fail() { echo "  FAIL $*" >&2; echo "$*" >> "$fails"; }
warn() { echo "  warn $*"; echo "$*" >> "$warns"; }

info=$("$GO" version -m "$BINARY" 2>&1) || { echo "verify-published-deps: FAIL: go version -m $BINARY failed: $info" >&2; exit 1; }
printf '%s\n' "$info" > "$T/info"
say "verify-published-deps: $BINARY"

# go.mod requirements ("path version") and go.sum module sums ("path version sum"), without go.mod-only lines
awk '
  /^require[ \t]*\(/ { inreq = 1; next }
  inreq && /^\)/    { inreq = 0; next }
  inreq             { sub(/\/\/.*/, ""); if (NF >= 2) print $1 " " $2; next }
  /^require[ \t]+/  { sub(/\/\/.*/, ""); if (NF >= 3) print $2 " " $3 }
' "$GOMOD" > "$T/req"
awk '$2 !~ /\/go\.mod$/ { print $1 " " $2 " " $3 }' "$GOSUM" > "$T/sum"
[ -s "$T/req" ] || fail "no require lines were found in $GOMOD"
if grep -qE '^[[:space:]]*replace[[:space:]]|^[[:space:]]*replace\(' "$GOMOD"; then fail "$GOMOD has replace directive(s): $(grep -E '^[[:space:]]*replace' "$GOMOD" | head -3 | tr '\n' ';')"; fi

ndeps=0; last=""; rev=""; modified=""; bad=0
while IFS=$'\t ' read -r kind a b c; do
  case $kind in
    dep)
      ndeps=$((ndeps + 1)); last="$a $b"
      case $c in
        h1:*) ;;
        *) fail "dependency $a $b has no h1: sum in the binary (a vendored or locally replaced build records none)"; bad=1 ;;
      esac
      grep -Fxq "$a $b" "$T/req" || { reqv=$(grep -F "$a " "$T/req" | head -1 | cut -d' ' -f2); fail "dependency $a $b is not at the version go.mod requires (${reqv:-it is not required at all})"; bad=1; }
      case $c in h1:*) grep -Fxq "$a $b $c" "$T/sum" || { fail "dependency $a $b $c is not a line of go.sum"; bad=1; } ;; esac ;;
    '=>')
      fail "replace in force: $last => $a $b (a local or substituted module was compiled in)"; bad=1 ;;
    build)
      case $a in
        vcs.revision=*) rev=${a#vcs.revision=} ;;
        vcs.modified=*) modified=${a#vcs.modified=} ;;
      esac ;;
  esac
done < "$T/info"

[ "$ndeps" -gt 0 ] || warn "the binary records no dependencies at all"
if [ "$bad" = 0 ] && [ "$ndeps" -gt 0 ]; then say "  ok   $ndeps dependencies: each has an h1: sum, is at the version go.mod requires, and is in go.sum"; fi
if grep -q '=>' "$T/info"; then :; else say "  ok   no replace in the binary's build information"; fi
if grep -qF -- '-mod=vendor' "$T/info"; then fail "-mod=vendor appears in the build information"; else say "  ok   no -mod=vendor"; fi

want=$(printf '%s' "$EXPECT_REV" | tr 'A-F' 'a-f')
if [ -n "$rev" ]; then
  rev_l=$(printf '%s' "$rev" | tr 'A-F' 'a-f')
  case $rev_l in
    "$want"*) say "  ok   vcs.revision $rev is the expected commit ($EXPECT_REV)" ;;
    *) fail "vcs.revision is $rev, not the expected $EXPECT_REV" ;;
  esac
elif [ "$ALLOW_MISSING_VCS" = 1 ]; then
  warn "the binary records no vcs.revision (a go test binary has none): the commit it was built from is NOT checked by this script"
else
  fail "the binary records no vcs.revision, so the commit it was built from cannot be checked (--allow-missing-vcs is for go test binaries only)"
fi
if [ "$modified" = true ]; then
  if [ "$REQUIRE_CLEAN" = 1 ]; then fail "vcs.modified=true: the binary was built from a modified tree"
  else warn "vcs.modified=true: the build tree had changes beyond the commit (release pipelines that run go mod tidy do this); the dependencies above are still checked against go.mod/go.sum"; fi
fi

nfail=$(grep -c . "$fails")
if [ -n "$JSON" ]; then
  jq -n --arg binary "$BINARY" --arg rev "$rev" --arg expect "$EXPECT_REV" --arg modified "$modified" --argjson deps "$ndeps" \
        --argjson ok "$([ "$nfail" -eq 0 ] && echo true || echo false)" \
        --slurpfile f <(jq -R . < "$fails") --slurpfile w <(jq -R . < "$warns") \
        '{ok: $ok, deps: $deps, binary: $binary, vcs_revision: (if $rev == "" then null else $rev end), expect_rev: $expect,
          vcs_modified: (if $modified == "" then null else ($modified == "true") end), failures: $f, warnings: $w}' > "$JSON" 2>/dev/null \
    || echo "verify-published-deps: could not write $JSON" >&2
fi
if [ "$nfail" -eq 0 ]; then echo "verify-published-deps: OK ($ndeps dependencies from published modules${rev:+, built from $rev})"; exit 0; fi
echo "verify-published-deps: FAILED ($nfail problem(s))" >&2
exit 1
