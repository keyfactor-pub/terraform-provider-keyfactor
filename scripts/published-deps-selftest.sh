#!/bin/bash
# published-deps-selftest.sh -- offline tests of scripts/verify-published-deps.sh and scripts/testint-rc.sh.
# Run: make verify-published-deps-selftest   (also part of `make -C terraform harness-test`)
#
# No lab, no network, no credentials, nothing of the provider is built. A throwaway module "example.test/app" that
# depends on a throwaway module "example.test/dep" is built in the ways the real build can go wrong, and the checks
# must tell them apart:
#   clean (published module, sums)      -> accepted
#   built with -mod=vendor              -> rejected (a vendored build records no sums)
#   built with a `replace` to a local directory -> rejected (the binary records `=>`)
#   wrong commit / no commit info / dirty tree / go.sum or go.mod that disagree with the binary -> rejected or warned
# "example.test/dep" is served from a file:// GOPROXY made here, so the dependency has real h1: sums without any
# network and without touching your module cache (GOMODCACHE/GOCACHE point into the scratch directory).
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(dirname "$HERE")
VPD=$HERE/verify-published-deps.sh
TIRC=$HERE/testint-rc.sh
pass=0; fail=0; skip=0
ok()   { pass=$((pass + 1)); echo "ok   - $1"; }
bad()  { fail=$((fail + 1)); echo "FAIL - $1"; [ -n "${2:-}" ] && echo "       $2"; }
skp()  { skip=$((skip + 1)); echo "skip - $1"; }
finish() { echo; echo "passed: $pass  failed: $fail  skipped: $skip"; [ "$fail" -eq 0 ]; }

if ! command -v go >/dev/null 2>&1 || ! command -v git >/dev/null 2>&1 || ! command -v jq >/dev/null 2>&1 || ! command -v zip >/dev/null 2>&1; then
  skp "published-deps selftest needs go, git, jq and zip on PATH"; finish; exit $?
fi
TMPBASE=${TMPDIR:-/tmp}; TMPBASE=${TMPBASE%/}   # macOS's TMPDIR ends in a slash; a `//` in a replace path breaks Go
T=$(mktemp -d "$TMPBASE/kf-pubdeps-test.XXXXXX")
trap 'chmod -R u+w "$T" 2>/dev/null; rm -rf "$T"' EXIT

# a hermetic Go environment: own module cache, build cache, proxy; no checksum database; no toolchain download
export GOENV=off GOWORK=off GOFLAGS=-mod=mod GOPROXY=file://$T/proxy GOSUMDB=off GOMODCACHE=$T/mc GOCACHE=$T/gocache GOTOOLCHAIN=local
unset GOPRIVATE GONOSUMDB GOINSECURE GONOPROXY
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

# ---- the dependency, as a proxy would serve it ------------------------------------------------------------
P=$T/proxy/example.test/dep/@v
mkdir -p "$P" "$T/stage/example.test/dep@v1.0.0" "$T/stage2/example.test/dep@v1.1.0"
for v in 1.0.0 1.1.0; do
  s=$T/stage; [ "$v" = 1.1.0 ] && s=$T/stage2
  printf 'module example.test/dep\n\ngo 1.20\n' > "$s/example.test/dep@v$v/go.mod"
  printf 'package dep\n\nfunc Hello() string { return "hi %s" }\n' "$v" > "$s/example.test/dep@v$v/dep.go"
  day=01; [ "$v" = 1.1.0 ] && day=02
  printf '{"Version":"v%s","Time":"2020-01-%sT00:00:00Z"}' "$v" "$day" > "$P/v$v.info"
  printf 'module example.test/dep\n\ngo 1.20\n' > "$P/v$v.mod"
  ( cd "$s" && zip -qrD "$P/v$v.zip" example.test )
done
printf 'v1.0.0\nv1.1.0\n' > "$P/list"
# the same dependency as a local directory, for the `replace` case
mkdir -p "$T/dep_local"; printf 'module example.test/dep\n\ngo 1.20\n' > "$T/dep_local/go.mod"; printf 'package dep\n\nfunc Hello() string { return "local" }\n' > "$T/dep_local/dep.go"

# ---- the application ---------------------------------------------------------------------------------
gitc() { git -c user.name=selftest -c user.email=selftest@example.invalid "$@"; }
mkapp() { # mkapp <dir>: module example.test/app requiring example.test/dep v1.0.0, a main package and a keyfactor/ test package
  local d=$1; mkdir -p "$d/keyfactor"
  printf 'module example.test/app\n\ngo 1.20\n\nrequire example.test/dep v1.0.0\n' > "$d/go.mod"
  printf 'package main\n\nimport "example.test/dep"\n\nfunc main() { println(dep.Hello()) }\n' > "$d/main.go"
  printf 'package keyfactor\n\nimport (\n\t"fmt"\n\t"os"\n\t"testing"\n\n\t"example.test/dep"\n)\n\nfunc TestIntNoop(t *testing.T) {\n\tfmt.Printf("NOOP-TEST host=%%s tfacc=%%s dep=%%s\\n", os.Getenv("KEYFACTOR_HOSTNAME"), os.Getenv("TF_ACC"), dep.Hello())\n}\n' > "$d/keyfactor/noop_test.go"
  ( cd "$d" && git init -q . && go mod tidy >/dev/null 2>&1 && git add -A && gitc commit -qm app && git tag v1.0.0 )
}
APP=$T/app; mkapp "$APP"
REV=$(git -C "$APP" rev-parse HEAD)
( cd "$APP" && go build -o "$T/clean.bin" . && go test -c -o "$T/clean.test" ./keyfactor/ ) || { bad "setup: building the clean app failed"; finish; exit $?; }

# vendored build of the same commit (vendor/ is untracked, so the tree is dirty; the missing sums are what must be caught)
cp -R "$APP" "$T/app_vendor" && ( cd "$T/app_vendor" && go mod vendor && GOFLAGS=-mod=vendor go build -o "$T/vendor.bin" . ) || bad "setup: the vendored build failed"
# replace build: go.mod points the dependency at a local directory
cp -R "$APP" "$T/app_replace"
( cd "$T/app_replace" && printf 'replace example.test/dep => %s\n' "$T/dep_local" >> go.mod && go build -o "$T/replace.bin" . ) || bad "setup: the replace build failed"
# dirty build: an uncommitted change to a tracked file
cp -R "$APP" "$T/app_dirty"; ( cd "$T/app_dirty" && printf '\n// local edit\n' >> main.go && go build -o "$T/dirty.bin" . ) || bad "setup: the dirty build failed"
# go.mod / go.sum variants to check the binary against
sed 's/v1.0.0/v1.1.0/' "$APP/go.mod" > "$T/other.gomod"
sed 's/h1:[^ ]*/h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=/' "$APP/go.sum" > "$T/other.gosum"
cp "$T/app_replace/go.mod" "$T/replace.gomod"

v() { # v <expect exit> <description> [pattern] -- args for verify-published-deps.sh   (output in $T/v.out)
  local want=$1 d=$2 pat=$3; shift 3
  "$VPD" "$@" > "$T/v.out" 2>&1; local rc=$?
  if [ "$rc" -eq "$want" ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/v.out"; }; then ok "$d"; else bad "$d" "exit $rc (want $want); wanted /$pat/ in: $(head -c 600 "$T/v.out")"; fi
}
G="--gomod $APP/go.mod --gosum $APP/go.sum"

echo "== verify-published-deps.sh"
v 0 "a clean build from the published module passes (h1 sums, go.mod/go.sum agree, commit matches)" 'verify-published-deps: OK' --binary "$T/clean.bin" $G --expect-rev "$REV"
v 0 "... an abbreviated commit (12 digits) is accepted" 'OK' --binary "$T/clean.bin" $G --expect-rev "${REV:0:12}"
v 1 "a -mod=vendor build is rejected: its dependency records no h1: sum" 'has no h1: sum' --binary "$T/vendor.bin" $G --expect-rev "$REV"
v 1 "a build with a replace is rejected: the binary records =>" 'replace in force' --binary "$T/replace.bin" --gomod "$T/replace.gomod" --gosum "$T/app_replace/go.sum" --expect-rev "$REV"
v 1 "... and go.mod's replace directive alone is rejected, even for a clean binary" 'has replace directive' --binary "$T/clean.bin" --gomod "$T/replace.gomod" --gosum "$APP/go.sum" --expect-rev "$REV"
v 1 "a binary of another commit is rejected" 'not the expected' --binary "$T/clean.bin" $G --expect-rev 0123456789abcdef0123456789abcdef01234567
v 1 "a go test binary (no vcs.revision) is rejected by default" 'no vcs.revision' --binary "$T/clean.test" $G --expect-rev "$REV"
v 0 "... and accepted, with a warning, with --allow-missing-vcs" 'warn .*no vcs.revision' --binary "$T/clean.test" $G --expect-rev "$REV" --allow-missing-vcs
v 0 "a build of a modified tree passes with a warning (vcs.modified=true)" 'warn vcs.modified=true' --binary "$T/dirty.bin" $G --expect-rev "$REV"
v 1 "... and is rejected with --require-clean" 'built from a modified tree' --binary "$T/dirty.bin" $G --expect-rev "$REV" --require-clean
v 1 "a go.sum that does not list the binary's dependency sum is rejected" 'is not a line of' --binary "$T/clean.bin" --gomod "$APP/go.mod" --gosum "$T/other.gosum" --expect-rev "$REV"
v 1 "a go.mod that requires another version of the dependency is rejected" 'not at the version' --binary "$T/clean.bin" --gomod "$T/other.gomod" --gosum "$APP/go.sum" --expect-rev "$REV"
v 2 "no --binary is a usage error" '--binary' $G --expect-rev "$REV"
v 2 "no --expect-rev is a usage error (the commit must always be named)" '--expect-rev' --binary "$T/clean.bin" $G
v 2 "--expect-rev that is not a sha is a usage error" 'not a commit sha' --binary "$T/clean.bin" $G --expect-rev nope
v 1 "a binary that is not there is rejected" 'does not exist' --binary "$T/none.bin" $G --expect-rev "$REV"
v 1 "a file that is not a Go binary is rejected" 'go version -m' --binary "$APP/go.mod" $G --expect-rev "$REV"
"$VPD" --binary "$T/clean.bin" $G --expect-rev "$REV" --json "$T/v.json" >/dev/null 2>&1
{ jq -e '.ok == true and .deps == 1 and (.failures | length) == 0 and .vcs_revision == $r' --arg r "$REV" "$T/v.json" >/dev/null 2>&1; } && ok "--json records the verdict (ok, deps, revision)" || bad "--json: $(cat "$T/v.json" 2>/dev/null | head -c 300)"
"$VPD" --binary "$T/vendor.bin" $G --expect-rev "$REV" --json "$T/v2.json" >/dev/null 2>&1
{ jq -e '.ok == false and (.failures | length) >= 1' "$T/v2.json" >/dev/null 2>&1; } && ok "--json records a failure too" || bad "--json (failure): $(head -c 300 "$T/v2.json" 2>/dev/null)"

echo "== make verify-published-deps (root GNUmakefile)"
mk() { make -C "$ROOT" verify-published-deps "$@" > "$T/mk.out" 2>&1; mkrc=$?; }
mk BINARY="$T/clean.bin" EXPECT_REV="$REV" DEPS_GOMOD="$APP/go.mod" DEPS_GOSUM="$APP/go.sum"
{ [ $mkrc -eq 0 ] && grep -q 'verify-published-deps: OK' "$T/mk.out"; } && ok "the make target passes a clean binary" || bad "make target, clean: rc=$mkrc $(head -c 400 "$T/mk.out")"
mk BINARY="$T/vendor.bin" EXPECT_REV="$REV" DEPS_GOMOD="$APP/go.mod" DEPS_GOSUM="$APP/go.sum"
{ [ $mkrc -ne 0 ] && grep -q 'has no h1: sum' "$T/mk.out"; } && ok "the make target rejects a vendored binary" || bad "make target, vendored: rc=$mkrc $(head -c 400 "$T/mk.out")"
mk EXPECT_REV="$REV"
{ [ $mkrc -ne 0 ] && grep -q 'BINARY=' "$T/mk.out"; } && ok "the make target without BINARY fails (the Makefile's own BINARY variable is not a default)" || bad "make target, no BINARY: rc=$mkrc $(head -c 400 "$T/mk.out")"
mk BINARY="$T/clean.bin"
{ [ $mkrc -ne 0 ] && grep -q 'EXPECT_REV=' "$T/mk.out"; } && ok "the make target without EXPECT_REV fails" || bad "make target, no EXPECT_REV: rc=$mkrc $(head -c 400 "$T/mk.out")"
mk BINARY="$T/clean.test" EXPECT_REV="$REV" ALLOW_MISSING_VCS=1 DEPS_GOMOD="$APP/go.mod" DEPS_GOSUM="$APP/go.sum"
{ [ $mkrc -eq 0 ] && grep -q 'no vcs.revision' "$T/mk.out"; } && ok "the make target passes ALLOW_MISSING_VCS=1 for a go test binary" || bad "make target, test binary: rc=$mkrc $(head -c 400 "$T/mk.out")"

echo "== testint-rc.sh (a local git repo stands in for the GitHub repository; the 'lab' is a fake env file)"
printf 'KEYFACTOR_HOSTNAME=lab.fake.invalid\nKEYFACTOR_AUTH_CLIENT_SECRET=FAKE-NOT-A-SECRET\n' > "$T/lab.env"; chmod 600 "$T/lab.env"
export TESTINT_RC_GOPROXY=file://$T/proxy TESTINT_RC_GOSUMDB=off
tirc() { # tirc <repo dir> [args...]  (output in $T/t.out)
  local repo=$1; shift
  TESTINT_RC_REPO_URL=file://$repo "$TIRC" --tag v1.0.0 "$@" > "$T/t.out" 2>&1; trc=$?
}
t() { # t <expect exit> <description> [pattern]
  local want=$1 d=$2 pat=${3:-}
  if [ "$trc" -eq "$want" ] && { [ -z "$pat" ] || grep -q -- "$pat" "$T/t.out"; }; then ok "$d"; [ -z "${SELFTEST_VERBOSE:-}" ] || sed "s/^/        | /" "$T/t.out"; else bad "$d" "exit $trc (want $want); wanted /$pat/ in: $(tail -c 700 "$T/t.out")"; fi
}
tirc "$APP" --env-file "$T/lab.env" --test-name TestIntNoop
t 0 "a clean tag builds, passes verify-published-deps on both binaries, then runs the tests" 'NOOP-TEST host=lab.fake.invalid tfacc=1 dep=hi 1.0.0'
grep -q '^testint-rc: tag v1.0.0  commit '"$REV" "$T/t.out" && grep -q 'dep.*example.test/dep.*v1.0.0.*h1:' "$T/t.out" && ok "... and the log header records the tag, the commit and the test binary's go version -m (dependencies with sums)" || bad "header: $(head -c 600 "$T/t.out")"
grep -q 'verify-published-deps on the provider binary' "$T/t.out" && grep -qc 'verify-published-deps: OK' "$T/t.out" && ok "... the provider binary was verified too (revision check)" || bad "provider binary verification missing"
GOFLAGS=-mod=vendor GOPRIVATE=example.test GONOSUMDB=example.test GOWORK=/nonexistent/go.work tirc "$APP" --env-file "$T/lab.env" --test-name TestIntNoop
t 0 "GOFLAGS=-mod=vendor, GOPRIVATE, GONOSUMDB and GOWORK in the caller's environment cannot leak into the build (they are scrubbed)" 'NOOP-TEST'
tirc "$APP" --build-only
t 0 "--build-only builds and verifies without an env file and runs nothing" 'build-only: nothing was run against a lab'
grep -q NOOP-TEST "$T/t.out" && bad "--build-only ran the tests" || ok "... no test ran"
tirc "$APP" --env-file "$T/missing.env" --test-name TestIntNoop
t 1 "a missing env file stops before anything is cloned or built" 'cannot read the env file'
tirc "$APP"
t 2 "no env file at all is a usage error (there is no default lab)" '--env-file'
TESTINT_RC_REPO_URL=file://$APP "$TIRC" --tag 2.0.0 --env-file "$T/lab.env" > "$T/t.out" 2>&1; trc=$?
t 2 "a tag without the leading v is a usage error" 'not a release tag'

cp -R "$APP" "$T/repo_vendor"
( cd "$T/repo_vendor" && go mod vendor && git add -A && gitc commit -qm vendor && git tag -f v1.0.0 >/dev/null )
tirc "$T/repo_vendor" --env-file "$T/lab.env" --test-name TestIntNoop
t 1 "a tag that carries a vendor/ directory is refused" 'has a vendor/ directory'
grep -q NOOP-TEST "$T/t.out" && bad "the vendored tag's tests ran" || ok "... and no test ran"

cp -R "$APP" "$T/repo_work"
( cd "$T/repo_work" && printf 'go 1.20\n\nuse .\n' > go.work && git add -A && gitc commit -qm work && git tag -f v1.0.0 >/dev/null )
tirc "$T/repo_work" --env-file "$T/lab.env" --test-name TestIntNoop
t 1 "a tag that carries a go.work is refused" 'found a go.work'

cp -R "$APP" "$T/repo_replace"
( cd "$T/repo_replace" && printf 'replace example.test/dep => %s\n' "$T/dep_local" >> go.mod && git add -A && gitc commit -qm replace && git tag -f v1.0.0 >/dev/null )
tirc "$T/repo_replace" --env-file "$T/lab.env" --test-name TestIntNoop
t 1 "a tag whose go.mod has a replace is refused" 'has replace directive'

cp -R "$APP" "$T/repo_sum"
( cd "$T/repo_sum" && sed -i.bak 's/h1:[^ ]*/h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=/' go.sum && rm -f go.sum.bak && git add -A && gitc commit -qm badsum && git tag -f v1.0.0 >/dev/null )
tirc "$T/repo_sum" --env-file "$T/lab.env" --test-name TestIntNoop
t 1 "a tag whose go.sum disagrees with the modules is refused before any test runs" 'checksum mismatch'
grep -q NOOP-TEST "$T/t.out" && bad "the bad-go.sum tag's tests ran" || ok "... and no test ran"

# a go.work in an ANCESTOR of the clone is found too: point the scratch directory below a directory that has one
mkdir -p "$T/withwork/sub"; printf 'go 1.20\n' > "$T/withwork/go.work"
TMPDIR=$T/withwork/sub tirc "$APP" --env-file "$T/lab.env" --test-name TestIntNoop
t 1 "a go.work in an ancestor directory of the clone is refused" 'found a go.work at'

finish
