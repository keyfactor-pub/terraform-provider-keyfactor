## certificate_collection_demo/GNUmakefile
##
## Demonstrates end-to-end lifecycle of the keyfactor_certificate_collection
## resource (plus its data source gap-fill):
##   build → init → validate → plan → apply → import → reconcile → drift-check → destroy
##
## Usage:
##   cd terraform/certificate_collection_demo
##   make build              # compile + install the provider locally
##   make init               # terraform init
##   make all                # run the full workflow
##   make SUFFIX=_MYORG all  # run with a custom name suffix

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"
KNOWN_DRIFT_FILES = known-drift.txt

# ---------------------------------------------------------------------------
# Terraform lifecycle
# ---------------------------------------------------------------------------

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the certificate collection resource
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove the managed collection from state then re-import by numeric ID
##   Fails (nonzero) if the state export fails, nothing is found to import, a state rm fails or any
##   import fails; every resource is still attempted. See ../import-pairs.sh.
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	python3 ../_export_ids.py keyfactor_certificate_collection
	@$(UNSET_BASIC) ../import-pairs.sh --type keyfactor_certificate_collection --import-arg '-var=suffix=$(SUFFIX)' -- $(TF)

## reconcile: Apply after import to reconcile fields not returned by the API
## (e.g. `query`, which GetById never returns -- see resource_keyfactor_certificate_collection.go).
## Should produce no further changes beyond re-declaring write-only fields.
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Destroy the managed certificate collection resource
destroy:
	$(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"

## clean: Remove generated files
clean:
	rm -f tf_state.json _import_pairs.txt terraform.tfstate terraform.tfstate.backup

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

## lab-update: Apply with an updated description AND changed query to verify
## the in-place update path -- full-review Phase 1 required tests, item 3:
## this demo previously never touched query on update, which is why the
## content mirror follow-the-driver bug (F3) shipped undetected despite a
## green harness. Plan after each apply should show "No changes".
lab-update:
	@echo "==> Step 1: update description + query (in-place update)..."
	$(LAB_ENV) TF_VAR_description_override="Updated by harness" \
	  TF_VAR_query_override="IssuedDN -contains \"demo-updated\"" \
	  $(MAKE) apply SUFFIX=$(SUFFIX)
	$(LAB_ENV) TF_VAR_description_override="Updated by harness" \
	  TF_VAR_query_override="IssuedDN -contains \"demo-updated\"" \
	  $(MAKE) plan SUFFIX=$(SUFFIX)
	@echo "==> Step 2: revert to defaults..."
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

## lab-import-all: Import the certificate collection using lab credentials
lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX)

## lab-reconcile: Reconcile after import (re-apply to settle write-only field drift)
lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile SUFFIX=$(SUFFIX)

## lab-post-import-check: Post-import check (report mode; POST_IMPORT_STRICT=1 fails) using lab credentials
lab-post-import-check:
	$(LAB_ENV) $(MAKE) post-import-check SUFFIX=$(SUFFIX)

## lab-drift-check: Drift-check using lab credentials
lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

## lab-destroy: Destroy the managed certificate collection using lab credentials
lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → update → import-all → post-import-check → reconcile → drift-check → destroy
lifecycle: terraformrc lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy

## lab-query-oob-check: Out-of-band query edit is drift (opt-in, not part of lifecycle). Leaves the collection in place;
## run lab-destroy afterwards. Logs in QUERY_OOB_OUT.
##   1. apply, strict drift-check (0 drift: the GET Content matches the stored PUT/POST Content)
##   2. change the query through a raw PUT (root make target api-collection-set-query)
##   3. plan: only `query` (and the computed content it drives) may change
##   4. apply with a new description: no "inconsistent result", the configured query is restored (API Content)
##   5. strict drift-check with that description: 0 drift
QUERY_OOB_OUT   ?= $(CURDIR)/query-oob-out
QUERY_OOB_QUERY ?= IssuedDN -contains "rc10-oob-edit"
QUERY_OOB_DESC  ?= Updated by lab-query-oob-check
lab-query-oob-check: terraformrc
	@mkdir -p $(QUERY_OOB_OUT) && chmod 700 $(QUERY_OOB_OUT)
	@echo "==> 1. apply + strict drift-check"
	@$(LAB_ENV) $(MAKE) --no-print-directory apply SUFFIX=$(SUFFIX) > $(QUERY_OOB_OUT)/1-apply.log 2>&1; echo "    apply exit $$?"
	-@$(LAB_ENV) $(drift_check_sh_strict_quiet) > $(QUERY_OOB_OUT)/1b-strict.log 2>&1; echo "    strict drift-check exit $$?"; grep -E '^(DRIFT|KNOWN|drift-check)' $(QUERY_OOB_OUT)/1b-strict.log | head -20
	@$(LAB_ENV) $(UNSET_BASIC) $(TF) output -raw collection_id > $(QUERY_OOB_OUT)/collection-id.txt; echo "    collection id $$(cat $(QUERY_OOB_OUT)/collection-id.txt)"
	@echo "==> 2. out-of-band query edit (raw PUT)"
	@$(MAKE) -s --no-print-directory -C $(PROVIDER_ROOT) api-collection-set-query COLLECTION_ID=$$(cat $(QUERY_OOB_OUT)/collection-id.txt) COLLECTION_QUERY='$(QUERY_OOB_QUERY)' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) > $(QUERY_OOB_OUT)/2-oob-put.log 2>&1; echo "    PUT exit $$?"; cat $(QUERY_OOB_OUT)/2-oob-put.log
	@echo "==> 3. plan (only query drift expected)"
	-@$(LAB_ENV) { $(UNSET_BASIC) p=$$(mktemp); $(TF) plan -input=false -no-color -out="$$p" -var="suffix=$(SUFFIX)" > $(QUERY_OOB_OUT)/3-plan.log 2>&1; \
	   $(TF) show -json "$$p" | jq -c '.resource_changes[] | select(.change.actions != ["no-op"] and .change.actions != ["read"]) | {address, actions: .change.actions, changed_attrs: [ (.change.before // {}) as $$b | (.change.after // {}) as $$a | (.change.after_unknown // {}) as $$u | ($$a|keys[]) | select(($$b[.] != $$a[.]) or ($$u[.] == true)) ]}' > $(QUERY_OOB_OUT)/3-plan-changes.json; rm -f "$$p"; }; \
	 grep -nE 'Plan: |No changes|Warning: |Error: ' $(QUERY_OOB_OUT)/3-plan.log; cat $(QUERY_OOB_OUT)/3-plan-changes.json; grep -nE '^\s+[~+-] ' $(QUERY_OOB_OUT)/3-plan.log | cut -c1-200
	@echo "==> 4. apply with description '$(QUERY_OOB_DESC)'"
	-@$(LAB_ENV) TF_VAR_description_override='$(QUERY_OOB_DESC)' $(MAKE) --no-print-directory apply SUFFIX=$(SUFFIX) > $(QUERY_OOB_OUT)/4-apply.log 2>&1; echo "    apply exit $$?"; grep -nE 'Apply complete|Warning: |Error: |nconsistent' $(QUERY_OOB_OUT)/4-apply.log
	@$(MAKE) -s --no-print-directory -C $(PROVIDER_ROOT) api-get-raw API_PATH="CertificateCollections/$$(cat $(QUERY_OOB_OUT)/collection-id.txt)" API_JQ='{Id, Name, Description, Content}' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) 2>/dev/null | tee $(QUERY_OOB_OUT)/4b-api-after-apply.json | jq -c .
	@echo "==> 5. strict drift-check with the new description"
	-@$(LAB_ENV) export TF_VAR_description_override='$(QUERY_OOB_DESC)' && $(drift_check_sh_strict_quiet) > $(QUERY_OOB_OUT)/5-strict.log 2>&1; echo "    strict drift-check exit $$?"; grep -E '^(DRIFT|KNOWN|drift-check)' $(QUERY_OOB_OUT)/5-strict.log | head -20

# The strict drift check as one shell group (no leading @), for use after $(LAB_ENV) in a recipe line.
drift_check_sh_strict_quiet = $(call drift_check_sh,strict,drift-check)

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all demo-no-destroy \
        lab-plan lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle \
        lab-query-oob-check
