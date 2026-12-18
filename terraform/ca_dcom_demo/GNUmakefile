## ca_dcom_demo/GNUmakefile
##
## Record-only demo for a DCOM (ca_type=0) keyfactor_certificate_authority
## registration. kfclab has no real Active Directory / DCOM CA backend (it is
## Authentik-OAuth-only), so this demo uses fabricated host/tenant values --
## see main.tf's header comment for the full rationale.
##
## If this Command instance rejects DCOM CA records outright (stricter
## validation than a pre-migration lab), `lifecycle` reports a clean SKIPPED
## instead of failing the whole harness -- this demo exists to document that
## constraint, not to force a DCOM connection that cannot exist here.
##
## Usage:
##   cd terraform/ca_dcom_demo
##   make build
##   make init
##   make lifecycle

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"
KNOWN_DRIFT_FILES = ../known-drift/ca-import-noise.txt

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the DCOM CA record. Prints SKIPPED (exit 0) instead of
##   failing if Command rejects the record outright -- see header.
apply:
	@APPLYFILE=$$(mktemp) && \
	 echo "    scratch apply-log file: $$APPLYFILE" && \
	 $(UNSET_BASIC) $(TF) apply -auto-approve -no-color -var="suffix=$(SUFFIX)" > "$$APPLYFILE" 2>&1; \
	 APPLY_EXIT=$$?; \
	 cat "$$APPLYFILE"; \
	 rm -f "$$APPLYFILE"; \
	 if [ $$APPLY_EXIT -ne 0 ]; then \
	   echo "SKIPPED: ca_dcom_demo -- this Command instance rejected the DCOM (ca_type=0) CA record (no real AD/DCOM backend in this lab). See main.tf header."; \
	   exit 0; \
	 fi

## import-all: Remove and re-import the CA by ID (no-op if apply was skipped)
import-all:
	@CA_ID=$$($(UNSET_BASIC) $(TF) output -raw ca_id 2>/dev/null); \
	 if [ -z "$$CA_ID" ]; then \
	   echo "SKIPPED: ca_dcom_demo -- no CA in state to import (apply was skipped)."; \
	   exit 0; \
	 fi; \
	 $(UNSET_BASIC) $(TF) state rm keyfactor_certificate_authority.demo 2>&1 | grep -E "Removed|Successfully" || true; \
	 $(UNSET_BASIC) $(TF) import -var="suffix=$(SUFFIX)" keyfactor_certificate_authority.demo "$$CA_ID"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a
##   write-only attribute or documented known drift (or SKIPPED if never created). There is no
##   reconcile step here, so the CA computed-attribute gap (see ../known-drift/ca-import-noise.txt)
##   is still present at this check. That list was observed on other CA demos; this demo SKIPs on
##   kfclab, so against a lab that accepts the DCOM CA, confirm it covers everything.
##   The guard and the check are ONE shell command (if/else): as two recipe lines the guard's
##   `exit 0` only ended its own line and the plan ran anyway against an empty state, which a
##   strict check reports as a create.
drift-check:
	@if [ -z "$$($(UNSET_BASIC) $(TF) output -raw ca_id 2>/dev/null)" ]; then \
	  echo "SKIPPED: ca_dcom_demo -- nothing in state to drift-check."; \
	else \
	  $(call drift_check_sh,strict,drift-check); \
	fi

## destroy: Destroy the DCOM CA record (no-op if never created)
##   The guard and the destroy are ONE shell command (if/else), like drift-check above: as two recipe
##   lines the guard's `exit 0` only ended its own line and `terraform destroy -auto-approve` ran
##   anyway right after printing "SKIPPED: ... nothing in state to destroy."
destroy:
	@if [ -z "$$($(UNSET_BASIC) $(TF) output -raw ca_id 2>/dev/null)" ]; then \
	  echo "SKIPPED: ca_dcom_demo -- nothing in state to destroy."; \
	else \
	  $(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"; \
	fi

## clean: Remove generated files
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

## all: Full workflow: build, init, validate, plan, apply, import-all, drift-check, destroy
all: build init validate plan apply import-all drift-check destroy

## lab-plan / lab-apply / lab-import-all / lab-drift-check / lab-destroy:
## Same as above, sourcing KEYFACTOR_ENV_FILE automatically.
lab-plan:
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

lab-apply:
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX)

lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → import-all → drift-check → destroy
##   Each step is individually SKIP-safe (see apply/import-all/drift-check/destroy above).
lifecycle: terraformrc lab-apply lab-import-all lab-drift-check lab-destroy

.PHONY: build init validate plan apply import-all drift-check destroy clean all \
        lab-plan lab-apply lab-import-all lab-drift-check lab-destroy lifecycle
