## rc10_labchecks/GNUmakefile
##
## Throwaway lab checks for the v2.10 rc10 review fixes. NOT part of the harness (not in DEMOS).
## Every scenario has its own Terraform state in a subdirectory:
##   keypw/         check A: key_password convergence (PFX enrollment, certificate_format = PFX; see keypw/main.tf)
##   cert404/       cert 404: certificate deleted outside Terraform, with and without collection_id
##   ep_nested/     check B: enrollment pattern nested lists (steps/step1..5.tf, see main.tf)
##   deploy_store/  check F: throwaway K8S JKS store (own state)
##   deploy_gone/   check F: certificate + deployment to that store
##
## Every lab target needs KEYFACTOR_ENV_FILE (there is no default lab). Logs go to OUT (default ./out).
##   make check-keypw        KEYFACTOR_ENV_FILE=~/.env_<lab> OUT=<dir>
##   make check-cert404      KEYFACTOR_ENV_FILE=~/.env_<lab> OUT=<dir>
##   make check-ep-nested    KEYFACTOR_ENV_FILE=~/.env_<lab> OUT=<dir>
##   make check-deploy-gone  KEYFACTOR_ENV_FILE=~/.env_<lab> OUT=<dir>
##   make check-auth-ca      KEYFACTOR_ENV_FILE=~/.env_<lab> OUT=<dir>
##   make leftovers          KEYFACTOR_ENV_FILE=~/.env_<lab>
## Single steps: make scn-init|scn-plan|scn-apply|scn-destroy SCN=<dir> STEP=<log name> ARGS='<terraform args>'

LAB_CA        ?= OpenBao PKI
LAB_PATTERN   ?= Lab - AnyCA (lab-role)
RUN_ID        ?= rc10
LAB_ENV_EXTRA_EXPORTS = TF_VAR_certificate_authority="$(LAB_CA)" TF_VAR_certificate_enrollment_pattern="$(LAB_PATTERN)" TF_VAR_run_id="$(RUN_ID)"

PROVIDER_MODE ?= dev

SCENARIOS       := keypw cert404 ep_nested deploy_store deploy_gone store404 ep_vars ep_restrict_invalid
LAB_STATE_EXTRA  = $(foreach s,$(SCENARIOS),--dir "$(CURDIR)/$(s)")

include ../demo-common.mk

LAB_TIMEOUT ?= 900
OUT  ?= $(CURDIR)/out
override OUT := $(abspath $(OUT))
SCN  ?=
STEP ?= step
ARGS ?=
STF   = $(TF) -chdir=$(CURDIR)/$(SCN)
ROOT_MAKE = $(MAKE) -s --no-print-directory -C $(PROVIDER_ROOT) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

# Test passwords (fake, throwaway; the certificates are CSR-enrolled, Command has no key they could protect).
KP_A ?= Rc10LabPwA1234
KP_B ?= Rc10LabPwB5678

# summary <log>: the lines of a terraform log that matter for a check (diagnostic summaries, plan/apply result)
define summary
grep -nE 'Warning: |Error: |No changes\.|Plan: |Apply complete|Destroy complete|nconsistent result' $(1) | cut -c1-220 || true
endef

# ---------------------------------------------------------------------------
# Generic scenario steps
# ---------------------------------------------------------------------------
scn-check:
	@if [ -z "$(SCN)" ] || [ ! -d "$(CURDIR)/$(SCN)" ]; then echo "SCN must be one of: $(SCENARIOS)"; exit 1; fi
	@mkdir -p $(OUT) && chmod 700 $(OUT)

## scn-init: terraform init in SCN; fails unless the dev_overrides build was used
scn-init: scn-check terraformrc
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) init -input=false -no-color > $(OUT)/$(SCN)-init.log 2>&1 || { tail -n 30 $(OUT)/$(SCN)-init.log; exit 1; }
	@grep -qF 'Provider development overrides are in effect' $(OUT)/$(SCN)-init.log || { echo "FAIL: dev_overrides not in effect for $(SCN)"; exit 1; }
	@! grep -qF 'Installing keyfactor-pub/keyfactor' $(OUT)/$(SCN)-init.log || { echo "FAIL: registry provider installed for $(SCN)"; exit 1; }
	@echo "==> $(SCN) init OK (dev provider $(PROVIDER_BINARY))"

## scn-plan: terraform plan in SCN (log $(OUT)/$(SCN)-$(STEP).log); exit code is the plan's
scn-plan: scn-check
	@echo "==> $(SCN) plan [$(STEP)] $(ARGS)"
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) plan -input=false -no-color $(ARGS) > $(OUT)/$(SCN)-$(STEP).log 2>&1; rc=$$?; \
	 $(call summary,$(OUT)/$(SCN)-$(STEP).log); echo "    plan exit $$rc"; exit $$rc

## scn-apply: terraform apply -auto-approve in SCN
scn-apply: scn-check
	@echo "==> $(SCN) apply [$(STEP)] $(ARGS)"
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) apply -auto-approve -input=false -no-color $(ARGS) > $(OUT)/$(SCN)-$(STEP).log 2>&1; rc=$$?; \
	 $(call summary,$(OUT)/$(SCN)-$(STEP).log); echo "    apply exit $$rc"; exit $$rc

## scn-destroy: terraform destroy -auto-approve in SCN
scn-destroy: scn-check
	@echo "==> $(SCN) destroy [$(STEP)] $(ARGS)"
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) destroy -auto-approve -input=false -no-color $(ARGS) > $(OUT)/$(SCN)-$(STEP).log 2>&1; rc=$$?; \
	 $(call summary,$(OUT)/$(SCN)-$(STEP).log); echo "    destroy exit $$rc"; exit $$rc

## scn-output: terraform output -json in SCN (no secrets: the outputs are ids)
scn-output: scn-check
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) output -json

## scn-state-list: terraform state list in SCN
scn-state-list: scn-check
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) state list

## scn-state-rm: terraform state rm ADDR in SCN (for an object already gone from Command)
ADDR ?=
scn-state-rm: scn-check
	@test -n "$(ADDR)" || { echo "ADDR=<resource address> required"; exit 1; }
	@$(LAB_ENV) $(UNSET_BASIC) $(STF) state rm $(ADDR)

## scn-drift-strict: strict drift-check (terraform/drift-check.sh) of a plan in SCN
scn-drift-strict: scn-check
	@echo "==> $(SCN) strict drift-check [$(STEP)] $(ARGS)"
	@$(LAB_ENV) { $(UNSET_BASIC) df_plan=$$(mktemp); df_json=$$(mktemp); \
	  if $(STF) plan -input=false -no-color -out="$$df_plan" $(ARGS) > $(OUT)/$(SCN)-$(STEP).log 2>&1 && $(STF) show -json "$$df_plan" > "$$df_json"; then \
	    $(DRIFT_HELPER) --mode strict --check drift-check --plan-json "$$df_json" 2>&1 | tee -a $(OUT)/$(SCN)-$(STEP).log; df_rc=$${PIPESTATUS[0]}; \
	  else echo "drift-check: terraform plan or show failed"; df_rc=3; fi; \
	  rm -f "$$df_plan" "$$df_json"; (exit $$df_rc); }

# ---------------------------------------------------------------------------
# Check A: key_password convergence
# ---------------------------------------------------------------------------
## check-keypw: create (a with key_password=A, late without), plan; change a to B, apply, plan x2; add late's key_password, apply, plan x2
check-keypw:
	@$(MAKE) --no-print-directory scn-init SCN=keypw
	-@$(MAKE) --no-print-directory scn-apply SCN=keypw STEP=1-create ARGS='-var kp_a=$(KP_A)'
	-@$(MAKE) --no-print-directory scn-plan  SCN=keypw STEP=2-plan-after-create ARGS='-var kp_a=$(KP_A) -detailed-exitcode'
	-@$(MAKE) --no-print-directory scn-apply SCN=keypw STEP=3-change-a-to-B ARGS='-var kp_a=$(KP_B)'
	-@$(MAKE) --no-print-directory scn-plan  SCN=keypw STEP=4-plan1-after-change ARGS='-var kp_a=$(KP_B) -detailed-exitcode'
	-@$(MAKE) --no-print-directory scn-plan  SCN=keypw STEP=5-plan2-after-change ARGS='-var kp_a=$(KP_B) -detailed-exitcode'
	-@$(MAKE) --no-print-directory scn-apply SCN=keypw STEP=6-add-late ARGS='-var kp_a=$(KP_B) -var kp_late=$(KP_A)'
	-@$(MAKE) --no-print-directory scn-plan  SCN=keypw STEP=7-plan1-after-add ARGS='-var kp_a=$(KP_B) -var kp_late=$(KP_A) -detailed-exitcode'
	-@$(MAKE) --no-print-directory scn-plan  SCN=keypw STEP=8-plan2-after-add ARGS='-var kp_a=$(KP_B) -var kp_late=$(KP_A) -detailed-exitcode'
	@echo "==> keystore-not-refreshed warnings per step:"; for f in $(OUT)/keypw-*.log; do printf '    %s: %s\n' "$$(basename $$f)" "$$(grep -c 'Warning: Certificate keystore not refreshed' $$f)"; done

check-keypw-destroy:
	@$(MAKE) --no-print-directory scn-destroy SCN=keypw STEP=9-destroy ARGS='-var kp_a=$(KP_B) -var kp_late=$(KP_A)'

# ---------------------------------------------------------------------------
# Cert 404
# ---------------------------------------------------------------------------
cert404-ids:
	@$(MAKE) -s --no-print-directory scn-output SCN=cert404 | jq -c '.cert_ids.value' | tee $(OUT)/cert404-ids.json

## check-cert404: apply; delete "plain" out of band, plan (warning + 1 to add), apply (recreated); delete "scoped" (collection_id), plan
check-cert404:
	@$(MAKE) --no-print-directory scn-init SCN=cert404
	@$(MAKE) --no-print-directory scn-apply SCN=cert404 STEP=1-create
	@$(MAKE) --no-print-directory cert404-ids
	@$(ROOT_MAKE) api-delete-cert CERT_ID=$$(jq -r .plain $(OUT)/cert404-ids.json) > $(OUT)/cert404-2-delete-plain.log 2>&1; cat $(OUT)/cert404-2-delete-plain.log
	-@$(MAKE) --no-print-directory scn-plan  SCN=cert404 STEP=3-plan-plain-gone
	-@$(MAKE) --no-print-directory scn-apply SCN=cert404 STEP=4-apply-recreate-plain
	-@$(MAKE) --no-print-directory scn-plan  SCN=cert404 STEP=5-plan-after-recreate ARGS=-detailed-exitcode
	@$(MAKE) --no-print-directory cert404-ids
	@$(ROOT_MAKE) api-delete-cert CERT_ID=$$(jq -r .scoped $(OUT)/cert404-ids.json) > $(OUT)/cert404-6-delete-scoped.log 2>&1; cat $(OUT)/cert404-6-delete-scoped.log
	-@$(MAKE) --no-print-directory scn-plan  SCN=cert404 STEP=7-plan-scoped-gone
	-@$(MAKE) --no-print-directory scn-destroy SCN=cert404 STEP=8-destroy

# ---------------------------------------------------------------------------
# Check B: enrollment pattern nested lists
# ---------------------------------------------------------------------------
EP_API_JQ = {Regexes, MetadataFields, PrimaryKeyAlgorithms: .Policies.PrimaryKeyAlgorithms}

## ep-step: copy ep_nested/steps/step$(STEP_N).tf to ep_nested/pattern.tf (the step the next apply/plan uses)
ep-step:
	@test -f $(CURDIR)/ep_nested/steps/step$(STEP_N).tf && cp $(CURDIR)/ep_nested/steps/step$(STEP_N).tf $(CURDIR)/ep_nested/pattern.tf && echo "==> ep_nested: step $(STEP_N)"

ep-id:
	@$(MAKE) -s --no-print-directory scn-output SCN=ep_nested | jq -r '.pattern_id.value'

## check-ep-nested: steps 1..5 (apply + no-op plan each), API readback of the CN regex after step 5, import, strict drift-check, destroy
check-ep-nested:
	@$(MAKE) --no-print-directory scn-init SCN=ep_nested
	@for s in 1 2 3 4 5; do \
	   $(MAKE) --no-print-directory ep-step STEP_N=$$s; \
	   $(MAKE) --no-print-directory scn-apply SCN=ep_nested STEP=$$s-apply; \
	   $(MAKE) --no-print-directory scn-plan  SCN=ep_nested STEP=$$s-plan  ARGS=-detailed-exitcode; \
	   EP=$$($(MAKE) -s --no-print-directory ep-id); $(ROOT_MAKE) api-get-raw API_PATH="EnrollmentPatterns/$$EP" API_JQ="$(EP_API_JQ)" 2>/dev/null > $(OUT)/ep_nested-api-step$$s.json; \
	 done; true
	@EP=$$($(MAKE) -s --no-print-directory ep-id) && echo "$$EP" > $(OUT)/ep_nested-id.txt && \
	 $(ROOT_MAKE) api-get-raw API_PATH="EnrollmentPatterns/$$EP" API_JQ='{Regexes, MetadataFields, PrimaryKeyAlgorithms: .Policies.PrimaryKeyAlgorithms}' 2>/dev/null > $(OUT)/ep_nested-api-after-step5.json; \
	 echo "==> API after step 5, CN regex entry:"; jq -c '.Regexes[] | select(.SubjectPart=="CN")' $(OUT)/ep_nested-api-after-step5.json
	@EP=$$(cat $(OUT)/ep_nested-id.txt) && \
	 $(LAB_ENV) $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_nested state rm keyfactor_enrollment_pattern.nested > $(OUT)/ep_nested-6-state-rm.log 2>&1 && \
	 $(LAB_ENV) $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_nested import -input=false -no-color keyfactor_enrollment_pattern.nested "$$EP" > $(OUT)/ep_nested-7-import.log 2>&1; \
	 echo "==> import exit $$?"; $(call summary,$(OUT)/ep_nested-7-import.log); grep -n 'Import successful' $(OUT)/ep_nested-7-import.log || true
	-@$(MAKE) --no-print-directory scn-plan SCN=ep_nested STEP=8-post-import-plan 
	-@$(MAKE) --no-print-directory scn-drift-strict SCN=ep_nested STEP=9-strict-drift 

check-ep-nested-destroy:
	@$(MAKE) --no-print-directory scn-destroy SCN=ep_nested STEP=10-destroy 

# ---------------------------------------------------------------------------
# Check F: deployment whose store was deleted outside Terraform
# ---------------------------------------------------------------------------
## check-deploy-gone: store + deployment, delete the store out of band, plan, destroy, destroy -refresh=false (DEBUG log, mode 600, grepped then deleted)
check-deploy-gone:
	@$(MAKE) --no-print-directory scn-init SCN=deploy_store
	@$(MAKE) --no-print-directory scn-init SCN=deploy_gone
	@$(MAKE) --no-print-directory scn-apply SCN=deploy_store STEP=1-create-store
	@$(MAKE) -s --no-print-directory scn-output SCN=deploy_store | jq -r .store_id.value > $(OUT)/deploy-store-id.txt; echo "    store id $$(cat $(OUT)/deploy-store-id.txt)"
	@$(MAKE) --no-print-directory scn-apply SCN=deploy_gone STEP=2-deploy ARGS="-var store_id=$$(cat $(OUT)/deploy-store-id.txt)"
	@$(ROOT_MAKE) api-delete-store-raw STORE_ID=$$(cat $(OUT)/deploy-store-id.txt) > $(OUT)/deploy_gone-3-delete-store.log 2>&1; grep -n HTTP_STATUS $(OUT)/deploy_gone-3-delete-store.log
	@$(ROOT_MAKE) api-get-raw API_PATH="CertificateStores/$$(cat $(OUT)/deploy-store-id.txt)" > /dev/null 2> $(OUT)/deploy_gone-3b-store-get.log; grep -n HTTP_STATUS $(OUT)/deploy_gone-3b-store-get.log
	-@$(MAKE) --no-print-directory scn-plan SCN=deploy_gone STEP=4-plan ARGS="-var store_id=$$(cat $(OUT)/deploy-store-id.txt)"
	@echo "    'Certificate store not found.' x$$(grep -c 'Error: Certificate store not found\.' $(OUT)/deploy_gone-4-plan.log), 'Deployment read error.' x$$(grep -c 'Deployment read error\.' $(OUT)/deploy_gone-4-plan.log)"
	-@$(MAKE) --no-print-directory scn-destroy SCN=deploy_gone STEP=5-destroy ARGS="-var store_id=$$(cat $(OUT)/deploy-store-id.txt)"
	@echo "    'Certificate store not found.' x$$(grep -c 'Error: Certificate store not found\.' $(OUT)/deploy_gone-5-destroy.log), 'Deployment read error.' x$$(grep -c 'Deployment read error\.' $(OUT)/deploy_gone-5-destroy.log)"
	@echo "==> deploy_gone destroy -refresh=false (TF_LOG=DEBUG to a mode-600 file)"
	@umask 077; DBG=$(OUT)/deploy_gone-6-debug.log; rm -f $$DBG; \
	 $(LAB_ENV) $(UNSET_BASIC) TF_LOG=DEBUG TF_LOG_PATH=$$DBG $(TF) -chdir=$(CURDIR)/deploy_gone destroy -auto-approve -refresh=false -input=false -no-color \
	   -var store_id=$$(cat $(OUT)/deploy-store-id.txt) > $(OUT)/deploy_gone-6-destroy-norefresh.log 2>&1; rc=$$?; \
	 $(call summary,$(OUT)/deploy_gone-6-destroy-norefresh.log); echo "    destroy -refresh=false exit $$rc"; \
	 echo "    debug log mode: $$(stat -f %Lp $$DBG)"; \
	 echo "    lines mentioning Certificates/Remove: $$(grep -c 'Certificates/Remove' $$DBG); of them with POST: $$(grep 'Certificates/Remove' $$DBG | grep -c 'POST')"; \
	 echo "    control: lines mentioning CertificateStores: $$(grep -c 'CertificateStores' $$DBG), Certificates/Revoke: $$(grep -c 'Certificates/Revoke' $$DBG)"; \
	 grep -o 'Certificates/Remove[^ "]*' $$DBG | sort | uniq -c > $(OUT)/deploy_gone-6-remove-endpoint-grep.txt; \
	 rm -f $$DBG; echo "    debug log deleted"
	@echo "==> state after:"; $(MAKE) -s --no-print-directory scn-state-list SCN=deploy_gone | tee $(OUT)/deploy_gone-7-state.txt

## check-deploy-gone-cleanup: destroy what is left (the certificate; the store state refreshes away)
check-deploy-gone-cleanup:
	-@$(MAKE) --no-print-directory scn-destroy SCN=deploy_gone STEP=8-cleanup ARGS="-var store_id=$$(cat $(OUT)/deploy-store-id.txt)"
	-@$(MAKE) --no-print-directory scn-destroy SCN=deploy_store STEP=9-cleanup

# ---------------------------------------------------------------------------
# Check E: auth_ca_certificate only (KEYFACTOR_AUTH_CA_CERT), no KEYFACTOR_CA_CERT, TLS verified
# ---------------------------------------------------------------------------
LAB_CA_PEM ?= $(OUT)/lab-ca.crt
## lab-ca-pem: fetch the lab root CA (kfclab lab-ca-bundle ConfigMap) from the env file's cluster into LAB_CA_PEM
lab-ca-pem:
	@mkdir -p $(OUT)
	@$(LAB_ENV) $(KUBECTL_LAB) -n keyfactor-lab get configmap lab-ca-bundle -o jsonpath='{.data.ca\.crt}' > $(LAB_CA_PEM) && \
	 echo "==> lab CA: $$(openssl x509 -in $(LAB_CA_PEM) -noout -subject 2>/dev/null)"

AUTH_CA_ENV = export KEYFACTOR_SKIP_VERIFY=false KEYFACTOR_AUTH_CA_CERT=$(LAB_CA_PEM) && unset KEYFACTOR_CA_CERT &&

## check-auth-ca: ep_nested plan (its data source reads the lab at plan time) with only KEYFACTOR_AUTH_CA_CERT; then with SSL_CERT_FILE missing
check-auth-ca: lab-ca-pem
	@test -f $(CURDIR)/ep_nested/pattern.tf || $(MAKE) --no-print-directory ep-step STEP_N=1
	@$(MAKE) --no-print-directory scn-init SCN=ep_nested
	@echo "==> E1: KEYFACTOR_AUTH_CA_CERT only, skip_verify=false"
	-@$(LAB_ENV) $(AUTH_CA_ENV) $(UNSET_BASIC) env | grep -cE '^KEYFACTOR_(CA_CERT|SKIP_VERIFY=true)' | sed 's/^/    KEYFACTOR_CA_CERT or skip_verify=true set: /'
	-@$(LAB_ENV) $(AUTH_CA_ENV) $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_nested plan -input=false -no-color -refresh=true > $(OUT)/auth_ca-1-plan.log 2>&1; echo "    plan exit $$?"; $(call summary,$(OUT)/auth_ca-1-plan.log)
	@echo "==> E2: same, SSL_CERT_FILE=/nonexistent/rc10-no-such-bundle.pem"
	-@$(LAB_ENV) $(AUTH_CA_ENV) export SSL_CERT_FILE=/nonexistent/rc10-no-such-bundle.pem && $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_nested plan -input=false -no-color > $(OUT)/auth_ca-2-plan-no-roots.log 2>&1; echo "    plan exit $$?"; $(call summary,$(OUT)/auth_ca-2-plan-no-roots.log)

# ---------------------------------------------------------------------------
# Store 404 (fix/v2.10-store-read-gone) and EP variable-driven lists (fix/v2.10-ep-validate-unknown)
# ---------------------------------------------------------------------------
## check-store404: apply a store, delete it out of band, plan (warning + 1 to add, no error), apply, no-op plan, import of the deleted id must fail, destroy
check-store404:
	@$(MAKE) --no-print-directory scn-init SCN=store404
	@$(MAKE) --no-print-directory scn-apply SCN=store404 STEP=1-create
	@$(MAKE) -s --no-print-directory scn-output SCN=store404 | jq -r .store_id.value > $(OUT)/store404-id.txt; echo "    store id $$(cat $(OUT)/store404-id.txt)"
	@$(ROOT_MAKE) api-delete-store-raw STORE_ID=$$(cat $(OUT)/store404-id.txt) > $(OUT)/store404-2-delete.log 2>&1; grep -n HTTP_STATUS $(OUT)/store404-2-delete.log
	-@$(MAKE) --no-print-directory scn-plan  SCN=store404 STEP=3-plan-gone
	-@$(MAKE) --no-print-directory scn-apply SCN=store404 STEP=4-apply-recreate
	-@$(MAKE) --no-print-directory scn-plan  SCN=store404 STEP=5-plan-after-recreate ARGS=-detailed-exitcode
	@echo "==> store404 import of the deleted id (must fail)"
	-@$(LAB_ENV) $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/store404 import -input=false -no-color -var ghost=true 'keyfactor_certificate_store.ghost[0]' $$(cat $(OUT)/store404-id.txt) > $(OUT)/store404-6-import-deleted.log 2>&1; echo "    import exit $$?"; $(call summary,$(OUT)/store404-6-import-deleted.log); grep -n 'Import successful' $(OUT)/store404-6-import-deleted.log || true
	-@$(MAKE) --no-print-directory scn-destroy SCN=store404 STEP=7-destroy

## check-ep-vars: validate + plan with variable-driven lists, apply, no-op plan, step 2, apply, no-op plan, destroy
check-ep-vars:
	@$(MAKE) --no-print-directory scn-init SCN=ep_vars
	-@$(LAB_ENV) $(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_vars validate -no-color > $(OUT)/ep_vars-0-validate.log 2>&1; echo "    validate exit $$?"; $(call summary,$(OUT)/ep_vars-0-validate.log); grep -n Success $(OUT)/ep_vars-0-validate.log || true
	-@$(MAKE) --no-print-directory scn-plan  SCN=ep_vars STEP=1-plan  ARGS=-var-file=steps/s1.tfvars
	-@$(MAKE) --no-print-directory scn-apply SCN=ep_vars STEP=2-apply-s1 ARGS=-var-file=steps/s1.tfvars
	-@$(MAKE) --no-print-directory scn-plan  SCN=ep_vars STEP=3-plan-s1 ARGS="-var-file=steps/s1.tfvars -detailed-exitcode"
	-@$(MAKE) --no-print-directory scn-apply SCN=ep_vars STEP=4-apply-s2 ARGS=-var-file=steps/s2.tfvars
	-@$(MAKE) --no-print-directory scn-plan  SCN=ep_vars STEP=5-plan-s2 ARGS="-var-file=steps/s2.tfvars -detailed-exitcode"
	-@EP=$$($(MAKE) -s --no-print-directory scn-output SCN=ep_vars | jq -r .pattern_id.value); $(ROOT_MAKE) api-get-raw API_PATH="EnrollmentPatterns/$$EP" API_JQ="$(EP_API_JQ)" 2>/dev/null > $(OUT)/ep_vars-api-s2.json
	-@$(MAKE) --no-print-directory scn-destroy SCN=ep_vars STEP=6-destroy ARGS=-var-file=steps/s2.tfvars

## check-ep-restrict-invalid: offline, restrict_cas = true with certificate_authority_ids = [] must fail validate
check-ep-restrict-invalid: terraformrc
	@mkdir -p $(OUT)
	-@$(UNSET_BASIC) $(TF) -chdir=$(CURDIR)/ep_restrict_invalid validate -no-color > $(OUT)/ep_restrict_invalid-validate.log 2>&1; echo "    validate exit $$? (nonzero expected)"; $(call summary,$(OUT)/ep_restrict_invalid-validate.log)

# ---------------------------------------------------------------------------
# Create with KeyfactorID 0 (fix/v2.10-create-id0): keypw against a CA/pattern whose enrollment returns no
# certificate ID. TRACE goes to a mode-600 file created first; only RequestDisposition, DispositionMessage and
# KeyfactorRequestId values are extracted from it, then it is deleted.
#   make check-id0 LAB_CA=certinext-caplugin LAB_PATTERN="Lab - AnyCA (DV SSL V2)" KEYFACTOR_ENV_FILE=... OUT=<dir>
# ---------------------------------------------------------------------------
check-id0:
	@$(MAKE) --no-print-directory scn-init SCN=keypw
	@umask 077; mkdir -p $(OUT); T=$(OUT)/id0-trace.log; : > $$T; chmod 600 $$T; echo "    trace file mode $$(stat -f %Lp $$T)"; \
	 $(LAB_ENV) $(UNSET_BASIC) TF_LOG=TRACE TF_LOG_PATH=$$T $(TF) -chdir=$(CURDIR)/keypw apply -auto-approve -input=false -no-color -var kp_a=$(KP_A) > $(OUT)/id0-apply.log 2>&1; rc=$$?; \
	 $(call summary,$(OUT)/id0-apply.log); echo "    apply exit $$rc"; \
	 grep -oE '\\?"(RequestDisposition|DispositionMessage|KeyfactorRequestId)\\?":(\\?"[^"\\]*\\?"|[0-9]+)' $$T | sed 's/\\//g' | sort | uniq -c > $(OUT)/id0-trace-fields.txt; \
	 rm -f $$T; echo "    trace deleted (exists: $$([ -e $$T ] && echo yes || echo no))"; cat $(OUT)/id0-trace-fields.txt
	@echo "==> keypw state after:"; $(MAKE) -s --no-print-directory scn-state-list SCN=keypw | tee $(OUT)/id0-state.txt; echo "    ($$(grep -c . $(OUT)/id0-state.txt) entries)"

# ---------------------------------------------------------------------------
# Check G: api-ca-gateway-trust with skip-verify (the env file as is) and with TLS verified against the lab CA
# (a mode-600 copy of the env file with KEYFACTOR_SKIP_VERIFY=false and KEYFACTOR_CA_CERT=LAB_CA_PEM, removed after)
# ---------------------------------------------------------------------------
GW_CA_ID ?=
## check-gateway-trust: root api-ca-gateway-trust CA_ID=GW_CA_ID, skip-verify and verified
check-gateway-trust: lab-ca-pem
	@if [ -z "$(GW_CA_ID)" ]; then echo "Usage: make check-gateway-trust GW_CA_ID=<id> KEYFACTOR_ENV_FILE=..."; exit 1; fi
	@echo "==> G1: env file as is (KEYFACTOR_SKIP_VERIFY=$$(. $(KEYFACTOR_ENV_FILE); echo $${KEYFACTOR_SKIP_VERIFY:-unset}))"
	-@$(ROOT_MAKE) api-ca-gateway-trust CA_ID=$(GW_CA_ID) > $(OUT)/gateway-trust-skipverify.log 2>&1; echo "    exit $$?"; cut -c1-200 $(OUT)/gateway-trust-skipverify.log
	@echo "==> G2: TLS verified (KEYFACTOR_SKIP_VERIFY=false, KEYFACTOR_CA_CERT=lab CA)"
	-@umask 077; V=$(OUT)/env-verified; grep -vE '^(export )?KEYFACTOR_(SKIP_VERIFY|CA_CERT)=' $(KEYFACTOR_ENV_FILE) > $$V; printf 'KEYFACTOR_SKIP_VERIFY=false\nKEYFACTOR_CA_CERT=%s\n' "$(LAB_CA_PEM)" >> $$V; \
	 $(MAKE) -s --no-print-directory -C $(PROVIDER_ROOT) api-ca-gateway-trust CA_ID=$(GW_CA_ID) KEYFACTOR_ENV_FILE=$$V > $(OUT)/gateway-trust-verified.log 2>&1; echo "    exit $$?"; rm -f $$V; cut -c1-200 $(OUT)/gateway-trust-verified.log

# ---------------------------------------------------------------------------
# Leftovers: tf-named stores, rc10 patterns/roles/collections/certificates
# ---------------------------------------------------------------------------
leftovers:
	@echo "stores (ClientMachine contains tf):"; $(ROOT_MAKE) api-get-raw API_PATH='CertificateStores?certificateStoreQuery.queryString=ClientMachine%20-contains%20%22tf%22&certificateStoreQuery.returnLimit=200' API_JQ='[.[] | {Id, ClientMachine, Storepath}]' 2>/dev/null | jq -c '.[]' ; true
	@echo "patterns (tf-/Demo Pattern):"; $(ROOT_MAKE) api-get-raw API_PATH='EnrollmentPatterns?ReturnLimit=1000' API_JQ='[.[] | select(.Name|test("^tf-|^Demo Pattern|EnrollmentPatternDemo";"i")) | {Id, Name}]' 2>/dev/null | jq -c '.[]'; true
	@echo "roles (tf-/EnrollmentPatternDemo):"; $(ROOT_MAKE) api-get-raw API_PATH='Security/Roles?ReturnLimit=1000' API_JQ='[.[] | select(.Name|test("^tf-|EnrollmentPatternDemo";"i")) | {Id, Name}]' 2>/dev/null | jq -c '.[]'; true
	@echo "collections ($(RUN_ID)/Demo Collection):"; $(ROOT_MAKE) api-get-raw API_PATH='CertificateCollections' API_JQ='[.[] | select(.Name|test("$(RUN_ID)|^Demo Collection";"i")) | {Id, Name}]' 2>/dev/null | jq -c '.[]'; true

.PHONY: check-id0 check-store404 check-ep-vars check-ep-restrict-invalid scn-state-rm check-gateway-trust ep-step scn-check scn-init scn-plan scn-apply scn-destroy scn-output scn-state-list scn-drift-strict check-keypw check-keypw-destroy cert404-ids check-cert404 ep-id check-ep-nested check-ep-nested-destroy check-deploy-gone check-deploy-gone-cleanup lab-ca-pem check-auth-ca leftovers
