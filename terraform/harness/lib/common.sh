# shellcheck shell=bash disable=SC2034
# Sourced by the harness scripts (with-lock.sh, keep-awake.sh, lib/awake.sh); not executable on its own.

# harness_is_dry_run: true under `make -n` / `--just-print` / `--dry-run`. A recipe line that mentions $(MAKE)
# is executed even then, so a script it starts has to notice and do nothing but pass the command through.
#
# MAKEFLAGS in a recipe is, in GNU make 3.81 (macOS's /usr/bin/make), a flags word of bare letters ("n", "kn",
# "s -- VAR=x") followed by any command-line variables, or just the variables ("DEMOS=a KEYFACTOR_ENV_FILE=/x/envfile"
# when no flag is set). Only a word of letters alone is the flags word: reading a VAR=value word as flags would
# call a run dry because "envfile" has an n in it, and silently skip the lock.
harness_is_dry_run() {
  local first=${MAKEFLAGS:-}
  first=${first%% *}
  case $first in
    ""|*[!a-zA-Z]*) ;;
    *n*) return 0 ;;
  esac
  case " ${MAKEFLAGS:-} " in
    *" -n "*|*" --just-print "*|*" --dry-run "*) return 0 ;;
  esac
  return 1
}
