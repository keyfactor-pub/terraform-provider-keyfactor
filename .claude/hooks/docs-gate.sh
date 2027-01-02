#!/usr/bin/env bash
# Claude Code PreToolUse hook (matcher: Bash) -- the docs gate.
#
# Blocks `git push`, `gh pr create` and `gh pr merge` in this repository unless
#   (a) `make docs-check` passes (docs regenerated, validated, nothing stale), and
#   (b) a tf-docs-reviewer review marker exists for the current docs state
#       (see scripts/docs-gate.sh and "Docs gate" in CLAUDE.md).
#
# Contract (https://code.claude.com/docs/en/hooks): reads the PreToolUse JSON on
# stdin; to block, prints {"hookSpecificOutput":{"hookEventName":"PreToolUse",
# "permissionDecision":"deny","permissionDecisionReason":...}} and exits 0;
# printing nothing and exiting 0 means "no decision" (normal permission flow).
#
# Handles `git -C <dir> push`, `cd <dir> && git push`, chains (&&, ||, ;, |, &,
# newlines), subshells / $(...), env-var prefixes, `bash -c '...'` and `eval`.
# Quoted text is not scanned as commands (`git commit -m "git push"` is fine).
# Not handled: aliases, scripts that call git push internally, `gh api` merges.
# LIMITATION: Claude writes the review marker, so this enforces that the steps
# happened, not that the review was correct. CI is the deterministic backstop.
#
# Register in .claude/settings.json (timeout is in seconds; a cold `make docs-check`
# compiles the provider; optionally add "onFailure": "block" on Claude Code
# >= 2.1.295 so a crashed or timed-out hook blocks instead of failing open):
#   {"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [
#     {"type": "command", "command": "\"$CLAUDE_PROJECT_DIR\"/.claude/hooks/docs-gate.sh", "timeout": 900}]}]}}
# $CLAUDE_PROJECT_DIR stays at the session's start directory even inside a worktree;
# the hook therefore decides per command using the target repo's own cwd / -C dir /
# `cd` and runs that checkout's scripts/docs-gate.sh and `make docs-check`.
#
# Test-only override: DOCS_GATE_CHECK_CMD replaces `make docs-check`.
set -u

if ! command -v jq >/dev/null 2>&1; then
  echo "docs-gate hook: jq is required but not installed (brew install jq)." >&2
  exit 2
fi

SEP=$'\037'
OPS=()

deny() {
  jq -n --arg r "$1" '{hookSpecificOutput: {hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason: $r}}'
  exit 0
}

resolve_dir() { # <path> <base>
  case "$1" in
    /*) printf '%s\n' "$1" ;;
    "~") printf '%s\n' "$HOME" ;;
    "~/"*) printf '%s\n' "$HOME/${1#\~/}" ;;
    *) printf '%s\n' "$2/$1" ;;
  esac
}

# Prints shell words one per line; command separators become $SEP lines.
tokenize() {
  local s=$1 i=0 n=${#1} c tok="" intok=0 q=""
  while [ "$i" -lt "$n" ]; do
    c=${s:$i:1}
    if [ "$q" = "'" ]; then
      if [ "$c" = "'" ]; then q=""; else tok+=$c; fi
    elif [ "$q" = '"' ]; then
      if [ "$c" = '"' ]; then
        q=""
      elif [ "$c" = '\' ] && [ $((i + 1)) -lt "$n" ]; then
        i=$((i + 1)); tok+=${s:$i:1}
      else
        tok+=$c
      fi
    else
      case "$c" in
        "'") q="'"; intok=1 ;;
        '"') q='"'; intok=1 ;;
        '\')
          i=$((i + 1)); tok+=${s:$i:1}; intok=1 ;;
        '#')
          if [ "$intok" -eq 0 ]; then
            while [ "$i" -lt "$n" ] && [ "${s:$i:1}" != $'\n' ]; do i=$((i + 1)); done
            i=$((i - 1))
          else
            tok+=$c
          fi ;;
        ' ' | $'\t')
          if [ "$intok" -eq 1 ]; then printf '%s\n' "${tok//$'\n'/ }"; fi
          tok=""; intok=0 ;;
        $'\n' | ';' | '|' | '&' | '(' | ')' | '`')
          if [ "$intok" -eq 1 ]; then printf '%s\n' "${tok//$'\n'/ }"; fi
          tok=""; intok=0
          printf '%s\n' "$SEP" ;;
        *) tok+=$c; intok=1 ;;
      esac
    fi
    i=$((i + 1))
  done
  if [ "$intok" -eq 1 ]; then printf '%s\n' "${tok//$'\n'/ }"; fi
}

has_help_or_dry() { # args...
  local a
  for a in "$@"; do
    case "$a" in --help | -h | --dry-run | -n) return 0 ;; esac
  done
  return 1
}

# Classify one command segment (words in "$@"). Appends "<dir>\t<what>" to OPS.
check_segment() {
  local dir=$1; shift
  local -a w=("$@")
  local i=0 n=${#w[@]} t wrapper
  [ "$n" -gt 0 ] || return 0

  # Skip env assignments, shell keywords and command wrappers.
  while [ "$i" -lt "$n" ]; do
    t=${w[$i]}
    case "$t" in
      [A-Za-z_]*=*) i=$((i + 1)) ;;
      '{' | '!' | if | then | else | elif | do | while | until | time | command | exec | builtin | nohup | env | sudo)
        wrapper=$t; i=$((i + 1))
        case "$wrapper" in
          env | sudo | command | nohup | time | exec)
            while [ "$i" -lt "$n" ] && { case "${w[$i]}" in -* | [A-Za-z_]*=*) true ;; *) false ;; esac; }; do i=$((i + 1)); done ;;
        esac ;;
      *) break ;;
    esac
  done
  [ "$i" -lt "$n" ] || return 0
  t=${w[$i]}; t=${t##*/}

  case "$t" in
    cd | pushd)
      if [ $((i + 1)) -lt "$n" ]; then
        case "${w[$((i + 1))]}" in
          -* | *'$'*) ;;
          *) CUR=$(resolve_dir "${w[$((i + 1))]}" "$dir") ;;
        esac
      fi ;;
    git)
      i=$((i + 1))
      while [ "$i" -lt "$n" ]; do
        case "${w[$i]}" in
          -C) dir=$(resolve_dir "${w[$((i + 1))]:-.}" "$dir"); i=$((i + 2)) ;;
          -c | --git-dir | --work-tree | --namespace | --config-env | --super-prefix | --exec-path) i=$((i + 2)) ;;
          -*) i=$((i + 1)) ;;
          *) break ;;
        esac
      done
      if [ "$i" -lt "$n" ] && [ "${w[$i]}" = push ]; then
        has_help_or_dry "${w[@]:$((i + 1))}" || OPS+=("$dir"$'\t'"git push")
      fi ;;
    gh)
      i=$((i + 1))
      while [ "$i" -lt "$n" ]; do
        case "${w[$i]}" in
          -R | --repo) i=$((i + 2)) ;;
          -*) i=$((i + 1)) ;;
          *) break ;;
        esac
      done
      if [ $((i + 1)) -lt "$n" ] && [ "${w[$i]}" = pr ]; then
        case "${w[$((i + 1))]}" in
          create | merge)
            has_help_or_dry "${w[@]:$((i + 2))}" || OPS+=("$dir"$'\t'"gh pr ${w[$((i + 1))]}") ;;
        esac
      fi ;;
    bash | sh | zsh | dash | ksh)
      local j
      for ((j = i + 1; j < n; j++)); do
        case "${w[$j]}" in
          -c | -[a-z]*c)
            [ $((j + 1)) -lt "$n" ] && scan "${w[$((j + 1))]}" "$dir"
            break ;;
        esac
      done ;;
    eval)
      scan "${w[*]:$((i + 1))}" "$dir" ;;
  esac
}

# Scan a command string; appends gated operations to OPS.
scan() {
  local cmd=$1 base=$2 tok saved=${CUR-}
  local -a seg=()
  CUR=$base
  while IFS= read -r tok; do
    if [ "$tok" = "$SEP" ]; then
      if [ "${#seg[@]}" -gt 0 ]; then check_segment "$CUR" "${seg[@]}"; fi
      seg=()
    else
      seg+=("$tok")
    fi
  done < <(tokenize "$cmd")
  if [ "${#seg[@]}" -gt 0 ]; then check_segment "$CUR" "${seg[@]}"; fi
  CUR=$saved
}

main() {
  local input tool cmd cwd here our_common op dir what common top log out
  input=$(cat)
  tool=$(jq -r '.tool_name // empty' <<<"$input" 2>/dev/null) || exit 0
  [ "$tool" = Bash ] || exit 0
  cmd=$(jq -r '.tool_input.command // empty' <<<"$input")
  cwd=$(jq -r '.cwd // empty' <<<"$input")
  [ -n "$cmd" ] || exit 0
  # Cheap prefilter: nothing to scan unless the text mentions push or pr.
  case "$cmd" in *push* | *"pr "*) ;; *) exit 0 ;; esac
  [ -n "$cwd" ] || cwd=$PWD

  here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
  our_common=$(git -C "$here" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || exit 0

  scan "$cmd" "$cwd"

  local idx=0
  while [ "$idx" -lt "${#OPS[@]}" ]; do
    op=${OPS[$idx]}
    idx=$((idx + 1))
    dir=${op%%$'\t'*}
    what=${op#*$'\t'}
    common=$(git -C "$dir" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || continue
    [ "$common" = "$our_common" ] || continue # a different repository: not ours to gate
    top=$(git -C "$dir" rev-parse --show-toplevel)

    if [ ! -x "$top/scripts/docs-gate.sh" ]; then
      deny "DOCS GATE: '$what' blocked. This checkout ($top) has no scripts/docs-gate.sh, so the docs gate cannot run. Rebase or merge the branch that introduced the docs gate (chore/docs-gate) first."
    fi

    log=$(mktemp)
    if (cd "$top" && eval "${DOCS_GATE_CHECK_CMD:-make docs-check}") >"$log" 2>&1; then
      rm -f "$log"
    else
      out=$(tail -n 30 "$log" | cut -c1-300)
      rm -f "$log"
      deny "DOCS GATE: '$what' blocked because 'make docs-check' failed in $top. Output (tail):
$out

Fix it with: make tfdocs (regenerates docs/ and examples/), then commit the regenerated files. Delegate any code or schema-description fix to the terraform-provider-dev agent. After docs-check passes, run the tf-docs-reviewer agent for a review of the current state; do not push until both are done."
    fi

    if ! (cd "$top" && scripts/docs-gate.sh check-marker) >/dev/null 2>&1; then
      deny "DOCS GATE: '$what' blocked. 'make docs-check' passes, but there is no tf-docs-reviewer review marker for the current docs state (docs/ + examples/ + HEAD tree; any commit, amend or docs edit invalidates it). Run the tf-docs-reviewer agent now (pages to review: 'make docs-review-scope'). It records the marker itself, only after a clean review; every finding blocks, including pre-existing ones, until fixed (fixes go to terraform-provider-dev) or the user explicitly waives it. Do NOT run 'make docs-review-mark' yourself and do not hand-create marker files. Check state with 'make docs-review-status'."
    fi
  done
  exit 0
}

main
