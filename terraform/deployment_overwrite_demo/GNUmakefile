## deployment_overwrite_demo/GNUmakefile
##
## Opt-in lab checks against kfclab; this demo is NOT part of the harness.
##
## lab-overwrite-check: a keyfactor_certificate_deployment to a K8S JKS store moves
## from certificate A to certificate B.
##   1. apply with certificate A (overwrite = false): store, two PFX certificates
##      enrolled with a provider-generated password (checked here), deployment of A
##   2. plan with certificate B and overwrite = true: the deployment must be an
##      in-place "update", not a replacement
##   3. apply it and read the store inventory through the Command API: the alias
##      holds certificate B, no longer A
##   4. plan back to certificate A with overwrite = false: the deployment must be a
##      replacement ("delete" + "create"); nothing is applied
##   5. plan again with certificate B and overwrite = true: no changes
##
## lab-ed25519-check: enroll one Ed25519 PFX certificate and check that the provider
## stores a PKCS#8 private key that openssl parses back as Ed25519.
##
## lab-destroy removes everything either check created. Resource names carry
## RUN_ID, so the checks never touch another demo's store or certificates.
##
## Usage (dev provider built into a private directory, not ~/go/bin):
##   GOBIN=/tmp/tfprov go install ../..
##   make lab-overwrite-check PROVIDER_MODE=dev PROVIDER_BIN=/tmp/tfprov KEYFACTOR_ENV_FILE=~/.env_kfclab
##   make lab-destroy         PROVIDER_MODE=dev PROVIDER_BIN=/tmp/tfprov KEYFACTOR_ENV_FILE=~/.env_kfclab

LAB_CA        ?= OpenBao PKI
LAB_PATTERN   ?= Lab - AnyCA (lab-role)
RUN_ID        ?= prc
LAB_ENV_EXTRA_EXPORTS = TF_VAR_certificate_authority="$(LAB_CA)" TF_VAR_certificate_enrollment_pattern="$(LAB_PATTERN)" TF_VAR_run_id="$(RUN_ID)"

# The checks only make sense against a provider build that has the changes under test.
PROVIDER_MODE ?= dev

include ../demo-common.mk

# Orchestrator inventory can take minutes; keep the provider's own request timeout generous.
LAB_TIMEOUT   ?= 900

IPK_API_CALL = curl -s $$CURL_TLS -K "$$KFCFG" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -H "Content-Type: application/json"
IPK_API_BASE = https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}

## terraformrc: Write the dev_overrides CLI config that points at PROVIDER_BIN (gitignored)
terraformrc:
	@printf 'provider_installation {\n  dev_overrides {\n    "keyfactor-pub/keyfactor" = "%s"\n  }\n  direct {}\n}\n' "$(PROVIDER_BIN)" > .terraformrc

# tf_plan_action <address>: the change actions planned for a resource in .plan.json
# (run after `terraform show -json .plan.bin > .plan.json`)
define plan_actions
jq -c --arg a "$(1)" '[.resource_changes[]? | select(.address==$$a) | .change.actions] | first // ["none"]' .plan.json
endef

## lab-overwrite-check: Run the in-place overwrite check described above
lab-overwrite-check: terraformrc
	$(LAB_ENV) $(UNSET_BASIC) $(TF) init -input=false -no-color > /dev/null
	@echo "==> 1. apply: deploy certificate A (overwrite = false)"
	$(LAB_ENV) $(UNSET_BASIC) $(TF) apply -input=false -no-color -auto-approve -var use_cert_b=false -var overwrite=false
	@echo "==> 1b. the provider-generated PFX password follows the default rules (12 characters, at least 4 digits, 4 upper case)"
	@$(LAB_ENV) PW=$$($(UNSET_BASIC) $(TF) output -raw enrollment_password_a) && \
	 [ "$${#PW}" -ge 12 ] && [ $$(printf '%s' "$$PW" | tr -cd '0-9' | wc -c) -ge 4 ] && [ $$(printf '%s' "$$PW" | tr -cd 'A-Z' | wc -c) -ge 4 ] \
	 && echo "    generated password: length $${#PW}, composition OK" || { echo "FAIL: generated enrollment_password does not follow the composition rules"; exit 1; }
	@echo "==> 2. plan: certificate B with overwrite = true must be an in-place update"
	$(LAB_ENV) $(UNSET_BASIC) $(TF) plan -input=false -no-color -out=.plan.bin -var use_cert_b=true -var overwrite=true
	@$(LAB_ENV) $(UNSET_BASIC) $(TF) show -json .plan.bin > .plan.json && \
	 ACTIONS=$$($(call plan_actions,keyfactor_certificate_deployment.jks)) && echo "    deployment actions: $$ACTIONS" && \
	 [ "$$ACTIONS" = '["update"]' ] || { echo "FAIL: expected an in-place update, got $$ACTIONS"; exit 1; }
	@echo "==> 3. apply it, then read the store inventory through the Command API"
	$(LAB_ENV) $(UNSET_BASIC) $(TF) apply -input=false -no-color .plan.bin
	@$(LAB_ENV) A=$$($(UNSET_BASIC) $(TF) output -raw certificate_a_id) && B=$$($(UNSET_BASIC) $(TF) output -raw certificate_b_id) && \
	 STORE=$$($(UNSET_BASIC) $(TF) output -raw store_id) && ALIAS=$$($(UNSET_BASIC) $(TF) output -raw deployed_alias) && \
	 $(KF_CURL_AUTH) \
	 INV=$$($(IPK_API_CALL) "$(IPK_API_BASE)/CertificateStores/$$STORE/Inventory") && \
	 echo "    inventory entries under alias '$$ALIAS' hold certificate ids: $$(echo "$$INV" | jq -c --arg a "$$ALIAS" '[.[]|select(.Name==$$a)|.Certificates[]?.Id]')" && \
	 HAS_B=$$(echo "$$INV" | jq --arg a "$$ALIAS" --argjson b "$$B" '[.[]|select(.Name==$$a)|.Certificates[]?|select(.Id==$$b)]|length') && \
	 HAS_A=$$(echo "$$INV" | jq --arg a "$$ALIAS" --argjson a2 "$$A" '[.[]|select(.Name==$$a)|.Certificates[]?|select(.Id==$$a2)]|length') && \
	 { [ "$$HAS_B" -ge 1 ] && [ "$$HAS_A" -eq 0 ]; } || { echo "FAIL: the alias must hold certificate B ($$B) and no longer certificate A ($$A)"; exit 1; }
	@echo "==> 4. plan: back to certificate A with overwrite = false must replace the deployment (nothing is applied)"
	$(LAB_ENV) $(UNSET_BASIC) $(TF) plan -input=false -no-color -out=.plan.bin -var use_cert_b=false -var overwrite=false
	@$(LAB_ENV) $(UNSET_BASIC) $(TF) show -json .plan.bin > .plan.json && \
	 ACTIONS=$$($(call plan_actions,keyfactor_certificate_deployment.jks)) && echo "    deployment actions: $$ACTIONS" && \
	 [ "$$ACTIONS" = '["delete","create"]' ] || { echo "FAIL: expected a replacement, got $$ACTIONS"; exit 1; }
	@echo "==> 5. plan: certificate B with overwrite = true again must show no changes"
	$(LAB_ENV) $(UNSET_BASIC) $(TF) plan -input=false -no-color -detailed-exitcode -var use_cert_b=true -var overwrite=true
	@echo "lab-overwrite-check: OK"

## lab-ed25519-check: Enroll one Ed25519 PFX certificate and check the stored private key
lab-ed25519-check: terraformrc
	$(LAB_ENV) $(UNSET_BASIC) $(TF) init -input=false -no-color > /dev/null
	$(LAB_ENV) $(UNSET_BASIC) $(TF) apply -input=false -no-color -auto-approve -var try_ed25519=true -target=keyfactor_certificate.ed25519
	@$(LAB_ENV) KEY=$$($(UNSET_BASIC) $(TF) output -raw ed25519_private_key) && \
	 printf '%s\n' "$$KEY" | head -1 | grep -q -- '-----BEGIN PRIVATE KEY-----' && \
	 printf '%s\n' "$$KEY" | openssl pkey -noout -text 2>/dev/null | head -1 | grep -qi 'ED25519' && \
	 echo "lab-ed25519-check: OK (PKCS#8 PRIVATE KEY block that openssl parses as Ed25519)" || { echo "FAIL: the Ed25519 private_key is not a PKCS#8 key that openssl can parse"; exit 1; }

## lab-destroy: Destroy everything either check created
lab-destroy: terraformrc
	$(LAB_ENV) $(UNSET_BASIC) $(TF) destroy -input=false -no-color -auto-approve -var use_cert_b=true -var overwrite=true -var try_ed25519=true

## clean: Remove generated files
clean:
	rm -f .terraformrc .plan.bin .plan.json terraform.tfstate terraform.tfstate.backup
	rm -rf .terraform .terraform.lock.hcl

.PHONY: terraformrc lab-overwrite-check lab-ed25519-check lab-destroy clean
