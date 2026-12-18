## security_role_demo/GNUmakefile
##
## Demonstrates end-to-end lifecycle of the legacy keyfactor_role
## resource, and proves PR #178 (detect out-of-band drift on Read):
##   build → init → validate → plan → apply → import → reconcile → drift-check → destroy
##
## The `lab-oob-drift` target is the actual regression proof for PR #178: it
## mutates the role's permissions directly via the Command REST API (bypassing
## Terraform), then asserts `terraform plan` reports drift instead of a false
## "No changes."
##
## Usage:
##   cd terraform/security_role_demo
##   make build              # compile + install the provider locally
##   make init               # terraform init
##   make all                # run the full workflow
##   make SUFFIX=_MYORG all  # run with a custom name suffix

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"

# ---------------------------------------------------------------------------
# Terraform lifecycle
# ---------------------------------------------------------------------------

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the security role resource
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove the managed resource from state then re-import by its real name
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	@echo "==> Extracting IDs from state..."
	@ROLE_NAME=$$($(UNSET_BASIC) $(TF) output -raw role_name 2>/dev/null) && \
	 ROLE_ID=$$($(UNSET_BASIC) $(TF) output -raw role_id 2>/dev/null) && \
	 echo "Role Name=$$ROLE_NAME  Role ID=$$ROLE_ID" && \
	 echo "==> Removing from state..." && \
	 $(UNSET_BASIC) $(TF) state rm keyfactor_role.demo 2>&1 | grep -E "Removed|Successfully" || true && \
	 echo "==> Re-importing by real name..." && \
	 $(UNSET_BASIC) $(TF) import -var="suffix=$(SUFFIX)" keyfactor_role.demo "$$ROLE_NAME"

## reconcile: Apply after import to reconcile fields not returned by the API
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Destroy the managed security role resource
destroy:
	$(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"

## clean: Remove generated files
clean:
	rm -f tf_state.json terraform.tfstate terraform.tfstate.backup terraform.tfstate.*.backup

# ---------------------------------------------------------------------------
# Combined workflows
# ---------------------------------------------------------------------------

## all: Full workflow: build, init, validate, plan, apply, import-all, post-import-check, reconcile, drift-check, destroy
all: build init validate plan apply import-all post-import-check reconcile drift-check destroy

## demo-no-destroy: Run workflow without final destroy (leaves resources on server)
demo-no-destroy: build init validate plan apply import-all post-import-check reconcile drift-check

# ---------------------------------------------------------------------------
# Lab convenience targets (source KEYFACTOR_ENV_FILE automatically)
# ---------------------------------------------------------------------------

## lab-plan: Plan using lab credentials
lab-plan:
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

## lab-apply: Apply using lab credentials
lab-apply:
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

## lab-import-all: Import all resources using lab credentials
lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX)

## lab-reconcile: Reconcile after import
lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile SUFFIX=$(SUFFIX)

## lab-post-import-check: Post-import check (report mode; POST_IMPORT_STRICT=1 fails) using lab credentials
lab-post-import-check:
	$(LAB_ENV) $(MAKE) post-import-check SUFFIX=$(SUFFIX)

## lab-drift-check: Drift-check using lab credentials
lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

## lab-destroy: Destroy all managed resources using lab credentials
lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → import-all → post-import-check → reconcile → drift-check → destroy
lifecycle: terraformrc lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy

# ---------------------------------------------------------------------------
# PR #178 regression proof: out-of-band drift detection
#
#   1. apply the Terraform-managed role
#   2. mutate its permissions directly via the Command REST API
#      (bypassing Terraform entirely)
#   3. plan (must show drift (this is the PR178 fix); "No changes" here
#      is a FAIL (that would mean the false-negative regressed)
#   4. apply again to reconcile the role back to the Terraform-managed value
#   5. plan again (must show "No changes"
#
# Uses the strict drift check (plan -out + ../drift-check.sh, see demo-common.mk) for the
# assertion rather than grepping text: exit 0 = no drift, exit 1 = drift present (and the log
# carries a "DRIFT: <n>" line with n > 0), anything else = the check itself failed.
# ---------------------------------------------------------------------------

## lab-oob-drift: Regression proof for PR178 (detect out-of-band drift on Read)
lab-oob-drift:
	@echo "==> [1/5] apply Terraform-managed role..."
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)
	@echo "==> [2/5] mutate permissions out-of-band via direct Command API call..."
	@$(LAB_ENV) \
	 ROLE_ID=$$($(TF) output -raw role_id) && \
	 ROLE_NAME=$$($(TF) output -raw role_name) && \
	 echo "    target role: $$ROLE_NAME (id $$ROLE_ID)" && \
	 $(KF_CURL_AUTH) \
	 RESPFILE=$$(mktemp) && \
	 echo "    scratch response file: $$RESPFILE" && \
	 HTTP_STATUS=$$(curl -s $$CURL_TLS -o "$$RESPFILE" -w "%{http_code}" -X PUT \
	   "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Security/Roles" \
	   -H "x-keyfactor-requested-with: APIClient" \
	   -H "x-keyfactor-api-version: 1" \
	   -H "Content-Type: application/json" \
	   -K "$$KFCFG" \
	   -d "{\"Id\":$$ROLE_ID,\"Name\":\"$$ROLE_NAME\",\"Description\":\"Mutated out-of-band by lab-oob-drift ($(SUFFIX))\",\"Permissions\":[\"Certificates:Read\",\"Certificates:EditMetadata\"]}") && \
	 rm -f "$$KFCFG" && \
	 echo "    PUT /Security/Roles HTTP status: $$HTTP_STATUS" && \
	 cat "$$RESPFILE" && echo && \
	 rm -f "$$RESPFILE" && \
	 if [ "$$HTTP_STATUS" -lt 200 ] || [ "$$HTTP_STATUS" -ge 300 ]; then \
	   echo "FAIL: out-of-band API mutation did not succeed (HTTP $$HTTP_STATUS)"; \
	   exit 1; \
	 fi
	@echo "==> [3/5] plan (expect drift to be detected (PR178 regression proof)..."
	@PLANFILE=$$(mktemp) && \
	 echo "    scratch plan file: $$PLANFILE" && \
	 $(LAB_ENV) $(call drift_check_sh,strict,oob-drift) > "$$PLANFILE" 2>&1; \
	 PLAN_EXIT=$$?; \
	 cat "$$PLANFILE"; \
	 DRIFT_SEEN=0; if grep -q '^DRIFT: [1-9]' "$$PLANFILE"; then DRIFT_SEEN=1; fi; \
	 rm -f "$$PLANFILE"; \
	 if [ $$PLAN_EXIT -eq 1 ] && [ $$DRIFT_SEEN -eq 1 ]; then \
	   echo "PASS: terraform plan detected the out-of-band drift (PR178 fix confirmed)."; \
	 elif [ $$PLAN_EXIT -eq 0 ]; then \
	   echo "FAIL: terraform plan reported \"No changes\" despite out-of-band mutation -- drift detection regressed."; \
	   exit 1; \
	 else \
	   echo "FAIL: terraform plan errored (exit $$PLAN_EXIT)."; \
	   exit 1; \
	 fi
	@echo "==> [4/5] reconcile -- apply to restore the Terraform-managed value..."
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)
	@echo "==> [5/5] final drift-check -- expect \"No changes\"..."
	@PLANFILE=$$(mktemp) && \
	 echo "    scratch plan file: $$PLANFILE" && \
	 $(LAB_ENV) $(call drift_check_sh,strict,oob-drift-final) > "$$PLANFILE" 2>&1; \
	 PLAN_EXIT=$$?; \
	 cat "$$PLANFILE"; \
	 rm -f "$$PLANFILE"; \
	 if [ $$PLAN_EXIT -eq 0 ]; then \
	   echo "PASS: final drift-check shows No changes -- reconciliation successful."; \
	 else \
	   echo "FAIL: final drift-check still shows drift (exit $$PLAN_EXIT)."; \
	   exit 1; \
	 fi

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all demo-no-destroy \
        lab-plan lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle lab-oob-drift
