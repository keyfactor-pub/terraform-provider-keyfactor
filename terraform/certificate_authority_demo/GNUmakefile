## certificate_authority_demo/GNUmakefile
##
## Import/read smoke test for keyfactor_certificate_authority, covering PR
## #179's enumPtrToTfInt64 refactor (enrollmentTypePtrToTfInt64,
## keyRetentionPtrToTfInt64, cleanupTimeUnitsPtrToTfInt64 now delegate to the
## shared generic helper). No behavior change was intended by that refactor.
##
## Deliberately IMPORT-ONLY: unlike this repo's other lab demos, this one
## never creates or destroys a CA connection -- there is exactly one real CA
## in this lab and fabricating a second risks confusing its PKI setup for no
## benefit (the refactor only touches Read()'s enum conversion, which import
## + a plan/refresh already exercises against the real, existing CA).
##
## The CA is found BY NAME at run time, never by a baked-in ID: IDs differ from lab to lab, so a hard-coded
## `2` imports a different CA (or none) on another lab. LAB_ENV_PRE looks CA_NAME up through the Command API
## of the lab KEYFACTOR_ENV_FILE names (terraform/lab-resolve.sh), requires exactly one match, and exports its
## id (CA_ID) plus the logical name, host name and type the demo must declare (TF_VAR_logical_name /
## TF_VAR_host_name / TF_VAR_ca_type), so the config describes the CA the lab really has. No such CA: the
## target fails with the list of CAs that do exist.
##
## Usage:
##   cd terraform/certificate_authority_demo
##   make build
##   make init
##   make lab-import-existing KEYFACTOR_ENV_FILE=~/.env_<lab>        # CA_NAME='OpenBao PKI' unless overridden
##   make lab-drift-check     KEYFACTOR_ENV_FILE=~/.env_<lab>

CA_NAME       ?= OpenBao PKI
LAB_ENV_PRE    = R=$$($(LAB_RESOLVE) ca "$(CA_NAME)" --export CA_ID=Id TF_VAR_logical_name=LogicalName TF_VAR_host_name=HostName TF_VAR_ca_type=CAType) && eval "$$R" &&

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
# No known-drift file: this config declares no write-only attribute, and ImportState leaves the four
# write-only secrets null, so the plan right after import is empty. (It used to list ../known-drift/
# ca-import-noise.txt: the secrets were imported as "", which planned an update and turned the computed
# attributes Command returns as null into "(known after apply)".) Not yet confirmed on a lab: a failing
# drift-check here is a real import regression -- do not put the list back without a raw API response
# that shows what drifts.

## plan: Alias for drift-check (this demo never plans a create -- see apply)
plan: drift-check

## apply: DISABLED -- this demo is import-only (see header). Refuses to run
##   so a stray `make apply` (e.g. from the top-level harness) can never
##   attempt to create a second connection to the lab's shared CA backend.
apply:
	@echo "SKIPPED: certificate_authority_demo is import-only (prevent_destroy); use 'make import-all' instead of 'make apply'."

## import-existing / import-all: Import the real lab CA by the ID resolved from CA_NAME (re-runnable).
##   This demo never destroys, so its state persists between lifecycles and a bare `terraform import`
##   on the second run fails with "Resource already managed by Terraform". If the CA is already in
##   state, it is removed from STATE first (`terraform state rm` edits only the local state file, it
##   never calls the Command API, so the shared lab CA is untouched) and then imported again. That is
##   deliberately not "skip the import when already in state": the import round-trip is what this demo
##   tests, so every lifecycle must run it, and a stale entry (e.g. imported from a different CA)
##   must not be mistaken for a passing import. If the import fails after the `state rm`, the state is
##   simply empty and the next run imports again.
## NOTE: wrapped in an explicit if/fi, NOT spliced with `||`/`&&`: $(UNSET_BASIC) expands to a
##   multi-statement `unset ...;` prefix, so `A && B || C` would not gate what it appears to (see the
##   same note on certificate_template_demo's import-existing).
import-existing:
	@test -n "$(CA_ID)" || { echo "FAIL: CA_ID is not resolved. Use 'make lab-import-existing' (it looks the CA up by name: CA_NAME='$(CA_NAME)')."; exit 1; }
	@if $(UNSET_BASIC) $(TF) state list 2>/dev/null | grep -qx "keyfactor_certificate_authority.openbao_pki"; then \
	  echo "keyfactor_certificate_authority.openbao_pki already in state; removing it from state (local only, the lab CA is untouched) so the import below is a fresh round-trip."; \
	  $(UNSET_BASIC) $(TF) state rm keyfactor_certificate_authority.openbao_pki || exit 1; \
	fi; \
	$(UNSET_BASIC) $(TF) import keyfactor_certificate_authority.openbao_pki $(CA_ID)

import-all: import-existing

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a
##   write-only attribute or documented known drift. This demo only imports (no reconcile step) and
##   declares no write-only attribute, so the plan after import is expected to be empty; any change in it
##   fails the demo and is a real import regression.
drift-check:
	$(drift_check_strict)

## destroy: DISABLED -- lifecycle { prevent_destroy = true } on the resource
##   also blocks this at the Terraform Core level; this target exists only
##   so the canonical target name is present, and never touches the real CA.
destroy:
	@echo "SKIPPED: certificate_authority_demo never destroys the shared lab CA (prevent_destroy=true)."

## show: Show the current state (enum fields of interest)
show:
	$(UNSET_BASIC) $(TF) output

## clean: Remove generated files (never touches the real CA)
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

## lab-import-existing / lab-import-all: Import using lab credentials
lab-import-existing:
	$(LAB_ENV) $(MAKE) import-existing

lab-import-all: lab-import-existing

## lab-drift-check: Drift-check using lab credentials
lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check

## lab-plan: Alias for lab-drift-check
lab-plan: lab-drift-check

## lab-apply / lab-destroy: DISABLED -- see apply/destroy above.
lab-apply:
	@echo "SKIPPED: certificate_authority_demo is import-only (prevent_destroy); use 'make lab-import-all' instead of 'make lab-apply'."

lab-destroy:
	@echo "SKIPPED: certificate_authority_demo never destroys the shared lab CA (prevent_destroy=true)."

## lifecycle: Full lifecycle for this demo: import-all -> drift-check (no apply/destroy -- see header)
lifecycle: terraformrc lab-import-all lab-drift-check

.PHONY: build init validate plan apply import-existing import-all drift-check destroy show clean \
        lab-import-existing lab-import-all lab-plan lab-drift-check lab-apply lab-destroy lifecycle
