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

PROVIDER_ROOT  := $(abspath ../..)
SUFFIX         ?= _TF

# PROVIDER_BIN is the directory `make build` installs terraform-provider-keyfactor
# into and the one PROVIDER_MODE=dev's dev_overrides point at. It is PER CHECKOUT
# (<repo>/.bin, gitignored) on purpose: the old shared default, ~/go/bin, was used by
# every checkout, worktree and session at once, so a parallel run could swap the
# binary under a lifecycle that was already running. Override it
# (make PROVIDER_BIN=/some/dir ...) to build and run against another directory; a
# relative value is made absolute here because both GOBIN and dev_overrides need an
# absolute path.
PROVIDER_BIN   ?= $(PROVIDER_ROOT)/.bin
override PROVIDER_BIN := $(abspath $(PROVIDER_BIN))
PROVIDER_BINARY = $(PROVIDER_BIN)/terraform-provider-keyfactor

# How `make build` compiles the provider. The default is module mode against the
# versions pinned in go.mod: GOWORK=off ignores any go.work above the checkout and
# -mod=readonly ignores a vendor/ directory (a plain `go install` silently switches to
# -mod=vendor when vendor/ exists, which is how a local, symlinked go-client got tested
# instead of the pinned one) and never rewrites go.mod/go.sum. To build against a
# ./vendor_dev.sh vendor/ tree on purpose: make build PROVIDER_BUILD_ENV='GOFLAGS=-mod=vendor'
PROVIDER_BUILD_ENV ?= GOWORK=off GOFLAGS=-mod=readonly

PROVIDER_MODE ?= registry

ifeq ($(PROVIDER_MODE),dev)
TF            := TF_CLI_CONFIG_FILE=.terraformrc terraform
else
TF            := TF_CLI_CONFIG_FILE=$(PROVIDER_ROOT)/terraform/.terraformrc.registry terraform
endif
UNSET_BASIC   := unset KEYFACTOR_USERNAME KEYFACTOR_PASSWORD KEYFACTOR_DOMAIN;

# ---------------------------------------------------------------------------
# Lab environment helpers
# Source KEYFACTOR_ENV_FILE for OAuth credentials.
# Override via: make KEYFACTOR_ENV_FILE=~/.env_other lifecycle
# ---------------------------------------------------------------------------
SHELL         := /bin/bash
KEYFACTOR_ENV_FILE ?= $(HOME)/.env_kfclab
LAB_TIMEOUT   ?= 600

# LAB_ENV_EXTRA_EXPORTS lets a demo inject additional `export NAME=value`
# pairs onto LAB_ENV's export line (space-separated, same syntax `export`
# itself takes) without having to redefine LAB_ENV wholesale. Set it BEFORE
# `include ../demo-common.mk`. certificate_csr_demo/certificate_pfx_demo use
# this for TF_VAR_certificate_authority/TF_VAR_certificate_enrollment_pattern.
LAB_ENV_EXTRA_EXPORTS ?=

# Recursive ('=') on purpose: KEYFACTOR_ENV_FILE/LAB_TIMEOUT/
# LAB_ENV_EXTRA_EXPORTS are re-read every time LAB_ENV is used, not frozen
# at include time, matching a `make KEYFACTOR_ENV_FILE=... lifecycle`
# command-line override.
LAB_ENV = set -a && source $(KEYFACTOR_ENV_FILE) && set +a && \
          unset KEYFACTOR_USERNAME KEYFACTOR_PASSWORD KEYFACTOR_DOMAIN && \
          export KEYFACTOR_CLIENT_TIMEOUT=$(LAB_TIMEOUT)$(if $(LAB_ENV_EXTRA_EXPORTS), $(LAB_ENV_EXTRA_EXPORTS)) &&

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

## build: Compile the provider from this checkout (module mode, go.mod's pinned versions) and install it into PROVIDER_BIN
build:
	@echo "==> Building provider (module mode: $(PROVIDER_BUILD_ENV))..."
	cd $(PROVIDER_ROOT) && $(PROVIDER_BUILD_ENV) GOBIN=$(PROVIDER_BIN) go install .
	@echo "==> Provider installed to $(PROVIDER_BINARY)"

# ---------------------------------------------------------------------------
# Dev provider CLI config (PROVIDER_MODE=dev)
#
# In dev mode every `terraform` call runs with TF_CLI_CONFIG_FILE=.terraformrc (see TF
# above), i.e. a gitignored file in the demo directory that nothing used to generate.
# In a fresh clone or worktree it did not exist, so terraform only warned "Unable to
# open CLI configuration file", fell back to the registry, installed the published
# keyfactor-pub/keyfactor and the lifecycle then reported PASS for a provider this
# checkout never built. `terraformrc` writes it, and fails closed (see below) when the
# binary it would point at is missing. `init` and every `lifecycle` depend on it.
# ---------------------------------------------------------------------------

## terraformrc: PROVIDER_MODE=dev only -- fail unless PROVIDER_BIN holds the provider binary, then write the dev_overrides CLI config (gitignored .terraformrc)
terraformrc:
ifeq ($(PROVIDER_MODE),dev)
	@test -x "$(PROVIDER_BINARY)" || { \
	  echo "FAIL: PROVIDER_MODE=dev but there is no provider binary at $(PROVIDER_BINARY)."; \
	  echo "      Run 'make build' (terraform/GNUmakefile's <demo>-lifecycle targets do that first), or"; \
	  echo "      set PROVIDER_BIN to a directory that holds terraform-provider-keyfactor."; \
	  exit 1; }
	@printf 'provider_installation {\n  dev_overrides {\n    "keyfactor-pub/keyfactor" = "%s"\n  }\n  direct {}\n}\n' "$(PROVIDER_BIN)" > .terraformrc
	@echo "==> dev provider: $(PROVIDER_BINARY) (dev_overrides in $(CURDIR)/.terraformrc)"
else
	@:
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
define tf_init_guard
@if [ "$(PROVIDER_MODE)" = dev ]; then \
  if grep -qF 'Installing keyfactor-pub/keyfactor' $(TF_INIT_LOG); then \
    echo "FAIL: PROVIDER_MODE=dev but terraform init installed keyfactor-pub/keyfactor from the registry, so this run would not test the dev build."; \
    echo "      The dev_overrides CLI config ($(CURDIR)/.terraformrc) was not used; check that it exists and that terraform read it."; \
    exit 1; \
  fi; \
  if ! grep -qF 'Provider development overrides are in effect' $(TF_INIT_LOG); then \
    echo "FAIL: PROVIDER_MODE=dev but terraform init did not report 'Provider development overrides are in effect'; the dev build was not selected."; \
    exit 1; \
  fi; \
fi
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

## init: Initialize the Terraform working directory (dev mode: writes .terraformrc first and fails if the registry provider was installed)
init: terraformrc
	set -o pipefail; $(UNSET_BASIC) $(TF) init -no-color 2>&1 | tee $(TF_INIT_LOG)
	$(tf_init_guard)

## validate: Validate the Terraform configuration
validate: terraformrc
	$(UNSET_BASIC) $(TF) validate

.PHONY: build terraformrc init validate post-import-check
