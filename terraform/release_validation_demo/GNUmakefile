## release_validation_demo/GNUmakefile
##
## Trimmed release-smoke test: agent lookup, 1 PFX + 1 CSR certificate, 6
## K8S certificate stores, 4 deployments -- a fast release-gate pass across
## the provider's most commonly used surfaces in a single apply.
##
## Usage:
##   cd terraform/release_validation_demo
##   (every lab target needs KEYFACTOR_ENV_FILE=~/.env_<lab>; there is no default lab)
##   make build
##   make init
##   make lifecycle

# The orchestrator agent is found at run time, not hard-coded: LAB_ENV_PRE asks the Command API of the lab
# KEYFACTOR_ENV_FILE names (terraform/lab-resolve.sh) for the agent and exports its GUID as
# TF_VAR_agent_identifier. Which agent: AGENT_NAME=<client machine> on the command line, else
# KFCLAB_AGENT_NAME from the lab env file, else the one approved agent that has a K8S capability. Either
# way the agent must exist, be approved (Status 2) and be K8S-capable; with no name and more than one
# candidate the target stops and lists them.
AGENT_NAME ?=
LAB_ENV_PRE = R=$$($(LAB_RESOLVE) agent "$(or $(AGENT_NAME),$$KFCLAB_AGENT_NAME)" --export TF_VAR_agent_identifier=AgentId) && eval "$$R" &&

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"
KNOWN_DRIFT_FILES = ../known-drift/store-import.txt ../known-drift/cert-import.txt

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the certificates, stores, and deployments
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove certificates + stores from state then re-import by real ID.
##   Fails (nonzero) if the state export fails, nothing is found to import, a state rm fails or any
##   import fails; every resource is still attempted. See ../import-pairs.sh. The pairs file has
##   `<type> <name> <id>` lines (--typed); the deployments are not importable and are not counted.
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	python3 _export_ids.py
	@$(UNSET_BASIC) ../import-pairs.sh --typed --type keyfactor_certificate --type keyfactor_certificate_store --import-arg '-var=suffix=$(SUFFIX)' -- $(TF)

## reconcile: Apply after import to reconcile fields not returned by the API (the certificate and
##   store attributes listed in ../known-drift/). The keyfactor_certificate_deployment resources are
##   not imported (the resource does not implement ImportState) and stay in state; reconcile must
##   leave them alone.
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a
##   write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Destroy all managed resources
destroy:
	$(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"

## clean: Remove generated files
clean:
	rm -f tf_state.json _import_pairs.txt terraform.tfstate terraform.tfstate.backup

## all: Full workflow: build, init, validate, plan, apply, import-all, post-import-check, reconcile, drift-check, destroy
all: build init validate plan apply import-all post-import-check reconcile drift-check destroy

## lab-plan / lab-apply / lab-import-all / lab-post-import-check / lab-reconcile / lab-drift-check / lab-destroy:
lab-plan:
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

lab-apply:
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX)

lab-post-import-check:
	$(LAB_ENV) $(MAKE) post-import-check SUFFIX=$(SUFFIX)

lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile SUFFIX=$(SUFFIX)

lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → import-all → post-import-check → reconcile → drift-check → destroy
lifecycle: terraformrc lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy

.PHONY: build init validate plan apply import-all reconcile drift-check destroy clean all \
        lab-plan lab-apply lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle
