# classify-log.sh -- classifies one demo's lifecycle log. SOURCE it (`. classify-log.sh`); do not
# execute it. Used by terraform/GNUmakefile (CLASSIFY_LOG, i.e. `harness-classify-selftest`) and by
# harness/run.sh, so the aggregate harness and its selftest run the same code.
#
# Reads the shell variables:
#   mode        dev | registry (the PROVIDER_MODE the demo ran with)
#   logfile     path of the demo's log
#   exit_code   the lifecycle's exit code
# Sets:
#   status      PASS | "PASS (drift: N attrs)" | SKIP | FAIL | INVALID
#   detail      one-line detail (no commas: it goes into a CSV)
#   drift_n     attributes the drift checks reported as not allowlisted (sum of `DRIFT: N attrs` lines)
#   known_n     documented known-drift hits (sum of known=K on those lines)
#
# INVALID: PROVIDER_MODE=dev but the log shows terraform installing keyfactor-pub/keyfactor from the
# registry, so the run exercised the published provider, not this checkout's build.
# See the comment block above CLASSIFY_LOG in terraform/GNUmakefile for the drift rules.
drift_n=$(awk '/^DRIFT: [0-9]+ attrs/ { s += $2 } END { print s + 0 }' "$logfile")
known_n=$(awk '/^DRIFT: [0-9]+ attrs/ && match($0, /known=[0-9]+/) { s += substr($0, RSTART + 6, RLENGTH - 6) } END { print s + 0 }' "$logfile")
if [ "$mode" = "dev" ] && grep -qF "Installing keyfactor-pub/keyfactor" "$logfile"; then
  status=INVALID; detail="dev mode but terraform installed keyfactor-pub/keyfactor from the registry; not the dev build"
elif [ "$exit_code" -eq 0 ] && grep -q "^SKIPPED:" "$logfile"; then
  status=SKIP; detail=$(grep "^SKIPPED:" "$logfile" | head -1 | sed 's/,/;/g')
elif [ "$exit_code" -eq 0 ]; then
  status=PASS; detail=""
  if [ "$drift_n" -gt 0 ]; then status="PASS (drift: $drift_n attrs)"; detail="report-mode drift not allowlisted; see the DRIFT-ATTR lines in the demo log"; fi
  if [ "$known_n" -gt 0 ]; then detail="${detail:+$detail; }known-drift: $known_n attrs"; fi
else
  status=FAIL; detail="exit $exit_code"
  if [ "$drift_n" -gt 0 ]; then detail="$detail; drift: $drift_n attrs"; fi
fi
