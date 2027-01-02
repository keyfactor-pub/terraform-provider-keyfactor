# shellcheck shell=bash disable=SC2034
# Sourced by run.sh, keep-awake.sh and the `harness` recipe: keep the machine awake while a run is in flight.
#
# A laptop that sleeps mid-run freezes the harness for minutes at a time and the lab's connections reset when it
# wakes (one 10.0.0.25 run saw 48 sleeps and three demos fail on connection resets). So every entry point that
# starts demos holds a macOS `caffeinate` assertion for as long as it lives:
#
#   caffeinate -i -s -m -w <pid>     -i no idle sleep, -s no system sleep (on AC power), -m no disk idle sleep,
#                                    -w release when <pid> exits (so it can never outlive the run)
#
# harness_keep_awake [pid]   pid defaults to the caller's own ($$). Sets HARNESS_AWAKE_MODE to what happened:
#   caffeinate   started here (HARNESS_AWAKE_PID is its pid, exported so everything below this process shares it)
#   inherited    a parent in this run tree already holds one (HARNESS_AWAKE_PID is alive): nothing started
#   disabled     HARNESS_NO_CAFFEINATE=1
#   dry-run      under `make -n`
#   unavailable  no caffeinate on this machine (anything but macOS)
#
# Environment:
#   HARNESS_NO_CAFFEINATE=1   opt out (then nothing keeps the machine awake; the sleep check still records sleeps)
#   HARNESS_CAFFEINATE        the caffeinate command (default: caffeinate); a test seam
#   HARNESS_AWAKE_PID         set by this function, read by the children

# shellcheck disable=SC1091
. "$(dirname "${BASH_SOURCE[0]}")/common.sh"

harness_keep_awake() {
  local pid=${1:-$$} cmd=${HARNESS_CAFFEINATE:-caffeinate}
  HARNESS_AWAKE_MODE=unavailable
  if [ "${HARNESS_NO_CAFFEINATE:-0}" = 1 ]; then HARNESS_AWAKE_MODE=disabled; return 0; fi
  if harness_is_dry_run; then HARNESS_AWAKE_MODE=dry-run; return 0; fi
  if [ -n "${HARNESS_AWAKE_PID:-}" ] && kill -0 "$HARNESS_AWAKE_PID" 2>/dev/null; then HARNESS_AWAKE_MODE=inherited; return 0; fi
  command -v "$cmd" >/dev/null 2>&1 || return 0
  "$cmd" -i -s -m -w "$pid" </dev/null >/dev/null 2>&1 &
  HARNESS_AWAKE_PID=$!
  HARNESS_AWAKE_MODE=caffeinate
  export HARNESS_AWAKE_PID
}
