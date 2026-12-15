## pam_provider_demo/GNUmakefile
##
## Full-lifecycle demo for keyfactor_pam_provider against the lab's real
## Hashicorp-Vault PAM provider type:
##   build → init → validate → plan → apply → import → reconcile → drift-check → destroy
##
## Usage:
##   cd terraform/pam_provider_demo
##   make build
##   make init
##   TF_VAR_vault_token=... make lifecycle

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the PAM provider
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove the managed resource from state then re-import by its real ID
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	@PROVIDER_ID=$$($(UNSET_BASIC) $(TF) output -raw pam_provider_id 2>/dev/null) && \
	 echo "PAM Provider ID=$$PROVIDER_ID" && \
	 $(UNSET_BASIC) $(TF) state rm keyfactor_pam_provider.demo 2>&1 | grep -E "Removed|Successfully" || true && \
	 $(UNSET_BASIC) $(TF) import -var="suffix=$(SUFFIX)" keyfactor_pam_provider.demo "$$PROVIDER_ID"

## reconcile: Apply after import to reconcile write-only secret param_values
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Destroy the PAM provider
destroy:
	$(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"

## clean: Remove generated files
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

## all: Full workflow: build, init, validate, plan, apply, import-all, post-import-check, reconcile, drift-check, destroy
all: build init validate plan apply import-all post-import-check reconcile drift-check destroy

## lab-plan / lab-apply / lab-import-all / lab-reconcile / lab-drift-check / lab-destroy:
lab-plan:
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

lab-apply:
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX)

lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile SUFFIX=$(SUFFIX)

## lab-post-import-check: Post-import check (report mode; POST_IMPORT_STRICT=1 fails) using lab credentials
lab-post-import-check:
	$(LAB_ENV) $(MAKE) post-import-check SUFFIX=$(SUFFIX)

lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → import-all → post-import-check → reconcile → drift-check → destroy
##   REQUIRES TF_VAR_vault_token and TF_VAR_vault_host, from KEYFACTOR_ENV_FILE or the environment.
##   The check runs AFTER $(LAB_ENV) sources KEYFACTOR_ENV_FILE, like every step it
##   protects: a guard that looked only at the invoking shell skipped even when the
##   env file set the token. If the env file cannot be sourced the && chain stops
##   and the target fails, instead of reporting SKIPPED.
lifecycle: terraformrc
	@$(LAB_ENV) if [ -z "$$TF_VAR_vault_token" ] || [ -z "$$TF_VAR_vault_host" ]; then \
	  echo "SKIPPED: pam_provider_demo requires TF_VAR_vault_token and TF_VAR_vault_host (set in KEYFACTOR_ENV_FILE or the environment) for the lab's Vault/OpenBao instance (no defaults -- the Vault belongs to one lab; see variables.tf)."; \
	else \
	  $(MAKE) lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy; \
	fi

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all \
        lab-plan lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle
