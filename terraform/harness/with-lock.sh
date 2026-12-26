#!/bin/bash
# with-lock.sh <demo> <command...>
#
# Runs <command> while holding a per-demo lock shared by ALL worktrees of this
# user on this machine (default dir: ~/.cache/kf-terraform-harness/locks;
# override with KF_HARNESS_LOCK_DIR). Two worktrees running the same demo at
# once would fight over the same lab objects (default SUFFIX is _TF everywhere
# and e.g. k8s_orchestrator_demo uses FIXED store names), so the second one is
# refused loudly (exit 75) instead of colliding silently.
#
# The same refusal (exit 75) applies to a demo that must not run next to another demo that is running
# right now: harness/isolation.txt marks demos that run alone (RSA-8192 enrollment, a CA schedule that
# breaks every CA lookup) and demos that edit the same lab object (a shared template). The check looks at
# the other demos' live locks, so it also works across worktrees and sessions. `make harness-batches`
# prints the batches that respect it. HARNESS_NO_ISOLATION=1 skips this check only (the per-demo lock
# stays), e.g. when the two runs are against different labs.
#
# The lock is an atomic mkdir; a lock whose owning pid is dead is reclaimed.
# HARNESS_NO_LOCK=1 bypasses everything (use only when you know the other run is gone).
# Dry runs (make -n) skip the lock.
demo=$1
shift
HERE=$(cd "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$HERE/lib/common.sh"
# shellcheck disable=SC1091
. "$HERE/lib/isolation.sh"
if harness_is_dry_run; then exec "$@"; fi
if [ "${HARNESS_NO_LOCK:-0}" = "1" ]; then exec "$@"; fi

root=${KF_HARNESS_LOCK_DIR:-$HOME/.cache/kf-terraform-harness/locks}
mkdir -p "$root"
lock=$root/$demo.lock
worktree=$(cd "$HERE/../.." && pwd)

acquire() { mkdir "$lock" 2>/dev/null; }
if ! acquire; then
  owner_pid=$(sed -n 's/^pid=//p' "$lock/owner" 2>/dev/null)
  if [ -n "$owner_pid" ] && ! kill -0 "$owner_pid" 2>/dev/null; then
    echo "HARNESS-LOCK: reclaiming stale lock for $demo (pid $owner_pid is gone)"
    rm -rf "$lock"
    acquire || { echo "HARNESS-LOCK: lost the race reclaiming $demo lock" >&2; exit 75; }
  else
    echo "HARNESS-LOCK: $demo is already running from another worktree/session and would collide on the same lab objects:" >&2
    sed 's/^/  /' "$lock/owner" >&2 2>/dev/null
    echo "  (lock: $lock; set HARNESS_NO_LOCK=1 to bypass if you are sure it is stale)" >&2
    exit 75
  fi
fi
printf 'pid=%s\nworktree=%s\nstarted=%s\n' "$$" "$worktree" "$(date -u +%FT%TZ)" > "$lock/owner"
release() { rm -rf "$lock"; }
trap release EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

# isolation: our own lock is already in place, so of two demos that start together at least one sees the other
if [ "${HARNESS_NO_ISOLATION:-0}" != "1" ]; then
  clash=$(iso_running_conflicts "$demo" "$root")
  if [ -n "$clash" ]; then
    echo "HARNESS-ISOLATION: $demo must not run at the same time as:" >&2
    printf '%s\n' "$clash" | sed 's/^/  /' >&2
    echo "  (run them in different batches: \`make -C terraform harness-batches\`; HARNESS_NO_ISOLATION=1 skips this check, e.g. for two different labs)" >&2
    exit 75
  fi
fi
"$@"
