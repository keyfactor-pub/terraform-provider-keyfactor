## ca_schedule_demo/GNUmakefile
##
## keyfactor_certificate_authority CA schedule lifecycle validation, covering
## the flat interval-minutes schedule fields (full_scan_interval_minutes,
## incremental_scan_interval_minutes, threshold_check_interval_minutes) --
## see main.tf's header for schema notes. The provider models Interval
## schedules only; steps 4-8 seed schedules of the other kinds (Daily,
## Weekly, Monthly) out-of-band through the API, bypassing Terraform, and
## check that Terraform preserves them across an unrelated update, warns about
## them, replaces one only when its interval attribute is set, and still
## preserves them after an import. Before the fix every one of these was wiped
## by the next apply; a FAIL in steps 4-8 is therefore a regression.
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
##   make step4-plan        # the plan warns that Command holds a schedule Terraform does not manage
##   make step4-apply       # unrelated update (monitor_thresholds toggle back)
##   make step4-verify      # the Daily schedule must have survived
##   make step5-seed-weekly # out-of-band: seed a Weekly ThresholdCheck schedule
##   make step5-plan        # the plan succeeds (day names deserialize) and warns
##   make step5-apply       # unrelated update
##   make step5-verify      # the Weekly schedule must have survived
##   make step6-seed-monthly / step6-apply / step6-verify   # the same for a Monthly schedule
##   make step7-seed-daily-fullscan # out-of-band: a Daily FullScan, while full_scan_interval_minutes is declared
##   make step7-apply       # the declared interval replaces it (and warns); other schedules still preserved
##   make step7-verify      # FullScan is now the Interval schedule; ThresholdCheck (Monthly) untouched
##   make import-test     # import round-trip + drift-check
##   make step8-apply       # an apply right after the import (the headline case) ...
##   make step8-verify      # ... must not have cleared the Monthly ThresholdCheck
##   make destroy
##   make lifecycle        # runs all of the above in order

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
# monitor_thresholds=true: step7-apply, the last apply before import-test, leaves the CA with it true, so the
# plan right after the import must use that value or the check reports monitor_thresholds as drift.
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15" -var="monitor_thresholds=true"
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
# Steps 4-7: schedules that are not Interval schedules (Daily, Weekly,
# Monthly). The provider models Interval schedules only, so these read as null
# in state. Command's PUT /CertificateAuthority replaces the whole CA: before
# the fix an update left such a schedule out of the request and Command cleared
# it, so ANY apply after an out-of-band Daily/Weekly/Monthly schedule (or after
# an import of a CA that has one) wiped it. The update now reads the CA again
# and sends such a schedule back unchanged unless its *_interval_minutes
# attribute is set; the refresh warns that Command holds one. A FAIL in these
# steps is a REGRESSION, not a known gap. (Weekly additionally used to crash
# every terraform command that read the CA, SDK #185: Command returns the days
# by name and the SDK only read numbers; the SDK now reads both.)
#
# Every step toggles monitor_thresholds so that the apply is an UPDATE of an
# attribute unrelated to any schedule. CS_VARS are the variables of the
# config as step2 left it (full_scan_interval_minutes=120 declared,
# incremental_scan_interval_minutes=15 declared, threshold_check not declared).
# ---------------------------------------------------------------------------
CS_VARS = -var="suffix=$(SUFFIX)" -var="full_scan_interval_minutes=120" -var="incremental_scan_interval_minutes=15"

## plan_expect_unmanaged_warning(label, monitor_thresholds): terraform plan must succeed, must not plan a
##   schedule change, and must warn that Command holds a schedule Terraform does not manage.
define plan_expect_unmanaged_warning
@PLANFILE=$$(mktemp) && \
 echo "    scratch plan file: $$PLANFILE" && \
 $(LAB_ENV) $(TF) plan -no-color $(CS_VARS) -var="monitor_thresholds=$(2)" > "$$PLANFILE" 2>&1; \
 PLAN_EXIT=$$?; \
 cat "$$PLANFILE"; \
 if [ $$PLAN_EXIT -ne 0 ]; then \
   rm -f "$$PLANFILE"; \
   echo "FAIL (regression): terraform plan failed reading a CA that holds $(1)."; exit 1; \
 elif ! grep -q "schedules that Terraform does not manage" "$$PLANFILE"; then \
   rm -f "$$PLANFILE"; \
   echo "FAIL (regression): terraform plan did not warn that Command holds $(1) that Terraform does not manage."; exit 1; \
 else \
   rm -f "$$PLANFILE"; \
   echo "PASS: terraform plan reads $(1) and warns that Terraform does not manage it."; \
 fi
endef

## verify_ca_schedule(label, jq filter): GET the demo CA; the jq filter must be true.
define verify_ca_schedule
@if [ -z "$(CA_ID)" ]; then echo "Usage: make $@ CA_ID=<id>"; exit 1; fi
@VERIFYFILE=$$(mktemp) && \
 echo "    scratch verify file: $$VERIFYFILE" && \
 $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) > "$$VERIFYFILE" && \
 jq '{FullScan, IncrementalScan, ThresholdCheck}' "$$VERIFYFILE" && \
 if jq -e '$(2)' "$$VERIFYFILE" > /dev/null 2>&1; then \
   rm -f "$$VERIFYFILE"; \
   echo "PASS: $(1)"; \
 else \
   rm -f "$$VERIFYFILE"; \
   echo "FAIL (regression): $(1) -- Command no longer holds it."; \
   exit 1; \
 fi
endef

# --- Step 4: Daily ThresholdCheck -------------------------------------------
## step4-seed-daily: Out-of-band PUT that sets ThresholdCheck to a Daily schedule.
step4-seed-daily:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step4-seed-daily CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": null, "Daily": {"Time": "2026-01-01T02:30:00"}, "Weekly": null, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step4-plan: The plan reads the Daily schedule and warns about it.
step4-plan:
	$(call plan_expect_unmanaged_warning,a Daily ThresholdCheck schedule,false)

## step4-apply: Unrelated update (monitor_thresholds toggled to false); must NOT clear the Daily schedule.
step4-apply:
	$(LAB_ENV) $(TF) apply -auto-approve $(CS_VARS) -var="monitor_thresholds=false"

## step4-verify: The Daily ThresholdCheck schedule survived the unrelated apply.
step4-verify:
	$(call verify_ca_schedule,the Daily ThresholdCheck schedule survived an unrelated apply,.ThresholdCheck.Daily != null)

# --- Step 5: Weekly ThresholdCheck ------------------------------------------
## step5-seed-weekly: Out-of-band PUT that sets ThresholdCheck to a Weekly schedule (Monday, Wednesday, Friday).
step5-seed-weekly:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step5-seed-weekly CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": null, "Daily": null, "Weekly": {"Days": [1,3,5], "Time": "2026-01-01T03:00:00"}, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step5-plan: The plan reads the Weekly schedule (Command returns the days by name) and warns about it.
step5-plan:
	$(call plan_expect_unmanaged_warning,a Weekly ThresholdCheck schedule,true)

## step5-apply: Unrelated update (monitor_thresholds toggled to true); must NOT clear the Weekly schedule.
step5-apply:
	$(LAB_ENV) $(TF) apply -auto-approve $(CS_VARS) -var="monitor_thresholds=true"

## step5-verify: The Weekly ThresholdCheck schedule (three days) survived the unrelated apply.
step5-verify:
	$(call verify_ca_schedule,the Weekly ThresholdCheck schedule survived an unrelated apply,(.ThresholdCheck.Weekly.Days | length) == 3)

## step5-cleanup: Reset ThresholdCheck to null with a direct API PUT. No longer part of the lifecycle (a Weekly
##   schedule no longer makes terraform fail to read the CA); kept for resetting a CA by hand.
step5-cleanup:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step5-cleanup CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = null | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

# --- Step 6: Monthly ThresholdCheck -----------------------------------------
## step6-seed-monthly: Out-of-band PUT that sets ThresholdCheck to a Monthly schedule (the 15th).
step6-seed-monthly:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step6-seed-monthly CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.ThresholdCheck = {"Interval": null, "Daily": null, "Weekly": null, "Monthly": {"Day": 15, "Time": "2026-01-01T04:45:00"}, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step6-apply: Unrelated update (monitor_thresholds toggled to false); must NOT clear the Monthly schedule.
step6-apply:
	$(LAB_ENV) $(TF) apply -auto-approve $(CS_VARS) -var="monitor_thresholds=false"

## step6-verify: The Monthly ThresholdCheck schedule survived the unrelated apply.
step6-verify:
	$(call verify_ca_schedule,the Monthly ThresholdCheck schedule survived an unrelated apply,.ThresholdCheck.Monthly.Day == 15)

# --- Step 7: a declared interval replaces a schedule of another kind --------
# full_scan_interval_minutes IS declared (120). Seed a Daily FullScan out of
# band: the refresh reads it as null, so the plan shows the attribute changing
# to 120, and the apply replaces the Daily schedule with the Interval one
# (with a warning that says so) while the Monthly ThresholdCheck, which is not
# declared, is preserved.
## step7-seed-daily-fullscan: Out-of-band PUT that sets FullScan to a Daily schedule.
step7-seed-daily-fullscan:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make step7-seed-daily-fullscan CA_ID=<id>"; exit 1; fi
	$(require_authcert_b64)
	$(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq --arg b64 "$(AUTHCERT_B64)" '.FullScan = {"Interval": null, "Daily": {"Time": "2026-01-01T01:15:00"}, "Weekly": null, "Monthly": null, "ExactlyOnce": null} | .AuthCertificate = {"SecretValue": $$b64} | .AuthCertificatePassword = {"SecretValue": "fakepassword"}' | \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-update-ca KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

## step7-apply: The apply replaces the Daily FullScan with the declared interval and says so.
step7-apply:
	@APPLYFILE=$$(mktemp) && \
	 echo "    scratch apply file: $$APPLYFILE" && \
	 $(LAB_ENV) $(TF) apply -auto-approve -no-color $(CS_VARS) -var="monitor_thresholds=true" > "$$APPLYFILE" 2>&1; \
	 APPLY_EXIT=$$?; \
	 cat "$$APPLYFILE"; \
	 if [ $$APPLY_EXIT -ne 0 ]; then \
	   rm -f "$$APPLYFILE"; echo "FAIL: terraform apply failed."; exit 1; \
	 elif ! grep -q "Certificate authority schedule replaced" "$$APPLYFILE"; then \
	   rm -f "$$APPLYFILE"; echo "FAIL (regression): the apply did not warn that it replaced the Daily FullScan schedule."; exit 1; \
	 else \
	   rm -f "$$APPLYFILE"; echo "PASS: the apply replaced the Daily FullScan schedule and warned."; \
	 fi

## step7-verify: FullScan is now the declared Interval schedule (Daily gone); the Monthly ThresholdCheck is untouched.
step7-verify:
	$(call verify_ca_schedule,the declared interval replaced the Daily FullScan and the Monthly ThresholdCheck survived,.FullScan.Interval.Minutes == 120 and .FullScan.Daily == null and .ThresholdCheck.Monthly.Day == 15)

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
# ---------------------------------------------------------------------------
# Step 8: the headline case -- an apply right after an IMPORT. This demo's
# config declares write-only attributes (auth_certificate, its password,
# force_save) that an import cannot bring into state, so the first plan after
# `terraform import` is an update; before the fix that first apply wiped every
# schedule of another kind that the CA held (and before the import fix an
# import planned an update even for a config declaring none). Runs after import-test and import-drift-check, with the CA still
# holding the Monthly ThresholdCheck from step 6 and the Interval FullScan
# from step 7.
# ---------------------------------------------------------------------------
## step8-apply: Unrelated update (monitor_thresholds toggled to false) on the freshly imported resource.
step8-apply:
	$(LAB_ENV) $(TF) apply -auto-approve $(CS_VARS) -var="monitor_thresholds=false"

## step8-verify: The imported CA's Monthly ThresholdCheck and Interval FullScan survived the first apply.
step8-verify:
	$(call verify_ca_schedule,the Monthly ThresholdCheck and the Interval FullScan survived the first apply after an import,.FullScan.Interval.Minutes == 120 and .ThresholdCheck.Monthly.Day == 15)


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

## lifecycle: Full walk -- step1 (declare both intervals) -> step2 (in-place update) -> step3 (out-of-band
##   Interval threshold_check preserved across an unrelated update) -> step4 (Daily) -> step5 (Weekly) ->
##   step6 (Monthly) each seeded out-of-band, read with a warning, and preserved across an unrelated update ->
##   step7 (a declared interval replaces a Daily FullScan, with a warning, and preserves the rest) -> import
##   round-trip + strict drift check -> step8 (the first apply after the import preserves the schedules) ->
##   destroy.
##
##   Every check in steps 3-8 is a regression check: a schedule that does not survive is a FAIL. Every step's
##   exit code is captured (not chained with &&/||) so a failure anywhere never skips import-test/destroy;
##   a failed step stops the walk through steps 3-7 (later steps would only cascade). `make lifecycle` exits
##   non-zero overall when a step, import-test, the STRICT import-drift-check, step8 or destroy failed; the
##   summary names each failed check and its cause (for the drift check: how many non-allowlisted attrs).
lifecycle: terraformrc
	$(MAKE) step1-apply SUFFIX=$(SUFFIX)
	$(MAKE) step1-plan SUFFIX=$(SUFFIX)
	$(MAKE) step2-apply SUFFIX=$(SUFFIX)
	$(MAKE) step2-plan SUFFIX=$(SUFFIX)
	@CA_ID=$$($(LAB_ENV) $(TF) output -raw ca_id); \
	 echo "==> demo CA id: $$CA_ID"; \
	 HARNESS_FAIL=0; HARNESS_FAILED=""; IMPORT_OK=0; \
	 hfail() { echo "FAIL (harness): $$1 failed -- $${2:-see the output above.}"; HARNESS_FAIL=1; HARNESS_FAILED="$$HARNESS_FAILED  FAILED: $$1 -- $${2:-see the output above.}"$$'\n'; }; \
	 step() { if [ $$HARNESS_FAIL -eq 0 ] && ! $(MAKE) "$$@"; then hfail "$$1"; fi; }; \
	 step step3-seed CA_ID=$$CA_ID; \
	 step step3-apply SUFFIX=$(SUFFIX); \
	 step step3-verify CA_ID=$$CA_ID; \
	 step step4-seed-daily CA_ID=$$CA_ID; \
	 step step4-plan SUFFIX=$(SUFFIX); \
	 step step4-apply SUFFIX=$(SUFFIX); \
	 step step4-verify CA_ID=$$CA_ID; \
	 step step5-seed-weekly CA_ID=$$CA_ID; \
	 step step5-plan SUFFIX=$(SUFFIX); \
	 step step5-apply SUFFIX=$(SUFFIX); \
	 step step5-verify CA_ID=$$CA_ID; \
	 step step6-seed-monthly CA_ID=$$CA_ID; \
	 step step6-apply SUFFIX=$(SUFFIX); \
	 step step6-verify CA_ID=$$CA_ID; \
	 step step7-seed-daily-fullscan CA_ID=$$CA_ID; \
	 step step7-apply SUFFIX=$(SUFFIX); \
	 step step7-verify CA_ID=$$CA_ID; \
	 if ! $(MAKE) import-test CA_ID=$$CA_ID SUFFIX=$(SUFFIX); then \
	   hfail import-test; \
	 else \
	   IMPORT_OK=1; \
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
	 if [ $$IMPORT_OK -eq 1 ]; then \
	   for t in step8-apply step8-verify; do \
	     if ! $(MAKE) $$t CA_ID=$$CA_ID SUFFIX=$(SUFFIX); then hfail $$t; break; fi; \
	   done; \
	 fi; \
	 if ! $(MAKE) destroy SUFFIX=$(SUFFIX); then hfail destroy "Demo CA $$CA_ID may be orphaned; check manually."; fi; \
	 echo "=============================================================="; \
	 echo "ca_schedule_demo summary:"; \
	 printf '%s' "$$HARNESS_FAILED"; \
	 if [ $$HARNESS_FAIL -eq 0 ]; then echo "  all steps passed: Daily, Weekly and Monthly schedules were read with a warning and preserved by updates and by the first apply after an import; a declared interval replaced a Daily schedule."; fi; \
	 echo "=============================================================="; \
	 if [ $$HARNESS_FAIL -ne 0 ]; then exit 1; fi

.PHONY: build authcert init validate step1-apply step1-plan step2-apply step2-plan \
        step3-seed step3-apply step3-verify \
        step4-seed-daily step4-plan step4-apply step4-verify \
        step5-seed-weekly step5-plan step5-apply step5-verify step5-cleanup \
        step6-seed-monthly step6-apply step6-verify \
        step7-seed-daily-fullscan step7-apply step7-verify \
        step8-apply step8-verify \
        import-test import-drift-check destroy show clean \
        plan apply import-all drift-check lifecycle
