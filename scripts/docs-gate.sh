#!/usr/bin/env bash
# docs-gate.sh -- shared logic for the provider docs gate (see "Docs gate" in
# CLAUDE.md). Called by the Makefile (docs-review-*) and by the Claude Code
# hook .claude/hooks/docs-gate.sh. Needs bash, git, jq and a sha256 tool.
#
# Subcommands:
#   state-hash            hash of docs/ + examples/ (working tree) + HEAD tree
#   marker-dir            directory holding review markers (untracked, under
#                         the git common dir, shared by all worktrees)
#   check-marker          exit 0 if a marker exists for the current state
#   status                human-readable marker status; exit 1 if missing
#   scope [--json]        pages the tf-docs-reviewer agent must review
#   mark [--mode full|incremental] [--waived TEXT]
#                         write the review marker for the current state.
#                         ONLY the tf-docs-reviewer agent calls this, and only
#                         after a clean review (or with the user's explicit,
#                         quoted waiver passed via --waived).
#   all-pages             every reviewable page
#
# Environment: DOCS_GATE_MARKER_DIR overrides the marker directory (tests).
set -euo pipefail

ROOT=$(git rev-parse --show-toplevel)
cd "$ROOT"

die() { echo "docs-gate: $*" >&2; exit 2; }

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi | awk '{print $1}'
}

marker_dir() {
  if [ -n "${DOCS_GATE_MARKER_DIR:-}" ]; then
    printf '%s\n' "$DOCS_GATE_MARKER_DIR"
  else
    printf '%s/docs-review\n' "$(git rev-parse --path-format=absolute --git-common-dir)"
  fi
}

# Hash of the HEAD tree plus the content of every docs/ and examples/ file in
# the working tree (tracked, modified or untracked). HEAD's tree changes on any
# commit or amend, so a marker cannot outlive the state it was written for.
state_hash() {
  local tree f
  tree=$(git rev-parse 'HEAD^{tree}')
  {
    printf 'tree %s\n' "$tree"
    git ls-files -z --cached --others --exclude-standard -- docs examples \
      | LC_ALL=C sort -zu \
      | while IFS= read -r -d '' f; do
          [ -f "$f" ] || continue
          printf '%s  %s\n' "$(sha256 <"$f")" "$f"
        done
  } | sha256
}

# Every page the reviewer covers in a full review: docs/**/*.md (not
# screenshots) plus CHANGELOG.md.
all_pages() {
  {
    echo docs/index.md
    find docs -name '*.md' -not -path 'docs/screenshots/*' 2>/dev/null | LC_ALL=C sort
    echo CHANGELOG.md
  } | awk '!seen[$0]++' | while IFS= read -r p; do if [ -f "$p" ]; then echo "$p"; fi; done
}

# "<go file><TAB><doc page>" for every resource / data source registered in
# keyfactor/provider.go, found by locating the file(s) that define the
# registered type. Anything this cannot map is treated as shared code.
go_page_map() {
  [ -f keyfactor/provider.go ] || return 0
  local kind name type f
  awk '
    /GetResources\(/   { kind = "resources" }
    /GetDataSources\(/ { kind = "data-sources" }
    /^}/               { kind = "" }
    kind != "" && match($0, /"keyfactor_[a-z0-9_]+"/) {
      name = substr($0, RSTART + 11, RLENGTH - 12)
      rest = substr($0, RSTART + RLENGTH)
      if (match(rest, /[A-Za-z0-9_]+\{\}/)) {
        print kind, name, substr(rest, RSTART, RLENGTH - 2)
      }
    }' keyfactor/provider.go \
  | while read -r kind name type; do
      grep -lE "(^type ${type}[[:space:]]|[[:space:]]${type}\))" keyfactor/*.go 2>/dev/null \
        | grep -v '_test\.go$' \
        | while read -r f; do printf '%s\tdocs/%s/%s.md\n' "$f" "$kind" "$name"; done
    done
}

# Newest marker whose recorded HEAD is an ancestor of (or equal to) the
# current HEAD, i.e. the last review on this branch's history. Prints the
# marker file path, or nothing.
find_base_marker() {
  local dir f head
  dir=$(marker_dir)
  [ -d "$dir" ] || return 0
  # shellcheck disable=SC2045
  for f in $(ls -1 "$dir" 2>/dev/null | grep -E '^[0-9a-f]{64}$' || true); do
    jq -r --arg f "$dir/$f" '[(.reviewed_epoch // 0), .head, $f] | @tsv' "$dir/$f" 2>/dev/null || true
  done | sort -rn | while IFS=$'\t' read -r _ head f; do
    if git cat-file -e "${head}^{commit}" 2>/dev/null && git merge-base --is-ancestor "$head" HEAD 2>/dev/null; then
      echo "$f"
      break
    fi
  done
}

changed_files() {
  local base=$1
  {
    [ -n "$base" ] && git diff --no-renames --name-only "$base" HEAD
    git diff --no-renames --name-only HEAD
    git ls-files --others --exclude-standard
  } | sort -u
}

# Emits the scope as JSON: {mode, base, head, reason, pages, changed_files}.
scope_json() {
  local marker base="" reason="" mode all=0 f n b map tmp
  marker=$(find_base_marker)
  if [ -n "$marker" ]; then
    base=$(jq -r .head "$marker")
  fi

  if [ -z "$base" ]; then
    mode=full
    reason="no earlier review marker in this branch's history"
    all=1
  else
    mode=incremental
  fi

  tmp=$(mktemp -d)
  : >"$tmp/pages"
  go_page_map >"$tmp/map"
  changed_files "$base" >"$tmp/changed"

  if [ "$all" -eq 0 ]; then
    while IFS= read -r f; do
      [ -n "$f" ] || continue
      case "$f" in
        docs/*.md) echo "$f" >>"$tmp/pages" ;;
        docs/*) ;;
        examples/provider/*) echo docs/index.md >>"$tmp/pages" ;;
        examples/resources/keyfactor_*/*)
          n=${f#examples/resources/keyfactor_}; n=${n%%/*}
          echo "docs/resources/$n.md" >>"$tmp/pages" ;;
        examples/data-sources/keyfactor_*/*)
          n=${f#examples/data-sources/keyfactor_}; n=${n%%/*}
          echo "docs/data-sources/$n.md" >>"$tmp/pages" ;;
        templates/index.md.tmpl) echo docs/index.md >>"$tmp/pages" ;;
        templates/resources/*.md.tmpl)
          b=${f##*/}; echo "docs/resources/${b%.md.tmpl}.md" >>"$tmp/pages" ;;
        templates/data-sources/*.md.tmpl)
          b=${f##*/}; echo "docs/data-sources/${b%.md.tmpl}.md" >>"$tmp/pages" ;;
        CHANGELOG.md) echo CHANGELOG.md >>"$tmp/pages" ;;
        keyfactor/*_test.go | keyfactor/testdata/*) ;;
        keyfactor/*.go)
          map=$(awk -F'\t' -v f="$f" '$1 == f { print $2 }' "$tmp/map")
          if [ -n "$map" ]; then
            printf '%s\n' "$map" >>"$tmp/pages"
          else
            all=1
            reason="shared Go code changed ($f); every page depends on it"
          fi ;;
      esac
    done <"$tmp/changed"
  fi

  if [ "$all" -eq 1 ]; then
    mode=full
    all_pages >"$tmp/pages"
  else
    # The provider index and the changelog are reviewed on every pass.
    { echo docs/index.md; echo CHANGELOG.md; } >>"$tmp/pages"
  fi
  [ -n "$reason" ] || reason="changes since ${base:0:12}"

  LC_ALL=C sort -u "$tmp/pages" | while IFS= read -r f; do if [ -f "$f" ]; then echo "$f"; fi; done >"$tmp/pages.sorted"

  jq -n \
    --arg mode "$mode" --arg base "$base" --arg head "$(git rev-parse HEAD)" --arg reason "$reason" \
    --rawfile pages "$tmp/pages.sorted" --rawfile changed "$tmp/changed" \
    '{mode: $mode, base: (if $base == "" then null else $base end), head: $head, reason: $reason,
      pages: ($pages | split("\n") | map(select(length > 0))),
      changed_files: ($changed | split("\n") | map(select(length > 0)))}'
  rm -rf "$tmp"
}

cmd_scope() {
  local json
  json=$(scope_json)
  if [ "${1:-}" = "--json" ]; then
    printf '%s\n' "$json"
    return
  fi
  jq -r '"mode:   \(.mode | ascii_upcase)\nbase:   \(.base // "none")\nhead:   \(.head)\nreason: \(.reason)\npages (\(.pages | length)):\n" + (.pages | map("  " + .) | join("\n"))' <<<"$json"
}

cmd_mark() {
  local mode="" waived="" json pages hash
  while [ $# -gt 0 ]; do
    case "$1" in
      --mode) mode=${2:-}; shift 2 ;;
      --waived) waived=${2:-}; shift 2 ;;
      *) die "mark: unknown argument '$1'" ;;
    esac
  done
  case "$mode" in "" | full | incremental) ;; *) die "mark: --mode must be full or incremental" ;; esac

  if [ -n "$(git status --porcelain --untracked-files=no)" ] || [ -n "$(git ls-files --others --exclude-standard -- docs examples)" ]; then
    git status --short --untracked-files=no >&2
    die "mark: the working tree has uncommitted changes. Commit them and review the committed state; a marker for a dirty tree would be stale after the commit."
  fi

  json=$(scope_json)
  if [ "$mode" = full ]; then
    pages=$(all_pages | jq -R . | jq -s .)
    json=$(jq --argjson pages "$pages" '.mode = "full" | .base = null | .reason = "full review requested" | .pages = $pages' <<<"$json")
  fi

  hash=$(state_hash)
  mkdir -p "$(marker_dir)"
  jq --arg hash "$hash" --arg tree "$(git rev-parse 'HEAD^{tree}')" --arg branch "$(git rev-parse --abbrev-ref HEAD)" \
     --arg waived "$waived" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson epoch "$(date +%s)" \
     '{hash: $hash, head: .head, head_tree: $tree, branch: $branch, base: .base, mode: .mode, reason: .reason,
       pages: .pages, waived: (if $waived == "" then null else $waived end),
       reviewed_at: $at, reviewed_epoch: $epoch}' <<<"$json" >"$(marker_dir)/.tmp.$$"
  mv "$(marker_dir)/.tmp.$$" "$(marker_dir)/$hash"
  echo "docs review marker written: $(marker_dir)/$hash"
  jq -r '"  mode=\(.mode) base=\(.base // "none") pages=\(.pages | length)" + (if .waived then " WAIVED=" + .waived else "" end)' "$(marker_dir)/$hash"
}

cmd_check_marker() {
  local f
  f="$(marker_dir)/$(state_hash)"
  [ -f "$f" ] && { echo "$f"; return 0; }
  return 1
}

cmd_status() {
  local hash f
  hash=$(state_hash)
  f="$(marker_dir)/$hash"
  echo "docs state: $hash"
  echo "HEAD:       $(git rev-parse --short HEAD) ($(git rev-parse --abbrev-ref HEAD))"
  if [ -f "$f" ]; then
    echo "review:     MARKED"
    jq -r '"  reviewed \(.reviewed_at)  mode=\(.mode)  base=\(.base // "none")  pages=\(.pages | length)" + (if .waived then "\n  WAIVER: " + .waived else "" end)' "$f"
  else
    echo "review:     MISSING -- no clean tf-docs-reviewer review recorded for this exact state."
    echo "            Run the tf-docs-reviewer agent (scope: make docs-review-scope)."
    return 1
  fi
}

case "${1:-}" in
  state-hash) state_hash ;;
  marker-dir) marker_dir ;;
  check-marker) cmd_check_marker ;;
  status) cmd_status ;;
  scope) shift; cmd_scope "${1:-}" ;;
  mark) shift; cmd_mark "$@" ;;
  all-pages) all_pages ;;
  go-page-map) go_page_map ;;
  *) die "usage: docs-gate.sh {state-hash|marker-dir|check-marker|status|scope [--json]|mark [--mode M] [--waived T]|all-pages}" ;;
esac
