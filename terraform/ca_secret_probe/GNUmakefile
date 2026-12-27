## ca_secret_probe/GNUmakefile
##
## NOT a harness demo (it is not in terraform/GNUmakefile's DEMOS). A measurement: does a PUT that carries
## none of keyfactor_certificate_authority's write-only secrets (explicit_password, auth_certificate,
## auth_certificate_password, client_secret) clear the credential Command stores? See main.tf's header.
## Runs on a throwaway CA record it creates and destroys; never touches a lab CA.
##
## Usage (KEYFACTOR_ENV_FILE has no default):
##   make build PROVIDER_MODE=dev
##   make init PROVIDER_MODE=dev                 # also generates the throwaway authcert.pfx
##   make probe VARIANT=oauth    PROVIDER_MODE=dev KEYFACTOR_ENV_FILE=~/.env_<lab>
##   make probe VARIANT=cert     PROVIDER_MODE=dev KEYFACTOR_ENV_FILE=~/.env_<lab>
##   make probe VARIANT=explicit PROVIDER_MODE=dev KEYFACTOR_ENV_FILE=~/.env_<lab>
##   make probe VARIANT=live LIVE_CA_ID=<id of a CA whose gateway Command can reach> ...   # see live_env
##   make destroy ...                            # if a probe stopped half-way
##
## `make probe` prints one line per stage: what GET shows for the four secret fields (api-ca-secret-shape:
## present/null, JSON type, key names, masked or not -- never a value), the plan after an import, and every
## apply's exit status.

include ../demo-common.mk

VARIANT    ?= oauth
LIVE_CA_ID ?=

# live_env: for VARIANT=live. Exports, as TF_VAR_*, the host, token URL, scope and audience of an existing CA whose
# gateway Command can reach (the NON-secret fields of its GET; that CA is only READ, one GET), and the lab's OWN
# OAuth client id and client secret from the env file as the probe CA's client_id and client_secret (a pair that
# belongs together; never the existing CA's client id), with force_save=false so Command tests the credential it
# holds. Nothing is printed; the values pass only through the environment of the terraform process. The probe
# creates its own second record and does not modify the existing CA. The existing CA's TokenURL is used only when its host is the
# host of the env file's KEYFACTOR_AUTH_TOKEN_URL or in KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST, over https
# (scripts/token-url-host-check.sh): Command would send the lab's client secret to it. The existing CA's HostName is
# used only over https and when its host is listed in KEYFACTOR_GATEWAY_HOST_ALLOWLIST (env file; see
# terraform/lab-env.example). Ends with `&&` so it follows $(LAB_ENV) like any other command prefix.
define live_env
test -n "$(LIVE_CA_ID)" || { echo "VARIANT=live needs LIVE_CA_ID=<id of the CA whose gateway to use>"; exit 1; } && \
R=$$($(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-get-ca CA_ID=$(LIVE_CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)) && \
LIVE_TOK=$$(jq -r .TokenURL <<<"$$R") && LIVE_HOST=$$(jq -r .HostName <<<"$$R") && \
{ KEYFACTOR_GATEWAY_HOST_ALLOWLIST="$${KEYFACTOR_GATEWAY_HOST_ALLOWLIST:-}" $(PROVIDER_ROOT)/scripts/token-url-host-check.sh --gateway "$$LIVE_HOST" || { echo "VARIANT=live: not using the HostName of CA $(LIVE_CA_ID)"; exit 1; }; } && \
{ KEYFACTOR_AUTH_TOKEN_URL="$$KEYFACTOR_AUTH_TOKEN_URL" KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST="$${KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST:-}" $(PROVIDER_ROOT)/scripts/token-url-host-check.sh "$$LIVE_TOK" || { echo "VARIANT=live: not pairing the lab's client secret with the TokenURL of CA $(LIVE_CA_ID)"; exit 1; }; } && \
export TF_VAR_host_name="$$LIVE_HOST" TF_VAR_token_url="$$LIVE_TOK" \
       TF_VAR_client_id="$$KEYFACTOR_AUTH_CLIENT_ID" TF_VAR_scope="$$(jq -r '.Scope // ""' <<<"$$R")" \
       TF_VAR_audience="$$(jq -r '.Audience // ""' <<<"$$R")" TF_VAR_force_save=false \
       TF_VAR_known_secret="$$KEYFACTOR_AUTH_CLIENT_SECRET" && \
unset R LIVE_TOK LIVE_HOST &&
endef
PRE = $(if $(filter live,$(VARIANT)),$(live_env),)

PV = -var="suffix=$(SUFFIX)" -var="variant=$(VARIANT)"

## authcert: a throwaway self-signed authcert.pfx (never committed), read unconditionally by main.tf.
authcert:
	@if [ -f authcert.pfx ]; then \
	  echo "authcert.pfx already exists; remove it first to regenerate."; \
	else \
	  SCRATCHDIR=$$(mktemp -d) && \
	  openssl req -x509 -newkey rsa:2048 -keyout "$$SCRATCHDIR/authcert_key.pem" \
	    -out "$$SCRATCHDIR/authcert_cert.pem" -days 1 -nodes \
	    -subj "/CN=tf-ca-secret-probe-throwaway-authcert" && \
	  openssl pkcs12 -export -out authcert.pfx \
	    -inkey "$$SCRATCHDIR/authcert_key.pem" -in "$$SCRATCHDIR/authcert_cert.pem" \
	    -passout pass:fakepassword && \
	  chmod 600 authcert.pfx && \
	  rm -rf "$$SCRATCHDIR" && \
	  echo "==> Generated authcert.pfx (throwaway, password: fakepassword)"; \
	fi

init: authcert
	set -o pipefail; $(LAB_ENV) $(TF) init -no-color 2>&1 | tee $(TF_INIT_LOG)
	$(tf_init_guard)

validate:
	$(LAB_ENV) $(TF) validate

## apply-secret: create/update the CA with the variant's secret declared.
apply-secret:
	$(LAB_ENV) $(PRE) $(TF) apply -auto-approve $(PV) -var="declare_secret=true" -var="monitor_thresholds=false"

## apply-omit: update the CA with the secret left out of the configuration (MON toggles monitor_thresholds so the
##   apply is a real update whose request carries no secret).
MON ?= true
apply-omit:
	$(LAB_ENV) $(PRE) $(TF) apply -auto-approve $(PV) -var="declare_secret=false" -var="monitor_thresholds=$(MON)"

## plan-omit: plan with the secret left out; prints the changed attributes (names and the kind of change; Terraform prints a sensitive value as "(sensitive value)") and the summary line, and exits 0 (no change) or 2 (change). The configuration declares force_save (a write-only attribute an import cannot read back), so an imported CA is expected to plan an update for it.
plan-omit:
	@PLANFILE=$$(mktemp) && \
	 $(LAB_ENV) $(PRE) $(TF) plan -detailed-exitcode -no-color $(PV) -var="declare_secret=false" -var="monitor_thresholds=$(MON)" > "$$PLANFILE" 2>&1; \
	 RC=$$?; \
	 grep -E "^( +[~+-] |Plan:|No changes|Error)" "$$PLANFILE" | grep -v "update in-place" | cut -c1-160 | head -40; \
	 rm -f "$$PLANFILE"; \
	 echo "plan-omit exit=$$RC (0 = no change, 2 = change, 1 = error)"; exit $$RC

## shape: what GET shows for the four secret fields right now. LABEL names the stage.
LABEL ?= now
shape:
	@CA_ID=$$($(LAB_ENV) $(PRE) $(TF) output -raw ca_id) && echo "SHAPE [$(VARIANT)] $(LABEL):" && \
	  $(MAKE) --no-print-directory -C $(PROVIDER_ROOT) api-ca-secret-shape CA_ID=$$CA_ID KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | jq -c .secrets

## import-again: remove the CA from state and import it by id (an imported CA holds null for the secrets).
import-again:
	@CA_ID=$$($(LAB_ENV) $(PRE) $(TF) output -raw ca_id) && \
	 $(LAB_ENV) $(PRE) $(TF) state rm keyfactor_certificate_authority.probe && \
	 $(LAB_ENV) $(PRE) $(TF) import $(PV) -var="declare_secret=false" -var="monitor_thresholds=false" keyfactor_certificate_authority.probe $$CA_ID

destroy:
	$(LAB_ENV) $(PRE) $(TF) destroy -auto-approve $(PV) -var="declare_secret=false" -var="monitor_thresholds=false"
	@$(LAB_STATE_RELEASE)

## probe: the whole measurement for one VARIANT, each stage's result on its own line, destroy at the end whatever
##   happened. B = the managed CA loses the secret from its configuration; A = the imported CA is applied
##   without it.
probe: terraformrc
	@FAILED=""; \
	 st() { echo "--- $$1"; shift; if ! "$$@"; then echo "STAGE-FAILED: $$*"; FAILED="$$FAILED [$$*]"; return 1; fi; }; \
	 if st "create with the secret declared" $(MAKE) apply-secret; then \
	   $(MAKE) --no-print-directory shape LABEL=after-create; \
	   echo "=== B: remove the secret from the configuration of the managed CA, update"; \
	   st "B apply without the secret" $(MAKE) apply-omit MON=true; \
	   $(MAKE) --no-print-directory shape LABEL=B-after-omit-apply; \
	   st "re-declare the secret" $(MAKE) apply-secret; \
	   $(MAKE) --no-print-directory shape LABEL=after-redeclare; \
	   echo "=== A: import the CA, then apply without the secret"; \
	   st "import" $(MAKE) import-again; \
	   $(MAKE) --no-print-directory shape LABEL=after-import; \
	   st "A plan right after import (secret not declared)" $(MAKE) plan-omit MON=false; \
	   st "A apply without the secret" $(MAKE) apply-omit MON=true; \
	   $(MAKE) --no-print-directory shape LABEL=A-after-omit-apply; \
	 fi; \
	 echo "--- destroy"; \
	 $(MAKE) destroy || { echo "STAGE-FAILED: destroy -- the probe CA may be orphaned; check manually"; FAILED="$$FAILED [destroy]"; }; \
	 echo "probe [$(VARIANT)] done. failed stages:$${FAILED:- none}"

.PHONY: authcert init validate apply-secret apply-omit plan-omit shape import-again destroy probe
