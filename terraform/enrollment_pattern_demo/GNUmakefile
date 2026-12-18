## enrollment_pattern_demo/GNUmakefile
##
## Demonstrates end-to-end lifecycle of the keyfactor_enrollment_pattern
## resource (plus its data source gap-fill):
##   build → init → validate → plan → apply → import → reconcile → drift-check → destroy
##
## Usage:
##   cd terraform/enrollment_pattern_demo
##   make build              # compile + install the provider locally
##   make init               # terraform init
##   make all                # run the full workflow
##   make SUFFIX=_MYORG all  # run with a custom name suffix

# Role set as the pattern's default certificate owner (policies.default_certificate_owner_role_id): OWNER_ROLE,
# exported to every lab target as TF_VAR_owner_role_name (variables.tf has the same default for a bare terraform run).
# It is Administrator, NOT InstanceAdmin: on Command 26 (the kind lab) InstanceAdmin has certificate ownership
# disabled and the pattern is rejected ("0xA011000F: Role has Certificate Ownership disabled"); on 25.5.1 both work.
#
# Which roles may own certificates cannot be looked up. A role in the Command API (v1 and v2 swagger, every recorded
# response, the 25.5.1 lab snapshot) carries Id, Name, Description, EmailAddress, Enabled, Valid, Private, Immutable,
# PermissionSetId, Identities/Claims and Permissions, and nothing about ownership; InstanceAdmin and Administrator
# are indistinguishable on 25.5.1. So the demo uses the built-in Administrator role, checks that it exists and is
# enabled and valid (lab-owner-role-check, read-only, by name), and lets Command have the last word.
OWNER_ROLE ?= Administrator
LAB_ENV_EXTRA_EXPORTS = TF_VAR_owner_role_name="$(OWNER_ROLE)"

# The role lab-update switches the default certificate owner to, to exercise the in-place owner change (finding F4).
# It must be a role the lab lets own certificates, which the API cannot tell us in advance, so lab-update tries it:
# if Command answers "Certificate Ownership disabled" it warns loudly and applies the rest of the update with the
# owner unchanged (the owner change is then NOT exercised on that lab). OWNER_ROLE_ALT= (empty) skips the owner
# change without trying; OWNER_ROLE_ALT=<another role> picks a different one.
# On Command 26 a role can own certificates only when its "Enable Certificate Ownership" setting is on, which the
# provider cannot set yet (see "Known limitations (Command 26)" in CHANGELOG.md).
OWNER_ROLE_ALT ?= InstanceAdmin

include ../demo-common.mk

# Default role name for the binding import. Override with ROLE=<name> on the
# command line (matches var.binding_role_name default).
ROLE ?= Administrator

# Drift checks: macros in ../demo-common.mk, rules in ../drift-check.sh
DRIFT_PLAN_ARGS   = -var="suffix=$(SUFFIX)"

# ---------------------------------------------------------------------------
# Terraform lifecycle
# ---------------------------------------------------------------------------

## plan: Show the execution plan
plan:
	$(UNSET_BASIC) $(TF) plan -var="suffix=$(SUFFIX)"

## apply: Create the enrollment pattern resource
apply:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## import-all: Remove the managed resources from state then re-import them (the pattern by numeric ID, the
##   spare role by name, the role binding by its composite key patternName//roleName).
##   Fails (nonzero) if the state export fails, nothing is found to import, a state rm fails or any
##   import fails; every resource is still attempted. See ../import-pairs.sh.
import-all:
	@echo "==> Capturing state..."
	$(UNSET_BASIC) $(TF) show -json > tf_state.json
	python3 ../_export_ids.py keyfactor_enrollment_pattern
	@$(UNSET_BASIC) ../import-pairs.sh --type keyfactor_enrollment_pattern --import-arg '-var=suffix=$(SUFFIX)' -- $(TF)
	@echo "==> Re-importing the spare role by name..."
	python3 ../_export_ids.py keyfactor_role name
	@$(UNSET_BASIC) ../import-pairs.sh --type keyfactor_role --import-arg '-var=suffix=$(SUFFIX)' -- $(TF)
	@echo "==> Removing role binding from state..."
	$(UNSET_BASIC) $(TF) state rm "keyfactor_enrollment_pattern_role_binding.demo" 2>&1 | grep -E "Removed|no state" || true
	@echo "==> Re-importing role binding by composite key (patternName//roleName)..."
	@PATTERN_NAME="Demo Pattern$(SUFFIX)"; \
	 ROLE_NAME="$(ROLE)"; \
	 COMPOSITE_ID="$${PATTERN_NAME}//$${ROLE_NAME}"; \
	 result=$$($(UNSET_BASIC) $(TF) import -var="suffix=$(SUFFIX)" "keyfactor_enrollment_pattern_role_binding.demo" "$${COMPOSITE_ID}" 2>&1); \
	 if echo "$$result" | grep -q "Import successful"; then \
	   echo "OK: role_binding.demo (ID=$${COMPOSITE_ID})"; \
	 else \
	   echo "FAIL: role_binding.demo (ID=$${COMPOSITE_ID})"; \
	   echo "$$result" | tail -3; \
	   exit 1; \
	 fi

## reconcile: Apply after import to settle any remaining Computed-only
## fields. This step is typically a no-op ("No changes") immediately after
## import, since GetById populates all Computed fields on import itself.
reconcile:
	$(UNSET_BASIC) $(TF) apply -auto-approve -var="suffix=$(SUFFIX)"

## drift-check: Final check, STRICT: plan -out + drift-check.sh; fails on anything that is not a write-only attribute or documented known drift
drift-check:
	$(drift_check_strict)

## destroy: Destroy the managed enrollment pattern resource
destroy:
	$(UNSET_BASIC) $(TF) destroy -auto-approve -var="suffix=$(SUFFIX)"

## clean: Remove generated files
clean:
	rm -f .race_plan.txt tf_state.json _import_pairs.txt terraform.tfstate terraform.tfstate.backup

# ---------------------------------------------------------------------------
# Combined workflows
# ---------------------------------------------------------------------------

## all: Full workflow: build, init, validate, plan, apply, import-all, post-import-check, reconcile, drift-check, destroy
all: build init validate plan apply import-all post-import-check reconcile drift-check destroy

## demo-no-destroy: Run workflow without final destroy (leaves resources on server)
demo-no-destroy: build init validate plan apply import-all post-import-check reconcile drift-check

# ---------------------------------------------------------------------------
# Lab convenience targets (source KEYFACTOR_ENV_FILE automatically)
# ---------------------------------------------------------------------------

## lab-plan: Plan using lab credentials
lab-plan:
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

## lab-apply: Apply using lab credentials
lab-apply:
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

## lab-owner-role-check: Read-only. Check, by name through the Command API, that OWNER_ROLE exists and is enabled and
## valid, before anything is created. It cannot check that the role may own certificates (no API field says so; see
## the comment on OWNER_ROLE): Command rejects an owner role with ownership disabled at create.
lab-owner-role-check:
	@$(LAB_ENV) $(LAB_RESOLVE) role "$(OWNER_ROLE)" --field Id > /dev/null \
	 && echo "    owner role: '$(OWNER_ROLE)' exists and is usable (whether it may own certificates is only known to Command)"

## lab-update: Apply with an updated description AND changed driver
## attributes (the bound role, certificate_authority_ids,
## policies.default_certificate_owner_role_id) to verify the in-place
## update path -- full-review Phase 1 required tests, item 3: this demo
## previously never touched these fields, which is why the mirror-pinning
## bugs (F2/F4) shipped undetected despite a green harness. Plan after each
## apply should show "No changes".
##
## Note: associated_role_name is intentionally NOT varied here -- the
## enrollment_pattern resource has lifecycle.ignore_changes =
## [associated_role_names], so changes to that variable have no effect
## after initial create. Switching the bound role (binding_use_spare_role) exercises the
## role_binding resource's update path instead.
##
## The updated binding role is the demo's own spare role (keyfactor_role.spare,
## created by the first apply and destroyed with the demo), NOT the bootstrap
## role: the bootstrap role is the pattern's only role at this point, and
## destroying a binding for the last remaining role is rejected by Command
## ("Enrollment Pattern needs to have at least one associated role").
##
## The owner role's refusal is recognised with $(DIAG_GREP), which reads the captured output as one line: Terraform
## wraps long diagnostics, so the message arrives as "...Certificate Ownership" / "disabled." on two lines and a plain
## grep for the phrase misses it (the fallback below then never ran and the step failed on the kind lab).
## DIAG_GREP also drops the ANSI colour escapes terraform prints when it is not run with -no-color (the boxed, coloured
## text has escapes between the words); the apply here is run with -no-color anyway (TF_CLI_ARGS_apply), since its
## output is captured to a file and read as text.
## `make diag-grep-selftest` (in terraform/) runs this recipe against such a diagnostic.
lab-update:
	@echo "==> Step 1: update description + driver attributes (in-place update)..."
	@OWNER="$(OWNER_ROLE_ALT)"; [ -n "$$OWNER" ] || OWNER="$(OWNER_ROLE)"; \
	 step() { $(LAB_ENV) TF_VAR_description_override="Updated by harness" \
	   TF_VAR_binding_use_spare_role=true TF_VAR_owner_role_name="$$OWNER" TF_CLI_ARGS_apply="$${TF_CLI_ARGS_apply:+$$TF_CLI_ARGS_apply }-no-color" \
	   TF_VAR_ca_name="OpenBao Root CA" $(MAKE) $$1 SUFFIX=$(SUFFIX); }; \
	 OUT=$$(mktemp "$${TMPDIR:-/tmp}/ep-update.XXXXXX"); trap 'rm -f "$$OUT"' EXIT; \
	 echo "    default certificate owner role: $(OWNER_ROLE) -> $$OWNER"; \
	 if step apply > "$$OUT" 2>&1; then cat "$$OUT"; \
	 elif [ "$$OWNER" != "$(OWNER_ROLE)" ] && $(DIAG_GREP) 'Certificate Ownership disabled' "$$OUT"; then \
	   cat "$$OUT"; \
	   echo "WARNING: '$$OWNER' cannot own certificates on this lab (Command: Role has Certificate Ownership disabled), and no API field says so beforehand."; \
	   echo "WARNING: applying the rest of the update with the owner unchanged ($(OWNER_ROLE)); the in-place owner change is NOT exercised on this lab. OWNER_ROLE_ALT=<role> picks another."; \
	   OWNER="$(OWNER_ROLE)"; step apply || exit 1; \
	 else cat "$$OUT"; exit 1; fi; \
	 step plan
	@echo "==> Step 2: revert to defaults..."
	$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)
	$(LAB_ENV) $(MAKE) plan SUFFIX=$(SUFFIX)

## lab-import-all: Import all resources using lab credentials
## Pass ROLE=<role_name> to override the role name used for the composite binding key.
lab-import-all:
	$(LAB_ENV) $(MAKE) import-all SUFFIX=$(SUFFIX) ROLE=$(ROLE)

## lab-reconcile: Re-apply after import to settle any remaining Computed-only
## fields (see reconcile's comment above -- typically a no-op now)
lab-reconcile:
	$(LAB_ENV) $(MAKE) reconcile SUFFIX=$(SUFFIX)

## lab-post-import-check: Post-import check (report mode; POST_IMPORT_STRICT=1 fails) using lab credentials
lab-post-import-check:
	$(LAB_ENV) $(MAKE) post-import-check SUFFIX=$(SUFFIX)

## lab-drift-check: Drift-check using lab credentials
lab-drift-check:
	$(LAB_ENV) $(MAKE) drift-check SUFFIX=$(SUFFIX)

## lab-destroy: Destroy the managed enrollment pattern using lab credentials
lab-destroy:
	$(LAB_ENV) $(MAKE) destroy SUFFIX=$(SUFFIX)
	@$(LAB_STATE_RELEASE)

## lab-ignore-changes-race: PR #219 finding #4 regression scenario. Pattern with
## lifecycle.ignore_changes = [associated_role_names] + two role bindings; in ONE
## apply destroy the second binding AND change the pattern description, then
## assert via the Command API that the removed role stays removed (the pattern's
## update PUT must send the server's current roles, not the refresh-time plan's)
## and that the other roles survive. Terraform does not order a binding destroy
## against the pattern's update, so this only exercises the stale-PUT window when
## the destroy happens to land first; the deterministic proof is the Go unit test
## TestUnitEnrollmentPatternUpdateIgnoreChangesDoesNotResurrectRemovedRole.
## The second role is the demo's own spare role (keyfactor_role.spare); nothing is looked up in the lab.
lab-ignore-changes-race:
	@echo "==> [1/5] second binding role: the demo's own spare role (keyfactor_role.spare)"
	@echo "==> [2/5] apply with both bindings present..."
	@$(LAB_ENV) TF_VAR_second_binding_use_spare_role=true $(MAKE) apply SUFFIX=$(SUFFIX)
	@echo "==> [3/5] one apply: destroy second binding + change pattern description..."
	@$(LAB_ENV) TF_VAR_description_override="ignore-changes race scenario" $(MAKE) apply SUFFIX=$(SUFFIX)
	@echo "==> [4/5] assert via API: removed role stays removed, other roles survive..."
	@$(LAB_ENV) \
	 PID=$$($(TF) output -raw pattern_id) && \
	 RACE_ROLE=$$($(TF) output -raw spare_role_name) && \
	 $(KF_CURL_AUTH) \
	 ROLES=$$(curl -s $$CURL_TLS -K "$$KFCFG" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" \
	   "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/EnrollmentPatterns/$$PID" | jq -c '[.AssociatedRoles[].Name]') && \
	 echo "    pattern $$PID roles on server: $$ROLES" && \
	 echo "$$ROLES" | jq -e --arg r "$$RACE_ROLE" 'index($$r) == null' >/dev/null || { echo "FAIL: removed role '$$RACE_ROLE' was resurrected by the pattern update"; exit 1; }; \
	 echo "$$ROLES" | jq -e 'index("InstanceAdmin") != null and index("Administrator") != null' >/dev/null || { echo "FAIL: bootstrap/binding roles missing: $$ROLES"; exit 1; }; \
	 echo "    OK: removed role stayed removed; other roles intact"
	@echo "==> [5/5] plan (expect No changes), then revert description..."
	@$(LAB_ENV) TF_VAR_description_override="ignore-changes race scenario" $(TF) plan -var="suffix=$(SUFFIX)" -detailed-exitcode -no-color > .race_plan.txt 2>&1; \
	 PLAN_EXIT=$$?; \
	 if [ "$$PLAN_EXIT" -ne 0 ]; then echo "FAIL: plan after the race apply is not clean (exit $$PLAN_EXIT)"; grep -E "^Plan:|^  [~+-] " .race_plan.txt | head -20; rm -f .race_plan.txt; exit 1; fi; \
	 rm -f .race_plan.txt; echo "    OK: plan shows no changes"
	@$(LAB_ENV) $(MAKE) apply SUFFIX=$(SUFFIX)

## lifecycle: Full lifecycle: apply → update → import-all → post-import-check → reconcile → drift-check → ignore-changes race scenario → destroy
lifecycle: terraformrc lab-owner-role-check lab-apply lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-ignore-changes-race lab-destroy

.PHONY: build init validate plan apply import-all post-import-check reconcile drift-check destroy clean all demo-no-destroy \
        lab-plan lab-apply lab-owner-role-check lab-update lab-import-all lab-post-import-check lab-reconcile lab-drift-check lab-ignore-changes-race lab-destroy lifecycle
