#!/usr/bin/env bash
# Tests for scripts/docs-gate.sh and .claude/hooks/docs-gate.sh against a
# throwaway repository fixture (run via `make test-docs-gate`). Needs only
# bash, git and jq; no network, lab or provider build. The real marker
# directory is never touched (DOCS_GATE_MARKER_DIR points into the fixture).
set -uo pipefail

SRC=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
PASS=0
FAIL=0

ok() { PASS=$((PASS + 1)); echo "  ok   $1"; }
bad() { FAIL=$((FAIL + 1)); echo "  FAIL $1"; [ -n "${2:-}" ] && echo "       $2"; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
R=$T/repo
O=$T/other
mkdir -p "$R" "$O"
git -C "$O" init -q -b main

# ---- fixture repository ---------------------------------------------------
git -C "$R" init -q -b main
mkdir -p "$R/scripts" "$R/.claude/hooks" "$R/docs/resources" "$R/examples/resources/keyfactor_foo" "$R/keyfactor"
cp "$SRC/scripts/docs-gate.sh" "$R/scripts/"
cp "$SRC/.claude/hooks/docs-gate.sh" "$R/.claude/hooks/"
echo "# index" >"$R/docs/index.md"
echo "# foo" >"$R/docs/resources/foo.md"
echo "# bar" >"$R/docs/resources/bar.md"
echo 'resource "keyfactor_foo" "x" {}' >"$R/examples/resources/keyfactor_foo/resource.tf"
echo "# changelog" >"$R/CHANGELOG.md"
cat >"$R/keyfactor/provider.go" <<'EOF'
package keyfactor

func (p *provider) GetResources() map[string]int {
	return map[string]int{
		"keyfactor_foo": resourceFooType{},
		"keyfactor_bar": resourceBarType{},
	}
}
EOF
printf 'package keyfactor\n\ntype resourceFooType struct{}\n' >"$R/keyfactor/resource_keyfactor_foo.go"
printf 'package keyfactor\n\ntype resourceBarType struct{}\n' >"$R/keyfactor/resource_keyfactor_bar.go"
printf 'package keyfactor\n\nfunc helper() {}\n' >"$R/keyfactor/helpers.go"
git -C "$R" add -A
git -C "$R" -c commit.gpgsign=false commit -q -m init

export DOCS_GATE_MARKER_DIR=$T/markers
GATE=$R/scripts/docs-gate.sh
HOOK=$R/.claude/hooks/docs-gate.sh
commit() { git -C "$R" add -A && git -C "$R" -c commit.gpgsign=false commit -q -m "$1"; }

# run_hook <command> [cwd] -> stdout of the hook
run_hook() {
  jq -n --arg c "$1" --arg d "${2:-$R}" '{tool_name: "Bash", cwd: $d, tool_input: {command: $c}}' | "$HOOK"
}
denied() { jq -e '.hookSpecificOutput.permissionDecision == "deny"' <<<"$1" >/dev/null 2>&1; }

expect_deny() { # <label> <command> [cwd]
  local out
  out=$(run_hook "$2" "${3:-}")
  if denied "$out"; then ok "$1"; else bad "$1" "expected deny, got: ${out:-<empty>}"; fi
}
expect_allow() {
  local out
  out=$(run_hook "$2" "${3:-}")
  if [ -z "$out" ]; then ok "$1"; else bad "$1" "expected no output, got: $out"; fi
}

echo "== marker and scope (scripts/docs-gate.sh)"
if ! (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "no marker initially"; else bad "no marker initially"; fi
scope=$(cd "$R" && "$GATE" scope --json)
[ "$(jq -r .mode <<<"$scope")" = full ] && ok "no prior marker -> FULL scope" || bad "no prior marker -> FULL scope" "$scope"
[ "$(jq -r '.pages | index("docs/resources/bar.md") != null' <<<"$scope")" = true ] && ok "FULL scope lists every page" || bad "FULL scope lists every page"

(cd "$R" && "$GATE" mark >/dev/null) && ok "mark on a clean tree" || bad "mark on a clean tree"
if (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "marker matches current state"; else bad "marker matches current state"; fi
m=$(cat "$DOCS_GATE_MARKER_DIR"/*)
for k in hash head head_tree base mode pages reviewed_at; do
  jq -e "has(\"$k\")" <<<"$m" >/dev/null && ok "marker records $k" || bad "marker records $k"
done
[ "$(jq -r .mode <<<"$m")" = full ] && ok "first marker is mode=full" || bad "first marker is mode=full"

echo x >>"$R/docs/resources/foo.md"
if ! (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "uncommitted docs edit invalidates marker"; else bad "uncommitted docs edit invalidates marker"; fi
if ! (cd "$R" && "$GATE" mark >/dev/null 2>&1); then ok "mark refuses a dirty tree"; else bad "mark refuses a dirty tree"; fi
commit "edit foo docs"
if ! (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "docs commit invalidates marker"; else bad "docs commit invalidates marker"; fi
scope=$(cd "$R" && "$GATE" scope --json)
[ "$(jq -r .mode <<<"$scope")" = incremental ] && ok "docs change after a marker -> incremental" || bad "docs change after a marker -> incremental" "$scope"
[ "$(jq -c '.pages' <<<"$scope")" = '["CHANGELOG.md","docs/index.md","docs/resources/foo.md"]' ] \
  && ok "incremental pages = changed page + index + changelog" || bad "incremental pages" "$(jq -c .pages <<<"$scope")"

echo "// tweak" >>"$R/keyfactor/resource_keyfactor_bar.go"
commit "edit bar resource"
scope=$(cd "$R" && "$GATE" scope --json)
[ "$(jq -r '.pages | index("docs/resources/bar.md") != null' <<<"$scope")" = true ] \
  && [ "$(jq -r .mode <<<"$scope")" = incremental ] && ok "resource Go file change -> its page (incremental)" || bad "resource Go file change -> its page" "$(jq -c . <<<"$scope")"

(cd "$R" && "$GATE" mark >/dev/null) && ok "incremental mark" || bad "incremental mark"
m=$(ls -t "$DOCS_GATE_MARKER_DIR"/* | head -1 | xargs cat)
[ "$(jq -r .mode <<<"$m")" = incremental ] && [ "$(jq -r '.base != null' <<<"$m")" = true ] && ok "marker records mode=incremental and base" || bad "marker mode/base" "$m"

echo "// shared" >>"$R/keyfactor/helpers.go"
commit "edit shared helper"
scope=$(cd "$R" && "$GATE" scope --json)
[ "$(jq -r .mode <<<"$scope")" = full ] && [ "$(jq -r '.pages | length' <<<"$scope")" -ge 4 ] && ok "shared Go file change -> FULL" || bad "shared Go file change -> FULL" "$(jq -c . <<<"$scope")"

echo "// unrelated" >"$R/keyfactor/x_test.go"
commit "test only"
(cd "$R" && "$GATE" mark --waived 'user waived finding F1: reason' >/dev/null) && ok "mark with waiver" || bad "mark with waiver"
m=$(ls -t "$DOCS_GATE_MARKER_DIR"/* | head -1 | xargs cat)
[ "$(jq -r .waived <<<"$m")" = 'user waived finding F1: reason' ] && ok "waiver recorded in marker" || bad "waiver recorded" "$m"

git -C "$R" -c commit.gpgsign=false commit -q --amend -m "reworded only"
if (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "message-only amend keeps marker (keyed on content, not SHA)"; else bad "message-only amend keeps marker"; fi
echo "// amended content" >>"$R/docs/index.md"
git -C "$R" add -A && git -C "$R" -c commit.gpgsign=false commit -q --amend --no-edit
if ! (cd "$R" && "$GATE" check-marker >/dev/null 2>&1); then ok "content amend invalidates marker"; else bad "content amend invalidates marker"; fi

echo "== worktrees share one marker directory"
git -C "$R" worktree add -q "$T/wt" -b wt-branch
want=$(cd "$R" && git rev-parse --path-format=absolute --git-common-dir)/docs-review
got=$(cd "$T/wt" && env -u DOCS_GATE_MARKER_DIR scripts/docs-gate.sh marker-dir)
[ "$got" = "$want" ] && ok "worktree marker dir = common git dir" || bad "worktree marker dir" "got $got want $want"

echo "== hook (.claude/hooks/docs-gate.sh)"
export DOCS_GATE_CHECK_CMD=true
# Current state: amended docs, no marker for it.
expect_deny "git push without marker is blocked" "git push origin main"
expect_deny "block message names tf-docs-reviewer" "git push"
out=$(run_hook "git push")
[[ "$(jq -r .hookSpecificOutput.permissionDecisionReason <<<"$out")" == *tf-docs-reviewer* ]] && ok "deny reason points at tf-docs-reviewer" || bad "deny reason points at tf-docs-reviewer"
expect_allow "git status is not gated" "git status"
expect_allow "git push --help is not gated" "git push --help"
expect_allow "git push --dry-run is not gated" "git push --dry-run origin main"
expect_allow "git commit message mentioning git push is not gated" 'git commit -m "do not git push yet"'
expect_allow "echo of the words is not gated" 'echo "git push"'
expect_allow "git log --grep push is not gated" "git log --grep push"
expect_deny "git -C <repo> push from another cwd" "git -C $R push origin main" "$T"
expect_deny "chained with &&" "make build && git push origin main"
expect_deny "chained with ;" "echo hi; git push"
expect_deny "env prefix" "GIT_SSH_COMMAND=ssh git push"
expect_deny "cd then push" "cd $R && git push" "$T"
expect_deny "subshell" "(git push)"
expect_deny "bash -c wrapper" "bash -c 'git push origin main'"
expect_deny "eval wrapper" 'eval "git push"'
expect_deny "git -c opt push" "git -c push.default=current push"
expect_deny "gh pr create" "gh pr create --title x --body y"
expect_deny "gh pr merge" "gh pr merge 12 --squash"
expect_allow "gh pr view is not gated" "gh pr view 12"
expect_allow "gh pr create --help is not gated" "gh pr create --help"
expect_allow "other repository is not gated" "git -C $O push origin main"
expect_allow "cd other repository then push is not gated" "cd $O && git push" "$R"

# Valid marker for the current state.
(cd "$R" && "$GATE" mark >/dev/null)
expect_allow "git push allowed with a matching marker" "git push origin main"
expect_allow "gh pr create allowed with a matching marker" "gh pr create --title x"
expect_allow "chained push allowed with a matching marker" "make test && git push"

# docs-check failing blocks even with a marker.
out=$(DOCS_GATE_CHECK_CMD=false run_hook "git push")
if denied "$out" && [[ "$(jq -r .hookSpecificOutput.permissionDecisionReason <<<"$out")" == *"docs-check"* ]]; then ok "failing docs-check blocks even with a marker"; else bad "failing docs-check blocks" "$out"; fi

# A docs change after the marker blocks again.
echo "// new" >>"$R/docs/resources/bar.md"
expect_deny "uncommitted docs change after marker blocks" "git push"
commit "docs change"
expect_deny "committed docs change after marker blocks" "git push"

# Non-Bash tools and malformed input never block.
out=$(jq -n '{tool_name: "Edit", tool_input: {file_path: "x"}}' | "$HOOK")
[ -z "$out" ] && ok "non-Bash tool ignored" || bad "non-Bash tool ignored" "$out"

echo
echo "docs-gate tests: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
