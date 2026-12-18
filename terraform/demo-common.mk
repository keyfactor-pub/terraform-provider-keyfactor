## terraform/demo-common.mk
##
## Shared preamble + provider-build target for the terraform/*_demo/
## GNUmakefiles. Every demo's own GNUmakefile carried a byte-identical (or
## whitespace-only-different) copy of this block; consolidating it here
## means a future change to e.g. LAB_TIMEOUT or the registry .terraformrc
## path is a one-file edit instead of nineteen, and stops the whitespace
## drift already visible between copies before this consolidation.
##
## Usage: `include ../demo-common.mk` near the top of a demo's GNUmakefile,
## AFTER any demo-specific variable that participates in this file's
## conditionals or hooks (see LAB_ENV_EXTRA_EXPORTS below) is defined, and
## BEFORE any demo-specific target of the same name (init/validate/build)
## needs to override what this file provides -- GNU Make prints a harmless
## "warning: overriding recipe for target 'X'" if a demo redefines one of
## build/init/validate after including this file; that's an accepted
## tradeoff for the one demo (ca_schedule_demo) whose init/validate
## genuinely differ (they use $(LAB_ENV) instead of $(UNSET_BASIC) and
## init has an extra `authcert` prerequisite) rather than a bug.
##
## What stays local to each demo's own GNUmakefile (deliberately NOT
## extracted here): plan/apply/import-all/reconcile/drift-check/destroy/
## clean/lab-*/lifecycle/all. These differ per demo by resource type,
## Terraform variables, and import/reconcile logic -- verified NOT
## byte-identical across the 19 demos, unlike everything below. (A demo's
## drift-check recipe is one line calling the drift_check_strict macro defined
## below; only its plan arguments and known-drift lists are per demo.)

# Dev-mode provider binary dir is PER-WORKTREE (terraform/.provider-bin, gitignored),
# not the shared $(HOME)/go/bin: every worktree used to `go install` into the same
# dir and point its .terraformrc there, so a run could silently exercise another
# worktree's build. The dev_overrides CLI config (TF_DEV_RC) is GENERATED from it
# below, so no hand-copied .terraformrc files are needed.
#
# PROVIDER_BIN can be overridden (make PROVIDER_BIN=/some/dir ...) to build and run against
# another directory (a demo that needs a second provider build, e.g. the csr expiry check); a
# relative value is made absolute because both GOBIN and dev_overrides need an absolute path,
# and such a directory gets its OWN CLI config (<dir>/.terraformrc.dev), so building or running
# against it never rewrites the config the default directory's runs use.
PROVIDER_ROOT  := $(abspath ../..)
SUFFIX         ?= _TF
DEFAULT_PROVIDER_BIN := $(PROVIDER_ROOT)/terraform/.provider-bin
PROVIDER_BIN   ?= $(DEFAULT_PROVIDER_BIN)
override PROVIDER_BIN := $(abspath $(PROVIDER_BIN))
PROVIDER_BINARY = $(PROVIDER_BIN)/terraform-provider-keyfactor
TF_DEV_RC      := $(if $(filter $(DEFAULT_PROVIDER_BIN),$(PROVIDER_BIN)),$(PROVIDER_ROOT)/terraform/.terraformrc.dev,$(PROVIDER_BIN)/.terraformrc.dev)
HARNESS_DIR    := $(PROVIDER_ROOT)/terraform/harness

# How `make build` compiles the provider. The default is module mode against the
# versions pinned in go.mod: GOWORK=off ignores any go.work above the checkout and
# -mod=readonly ignores a vendor/ directory (a plain `go install` silently switches to
# -mod=vendor when vendor/ exists, which is how a local, symlinked go-client got tested
# instead of the pinned one) and never rewrites go.mod/go.sum. To build against a
# ./vendor_dev.sh vendor/ tree on purpose: make build PROVIDER_BUILD_ENV='GOFLAGS=-mod=vendor'
PROVIDER_BUILD_ENV ?= GOWORK=off GOFLAGS=-mod=readonly

PROVIDER_MODE ?= registry

# PROVIDER_MODE=release (PROVIDER_VERSION, RELEASE_* below, the checks of PROVIDER_VERSION): release-mode.mk
include ../release-mode.mk

ifeq ($(PROVIDER_MODE),dev)
# (re)generate the dev_overrides config at parse time so even a bare `make plan
# PROVIDER_MODE=dev` or a demo that overrides init works; prints nothing.
HARNESS_DEV_RC_GEN := $(shell $(HARNESS_DIR)/gen-terraformrc.sh "$(PROVIDER_BIN)" "$(TF_DEV_RC)")
TF            := TF_CLI_CONFIG_FILE=$(TF_DEV_RC) terraform
else
ifeq ($(PROVIDER_MODE),release)
# release: the verified GitHub release only (filesystem mirror + exact-version override); no dev_overrides, no build.
# release-tf.sh writes the override file before every terraform call; see release-mode.mk.
TF            := TF_CLI_CONFIG_FILE=$(RELEASE_RC) HARNESS_RELEASE_VERSION=$(PROVIDER_VERSION) $(RELEASE_TF)
else
TF            := TF_CLI_CONFIG_FILE=$(PROVIDER_ROOT)/terraform/.terraformrc.registry terraform
endif
endif
# umask 077: terraform state, tf_state.json (`show -json`, plaintext sensitive values),
# plan files etc. are created owner-only (they were 0644 before).
UNSET_BASIC   := unset KEYFACTOR_USERNAME KEYFACTOR_PASSWORD KEYFACTOR_DOMAIN; umask 077;

# ---------------------------------------------------------------------------
# Lab environment helpers
# Source KEYFACTOR_ENV_FILE for OAuth credentials AND for the lab's identity.
#
# There is NO default lab: KEYFACTOR_ENV_FILE must be given (make KEYFACTOR_ENV_FILE=~/.env_<lab> ...).
# The env file is the single source of which lab a run talks to. Besides KEYFACTOR_HOSTNAME and the
# OAuth credentials it declares KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT and KFCLAB_SPEC (and optionally
# KFCLAB_LAB_NAME / KFCLAB_AGENT_NAME); see ../lab-env.example. Nothing in a demo defaults to a
# particular lab's kubeconfig, host or object IDs.
# ---------------------------------------------------------------------------
SHELL         := /bin/bash
include ../lab-env-guard.mk
LAB_TIMEOUT   ?= 600

# LAB_ENV_EXTRA_EXPORTS lets a demo inject additional `export NAME=value`
# pairs onto LAB_ENV's export line (space-separated, same syntax `export`
# itself takes) without having to redefine LAB_ENV wholesale. Set it BEFORE
# `include ../demo-common.mk`. certificate_csr_demo/certificate_pfx_demo use
# this for TF_VAR_certificate_authority/TF_VAR_certificate_enrollment_pattern.
LAB_ENV_EXTRA_EXPORTS ?=

# LAB_ENV_PRE: shell commands run right after the env file is sourced and before anything else, for
# a demo that needs something resolved from the lab or checked first. Each command must end with `&&`
# so a failure stops the recipe (fail closed). Set it BEFORE `include ../demo-common.mk`. Examples:
#   LAB_ENV_PRE = $(LAB_PREFLIGHT_QUIET)                       # a demo that uses the lab's Kubernetes cluster
#   LAB_ENV_PRE = R=$$($(LAB_RESOLVE) ca "$(CA_NAME)" --export CA_ID=Id) && eval "$$R" &&   # resolve by name
LAB_ENV_PRE ?=

# Terraform state is LOCAL: terraform/<demo>/terraform.tfstate belongs to a worktree, not to a lab. State left by a
# run against one lab, refreshed against another, would have Terraform plan/apply/destroy the first lab's object IDs
# on the second, where the same integer IDs can be unrelated objects. So every step through $(LAB_ENV) first runs
# harness/state-lab-guard.sh: the lab a demo's state was created against is recorded next to it (.harness-lab) and
# a run against another lab, or against state with no recorded lab, is refused before the env file's credentials
# reach Terraform (or LAB_ENV_PRE asks the lab anything). Empty state is simply taken for this lab.
# LAB_STATE_GUARD is silent on success: recipes capture LAB_ENV's output. Details: harness/README.md ("State belongs
# to a lab"); override for ONE run: HARNESS_ALLOW_LAB_MISMATCH=1.
#   LAB_STATE_EXTRA    more directories holding their own Terraform state, as `--dir "<path>"` arguments (a demo that
#                      runs terraform in a second directory sets it, e.g. LAB_STATE_EXTRA = --dir "$(CURDIR)/sub")
#   LAB_STATE_RELEASE  a recipe line for the demo's lab-destroy: drops the marker once the state is empty again
LAB_STATE_EXTRA   ?=
LAB_STATE_GUARD    = $(HARNESS_DIR)/state-lab-guard.sh check --env-file "$(KEYFACTOR_ENV_FILE)" --dir "$(CURDIR)" $(LAB_STATE_EXTRA) &&
LAB_STATE_RELEASE  = $(HARNESS_DIR)/state-lab-guard.sh release --dir "$(CURDIR)" $(LAB_STATE_EXTRA)

# Recursive ('=') on purpose: KEYFACTOR_ENV_FILE/LAB_TIMEOUT/
# LAB_ENV_EXTRA_EXPORTS are re-read every time LAB_ENV is used, not frozen
# at include time, matching a `make KEYFACTOR_ENV_FILE=... lifecycle`
# command-line override.
LAB_ENV = set -a && source $(KEYFACTOR_ENV_FILE) && set +a && $(LAB_STATE_GUARD) $(LAB_ENV_PRE) \
          unset KEYFACTOR_USERNAME KEYFACTOR_PASSWORD KEYFACTOR_DOMAIN && umask 077 && \
          export KEYFACTOR_CLIENT_TIMEOUT=$(LAB_TIMEOUT)$(if $(LAB_ENV_EXTRA_EXPORTS), $(LAB_ENV_EXTRA_EXPORTS)) &&

# The lab identity checks and lookups the demos share (scripts: harness/lab-preflight.sh, lab-resolve.sh).
#   LAB_PREFLIGHT_QUIET  silent on success; stops the recipe when the env file does not name ONE consistent lab
#   LAB_RESOLVE          resolve a lab object by name through the Command API (use after $(LAB_ENV) / sourcing)
#   DIAG_GREP            does captured terraform output contain a phrase, however terraform wrapped it? (diag-grep.sh)
#   KUBECTL_LAB          kubectl pinned to the lab's cluster; use after $(LAB_ENV) in the same recipe line
#   LAB_KUBE_EXPORTS     TF_VAR_* for the kubernetes provider, to put in LAB_ENV_EXTRA_EXPORTS
LAB_PREFLIGHT_QUIET = $(HARNESS_DIR)/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --quiet &&
LAB_RESOLVE         = $(PROVIDER_ROOT)/terraform/lab-resolve.sh
DIAG_GREP           = $(PROVIDER_ROOT)/terraform/diag-grep.sh
KUBECTL_LAB         = kubectl --kubeconfig "$$KFCLAB_KUBECONFIG" --context "$$KFCLAB_KUBE_CONTEXT"
LAB_KUBE_EXPORTS    = TF_VAR_k8s_credentials_file="$$KFCLAB_KUBECONFIG" TF_VAR_k8s_context="$$KFCLAB_KUBE_CONTEXT"

# ---------------------------------------------------------------------------
# Lab identity and OAuth credential helpers
#
# Three targets (none prints a secret or token):
#
#   make lab-preflight    Which lab is this? harness/lab-preflight.sh: the env file is named
#                         explicitly and declares KEYFACTOR_HOSTNAME, KFCLAB_KUBECONFIG,
#                         KFCLAB_KUBE_CONTEXT and KFCLAB_SPEC; the kube context exists; and Command
#                         and the kube API server resolve to the SAME host address. Fails closed
#                         (exit 2/3/4) before any terraform. Also reads the Command version, and makes one short
#                         HealthCheck GET: a lab that does not answer is "lab unreachable" (exit 5).
#   make lab-env-check    The same identity and reachability check, then fail fast (client_credentials token fetch,
#                         same curl -K technique as kf-curl-auth.mk) if the OAuth client in
#                         $(KEYFACTOR_ENV_FILE) is rejected. The per-demo
#                         `<demo>-lifecycle` targets in terraform/GNUmakefile run
#                         it first.
#   make lab-env-refresh  Pull the live Command OIDC client id/secret from the lab named by
#                         KFCLAB_SPEC IN THE ENV FILE (`kfclab creds`, read-only) and rewrite ONLY the
#                         KEYFACTOR_AUTH_CLIENT_ID / KEYFACTOR_AUTH_CLIENT_SECRET
#                         lines of $(KEYFACTOR_ENV_FILE); every other line is kept
#                         and the file is replaced atomically with mode 600. It never creates the
#                         file and has no spec of its own, so one lab's credentials cannot land in
#                         another lab's env file by default.
#
# Override KFCLAB for a non-default CLI path.
# ---------------------------------------------------------------------------
KFCLAB      ?= $(HOME)/.local/bin/kfclab

## lab-preflight: Check that KEYFACTOR_ENV_FILE names ONE consistent lab (Command and kube on the same host), that it answers (HealthCheck), and print its identity
lab-preflight:
	@$(HARNESS_DIR)/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --with-version --check-health

## lab-state-scan: Fail unless this demo's existing Terraform state was created against the lab KEYFACTOR_ENV_FILE names (read-only: never writes the marker; prints what the state belongs to)
lab-state-scan:
	@$(HARNESS_DIR)/state-lab-guard.sh scan --env-file "$(KEYFACTOR_ENV_FILE)" --dir "$(CURDIR)" $(LAB_STATE_EXTRA) --verbose

## lab-state-claim: Record the lab KEYFACTOR_ENV_FILE names as the owner of this demo's existing Terraform state. Only after checking that state really is on that lab (terraform state list / show)
lab-state-claim:
	@$(HARNESS_DIR)/state-lab-guard.sh claim --env-file "$(KEYFACTOR_ENV_FILE)" --dir "$(CURDIR)" $(LAB_STATE_EXTRA)

## lab-env-check: Check the lab identity and that the lab answers, then fail fast if the OAuth client in KEYFACTOR_ENV_FILE is rejected
## (the Command version it prints comes from LABPF_COMMAND_VERSION, which run.sh and `make harness` export; it does not ask the API)
lab-env-check:
	@$(HARNESS_DIR)/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --check-health
	@set -a; source $(KEYFACTOR_ENV_FILE); set +a; \
	 CURL_TLS=""; if [ "$$KEYFACTOR_SKIP_VERIFY" = "true" ]; then CURL_TLS="-k"; fi; \
	 if [ -n "$$KEYFACTOR_CA_CERT" ]; then CURL_TLS="$$CURL_TLS --cacert $$KEYFACTOR_CA_CERT"; fi; \
	 KFCFG=$$(mktemp); RESP=$$(mktemp); chmod 600 "$$KFCFG" "$$RESP"; trap 'rm -f "$$KFCFG" "$$RESP"' EXIT; \
	 printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "$$KEYFACTOR_AUTH_CLIENT_ID" "$$KEYFACTOR_AUTH_CLIENT_SECRET" > "$$KFCFG"; \
	 CODE=$$(curl -s $$CURL_TLS -o "$$RESP" -w '%{http_code}' -X POST "$$KEYFACTOR_AUTH_TOKEN_URL" -K "$$KFCFG"); \
	 if [ "$$CODE" = "200" ]; then echo "lab-env-check: OAuth client in $(KEYFACTOR_ENV_FILE) accepted"; \
	 elif [ "$$CODE" = "400" ] && [ "$$(jq -r '.error // empty' "$$RESP" 2>/dev/null)" = "invalid_grant" ]; then \
	   echo "lab-env-check: stale OAuth secret (HTTP 400 invalid_grant) in $(KEYFACTOR_ENV_FILE); run \`make lab-env-refresh\`" >&2; exit 1; \
	 else echo "lab-env-check: token fetch failed (HTTP $$CODE) for $(KEYFACTOR_ENV_FILE)" >&2; exit 1; fi

## lab-env-refresh: Rewrite only the OAuth client id/secret lines of KEYFACTOR_ENV_FILE from the live lab
lab-env-refresh:
	@set -e; umask 077; \
	 ENVFILE="$(KEYFACTOR_ENV_FILE)"; case "$$ENVFILE" in "~/"*) ENVFILE="$$HOME/$${ENVFILE#"~/"}";; esac; \
	 $(HARNESS_DIR)/lab-preflight.sh --env-file "$$ENVFILE" --quiet; \
	 KFSPEC=$$( unset KFCLAB_SPEC; set -a; . "$$ENVFILE" >/dev/null 2>&1; printf '%s' "$$KFCLAB_SPEC" ); \
	 NEWVALS=$$(mktemp "$${TMPDIR:-/tmp}/lab-env-refresh.XXXXXX"); OUT=$$(mktemp "$$(dirname "$$ENVFILE")/.env-refresh.XXXXXX"); \
	 trap 'rm -f "$$NEWVALS" "$$OUT"' EXIT; \
	 $(KFCLAB) creds -f "$$KFSPEC" --format json | jq -r '.apps[] | select(.app=="Command") | .credentials[] | (select(.label=="OIDC Client ID") | "KEYFACTOR_AUTH_CLIENT_ID=\(.value|@sh)"), (select(.label=="OIDC Client Secret") | "KEYFACTOR_AUTH_CLIENT_SECRET=\(.value|@sh)")' > "$$NEWVALS"; \
	 if [ "$$(wc -l < "$$NEWVALS")" -ne 2 ]; then echo "lab-env-refresh: could not find the Command OIDC client id/secret in 'kfclab creds' output" >&2; exit 1; fi; \
	 awk 'NR==FNR { k=$$0; sub(/=.*/, "", k); new[k]=$$0; next } \
	      { l=$$0; k=l; sub(/^export[ \t]+/, "", k); sub(/=.*/, "", k); \
	        if (k in new) { p=(l ~ /^export[ \t]/) ? "export " : ""; print p new[k]; seen[k]=1 } else print l } \
	      END { for (k in new) if (!(k in seen)) print new[k] }' "$$NEWVALS" "$$ENVFILE" > "$$OUT"; \
	 chmod 600 "$$OUT"; mv "$$OUT" "$$ENVFILE"; \
	 echo "lab-env-refresh: updated KEYFACTOR_AUTH_CLIENT_ID and KEYFACTOR_AUTH_CLIENT_SECRET in $$ENVFILE"

# ---------------------------------------------------------------------------
# Shared out-of-band API auth preamble (full-review round 2 advisory B)
# ---------------------------------------------------------------------------
# KF_CURL_AUTH (used by several demos' lab-oob-* targets to call the Command
# API directly -- bypassing Terraform -- to mutate or inspect a resource
# out-of-band) now lives in terraform/kf-curl-auth.mk, shared with the root
# GNUmakefile's KF_API_PUT (full-review round 3 advisory: that was the last
# remaining duplicate of this same credential-handling block). See that
# file's header comment for the full history and usage.
include ../kf-curl-auth.mk

# ---------------------------------------------------------------------------
# Provider build
# ---------------------------------------------------------------------------

## build: Compile the provider from this checkout (module mode, go.mod's pinned versions) and install it into THIS
## worktree's PROVIDER_BIN (terraform/.provider-bin, never ~/go/bin); prints the exact binary path + sha256 the dev-mode run will use
## (PROVIDER_MODE=release never builds: the provider comes from a GitHub release, so this refuses)
build:
ifeq ($(PROVIDER_MODE),release)
	@echo "FAIL: PROVIDER_MODE=release never builds the provider: it comes from the verified GitHub release v$(PROVIDER_VERSION) only." >&2; exit 1
else
	@echo "==> Building provider (module mode: $(PROVIDER_BUILD_ENV))..."
	cd $(PROVIDER_ROOT) && $(PROVIDER_BUILD_ENV) GOBIN=$(PROVIDER_BIN) go install .
	@echo "==> Provider binary: $(PROVIDER_BINARY) (sha256 $$(shasum -a 256 $(PROVIDER_BINARY) | cut -c1-12))"
endif

# ---------------------------------------------------------------------------
# Dev provider CLI config (PROVIDER_MODE=dev)
#
# In dev mode every `terraform` call runs with TF_CLI_CONFIG_FILE=$(TF_DEV_RC), a gitignored
# dev_overrides config that harness/gen-terraformrc.sh writes at make-parse time (see TF above),
# so it always exists. What it cannot guarantee is a provider binary behind it: with none,
# terraform would not run this checkout's build, and `terraform init` used to fall back to the
# registry's published keyfactor-pub/keyfactor, so the lifecycle reported PASS for a provider this
# checkout never built. `terraformrc` fails closed: it stops the demo when PROVIDER_BINARY is
# missing or the CLI config does not point at PROVIDER_BIN. `init` and `validate` depend on it
# and every demo's `lifecycle` lists it, and tf_init_guard (below) additionally fails an init
# that installed the registry provider.
# ---------------------------------------------------------------------------

## terraformrc: PROVIDER_MODE=dev -- fail unless PROVIDER_BIN holds the provider binary and the generated dev_overrides CLI config (TF_DEV_RC) points at it.
## PROVIDER_MODE=release -- fail unless the fetched release PROVIDER_VERSION still verifies (offline). Other modes: undo what a release-mode run left in this demo directory
terraformrc:
ifeq ($(PROVIDER_MODE),dev)
	@$(RELEASE_SH) clean --demo "$(CURDIR)"
	@test -x "$(PROVIDER_BINARY)" || { \
	  echo "FAIL: PROVIDER_MODE=dev but there is no provider binary at $(PROVIDER_BINARY)."; \
	  echo "      Run 'make build' (terraform/GNUmakefile's <demo>-lifecycle targets do that first), or"; \
	  echo "      set PROVIDER_BIN to a directory that holds terraform-provider-keyfactor."; \
	  exit 1; }
	@$(HARNESS_DIR)/gen-terraformrc.sh "$(PROVIDER_BIN)" "$(TF_DEV_RC)"
	@grep -qF '"keyfactor-pub/keyfactor" = "$(PROVIDER_BIN)"' "$(TF_DEV_RC)" || { \
	  echo "FAIL: PROVIDER_MODE=dev but the dev_overrides CLI config $(TF_DEV_RC) does not point at $(PROVIDER_BIN)."; \
	  exit 1; }
	@echo "==> dev provider: $(PROVIDER_BINARY) (dev_overrides in $(TF_DEV_RC))"
else
ifeq ($(PROVIDER_MODE),release)
	@$(RELEASE_SH) verify --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)" --quiet
	@grep -q dev_overrides "$(RELEASE_RC)" && { echo "FAIL: PROVIDER_MODE=release but the CLI config $(RELEASE_RC) has dev_overrides."; exit 1; } || true
else
	@$(RELEASE_SH) clean --demo "$(CURDIR)"
endif
endif

# ---------------------------------------------------------------------------
# Terraform lifecycle (init/validate only -- plan/apply/destroy/etc. differ
# per demo by resource type and stay in each demo's own GNUmakefile)
# ---------------------------------------------------------------------------

# TF_INIT_LOG receives a copy of `terraform init`'s output so tf_init_guard can read it
# (gitignored via *.log).
TF_INIT_LOG := .tf-init.log

# tf_init_guard: a recipe line to run right after a `terraform init` whose output went to
# $(TF_INIT_LOG). PROVIDER_MODE=dev only; it fails when the init did not use the dev build:
#   * "Installing keyfactor-pub/keyfactor" means terraform fetched the published provider
#     from the registry, so everything that follows would test the wrong code;
#   * the absence of "Provider development overrides are in effect" means the dev_overrides
#     were not loaded at all (terraform prints that warning on every command that loads
#     the CLI config).
# PROVIDER_MODE=release: `release-provider.sh assert` -- exactly the verified release was installed (the version
# in the init log, `terraform version -json` and the lock file; the installed binary byte-identical to the one in
# the verified zip), and no dev_overrides anywhere. It prints HARNESS-RELEASE-PROVIDER: ok ... (the harness
# classifier requires that line) or HARNESS-RELEASE-PROVIDER-INVALID: ... (the classifier's INVALID) and fails.
define tf_init_guard
@if [ "$(PROVIDER_MODE)" = dev ]; then \
  if grep -qF 'Installing keyfactor-pub/keyfactor' $(TF_INIT_LOG); then \
    echo "FAIL: PROVIDER_MODE=dev but terraform init installed keyfactor-pub/keyfactor from the registry, so this run would not test the dev build."; \
    echo "      The dev_overrides CLI config ($(TF_DEV_RC)) was not used; check that it exists and that terraform read it."; \
    exit 1; \
  fi; \
  if ! grep -qF 'Provider development overrides are in effect' $(TF_INIT_LOG); then \
    echo "FAIL: PROVIDER_MODE=dev but terraform init did not report 'Provider development overrides are in effect'; the dev build was not selected."; \
    exit 1; \
  fi; \
fi
$(if $(filter release,$(PROVIDER_MODE)),@$(RELEASE_SH) assert --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)" --demo "$(CURDIR)" --init-log $(TF_INIT_LOG))
endef

# ---------------------------------------------------------------------------
# Drift checks
#
# A plain `terraform plan` exits 0 whether or not it found changes, so a drift-check built on
# it passes on a non-empty plan. The drift checks below run `plan -out`, `show -json` and
# terraform/drift-check.sh, which lists every changed attribute, ignores write-only ones,
# prints documented known drift as KNOWN-DRIFT and fails (strict mode) on anything else.
# See that script's header for the exact rules, output lines and exit codes.
#
# Per-demo inputs (set in the demo's GNUmakefile):
#   DRIFT_PLAN_ARGS     extra `terraform plan` arguments, e.g. -var="suffix=$(SUFFIX)"
#   KNOWN_DRIFT_FILES   the demo's documented known-drift lists (paths relative to the demo
#                       directory; format and rules in drift-check.sh's header). Each entry
#                       is resource_type.attribute plus a reference: GH-<issue> or UNFILED:<slug>.
#   POST_IMPORT_STRICT  1 turns post-import-check from report mode into a failing check
#
# Use in a demo:
#   drift-check:        # final check: fails on anything not write-only or known
#   	$(drift_check_strict)
#   post-import-check   # generic target below: right after import-all, before reconcile;
#                       # report mode (prints, never fails) unless POST_IMPORT_STRICT=1
# ---------------------------------------------------------------------------
DRIFT_HELPER       := $(PROVIDER_ROOT)/terraform/drift-check.sh
DRIFT_PLAN_ARGS    ?=
KNOWN_DRIFT_FILES  ?=
POST_IMPORT_STRICT ?=

# drift_check_sh: $(call drift_check_sh,<strict|report>,<check name>[,<plan args>])
# A shell group (no leading @, no trap) so it composes inside if/else, after $(LAB_ENV), and in
# the middle of a longer recipe: it cleans up its own temp files (the plan file can hold
# sensitive values) and its exit status is the helper's: 0 ok, 1 drift (strict), 2 bad input,
# 3 terraform plan/show failed. <plan args> overrides DRIFT_PLAN_ARGS.
define drift_check_sh
{ $(UNSET_BASIC) \
  df_plan=$$(mktemp); df_json=$$(mktemp); \
  if $(TF) plan -input=false -no-color -out="$$df_plan" $(if $(3),$(3),$(DRIFT_PLAN_ARGS)) \
     && $(TF) show -json "$$df_plan" > "$$df_json"; then \
    $(DRIFT_HELPER) --mode $(1) --check $(2) --plan-json "$$df_json" $(foreach f,$(KNOWN_DRIFT_FILES),--known-file $(f)); df_rc=$$?; \
  else \
    echo "drift-check: terraform plan or show failed (see above); nothing was checked"; df_rc=3; \
  fi; \
  rm -f "$$df_plan" "$$df_json"; (exit $$df_rc); }
endef

# drift_check_strict: the final drift-check recipe line.
drift_check_strict = @$(call drift_check_sh,strict,drift-check)

# post_import_check: the post-import-check recipe line.
post_import_check = @$(call drift_check_sh,$(if $(filter 1,$(POST_IMPORT_STRICT)),strict,report),post-import)

## post-import-check: Plan right after import-all (before reconcile) and print every diff that is not write-only or documented known drift. Report mode: never fails; POST_IMPORT_STRICT=1 makes it fail
post-import-check:
	$(post_import_check)

## init: Initialize the Terraform working directory (dev mode: fails first if the provider binary is missing, and fails if the registry provider was installed;
## release mode: installs keyfactor from the verified release mirror only, then fails unless exactly that release is installed)
init: terraformrc
	set -o pipefail; $(UNSET_BASIC) $(TF) init -no-color 2>&1 | tee $(TF_INIT_LOG)
	$(tf_init_guard)

## validate: Validate the Terraform configuration
validate: terraformrc
	$(UNSET_BASIC) $(TF) validate

## state-count: Print the number of resources in this demo's local Terraform state
## (used by the failure-cleanup logic in terraform/GNUmakefile; 0 when there is no state
## file, "unknown" if terraform could not read it)
state-count:
	@$(UNSET_BASIC) out=$$($(TF) state list 2>&1); rc=$$?; \
	 if [ $$rc -eq 0 ]; then printf '%s\n' "$$out" | grep -c . || true; \
	 elif printf '%s' "$$out" | grep -q "No state file"; then echo 0; else echo unknown; fi

## release-clean: Undo what PROVIDER_MODE=release left in this demo directory (the exact-version override, the keyfactor lock entry and installed copy); a no-op when no release-mode run happened here
release-clean:
	@$(RELEASE_SH) clean --demo "$(CURDIR)"

## lab-refresh-only: `terraform apply -refresh-only`: write what Command reports into the state, with no other change. For a
## demo whose `apply` takes only the suffix variable.
lab-refresh-only:
	$(LAB_ENV) $(UNSET_BASIC) $(TF) apply -refresh-only -auto-approve -no-color -input=false -var="suffix=$(SUFFIX)"

## lab-check-request-ids: Read-only. For every keyfactor_certificate in this demo's state, compare command_request_id with
## Command's CertRequestId for the certificate (GET /Certificates/<certificate_id>). Prints one line per certificate and fails
## when they differ. (Command 26.2.2 reports no CertRequestId for any certificate on the kind lab: null in the API, 0 here, and 0 in the state.)
## LABEL=<step> names the step in the output (create, refresh, update, import, ...).
LABEL ?= check
lab-check-request-ids:
	@$(LAB_ENV) $(KF_CURL_AUTH) \
	 ROWS=$$($(UNSET_BASIC) $(TF) show -json | jq -r '[.values.root_module | (.resources[]?, (.child_modules[]?.resources[]?))] | .[] | select(.type=="keyfactor_certificate") | [.address, ((.values.certificate_id // 0) | tostring), ((.values.command_request_id // 0) | tostring)] | @tsv'); \
	 [ -n "$$ROWS" ] || { echo "FAIL ($(LABEL)): no keyfactor_certificate in the state"; exit 1; }; \
	 RC=0; \
	 while IFS=$$'\t' read -r ADDR CID RID; do \
	   CMD=$$(curl -s $$CURL_TLS "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/$$CID" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -K "$$KFCFG" | jq -r '.CertRequestId // 0'); \
	   if [ "$$RID" = "$$CMD" ]; then echo "OK ($(LABEL)) $$ADDR: certificate_id=$$CID command_request_id=$$RID Command CertRequestId=$$CMD$$([ "$$CMD" = "0" ] && echo " (Command reports no request ID for this certificate)")"; \
	   else echo "FAIL ($(LABEL)) $$ADDR: certificate_id=$$CID command_request_id=$$RID Command CertRequestId=$$CMD"; RC=1; fi; \
	 done < <(printf '%s\n' "$$ROWS"); \
	 exit $$RC

.PHONY: build terraformrc init validate post-import-check state-count lab-preflight lab-env-check lab-env-refresh lab-state-scan lab-state-claim release-clean lab-refresh-only lab-check-request-ids
