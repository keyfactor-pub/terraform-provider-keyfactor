#!/usr/bin/env bash
#
# terraform/diag-grep-selftest.sh -- offline test (no lab, no terraform, no network) that the demo recipes recognise
# a Terraform diagnostic however Terraform wrapped it. Run via `make -C terraform diag-grep-selftest`; exits non-zero
# when any case is wrong. ROOT=<dir> checks another copy of the repository (the tree before the fix, say).
#
# Background: enrollment_pattern_demo's lab-update retries with the default owner role when Command answers
# "Role has Certificate Ownership disabled", recognised by grepping the captured apply output. Terraform wraps the
# diagnostic text, so the output actually looks like this (captured from the kind lab, Command 26.2.2):
#
#   Could not update enrollment pattern 18: 400 Bad Request. Details:
#   {"ErrorCode":"0xA011000F","Message":"Role has Certificate Ownership
#   disabled."}
#
# and a plain `grep -q 'Certificate Ownership disabled'` missed it, so the fallback never ran. Three parts:
#   1. diag-grep.sh, the helper the recipes now use, on wrapped, boxed and unrelated text;
#   2. the real lab-update recipe, driven with a fake $(MAKE) that fails the first apply with such a diagnostic;
#   3. a static check that no recipe matches that phrase with a plain grep.

set -u
unset TF_VAR_owner_role_name

here=$(cd "$(dirname "$0")" && pwd)
ROOT=${ROOT:-$(cd "$here/.." && pwd)}
H="$ROOT/terraform/diag-grep.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/diag-grep-selftest.XXXXXX")
trap 'rm -rf "$work"' EXIT
bad=0
fail() { echo "FAIL: $*" >&2; bad=1; }

PHRASE='Certificate Ownership disabled'

# --- samples -------------------------------------------------------------------------------------------------------
# The kind lab capture (plain output, wrapped between "Ownership" and "disabled.").
cat > "$work/wrapped-plain.txt" <<'EOF'

Error: Error updating enrollment pattern.

  with keyfactor_enrollment_pattern.demo,
  on main.tf line 113, in resource "keyfactor_enrollment_pattern" "demo":
 113: resource "keyfactor_enrollment_pattern" "demo" {

Could not update enrollment pattern 18: 400 Bad Request. Details:
{"ErrorCode":"0xA011000F","Message":"Role has Certificate Ownership
disabled."}
EOF

# The same diagnostic in Terraform's boxed format: every line of the diagnostic starts with "│ ".
cat > "$work/wrapped-boxed.txt" <<'EOF'
╷
│ Error: Error updating enrollment pattern.
│
│   with keyfactor_enrollment_pattern.demo,
│   on main.tf line 113, in resource "keyfactor_enrollment_pattern" "demo":
│  113: resource "keyfactor_enrollment_pattern" "demo" {
│
│ Could not update enrollment pattern 18: 400 Bad Request. Details:
│ {"ErrorCode":"0xA011000F","Message":"Role has Certificate
│ Ownership
│ disabled."}
╵
EOF

# The phrase on one line, and with the message's own newline left as the JSON escape.
printf '%s\n' 'Details: {"ErrorCode":"0xA011000F","Message":"Role has Certificate Ownership disabled."}' > "$work/one-line.txt"
printf '%s\n' 'Details: {"ErrorCode":"0xA011000F","Message":"Role has Certificate Ownership\ndisabled."}' > "$work/escaped.txt"

# Other errors, including near misses that must not match.
cat > "$work/other-error.txt" <<'EOF'

Error: Error updating enrollment pattern.

Could not update enrollment pattern 18: 500 Internal Server Error. Details:
{"ErrorCode":"0xA0110001","Message":"The enrollment pattern could not be saved."}
EOF
printf '%s\n' 'Message":"Role has Certificate Ownership enabled."' > "$work/enabled.txt"
printf '%s\n' 'Message":"Role has Certificate Ownership' 'and more text, not the phrase: disabled in the config"' > "$work/not-adjacent.txt"
printf '%s\n' 'Message":"disabled. Certificate Ownership"' > "$work/reversed.txt"
: > "$work/empty.txt"

# --- 1. the helper -------------------------------------------------------------------------------------------------
check() { # <name> <expected exit> <phrase> <file|-> [stdin text]
	local name=$1 want=$2 phrase=$3 file=$4 rc
	if [ "$file" = "-" ]; then printf '%s' "$5" | "$H" "$phrase"; rc=$?; else "$H" "$phrase" "$file" 2>/dev/null; rc=$?; fi
	[ "$rc" -eq "$want" ] || fail "diag-grep: $name: exit $rc, want $want"
}

check "plain wrapped capture"                0 "$PHRASE" "$work/wrapped-plain.txt"
check "boxed, wrapped over three lines"      0 "$PHRASE" "$work/wrapped-boxed.txt"
check "on one line"                          0 "$PHRASE" "$work/one-line.txt"
check "message newline left as a JSON escape" 0 "$PHRASE" "$work/escaped.txt"
check "from standard input"                  0 "$PHRASE" - "$(cat "$work/wrapped-plain.txt")"
check "phrase typed with a line break"       0 "Certificate
Ownership   disabled" "$work/wrapped-boxed.txt"
check "unrelated 500 error"                  1 "$PHRASE" "$work/other-error.txt"
check "ownership enabled is not disabled"    1 "$PHRASE" "$work/enabled.txt"
check "words present but not adjacent"       1 "$PHRASE" "$work/not-adjacent.txt"
check "words in the wrong order"             1 "$PHRASE" "$work/reversed.txt"
check "empty output"                       1 "$PHRASE" "$work/empty.txt"
check "ownership alone is not the phrase"    1 "Ownership disabled" "$work/other-error.txt"
check "regex characters are literal"         1 'Certificate.Ownership disabled' "$work/wrapped-plain.txt"
check "case matters"                         1 'certificate ownership disabled' "$work/wrapped-plain.txt"
check "missing file"                         2 "$PHRASE" "$work/does-not-exist.txt"
check "empty phrase"                         2 "   " "$work/wrapped-plain.txt"
"$H" >/dev/null 2>&1; [ $? -eq 2 ] || fail "diag-grep: no arguments must exit 2"

# What the recipe did before: a plain grep misses the real capture. If this ever matches, the sample no longer
# shows the bug and the cases above prove nothing.
if grep -q "$PHRASE" "$work/wrapped-plain.txt"; then fail "the wrapped sample matches a plain grep, so it does not reproduce the bug"; fi
if grep -q "$PHRASE" "$work/wrapped-boxed.txt"; then fail "the boxed sample matches a plain grep, so it does not reproduce the bug"; fi

# --- 2. the real lab-update recipe ---------------------------------------------------------------------------------
DEMO="$ROOT/terraform/enrollment_pattern_demo"
# A stand-in for $(MAKE): `apply` with the alternate owner role (InstanceAdmin) fails with $FAKE_DIAG, as Command
# does on a lab where that role cannot own certificates; every other call succeeds.
cat > "$work/fakemake" <<'EOF'
#!/bin/sh
echo "$1 owner=${TF_VAR_owner_role_name:-}" >> "$FAKE_LOG"
case "$1" in
apply)
	if [ "${TF_VAR_owner_role_name:-}" = "InstanceAdmin" ] && [ -n "${FAKE_DIAG:-}" ]; then cat "$FAKE_DIAG"; exit 1; fi
	echo "Apply complete! Resources: 0 added, 3 changed, 0 destroyed." ;;
plan) echo "No changes. Your infrastructure matches the configuration." ;;
esac
EOF
chmod +x "$work/fakemake"

# lab_update <name> <diagnostic file or ""> <want exit 0|1> <want call log> [output pattern...]
lab_update() {
	local name=$1 diag=$2 want=$3 calls=$4 rc
	shift 4
	: > "$work/calls.log"
	FAKE_LOG="$work/calls.log" FAKE_DIAG="$diag" make -C "$DEMO" lab-update LAB_ENV= MAKE="$work/fakemake" \
		KEYFACTOR_ENV_FILE=/dev/null > "$work/out.log" 2>&1
	rc=$?
	if [ "$want" -eq 0 ] && [ "$rc" -ne 0 ]; then fail "lab-update: $name: exit $rc, want 0"; sed 's/^/    /' "$work/out.log" | tail -8 >&2; fi
	if [ "$want" -ne 0 ] && [ "$rc" -eq 0 ]; then fail "lab-update: $name: exit 0, want a failure"; fi
	if [ "$(tr '\n' ',' < "$work/calls.log")" != "$calls" ]; then
		fail "lab-update: $name: make calls were $(tr '\n' ',' < "$work/calls.log"), want $calls"
	fi
	local p
	for p in "$@"; do grep -qF -- "$p" "$work/out.log" || fail "lab-update: $name: output lacks '$p'"; done
}

# The alternate owner is refused with a wrapped diagnostic: warn, apply again with the default owner, plan, then the
# revert step. (apply and plan of step 1, then apply and plan of step 2.)
RETRY="apply owner=InstanceAdmin,apply owner=Administrator,plan owner=Administrator,apply owner=,plan owner=,"
lab_update "plain wrapped diagnostic falls back to the default owner" "$work/wrapped-plain.txt" 0 "$RETRY" \
	"cannot own certificates on this lab" "NOT exercised on this lab"
lab_update "boxed wrapped diagnostic falls back to the default owner" "$work/wrapped-boxed.txt" 0 "$RETRY" \
	"cannot own certificates on this lab"
# Any other failure still fails the step, with no retry.
lab_update "another error is not retried" "$work/other-error.txt" 1 "apply owner=InstanceAdmin," \
	"500 Internal Server Error"
# The alternate owner works: no retry and no warning.
lab_update "alternate owner accepted" "" 0 \
	"apply owner=InstanceAdmin,plan owner=InstanceAdmin,apply owner=,plan owner=," \
	"Apply complete"
grep -qF "cannot own certificates" "$work/out.log" && fail "lab-update: alternate owner accepted: the warning was printed"

# --- 3. static -----------------------------------------------------------------------------------------------------
# No recipe may match the phrase with a plain grep (it would miss the wrapped text); they go through $(DIAG_GREP).
plain=$(grep -rnE "grep[^|;&]*Certificate Ownership" "$ROOT/terraform" --include=GNUmakefile --include='*.mk' 2>/dev/null | cut -c1-160)
[ -z "$plain" ] || { fail "a recipe matches the ownership message with a plain grep:"; printf '%s\n' "$plain" >&2; }
grep -qF '$(DIAG_GREP) '"'$PHRASE'" "$DEMO/GNUmakefile" || fail "enrollment_pattern_demo's lab-update does not use \$(DIAG_GREP) for '$PHRASE'"
grep -qE '^DIAG_GREP +=' "$ROOT/terraform/demo-common.mk" || fail "demo-common.mk does not define DIAG_GREP"

if [ "$bad" -eq 0 ]; then
	echo "diag-grep-selftest: all cases ok"
else
	echo "diag-grep-selftest: FAILED"
fi
exit "$bad"
