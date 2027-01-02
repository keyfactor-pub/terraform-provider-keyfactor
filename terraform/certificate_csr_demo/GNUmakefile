## certificate_csr_demo/GNUmakefile
##
## Demonstrates CSR-based certificate enrollment via the keyfactor_certificate resource.
## Private keys are generated locally by the hashicorp/tls provider and stored in state.
##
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
##   cd terraform/certificate_csr_demo
##   make build              # compile + install the provider locally
##   make init               # terraform init (downloads hashicorp/tls from registry)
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

## apply: Generate keys, create CSRs, and enroll all demo certificates
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove all managed keyfactor_certificate resources from state (the private keys stay)
##   then re-import them by certificate ID.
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

## destroy: Delete all demo certificates (keys are destroyed locally with state)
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

## lifecycle: Full lifecycle: apply → update (apply+plan+minimal+plan) → import-all → post-import-check → reconcile → drift-check → destroy
lifecycle: terraformrc lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all demo-no-destroy \
        lab-plan lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-destroy lifecycle

# ---------------------------------------------------------------------------
# Opt-in evidence run: what makes keyfactor_certificate plan a replacement
# when a certificate is revoked or inside its renewal window?
#
# NOT part of the demo harness (it is a subdirectory, not a *_demo, and no
# harness target calls it). It enrolls five short-lived test certificates from
# locally generated CSRs (expiry_revoke_check/), revokes three of them out of
# band through POST /Certificates/Revoke, and records `terraform plan` for the
# cases below with the refreshed is_expired/is_revoked/renew_eligible flags:
#
#   c1_revoked_norc       revoked, no renewal_config
#   c2_revoked_rc         revoked, renewal_config (window 1 day, not reached)
#   c3_window_rc          not revoked, renewal_config widened past the validity
#                         (same code path as an already-expired certificate)
#   c4_norc_control       not revoked, no renewal_config (nothing to trigger)
#   c5_revoked_window_rc  revoked AND widened past the validity
#
# A truly expired certificate cannot be produced here: the kfclab templates
# issue certificates valid for months or years and the test must not modify
# shared templates or CAs.
#
# Usage:
#   make lab-expiry-revoke-check \
#     KEYFACTOR_ENV_FILE=<env file with current OAuth credentials> \
#     EXPIRY_PROVIDER_BIN_DIR=<dir that receives the dev provider build> \
#     EXPIRY_OUT=<dir for plans, logs, cert ids (holds private data; delete after)>
#
# The target always runs expiry-check-destroy at the end (it revokes every
# certificate that is still active and prints each certificate id with its
# final Command state), even when an earlier step failed. The individual
# expiry-check-* steps can also be run on their own, each after
# `$(LAB_ENV)`-style credentials are exported.
# ---------------------------------------------------------------------------
EXPIRY_DIR              := expiry_revoke_check
EXPIRY_OUT              ?= $(CURDIR)/$(EXPIRY_DIR)/out
EXPIRY_PROVIDER_BIN_DIR ?= $(CURDIR)/$(EXPIRY_DIR)/.bin
EXPIRY_REVOKE_CASES     ?= c1_revoked_norc c2_revoked_rc c5_revoked_window_rc
EXPIRY_API_HEADERS       = -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1"
EXPIRY_TF                = TF_CLI_CONFIG_FILE=$(CURDIR)/$(EXPIRY_DIR)/.terraformrc terraform -chdir=$(EXPIRY_DIR)
# expiry_revoke_check has its own Terraform state (and `expiry-check-destroy` revokes certificates by it): the
# state-to-lab guard checks it too.
LAB_STATE_EXTRA          = --dir "$(CURDIR)/$(EXPIRY_DIR)"

## expiry-check-build: Build the provider from this checkout into EXPIRY_PROVIDER_BIN_DIR with the shared `build` target (module mode: the versions go.mod pins, GOWORK=off, never vendor/)
expiry-check-build:
	@mkdir -p $(EXPIRY_PROVIDER_BIN_DIR)
	$(MAKE) --no-print-directory build PROVIDER_BIN=$(EXPIRY_PROVIDER_BIN_DIR)

## expiry-check-init: Write the dev_overrides CLI config and terraform init (fails if terraform installed the registry provider instead)
expiry-check-init:
	@mkdir -p $(EXPIRY_OUT)
	@printf 'provider_installation {\n  dev_overrides {\n    "keyfactor-pub/keyfactor" = "%s"\n  }\n  direct {}\n}\n' "$(EXPIRY_PROVIDER_BIN_DIR)" > $(EXPIRY_DIR)/.terraformrc
	$(EXPIRY_TF) init -input=false -no-color > $(EXPIRY_OUT)/init.log 2>&1 || { tail -n 30 $(EXPIRY_OUT)/init.log; exit 1; }
	@if grep -qF 'Installing keyfactor-pub/keyfactor' $(EXPIRY_OUT)/init.log; then echo "FAIL: terraform init installed keyfactor-pub/keyfactor from the registry; the dev_overrides in $(EXPIRY_DIR)/.terraformrc were not used, so this run would not test the dev build."; exit 1; fi
	@echo "==> init OK (dev provider: $(EXPIRY_PROVIDER_BIN_DIR))"

## expiry-check-apply: Enroll the five test certificates
expiry-check-apply:
	@mkdir -p $(EXPIRY_OUT); rm -f $(EXPIRY_OUT)/apply.failed
	$(EXPIRY_TF) apply -auto-approve -input=false -no-color > $(EXPIRY_OUT)/apply.log 2>&1 || touch $(EXPIRY_OUT)/apply.failed
	@$(MAKE) --no-print-directory expiry-check-record-ids
	@if [ -f $(EXPIRY_OUT)/apply.failed ]; then tail -n 40 $(EXPIRY_OUT)/apply.log; exit 1; fi
	@echo "==> enrolled: $$(jq -c . $(EXPIRY_OUT)/cert_ids.json)"

## expiry-check-record-ids: Merge the keyfactor_certificate ids in state into $(EXPIRY_OUT)/cert_ids.json
expiry-check-record-ids:
	@mkdir -p $(EXPIRY_OUT); [ -f $(EXPIRY_OUT)/cert_ids.json ] || echo '{}' > $(EXPIRY_OUT)/cert_ids.json; \
	 $(EXPIRY_TF) show -json -no-color 2>/dev/null \
	   | jq '[.values.root_module.resources[]? | select(.type=="keyfactor_certificate") | {key: .index, value: .values.id}] | from_entries' > $(EXPIRY_OUT)/cert_ids.new \
	 && jq -s '.[0] * .[1]' $(EXPIRY_OUT)/cert_ids.json $(EXPIRY_OUT)/cert_ids.new > $(EXPIRY_OUT)/cert_ids.tmp \
	 && mv $(EXPIRY_OUT)/cert_ids.tmp $(EXPIRY_OUT)/cert_ids.json && rm -f $(EXPIRY_OUT)/cert_ids.new

## expiry-check-plan-baseline: Plan before any revocation (control; every case should show no changes)
expiry-check-plan-baseline:
	@$(MAKE) --no-print-directory expiry-check-plan-pass PASS=baseline PLAN_ARGS=

## expiry-check-plan-revoked: Plan after the out-of-band revocations, same configuration
expiry-check-plan-revoked:
	@$(MAKE) --no-print-directory expiry-check-plan-pass PASS=revoked PLAN_ARGS=

## expiry-check-plan-window: Plan after the out-of-band revocations with renew_days widened past the validity
expiry-check-plan-window:
	@$(MAKE) --no-print-directory expiry-check-plan-pass PASS=window PLAN_ARGS=-var=window_renew_days=60

# Internal: one `terraform plan` pass. The binary plan and the plan JSON hold private keys (tls_private_key
# is in state); only the plain-text plan and the jq-filtered keyfactor_certificate rows are ever printed.
expiry-check-plan-pass:
	$(EXPIRY_TF) plan -input=false -no-color $(PLAN_ARGS) -out=$(EXPIRY_OUT)/$(PASS).tfplan > $(EXPIRY_OUT)/plan_$(PASS).txt 2>&1 || { tail -n 40 $(EXPIRY_OUT)/plan_$(PASS).txt; exit 1; }
	@$(EXPIRY_TF) show -json $(EXPIRY_OUT)/$(PASS).tfplan > $(EXPIRY_OUT)/plan_$(PASS).json
	@echo "==> plan pass '$(PASS)' recorded in $(EXPIRY_OUT)/plan_$(PASS).txt"

## expiry-check-revoke: Revoke the EXPIRY_REVOKE_CASES certificates out of band (POST /Certificates/Revoke) and wait until Command reports them revoked
expiry-check-revoke:
	@set -eo pipefail; $(KF_CURL_AUTH) \
	 API="https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}"; \
	 for c in $(EXPIRY_REVOKE_CASES); do \
	   id=$$(jq -r --arg c "$$c" '.[$$c] // empty' $(EXPIRY_OUT)/cert_ids.json); \
	   [ -n "$$id" ] || { echo "no certificate id recorded for $$c"; exit 1; }; \
	   code=$$(curl -s $$CURL_TLS -o $(EXPIRY_OUT)/revoke_$$c.json -w '%{http_code}' -K "$$KFCFG" -X POST $(EXPIRY_API_HEADERS) \
	     -H 'Content-Type: application/json' "$$API/Certificates/Revoke" \
	     -d "{\"CertificateIds\":[$$id],\"Reason\":5,\"Comment\":\"expiry-revoke-check $$c (out of band)\",\"EffectiveDate\":\"$$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}"); \
	   echo "==> revoke $$c (certificate id $$id): HTTP $$code"; \
	   case "$$code" in 2??) ;; *) head -c 400 $(EXPIRY_OUT)/revoke_$$c.json; echo; exit 1;; esac; \
	   ok=0; \
	   for i in $$(seq 1 24); do \
	     if curl -s $$CURL_TLS -K "$$KFCFG" $(EXPIRY_API_HEADERS) "$$API/Certificates/$$id" \
	        | jq -e '((.RevocationEffDate // "") != "") or ((.RevocationReason // 0) > 0) or ((.RevocationComment // "") != "")' > /dev/null; then ok=1; break; fi; \
	     sleep 5; \
	   done; \
	   [ "$$ok" = 1 ] || { echo "certificate $$id did not report revoked within 120s"; exit 1; }; \
	   echo "    Command reports certificate $$id revoked"; \
	 done

## expiry-check-report: Print one row per case and plan pass (plan action, forcing attribute, refreshed flags)
expiry-check-report:
	@for p in baseline revoked window; do \
	  [ -f $(EXPIRY_OUT)/plan_$$p.json ] || continue; \
	  echo; echo "== plan pass: $$p"; \
	  printf 'case\tplan action\tforces replacement\tis_expired\tis_revoked\trenew_eligible\trenew_days\tnot_after\n'; \
	  jq -r '(.prior_state.values.root_module.resources // [] | map(select(.type=="keyfactor_certificate") | {key: .index, value: .values}) | from_entries) as $$prior \
	    | .resource_changes[] | select(.type=="keyfactor_certificate") \
	    | . as $$rc | $$prior[$$rc.index] as $$v \
	    | [$$rc.index, ($$rc.change.actions | join("+")), ($$rc.change.replace_paths // [] | map(map(tostring) | join(".")) | join(",") | if . == "" then "-" else . end), \
	       ($$v.is_expired | tostring), ($$v.is_revoked | tostring), ($$v.renewal_config | if . == null then "no renewal_config" else (.renew_eligible | tostring) end), \
	       ($$rc.change.after.renewal_config.renew_days // "none" | tostring), ($$v.not_after // "?")] | @tsv' $(EXPIRY_OUT)/plan_$$p.json | sort; \
	  echo "-- plan text:"; \
	  grep -nE '^ *# keyfactor_certificate|forces replacement|^Plan:|^No changes|^Warning: Certificate' $(EXPIRY_OUT)/plan_$$p.txt | cut -c1-170 || true; \
	done

## expiry-check-destroy: Destroy (revokes every certificate still active), then print each certificate id with its final Command state
expiry-check-destroy:
	@$(MAKE) --no-print-directory expiry-check-record-ids || true
	@$(EXPIRY_TF) destroy -auto-approve -input=false -no-color > $(EXPIRY_OUT)/destroy.log 2>&1; rc=$$?; \
	 echo "==> terraform destroy exit $$rc (log: $(EXPIRY_OUT)/destroy.log)"; \
	 grep -nE '^(Warning|Error): |Destroy complete|previously revoked' $(EXPIRY_OUT)/destroy.log | cut -c1-200 || true; \
	 set -o pipefail; $(KF_CURL_AUTH) \
	 API="https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}"; \
	 echo "==> final state of every certificate enrolled by this run"; \
	 printf 'case\tid\tstate\trevoked\tCN\n'; \
	 for c in $$(jq -r 'keys[]' $(EXPIRY_OUT)/cert_ids.json); do \
	   id=$$(jq -r --arg c "$$c" '.[$$c]' $(EXPIRY_OUT)/cert_ids.json); \
	   curl -s $$CURL_TLS -K "$$KFCFG" $(EXPIRY_API_HEADERS) "$$API/Certificates/$$id" \
	     | jq -r --arg c "$$c" --arg id "$$id" '[$$c, $$id, (.CertStateString // "?"), (if ((.RevocationEffDate // "") != "") or ((.RevocationReason // 0) > 0) then "revoked" else "ACTIVE" end), (.IssuedCN // "?")] | @tsv'; \
	 done; \
	 exit $$rc

## expiry-check-run: init, enroll, plan (baseline), revoke, plan (revoked), plan (window), report (no cleanup)
expiry-check-run: expiry-check-init expiry-check-apply expiry-check-plan-baseline expiry-check-revoke expiry-check-plan-revoked expiry-check-plan-window expiry-check-report

## lab-expiry-revoke-check: Build the provider, run the full evidence pass against the lab, ALWAYS clean up afterwards
lab-expiry-revoke-check: expiry-check-build
	@rc=0; \
	 $(LAB_ENV) $(MAKE) --no-print-directory expiry-check-run || rc=$$?; \
	 $(LAB_ENV) $(MAKE) --no-print-directory expiry-check-destroy || rc=$$?; \
	 exit $$rc

.PHONY: expiry-check-build expiry-check-init expiry-check-apply expiry-check-record-ids expiry-check-plan-baseline \
        expiry-check-plan-revoked expiry-check-plan-window expiry-check-plan-pass expiry-check-revoke \
        expiry-check-report expiry-check-destroy expiry-check-run lab-expiry-revoke-check
