#!/bin/bash
# keep-awake.sh <command...>
#
# Runs <command> with the machine kept awake (macOS `caffeinate -i -s -m -w <pid>`; see lib/awake.sh), then
# becomes it: the command keeps this script's pid, which is what caffeinate waits on, so the assertion is
# released the moment the command ends. Where there is no caffeinate, or under HARNESS_NO_CAFFEINATE=1 or
# `make -n`, it only passes the command through. Used by the `<demo>-lifecycle` targets, so a lifecycle run
# directly (without run.sh or `make harness`) is covered too.
[ $# -gt 0 ] || { echo "usage: keep-awake.sh <command...>" >&2; exit 2; }
# shellcheck disable=SC1091
. "$(dirname "$0")/lib/awake.sh"
harness_keep_awake $$
exec "$@"
