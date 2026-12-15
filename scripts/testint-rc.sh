#!/bin/bash
# testint-rc.sh --tag <tag> --env-file <file> [--test-name <regex>] [--timeout <duration>] [--build-only]
#
# The integration tests (TestInt*) of a RELEASE TAG, built the way a stranger would build them: a fresh clone at the
# tag, published modules only. `make testint-rc TAG=v2.10.0-rc.9 KEYFACTOR_ENV_FILE=~/.env_<lab>` runs this.
#
# Earlier test sessions silently built against a vendor/ directory (./vendor_dev.sh symlinks local checkouts of
# keyfactor-go-client, keyfactor-go-client-sdk and kfc-auth into it), so a green run said nothing about the tag. This
# script refuses to run unless it can show that did not happen. Everything below FAILS CLOSED, before any test starts:
#   1. a fresh `git clone --depth 1 --branch <tag>` into a scratch directory (never your working tree), HEAD is the
#      tag's commit, the tree is clean;
#   2. no vendor/ directory, and no go.work in the clone or in ANY ancestor directory; go.mod has no replace;
#   3. the Go environment is pinned and scrubbed: GOENV=off (your `go env -w` settings are ignored), GOWORK=off,
#      GOFLAGS=-mod=mod and nothing else, GOPROXY=https://proxy.golang.org,direct, GOSUMDB=sum.golang.org,
#      GONOSUMDB / GONOSUMCHECK / GONOPROXY / GOPRIVATE / GOINSECURE empty (checked with `go env`);
#   4. `go mod download` then `go mod verify` pass (every module in the build list matches go.sum);
#   5. `go test -c -o <bin> ./keyfactor/` and, for the revision check, `go build -o <bin> .`; go.mod and go.sum must be
#      untouched by the build (-mod=mod could otherwise rewrite them);
#   6. scripts/verify-published-deps.sh passes on BOTH binaries: every dependency has an h1: sum and is the version
#      go.mod/go.sum name, no replace, no -mod=vendor, and the provider binary's vcs.revision is the tag's commit.
#      (A `go test -c` binary carries no VCS information, so its commit is the clone's HEAD, established in step 1.)
# Only then are the tests run: the test binary, with TF_ACC=1 and the lab env file loaded the way `make testint-run`
# does (`set -a; . <env file>; set +a`), from the keyfactor/ package directory. The log header records the
# binary's `go version -m` output, so the run shows exactly which modules were compiled in.
#
# Options: --tag (required), --env-file (required unless --build-only), --test-name (default TestInt),
# --timeout (default 480m), --build-only (stop after step 6; no env file, no lab), --keep (keep the scratch clone).
# Environment: TESTINT_RC_REPO_URL (default https://github.com/keyfactor-pub/terraform-provider-keyfactor.git),
# TESTINT_RC_GOPROXY / TESTINT_RC_GOSUMDB (test seams for the selftest only; the make target never sets them),
# KEYFACTOR_K8S_CREDENTIALS_FILE and the rest of your environment reach the tests unchanged.
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
TAG=""; ENVFILE=""; TEST_NAME=TestInt; TIMEOUT=480m; BUILD_ONLY=0; KEEP=${TESTINT_RC_KEEP:-0}
REPO_URL=${TESTINT_RC_REPO_URL:-https://github.com/keyfactor-pub/terraform-provider-keyfactor.git}
usage() { sed -n '2,36p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
while [ $# -gt 0 ]; do
  case $1 in
    --tag)        TAG=${2:-}; shift 2 ;;
    --env-file)   ENVFILE=${2:-}; shift 2 ;;
    --test-name)  TEST_NAME=${2:-}; shift 2 ;;
    --timeout)    TIMEOUT=${2:-}; shift 2 ;;
    --build-only) BUILD_ONLY=1; shift ;;
    --keep)       KEEP=1; shift ;;
    -h|--help)    usage ;;
    *) echo "testint-rc: unknown option: $1" >&2; exit 2 ;;
  esac
done
[ -n "$TAG" ] || { echo "testint-rc: --tag <tag> is required (e.g. v2.10.0-rc.9)" >&2; exit 2; }
[[ $TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$ ]] || { echo "testint-rc: --tag '$TAG' is not a release tag (v<x.y.z>[-pre])" >&2; exit 2; }
[[ $TIMEOUT =~ ^[0-9]+[smh]$ ]] || { echo "testint-rc: --timeout '$TIMEOUT' is not a Go duration like 480m" >&2; exit 2; }
if [ "$BUILD_ONLY" != 1 ]; then
  [ -n "$ENVFILE" ] || { echo "testint-rc: --env-file <lab env file> is required (there is no default lab)" >&2; exit 2; }
  case $ENVFILE in "~/"*) ENVFILE=$HOME/${ENVFILE#"~/"} ;; esac
  [ -r "$ENVFILE" ] || { echo "testint-rc: FAIL: cannot read the env file $ENVFILE" >&2; exit 1; }
fi
for t in git go jq; do command -v "$t" >/dev/null 2>&1 || { echo "testint-rc: FAIL: '$t' is required" >&2; exit 1; }; done

TMPBASE=${TMPDIR:-/tmp}; TMPBASE=${TMPBASE%/}   # macOS's TMPDIR ends in a slash; a `//` in a path confuses Go's replace parsing
WORK=$(mktemp -d "$TMPBASE/kf-testint-rc.XXXXXX") || exit 1
OK=0
cleanup() { if [ "$KEEP" = 1 ] || [ "$OK" != 1 ]; then echo "testint-rc: scratch clone kept at $WORK/src"; else rm -rf "$WORK"; fi; }
trap cleanup EXIT
die() { echo "testint-rc: FAIL: $*" >&2; exit 1; }
say() { echo "testint-rc: $*"; }
SRC=$WORK/src

# ---- 1. a fresh clone at the tag -------------------------------------------------------------------------
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0
say "cloning $REPO_URL at $TAG into $SRC"
git clone --quiet --depth 1 --branch "$TAG" "$REPO_URL" "$SRC" 2>"$WORK/clone.err" || { sed 's/^/  git: /' "$WORK/clone.err" >&2; die "cannot clone $REPO_URL at $TAG"; }
REV=$(git -C "$SRC" rev-parse HEAD) || die "no HEAD in the clone"
TAGREV=$(git -C "$SRC" rev-parse "refs/tags/$TAG^{commit}" 2>/dev/null) || die "the clone has no tag $TAG"
[ "$REV" = "$TAGREV" ] || die "HEAD $REV is not tag $TAG ($TAGREV)"
[ -z "$(git -C "$SRC" status --porcelain)" ] || die "the fresh clone is not clean"

# ---- 2. nothing local can be picked up ---------------------------------------------------------------------
[ ! -e "$SRC/vendor" ] || die "$TAG has a vendor/ directory; a build here would not use the published modules"
d=$SRC
while :; do
  { [ -e "$d/go.work" ] || [ -e "$d/go.work.sum" ]; } && die "found a go.work at $d (the clone or one of its ancestors); it could redirect module resolution to local checkouts"
  [ "$d" = / ] && break
  d=$(dirname "$d")
done
if grep -Eq '^[[:space:]]*replace([[:space:]]|\()' "$SRC/go.mod"; then die "$TAG's go.mod has replace directive(s): $(grep -E '^[[:space:]]*replace' "$SRC/go.mod" | head -3 | tr '\n' ';')"; fi

# ---- 3. a pinned, scrubbed Go environment ----------------------------------------------------------------------
GOENVS=(GOENV=off GOWORK=off GOFLAGS=-mod=mod "GOPROXY=${TESTINT_RC_GOPROXY:-https://proxy.golang.org,direct}" "GOSUMDB=${TESTINT_RC_GOSUMDB:-sum.golang.org}"
        GONOSUMDB= GONOSUMCHECK= GONOPROXY= GOPRIVATE= GOINSECURE=)
goe() { ( cd "$SRC" && env "${GOENVS[@]}" go "$@" ); }
genv=$(goe env -json) || die "go env failed"
chk() { # <variable> <wanted>
  local got; got=$(printf '%s' "$genv" | jq -r --arg k "$1" '.[$k] // ""')
  [ "$got" = "$2" ] || die "go env $1 is '$got', want '$2'"
}
chk GOFLAGS -mod=mod; chk GONOSUMDB ""; chk GOPRIVATE ""; chk GOINSECURE ""; chk GONOPROXY ""
chk GOPROXY "${TESTINT_RC_GOPROXY:-https://proxy.golang.org,direct}"; chk GOSUMDB "${TESTINT_RC_GOSUMDB:-sum.golang.org}"
gw=$(printf '%s' "$genv" | jq -r '.GOWORK // ""')
{ [ -z "$gw" ] || [ "$gw" = off ]; } || die "go env GOWORK is '$gw' (a go.work is in effect)"

# ---- 4/5. verify the module graph, build -------------------------------------------------------------------------
say "go mod download + go mod verify"
goe mod download || die "go mod download failed"
goe mod verify >"$WORK/verify.out" 2>&1 || { cat "$WORK/verify.out" >&2; die "go mod verify failed"; }
mkdir -p "$WORK/bin"
TESTBIN=$WORK/bin/keyfactor.test
PROVBIN=$WORK/bin/terraform-provider-keyfactor
say "go test -c ./keyfactor/"
goe test -c -o "$TESTBIN" ./keyfactor/ || die "go test -c failed"
say "go build . (the provider binary, for the revision check)"
goe build -o "$PROVBIN" . || die "go build failed"
[ -z "$(git -C "$SRC" status --porcelain)" ] || { git -C "$SRC" status --short >&2; die "the build changed the tree (go.mod/go.sum are not self-consistent at $TAG)"; }

# ---- 6. what was compiled in -------------------------------------------------------------------------------------
echo "=============================================================="
say "tag $TAG  commit $REV"
say "repo $REPO_URL"
say "go $(goe version)"
say "go env: $(printf '%s' "$genv" | jq -r '[.GOENV, .GOWORK, .GOFLAGS, .GOPROXY, .GOSUMDB] | map(if . == "" then "(empty)" else . end) | join(" ")')"
say "test binary go version -m ($TESTBIN):"
go version -m "$TESTBIN" | sed 's/^/    /'
if command -v shasum >/dev/null 2>&1; then provsha=$(shasum -a 256 "$PROVBIN" | cut -d' ' -f1); else provsha=$(sha256sum "$PROVBIN" | cut -d' ' -f1); fi
say "provider binary sha256 $provsha"
echo "=============================================================="
say "verify-published-deps on the test binary"
"$HERE/verify-published-deps.sh" --binary "$TESTBIN" --gomod "$SRC/go.mod" --gosum "$SRC/go.sum" --expect-rev "$REV" --allow-missing-vcs || die "the test binary does not verify as built from published modules"
say "verify-published-deps on the provider binary (revision check)"
"$HERE/verify-published-deps.sh" --binary "$PROVBIN" --gomod "$SRC/go.mod" --gosum "$SRC/go.sum" --expect-rev "$REV" --require-clean || die "the provider binary does not verify as built from published modules at $TAG"

if [ "$BUILD_ONLY" = 1 ]; then OK=1; say "build-only: nothing was run against a lab"; exit 0; fi

# ---- run -------------------------------------------------------------------------------------------------------
say "running $TEST_NAME (timeout $TIMEOUT) with $ENVFILE"
( cd "$SRC/keyfactor" && set -a && . "$ENVFILE" && set +a && TF_ACC=1 exec "$TESTBIN" -test.run "$TEST_NAME" -test.v -test.count=1 -test.timeout "$TIMEOUT" )
rc=$?
[ "$rc" -ne 0 ] || OK=1
exit "$rc"
