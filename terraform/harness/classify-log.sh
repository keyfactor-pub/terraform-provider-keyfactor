# classify-log.sh -- classifies one demo's lifecycle log. SOURCE it (`. classify-log.sh`); do not
# execute it. Used by terraform/GNUmakefile (CLASSIFY_LOG, i.e. `harness-classify-selftest`) and by
# harness/run.sh, so the aggregate harness and its selftest run the same code.
#
# Reads the shell variables:
#   mode            dev | registry | release (the PROVIDER_MODE the demo ran with)
#   logfile         path of the demo's log
#   exit_code       the lifecycle's exit code
#   release_version PROVIDER_VERSION of a release-mode run (required when mode=release)
# Sets:
#   status      PASS | "PASS (drift: N attrs)" | SKIP | FAIL | INVALID
#   detail      one-line detail (no commas: it goes into a CSV)
#   drift_n     attributes the drift checks reported as not allowlisted (sum of `DRIFT: N attrs` lines)
#   known_n     documented known-drift hits (sum of known=K on those lines)
#   strict_n    the part of drift_n reported by STRICT checks (mode=strict)
#
# INVALID: PROVIDER_MODE=dev but the log shows terraform installing keyfactor-pub/keyfactor from the
# registry, so the run exercised the published provider, not this checkout's build.
# INVALID (PROVIDER_MODE=release), whatever the exit code, when the log shows that the provider was not the
# verified release: the release-provider.sh assertion's HARNESS-RELEASE-PROVIDER-INVALID line, terraform
# installing a keyfactor version other than release_version, or "Provider development overrides are in
# effect" (a dev_overrides CLI config leaked in); and, when the lifecycle exited 0, a log with no
# `HARNESS-RELEASE-PROVIDER: ok version=<release_version>` line (the run never proved which provider it used).
# A strict drift check that reported N > 0 attrs is never a PASS (or SKIP): it fails the lifecycle, and if
# the lifecycle exited 0 anyway the log is classified FAIL.
# See the comment block above CLASSIFY_LOG in terraform/GNUmakefile for the drift rules.
drift_n=$(awk '/^DRIFT: [0-9]+ attrs/ { s += $2 } END { print s + 0 }' "$logfile")
known_n=$(awk '/^DRIFT: [0-9]+ attrs/ && match($0, /known=[0-9]+/) { s += substr($0, RSTART + 6, RLENGTH - 6) } END { print s + 0 }' "$logfile")
strict_n=$(awk '/^DRIFT: [0-9]+ attrs/ && /mode=strict/ { s += $2 } END { print s + 0 }' "$logfile")
release_invalid=""
if [ "$mode" = "release" ]; then
  if [ -z "${release_version:-}" ]; then
    release_invalid="release mode but the classifier was not told which release was under test"
  elif grep -q '^HARNESS-RELEASE-PROVIDER-INVALID:' "$logfile"; then
    release_invalid=$(grep -m1 '^HARNESS-RELEASE-PROVIDER-INVALID:' "$logfile" | sed 's/^HARNESS-RELEASE-PROVIDER-INVALID: *//; s/,/;/g' | cut -c1-200)
  elif grep -qF "Provider development overrides are in effect" "$logfile"; then
    release_invalid="release mode but a dev_overrides CLI config was in effect; not the verified release"
  else
    other_installed=$(awk '/Installing keyfactor-pub\/keyfactor v/ { sub(/.*keyfactor v/, ""); sub(/\.\.\..*/, ""); print }' "$logfile" | sort -u | grep -vxF "$release_version" | head -3 | tr '\n' ' ')
    if [ -n "$other_installed" ]; then
      release_invalid="release mode but terraform installed keyfactor-pub/keyfactor v${other_installed% } instead of v$release_version"
    elif [ "$exit_code" -eq 0 ] && ! grep -qF "HARNESS-RELEASE-PROVIDER: ok version=$release_version " "$logfile"; then
      release_invalid="release mode but the log has no verified-release line for v$release_version; the provider used is unproven"
    fi
  fi
fi
if [ "$mode" = "dev" ] && grep -qF "Installing keyfactor-pub/keyfactor" "$logfile"; then
  status=INVALID; detail="dev mode but terraform installed keyfactor-pub/keyfactor from the registry; not the dev build"
elif [ -n "$release_invalid" ]; then
  status=INVALID; detail=$release_invalid
elif [ "$exit_code" -eq 0 ] && [ "$strict_n" -gt 0 ]; then
  status=FAIL; detail="strict drift-check reported $strict_n attrs but the lifecycle exited 0; never a PASS"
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
