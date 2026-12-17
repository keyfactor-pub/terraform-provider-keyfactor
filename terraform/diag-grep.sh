#!/bin/sh
# diag-grep.sh: does captured Terraform output contain a phrase, however Terraform wrapped it?
#
# Terraform word-wraps the detail of a diagnostic at the terminal width, so a phrase a recipe wants to recognise
# ("Role has Certificate Ownership disabled", which Command puts in an error body) can be split across two lines:
#
#   {"ErrorCode":"0xA011000F","Message":"Role has Certificate Ownership
#   disabled."}
#
# and the box-drawing format puts "│ " in front of every line. A plain `grep -q 'Certificate Ownership disabled'`
# misses both. This script reads the text as a single line first: every run of whitespace (newlines, tabs, spaces),
# every box-drawing "│" and every literal "\n", "\r" or "\t" escape becomes one space, in the text AND in the phrase.
# It then looks for the phrase as a literal substring (no regular expression, case-sensitive), so it matches on
# exactly the words given and on nothing else.
#
# Usage: diag-grep.sh PHRASE [FILE...]      (reads standard input when no FILE is given)
# Exit:  0 the phrase is there, 1 it is not, 2 usage or an unreadable file.
#
# In a demo recipe: $(DIAG_GREP) 'Certificate Ownership disabled' "$$OUT"   (DIAG_GREP is set in demo-common.mk)

set -u

if [ $# -lt 1 ]; then
	echo "usage: diag-grep.sh PHRASE [FILE...]" >&2
	exit 2
fi
phrase=$1
shift

# One space for every kind of line break, indentation and box character; "│" is U+2502 (bytes E2 94 82).
normalize() { tr '\n\r\t' '   ' | sed 's/│/ /g; s/\\[nrt]/ /g; s/  */ /g'; }

for f in "$@"; do
	[ -r "$f" ] || { echo "diag-grep.sh: cannot read $f" >&2; exit 2; }
done

want=$(printf '%s' "$phrase" | normalize)
if [ $# -gt 0 ]; then
	text=$(cat -- "$@" | normalize)
else
	text=$(normalize)
fi

# An empty phrase would match everything; refuse it rather than report a match.
[ -n "$(printf '%s' "$want" | tr -d ' ')" ] || { echo "diag-grep.sh: empty phrase" >&2; exit 2; }

case $text in
*"$want"*) exit 0 ;;
*) exit 1 ;;
esac
