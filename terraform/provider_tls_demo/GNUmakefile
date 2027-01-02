## provider_tls_demo/GNUmakefile
##
## Opt-in lab check of the provider's TLS options against kfclab; it is NOT part of
## the harness. It creates nothing in Command: each scenario is a `terraform plan`
## that makes the provider authenticate to the OAuth identity provider and to
## Command with different `auth_ca_certificate` / `command_ca_certificate` /
## `skip_tls_verify` settings, while KEYFACTOR_SKIP_VERIFY=true is exported:
##
##   * auth_ca_certificate (and its KEYFACTOR_AUTH_CA_CERT variable) is applied, and
##     a wrong CA fails closed;
##   * an explicit skip_tls_verify = false beats KEYFACTOR_SKIP_VERIFY=true;
##   * with skip_tls_verify unset, KEYFACTOR_SKIP_VERIFY=true still applies.
##
## The lab's Command API and Authentik both present certificates from the lab root
## CA, so the lab CA is trusted for both connections through either attribute.
##
## Usage (the dev provider is built into this worktree's terraform/.provider-bin, see demo-common.mk; the
## generated terraform/.terraformrc.dev is the dev_overrides CLI config this demo runs with, and the
## `terraformrc` target there fails the check when the binary is missing):
##   make build
##   make lab-tls-check KEYFACTOR_ENV_FILE=~/.env_<lab>
## PROVIDER_BIN=<dir> builds into, and runs against, another directory.

# The scenarios only make sense against a provider build that has the changes under test.
PROVIDER_MODE ?= dev

include ../demo-common.mk

# The lab CA is read from the lab's own cluster: kubeconfig and context come from the lab env file
# (KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT), never from a default, and harness/lab-preflight.sh checks they
# are the same lab as Command before kubectl is called.
LAB_ENV_PRE   = $(LAB_PREFLIGHT_QUIET)
LAB_NAMESPACE ?= keyfactor-lab

## lab-ca: Fetch the lab root CA certificate (read-only)
lab-ca:
	@$(LAB_ENV) $(KUBECTL_LAB) -n $(LAB_NAMESPACE) get configmap lab-ca-bundle -o jsonpath='{.data.ca\.crt}' > .lab-ca.crt
	@grep -q 'BEGIN CERTIFICATE' .lab-ca.crt

## wrong-ca: Generate a throwaway CA that did not issue any lab certificate
wrong-ca:
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=tf-wrong-ca" -days 1 -keyout .wrong-ca.key -out .wrong-ca.crt 2>/dev/null

# run_scenario <description> <ok|fail> <terraform -var arguments> [extra env assignments]
# Plans with KEYFACTOR_SKIP_VERIFY=true exported and fails the target when the outcome
# is not the expected one. A "fail" scenario must fail on certificate verification.
define run_scenario
	@echo "==> $(1) (expect $(2))"; \
	$(LAB_ENV) export KEYFACTOR_SKIP_VERIFY=true && $(4) $(UNSET_BASIC) \
	$(TF) plan -input=false -no-color $(3) > .tls-check.log 2>&1; rc=$$?; \
	if [ "$(2)" = ok ]; then \
	  if [ $$rc -ne 0 ] || ! grep -q 'probe_role_id' .tls-check.log; then \
	    echo "FAIL: expected the provider to connect"; tail -25 .tls-check.log; exit 1; \
	  fi; \
	else \
	  if [ $$rc -eq 0 ]; then echo "FAIL: expected a TLS verification failure but the provider connected"; exit 1; fi; \
	  if ! grep -qi 'certificate' .tls-check.log; then echo "FAIL: failed, but not on certificate verification"; tail -25 .tls-check.log; exit 1; fi; \
	fi; \
	echo "PASS"
endef

## lab-tls-check: Run every TLS scenario; exits non-zero if any does not behave as expected
lab-tls-check: terraformrc lab-ca wrong-ca
	$(LAB_ENV) $(UNSET_BASIC) $(TF) init -input=false -no-color > /dev/null
	$(call run_scenario,auth_ca_certificate alone; skip_tls_verify=false,ok,-var auth_ca_certificate=$(CURDIR)/.lab-ca.crt -var skip_tls_verify=false,)
	$(call run_scenario,command and auth CA; skip_tls_verify=false,ok,-var command_ca_certificate=$(CURDIR)/.lab-ca.crt -var auth_ca_certificate=$(CURDIR)/.lab-ca.crt -var skip_tls_verify=false,)
	$(call run_scenario,wrong auth_ca_certificate; skip_tls_verify=false,fail,-var auth_ca_certificate=$(CURDIR)/.wrong-ca.crt -var skip_tls_verify=false,)
	$(call run_scenario,KEYFACTOR_AUTH_CA_CERT with the attribute unset; skip_tls_verify=false,ok,-var skip_tls_verify=false,export KEYFACTOR_AUTH_CA_CERT=$(CURDIR)/.lab-ca.crt &&)
	$(call run_scenario,attribute beats a wrong KEYFACTOR_AUTH_CA_CERT; skip_tls_verify=false,ok,-var auth_ca_certificate=$(CURDIR)/.lab-ca.crt -var skip_tls_verify=false,export KEYFACTOR_AUTH_CA_CERT=$(CURDIR)/.wrong-ca.crt &&)
	$(call run_scenario,no CA; explicit skip_tls_verify=false beats KEYFACTOR_SKIP_VERIFY=true,fail,-var skip_tls_verify=false,)
	$(call run_scenario,no CA; skip_tls_verify unset so KEYFACTOR_SKIP_VERIFY=true applies,ok,,)
	@echo "lab-tls-check: all scenarios behaved as expected"

## clean: Remove generated files
clean:
	rm -f .terraformrc .lab-ca.crt .wrong-ca.crt .wrong-ca.key .tls-check.log terraform.tfstate terraform.tfstate.backup
	rm -rf .terraform .terraform.lock.hcl

.PHONY: lab-ca wrong-ca lab-tls-check clean
