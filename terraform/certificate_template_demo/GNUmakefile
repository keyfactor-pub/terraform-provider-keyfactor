## certificate_template_demo/GNUmakefile
##
## Import + update demo for keyfactor_certificate_template. Templates cannot
## be created via the Command API -- this resource must be imported by
## integer ID before any update is possible.
##
## KNOWN GAP (see main.tf header for full detail, incl. issue #195 status):
## `lab-update` fails with "Provider produced inconsistent result after
## apply" on display_name/allowed_requesters/key_retention whenever
## allowed_requesters is left undeclared -- allowed_requesters is Optional
## but not Computed, so the framework rejects the corrected (non-null) value
## fix #195's preserveAllowedRequesters now legitimately returns. `lab-update`
## reports this as a clear FAIL, not a harness crash -- that failure IS the
## point of this demo on labs with the gap.
##
## Usage:
##   cd terraform/certificate_template_demo
##   make build
##   make init
##   make lab-import-existing KEYFACTOR_ENV_FILE=~/.env_<lab>   # TEMPLATE_SHORT_NAME=AnyCA_lab-role unless overridden
##   make lab-update                    # changes the SHARED template's friendly_name, then restores it
##   make lab-restore-friendly-name     # only after an interrupted/failed restore (uses the saved capture)

## The template is found BY NAME at run time, never by a baked-in ID: IDs differ from lab to lab, so a hard-coded
## `6` updates (and renames) a different template, or none, on another lab. TEMPLATE_ID is resolved lazily,
## once per make run, through the Command API of the lab KEYFACTOR_ENV_FILE names (terraform/lab-resolve.sh):
## exactly one template must have TemplateName or CommonName equal to TEMPLATE_SHORT_NAME, otherwise the
## target stops with the list of templates that do exist. A TEMPLATE_ID given explicitly (TEMPLATE_ID=<id>
## on the command line or in the environment) skips the lookup. The same name is passed to terraform as
## TF_VAR_template_short_name, so the data source and the imported ID are always the same template.
TEMPLATE_SHORT_NAME ?= AnyCA_lab-role
TEMPLATE_ID ?= $(eval TEMPLATE_ID := $(strip $(shell set -a; . $(KEYFACTOR_ENV_FILE); set +a; $(LAB_RESOLVE) template "$(TEMPLATE_SHORT_NAME)" --field Id)))$(eval export TEMPLATE_ID)$(if $(TEMPLATE_ID),$(TEMPLATE_ID),$(error could not resolve the certificate template '$(TEMPLATE_SHORT_NAME)' by name; see the lab-resolve message above))
LAB_ENV_EXTRA_EXPORTS = TF_VAR_template_short_name="$(TEMPLATE_SHORT_NAME)"

include ../demo-common.mk

## plan: Show the execution plan (informational only until imported)
plan:
	$(UNSET_BASIC) $(TF) plan

## apply: DISABLED -- templates cannot be created via API; use import-existing.
apply:
	@echo "SKIPPED: certificate_template_demo cannot create templates (Command API limitation); use 'make import-all TEMPLATE_ID=<id>' instead."

## import-existing / import-all: Import the existing template by ID (re-runnable).
##   A bare `terraform import` of a resource that is already in state (a prior run, this demo
##   never destroys) fails with "Resource already managed by Terraform". If the template is
##   already in state it is removed from STATE first (`terraform state rm` edits only the local
##   state file, it never calls the Command API, so the real lab template is untouched) and then
##   imported again. That is deliberately not "skip the import when already in state": the import
##   round-trip is what this target tests, so every run must perform it, and a stale entry (e.g.
##   imported from a different TEMPLATE_ID) must not be mistaken for a passing import. If the
##   import fails after the `state rm` the state is simply empty and the next run imports again.
##   (lab-update's own step [1/4] only needs the template to BE in state, so it keeps the
##   skip-if-present guard.)
## NOTE: the check and the import are deliberately wrapped in an
##   explicit if/then/fi, NOT spliced together with a bare `||`.
##   $(UNSET_BASIC)/$(LAB_ENV) each expand to a MULTI-STATEMENT `&&`/`;`
##   chain, not a single atomic command -- `A && B && CHECK || C && D && E`
##   parses left-to-right at equal precedence as `(((A&&B&&CHECK)||C)&&D)&&E`,
##   so only the FIRST command after `||` is actually gated; every command
##   after that runs unconditionally regardless of CHECK's result. This
##   silently defeated an earlier "skip import if already in state" guard
##   here (confirmed 2026-08-07: it still tried to re-import every time and
##   crashed with "Resource already managed by Terraform").
import-existing:
	@if $(UNSET_BASIC) $(TF) state list 2>/dev/null | grep -qx "keyfactor_certificate_template.demo"; then \
	  echo "keyfactor_certificate_template.demo already in state; removing it from state (local only, the lab template is untouched) so the import below is a fresh round-trip."; \
	  $(UNSET_BASIC) $(TF) state rm keyfactor_certificate_template.demo || exit 1; \
	fi; \
	$(UNSET_BASIC) $(TF) import keyfactor_certificate_template.demo $(TEMPLATE_ID)

import-all: import-existing

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a
##   write-only attribute or documented known drift. With friendly_name_override unset the demo
##   does not manage friendly_name (see main.tf), so after the import and the lab-update restore the
##   plan must be empty; any attribute it lists is a real difference between the template and what
##   this demo declares.
drift-check:
	$(drift_check_strict)

## destroy: DISABLED -- this demo never deletes a real template.
destroy:
	@echo "SKIPPED: certificate_template_demo never destroys a real lab template."

## clean: Remove generated files
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

## all: build, init, validate, import-all, drift-check
all: build init validate import-all drift-check

## lab-import-existing / lab-import-all / lab-drift-check:
lab-import-existing:
	$(LAB_ENV) $(MAKE) import-existing TEMPLATE_ID=$(TEMPLATE_ID)

lab-import-all: lab-import-existing

lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check

lab-plan: lab-drift-check

lab-apply:
	@echo "SKIPPED: certificate_template_demo cannot create templates; use 'make lab-import-all' instead of 'make lab-apply'."

lab-destroy:
	@echo "SKIPPED: certificate_template_demo never destroys a real lab template."

# ---------------------------------------------------------------------------
# Restoring the shared template's original friendly_name
#
# The demo's template (TEMPLATE_SHORT_NAME, AnyCA_lab-role by default) is SHARED lab state, and lab-update
# changes its friendly_name. The old "revert" re-applied with the override unset, so
# main.tf fell back to the data source's display_name -- which, after the change, already
# reads back the NEW name (Command mirrors friendly_name into display_name) -- and the
# revert was a no-op that left the lab changed. Now:
#   * lab-capture-friendly-name reads the current FriendlyName from the Command API (the
#     authority; Terraform state may hold a stale value) into ORIG_FN_FILE, a tfvars JSON
#     file of the form {"friendly_name_override": "<original>"}. The original can be "".
#   * lab-restore-friendly-name applies with -var-file=ORIG_FN_FILE, so the exact original
#     goes back (main.tf treats "" as a real value, only null as unset), then verifies it.
#   * lab-verify-friendly-name re-reads the API and compares with the capture. It is the
#     judge of success, not terraform's exit code: a restore that terraform reports as an
#     error but that the API confirms counts as restored (with a warning), and one that
#     terraform reports as fine but the API does not confirm FAILS. In particular, if
#     Command refuses to clear a friendly_name back to empty, this fails loudly with the
#     value it still holds instead of pretending.
# The capture file is removed only after a verified restore. If it already exists, a
# previous run changed the template and did not restore it, so capture refuses to run
# (otherwise it would record the already-changed name as the "original").
# ---------------------------------------------------------------------------
ORIG_FN_FILE ?= .orig_friendly_name.tfvars.json
TPL_URL       = https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Templates
TPL_API_GET   = curl -sf $$CURL_TLS "$(TPL_URL)/$(TEMPLATE_ID)" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -K "$$KFCFG"

## lab-capture-friendly-name: Record the template's current friendly_name from the Command API in ORIG_FN_FILE (read-only; refuses to overwrite an existing capture)
lab-capture-friendly-name:
	@if [ -e "$(ORIG_FN_FILE)" ]; then \
	  echo "FAIL: $(ORIG_FN_FILE) already exists: an earlier lab-update changed template $(TEMPLATE_ID) and did not restore it ($$(jq -c .friendly_name_override $(ORIG_FN_FILE) 2>/dev/null))."; \
	  echo "      Run 'make lab-restore-friendly-name' to put that value back, or delete $(ORIG_FN_FILE) to accept the template's current name as the original."; \
	  exit 1; \
	fi
	@$(LAB_ENV) $(KF_CURL_AUTH) set -o pipefail; \
	 $(TPL_API_GET) | jq -ce --argjson id $(TEMPLATE_ID) 'if .Id == $$id then {friendly_name_override: (.FriendlyName // "")} else error("the Command API did not return template \($$id)") end' > "$(ORIG_FN_FILE).tmp" \
	 && mv "$(ORIG_FN_FILE).tmp" "$(ORIG_FN_FILE)" \
	 || { rm -f "$(ORIG_FN_FILE).tmp"; echo "FAIL: could not read template $(TEMPLATE_ID)'s friendly_name from the Command API; nothing was changed."; exit 1; }
	@echo "    original friendly_name of template $(TEMPLATE_ID): $$(jq -c .friendly_name_override $(ORIG_FN_FILE)) (saved in $(ORIG_FN_FILE))"

## lab-verify-friendly-name: Fail unless the Command API's friendly_name equals the capture in ORIG_FN_FILE; removes the capture on success
lab-verify-friendly-name:
	@test -s "$(ORIG_FN_FILE)" || { echo "FAIL: no $(ORIG_FN_FILE): nothing was captured, so there is no original friendly_name to verify against."; exit 1; }
	@$(LAB_ENV) $(KF_CURL_AUTH) set -o pipefail; \
	 WANT=$$(jq -c .friendly_name_override "$(ORIG_FN_FILE)") && \
	 NOW=$$($(TPL_API_GET) | jq -ce '.FriendlyName // ""') \
	 || { echo "FAIL: could not read template $(TEMPLATE_ID)'s friendly_name from the Command API to verify the restore; $(ORIG_FN_FILE) is kept."; exit 1; }; \
	 if [ "$$NOW" = "$$WANT" ]; then \
	   echo "PASS: template $(TEMPLATE_ID) friendly_name is $$NOW, its original value (verified through the Command API)."; \
	   rm -f "$(ORIG_FN_FILE)"; \
	 else \
	   echo "FAIL: template $(TEMPLATE_ID) friendly_name is $$NOW but was $$WANT before lab-update, so the SHARED lab template was NOT restored."; \
	   echo "      $(ORIG_FN_FILE) is kept. If Command refuses to set this friendly_name (for example to clear it back to empty), restore it by hand in Command."; \
	   exit 1; \
	 fi

## lab-restore-friendly-name: Apply the friendly_name captured in ORIG_FN_FILE, then verify it through the API (safe to re-run)
lab-restore-friendly-name:
	@test -s "$(ORIG_FN_FILE)" || { echo "FAIL: no $(ORIG_FN_FILE): nothing was captured, so there is no original friendly_name to restore."; exit 1; }
	@echo "==> restoring template $(TEMPLATE_ID) friendly_name to $$(jq -c .friendly_name_override $(ORIG_FN_FILE))"
	@$(LAB_ENV) $(TF) apply -auto-approve -no-color -var-file="$(ORIG_FN_FILE)"; \
	 RESTORE_APPLY_EXIT=$$?; \
	 if [ $$RESTORE_APPLY_EXIT -ne 0 ]; then echo "WARN: terraform apply exited $$RESTORE_APPLY_EXIT while restoring; the Command API check below decides whether the template was restored."; fi; \
	 $(MAKE) --no-print-directory lab-verify-friendly-name

## lab-update: Apply a safe friendly_name change to exercise Update(), then ALWAYS restore the original.
##   Reports a clear PASS/FAIL -- a FAIL here on labs with the known
##   inconsistent-result-after-apply gap (see main.tf header, issue #195) is
##   expected and IS the point of this demo, not a harness crash.
##   The template is shared lab state: the original friendly_name (possibly empty) is read
##   from the Command API first and restored afterwards even when the change failed, and
##   the restore is verified through the API. A restore that does not hold is reported as
##   "FAIL (harness)" (see the block above), never as success.
lab-update:
	@echo "==> [1/4] import (if not already in state)..."
	@if $(LAB_ENV) $(TF) state list 2>/dev/null | grep -qx "keyfactor_certificate_template.demo"; then \
	  echo "keyfactor_certificate_template.demo already in state; skipping import."; \
	else \
	  $(LAB_ENV) $(TF) import keyfactor_certificate_template.demo $(TEMPLATE_ID); \
	fi
	@echo "==> [2/4] capture the original friendly_name from the Command API..."
	@$(MAKE) --no-print-directory lab-capture-friendly-name
	@echo "==> [3/4] apply friendly_name change..."
	@APPLYFILE=$$(mktemp) && \
	 echo "    scratch apply-log file: $$APPLYFILE" && \
	 $(LAB_ENV) TF_VAR_friendly_name_override="Terraform Harness Demo ($(TEMPLATE_ID))" \
	  $(TF) apply -auto-approve -no-color > "$$APPLYFILE" 2>&1; \
	 APPLY_EXIT=$$?; \
	 cat "$$APPLYFILE"; \
	 INCONSISTENT=0; \
	 if grep -q "Provider produced inconsistent result after apply" "$$APPLYFILE"; then INCONSISTENT=1; fi; \
	 rm -f "$$APPLYFILE"; \
	 echo "==> [4/4] restore the original friendly_name (always, even if the change above failed)..."; \
	 if ! $(MAKE) --no-print-directory lab-restore-friendly-name; then \
	   echo "FAIL (harness): template $(TEMPLATE_ID)'s original friendly_name was NOT restored -- the shared lab template is left changed (see above)."; \
	   exit 1; \
	 fi; \
	 if [ $$APPLY_EXIT -eq 0 ]; then \
	   echo "PASS: template update succeeded and the original friendly_name is restored."; \
	 else \
	   echo "FAIL: template update failed (apply exit $$APPLY_EXIT); see the error above. The original friendly_name is restored."; \
	   if [ $$INCONSISTENT -eq 1 ]; then echo "      The apply output contains \"Provider produced inconsistent result after apply\", the failure class documented in main.tf's header (issue #195)."; fi; \
	   exit 1; \
	 fi

## lifecycle: Full lifecycle for this demo: import-all -> lab-update -> drift-check
##   (no apply/destroy -- see header)
## lifecycle: import-all -> lab-update (KNOWN PROVIDER BUGS: see main.tf
##   header -- expected to FAIL on labs with either gap) -> lab-drift-check
##   ALWAYS runs (even after a known lab-update failure) and never mutates
##   anything. It is STRICT: friendly_name is unmanaged unless
##   friendly_name_override is set (main.tf), so after the restore the plan
##   must be empty, and a leftover difference fails the demo.
lifecycle: terraformrc
	@$(MAKE) lab-import-all || exit 1; \
	 UPDATE_EXIT=0; \
	 if ! $(MAKE) lab-update; then UPDATE_EXIT=1; fi; \
	 $(MAKE) lab-drift-check || exit 1; \
	 echo "=============================================================="; \
	 if [ $$UPDATE_EXIT -ne 0 ]; then \
	   echo "certificate_template_demo summary: lab-update FAILED -- see its FAIL line above for the cause (the known gap in main.tf's header is named there only when the apply output matched it). A 'FAIL (harness)' line above means the original friendly_name was NOT restored and the shared template is left changed."; \
	 else \
	   echo "certificate_template_demo summary: lab-update PASS (original friendly_name restored)."; \
	 fi; \
	 echo "=============================================================="; \
	 if [ $$UPDATE_EXIT -ne 0 ]; then exit 1; fi

.PHONY: build init validate plan apply import-existing import-all drift-check destroy clean all \
        lab-import-existing lab-import-all lab-drift-check lab-plan lab-apply lab-destroy lab-update lifecycle \
        lab-capture-friendly-name lab-verify-friendly-name lab-restore-friendly-name
