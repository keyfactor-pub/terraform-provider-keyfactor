## terraform/GNUmakefile
##
## Top-level orchestrator for the release-test harness: one `<demo>-lifecycle`
## target per demo directory, plus an aggregate `harness` target that runs
## every runnable demo's lifecycle sequentially, continues past individual
## failures, and prints + writes a summary table to harness-results.txt
## (gitignored).
##
## PROVIDER_MODE controls which provider build each demo's `terraform init`
## resolves against:
##   PROVIDER_MODE=registry (default) -- plain `terraform`, real init from
##     the public registry (keyfactor-pub/keyfactor). This is what
##     `harness`/`harness-registry` use.
##   PROVIDER_MODE=dev -- TF_CLI_CONFIG_FILE=terraform/.terraformrc.dev
##     (GENERATED at make-parse time) with dev_overrides pointing at THIS
##     worktree's terraform/.provider-bin (never the shared ~/go/bin, so a run
##     cannot silently test another worktree's build). The provider is built
##     there in module mode (GOWORK=off GOFLAGS=-mod=readonly: the versions
##     pinned in go.mod, no vendor/ and no go.work); see demo-common.mk. This is
##     what `harness-dev` uses; each demo's `make build` runs first.
##     Dev mode fails closed: a missing binary stops the demo (target
##     `terraformrc`, which `init` and every `lifecycle` depend on), `init`
##     fails when terraform installs keyfactor-pub/keyfactor from the registry,
##     and the harness classifies a log containing that install as INVALID, not PASS.
##   PROVIDER_MODE=release PROVIDER_VERSION=<x.y.z[-rc.n]> -- the provider comes ONLY from the GitHub release
##     tag v<PROVIDER_VERSION> (for example an RC the registry does not carry); nothing is built, vendored or
##     taken from the registry. The release's zip, SHA256SUMS and signature are downloaded, the signature is
##     checked against the provider's signing key from the registry in a throwaway GNUPGHOME, the zip's sha256 is
##     checked, and the zip becomes a filesystem mirror under terraform/.provider-release/<version>/ (gitignored)
##     that a generated CLI config (no dev_overrides) lets keyfactor-pub/keyfactor be installed from and from
##     nowhere else. Each demo's `~> 2.9` is replaced by the exact version through a generated override file
##     (removed when the demo's lifecycle ends). After `terraform init` the installed provider must be exactly
##     that version, byte-identical to the verified zip's binary, with no dev_overrides, or the demo fails and the
##     harness classifies it INVALID. The release binary's dependencies are checked against its tag's go.mod/go.sum
##     (scripts/verify-published-deps.sh) before any demo starts (RELEASE_DEPS_CHECK=0 skips, loudly).
##     PROVIDER_VERSION is required in this mode and is an error in any other. harness/README.md ("Release mode").
##
## WHICH LAB: there is no default. Every target that talks to a lab needs KEYFACTOR_ENV_FILE=<env file>
## (`make harness-dev KEYFACTOR_ENV_FILE=~/.env_kfclab_kind`); without it they stop immediately. The env
## file is the single source of the lab's identity: besides KEYFACTOR_HOSTNAME and the OAuth credentials it
## declares KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT and KFCLAB_SPEC (template: lab-env.example). Before any
## terraform, harness/lab-preflight.sh checks the file declares them, that the kube context exists, and
## that Command and the kube API server resolve to the SAME host address (Command on 127.0.0.1 with kube
## on 10.0.0.25 stops the run). The resolved lab (label, Command host and version, kube server and
## context) is printed at the start and end of `make harness` and recorded in every demo's summary.json
## and results line. `make lab-preflight KEYFACTOR_ENV_FILE=...` runs just that check. It also makes one short
## unauthenticated GET of /Status/HealthCheck and stops with "lab unreachable" when nothing answers (a lab that is
## powered off passes the same-host check).
##
## KEEPING THE MACHINE AWAKE: `make harness`, harness/run.sh (`<demo>-run`) and every `<demo>-lifecycle` run under
## `caffeinate -i -s -m -w <pid>` when caffeinate exists (macOS), so the laptop does not sleep mid-run and reset the
## lab's connections. HARNESS_NO_CAFFEINATE=1 opts out. Every demo's summary.json records `keep_awake` and
## `system_sleep` (sleeps found in `pmset -g log` between start and end; "unknown" when not on macOS); `make harness`
## prints the same for the whole run. See harness/README.md.
##
## BATCHES: `make harness` runs the demos one at a time. When demos are run in parallel batches (3 at a time), some
## must not share a batch (they edit the same lab object, or load Command); harness/isolation.txt says which, and
## `make harness-batches` prints batches that respect it. with-lock.sh refuses (exit 75) a demo that would start
## next to a conflicting one.
##
## STATE BELONGS TO A LAB: a demo's Terraform state (terraform/<demo>/terraform.tfstate) is local to this worktree,
## not to a lab. Every step through a demo's LAB_ENV first runs harness/state-lab-guard.sh: the lab a state was
## created against is recorded next to it (terraform/<demo>/.harness-lab), and a run against another lab, or
## against state with no recorded lab (made before the marker existed), is REFUSED before terraform runs. That
## covers every lab-* step, `<demo>-lifecycle` (checked up front), `<demo>-cleanup`, `<demo>-run` and `make harness`
## (checked for every demo before the first one starts). Empty state is taken for the current lab; the marker is
## removed when a destroy empties the state. `make harness-state-status` shows what every demo's state belongs to,
## `make <demo>-claim-lab` records the current lab for state you have verified is on it, and
## HARNESS_ALLOW_LAB_MISMATCH=1 accepts a mismatch for ONE run. harness/README.md ("State belongs to a lab") has
## the details.
##
## Usage:
##   make harness              # PROVIDER_MODE=registry, all demos
##   make harness-registry     # explicit alias for the above
##   make harness-dev          # PROVIDER_MODE=dev, all demos (builds provider first)
##   make harness PROVIDER_MODE=release PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE=~/.env_<lab>
##                             # all demos against ONLY the verified GitHub release v2.10.0-rc.9 (also: make harness-release PROVIDER_VERSION=...)
##   make <demo>-lifecycle PROVIDER_MODE=release PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE=...
##   make release-provider-fetch PROVIDER_VERSION=2.10.0-rc.9        # download + verify + lay out the release (no lab, no terraform)
##   make release-provider-verify PROVIDER_VERSION=2.10.0-rc.9       # re-verify what was fetched, offline
##   make release-provider-deps-check PROVIDER_VERSION=2.10.0-rc.9   # its binary's deps vs the tag's go.mod/go.sum and commit
##   make release-clean-all                                          # remove release-mode leftovers from every demo directory
##   make lab-preflight       # which lab is KEYFACTOR_ENV_FILE, and is it answering? (checks only, creates nothing)
##   make harness-batches      # which demos may run at the same time? (no lab needed; harness/isolation.txt)
##   make harness-state-status # which lab does each demo's local state belong to? (read-only; fails on a mismatch)
##   make <demo>-claim-lab     # record KEYFACTOR_ENV_FILE's lab as the owner of <demo>'s existing state (after checking it is)
##   make application_demo-lifecycle
##   make store_container_demo-repro175   # demo-specific extra target, if defined
##   make harness-dev POST_IMPORT_STRICT=1   # post-import-check fails instead of reporting
##   make harness-classify-selftest          # classifier over synthetic logs (no lab)
##   make drift-check-selftest               # drift-check.sh over synthetic plan JSON (no lab)
##   make import-pairs-selftest              # import-pairs.sh (import-all loop) with a fake terraform (no lab)
##   make diag-grep-selftest                 # diag-grep.sh and the lab-update owner-role fallback on wrapped diagnostics (no lab)
##
## Drift checks (terraform/demo-common.mk, terraform/drift-check.sh): every demo's final `drift-check`
## is STRICT (fails on any planned change that is not a write-only attribute or documented known
## drift), and demos with a reconcile step run a report-only `post-import-check` between import-all
## and reconcile. Documented known drift lives in terraform/known-drift/ and <demo>/known-drift.txt;
## the harness CSV shows report-mode drift as `PASS (drift: N attrs)` (see harness/classify-log.sh).
##
## Quiet / agent-friendly (harness/README.md has the details):
##   make <demo>-run                # full log -> .harness-logs/, ~8-line summary on stdout
##   make harness-run               # same for every demo, plus a results table
##   make <demo>-cleanup            # destroy what this worktree's state still tracks
##   make harness-test              # offline tests of the parser/redactor/wrapper
##   DRIFT_FAIL=1 make <demo>-run   # status DRIFT (plan changes) exits 3 instead of 0

SHELL := /bin/bash
PROVIDER_MODE ?= registry
# PROVIDER_MODE=release: PROVIDER_VERSION and the RELEASE_* variables, and the checks of both (release-mode.mk)
include release-mode.mk

# RELEASE_DEPS_CHECK=0 skips the check of the release binary's dependencies against its tag's go.mod/go.sum
# (scripts/verify-published-deps.sh); the skip is announced, never silent.
RELEASE_DEPS_CHECK ?= 1
# Shell fragments (each ends with `;`) used by `harness` and by the per-demo lifecycle when no harness prepared the
# release: fetch + verify the release, then check its binary's dependencies. Failing closed: nothing starts.
RELEASE_FETCH_CMD = $(RELEASE_SH) fetch --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)" \
    || { echo "NOT RUN. The release provider $(PROVIDER_VERSION) could not be fetched and verified (see above), so nothing was started." >&2; exit 9; };
ifeq ($(RELEASE_DEPS_CHECK),0)
RELEASE_DEPS_CMD = rm -f "$(RELEASE_DIR)/deps-check.json"; echo "WARNING: RELEASE_DEPS_CHECK=0, so the release binary's dependencies were NOT checked against its tag's go.mod/go.sum.";
else
RELEASE_DEPS_CMD = $(RELEASE_SH) deps-check --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)" \
    || { echo "NOT RUN. The release binary's dependencies do not match its tag's go.mod/go.sum (see above), so nothing was started. RELEASE_DEPS_CHECK=0 skips this check." >&2; exit 10; };
endif
# per demo: the recipe fragment that removes that demo's generated override file (empty outside release mode)
ifeq ($(PROVIDER_MODE),release)
RELEASE_REMOVE_OVERRIDE = $(RELEASE_SH) override-remove --demo "$(CURDIR)/$(1)";
else
RELEASE_REMOVE_OVERRIDE =
endif
ifeq ($(PROVIDER_MODE),release)
# what `harness` does before the lab check, and the provider line of its closing summary
RELEASE_PREP    = $(RELEASE_FETCH_CMD) $(RELEASE_DEPS_CMD) export RELEASE_PROVIDER_PREPARED="$(PROVIDER_VERSION)";
RELEASE_SUMMARY = echo "Provider: release v$(PROVIDER_VERSION), ONLY from the GitHub release tag (zip sha256 $$($(RELEASE_SH) field zip_sha256 --version $(PROVIDER_VERSION) --root $(RELEASE_ROOT)), binary sha256 $$($(RELEASE_SH) field binary_sha256 --version $(PROVIDER_VERSION) --root $(RELEASE_ROOT)), signed by key $$($(RELEASE_SH) field signing_key_id --version $(PROVIDER_VERSION) --root $(RELEASE_ROOT)))"; \
                  echo "Provider dependencies: $$($(RELEASE_SH) deps-summary --version $(PROVIDER_VERSION) --root $(RELEASE_ROOT))";
else
RELEASE_PREP    =
RELEASE_SUMMARY =
endif
RESULTS_FILE  := $(CURDIR)/harness-results.txt
HARNESS_DIR   := $(CURDIR)/harness
# Kept out of recipe text on purpose: a recipe line that literally contains
# $(MAKE) is executed even under `make -n`; going through a variable keeps
# `make -n <demo>-run` / `-cleanup` truly dry.
HARNESS_MAKE  := $(MAKE)
SUFFIX        ?= _TF
# DRIFT_FAIL=1 turns status DRIFT (lifecycle green, but a `terraform plan`
# step showed changes not covered by the demo's drift-allowlist.txt) into a
# non-zero exit (3) for <demo>-run / harness. Default 0: DRIFT is reported
# loudly in the summary and the results table but does not fail the run.
DRIFT_FAIL    ?= 0
# 1 = `make harness` streams every demo's full output (as it always did);
# `make harness-run` sets 0 (log to file, compact summary per demo).
HARNESS_VERBOSE ?= 1

# Demos whose terraform state tracks SHARED lab objects (imported, not
# created) and which therefore must never be auto-destroyed on failure.
# Their own lab-destroy is already a SKIPPED no-op (prevent_destroy). Every
# other demo creates its resources with the demo's SUFFIX in its own local
# state, so destroying that state cleans up only what the demo made.
NO_CLEANUP_REASON_certificate_authority_demo := imports the shared lab CA (prevent_destroy); never destroyed by design
NO_CLEANUP_REASON_certificate_template_demo  := imports shared lab certificate templates; never destroyed by design

# ---------------------------------------------------------------------------
# All demos in the harness, in a stable, deliberate run order: cheap/fast
# read-mostly demos first, certificate-issuing and K8S-heavy demos last.
# ecc_pfx_debug and _state_archive_* are NOT part of the harness.
# ---------------------------------------------------------------------------
## security_identity_demo (keyfactor_identity) is a PERMANENT structural
## no-op against kfclab: the resource only supports Active Directory
## identities, and kfclab is Authentik-OAuth-only with no AD backend (see
## security_identity_demo/README.md for the exact HTTP 400 and the
## SKIP_LAB_AD default that makes its lifecycle print SKIPPED and exit 0).
## A green harness run therefore proves NOTHING about this resource's
## correctness -- `make testunit`'s TestUnitSecurityIdentity* suite in
## keyfactor/resource_keyfactor_security_identity_unit_test.go is the
## REQUIRED, non-optional substitute regression gate and MUST be green
## before any release. In particular:
##   TestUnitSecurityIdentityResource_CreateFailsOnRoleLookupError
##     (Create() silently dropping an unresolvable role instead of failing)
##   TestUnitSecurityIdentityResource_ResolveDeclaredSecurityRoleIdPathResolvesWithWarning
##     (numeric role IDs never resolving via the name-query lookup)
##   TestUnitSecurityIdentityResource_UpdateRejectsUnverifiedRoleNameMatch
##     (unescaped PQL role-name query allowing an unverified match through)
## These are unit tests against a mock server, not live-lab coverage --
## they are the best available regression gate for this specific resource,
## not equivalent to it.
DEMOS := \
	oauth_security_demo \
	pam_provider_type_demo \
	pam_provider_demo \
	security_role_demo \
	security_role_permissions_demo \
	security_identity_demo \
	template_role_binding_demo \
	certificate_authority_demo \
	certificate_template_demo \
	ca_schedule_demo \
	ca_dcom_demo \
	ca_ejbca_demo \
	application_demo \
	store_type_demo \
	store_container_demo \
	certificate_collection_demo \
	enrollment_pattern_demo \
	certificate_pfx_demo \
	certificate_csr_demo \
	k8s_orchestrator_demo \
	release_validation_demo

# ---------------------------------------------------------------------------
# Per-demo targets (generated for every demo in DEMOS):
#   <demo>-lifecycle  build (dev) + init + the demo's own `make lifecycle`, holding a
#                     cross-worktree per-demo lock (harness/with-lock.sh). If the
#                     lifecycle FAILS, <demo>-cleanup runs automatically and the
#                     ORIGINAL exit code is preserved.
#   <demo>-cleanup    destroy whatever this worktree's local state still tracks for
#                     the demo (harness/cleanup.sh). Safe to run by hand. Refuses (exit 1, nothing
#                     destroyed) when that state belongs to another lab.
#   <demo>-run        quiet wrapper: full log -> .harness-logs/, compact summary
#                     on stdout, summary JSON + harness-results.jsonl (harness/run.sh)
#   <demo>-claim-lab  record KEYFACTOR_ENV_FILE's lab as the owner of the demo's existing state
#                     (state-lab-guard.sh claim); only after checking the state really is on that lab
# ---------------------------------------------------------------------------
define DEMO_TARGET
.PHONY: $(1)-lifecycle $(1)-lifecycle-body $(1)-cleanup $(1)-run $(1)-claim-lab
$(1)-lifecycle:
	@$(HARNESS_DIR)/keep-awake.sh $(HARNESS_DIR)/with-lock.sh $(1) $(MAKE) $(1)-lifecycle-body PROVIDER_MODE=$(PROVIDER_MODE)

$(1)-lifecycle-body:
	@echo "=============================================================="
	@echo "==> $(1) (PROVIDER_MODE=$(PROVIDER_MODE))"
	@echo "=============================================================="
	@$(MAKE) -C $(1) lab-state-scan
	@$(MAKE) -C $(1) lab-env-check
	@if [ "$(PROVIDER_MODE)" = "dev" ]; then $(MAKE) -C $(1) build; fi
	@if [ "$(PROVIDER_MODE)" = "release" ]; then \
	   if [ "$$$$RELEASE_PROVIDER_PREPARED" = "$(PROVIDER_VERSION)" ]; then $(RELEASE_SH) verify --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)" || exit 1; \
	   else $(RELEASE_FETCH_CMD) $(RELEASE_DEPS_CMD) fi; \
	 fi
	$(MAKE) -C $(1) init PROVIDER_MODE=$(PROVIDER_MODE) || { rc=$$$$?; $(call RELEASE_REMOVE_OVERRIDE,$(1)) exit $$$$rc; }
	@$(MAKE) -C $(1) lifecycle PROVIDER_MODE=$(PROVIDER_MODE); rc=$$$$?; \
	 if [ $$$$rc -ne 0 ]; then \
	   echo "==> $(1): lifecycle FAILED (exit $$$$rc); cleaning up whatever this worktree state still tracks"; \
	   $(MAKE) $(1)-cleanup PROVIDER_MODE=$(PROVIDER_MODE); crc=$$$$?; \
	   echo "==> $(1): cleanup exit $$$$crc; propagating the lifecycle exit code $$$$rc"; \
	 fi; \
	 chmod -f 600 $(1)/tf_state.json $(1)/terraform.tfstate* 2>/dev/null; \
	 $(call RELEASE_REMOVE_OVERRIDE,$(1)) \
	 exit $$$$rc

$(1)-cleanup:
	@HARNESS_NO_CLEANUP_REASON='$(NO_CLEANUP_REASON_$(1))' $(HARNESS_DIR)/cleanup.sh $(1) '$(HARNESS_MAKE)' $(PROVIDER_MODE); rc=$$$$?; \
	 $(call RELEASE_REMOVE_OVERRIDE,$(1)) \
	 exit $$$$rc

$(1)-run:
	@HARNESS_MODE=$(PROVIDER_MODE) HARNESS_PROVIDER_VERSION='$(PROVIDER_VERSION)' HARNESS_SUFFIX='$(SUFFIX)' HARNESS_MAKE='$(HARNESS_MAKE)' DRIFT_FAIL=$(DRIFT_FAIL) $(HARNESS_DIR)/run.sh $(1)

$(1)-claim-lab:
	@$(MAKE) -C $(1) lab-state-claim
endef
$(foreach demo,$(DEMOS),$(eval $(call DEMO_TARGET,$(demo))))

# ---------------------------------------------------------------------------
# Aggregate harness: run every demo's lifecycle, continue past failures,
# record PASS/FAIL/SKIP/INVALID/... per demo, print + write a summary table.
#
# Each demo goes through harness/run.sh, which tees the demo's output into
# .harness-logs/<demo>-<ts>.log AS IT RUNS (so a killed run keeps its output),
# traps INT/TERM and still records a result line (status INTERRUPTED), and
# appends to harness-results.txt (this CSV, same format as before, with the
# new statuses INTERRUPTED / AUTH_PREFLIGHT_FAIL / DRIFT) and to
# harness-results.jsonl (one JSON object per run).
#
# A demo counts as SKIP when its own lifecycle target printed a line
# starting with "SKIPPED:" (the convention used by security_identity_demo,
# ca_dcom_demo, ca_ejbca_demo, pam_provider_demo, certificate_authority_demo,
# and certificate_template_demo for lab/credential preconditions that
# aren't met) AND exited 0. A nonzero exit with no SKIPPED marker is a FAIL.
#
# A demo counts as INVALID, whatever its exit code, when PROVIDER_MODE=dev and
# its log shows terraform installing keyfactor-pub/keyfactor from the registry
# ("Installing keyfactor-pub/keyfactor"): that run exercised the published
# provider, not this checkout's build, so a PASS (or a FAIL) says nothing about
# the code under test. INVALID fails the harness like FAIL does.
#
# The classification lives in harness/classify-log.sh (CLASSIFY_LOG sources it)
# so `harness` (through harness/run.sh) and the `harness-classify-selftest`
# target run the same code. It reads the shell variables mode (dev|registry),
# logfile and exit_code and sets status and detail (no commas: it goes into a CSV).
#
# Drift. drift-check.sh (demo-common.mk's drift checks) prints one line per
# check at the start of a line:
#   DRIFT: <N> attrs not allowlisted (check=... mode=... known=<K> ...)
# classify-log.sh sums N and K over the demo's log. Strict checks fail the demo
# when N > 0, so a PASS with N > 0 can only come from report-mode checks
# (post-import-check) and is shown as `PASS (drift: N attrs)`: the demo
# passed, but the post-import plan listed N attributes that are neither
# write-only nor documented known drift. K counts documented known-drift
# hits (KNOWN-DRIFT lines) and goes in the detail column, so a known gap is
# visible without changing the status. A FAIL gets "; drift: N attrs" when
# its log shows N > 0.
#
# Status DRIFT (harness/run.sh's own): lifecycle exited 0 but a `terraform plan`
# step in the log showed changes that the demo's drift-allowlist.txt does not
# cover; it only fails the harness when DRIFT_FAIL=1. It is found by scraping plan
# text, so it applies to a log with NO drift-check.sh verdict line: where
# drift-check.sh ran, its verdicts decide (plan text also lists the write-only
# attributes drift-check.sh ignores). HARNESS_DRIFT_SCRAPE=plan-text scrapes plan
# text even where verdict lines exist (see harness/README.md).
#
# A drift-check.sh STRICT failure is never a PASS: the strict check fails the
# lifecycle (FAIL), and a log with a strict `DRIFT: N attrs` line (N > 0) whose
# lifecycle exited 0 anyway is classified FAIL by harness/classify-log.sh.
# ---------------------------------------------------------------------------
# CLASSIFY_LOG: shell fragment (a recipe line may follow it with `;`) that classifies a demo log.
# Sources harness/classify-log.sh, which reads $$mode, $$logfile, $$exit_code and sets $$status/$$detail.
CLASSIFY_LOG = . $(HARNESS_DIR)/classify-log.sh

## lab-preflight: Check that KEYFACTOR_ENV_FILE names ONE consistent lab (env file declares its identity; Command and kube resolve to the same host), that the lab answers (HealthCheck), and print it
lab-preflight:
	@$(HARNESS_DIR)/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --with-version --check-health

## harness-batches: Print the demos in batches of up to BATCH_SIZE (default 3) that may run at the same time:
## DEMOS order kept, none of harness/isolation.txt's conflicts (exclusive demos alone; demos of one group apart).
## No lab needed. BATCH_FILL=1 packs tighter (a later demo may fill an earlier batch's free slot); BATCH=<n>
## prints only batch n's demos, on one line, for scripts.
BATCH_SIZE ?= 3
BATCH_FILL ?= 0
BATCH      ?=
harness-batches:
	@$(HARNESS_DIR)/plan-batches.sh --size $(BATCH_SIZE) $(if $(filter 1,$(BATCH_FILL)),--fill) $(if $(BATCH),--batch $(BATCH)) -- $(DEMOS)

# STATE_GUARD_ARGS: the arguments that point state-lab-guard.sh at every demo's directory, for the lab KEYFACTOR_ENV_FILE names.
# Demo state is local to this worktree and bound to the lab it was created against (see the header).
STATE_GUARD_ARGS = --env-file "$(KEYFACTOR_ENV_FILE)" $(foreach d,$(DEMOS),--dir "$(CURDIR)/$(d)")

# harness: the lab is checked ONCE up front (fail closed, exit 6, before the results file is touched
# and before any demo starts); the Command version it read is handed to every run.sh through
# LABPF_COMMAND_VERSION so the 21 demos do not each ask the API again. run.sh checks again, statically,
# and records the identity in each demo's summary.json. Then every demo's local Terraform state is checked
# against that lab (exit 7, nothing started): a leftover state of another lab is found now, not after hours.
harness:
	@$(RELEASE_PREP) LABID=$$(mktemp "$${TMPDIR:-/tmp}/harness-lab.XXXXXX"); trap 'rm -f "$$LABID"' EXIT; \
	 $(HARNESS_DIR)/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --with-version --check-health --json "$$LABID" \
	   || { echo "harness: NOT RUN. The lab check above failed, so nothing was started." >&2; exit 6; }; \
	 export LABPF_COMMAND_VERSION=$$(jq -r '.command_version // empty' "$$LABID"); \
	 $(HARNESS_DIR)/state-lab-guard.sh scan $(STATE_GUARD_ARGS) \
	   || { echo "harness: NOT RUN. Some demo's local Terraform state does not belong to this lab (see above), so nothing was started." >&2; exit 7; }; \
	 . $(HARNESS_DIR)/lib/awake.sh; harness_keep_awake $$$$; h_t0=$$(date +%s); \
	 echo "demo,status,detail" > $(RESULTS_FILE); \
	 overall_fail=0; mode=$(PROVIDER_MODE); \
	for demo in $(DEMOS); do \
	  if [ "$(HARNESS_VERBOSE)" = "1" ]; then \
	    echo "=============================================================="; \
	    echo "==> $$demo (PROVIDER_MODE=$(PROVIDER_MODE))"; \
	    echo "=============================================================="; \
	  fi; \
	  HARNESS_VERBOSE=$(HARNESS_VERBOSE) HARNESS_RESULTS_TXT=$(RESULTS_FILE) \
	    HARNESS_MODE=$(PROVIDER_MODE) HARNESS_PROVIDER_VERSION='$(PROVIDER_VERSION)' HARNESS_SUFFIX='$(SUFFIX)' HARNESS_MAKE='$(HARNESS_MAKE)' \
	    DRIFT_FAIL=$(DRIFT_FAIL) $(HARNESS_DIR)/run.sh $$demo || overall_fail=1; \
	done; \
	echo; \
	echo "=============================================================="; \
	echo "Harness summary (also written to $(RESULTS_FILE)):"; \
	echo "Lab: $$(jq -r '"\(.label): command=\(.command_host) version=\(.command_version // "unknown"), kube=\(.kube_server) context=\(.kube_context)"' "$$LABID")"; \
	$(RELEASE_SUMMARY) \
	echo "Keep-awake: $$HARNESS_AWAKE_MODE; $$($(HARNESS_DIR)/sleep-check.sh --text $$h_t0 $$(date +%s))"; \
	echo "=============================================================="; \
	column -s, -t $(RESULTS_FILE); \
	if grep -q ',DRIFT,' $(RESULTS_FILE); then \
	  echo "NOTE: DRIFT = lifecycle passed but a plan step showed unexpected changes (DRIFT_FAIL=$(DRIFT_FAIL))."; \
	fi; \
	exit $$overall_fail

## harness-state-status: Which lab does each demo's local Terraform state belong to, judged against the lab KEYFACTOR_ENV_FILE
## names? One line per demo (ok / empty / MISMATCH / UNMARKED), read-only; exits 7 (mismatch) or 8 (no lab recorded) when a
## demo's state may not be used with this lab. Run it before a harness run on a worktree that has been used before.
harness-state-status:
	@$(HARNESS_DIR)/state-lab-guard.sh scan $(STATE_GUARD_ARGS) --verbose

## harness-registry: Explicit alias for `harness` with PROVIDER_MODE=registry
harness-registry:
	$(MAKE) harness PROVIDER_MODE=registry

## harness-dev: Run the harness against a locally-built dev provider binary
harness-dev:
	$(MAKE) harness PROVIDER_MODE=dev

## harness-release: Run the harness against ONLY the GitHub release v$(PROVIDER_VERSION) (PROVIDER_VERSION=<x.y.z[-rc.n]> required): fetched, signature- and checksum-verified, installed from a filesystem mirror, nothing built or vendored
harness-release:
	$(MAKE) harness PROVIDER_MODE=release

## release-provider-fetch: Download GitHub release v$(PROVIDER_VERSION) for this host (zip + SHA256SUMS + signature), verify the signature against the registry's signing key in a throwaway GNUPGHOME and the zip's sha256, and lay it out as a filesystem mirror + CLI config under terraform/.provider-release/<version>/. No lab, no terraform needed
release-provider-fetch:
	@$(if $(strip $(PROVIDER_VERSION)),,echo "release-provider-fetch: PROVIDER_VERSION=<x.y.z[-rc.n]> is required" >&2; exit 2;) $(RELEASE_SH) fetch --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)"

## release-provider-verify: Re-verify what release-provider-fetch laid out (signature, zip, binary, CLI config), offline
release-provider-verify:
	@$(if $(strip $(PROVIDER_VERSION)),,echo "release-provider-verify: PROVIDER_VERSION=<x.y.z[-rc.n]> is required" >&2; exit 2;) $(RELEASE_SH) verify --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)"

## release-provider-deps-check: Check the fetched release binary's dependencies against go.mod/go.sum and the commit of its TAG (scripts/verify-published-deps.sh): every dep h1-summed and matching, no replace, built from the tag's commit. Needs git + go + network to github.com
release-provider-deps-check:
	@$(if $(strip $(PROVIDER_VERSION)),,echo "release-provider-deps-check: PROVIDER_VERSION=<x.y.z[-rc.n]> is required" >&2; exit 2;) $(RELEASE_SH) deps-check --version "$(PROVIDER_VERSION)" --root "$(RELEASE_ROOT)"

## release-clean-all: Remove what PROVIDER_MODE=release left in every demo directory (override file, keyfactor lock entry and installed copy)
release-clean-all:
	@for d in $(DEMOS); do $(RELEASE_SH) clean --demo "$(CURDIR)/$$d"; done

## harness-run: Same as `harness` but quiet: per demo only the compact summary
## reaches stdout (full logs in .harness-logs/), then the results table.
harness-run:
	$(MAKE) harness HARNESS_VERBOSE=0

## harness-test: Offline tests (no lab, no network) of the log parser, secret
## redactor, run wrapper, lock and cleanup logic against recorded fixtures.
harness-test:
	@$(HARNESS_DIR)/test.sh

## harness-tighten-perms: chmod 600/700 every state/plan/secret-bearing artifact
## under terraform/ (tfstate*, tf_state.json, *.tfplan, .harness-logs). New runs
## already create them owner-only (umask 077); this fixes leftovers.
harness-tighten-perms:
	@find . \( -name 'terraform.tfstate*' -o -name 'tf_state.json' -o -name '*.tfplan' -o -name 'tfplan*' -o -name '.env' -o -name 'sa-context.json' -o -name '*.pfx' -o -name 'harness-results*' \) -type f -exec chmod 600 {} + ; \
	 if [ -d .harness-logs ]; then chmod 700 .harness-logs; find .harness-logs -type f -exec chmod 600 {} + ; fi; \
	 echo "tightened state/plan/secret artifacts under $(CURDIR)"

## harness-classify-selftest: Run the harness classifier over synthetic logs (no lab, no terraform); exits non-zero on a wrong classification
harness-classify-selftest:
	@logfile=$$(mktemp "$${TMPDIR:-/tmp}/classify-selftest.XXXXXX"); trap 'rm -f "$$logfile"' EXIT; bad=0; \
	check() { mode=$$1; exit_code=$$2; want=$$3; printf '%b' "$$4" > "$$logfile"; wantdetail=$$5; \
	  $(CLASSIFY_LOG); \
	  if [ "$$status" = "$$want" ] && { [ -z "$$wantdetail" ] || [ "$$detail" = "$$wantdetail" ]; }; then echo "ok   mode=$$mode exit=$$exit_code -> $$status | $$detail"; \
	  else echo "BAD  mode=$$mode exit=$$exit_code -> $$status | $$detail (want $$want | $$wantdetail)"; bad=1; fi; }; \
	INST='Initializing provider plugins...\n- Installing keyfactor-pub/keyfactor v2.9.2...\n- Installed keyfactor-pub/keyfactor v2.9.2\n'; \
	DEVOK='Warning: Provider development overrides are in effect\n'; \
	check dev      0 INVALID "$$INST"; \
	check dev      1 INVALID "$$INST"; \
	check dev      0 INVALID "$$INST""SKIPPED: x\n"; \
	check registry 0 PASS    "$$INST"; \
	check dev      0 PASS    "$$DEVOK"; \
	check dev      0 SKIP    "$$DEVOK""SKIPPED: needs a thing, really\n"; \
	check dev      2 FAIL    "$$DEVOK"; \
	check dev      0 PASS    "- Installing hashicorp/tls v4.0.0\n"; \
	D0='DRIFT: 0 attrs not allowlisted (check=drift-check mode=strict known=0 allowlisted=2 structural=0)\n'; \
	DK='DRIFT: 0 attrs not allowlisted (check=post-import mode=report known=7 allowlisted=1 structural=0)\n'; \
	DR='DRIFT: 3 attrs not allowlisted (check=post-import mode=report known=2 allowlisted=1 structural=0)\n'; \
	DR2='DRIFT: 2 attrs not allowlisted (check=post-import mode=report known=0 allowlisted=0 structural=1)\n'; \
	DS='DRIFT: 4 attrs not allowlisted (check=drift-check mode=strict known=1 allowlisted=0 structural=0)\n'; \
	DRD='report-mode drift not allowlisted; see the DRIFT-ATTR lines in the demo log'; \
	check dev      0 PASS                     "$$DEVOK""$$D0"                          ""; \
	check dev      0 PASS                     "$$DEVOK""$$DK""$$D0"                    "known-drift: 7 attrs"; \
	check dev      0 "PASS (drift: 3 attrs)"  "$$DEVOK""$$DR""$$D0"                    "$$DRD; known-drift: 2 attrs"; \
	check registry 0 "PASS (drift: 5 attrs)"  "$$DR""$$DR2""$$D0"                      "$$DRD; known-drift: 2 attrs"; \
	check dev      1 FAIL                     "$$DEVOK""$$DS"                          "exit 1; drift: 4 attrs"; \
	check dev      0 FAIL                     "$$DEVOK""$$DS"                          "strict drift-check reported 4 attrs but the lifecycle exited 0; never a PASS"; \
	check dev      0 FAIL                     "$$DEVOK""$$DS""SKIPPED: x\n"            "strict drift-check reported 4 attrs but the lifecycle exited 0; never a PASS"; \
	check dev      1 FAIL                     "$$DEVOK""$$D0"                          "exit 1"; \
	check dev      0 INVALID                  "$$INST""$$DR"                           ""; \
	check dev      0 SKIP                     "$$DEVOK""SKIPPED: nothing to do\n""$$DR" "SKIPPED: nothing to do"; \
	release_version=2.10.0-rc.9; \
	RELINST='- Installing keyfactor-pub/keyfactor v2.10.0-rc.9...\n- Installed keyfactor-pub/keyfactor v2.10.0-rc.9 (unauthenticated)\n'; \
	RELOK='HARNESS-RELEASE-PROVIDER: ok version=2.10.0-rc.9 source=filesystem-mirror zip_sha256=aa binary_sha256=bb installed=/x/terraform-provider-keyfactor\n'; \
	check release  0 PASS                     "$$RELINST""$$RELOK"; \
	check release  0 SKIP                     "$$RELINST""$$RELOK""SKIPPED: nothing to do\n"; \
	check release  0 INVALID                  "$$RELINST"                                  "release mode but the log has no verified-release line for v2.10.0-rc.9; the provider used is unproven"; \
	check release  0 INVALID                  ""                                           "release mode but the log has no verified-release line for v2.10.0-rc.9; the provider used is unproven"; \
	check release  1 FAIL                     "$$RELINST"                                  "exit 1"; \
	check release  1 INVALID                  '- Installing keyfactor-pub/keyfactor v2.9.2...\n' "release mode but terraform installed keyfactor-pub/keyfactor v2.9.2 instead of v2.10.0-rc.9"; \
	check release  0 INVALID                  "$$RELINST""$$RELOK"'- Installing keyfactor-pub/keyfactor v2.9.2...\n' ""; \
	check release  0 INVALID                  "$$RELINST""$$RELOK"'Warning: Provider development overrides are in effect\n' "release mode but a dev_overrides CLI config was in effect; not the verified release"; \
	check release  2 INVALID                  'HARNESS-RELEASE-PROVIDER-INVALID: version=2.10.0-rc.9 the installed provider binary is not the verified one\n' "version=2.10.0-rc.9 the installed provider binary is not the verified one"; \
	check release  0 FAIL                     "$$RELINST""$$RELOK""$$DS"                   "strict drift-check reported 4 attrs but the lifecycle exited 0; never a PASS"; \
	check registry 0 PASS                     "$$RELINST"; \
	check dev      0 PASS                     "$$DEVOK""    DRIFT: 9 attrs not allowlisted\nrecipe: echo DRIFT: 9 attrs\n" ""; \
	check dev      0 PASS                     "$$DEVOK""DRIFT: x attrs\nDRIFT-ATTR a.b (changed)\nKNOWN-DRIFT t.a (UNFILED:x) at a\n" ""; \
	exit $$bad

## drift-check-selftest: Run drift-check.sh over the synthetic plan fixtures in drift-check-fixtures/ (no lab, no terraform); exits non-zero on a wrong result
drift-check-selftest:
	@$(CURDIR)/drift-check-selftest.sh

## import-pairs-selftest: Run import-pairs.sh (the state rm + re-import loop of the demos' import-all targets) against a fake terraform (no lab, no network); exits non-zero on a wrong result
import-pairs-selftest:
	@$(CURDIR)/import-pairs-selftest.sh

## diag-grep-selftest: Run diag-grep.sh (how the demo recipes recognise a phrase in captured terraform output, however terraform wrapped it) over wrapped and boxed diagnostics, and the real enrollment_pattern_demo lab-update recipe against a wrapped owner-role refusal (no lab, no terraform, no network); exits non-zero when any case is wrong
diag-grep-selftest:
	@$(CURDIR)/diag-grep-selftest.sh

.PHONY: release-provider-fetch release-provider-verify release-provider-deps-check release-clean-all harness-release lab-preflight harness-state-status harness-batches harness harness-registry harness-dev harness-run harness-test harness-tighten-perms harness-classify-selftest drift-check-selftest import-pairs-selftest diag-grep-selftest
