## ca_schedule_demo/GNUmakefile
##
## keyfactor_certificate_authority CA schedule lifecycle validation, covering
## the flat interval-minutes schedule fields (full_scan_interval_minutes,
## incremental_scan_interval_minutes, threshold_check_interval_minutes) --
## see main.tf's header for schema notes. Step 4 exercises an out-of-band
## Daily-shaped schedule (seeded via api-get-ca/api-update-ca, bypassing
## Terraform) to demonstrate the known unmodeled-variant gap, and step5
## exercises the still-open Weekly variant, a known SDK-level gap (#185).
##
## Creates a brand-new, deliberately unreachable CA (force_save=true) instead
## of touching any of the lab's real CA connections -- see main.tf header.
##
## Usage:
##   make build
##   make authcert       # generate throwaway authcert.pfx (gitignored, never committed)
##   make init
##   make step1-apply     # full_scan_interval_minutes=60, incremental=15
##   make step1-plan      # expect: No changes
##   make step2-apply     # change full_scan_interval_minutes=120 (in-place update)
##   make step2-plan      # expect: No changes
##   make step3-seed      # out-of-band: set threshold_check_interval_minutes (Interval) via api-update-ca
##   make step3-apply     # unrelated update (monitor_thresholds toggle only)
##   make step3-verify    # re-GET: threshold_check_interval_minutes must survive verbatim
##   make step4-seed-daily  # out-of-band: seed a Daily ThresholdCheck schedule
##   make step4-apply       # unrelated update (monitor_thresholds toggle back)
##   make step4-verify       # known unmodeled-variant gap: Daily schedule is expected to wipe to null
##   make step5-seed-weekly  # out-of-band: seed a Weekly ThresholdCheck schedule
##   make step5-verify       # KNOWN BUG #185: terraform plan is expected to crash (JSON unmarshal)
##   make step5-cleanup      # reset ThresholdCheck to null so terraform can read the CA again
##   make import-test     # import round-trip + drift-check
##   make destroy
##   make lifecycle        # runs all of the above in order; see the lifecycle target
##                          # itself for how step4/step5's expected failures are handled

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15"
KNOWN_DRIFT_FILES = ../known-drift/ca-import-noise.txt

## authcert: Generate a throwaway self-signed authcert.pfx (never committed --
##   see .gitignore). Only needed if this lab's Command instance rejects
##   HTTPS CA PUTs missing an Authentication Certificate (confirmed on a
##   prior lab; not yet re-confirmed against kfclab -- see main.tf header
##   and README.md "Known lab constraints").
##   The existence guard and the generation are ONE shell command (if/else): as separate recipe lines the
##   guard's `exit 0` only ended its own line, so an existing authcert.pfx was announced as kept and then
##   regenerated anyway.
authcert:
	@if [ -f authcert.pfx ]; then \
	  echo "authcert.pfx already exists; remove it first to regenerate."; \
	else \
	  SCRATCHDIR=$$(mktemp -d) && \
	  echo "    scratch key/cert dir: $$SCRATCHDIR" && \
	  openssl req -x509 -newkey rsa:2048 -keyout "$$SCRATCHDIR/authcert_key.pem" \
	    -out "$$SCRATCHDIR/authcert_cert.pem" -days 1 -nodes \
	    -subj "/CN=tf-ca-schedule-demo-throwaway-authcert" && \
	  openssl pkcs12 -export -out authcert.pfx \
	    -inkey "$$SCRATCHDIR/authcert_key.pem" -in "$$SCRATCHDIR/authcert_cert.pem" \
	    -passout pass:fakepassword && \
	  chmod 600 authcert.pfx && \
	  rm -rf "$$SCRATCHDIR" && \
	  echo "==> Generated authcert.pfx (throwaway, password: fakepassword -- matches var.auth_certificate_password default)"; \
	fi

## init: Initialize the Terraform working directory (authcert.pfx must exist
##   first -- main.tf reads it unconditionally via filebase64(); run `make
##   authcert` once beforehand)
init: authcert
	set -o pipefail; $(LAB_ENV) $(TF) init -no-color 2>&1 | tee $(TF_INIT_LOG)
	$(tf_init_guard)

## validate: Validate the Terraform configuration
validate:
	$(LAB_ENV) $(TF) validate

# ---------------------------------------------------------------------------
# Step 1: Declare both schedule fields
# ---------------------------------------------------------------------------
step1-apply:
	$(LAB_ENV) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=60" -var="incremental_scan_interval_minutes=15"

step1-plan:
	$(LAB_ENV) $(TF) plan -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=60" -var="incremental_scan_interval_minutes=15"

# ---------------------------------------------------------------------------
# Step 2: In-place update of full_scan_interval_minutes
# ---------------------------------------------------------------------------
step2-apply:
	$(LAB_ENV) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15"

step2-plan:
	$(LAB_ENV) $(TF) plan -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15"

# ---------------------------------------------------------------------------
# Step 3: Out-of-band threshold_check_interval_minutes + unrelated update
# preservation (threshold_check_interval_minutes is never declared in
# main.tf, so it stays "undeclared/unmanaged")
# ---------------------------------------------------------------------------
## step3-seed: Out-of-band PUT that sets threshold_check_interval_minutes
##   directly via the API (bypassing Terraform). CA_ID must be set to the
##   demo CA's id (see `make show`).
# Out-of-band PUTs must re-supply AuthCertificate/AuthCertificatePassword --
# some Command instances reject any HTTPS CA PUT missing them (see main.tf),
# and GET never echoes back a reusable SecretValue, only metadata.
#
# AUTHCERT_B64 is authcert.pfx as base64 on ONE line. `base64 < file | tr -d '\n'` is the
# form every base64 accepts: BSD's (macOS /usr/bin/base64) takes `-i <file>`, but GNU
# coreutils and the Homebrew `base64` that is first on PATH on some Macs (aklomp-base64)
# do not (`unknown option 'i'`), which left this empty and made the PUT fail with HTTP 400
# 0xA011000F ("An error occurred converting the authentication certificate"). The tr also
# removes the 76-column line wraps GNU and aklomp add and BSD does not.
# Recursive ('=') so the file is read only when a recipe uses it (it may not exist yet when
# make starts, e.g. before `make authcert`), and require_authcert_b64 fails the recipe
# when the result is empty instead of sending an empty AuthCertificate.
AUTHCERT_B64 = $(shell test -s '$(CURDIR)/authcert.pfx' && base64 < '$(CURDIR)/authcert.pfx' | tr -d '\n')

define require_authcert_b64
@test -n "$(AUTHCERT_B64)" || { echo "FAIL: could not base64-encode $(CURDIR)/authcert.pfx (missing, empty, or base64 failed); run 'make authcert' first. Refusing to send an empty AuthCertificate."; exit 1; }
endef

step3-seed:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step3-seed CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": {"Minutes": 30}, "Daily": null, "Weekly": null, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step3-apply: Unrelated update (monitor_thresholds toggle only -- no
##   schedule attribute changes) to force resourceCertificateAuthority.Update() to run.
step3-apply:
	$(LAB_ENV) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15" -var="monitor_thresholds=true"

## step3-verify: Re-GET the demo CA and print ThresholdCheck.Interval.Minutes --
##   must still be the value seeded by step3-seed, verbatim.
step3-verify:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step3-verify CA_ID=<id>"; exit 1; fi
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | jq '.ThresholdCheck'

# ---------------------------------------------------------------------------
# Step 4: Daily-schedule wipe check (KNOWN PROVIDER GAP -- this release only
# models the Interval variant; confirmed 2026-08-07)
#
# Confirmed directly against Command 25.5 on kfclab: seed ThresholdCheck as
# a Daily schedule out-of-band, then run ANY unrelated terraform apply (here:
# monitor_thresholds toggle) -- the Daily schedule is WIPED to null
# server-side. Root cause: resourceCertificateAuthority's Read()
# (caResponseToState/scheduleToState) only understands the Interval variant
# of KeyfactorCommonSchedulingKeyfactorSchedule; a Daily/Weekly/Monthly
# ThresholdCheck always reads back as threshold_check_interval_minutes=null
# in Terraform state regardless of the real server value. Because that field
# is Optional+Computed with UseStateForUnknown, the null flows straight into
# the next plan, so buildCARequest() omits ThresholdCheck from the PUT body
# entirely -- and Command's PUT /CertificateAuthority endpoint treats an
# omitted ThresholdCheck as "clear it" (full-object-replace semantics), not
# "leave unchanged". Net effect: an out-of-band Daily/Weekly/Monthly CA
# schedule is silently destroyed by the very next terraform apply, even one
# that never touches schedules at all. This provider release does not model
# a Daily/Weekly/Monthly schedule variant, so step4-verify is expected to
# FAIL (KNOWN PROVIDER GAP) rather than pass.
# ---------------------------------------------------------------------------
## step4-seed-daily: Out-of-band PUT that sets ThresholdCheck to a Daily schedule.
step4-seed-daily:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step4-seed-daily CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": null, "Daily": {"Time": "2026-01-01T02:30:00"}, "Weekly": null, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step4-apply: Unrelated update (monitor_thresholds toggled back to false)
##   -- no schedule attribute changes -- this is what is expected to WIPE
##   the Daily schedule seeded by step4-seed-daily.
step4-apply:
	$(LAB_ENV) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15" -var="monitor_thresholds=false"

## step4-verify: Re-GET the demo CA -- PASS if the Daily schedule survived
##   (no bug on this Command/provider version), or a clearly-labeled
##   KNOWN-BUG FAIL if it was wiped to null (the repro this step exists to
##   demonstrate). A FAIL here is a correct harness outcome, not a crash.
step4-verify:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step4-verify CA_ID=<id>"; exit 1; fi
	@VERIFYFILE=$$(mktemp) && \
	 echo "    scratch verify file: $$VERIFYFILE" && \
	 $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) > "$$VERIFYFILE" && \
	 jq '.ThresholdCheck' "$$VERIFYFILE" && \
	 if jq -e '.ThresholdCheck.Daily != null' "$$VERIFYFILE" > /dev/null 2>&1; then \
	   rm -f "$$VERIFYFILE"; \
	   echo "PASS: out-of-band Daily schedule survived an unrelated apply."; \
	 else \
	   rm -f "$$VERIFYFILE"; \
	   echo "FAIL (KNOWN PROVIDER GAP): out-of-band Daily ThresholdCheck schedule was wiped to null by an unrelated terraform apply (monitor_thresholds toggle). See GNUmakefile step4 header for root cause. This is the known provider gap reproducing, not a harness failure."; \
	   exit 1; \
	 fi

# ---------------------------------------------------------------------------
# Step 5: Weekly-schedule deserialization failure (KNOWN BUG #185, confirmed
# 2026-08-07)
#
# Confirmed directly against Command 25.5 on kfclab: Command serializes
# ThresholdCheck.Weekly.Days as an array of day-name STRINGS (e.g.
# ["Monday","Wednesday","Friday"]), but keyfactor-go-client-sdk's generated
# SystemDayOfWeek.UnmarshalJSON only accepts a JSON number. Any CA carrying
# a Weekly schedule therefore makes EVERY terraform command that reads the
# CA (plan/apply/refresh/destroy) fail outright with a JSON unmarshal error
# -- this is the same ~80-enum int-only-unmarshal hazard tracked as
# keyfactor-go-client-sdk issue #185.
# ---------------------------------------------------------------------------
## step5-seed-weekly: Out-of-band PUT that sets ThresholdCheck to a Weekly schedule.
step5-seed-weekly:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step5-seed-weekly CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": null, "Daily": null, "Weekly": {"Days": [1,3,5], "Time": "2026-01-01T03:00:00"}, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step5-verify: Run `terraform plan` against the Weekly-seeded CA -- a
##   clearly-labeled KNOWN-BUG FAIL if it errors with the expected JSON
##   unmarshal message (the repro this step exists to demonstrate), a
##   distinct "harness/unexpected" FAIL if it errors any other way, or PASS
##   if the SDK has since been fixed to tolerate string day names.
step5-verify:
	@PLANFILE=$$(mktemp) && \
	 echo "    scratch plan file: $$PLANFILE" && \
	 $(LAB_ENV) $(TF) plan -no-color -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15" -var="monitor_thresholds=false" > "$$PLANFILE" 2>&1; \
	 PLAN_EXIT=$$?; \
	 cat "$$PLANFILE"; \
	 FLAT=$$(tr '\n' ' ' < "$$PLANFILE" | sed 's/│//g; s/  */ /g'); \
	 SIG_UNMARSHAL=0; SIG_WEEKLY=0; \
	 if printf '%s' "$$FLAT" | grep -q 'cannot unmarshal string into'; then SIG_UNMARSHAL=1; fi; \
	 if printf '%s' "$$FLAT" | grep -Eq '"Weekly" ?: ?\{ ?"Days" ?: ?\['; then SIG_WEEKLY=1; fi; \
	 if [ $$PLAN_EXIT -ne 0 ] && [ $$SIG_UNMARSHAL -eq 1 ] && [ $$SIG_WEEKLY -eq 1 ]; then \
	   rm -f "$$PLANFILE"; \
	   echo "FAIL (KNOWN PROVIDER BUG #185): terraform plan crashed reading a Weekly CA schedule -- Command returns ThresholdCheck.Weekly.Days as day-name strings, but the SDK's SystemDayOfWeek only unmarshals integers. This is a genuine provider/SDK bug reproduction, not a harness failure."; \
	   exit 1; \
	 elif [ $$PLAN_EXIT -ne 0 ]; then \
	   rm -f "$$PLANFILE"; \
	   echo "FAIL (harness/unexpected): terraform plan failed for a reason other than the expected #185 signature (json 'cannot unmarshal string into' error: $$SIG_UNMARSHAL, response body with \"Weekly\":{\"Days\":[ : $$SIG_WEEKLY) -- investigate."; \
	   exit 1; \
	 else \
	   rm -f "$$PLANFILE"; \
	   echo "PASS: terraform plan succeeded reading a Weekly CA schedule (SDK #185 fix appears to be present)."; \
	 fi

## step5-cleanup: Reset ThresholdCheck to null via a direct API PUT so
##   subsequent terraform commands (import-test/drift-check/destroy) can
##   read the CA again. REQUIRED because step5 deliberately leaves the CA in
##   a state that crashes every terraform Read (see step5-verify header) --
##   always run this even when step5-verify FAILs, since that failure is the
##   expected repro, not a reason to skip cleanup.
step5-cleanup:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step5-cleanup CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = null | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

# ---------------------------------------------------------------------------
# Import round-trip + destroy
# ---------------------------------------------------------------------------
## import-test: Remove the demo CA from state and re-import it by id.
##   The `state rm` only runs when the CA is in state: a bare `state rm` of an address that is not there
##   fails, which made a repeated `make import-test` abort after an earlier one failed between its
##   `state rm` and its import. `state rm` edits only the local state file, never the lab CA. One
##   if/fi, not `||`, because $(LAB_ENV) expands to a multi-statement `&&` chain.
import-test:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make import-test CA_ID=<id>"; exit 1; fi
	@if $(LAB_ENV) $(TF) state list 2>/dev/null | grep -qx "keyfactor_certificate_authority.demo"; then \
	  $(LAB_ENV) $(TF) state rm keyfactor_certificate_authority.demo || exit 1; \
	else \
	  echo "keyfactor_certificate_authority.demo is not in state (an earlier import-test failed after its state rm?); importing it directly."; \
	fi; \
	$(LAB_ENV) $(TF) import -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15" keyfactor_certificate_authority.demo $(CA_ID)

## import-drift-check: Final check, STRICT, right after import (there is no reconcile step): plan -out +
##   drift-check.sh; fails on anything that is not a write-only attribute (force_save, auth_certificate*)
##   or documented known drift. The CA computed attributes an import leaves unset show as
##   (known after apply) and are documented in ../known-drift/ca-import-noise.txt.
import-drift-check:
	$(LAB_ENV) $(call drift_check_sh,strict,drift-check)

## destroy: Destroy the demo CA
destroy:
	$(LAB_ENV) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15"
	@$(LAB_STATE_RELEASE)

## show: Show current outputs (ca_id, schedule state)
show:
	$(LAB_ENV) $(TF) output

## clean: Remove generated local files (never touches any real lab CA)
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

# ---------------------------------------------------------------------------
# Canonical target aliases (see repo harness conventions) -- thin wrappers
# around the step*/import-test/destroy targets above, which remain the
# primary, more precisely-named entry points for this demo's variant walk.
# ---------------------------------------------------------------------------

## plan: Alias for step1-plan
plan: step1-plan

## apply: Alias for step1-apply
apply: step1-apply

## import-all: Alias for import-test (CA_ID auto-derived from state)
import-all:
	@CA_ID=$$($(LAB_ENV) $(TF) output -raw ca_id) && $(MAKE) import-test CA_ID=$$CA_ID SUFFIX=$(SUFFIX)

## drift-check: Alias for import-drift-check
drift-check: import-drift-check

## lifecycle: Full walk -- step1 (declare both intervals) -> step2 (in-place
##   update) -> step3 (out-of-band threshold_check preservation across an
##   unrelated update, Interval variant) -> step4 (out-of-band Daily
##   schedule wipe check -- KNOWN PROVIDER GAP, Daily variant unmodeled in
##   this release) -> step5 (out-of-band Weekly schedule deserialization
##   check -- KNOWN BUG #185, unrelated SDK gap) -> import round-trip ->
##   destroy.
##
##   step4 and step5 are both expected to FAIL as known, already-tracked
##   gaps (unmodeled Daily/Weekly schedule variants), not regressions. Every
##   step's exit code is captured (not chained with &&/||) so an unexpected
##   failure anywhere never skips cleanup/destroy and never gets confused
##   with an actual harness-mechanics failure in
##   import-test/import-drift-check/destroy. `make lifecycle` exits non-zero
##   overall only when a harness step, import-test, the STRICT import-drift-check
##   or destroy failed; the summary names each failed check and its cause (for
##   the drift check: how many non-allowlisted attrs). step4/step5 reproducing
##   their known gap does not fail it -- read the summary lines to confirm they
##   did so with the expected signature rather than something new.
lifecycle: terraformrc
	$(MAKE) step1-apply SUFFIX=$(SUFFIX)
	$(MAKE) step1-plan SUFFIX=$(SUFFIX)
	$(MAKE) step2-apply SUFFIX=$(SUFFIX)
	$(MAKE) step2-plan SUFFIX=$(SUFFIX)
	@CA_ID=$$($(LAB_ENV) $(TF) output -raw ca_id); \
	 echo "==> demo CA id: $$CA_ID"; \
	 HARNESS_FAIL=0; HARNESS_FAILED=""; STEP4_EXIT=0; STEP4_RAN=0; STEP5_EXIT=0; STEP5_RAN=0; \
	 hfail() { echo "FAIL (harness): $$1 failed -- $${2:-see the output above.}"; HARNESS_FAIL=1; HARNESS_FAILED="$$HARNESS_FAILED  FAILED: $$1 -- $${2:-see the output above.}"$$'\n'; }; \
	 if ! $(MAKE) step3-seed CA_ID=$$CA_ID; then hfail step3-seed; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) step3-apply SUFFIX=$(SUFFIX); then hfail step3-apply; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) step3-verify CA_ID=$$CA_ID; then hfail step3-verify; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) step4-seed-daily CA_ID=$$CA_ID; then hfail step4-seed-daily; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) step4-apply SUFFIX=$(SUFFIX); then hfail step4-apply; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ]; then STEP4_RAN=1; if ! $(MAKE) step4-verify CA_ID=$$CA_ID; then STEP4_EXIT=1; fi; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) step5-seed-weekly CA_ID=$$CA_ID; then hfail step5-seed-weekly; fi; \
	 if [ $$HARNESS_FAIL -eq 0 ]; then STEP5_RAN=1; if ! $(MAKE) step5-verify SUFFIX=$(SUFFIX); then STEP5_EXIT=1; fi; fi; \
	 if [ $$STEP5_RAN -eq 1 ] && ! $(MAKE) step5-cleanup CA_ID=$$CA_ID; then hfail step5-cleanup "CA may be unreadable by terraform until manually reset."; fi; \
	 if ! $(MAKE) import-test CA_ID=$$CA_ID SUFFIX=$(SUFFIX); then \
	   hfail import-test; \
	 else \
	   DRIFT_LOG=$$(mktemp); \
	   $(MAKE) import-drift-check SUFFIX=$(SUFFIX) 2>&1 | tee "$$DRIFT_LOG"; DRIFT_RC=$${PIPESTATUS[0]}; \
	   if [ $$DRIFT_RC -ne 0 ]; then \
	     DRIFT_N=$$(sed -n 's/^DRIFT: \([0-9][0-9]*\) attrs.*/\1/p' "$$DRIFT_LOG" | tail -n 1); \
	     if [ -n "$$DRIFT_N" ] && [ "$$DRIFT_N" -gt 0 ]; then \
	       hfail import-drift-check "$$DRIFT_N non-allowlisted attrs; see the DRIFT-ATTR and DRIFT-RESOURCE lines above."; \
	     else \
	       hfail import-drift-check "terraform plan/show or the drift check itself failed before a drift count was printed; see the output above."; \
	     fi; \
	   fi; \
	   rm -f "$$DRIFT_LOG"; \
	 fi; \
	 if ! $(MAKE) destroy SUFFIX=$(SUFFIX); then hfail destroy "Demo CA $$CA_ID may be orphaned; check manually."; fi; \
	 echo "=============================================================="; \
	 echo "ca_schedule_demo summary:"; \
	 printf '%s' "$$HARNESS_FAILED"; \
	 if [ $$STEP4_RAN -ne 1 ]; then \
	   echo "  step4 (Daily-schedule wipe check, KNOWN PROVIDER GAP):   SKIPPED (an earlier step failed -- see the FAILED lines above)."; \
	 elif [ $$STEP4_EXIT -ne 0 ]; then \
	   echo "  step4 (Daily-schedule wipe check, KNOWN PROVIDER GAP):   KNOWN GAP reproduced (expected -- Daily schedule variant unmodeled in this release, not part of this pass)."; \
	 else \
	   echo "  step4 (Daily-schedule wipe check, KNOWN PROVIDER GAP):   PASS (unexpected -- Daily-variant preservation appears present)."; \
	 fi; \
	 if [ $$STEP5_RAN -ne 1 ]; then \
	   echo "  step5 (Weekly-schedule deserialization, SDK #185):   SKIPPED (an earlier step failed -- see the FAILED lines above)."; \
	 elif [ $$STEP5_EXIT -ne 0 ]; then \
	   echo "  step5 (Weekly-schedule deserialization, SDK #185):   KNOWN BUG #185 reproduced (expected -- separate SDK-level fix, not part of this pass)."; \
	 else \
	   echo "  step5 (Weekly-schedule deserialization, SDK #185):   PASS (unexpected -- #185 appears fixed too)."; \
	 fi; \
	 echo "=============================================================="; \
	 if [ $$HARNESS_FAIL -ne 0 ]; then exit 1; fi

.PHONY: build authcert init validate step1-apply step1-plan step2-apply step2-plan \
        step3-seed step3-apply step3-verify \
        step4-seed-daily step4-apply step4-verify \
        step5-seed-weekly step5-verify step5-cleanup \
        import-test import-drift-check destroy show clean \
        plan apply import-all drift-check lifecycle
