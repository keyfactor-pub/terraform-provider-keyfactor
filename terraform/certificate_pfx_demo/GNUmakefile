## certificate_pfx_demo/GNUmakefile
##
## Demonstrates PFX certificate enrollment via the keyfactor_certificate resource:
##   build → init → validate → plan → apply → import → drift-check → destroy
##
## Prerequisites: set these environment variables before running:
##   export KEYFACTOR_HOSTNAME=your-command-host.example.com
##   export KEYFACTOR_AUTH_CLIENT_ID=your-client-id
##   export KEYFACTOR_AUTH_CLIENT_SECRET=your-client-secret
##   export KEYFACTOR_AUTH_TOKEN_URL=https://auth.example.com/connect/token
##   export TF_VAR_certificate_authority="OpenBao PKI"
##   export TF_VAR_certificate_template="AnyCA_lab-role"
##
## Usage:
##   cd terraform/certificate_pfx_demo
##   make build              # compile + install the provider locally
##   make init               # terraform init
##   make all                # run the full workflow
##   make SUFFIX=_MYORG all  # run with a custom CN suffix
##
## Ed448 is off by default (enable_ed448 = false; the kfclab CA rejects it). Against a CA that
## issues Ed448: make lifecycle TF_VAR_enable_ed448=true
## renew_days defaults to 7 (10 in lab-update) because kfclab's CA issues ~30-day certificates;
## see variables.tf.

LAB_CA        ?= OpenBao PKI
LAB_PATTERN   ?= Lab - AnyCA (lab-role)
LAB_ENV_EXTRA_EXPORTS = TF_VAR_certificate_authority="$(LAB_CA)" TF_VAR_certificate_enrollment_pattern="$(LAB_PATTERN)"

include ../demo-common.mk

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"
KNOWN_DRIFT_FILES = ../known-drift/cert-import.txt

# ---------------------------------------------------------------------------
# Terraform lifecycle
# ---------------------------------------------------------------------------

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Enroll all demo certificates
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove all managed resources from state then re-import by certificate ID.
##   Fails (nonzero) if the state export fails, nothing is found to import, a state rm fails or any
##   import fails; every resource is still attempted. See ../import-pairs.sh.
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	python3 ../_export_ids.py keyfactor_certificate certificate_id
	@$(UNSET_BASIC) ../import-pairs.sh --type keyfactor_certificate --import-arg '-var=suffix=$(SUFFIX)' -- $(TF)

## reconcile: Apply after import to reconcile fields not returned by the API.
## Should produce no further changes.
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Revoke and delete all demo certificates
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

## demo-no-destroy: Run workflow without final destroy (leaves certificates on server)
demo-no-destroy: build init validate plan apply import-all post-import-check reconcile drift-check

# ---------------------------------------------------------------------------
# Lab convenience targets (source KEYFACTOR_ENV_FILE automatically)
# ---------------------------------------------------------------------------

## lab-plan: Plan using lab credentials
lab-plan:
	$(LAB_ENV) $(MAKE) plan

## lab-apply: Apply using lab credentials from KEYFACTOR_ENV_FILE
lab-apply:
	$(LAB_ENV) $(MAKE) apply

## lab-update: Apply with updated metadata and renew_days to verify in-place update path.
## Also verifies full→minimal: re-applies with no metadata/renewal to confirm they are cleared.
## renew_days is 10 here (default 7) on purpose: kfclab's CA issues ~30-day certificates, and a
## renew_days of 30 or more puts the certificate inside its renewal window, which makes the
## provider plan a REPLACEMENT instead of an in-place update (see variables.tf). Keep it well
## below the CA's certificate validity.
lab-update:
	@echo "==> Step 1: update metadata and renew_days (in-place update path)..."
	$(LAB_ENV) TF_VAR_metadata_email="ops@example.com" \
	           TF_VAR_renew_days=10 \
	           $(MAKE) apply
	$(LAB_ENV) TF_VAR_metadata_email="ops@example.com" \
	           TF_VAR_renew_days=10 \
	           $(MAKE) plan
	@echo "==> Step 2: full to minimal: remove metadata and renewal_config from config..."
	@echo "==>   Expect: 1 in-place change (metadata + renewal cleared), 0 to destroy"
	$(LAB_ENV) TF_VAR_metadata_email="" \
	           TF_VAR_renew_days=0 \
	           $(MAKE) apply
	$(LAB_ENV) TF_VAR_metadata_email="" \
	           TF_VAR_renew_days=0 \
	           $(MAKE) plan

## lab-import-all: Import all certificates using lab credentials
lab-import-all:
	$(LAB_ENV) $(MAKE) import-all

## lab-reconcile: Reconcile after import (re-apply to settle fields not returned by the API)
lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile

## lab-post-import-check: Post-import check (report mode; POST_IMPORT_STRICT=1 fails) using lab credentials.
## It plans with the config lab-update LAST applied (no metadata, no renewal_config): import-all
## uses the default (full) config, which differs from what is on the server after lab-update's
## minimal step, and that difference is config state, not an import gap. reconcile then applies the
## full default config, so the final drift-check has nothing left to explain.
lab-post-import-check:
	$(LAB_ENV) TF_VAR_metadata_email="" \
	           TF_VAR_renew_days=0 \
	           $(MAKE) post-import-check

## lab-drift-check: Drift-check using lab credentials
lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check

## lab-destroy: Destroy using lab credentials
lab-destroy:
	$(LAB_ENV) $(MAKE) destroy
	@$(LAB_STATE_RELEASE)

## lifecycle: Full lifecycle: apply → update (apply+plan) → import-all → post-import-check → reconcile → drift-check → destroy
lifecycle: terraformrc lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all demo-no-destroy \
        lab-plan lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle
