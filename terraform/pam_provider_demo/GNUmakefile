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

# Evidence directory of lab-oob-clear-params-check (mode 700; override on the command line).
OOB_DIR ?= /tmp/pam_provider_demo.oob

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

PAM_URL = https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders

## lab-oob-clear-params-check: Does Command accept param_values = [] (an explicit empty list) on an update, and does the
##   request reach it? Steps: apply with the three parameter values; read the provider back through the API (parameter
##   value count); apply with clear_param_values=true and record whether Command accepted it or answered with an error
##   (the answer is the result, not a failure of this target); read it back again; plan (must be empty after an
##   accepted clear); ALWAYS destroy at the end. Prints "RESULT:" lines; exits non-zero only if a setup or cleanup step failed.
lab-oob-clear-params-check:
	@set -e; umask 077; mkdir -p "$(OOB_DIR)"; chmod 700 "$(OOB_DIR)"; RC=0; \
	 count_params() { $(LAB_ENV) $(KF_CURL_AUTH) \
	   curl -s $$CURL_TLS "$(PAM_URL)/$$1" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -K "$$KFCFG" \
	     | jq -c '{Id, Name, ParamValueCount: ((.ProviderTypeParamValues // []) | length)}'; }; \
	 echo "==> [1/6] apply with the three parameter values"; \
	 $(LAB_ENV) $(UNSET_BASIC) $(TF) apply -auto-approve -no-color -input=false -var="suffix=$(SUFFIX)" > "$(OOB_DIR)/apply_params.log" 2>&1 || { echo "FAIL: setup apply failed ($(OOB_DIR)/apply_params.log)"; RC=1; }; \
	 if [ $$RC -eq 0 ]; then \
	   PID=$$($(LAB_ENV) $(UNSET_BASIC) $(TF) output -raw pam_provider_id); \
	   echo "==> [2/6] API read-back before the clear"; echo "    $$(count_params $$PID)"; \
	   echo "==> [3/6] apply with param_values = []"; \
	   if $(LAB_ENV) $(UNSET_BASIC) $(TF) apply -auto-approve -no-color -input=false -var="suffix=$(SUFFIX)" -var="clear_param_values=true" > "$(OOB_DIR)/apply_clear.log" 2>&1; then \
	     echo "RESULT: Command ACCEPTED param_values = [] (apply succeeded)"; \
	   else \
	     echo "RESULT: Command REJECTED param_values = [] (apply failed); the error text:"; sed -n '/^Could not update/,$$p' "$(OOB_DIR)/apply_clear.log" | head -4 | sed 's/^/    /'; \
	   fi; \
	   echo "==> [4/6] API read-back after the clear"; echo "    $$(count_params $$PID)"; \
	   echo "==> [5/6] plan with param_values = []"; \
	   PRC=0; \
	   $(LAB_ENV) $(UNSET_BASIC) $(TF) plan -no-color -input=false -detailed-exitcode -var="suffix=$(SUFFIX)" -var="clear_param_values=true" > "$(OOB_DIR)/plan_clear.log" 2>&1 || PRC=$$?; \
	   echo "    plan exit $$PRC (0 = no changes, 2 = changes); $(OOB_DIR)/plan_clear.log"; \
	 fi; \
	 echo "==> [6/6] destroy"; \
	 $(LAB_ENV) $(UNSET_BASIC) $(TF) destroy -auto-approve -no-color -input=false -var="suffix=$(SUFFIX)" > "$(OOB_DIR)/destroy.log" 2>&1 || { echo "FAIL: destroy failed ($(OOB_DIR)/destroy.log)"; RC=1; }; \
	 exit $$RC

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all \
        lab-plan lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle lab-oob-clear-params-check
