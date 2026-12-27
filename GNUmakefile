PROVIDER_DIR := $(PWD)
TEST?=$$(go list ./... | grep -v 'vendor')
HOSTNAME=keyfactor.com
GOFMT_FILES  := $$(find $(PROVIDER_DIR) -name '*.go' |grep -v vendor)
NAMESPACE=keyfactor
WEBSITE_REPO=https://github.com/Keyfactor/terraform-provider-keyfactor
NAME=keyfactor
VERSION=2.10.0
BINARY=terraform-provider-${NAME}
OS_ARCH := $(shell go env GOOS)_$(shell go env GOARCH)
BASEDIR := ${HOME}/.terraform.d/plugins
INSTALLDIR := ${BASEDIR}/${HOSTNAME}/${NAMESPACE}/${NAME}/${VERSION}/${OS_ARCH}

default: build

build: fmtcheck
	go mod tidy
	go install

# ---------------------------------------------------------------------------
# Docs generation and the docs gate (see "Docs gate" in CLAUDE.md)
# ---------------------------------------------------------------------------
# tfplugindocs is pinned and run through `go run` so generation is identical
# on every machine and architecture and in CI (no locally installed binary).
# GOWORK=off / GOFLAGS=-mod=mod keep the provider build that tfplugindocs runs
# on the released modules in go.mod, independent of go.work or a vendor/
# directory symlinked to local dev copies.
#
# --provider-name must be the full "terraform-provider-keyfactor": tfplugindocs
# uses it for the page_title suffix and derives the short name ("keyfactor")
# by trimming the prefix. Left empty it falls back to the checkout directory
# name, which is wrong in worktrees. --rendered-provider-name does NOT affect
# page_title, so it is not used.
TFPLUGINDOCS_VERSION ?= v0.21.0
TFDOCS_PROVIDER_NAME := terraform-provider-keyfactor
TFPLUGINDOCS := env GOWORK=off GOFLAGS=-mod=mod go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@$(TFPLUGINDOCS_VERSION)

## tfdocs: Regenerates docs/ from the provider schema, templates/ and examples/,
##   and formats examples/. Works in worktrees and on any architecture.
tfdocs:
	$(eval SCREENSHOTS_TMP := $(shell mktemp -d))
	@if [ -d docs/screenshots ]; then cp -r docs/screenshots "$(SCREENSHOTS_TMP)/"; fi
	$(TFPLUGINDOCS) generate --provider-name $(TFDOCS_PROVIDER_NAME)
	terraform fmt -recursive ./examples/
	@if [ -d "$(SCREENSHOTS_TMP)/screenshots" ]; then rm -rf docs/screenshots && cp -r "$(SCREENSHOTS_TMP)/screenshots" docs/; fi
	@rm -rf "$(SCREENSHOTS_TMP)"

## tfdocs-validate: Validates docs/ against the provider's actual schema
##   (catches missing/stale attribute docs, broken frontmatter, etc.) without
##   regenerating anything.
tfdocs-validate:
	$(TFPLUGINDOCS) validate --provider-name $(TFDOCS_PROVIDER_NAME)

## docs-check: The deterministic half of the docs gate (also run by CI and by
##   githooks/pre-push). Checks examples/ formatting, regenerates docs/,
##   validates, and fails if docs/ or examples/ then differ from HEAD (stale,
##   uncommitted or untracked). Leaves a clean tree untouched.
docs-check:
	@terraform fmt -check -recursive -diff examples/ || { echo; echo "docs-check: examples/ is not terraform-fmt clean. Run 'make tfdocs' and commit the result."; exit 1; }
	@$(MAKE) --no-print-directory tfdocs
	@$(MAKE) --no-print-directory tfdocs-validate
	@if [ -n "$$(git status --porcelain -- docs examples)" ]; then \
		echo; echo "docs-check FAILED: docs/ or examples/ differ from HEAD after regeneration:"; \
		git status --short -- docs examples; \
		echo; git diff --stat -- docs examples; \
		echo; echo "Run 'make tfdocs', review the changes, commit them, then re-run 'make docs-check'."; \
		exit 1; \
	fi
	@echo "docs-check OK: docs/ and examples/ match the provider schema at HEAD."

## docs-review-status: Reports whether a tf-docs-reviewer marker exists for the
##   current docs state (docs/ + examples/ + HEAD tree). Exit 1 if not.
docs-review-status:
	@scripts/docs-gate.sh status

## docs-review-scope: Lists the doc pages the tf-docs-reviewer agent must review
##   (incremental since the last marker in this branch's history, or FULL).
docs-review-scope:
	@scripts/docs-gate.sh scope

## docs-review-mark: Records that the current docs state has been reviewed.
##   ONLY the tf-docs-reviewer agent runs this, and only after a CLEAN review
##   (or with WAIVED set to the user's explicit, quoted waiver). Never run it
##   to get past the gate. MODE=full forces a full-scope marker.
docs-review-mark:
	@scripts/docs-gate.sh mark $(if $(MODE),--mode $(MODE)) $(if $(WAIVED),--waived "$(WAIVED)")

## install-githooks: Opts this clone in to the versioned hooks in githooks/
##   (pre-push runs `make docs-check`).
install-githooks:
	git config core.hooksPath githooks
	@echo "git hooks enabled: core.hooksPath=githooks (pre-push runs 'make docs-check')"

## test-docs-gate: Exercises scripts/docs-gate.sh and .claude/hooks/docs-gate.sh
##   against a throwaway repository fixture. No network, lab or provider build.
test-docs-gate:
	@scripts/test-docs-gate.sh

## curl-secrets-selftest: Proves no make target or script puts the OAuth client secret or a bearer token on a curl
##   command line (visible to every local user in `ps`): a static scan plus real api-* targets run against a stub curl.
##   No network, lab or credentials.
curl-secrets-selftest:
	@scripts/curl-secrets-selftest.sh

## tfdocs-preview: Renders every docs/**/*.md to standalone HTML approximating
##   the Terraform Registry presentation, into build/docs-preview/, plus an
##   index.html linking every page. Local review aid only -- run after
##   `make tfdocs` to eyeball a description change before committing.
tfdocs-preview:
	go run ./tools/docspreview -docs docs -out build/docs-preview

## release-harness: Run the full terraform/ release-test harness against the
##   registry provider (keyfactor-pub/keyfactor). See terraform/GNUmakefile.
release-harness:
	$(MAKE) -C $(PROVIDER_DIR)/terraform harness-registry

## release-harness-dev: Run the full terraform/ release-test harness against
##   a locally-built dev provider binary. See terraform/GNUmakefile.
release-harness-dev:
	$(MAKE) -C $(PROVIDER_DIR)/terraform harness-dev

release:
	GOOS=darwin GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_darwin_amd64
	mv ./bin/${BINARY}_${VERSION}_darwin_amd64 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_darwin_amd64.zip ./bin/terraform-provider-keyfactor
	GOOS=freebsd GOARCH=386 go build -o ./bin/${BINARY}_${VERSION}_freebsd_386
	mv ./bin/${BINARY}_${VERSION}_freebsd_386 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_freebsd_386.zip ./bin/terraform-provider-keyfactor
	GOOS=freebsd GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_freebsd_amd64
	mv ./bin/${BINARY}_${VERSION}_freebsd_amd64 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_freebsd_amd64.zip ./bin/terraform-provider-keyfactor
	GOOS=freebsd GOARCH=arm go build -o ./bin/${BINARY}_${VERSION}_freebsd_arm
	mv ./bin/${BINARY}_${VERSION}_freebsd_arm ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_freebsd_arm.zip ./bin/terraform-provider-keyfactor
	GOOS=linux GOARCH=386 go build -o ./bin/${BINARY}_${VERSION}_linux_386
	mv ./bin/${BINARY}_${VERSION}_linux_386 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_linux_386.zip ./bin/terraform-provider-keyfactor
	GOOS=linux GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_linux_amd64
	mv ./bin/${BINARY}_${VERSION}_linux_amd64 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_linux_amd64.zip ./bin/terraform-provider-keyfactor
	GOOS=linux GOARCH=arm go build -o ./bin/${BINARY}_${VERSION}_linux_arm
	mv ./bin/${BINARY}_${VERSION}_linux_arm ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_linux_arm.zip ./bin/terraform-provider-keyfactor
	GOOS=openbsd GOARCH=386 go build -o ./bin/${BINARY}_${VERSION}_openbsd_386
	mv ./bin/${BINARY}_${VERSION}_openbsd_386 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_openbsd_386.zip ./bin/terraform-provider-keyfactor
	GOOS=openbsd GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_openbsd_amd64
	mv ./bin/${BINARY}_${VERSION}_openbsd_amd64 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_openbsd_amd64.zip ./bin/terraform-provider-keyfactor
	GOOS=solaris GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_solaris_amd64
	mv ./bin/${BINARY}_${VERSION}_solaris_amd64 ./bin/terraform-provider-keyfactor
	zip -j ./bin/${BINARY}_${VERSION}_solaris_amd64.zip ./bin/terraform-provider-keyfactor
	GOOS=windows GOARCH=386 go build -o ./bin/${BINARY}_${VERSION}_windows_386
	mv ./bin/${BINARY}_${VERSION}_windows_386 ./bin/terraform-provider-keyfactor.exe
	zip -j ./bin/${BINARY}_${VERSION}_windows_386.zip ./bin/terraform-provider-keyfactor.exe
	GOOS=windows GOARCH=amd64 go build -o ./bin/${BINARY}_${VERSION}_windows_amd64
	mv ./bin/${BINARY}_${VERSION}_windows_amd64 ./bin/terraform-provider-keyfactor.exe
	zip -j ./bin/${BINARY}_${VERSION}_windows_amd64.zip ./bin/terraform-provider-keyfactor.exe
install:
	go install
	mkdir -p ${INSTALLDIR}
	cp $(shell go env GOPATH)/bin/${BINARY} ${INSTALLDIR}/${BINARY}

test:
	go test -i $(TEST) || exit 1
	echo $(TEST) | xargs -t -n4 go test $(TESTARGS) -timeout=30s -parallel=4

testacc:
	TF_ACC=1 go test $(TEST) -v $(TESTARGS) -timeout 120m

testunit:
	go test ./keyfactor/ -run "TestUnit" -v $(TESTARGS) -timeout 30m

testunit-record:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnit" -v -count=1 $(TESTARGS) -timeout 30m

# Record a single unit test cassette. Usage: make testunit-record-one TEST_NAME=TestUnitFoo
testunit-record-one:
	@if [ -z "$(TEST_NAME)" ]; then echo "Usage: make testunit-record-one TEST_NAME=TestUnitFoo"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 KEYFACTOR_CLIENT_TIMEOUT=300 go test ./keyfactor/ -run "$(TEST_NAME)" -v -count=1 -timeout 60m

testunit-record-csr:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_CSR" -v -count=1 -timeout 30m

testunit-record-cert-import:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_(PFX|CSR)_Import|TestUnitKeyfactorCertificateResource_PFX_PrivateKeyRead" -v -count=1 -timeout 30m

testunit-record-keytypes:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 KEYFACTOR_CLIENT_TIMEOUT=300 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_(PFX|CSR)_KeyTypes" -v -count=1 -timeout 60m

testunit-record-keytypes-pfx:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 KEYFACTOR_CLIENT_TIMEOUT=300 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_PFX_KeyTypes" -v -count=1 -timeout 60m

testunit-record-keytypes-csr:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_CSR_KeyTypes" -v -count=1 -timeout 30m

testunit-record-application:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorApplication" -v -count=1 -timeout 30m

testunit-record-application-schedules:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorApplicationResource(ScheduleTypes|Monthly|ExactlyOnce)" -v -count=1 -timeout 30m

testunit-record-pam-provider:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorPAMProvider[^T]" -v -count=1 -timeout 30m

testunit-record-pam-provider-type:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorPAMProviderType" -v -count=1 -timeout 30m

testunit-record-security-identity:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorIdentity" -v -count=1 -timeout 30m

testunit-record-security-role:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorSecurityRole" -v -count=1 -timeout 30m

testunit-record-cert-store-type:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateStoreType[^s]" -v -count=1 -timeout 30m

testunit-record-cert-store-types:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateStoreTypes" -v -count=1 -timeout 30m

testunit-record-agent-ds:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorAgentDataSource" -v -count=1 -timeout 30m

testunit-record-permission-set:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorPermissionSetDataSource" -v -count=1 -timeout 30m

testunit-record-oauth-claim:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuth(ClaimResource$$|SecurityClaimDataSource)" -v -count=1 -timeout 30m

testunit-record-oauth-role:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthRoleResource$$" -v -count=1 -timeout 30m

testunit-record-oauth-role-ds:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthSecurityRoleDataSource" -v -count=1 -timeout 30m

testunit-record-oauth-role-claim-assoc:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthSecurityRoleClaimAssociation" -v -count=1 -timeout 30m

# Enrollment patterns require Command v25+; this target also sets TF_ACC=1 for API discovery
testunit-record-enrollment-pattern:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 TF_ACC=1 go test ./keyfactor/ -run "TestUnitKeyfactorEnrollmentPatternDataSource" -v -count=1 -timeout 30m

testunit-record-cert-authority:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateAuthority" -v -count=1 -timeout 30m

testunit-record-cert-template:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateTemplate" -v -count=1 -timeout 30m

testunit-record-cert-deploy:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateDeployResource$$" -v -count=1 -timeout 30m

testunit-record-template-role-binding:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorTemplateRoleBindingResource" -v -count=1 -timeout 30m

testunit-record-template-role-binding-import:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorTemplateRoleBindingResource_Import" -v -count=1 -timeout 30m

testunit-record-cert-store-import:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateStoreResource_Import" -v -count=1 -timeout 30m

# Record only the containers/<id>/stores/<guid> import cassette. Requires a
# container/application to exist in the lab so a store can be created inside it.
testunit-record-cert-store-import-container:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateStoreResource_Import_ContainersPath" -v -count=1 -timeout 30m

testunit-record-oauth-role-import:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthRoleResource_Import" -v -count=1 -timeout 30m

# Nil-Id error path cassettes are hand-crafted (not recorded), but targets kept for consistency
testunit-record-oauth-role-nil:
	@echo "Cassette oauth_security_role_resource_nil_id_create is hand-crafted; no recording needed"
	@echo "Cassette oauth_security_role_resource_nil_id_import is hand-crafted; no recording needed"

testunit-record-oauth-claim-nil:
	@echo "Cassette oauth_security_claim_resource_nil_id_create is hand-crafted; no recording needed"

testunit-record-oauth-role-claim-assoc-import:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthSecurityRoleClaimAssociationResource_Import" -v -count=1 -timeout 30m

testunit-record-oauth-role-claim-assoc-multi:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorOAuthSecurityRoleClaimAssociation_MultiClaim" -v -count=1 -timeout 30m

testunit-record-cert-store-ds-guid:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateStoreDataSourceByGUID" -v -count=1 -timeout 30m

testunit-record-cert-full-subject:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_FullSubject" -v -count=1 -timeout 30m

testunit-record-cert-dns-sans:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_DNS_SANs" -v -count=1 -timeout 30m

testunit-record-cert-ip-sans:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_IP_SANs" -v -count=1 -timeout 30m

testunit-record-cert-uri-sans:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_URI_SANs" -v -count=1 -timeout 30m

testunit-record-cert-mixed-sans:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_MixedSANs" -v -count=1 -timeout 30m

testunit-record-cert-pfx-metadata:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_PFX_Metadata" -v -count=1 -timeout 30m

testunit-record-cert-csr-metadata:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && RECORD_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_CSR_Metadata" -v -count=1 -timeout 30m

testunit-record-cert-no-ca:
	$(MAKE) testunit-record-one TEST_NAME=TestUnitKeyfactorCertificateResource_PFX_NoCA
	$(MAKE) testunit-record-one TEST_NAME=TestUnitKeyfactorCertificateResource_CSR_NoCA

## testunit-record-cert-friendly-collection: Record the VCR cassette for the
## "inconsistent result after apply" regression test (collection_id, friendly_name,
## use_cn_as_friendly_name preserved across Read).
testunit-record-cert-friendly-collection:
	$(MAKE) testunit-record-one TEST_NAME=TestUnitKeyfactorCertificateResource_PFX_FriendlyNameAndCollectionPreserved

## testunit-repro-friendly-collection-bug: Reproduce the original v2.8.0 regression
## by checking out the exact buggy commit (b132d59) for resource_keyfactor_certificate.go,
## running the regression test (which is expected to FAIL on the buggy code), and then
## restoring the fix from HEAD. Use this to confirm the test actually catches the
## regression it documents. b132d59 is the precise commit that introduced the bug
## (more accurate than the v2.8.0 tag, which contains unrelated changes).
testunit-repro-friendly-collection-bug:
	@echo "==> Reproducing v2.8.0 regression: checking out b132d59 keyfactor/resource_keyfactor_certificate.go (buggy)"
	git checkout b132d59 -- keyfactor/resource_keyfactor_certificate.go
	@echo "==> Running TestUnitKeyfactorCertificateResource_PFX_FriendlyNameAndCollectionPreserved (expected to FAIL on buggy code)"
	-go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_PFX_FriendlyNameAndCollectionPreserved" -v -count=1 -timeout 5m
	@echo "==> Restoring fixed resource_keyfactor_certificate.go from HEAD"
	git checkout HEAD -- keyfactor/resource_keyfactor_certificate.go
	@echo "==> Re-running test on fixed code (expected to PASS)"
	go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_PFX_FriendlyNameAndCollectionPreserved" -v -count=1 -timeout 5m

## testunit-repro-ep-readonly-objects: Reproduce the keyfactor_enrollment_pattern schema
## gaps (template/associated_roles/certificate_authorities settable in config,
## template copying a null prior state into the plan, regexes[].regex optional)
## by checking out the pre-fix resource file from 39af3c5, confirming the new
## regression tests FAIL, then restoring HEAD's file and re-running them.
EP_READONLY_TESTS := TestUnitEnrollmentPattern(ReadOnlyObjectsAreComputedOnly|CreatePlansReadOnlyObjectsUnknown|UpdateUnchangedDriversKeepReadOnlyObjects|UpdateChangedDriverPlansMirrorUnknown|UpdateFromNullObjectsPlansUnknown|ConfigSettingReadOnlyObjectsIsRejected|RegexIsRequired)
testunit-repro-ep-readonly-objects:
	@echo "==> Checking out pre-fix keyfactor/resource_keyfactor_enrollment_pattern.go from 39af3c5"
	git checkout 39af3c5 -- keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Running the regression tests (expected to FAIL on pre-fix code)"
	-go test ./keyfactor/ -run '$(EP_READONLY_TESTS)' -v -count=1 -timeout 5m
	@echo "==> Restoring the fixed file from HEAD"
	git checkout HEAD -- keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Re-running the regression tests on fixed code (expected to PASS)"
	go test ./keyfactor/ -run '$(EP_READONLY_TESTS)' -v -count=1 -timeout 5m

## testunit-repro-ep-validate-unknown: Reproduce the keyfactor_enrollment_pattern
## ValidateConfig "Value Conversion Error ... unhandled unknown value" with
## variable-driven regexes/metadata_fields/policies.*_key_algorithms by checking
## out the pre-fix resource file from 5a094d2, confirming the new regression
## tests FAIL, then restoring HEAD's file and re-running them.
EP_VALIDATE_UNKNOWN_TESTS := TestUnitEnrollmentPattern(ValidateConfigToleratesUnknownLists|ValidateConfigConstraintsFireWithUnknownLists|ValidateConfigSkipsUnknownCheckedInputs|PlanToleratesUnknownLists)
testunit-repro-ep-validate-unknown:
	@echo "==> Checking out pre-fix keyfactor/resource_keyfactor_enrollment_pattern.go from 5a094d2"
	git checkout 5a094d2 -- keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Running the regression tests (expected to FAIL on pre-fix code)"
	-GOWORK=off GOFLAGS=-mod=mod go test ./keyfactor/ -run '$(EP_VALIDATE_UNKNOWN_TESTS)' -v -count=1 -timeout 5m
	@echo "==> Restoring the fixed file from HEAD"
	git checkout HEAD -- keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Re-running the regression tests on fixed code (expected to PASS)"
	GOWORK=off GOFLAGS=-mod=mod go test ./keyfactor/ -run '$(EP_VALIDATE_UNKNOWN_TESTS)' -v -count=1 -timeout 5m

## offline-validate-ep-unknown: Build the provider (module mode) into a scratch dir and run
## `terraform validate` (dev_overrides, no init, no credentials, no lab) on
## terraform/offline_checks/ep_validate_unknown, whose enrollment pattern takes regexes,
## metadata_fields and policies.*_key_algorithms from variables/locals (unknown during validate).
## Fails if validate fails or reports "unhandled unknown value".
OFFLINE_CHECK_DIR ?= $(CURDIR)/terraform/offline_checks/ep_validate_unknown
OFFLINE_BIN ?= $(patsubst %/,%,$(or $(TMPDIR),/tmp))/tfpk-offline-validate-bin
offline-validate-ep-unknown:
	@mkdir -p $(OFFLINE_BIN)
	@echo "==> Building provider into $(OFFLINE_BIN) (GOWORK=off GOFLAGS=-mod=readonly)"
	GOWORK=off GOFLAGS=-mod=readonly GOBIN=$(OFFLINE_BIN) go install .
	@terraform/harness/gen-terraformrc.sh "$(OFFLINE_BIN)" "$(OFFLINE_BIN)/.terraformrc.dev"
	@echo "==> terraform validate $(OFFLINE_CHECK_DIR)"
	@TF_CLI_CONFIG_FILE=$(OFFLINE_BIN)/.terraformrc.dev terraform -chdir=$(OFFLINE_CHECK_DIR) validate -no-color > $(OFFLINE_BIN)/validate.log 2>&1; rc=$$?; \
	 grep -nE 'Error: |Success!|unhandled unknown' $(OFFLINE_BIN)/validate.log | cut -c1-200; \
	 if grep -q 'unhandled unknown value' $(OFFLINE_BIN)/validate.log; then echo "FAIL: unhandled unknown value"; exit 1; fi; \
	 if [ $$rc -ne 0 ]; then echo "FAIL: terraform validate exit $$rc (log $(OFFLINE_BIN)/validate.log)"; exit $$rc; fi; \
	 echo "PASS: terraform validate with variable-driven lists"

## testunit-repro-collection-query-drift: Reproduce the keyfactor_certificate_collection
## out-of-band query edit bug (hidden drift, then "inconsistent result after apply" on the
## next unrelated update) by checking out the pre-fix resource file from 05a9f7d,
## confirming the new regression tests FAIL, then restoring HEAD's file and re-running them.
COLLECTION_QUERY_DRIFT_TESTS := TestUnitCertificateCollection(ReadDetectsOutOfBandQueryChange|ReadKeepsQuerySpellingWhenContentUnchanged|ReadKeepsNullQueryAfterImport|OutOfBandQueryEditThenDescriptionUpdateIsConsistent)
testunit-repro-collection-query-drift:
	@echo "==> Checking out pre-fix keyfactor/resource_keyfactor_certificate_collection.go from 05a9f7d"
	git checkout 05a9f7d -- keyfactor/resource_keyfactor_certificate_collection.go
	@echo "==> Running the regression tests (expected to FAIL on pre-fix code)"
	-go test ./keyfactor/ -run '$(COLLECTION_QUERY_DRIFT_TESTS)' -v -count=1 -timeout 5m
	@echo "==> Restoring the fixed file from HEAD"
	git checkout HEAD -- keyfactor/resource_keyfactor_certificate_collection.go
	@echo "==> Re-running the regression tests on fixed code (expected to PASS)"
	go test ./keyfactor/ -run '$(COLLECTION_QUERY_DRIFT_TESTS)' -v -count=1 -timeout 5m

## testunit-repro-f5: Reproduce the full-review finding F5 regression
## (validateEnrollmentPatternConfigConstraints treating a null/undeclared
## certificate_authority_ids or associated_role_names identically to a known,
## explicitly-empty list, breaking the ordinary import-then-manage flow) by
## temporarily patching the two guard lines back to the buggy null-is-empty
## check, confirming the regression tests FAIL, then restoring the fix.
## git-checkout-based repro (see testunit-repro-friendly-collection-bug above)
## isn't usable here: F5's fix landed in the same commit/file as F1/F2/F4, and
## checking out that file's pre-fix revision breaks compilation of unrelated
## test files added by those other findings in the same commit. A scoped sed
## patch of just the two affected lines avoids that collateral breakage.
testunit-repro-f5:
	@echo "==> Reproducing F5: patching validateEnrollmentPatternConfigConstraints back to null-is-empty (buggy)"
	sed -i.bak \
	  -e 's/caIdsKnownEmpty := caIdsKnown && len(cfg.CertificateAuthorityIds.Elems) == 0/caIdsKnownEmpty := cfg.CertificateAuthorityIds.Null || (caIdsKnown \&\& len(cfg.CertificateAuthorityIds.Elems) == 0)/' \
	  -e 's/rolesKnownEmpty := rolesKnown && len(cfg.AssociatedRoleNames.Elems) == 0/rolesKnownEmpty := cfg.AssociatedRoleNames.Null || (rolesKnown \&\& len(cfg.AssociatedRoleNames.Elems) == 0)/' \
	  keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Running F5 regression tests (expected to FAIL on buggy code)"
	-go test ./keyfactor/ -run "TestUnitValidateEnrollmentPatternConfigConstraints|TestUnitEnrollmentPatternValidateConfig_ImportThenManageDoesNotError" -v -count=1 -timeout 5m
	@echo "==> Restoring fixed resource_keyfactor_enrollment_pattern.go"
	mv keyfactor/resource_keyfactor_enrollment_pattern.go.bak keyfactor/resource_keyfactor_enrollment_pattern.go
	@echo "==> Re-running tests on fixed code (expected to PASS)"
	go test ./keyfactor/ -run "TestUnitValidateEnrollmentPatternConfigConstraints|TestUnitEnrollmentPatternValidateConfig_ImportThenManageDoesNotError" -v -count=1 -timeout 5m

## testunit-repro-f9: Reproduce the full-review finding F9 regression
## (data.keyfactor_certificate_collection's id/name cross-check comparing
## names byte-for-byte instead of case-insensitively, contradicting
## Command's own case-insensitive name resolution) by temporarily patching
## the comparison back to a plain `!=`, confirming the regression test
## FAILS, then restoring the fix.
testunit-repro-f9:
	@echo "==> Reproducing F9: patching the id/name comparison back to byte-for-byte (buggy)"
	sed -i.bak \
	  -e 's/if !strings\.EqualFold(resolvedName, state\.Name\.Value) {/if resolvedName != state.Name.Value {/' \
	  -e '/^\t"strings"$$/d' \
	  keyfactor/data_source_keyfactor_certificate_collection.go
	@echo "==> Running F9 regression test (expected to FAIL on buggy code)"
	-go test ./keyfactor/ -run "TestUnitCertificateCollectionDataSourceIdNameCaseInsensitiveMatchSucceeds" -v -count=1 -timeout 5m
	@echo "==> Restoring fixed data_source_keyfactor_certificate_collection.go"
	mv keyfactor/data_source_keyfactor_certificate_collection.go.bak keyfactor/data_source_keyfactor_certificate_collection.go
	@echo "==> Re-running test on fixed code (expected to PASS)"
	go test ./keyfactor/ -run "TestUnitCertificateCollectionDataSourceIdNameCaseInsensitiveMatchSucceeds" -v -count=1 -timeout 5m

## testunit-repro-gh158: Reproduce GH-158 (keyfactor_certificate_store sending a Secret
## property, such as a jsonencode()d ServerPassword, to Command as a bare string instead of
## {"value":{"SecretValue":"..."}}, which Command 25.1.1 rejects) by temporarily patching
## buildStoreProperties back to sending every value bare, confirming the regression tests
## FAIL, then restoring the fix. The tests run the real Create and Update against an
## in-process fake Command: no network, no lab. A scoped sed patch is used because the
## regression (commit 7612b90) predates the helper the fix introduced.
testunit-repro-gh158:
	@echo "==> Reproducing GH-158: patching buildStoreProperties back to bare strings (buggy)"
	sed -i.bak \
	  -e 's/secretNames := secretStorePropertyNames(csType)/secretNames := map[string]bool{}/' \
	  -e 's/properties\["ServerUsername"\] = newStoreSecretProperty(plan.ServerUsername.Value)/properties["ServerUsername"] = plan.ServerUsername.Value/' \
	  -e 's/properties\["ServerPassword"\] = newStoreSecretProperty(plan.ServerPassword.Value)/properties["ServerPassword"] = plan.ServerPassword.Value/' \
	  keyfactor/resource_keyfactor_certificate_store.go
	@echo "==> Running the GH-158 regression tests (expected to FAIL on buggy code)"
	-go test ./keyfactor/ -run "TestUnitCertificateStore_GH158|TestUnitCertificateStore_SecretProperties_WireShape" -v -count=1 -timeout 5m
	@echo "==> Restoring fixed resource_keyfactor_certificate_store.go"
	mv keyfactor/resource_keyfactor_certificate_store.go.bak keyfactor/resource_keyfactor_certificate_store.go
	@echo "==> Re-running tests on fixed code (expected to PASS)"
	go test ./keyfactor/ -run "TestUnitCertificateStore_GH158|TestUnitCertificateStore_SecretProperties_WireShape" -v -count=1 -timeout 5m

# Re-record ALL unit test cassettes (requires lab connection and Command v25+ for enrollment-pattern).
# This is the primary target to run when the Command API changes break existing cassettes.
testunit-record-all:
	$(MAKE) testunit-record-csr
	$(MAKE) testunit-record-application
	$(MAKE) testunit-record-pam-provider
	$(MAKE) testunit-record-pam-provider-type
	$(MAKE) testunit-record-security-identity
	$(MAKE) testunit-record-security-role
	$(MAKE) testunit-record-cert-store-type
	$(MAKE) testunit-record-cert-store-types
	$(MAKE) testunit-record-cert-store-ds-guid
	$(MAKE) testunit-record-agent-ds
	$(MAKE) testunit-record-permission-set
	$(MAKE) testunit-record-oauth-claim
	$(MAKE) testunit-record-oauth-role
	$(MAKE) testunit-record-oauth-role-ds
	$(MAKE) testunit-record-oauth-role-claim-assoc
	$(MAKE) testunit-record-enrollment-pattern
	$(MAKE) testunit-record-application-schedules
	$(MAKE) testunit-record-cert-authority
	$(MAKE) testunit-record-cert-template
	$(MAKE) testunit-record-cert-deploy
	$(MAKE) testunit-record-template-role-binding
	$(MAKE) testunit-record-template-role-binding-import
	$(MAKE) testunit-record-cert-store-import
	$(MAKE) testunit-record-oauth-role-import
	$(MAKE) testunit-record-oauth-role-claim-assoc-import
	$(MAKE) testunit-record-oauth-role-claim-assoc-multi
	$(MAKE) testunit-record-cert-full-subject
	$(MAKE) testunit-record-cert-dns-sans
	$(MAKE) testunit-record-cert-ip-sans
	$(MAKE) testunit-record-cert-uri-sans
	$(MAKE) testunit-record-cert-mixed-sans
	$(MAKE) testunit-record-cert-pfx-metadata
	$(MAKE) testunit-record-cert-csr-metadata
	$(MAKE) testunit-record-cert-no-ca
	$(MAKE) testunit-record-cert-friendly-collection

# Run unit tests and display only failures (quiet mode)
testunit-check:
	go test ./keyfactor/ -run "TestUnit" -count=1 $(TESTARGS) -timeout 30m

# Regenerate the SYNTHETIC cassette of the root-first P7B chain test (built from Go crypto with fresh keys, not
# recorded from a lab). A normal `make testunit` replays the committed cassette and leaves the tree clean; run this
# on purpose (for instance before its leaf certificate expires) and commit the result.
testunit-regenerate-synthetic:
	REGENERATE_SYNTHETIC_CASSETTES=1 go test ./keyfactor/ -run "TestUnitKeyfactorCertificateResource_CSR_RootFirstChain" -v -count=1 -timeout 10m

# Run all CA-related unit tests: VCR import test + nil-safe regression test
testunit-ca:
	go test ./keyfactor/ -run "TestUnitKeyfactorCertificateAuthority|TestUnitCertificateAuthorityResponseToState" -v -count=1 -timeout 30m

# There is NO default lab: every target below that talks to a lab (testint*, testunit-record*, api-*, probe-*)
# needs KEYFACTOR_ENV_FILE=<env file> and stops with a clear error without it (terraform/lab-env-guard.mk).
# Targets that do not touch a lab (testunit, build, lint, docs) never look at it.
include terraform/lab-env-guard.mk

# KEYFACTOR_K8S_CREDENTIALS_FILE (the flat kubeconfig JSON the K8S deploy integration tests use) has no default
# either: the old one pointed at a credentials file for one particular cluster. Declare it in the lab env file,
# or pass it on the make command line; only a value given that way reaches the tests, which skip without it.
KEYFACTOR_K8S_CREDENTIALS_FILE ?=
K8S_CREDS_ENV = $(if $(KEYFACTOR_K8S_CREDENTIALS_FILE),KEYFACTOR_K8S_CREDENTIALS_FILE=$(KEYFACTOR_K8S_CREDENTIALS_FILE))

# Integration test timeout; override with `make testint-check INT_TIMEOUT=600m`.
# kfclab has ~5s per-request latency; the full 62-test suite needs ~8h there.
# The retired int25-4-1 lab ran the suite in ~117m.
INT_TIMEOUT ?= 480m

# The env files of the labs (kfclab) assign plain variables without `export`, so the targets below source them with
# `set -a` for the variables to reach `go test` (a bare `.` leaves them unexported and every test skips with
# "KEYFACTOR_HOSTNAME must be set").
testint:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) TF_ACC=1 go test ./keyfactor/ -run "TestInt" -v $(TESTARGS) -timeout $(INT_TIMEOUT)

testint-check:
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) TF_ACC=1 go test ./keyfactor/ -run "TestInt" -v -count=1 -timeout $(INT_TIMEOUT)

testint-run:
	@if [ -z "$(TEST_NAME)" ]; then echo "Usage: make testint-run TEST_NAME=TestIntFoo"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(K8S_CREDS_ENV) TF_ACC=1 go test ./keyfactor/ -run "$(TEST_NAME)" -v -count=1 -timeout $(INT_TIMEOUT)

# ---------------------------------------------------------------------------
# Proof that a binary was built from PUBLISHED modules (no vendor/, no replace, no go.work)
#
# Earlier test sessions silently built against vendor/, which ./vendor_dev.sh fills with symlinks to local checkouts of
# keyfactor-go-client, keyfactor-go-client-sdk and kfc-auth. A green run then says nothing about the tag. These targets
# read what Go embeds in a binary (`go version -m`) and fail CLOSED (scripts/verify-published-deps.sh has the rules).
#
#   make verify-published-deps BINARY=<file> EXPECT_REV=<commit sha> [DEPS_GOMOD=go.mod] [DEPS_GOSUM=go.sum] [ALLOW_MISSING_VCS=1] [REQUIRE_CLEAN=1]
#       every dependency has an h1: sum and is the version go.mod/go.sum name, no replace, no -mod=vendor, and the
#       binary's vcs.revision is EXPECT_REV. ALLOW_MISSING_VCS=1 is for `go test -c` binaries, which carry no commit.
#       For a release binary pass the tag's go.mod/go.sum (git show <tag>:go.mod > ...), not this checkout's.
#   make verify-published-deps-selftest
#       builds a throwaway module the right and the wrong ways (vendored, replace, wrong commit, ...) and shows the
#       checks accept the first and reject the rest; also covers testint-rc's guards. Offline; part of `make -C terraform harness-test`.
#   make testint-rc TAG=<tag> KEYFACTOR_ENV_FILE=~/.env_<lab> [TEST_NAME=TestIntFoo] [INT_TIMEOUT=480m]
#       the integration tests of a release tag from a fresh clone at that tag with a pinned, scrubbed Go environment,
#       published modules only (scripts/testint-rc.sh lists every guard). Needs a lab: never run without naming it.
# ---------------------------------------------------------------------------
verify-published-deps:
	@$(if $(filter file undefined default,$(origin BINARY)),echo "verify-published-deps: BINARY=<path to the binary> is required (the Makefile's own BINARY variable is not used)" >&2; exit 2;)
	@$(if $(strip $(EXPECT_REV)),,echo "verify-published-deps: EXPECT_REV=<commit sha the binary must be built from> is required" >&2; exit 2;)
	@$(CURDIR)/scripts/verify-published-deps.sh --binary "$(BINARY)" --expect-rev "$(EXPECT_REV)" --gomod "$(or $(DEPS_GOMOD),$(CURDIR)/go.mod)" --gosum "$(or $(DEPS_GOSUM),$(CURDIR)/go.sum)" $(if $(filter 1,$(ALLOW_MISSING_VCS)),--allow-missing-vcs) $(if $(filter 1,$(REQUIRE_CLEAN)),--require-clean)

verify-published-deps-selftest:
	@$(CURDIR)/scripts/published-deps-selftest.sh

testint-rc:
	@$(if $(strip $(TAG)),,echo "Usage: make testint-rc TAG=v2.10.0-rc.N KEYFACTOR_ENV_FILE=~/.env_<lab> [TEST_NAME=TestIntFoo] [INT_TIMEOUT=480m]" >&2; exit 2;)
	$(K8S_CREDS_ENV) $(CURDIR)/scripts/testint-rc.sh --tag "$(TAG)" --env-file "$(KEYFACTOR_ENV_FILE)" --test-name "$(or $(TEST_NAME),TestInt)" --timeout "$(INT_TIMEOUT)"

testint-debug:
	@if [ -z "$(TEST_NAME)" ]; then echo "Usage: make testint-debug TEST_NAME=TestIntFoo"; exit 1; fi
	. $(KEYFACTOR_ENV_FILE) && $(K8S_CREDS_ENV) TF_LOG=DEBUG TF_ACC=1 go test ./keyfactor/ -run "$(TEST_NAME)" -v -count=1 -timeout 120m 2>&1 | tee /tmp/tf-debug.log

# Run a single integration test with TF debug logging. Usage: make testint-debug-run TEST_NAME=TestIntFoo
testint-debug-run:
	@if [ -z "$(TEST_NAME)" ]; then echo "Usage: make testint-debug-run TEST_NAME=TestIntFoo"; exit 1; fi
	. $(KEYFACTOR_ENV_FILE) && $(K8S_CREDS_ENV) TF_LOG=DEBUG TF_ACC=1 go test ./keyfactor/ -run "$(TEST_NAME)" -v -count=1 -timeout 120m 2>&1 | tee /tmp/tf-debug.log

# Run the basic certificate deploy integration test (no-schedule path).
# Completes quickly without an orchestrator; stores created without inventory_schedule
# skip the validateDeployment polling loop.
# Requires: KEYFACTOR_K8S_CREDENTIALS_FILE set to a kubeconfig JSON file path.
testint-deploy:
	set -a && source $(KEYFACTOR_ENV_FILE) && set +a && \
	$(K8S_CREDS_ENV) TF_ACC=1 \
	go test ./keyfactor/ -run "^TestIntKeyfactorCertificateDeployResource$$" -v -count=1 -timeout 5m

# Run the certificate deploy integration test that requires an inventory schedule.
# Fails (not skips) after 10 minutes if the orchestrator never completes inventory.
# Requires: KEYFACTOR_K8S_CREDENTIALS_FILE set to a kubeconfig JSON file path.
testint-deploy-inventory:
	set -a && source $(KEYFACTOR_ENV_FILE) && set +a && \
	$(K8S_CREDS_ENV) TF_ACC=1 \
	go test ./keyfactor/ -run "TestIntKeyfactorCertificateDeployResource_WithInventory" -v -count=1 -timeout 10m

# Run the both-paths certificate deploy integration test (no-schedule then with-schedule).
# Step 1 completes quickly (no polling). Step 2 requires orchestrator inventory.
# Fails (not skips) after 10 minutes if the orchestrator never completes.
# Requires: KEYFACTOR_K8S_CREDENTIALS_FILE set to a kubeconfig JSON file path.
testint-deploy-both-paths:
	set -a && source $(KEYFACTOR_ENV_FILE) && set +a && \
	$(K8S_CREDS_ENV) TF_ACC=1 \
	go test ./keyfactor/ -run "TestIntKeyfactorCertificateDeployResource_BothPaths" -v -count=1 -timeout 12m

# Regression batch: the three original deployment integration tests (TestIntKeyfactorCertificateDeployResource,
# _WithInventory and _BothPaths), which exercise the old configurations of keyfactor_certificate_deployment, against a
# lab whose K8S orchestrators use in-cluster pod identity (kfclab): the stores are created WITHOUT server_password
# (KEYFACTOR_K8S_IN_CLUSTER_AUTH=1) and no kubeconfig is passed (the KEYFACTOR_K8S_CREDENTIALS_FILE default above
# belongs to no lab). For a lab that needs a kubeconfig, pass it: DEPLOY_K8S_CREDENTIALS_FILE=<path>.
#   KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab.
#   make testint-deploy-regression KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
# On a lab with several orchestrator agents, pin the K8S one (command-line variables reach the tests as environment):
#   KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID=<guid> KEYFACTOR_CERTIFICATE_STORE_CLIENT_MACHINE=<name> \
#   KEYFACTOR_CERTIFICATE_STORE_TYPE=K8STLSSecr [KEYFACTOR_ENROLLMENT_PATTERN=<pattern that enrolls>]
# _BothPaths needs an agent with the K8SPKCS12 capability and skips, saying so, when the agent has none.
DEPLOY_K8S_CREDENTIALS_FILE ?=
testint-deploy-regression:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "testint-deploy-regression: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	KEYFACTOR_K8S_CREDENTIALS_FILE=$(DEPLOY_K8S_CREDENTIALS_FILE) KEYFACTOR_K8S_IN_CLUSTER_AUTH=$(if $(DEPLOY_K8S_CREDENTIALS_FILE),,1) TF_ACC=1 \
	go test ./keyfactor/ -run '^TestIntKeyfactorCertificateDeployResource(_WithInventory|_BothPaths)?$$' -v -count=1 -timeout $(INT_TIMEOUT)

# Investigation probe (not a test): how does this Command version treat a store's inventory schedule around management
# jobs? Creates a throwaway certificate and store (tf-int-test-deploy-probe-*) through the provider, then records, as
# "PROBE key=value" lines: the store's schedule and scheduled jobs before any job; the Add request (is a schedule
# assigned, does an inventory follow); the Remove request WITHOUT and WITH a Schedule field (exact HTTP status and
# body, schedule assigned, inventory after). Both are removed again. Run it on two Command versions to compare them.
#   KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab.
#   make api-probe-mgmt-job-schedule KEYFACTOR_ENV_FILE=~/.env_kfclab
# Pin the K8S orchestrator agent like testint-deploy-regression does (command-line variables reach the probe as environment).
api-probe-mgmt-job-schedule:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-probe-mgmt-job-schedule: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	KEYFACTOR_K8S_CREDENTIALS_FILE=$(DEPLOY_K8S_CREDENTIALS_FILE) KEYFACTOR_K8S_IN_CLUSTER_AUTH=$(if $(DEPLOY_K8S_CREDENTIALS_FILE),,1) PROBE_MGMT_JOB_SCHEDULE=1 TF_ACC=1 \
	go test ./keyfactor/ -run '^TestProbe_MgmtJobSchedule$$' -v -count=1 -timeout 60m

# Investigation probe (not a test): what gives a store an inventory schedule? Separates the store type, the request that
# creates the store (the provider's, and the API's with no InventorySchedule field, with {} and with null) and the
# Schedule field of our Add and Remove requests (a non-immediate ExactlyOnce schedule, then Immediate), each from a
# store with no schedule; records "PROBE key=value" lines and removes everything it creates (stores created with the
# API are deleted and checked to be gone).
#   KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab. The store type is the one the agent offers
#   (KEYFACTOR_CERTIFICATE_STORE_TYPE pins it); PROBE_ALIAS=pfx/<name> gives the alias a store type such as K8SPKCS12 needs.
#   PROBE_TF_LOG=TRACE shows the provider's requests (the go client logs every request body, redacted, at TRACE).
#   make api-probe-store-schedule-cause KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
PROBE_TF_LOG ?=
api-probe-store-schedule-cause:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-probe-store-schedule-cause: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	KEYFACTOR_K8S_CREDENTIALS_FILE=$(DEPLOY_K8S_CREDENTIALS_FILE) KEYFACTOR_K8S_IN_CLUSTER_AUTH=$(if $(DEPLOY_K8S_CREDENTIALS_FILE),,1) PROBE_STORE_SCHEDULE_CAUSE=1 TF_ACC=1 $(if $(PROBE_TF_LOG),TF_LOG=$(PROBE_TF_LOG)) \
	go test ./keyfactor/ -run '^TestProbe_StoreScheduleCause$$' -v -count=1 -timeout 120m

# The first part of the probe above on its own and much faster: a store created by the provider with inventory_schedule
# unset, then stores created with POST /CertificateStores with no InventorySchedule field, with {} (what the provider
# sends) and with null; records whether each has a schedule right after creation and a minute later, and deletes them.
#   make api-probe-store-create-cause KEYFACTOR_ENV_FILE=~/.env_kfclab_kind PROBE_TF_LOG=TRACE
api-probe-store-create-cause:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-probe-store-create-cause: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	KEYFACTOR_K8S_CREDENTIALS_FILE=$(DEPLOY_K8S_CREDENTIALS_FILE) KEYFACTOR_K8S_IN_CLUSTER_AUTH=$(if $(DEPLOY_K8S_CREDENTIALS_FILE),,1) PROBE_STORE_CREATE_CAUSE=1 TF_ACC=1 $(if $(PROBE_TF_LOG),TF_LOG=$(PROBE_TF_LOG)) \
	go test ./keyfactor/ -run '^TestProbe_StoreCreateCause$$' -v -count=1 -timeout 30m

# Investigation probe (not a test): is there a way to remove a certificate from a store WITHOUT an inventory following,
# so the "no newer inventory" drift rule can be tested end to end? PROBE_CASE picks the experiment (see
# TestProbe_RemovalMethods): P1 clear the schedule and watch; P2a / P2b Remove (Immediate) then at once clear the
# schedule (by a PUT / by unscheduling the inventory job); P3 Remove with an ExactlyOnce schedule a day away; P4 delete the
# certificate's secret in the cluster (kubectl with KFCLAB_KUBECONFIG and KFCLAB_KUBE_CONTEXT from the env file),
# then trigger an inventory. Creates a throwaway certificate and store (tf-int-test-deploy-probe-*) and removes them.
#   make api-probe-removal-methods PROBE_CASE=P1 KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
# KEYFACTOR_ENV_FILE is REQUIRED; pin the agent and store type as for api-probe-store-schedule-cause.
api-probe-removal-methods:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-probe-removal-methods: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@if [ -z "$(PROBE_CASE)" ]; then echo "Usage: make api-probe-removal-methods PROBE_CASE=P1|P2a|P2b|P3|P4 KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	KEYFACTOR_K8S_CREDENTIALS_FILE=$(DEPLOY_K8S_CREDENTIALS_FILE) KEYFACTOR_K8S_IN_CLUSTER_AUTH=$(if $(DEPLOY_K8S_CREDENTIALS_FILE),,1) PROBE_REMOVAL_METHODS=1 PROBE_CASE=$(PROBE_CASE) TF_ACC=1 \
	go test ./keyfactor/ -run '^TestProbe_RemovalMethods$$' -v -count=1 -timeout 120m

# Investigation probe (not a test), GH-158: which shapes does Command accept for the ServerPassword (and ServerUsername,
# and the top-level store Password) of a certificate store when the value is a PAM reference rather than a plain
# password? Creates two throwaway PAM providers of the lab's CyberArk provider type (remote and local) and throwaway
# K8S stores that are never approved nor assigned to an orchestrator (tf-int-test-gh158-*), sends each shape to POST
# and PUT /CertificateStores the way the provider's go client does (Properties is a JSON string), and records as
# "PROBE" lines the HTTP status, Command's answer and what a GET returns afterwards. The values are made up. All of it
# is deleted again and each delete is verified by a GET; a PAM provider that could not be deleted fails the run.
#   KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab. The agent is the first approved one with K8SCluster
#   (pin one with KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID=<guid>); the full go test log is PROBE_LOG.
#   PROBE_CASES=<regexp on the case names, e.g. '^(F|L|M)_'> runs only those cases (each store delete takes a while on
#   a lab with high latency, so a narrow run is much faster); the case names are in probe_store_server_password_test.go.
#   The case S_put_without_serverpassword runs only when PROBE_CASES names it, because it leaves a PAM provider behind that
#   cannot be deleted afterwards (Command keeps the dropped reference's instance values; see the test file).
#   make api-probe-store-server-password KEYFACTOR_ENV_FILE=~/.env_kfclab
PROBE_LOG ?= $(or $(TMPDIR),/tmp)/api-probe-store-server-password.log
api-probe-store-server-password:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-probe-store-server-password: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@set -a && . $(KEYFACTOR_ENV_FILE) && set +a && \
	PROBE_STORE_SERVER_PASSWORD=1 go test ./keyfactor/ -run '^TestProbe_StoreServerPassword$$' -v -count=1 -timeout 20m > "$(PROBE_LOG)" 2>&1; RC=$$?; \
	grep -E 'PROBE|^(--- |FAIL|ok |PASS|panic)' "$(PROBE_LOG)" | sed -E 's/^ *[A-Za-z_0-9]+\.go:[0-9]+: //'; \
	echo "full log: $(PROBE_LOG)"; exit $$RC

# Read-only: the certificate stores of a lab that have NO inventory schedule (none of Interval, Daily, ExactlyOnce,
# Immediate), with their store type, client machine, orchestrator agent and whether an agent is assigned. Nothing is
# modified. Usage: make api-list-stores-without-schedule KEYFACTOR_ENV_FILE=<env file>
api-list-stores-without-schedule:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-list-stores-without-schedule: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@set -a && . $(KEYFACTOR_ENV_FILE) && set +a && $(KF_API_TOKEN) && \
	B="https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}" && \
	get() { curl -sk "$$B/$$1" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -K "$$KFAUTH"; } && \
	TYPES=$$(get CertificateStoreTypes | jq -c '[.[] | {key: (.StoreType|tostring), value: .ShortName}] | from_entries') && \
	AGENTS=$$(get Agents | jq -c '[.[] | {key: .AgentId, value: .ClientMachine}] | from_entries') && \
	echo "host: $$KEYFACTOR_HOSTNAME" && \
	get "CertificateStores?certificateStoreQuery.returnLimit=1000" | jq -c --argjson types "$$TYPES" --argjson agents "$$AGENTS" \
		'[.[] | select((.InventorySchedule == null) or ((.InventorySchedule.Interval == null) and (.InventorySchedule.Daily == null) and (.InventorySchedule.ExactlyOnce == null) and ((.InventorySchedule.Immediate // false) == false))) | {Id, type: ($$types[(.CertStoreType|tostring)] // .CertStoreType), ClientMachine, Storepath, agent: (if .AgentId == null then null else ($$agents[.AgentId] // .AgentId) end), AgentAssigned}] | (.[] | .), ("count: " + (length|tostring))'

# ---------------------------------------------------------------------------
# Read-only orchestrator job lookups (GET requests only; nothing here creates, cancels, reschedules or deletes).
# For "what state is this deployment job really in": the raw JobHistory rows of a job, the raw ScheduledJobs entries
# (by job id, by store, by agent or target text) and a store's inventory. Every response goes through the redaction
# filters below (key names and "password: x" style text in messages), and the job lookups print one compact JSON object
# per row. KEYFACTOR_ENV_FILE is REQUIRED on every call: there is no default lab.
#   make api-job-history     JOB_ID=<guid> KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
#   make api-job-history     STORE_ID=<guid> [JOB_TYPE=Inventory] KEYFACTOR_ENV_FILE=...   (that store's rows, newest first)
#   make api-job-history     JOB_QUERY='JobType -eq "Inventory"' KEYFACTOR_ENV_FILE=...    (raw server-side filter)
#   make api-scheduled-jobs  [JOB_ID=<guid>] [STORE_ID=<guid>] [JOB_TARGET=<text>] [JOB_AGENT=<text>] KEYFACTOR_ENV_FILE=...
#   make api-store-inventory STORE_ID=<guid> KEYFACTOR_ENV_FILE=...
#   make api-job-status-data JOB_HISTORY_ID=<n> KEYFACTOR_ENV_FILE=...
# Page/scan bounds: JOB_ROWS_LIMIT (rows per page, default 1000), HISTORY_SCAN_PAGES (api-job-history STORE_ID, default 10).
# ---------------------------------------------------------------------------
JOB_ROWS_LIMIT ?= 1000
HISTORY_SCAN_PAGES ?= 10
JOB_MSG_MAX ?= 2000
JOB_TYPE ?=
JOB_QUERY ?=
JOB_TARGET ?=
JOB_AGENT ?=

# Prelude shared by the targets above: refuses an implicit lab, sources the env file, gets a token (credentials and the
# bearer header reach curl on stdin, never argv) and defines get PATH [curl args]: one GET (curl -G) of an API path with
# parameters given as --data-urlencode. Body to stdout, "HTTP <code> <utc> <path>" to stderr.
API_JOBS_SH = if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "$@: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi; \
	set -a; . $(KEYFACTOR_ENV_FILE); set +a; \
	TOKEN=$$(printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "$$KEYFACTOR_AUTH_CLIENT_ID" "$$KEYFACTOR_AUTH_CLIENT_SECRET" | curl -sk -X POST "$$KEYFACTOR_AUTH_TOKEN_URL" -K - | jq -r '.access_token // empty'); \
	if [ -z "$$TOKEN" ]; then echo "$@: token fetch failed (Command OIDC client secret rotated? see probe-token-check)" >&2; exit 1; fi; \
	B="https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}"; \
	get() { _p="$$1"; shift; printf 'header = "Authorization: Bearer %s"\n' "$$TOKEN" | curl -sk -G -K - "$$B/$$_p" -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -w "%{stderr}HTTP %{http_code} $$(date -u +%FT%TZ) $$_p\n" "$$@"; }

# Second redaction pass, after PROBE_REDACT (key-name based): "Bearer <token>" and "<...secret|password|token|apikey|
# passphrase|authorization|credential...>: <value>" / "=<value>" inside free text such as job messages, case-insensitively.
define API_JOBS_REDACT
walk(
  if type=="string" then
    gsub("bearer\\s+[A-Za-z0-9._~+/=-]+";"Bearer <redacted>";"i")
    | gsub("(?<k>[a-z_]*(secret|password|passwd|token|apikey|api_key|passphrase|authorization|credential)[a-z_]*)(?<m>[\\\\\"]*\\s*[:=]\\s*[\\\\\"]*)(?<v>[^\\\\\"\\s,;}]+)";"\(.k)\(.m)<redacted>";"i")
  else . end)
endef
export API_JOBS_REDACT

# api-job-history: the raw JobHistory rows of one job (JOB_ID), of one store (STORE_ID, newest HISTORY_SCAN_PAGES pages
# of JOB_ROWS_LIMIT rows by OperationEnd, matched on ClientMachine and StorePath here since the endpoint has no store
# filter; JOB_TYPE narrows it server-side to Inventory/Management/...), or a raw QueryString (JOB_QUERY).
api-job-history:
	@if [ -z "$(JOB_ID)$(STORE_ID)$(JOB_QUERY)" ]; then echo "Usage: make api-job-history JOB_ID=<guid> | STORE_ID=<guid> [JOB_TYPE=Inventory] | JOB_QUERY='<query>' KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@$(API_JOBS_SH); \
	proj='if type=="array" then sort_by(.JobHistoryId)[] | {JobHistoryId, JobId, JobType, Status, Result, AgentMachine, ClientMachine, StorePath, OperationStart, OperationEnd, Message: ((.Message // "") | .[0:'$(JOB_MSG_MAX)']), Schedule, OrchestratorPool} else . end'; \
	redact() { jq "$$PROBE_REDACT" | jq "$$API_JOBS_REDACT"; }; \
	if [ -n "$(JOB_ID)" ]; then \
	  case "$(JOB_ID)" in *[!0-9a-fA-F-]*) echo "JOB_ID must be a GUID" >&2; exit 1;; esac; \
	  get OrchestratorJobs/JobHistory --data-urlencode 'QueryString=JobId -eq "$(JOB_ID)"' --data-urlencode "ReturnLimit=$(JOB_ROWS_LIMIT)" | redact | jq -c "$$proj"; \
	elif [ -n "$(JOB_QUERY)" ]; then \
	  get OrchestratorJobs/JobHistory --data-urlencode 'QueryString=$(JOB_QUERY)' --data-urlencode "ReturnLimit=$(JOB_ROWS_LIMIT)" | redact | jq -c "$$proj"; \
	else \
	  S=$$(get CertificateStores/$(STORE_ID)) || exit 1; \
	  CM=$$(printf %s "$$S" | jq -r '.ClientMachine // empty'); SP=$$(printf %s "$$S" | jq -r '.Storepath // .StorePath // empty'); \
	  if [ -z "$$CM" ]; then echo "store $(STORE_ID) not found" >&2; exit 1; fi; echo "store: $$CM - $$SP" >&2; \
	  P=1; while [ $$P -le $(HISTORY_SCAN_PAGES) ]; do \
	    R=$$(get OrchestratorJobs/JobHistory $(if $(JOB_TYPE),--data-urlencode 'QueryString=JobType -eq "$(JOB_TYPE)"') --data-urlencode SortField=OperationEnd --data-urlencode SortAscending=1 --data-urlencode "ReturnLimit=$(JOB_ROWS_LIMIT)" --data-urlencode "PageReturned=$$P"); \
	    printf %s "$$R" | jq -c --arg cm "$$CM" --arg sp "$$SP" 'if type=="array" then .[] | select((.ClientMachine|ascii_downcase)==($$cm|ascii_downcase) and (.StorePath|ascii_downcase)==($$sp|ascii_downcase)) else . end' | redact | jq -c "$$proj"; \
	    [ "$$(printf %s "$$R" | jq 'if type=="array" then length else 0 end')" -lt $(JOB_ROWS_LIMIT) ] && break; P=$$((P+1)); \
	  done; \
	fi

# api-scheduled-jobs: the raw ScheduledJobs entries (jobs Command has queued that have not completed), every page of
# JOB_ROWS_LIMIT scanned, then filtered here: JOB_ID (exact, case-insensitive), STORE_ID (Target == "<ClientMachine> -
# <Storepath>" of that store), JOB_TARGET (text in Target or ClientMachine), JOB_AGENT (text anywhere in the row's
# OrchestratorPool). With no filter every entry is listed. The total number of queued jobs goes to stderr.
api-scheduled-jobs:
	@$(API_JOBS_SH); \
	redact() { jq "$$PROBE_REDACT" | jq "$$API_JOBS_REDACT"; }; \
	TGT="$(JOB_TARGET)"; \
	if [ -n "$(STORE_ID)" ]; then \
	  S=$$(get CertificateStores/$(STORE_ID)) || exit 1; \
	  CM=$$(printf %s "$$S" | jq -r '.ClientMachine // empty'); SP=$$(printf %s "$$S" | jq -r '.Storepath // .StorePath // empty'); \
	  if [ -z "$$CM" ]; then echo "store $(STORE_ID) not found" >&2; exit 1; fi; TGT="$$CM - $$SP"; echo "store target: $$TGT" >&2; \
	fi; \
	ALL='[]'; P=1; PREV=""; \
	while [ $$P -le 20 ]; do \
	  R=$$(get OrchestratorJobs/ScheduledJobs --data-urlencode "ReturnLimit=$(JOB_ROWS_LIMIT)" --data-urlencode "PageReturned=$$P"); \
	  if ! printf %s "$$R" | jq -e 'type=="array"' >/dev/null 2>&1; then printf %s "$$R" | redact | jq -c .; exit 1; fi; \
	  FIRST=$$(printf %s "$$R" | jq -r '.[0].Id // empty'); [ -n "$$FIRST" ] && [ "$$FIRST" = "$$PREV" ] && break; PREV="$$FIRST"; \
	  ALL=$$(printf '%s\n%s' "$$ALL" "$$R" | jq -s 'add'); \
	  [ "$$(printf %s "$$R" | jq length)" -lt $(JOB_ROWS_LIMIT) ] && break; P=$$((P+1)); \
	done; \
	echo "scheduled jobs queued in Command: $$(printf %s "$$ALL" | jq length)" >&2; \
	printf %s "$$ALL" | jq -c --arg j "$(JOB_ID)" --arg t "$$TGT" --arg a "$(JOB_AGENT)" --argjson exact $(if $(STORE_ID),true,false) \
	  '.[] | select(($$j=="" or (.Id|ascii_downcase)==($$j|ascii_downcase)) and ($$t=="" or (if $$exact then ((.Target//"")|ascii_downcase)==($$t|ascii_downcase) else (((.Target//"")+" "+(.ClientMachine//""))|ascii_downcase|contains($$t|ascii_downcase)) end)) and ($$a=="" or ((.OrchestratorPool//{})|tojson|ascii_downcase|contains($$a|ascii_downcase))))' | redact | jq -c '{Id, JobType, Target, ClientMachine, Requested, Schedule, OrchestratorPool}'

# api-store-inventory: the store's own record (client machine, path, store type, agent, inventory schedule, inventory
# job id) and what Command has in its inventory: one line per entry (alias) with the certificates in it. Parameter
# VALUES are never printed, only their names.
api-store-inventory:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make api-store-inventory STORE_ID=<guid> KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@$(API_JOBS_SH); \
	redact() { jq "$$PROBE_REDACT" | jq "$$API_JOBS_REDACT"; }; \
	get CertificateStores/$(STORE_ID) | redact | jq -c '{store: {Id, ClientMachine, Storepath, CertStoreType, AgentId, AgentAssigned, InventorySchedule, CertStoreInventoryJobId}}'; \
	get CertificateStores/$(STORE_ID)/Inventory --data-urlencode "ReturnLimit=$(JOB_ROWS_LIMIT)" | redact | jq -c 'if type=="array" then ("entries: \(length)"), (.[] | {Name, CertStoreId, ParameterNames: ((.Parameters // {}) | keys), Certificates: [(.Certificates // [])[] | {Id, Thumbprint, SerialNumber, IssuedDN, NotBefore, NotAfter, CertState}]}) else . end'

# api-job-status-data: GET /OrchestratorJobs/JobStatus/Data for one JobHistory row (the per-run detail Command keeps).
api-job-status-data:
	@if [ -z "$(JOB_HISTORY_ID)" ]; then echo "Usage: make api-job-status-data JOB_HISTORY_ID=<n> KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@$(API_JOBS_SH); \
	get OrchestratorJobs/JobStatus/Data --data-urlencode "jobHistoryId=$(JOB_HISTORY_ID)" | jq "$$PROBE_REDACT" | jq "$$API_JOBS_REDACT"
.PHONY: api-job-history api-scheduled-jobs api-store-inventory api-job-status-data

# Run all PAM integration tests
testint-pam:
	. $(KEYFACTOR_ENV_FILE) && TF_ACC=1 go test ./keyfactor/ -run "TestInt.*PAM" -v -count=1 -timeout 120m

# Run all Certificate Authority integration tests
testint-ca:
	. $(KEYFACTOR_ENV_FILE) && TF_ACC=1 go test ./keyfactor/ -run "TestInt.*CertificateAuthority" -v -count=1 -timeout 120m

# Run all Certificate Template integration tests
testint-template:
	. $(KEYFACTOR_ENV_FILE) && TF_ACC=1 go test ./keyfactor/ -run "TestInt.*CertificateTemplate" -v -count=1 -timeout 120m

# Run PFX key type integration tests (RSA-2048/4096, ECC P-256/P-384/P-521)
testint-keytypes-pfx:
	. $(KEYFACTOR_ENV_FILE) && TF_ACC=1 go test ./keyfactor/ -run "TestIntKeyfactorCertificateResource_PFX_KeyTypes" -v -count=1 -timeout 120m

# Run CSR key type integration tests (RSA, ECC P-256/P-384/P-521, Ed25519)
testint-keytypes-csr:
	. $(KEYFACTOR_ENV_FILE) && TF_ACC=1 go test ./keyfactor/ -run "TestIntKeyfactorCertificateResource_CSR_KeyTypes" -v -count=1 -timeout 120m

# Run only the OAuth access_token-only auth integration test. The test will
# auto-fetch a token from KEYFACTOR_AUTH_CLIENT_ID/SECRET/TOKEN_URL when
# KEYFACTOR_AUTH_ACCESS_TOKEN is not pre-set.
testint-oauth-access-token:
	set -a && source $(KEYFACTOR_ENV_FILE) && set +a && \
	TF_ACC=1 KEYFACTOR_API_PATH=Keyfactor/API \
	go test -mod=mod -v -timeout 5m -run "TestIntOAuthAccessTokenAuth" ./keyfactor/

# Run all tests (unit + int + acc). Requires lab connection.
testall:
	$(MAKE) testunit
	$(MAKE) testint-check

# Lint the provider code
lint:
	@which golangci-lint > /dev/null 2>&1 || (echo "golangci-lint not found, install from https://golangci-lint.run/usage/install/"; exit 1)
	golangci-lint run ./...

# Format Go files and check for issues
check: fmt vet

vet:
	go vet ./...

fmtcheck:
	@./scripts/gofmtcheck.sh

fmt:
	gofmt -w $(GOFMT_FILES)
	terraform fmt -recursive ./examples/

debug: install
	@./scripts/gofmtcheck.sh

setversion:
	sed -i '' -e 's/VERSION = ".*"/VERSION = "$(VERSION)"/' keyfactor/version.go
	@sed -i '' -e 's/TAG_VERSION=v*.*/TAG_VERSION=v$(VERSION)/' tag.sh

tidy:
	go mod tidy

vendor:
	rm -rf vendor
	go mod vendor

vendor-dev:
	go mod tidy
	./vendor_dev.sh

## check-ga-deps: Release-hygiene gate. Refuses to proceed if VERSION is a
##   GA-shaped tag (no -rc./-alpha./-beta. suffix) while go.mod pins a
##   pre-release version of a dependency that is actually compiled into the
##   release binary. No-op for pre-release provider tags (e.g. 2.9.2-rc.1).
##   See scripts/check_ga_release_deps.sh for the full rationale.
check-ga-deps:
	@./scripts/check_ga_release_deps.sh "$(VERSION)"

## check-ga-deps-selftest: Regression check for a fixed bug in
##   check_ga_release_deps.sh's Gate 3 (replace-directive check): its
##   underlying `go list -m ... all` call must succeed the same way whether
##   vendor/ is populated (this project's normal local state after
##   ./vendor_dev.sh) or absent (e.g. a fresh CI checkout) -- previously it
##   failed with "can't compute 'all' using the vendor directory" whenever
##   vendor/ existed, even with zero replace directives present, which meant
##   `make tag` would always fail locally. Restores vendor/'s prior
##   presence/absence when done.
check-ga-deps-selftest:
	@echo "check-ga-deps-selftest: verifying Gate 3 is vendor-state-independent..."
	@had_vendor=0; [ -d vendor ] && had_vendor=1; \
	rm -rf vendor; \
	GOFLAGS=-mod=mod go list -m -f '{{if .Replace}}{{.Path}} => {{.Replace}}{{end}}' all > /dev/null || { echo "FAIL: Gate 3 command failed with vendor/ absent"; exit 1; }; \
	echo "  OK: vendor/ absent"; \
	./vendor_dev.sh > /dev/null 2>&1; \
	GOFLAGS=-mod=mod go list -m -f '{{if .Replace}}{{.Path}} => {{.Replace}}{{end}}' all > /dev/null || { echo "FAIL: Gate 3 command failed with vendor/ populated"; exit 1; }; \
	echo "  OK: vendor/ populated"; \
	if [ "$$had_vendor" -eq 0 ]; then rm -rf vendor; fi; \
	echo "check-ga-deps-selftest: PASS"

tag: check-ga-deps
	git tag -d v$(VERSION) || true
	git push origin v$(VERSION) || true
	git tag v$(VERSION) || true
	git push origin v$(VERSION) || true

showlines:
	@if [ -z "$(FILE)" ] || [ -z "$(FROM)" ] || [ -z "$(TO)" ]; then \
		echo "Usage: make showlines FILE=<path> FROM=<line> TO=<line>"; \
		exit 1; \
	fi
	@sed -n '$(FROM),$(TO)p' $(FILE) | cat -v

# ---------------------------------------------------------------------------
# Applications API debugging targets (uses KEYFACTOR_ENV_FILE credentials)
# Usage examples:
#   make api-list-applications
#   make api-get-application APP_ID=9
#   make api-create-application APP_NAME=my-app
#   make api-update-application APP_ID=9 APP_NAME=my-app APP_INTERVAL=30
#   make api-delete-application APP_ID=9
#   make api-options-application
# ---------------------------------------------------------------------------
APP_ID ?= 1
APP_NAME ?= test-application
APP_INTERVAL ?= 60
APP_DAILY_TIME ?=
APP_OVERWRITE ?= false

# Internal helper: get OAuth token from env file
define get_token
	. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN)
endef

api-list-applications:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-get-application:
	@if [ -z "$(APP_ID)" ]; then echo "Usage: make api-get-application APP_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications/$(APP_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-create-application:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"Name\":\"$(APP_NAME)\",\"OverwriteSchedules\":$(APP_OVERWRITE),\"Schedule\":{\"Interval\":{\"Minutes\":$(APP_INTERVAL)}}}" | jq .

api-update-application:
	@if [ -z "$(APP_ID)" ]; then echo "Usage: make api-update-application APP_ID=<id> [APP_NAME=...] [APP_INTERVAL=...]"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X PUT \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"Id\":$(APP_ID),\"Name\":\"$(APP_NAME)\",\"OverwriteSchedules\":$(APP_OVERWRITE),\"Schedule\":{\"Interval\":{\"Minutes\":$(APP_INTERVAL)}}}" | jq .

api-delete-application:
	@if [ -z "$(APP_ID)" ]; then echo "Usage: make api-delete-application APP_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X DELETE \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications/$(APP_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH"

api-options-application:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	echo "--- OPTIONS /Applications ---" && \
	curl -sk -i -X OPTIONS "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" 2>&1 | grep -i "^allow:" && \
	echo "--- OPTIONS /Applications/$(APP_ID) ---" && \
	curl -sk -i -X OPTIONS "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Applications/$(APP_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" 2>&1 | grep -i "^allow:"

# ---------------------------------------------------------------------------
# Certificate Store raw API debugging targets
# Used to inspect raw server responses for fields like ContainerName/ApplicationName.
# Usage examples:
#   make api-create-store-raw AGENT_ID=<guid> STORE_TYPE_ID=104 CONTAINER_NAME=tf-int-app-test
#   make api-delete-store-raw STORE_ID=<guid>
# ---------------------------------------------------------------------------
AGENT_ID     ?=
CLIENT_MACHINE ?= tf-harness-debug
CONTAINER_NAME ?= tf-int-app-test

api-create-store-raw:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStores" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"ClientMachine\":\"$(CLIENT_MACHINE)\",\"Storepath\":\"default/curl-raw-test\",\"CertStoreType\":$(STORE_TYPE_ID),\"ContainerName\":\"$(CONTAINER_NAME)\",\"AgentId\":\"$(AGENT_ID)\",\"Properties\":\"{\\\"KubeSecretType\\\":\\\"tls\\\",\\\"ServerUseSsl\\\":\\\"true\\\"}\",\"ServerUsername\":\"kubeconfig\"}" | jq .

api-delete-store-raw:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make api-delete-store-raw STORE_ID=<guid>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X DELETE \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStores/$(STORE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH"

# Read-only: GET any Command API path (relative to the API root, query string allowed) and print the body through a jq
# filter. Meant for looking at one object or at the Swagger document without a throwaway curl. Credentials reach curl
# through KF_CURL_AUTH (never on the command line); a non-2xx answer prints Command's body and exits non-zero.
#   KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab. API_PATH is required; API_JQ defaults to '.'.
#   make api-get-raw API_PATH='CertificateStores/<guid>' KEYFACTOR_ENV_FILE=~/.env_kfclab
#   make api-get-raw API_PATH='PamProviders' API_JQ='[.[] | {Id, Name, Remote}]' KEYFACTOR_ENV_FILE=~/.env_kfclab
# The Swagger (OpenAPI 3) document is API_PATH=swagger/v1/swagger.json; save it to a file (stdout) and query that, it is
# 1.5 MB. A "$" in API_JQ must be written "$$" on the make command line (make expands it before jq sees it).
API_PATH ?=
API_JQ ?= .
export API_JQ
api-get-raw:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-get-raw: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@if [ -z "$(API_PATH)" ]; then echo "Usage: make api-get-raw API_PATH=<path below the API root> [API_JQ=<jq filter>] KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@RC=1; . $(KEYFACTOR_ENV_FILE) && \
	$(KF_CURL_AUTH) \
	URL="https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/$(API_PATH)" && \
	RESPFILE=$$(mktemp) && \
	HTTP_STATUS=$$(curl -s $$CURL_TLS -o "$$RESPFILE" -w "%{http_code}" "$$URL" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFCFG") && \
	echo "HTTP_STATUS: $$HTTP_STATUS" >&2 && \
	case "$$HTTP_STATUS" in \
		2??) jq "$$API_JQ" "$$RESPFILE"; RC=$$?;; \
		*) echo "api-get-raw: GET $$URL failed with HTTP $$HTTP_STATUS. Response body:" >&2; cat "$$RESPFILE" >&2; RC=22;; \
	esac; \
	rm -f "$$RESPFILE" "$$KFCFG"; exit $$RC

# Send one request with a JSON body from stdin to any Command API path: for experiments the typed targets above do not
# cover. The HTTP status goes to stderr, the body (through jq when it is JSON) to stdout; a non-2xx answer exits non-zero.
# Credentials reach curl through KF_CURL_AUTH. It changes the lab for any method but GET: name what you create
# (tf-int-test-*) and delete it again. KEYFACTOR_ENV_FILE is REQUIRED: there is no default lab.
#   jq -n '{...}' | make api-send-raw API_METHOD=POST API_PATH=CertificateStores KEYFACTOR_ENV_FILE=~/.env_kfclab
#   make api-send-raw API_METHOD=DELETE API_PATH=CertificateStores/<guid> KEYFACTOR_ENV_FILE=~/.env_kfclab
# API_VERSION sets the x-keyfactor-api-version header (default 1); some Command v26 endpoints need 2, e.g. Agents/Approve.
API_METHOD ?= POST
API_VERSION ?= 1
api-send-raw:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-send-raw: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@if [ -z "$(API_PATH)" ]; then echo "Usage: [<json body> |] make api-send-raw API_METHOD=POST|PUT|DELETE API_PATH=<path below the API root> [API_VERSION=<x-keyfactor-api-version, default 1>] KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@RC=1; . $(KEYFACTOR_ENV_FILE) && \
	$(KF_CURL_AUTH) \
	RESPFILE=$$(mktemp) && BODYFILE=$$(mktemp) && \
	if [ "$(API_METHOD)" = "DELETE" ] || [ "$(API_METHOD)" = "GET" ]; then : > "$$BODYFILE"; else cat > "$$BODYFILE"; fi && \
	HTTP_STATUS=$$(curl -s $$CURL_TLS -o "$$RESPFILE" -w "%{http_code}" -X "$(API_METHOD)" \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/$(API_PATH)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: $(API_VERSION)" \
		-H "Content-Type: application/json" \
		-K "$$KFCFG" \
		$$([ -s "$$BODYFILE" ] && echo "--data-binary @$$BODYFILE")) && \
	echo "HTTP_STATUS: $$HTTP_STATUS" >&2 && \
	case "$$HTTP_STATUS" in \
		2??) if [ -s "$$RESPFILE" ]; then jq . "$$RESPFILE" 2>/dev/null || cat "$$RESPFILE"; fi; RC=0;; \
		*) echo "api-send-raw: $(API_METHOD) $(API_PATH) failed with HTTP $$HTTP_STATUS. Response body:" >&2; cat "$$RESPFILE" >&2; RC=22;; \
	esac; \
	rm -f "$$RESPFILE" "$$BODYFILE" "$$KFCFG"; exit $$RC

# ---------------------------------------------------------------------------
# Certificate Store Type API debugging targets
# Usage examples:
#   make api-list-store-types
#   make api-get-store-type STORE_TYPE_ID=154
# ---------------------------------------------------------------------------
STORE_TYPE_ID ?= 154

api-list-store-types:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStoreTypes" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '[.[] | {StoreType, ShortName, Name}]'

api-get-store-type:
	@if [ -z "$(STORE_TYPE_ID)" ]; then echo "Usage: make api-get-store-type STORE_TYPE_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStoreTypes/$(STORE_TYPE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '{ShortName, PasswordOptions, Properties: [.Properties[]? | {Name, Required, DefaultValue}], EntryParameters: [.EntryParameters[]? | {Name, Required, DefaultValue}]}'

# ---------------------------------------------------------------------------
# Certificate Authority API debugging targets (uses KEYFACTOR_ENV_FILE credentials)
# Usage examples:
api-list-agents:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Agents" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '[.[] | {AgentId, ClientMachine, Status, LastSeen, Capabilities}]'

#   make api-list-cas
#   make api-get-ca CA_ID=1
# ---------------------------------------------------------------------------
CA_ID ?= 1

api-list-cas:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateAuthority" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

## api-get-ca is hardened via the shared KF_API_GET recipe (see its
## definition below, next to KF_API_PUT): unlike the other api-list-*/api-get-*
## debugging targets in this file, api-get-ca is called by the
## ca_schedule_demo harness's step3/4/5 seed/verify targets, chained straight
## into api-update-ca (which is already hardened) to read-modify-write a
## CA's schedule out-of-band -- so it shares api-update-ca's credential
## exposure and hardcoded-TLS-skip fix (full-review round 4 finding #2). The
## sibling api-list-cas/api-list-cas-short/api-ca-gap-fields/api-list-agents
## targets just above are plain ad-hoc debugging aids no harness or Makefile
## target calls, so they're left as-is rather than churning unrelated code.
api-get-ca:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make api-get-ca CA_ID=<id>"; exit 1; fi
	$(call KF_API_GET,https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateAuthority/$(CA_ID))

## api-ca-secret-shape: Print, for a CA, only the SHAPE of its four write-only secret fields as Command
##   returns them: present or null, the JSON type, an object's key names, and whether a string or a
##   SecretValue is the masked form (all asterisks). Never a value. Used to tell whether a PUT that omitted a
##   secret left Command's stored credential in place (the field stays present and masked) or cleared it (null).
## Usage: make api-ca-secret-shape CA_ID=<id> KEYFACTOR_ENV_FILE=~/.env_<lab>
api-ca-secret-shape:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make api-ca-secret-shape CA_ID=<id> KEYFACTOR_ENV_FILE=~/.env_<lab>"; exit 1; fi
	@$(MAKE) --no-print-directory api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | \
	  jq -c '{LogicalName, secrets: ({ExplicitPassword, AuthCertificate, AuthCertificatePassword, ClientSecret} | with_entries(.value |= ({present: (. != null), type: type} + (if type == "object" then {keys: keys, secret_value_present: (has("SecretValue") and .SecretValue != null), secret_value_masked: ((.SecretValue // "") | tostring | test("^\\*+$$"))} elif type == "string" then {masked: test("^\\*+$$"), empty: (. == "")} else {} end))))}'

## api-snapshot-cas: READ-ONLY. Write a normalized snapshot of every CA of a lab to OUT (one JSON array sorted by Id, keys
##   sorted), to diff before and after a run that must leave the lab's CAs as they were. The write-only secret fields
##   (ExplicitPassword, AuthCertificatePassword, ClientSecret) are reduced to their shape (present, type, key names,
##   masked) and every SecretValue is dropped, so the file holds no credential; AuthCertificate keeps its metadata
##   (Thumbprint, ...), which is what changes when a certificate is replaced. Prints the CA count and the file's sha256.
## Usage: make api-snapshot-cas OUT=<file> KEYFACTOR_ENV_FILE=~/.env_<lab>
##        diff <before> <after>      (no output means the CAs are as they were)
api-snapshot-cas:
	@if [ -z "$(OUT)" ]; then echo "Usage: make api-snapshot-cas OUT=<file> KEYFACTOR_ENV_FILE=~/.env_<lab>"; exit 1; fi
	@IDS=$$($(MAKE) --no-print-directory api-list-cas KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | jq -r '.[].Id') && \
	 test -n "$$IDS" || { echo "api-snapshot-cas: no CA ids returned"; exit 1; }; \
	 TMP=$$(mktemp) && chmod 600 "$$TMP" && \
	 for id in $$IDS; do \
	   $(MAKE) --no-print-directory api-get-ca CA_ID=$$id KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) | jq -c ' \
	     def shape: if . == null then null else {present: true, type: type, keys: (if type == "object" then keys else null end), \
	       masked: ((if type == "object" then (.SecretValue // "") else . end) | tostring | test("^\\*+$$"))} end; \
	     .ExplicitPassword |= shape | .AuthCertificatePassword |= shape | .ClientSecret |= shape | \
	     del(.. | .SecretValue?)' >> "$$TMP" || { rm -f "$$TMP"; echo "api-snapshot-cas: GET of CA $$id failed"; exit 1; }; \
	 done && \
	 jq -s -S 'sort_by(.Id)' "$$TMP" > "$(OUT)" && rm -f "$$TMP" && chmod 600 "$(OUT)" && \
	 echo "snapshot: $$(jq length "$(OUT)") CAs -> $(OUT) (sha256 $$(shasum -a 256 "$(OUT)" | cut -c1-12))"

## api-ca-gateway-trust: READ-ONLY. Does the gateway of an existing CA accept a token of the lab's OWN OAuth client (the
##   KEYFACTOR_AUTH_CLIENT_ID/SECRET of the env file), which is what ca_secret_probe's `live` variant would give Command
##   as the probe CA's credential? One GET of the CA (its host and scope are read), one token request with that scope
##   (the secret travels in a mode-600 curl config, never on a command line), one GET of the gateway's CA list
##   (<HostName>/ejbca-rest-api/v1/ca, a route that needs authentication; the base URL answers 404 to everyone) with the
##   bearer token, and the same GET with no token and with a junk token as controls. Prints the HTTP status and the
##   WWW-Authenticate header of each (never the token). A 200 means the gateway accepted the token. A 401 like the
##   controls' means it did not; the gateway's own log gives the reason (on the labs: "The request has a valid Bearer
##   header, but the issuer of the token is not registered"), and the live probe cannot pass Command's connection test
##   there. Nothing is created or modified, on the lab or on the gateway.
##   The CA's TokenURL comes from a Command record, so the secret is sent to it only when its host is the host of the
##   env file's KEYFACTOR_AUTH_TOKEN_URL or is listed in KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST (env file; spaces or
##   commas), and only over https (scripts/token-url-host-check.sh). The CA's HostName is used only over https and
##   when its host is listed in KEYFACTOR_GATEWAY_HOST_ALLOWLIST (env file; spaces or commas; see
##   terraform/lab-env.example). The CA's Scope is URL-encoded before it is put in the token request. TLS verification
##   follows KEYFACTOR_SKIP_VERIFY and KEYFACTOR_CA_CERT (KF_CURL_TLS), for the token request and the gateway requests
##   alike.
## Usage: make api-ca-gateway-trust CA_ID=<id of a CA that uses the gateway> KEYFACTOR_ENV_FILE=~/.env_<lab>
api-ca-gateway-trust:
	@if [ -z "$(CA_ID)" ]; then echo "Usage: make api-ca-gateway-trust CA_ID=<id> KEYFACTOR_ENV_FILE=~/.env_<lab>"; exit 1; fi
	@R=$$($(MAKE) --no-print-directory api-get-ca CA_ID=$(CA_ID) KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)) && \
	 GWHOST=$$(jq -r .HostName <<<"$$R") && TOK=$$(jq -r .TokenURL <<<"$$R") && SCOPE=$$(jq -r '(.Scope // "") | @uri' <<<"$$R") && unset R && \
	 case "$$SCOPE" in *[[:cntrl:]\"\\]*) echo "api-ca-gateway-trust: the Scope of CA $(CA_ID) cannot be used"; exit 1;; esac && \
	 . $(KEYFACTOR_ENV_FILE) && \
	 { KEYFACTOR_GATEWAY_HOST_ALLOWLIST="$${KEYFACTOR_GATEWAY_HOST_ALLOWLIST:-}" scripts/token-url-host-check.sh --gateway "$$GWHOST" || { echo "api-ca-gateway-trust: not using the HostName of CA $(CA_ID)"; exit 1; }; } && \
	 GW="$$GWHOST/ejbca-rest-api/v1/ca" && unset GWHOST && \
	 { KEYFACTOR_AUTH_TOKEN_URL="$$KEYFACTOR_AUTH_TOKEN_URL" KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST="$${KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST:-}" scripts/token-url-host-check.sh "$$TOK" || { echo "api-ca-gateway-trust: not sending the lab's client secret to the TokenURL of CA $(CA_ID)"; exit 1; }; } && \
	 $(KF_CURL_TLS) \
	 CFG=$$(mktemp "$${TMPDIR:-/tmp}/kf-gw.XXXXXX") && chmod 600 "$$CFG" && trap 'rm -f "$$CFG"' EXIT && \
	 ACCESS=$$(printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s&scope=%s"\n' "$$KEYFACTOR_AUTH_CLIENT_ID" "$$KEYFACTOR_AUTH_CLIENT_SECRET" "$$SCOPE" | curl -s $$CURL_TLS -X POST "$$TOK" -K - | jq -r '.access_token // empty') && \
	 test -n "$$ACCESS" || { echo "api-ca-gateway-trust: the token endpoint of CA $(CA_ID) gave no access token for the lab's client"; exit 1; } && \
	 printf 'header = "Authorization: Bearer %s"\n' "$$ACCESS" > "$$CFG" && unset ACCESS && \
	 echo "CA $(CA_ID): gateway $$GW (scope '$$SCOPE')" && \
	 echo "  lab client's token : $$(curl -s $$CURL_TLS -o /dev/null -D - -K "$$CFG" "$$GW" | tr -d '\r' | grep -iE '^(HTTP/|www-authenticate:)' | sed -E 's/^[Ww][Ww][Ww]-[Aa]uthenticate:/www-authenticate:/' | tr '\n' ' ')" && \
	 echo "  control, no token  : $$(curl -s $$CURL_TLS -o /dev/null -D - "$$GW" | tr -d '\r' | grep -iE '^(HTTP/|www-authenticate:)' | sed -E 's/^[Ww][Ww][Ww]-[Aa]uthenticate:/www-authenticate:/' | tr '\n' ' ')" && \
	 echo "  control, junk token: $$(curl -s $$CURL_TLS -o /dev/null -D - -H 'Authorization: Bearer not-a-token' "$$GW" | tr -d '\r' | grep -iE '^(HTTP/|www-authenticate:)' | sed -E 's/^[Ww][Ww][Ww]-[Aa]uthenticate:/www-authenticate:/' | tr '\n' ' ')" && \
	 echo "  (401 for the lab client's token as for the controls: the gateway did not accept it. Why is in the gateway's own log, e.g. kubectl logs of its pod: \"the issuer of the token is not registered\".)"

api-list-cas-short:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateAuthority" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '[.[] | {Id, LogicalName, HostName, CAType, Standalone, Remote}]'

## api-ca-gap-fields: Show the fields missing from the provider for the first CA (UseForEnrollment,
##   CertificateCleanupEnabled, DeleteWithArchivedKey, TimeAfterExpiration, TimeAfterExpirationUnits).
api-ca-gap-fields:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateAuthority/$${CA_ID:-1}" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '{UseForEnrollment, CertificateCleanupEnabled, DeleteWithArchivedKey, TimeAfterExpiration, TimeAfterExpirationUnits}'

# KF_API_PUT: shared canned recipe for a stdin-body PUT against a Command API
# endpoint, parameterized on the full target URL ($(1)). api-update-ca and
# api-update-template both call this -- they were previously two
# byte-for-byte-identical ~20-line recipes (api-update-template's own comment
# said "mirrors api-update-ca") differing only in this URL, which meant the
# security-sensitive credential-handling block below had to be hand-patched
# in two places every time it changed (as it just was, twice, to add the
# HTTP-status gate below). Deduping to one edit point makes that impossible
# to reintroduce (full-review round 2 advisory A).
#
# Usage: make api-get-ca CA_ID=1 | make api-update-ca
#
# TLS verification is controlled by KEYFACTOR_SKIP_VERIFY (set in
# KEYFACTOR_ENV_FILE): only "true" adds curl's -k; anything else leaves
# verification on. KEYFACTOR_CA_CERT may additionally point at a CA bundle
# to trust via --cacert. Client credentials and the resulting bearer token
# never appear on curl's command line (and so never in the process table any
# other local user on a shared machine could read via `ps`) -- they're
# written to a curl -K config file created with `mktemp` + `chmod 600` and
# removed immediately after use.
#
# KF_CURL_AUTH (the credential-handling preamble below) lives in
# terraform/kf-curl-auth.mk, shared with terraform/demo-common.mk's own
# lab-oob-* targets -- full-review round 3 advisory: that demo-side copy and
# this one were the last remaining byte-identical duplicate of this
# security-sensitive block. A dedicated file (rather than including
# demo-common.mk itself) keeps this Makefile from also inheriting
# demo-common.mk's PROVIDER_ROOT/TF/LAB_ENV variables and demo-only targets.
include terraform/kf-curl-auth.mk
#
# HTTP-status gating (full-review round 2 finding #3): the HTTP status is
# captured via curl -w into $$HTTP_STATUS and written to STDERR, never
# interleaved with the response body on stdout (a prior version used `curl -w
# "\nHTTP_STATUS: %{http_code}\n" | jq .`, which appended non-JSON trailing
# text to stdout that made jq fail on a SUCCESSFUL PUT). But that fix alone
# left the target's exit code coming from `jq . "$$RESPFILE"` parsing
# whatever body Command returned -- and jq happily parses an error response
# body (or an empty one) and exits 0, so a rejected PUT (expired OAuth
# secret -> "Bearer null" -> 401; a 400 on a malformed CA/template body) still
# made the recipe exit 0. Callers that gate on this target's exit code (e.g.
# ca_schedule_demo's step3/4/5-seed targets, whose own comments say they
# exist specifically so callers CAN check that exit code) would then proceed
# past a seed that silently never happened, corrupting the harness's verdict
# for whatever downstream regression it was trying to demonstrate. Gating
# explicitly on $$HTTP_STATUS's first digit closes that gap: only a 2xx
# response is treated as success.
define KF_API_PUT
	@. $(KEYFACTOR_ENV_FILE) && \
	$(KF_CURL_AUTH) \
	BODY=$$(cat) && \
	RESPFILE=$$(mktemp) && \
	HTTP_STATUS=$$(curl -s $$CURL_TLS -o "$$RESPFILE" -w "%{http_code}" -X PUT \
		"$(1)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFCFG" \
		-d "$$BODY") && \
	echo "HTTP_STATUS: $$HTTP_STATUS" >&2 && \
	case "$$HTTP_STATUS" in \
		2??) jq . "$$RESPFILE"; RC=$$?;; \
		*) echo "KF_API_PUT: PUT to $(1) failed with HTTP $$HTTP_STATUS. Response body:" >&2; cat "$$RESPFILE" >&2; RC=22;; \
	esac; \
	rm -f "$$RESPFILE" "$$KFCFG"; exit $$RC
endef

# KF_API_GET: shared canned recipe for a read-only GET against a Command API
# endpoint, parameterized on the full target URL ($(1)). The GET-side
# counterpart of KF_API_PUT above -- same KF_CURL_AUTH preamble (gated TLS,
# mktemp+chmod-600 curl -K config so credentials/bearer token never appear on
# curl's argv/in `ps`), same HTTP-status gate so a failed GET (expired OAuth
# secret, bad ID) exits non-zero instead of jq silently parsing an error body
# and returning 0. Introduced so api-get-ca -- called out-of-band by the
# ca_schedule_demo harness's step3/4/5 seed/verify targets, piped straight
# into the already-hardened api-update-ca -- gets the same credential
# handling instead of the ad-hoc `curl -sk` + argv-token pattern the other
# plain debugging api-list-*/api-get-* targets in this file still use
# (full-review round 4 finding #2).
#
# Usage: make api-get-ca CA_ID=1
define KF_API_GET
	@. $(KEYFACTOR_ENV_FILE) && \
	$(KF_CURL_AUTH) \
	RESPFILE=$$(mktemp) && \
	HTTP_STATUS=$$(curl -s $$CURL_TLS -o "$$RESPFILE" -w "%{http_code}" \
		"$(1)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFCFG") && \
	case "$$HTTP_STATUS" in \
		2??) jq . "$$RESPFILE"; RC=$$?;; \
		*) echo "KF_API_GET: GET $(1) failed with HTTP $$HTTP_STATUS. Response body:" >&2; cat "$$RESPFILE" >&2; RC=22;; \
	esac; \
	rm -f "$$RESPFILE" "$$KFCFG"; exit $$RC
endef

# api-update-ca: PUT /CertificateAuthority?forceSave=true using the CA JSON
# snapshot piped via stdin. Useful for verifying the correct PUT URL (no ID
# in path). See KF_API_PUT above for the shared implementation.
api-update-ca:
	$(call KF_API_PUT,https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/CertificateAuthority?forceSave=true)

## testint-ca-snapshot: Capture current CA state to /tmp/ca_snapshot_<CA_ID>.json.
##   Usage: make testint-ca-snapshot [CA_ID=1]
testint-ca-snapshot:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/CertificateAuthority/$(CA_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq . | tee /tmp/ca_snapshot_$(CA_ID).json
	@echo "Snapshot saved to /tmp/ca_snapshot_$(CA_ID).json"

## testint-ca-diff: Run the CA update test and diff CA state before/after.
##   Usage: make testint-ca-diff [CA_ID=1]
##   Saves before snapshot to /tmp/ca_before_<CA_ID>.json, after to /tmp/ca_after_<CA_ID>.json.
testint-ca-diff:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/CertificateAuthority/$(CA_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq . > /tmp/ca_before_$(CA_ID).json
	@echo "Before snapshot saved to /tmp/ca_before_$(CA_ID).json"
	$(MAKE) testint-run TEST_NAME=TestIntKeyfactorCertificateAuthorityResourceUpdate 2>&1 | tee /tmp/ca_test_output.txt; \
	. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}/CertificateAuthority/$(CA_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq . > /tmp/ca_after_$(CA_ID).json
	@echo "After snapshot saved to /tmp/ca_after_$(CA_ID).json"
	@echo "=== CA diff (before vs after) ==="
	@diff /tmp/ca_before_$(CA_ID).json /tmp/ca_after_$(CA_ID).json || true

## api-ca-schema-diff: Compare GET response fields vs PUT request fields from live Swagger.
##   Prints: fields only in GET (read-only), fields only in PUT (write-only), fields in both.
##   Useful for identifying provider gaps.
api-ca-schema-diff:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	JQ_FILTER=$$'(.components.schemas["Keyfactor.Web.KeyfactorApi.Models.CertificateAuthorities.CertificateAuthorityResponse"].properties | keys) as $$get | (.components.schemas["Keyfactor.Web.KeyfactorApi.Models.CertificateAuthorities.CertificateAuthorityRequest"].properties | keys) as $$put | {"GET_only_readonly": [$$get[] | select(. as $$k | $$put | index($$k) | not)], "PUT_only_writeonly": [$$put[] | select(. as $$k | $$get | index($$k) | not)], "in_both": [$$get[] | select(. as $$k | $$put | index($$k))]}' && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/swagger/v1/swagger.json" \
		-K "$$KFAUTH" | jq "$$JQ_FILTER"

# ---------------------------------------------------------------------------
# PAM Providers API debugging targets (uses KEYFACTOR_ENV_FILE credentials)
# Usage examples:
#   make api-list-pam-providers
#   make api-get-pam-provider PAM_ID=1
#   make api-list-pam-provider-types
#   make api-get-pam-provider-type PAM_TYPE_ID=c09bbfa5-a081-4194-9dd2-31f3cc3fabcc
#   make api-delete-pam-provider PAM_ID=1
#   make api-delete-pam-provider-type PAM_TYPE_ID=<guid>
# ---------------------------------------------------------------------------
PAM_ID ?= 1
PAM_TYPE_ID ?=
PAM_NAME ?= test-pam-provider
PAM_TYPE_GUID ?=

api-list-pam-providers:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-get-pam-provider:
	@if [ -z "$(PAM_ID)" ]; then echo "Usage: make api-get-pam-provider PAM_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders/$(PAM_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-delete-pam-provider:
	@if [ -z "$(PAM_ID)" ]; then echo "Usage: make api-delete-pam-provider PAM_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X DELETE \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders/$(PAM_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH"

api-list-pam-provider-types:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders/Types" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-get-pam-provider-type:
	@if [ -z "$(PAM_TYPE_ID)" ]; then echo "Usage: make api-get-pam-provider-type PAM_TYPE_ID=<guid>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders/Types/$(PAM_TYPE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-delete-pam-provider-type:
	@if [ -z "$(PAM_TYPE_ID)" ]; then echo "Usage: make api-delete-pam-provider-type PAM_TYPE_ID=<guid>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X DELETE \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/PamProviders/Types/$(PAM_TYPE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH"

TEMPLATE_ID ?= 1

api-list-templates:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Templates" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

api-get-template:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Templates/$(TEMPLATE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

# api-update-template: PUT /Templates with a raw JSON body (UpdateTemplateArg
#   shape) piped via stdin -- mirrors api-update-ca via the shared KF_API_PUT
#   define above. Used to seed/restore a template's state directly, bypassing
#   Terraform (e.g. byte-for-byte restoration of a shared lab template after a
#   demo run touches it).
api-update-template:
	$(call KF_API_PUT,https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Templates)

# Certificate API targets
#   make api-list-certs                              list 5 most recent certs
#   make api-get-cert CERT_ID=123                    get certificate context by ID
#   make api-download-cert CERT_ID=123               download cert as P7B (base64 JSON)
#   make api-inspect-cert-download CERT_ID=123       download P7B and hex-dump raw bytes (BER investigation)
#   make api-recover-cert CERT_ID=123                recover cert+key as STORE format
#   make api-recover-cert-pfx CERT_ID=123            recover cert+key as PFX (base64 JSON)
#   make api-inspect-cert-recover-pfx CERT_ID=123    recover PFX and hex-dump raw PKCS#12 bytes
#   make api-recover-cert-pem CERT_ID=123       recover cert+key as PEM
CERT_ID ?=
CERT_PASSWORD ?= Tftest123456

CERT_QUERY ?=

api-list-certs:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	QUERY="pq.returnLimit=10&pq.sortAscending=0&pq.includeParameters=IncludeHasPrivateKey"; \
	if [ -n "$(CERT_QUERY)" ]; then QUERY="$$QUERY&pq.queryString=$(CERT_QUERY)"; fi; \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates?$$QUERY" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '[.[] | {Id, IssuedCN, Thumbprint, HasPrivateKey}]'

api-get-cert:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-get-cert CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/$(CERT_ID)?IncludeHasPrivateKey=true&IncludeMetadata=true" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

# Delete one certificate from Command outside Terraform (DELETE /Certificates/{id}), to test how a resource handles
# a certificate that is gone. Guarded: it refuses unless the certificate's IssuedCN starts with CERT_DELETE_CN_PREFIX
# (default "tf-"), so it cannot remove a certificate a person enrolled. KEYFACTOR_ENV_FILE is REQUIRED.
#   make api-delete-cert CERT_ID=<id> KEYFACTOR_ENV_FILE=~/.env_<lab>
CERT_DELETE_CN_PREFIX ?= tf-
api-delete-cert:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-delete-cert: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-delete-cert CERT_ID=<id> KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@CN=$$($(MAKE) -s --no-print-directory api-get-raw API_PATH='Certificates/$(CERT_ID)' API_JQ='.IssuedCN // ""' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) 2>/dev/null | jq -r .) && \
	 case "$$CN" in \
	   "$(CERT_DELETE_CN_PREFIX)"*) echo "api-delete-cert: deleting certificate $(CERT_ID) (IssuedCN $$CN)";; \
	   *) echo "api-delete-cert: refusing: certificate $(CERT_ID) has IssuedCN '$$CN', which does not start with '$(CERT_DELETE_CN_PREFIX)'"; exit 1;; \
	 esac && \
	 $(MAKE) -s --no-print-directory api-send-raw API_METHOD=DELETE API_PATH='Certificates/$(CERT_ID)' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

# Delete one leftover security identity from Command outside Terraform (DELETE /Security/Identities/{id}), e.g. one a
# failed post-test destroy left behind. Guarded: it looks the identity up in GET /Security/Identities and refuses unless
# exactly one identity has that Id and its AccountName starts with "tf-int-" or "tf-demo-", so it cannot remove an
# identity a person created. The DELETE's HTTP status is printed (HTTP_STATUS: on stderr); a non-2xx answer prints
# Command's body and exits non-zero. KEYFACTOR_ENV_FILE is REQUIRED.
#   make api-delete-security-identity ID=<id> KEYFACTOR_ENV_FILE=~/.env_<lab>
ID ?=
api-delete-security-identity:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-delete-security-identity: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@case "$(ID)" in ''|*[!0-9]*) echo "Usage: make api-delete-security-identity ID=<numeric id> KEYFACTOR_ENV_FILE=<env file>"; exit 1;; esac
	@NAMES=$$($(MAKE) -s --no-print-directory api-get-raw API_PATH='Security/Identities' API_JQ='[.[] | select(.Id == $(ID)) | .AccountName // ""]' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) 2>/dev/null) || { echo "api-delete-security-identity: GET Security/Identities failed; refusing"; exit 1; }; \
	 COUNT=$$(printf '%s' "$$NAMES" | jq 'length') && \
	 if [ "$$COUNT" != "1" ]; then echo "api-delete-security-identity: refusing: $$COUNT identities have Id $(ID)"; exit 1; fi && \
	 NAME=$$(printf '%s' "$$NAMES" | jq -r '.[0]') && \
	 case "$$NAME" in \
	   tf-int-*|tf-demo-*) echo "api-delete-security-identity: deleting security identity $(ID) (AccountName $$NAME)";; \
	   *) echo "api-delete-security-identity: refusing: identity $(ID) has AccountName '$$NAME', which does not start with 'tf-int-' or 'tf-demo-'"; exit 1;; \
	 esac && \
	 $(MAKE) -s --no-print-directory api-send-raw API_METHOD=DELETE API_PATH='Security/Identities/$(ID)' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE)

# Change a certificate collection's query outside Terraform: GET /CertificateCollections/{id}, then a raw
# PUT /CertificateCollections with the same Name, Description, DuplicationField, ShowOnDashboard and Favorite and
# Query=COLLECTION_QUERY. Used to check that the provider reports an out-of-band query edit as drift. GET has no
# Query field (only the normalized Content), which is why the PUT sends the other fields from the GET.
# KEYFACTOR_ENV_FILE is REQUIRED.
#   make api-collection-set-query COLLECTION_ID=<id> COLLECTION_QUERY='CN -contains "oob"' KEYFACTOR_ENV_FILE=~/.env_<lab>
COLLECTION_ID ?=
COLLECTION_QUERY ?=
export COLLECTION_QUERY
api-collection-set-query:
	@if [ "$(origin KEYFACTOR_ENV_FILE)" = "file" ]; then echo "api-collection-set-query: pass KEYFACTOR_ENV_FILE=<env file of the lab> explicitly (there is no default lab)"; exit 1; fi
	@if [ -z "$(COLLECTION_ID)" ] || [ -z "$$COLLECTION_QUERY" ]; then echo "Usage: make api-collection-set-query COLLECTION_ID=<id> COLLECTION_QUERY=<query> KEYFACTOR_ENV_FILE=<env file>"; exit 1; fi
	@set -o pipefail; $(MAKE) -s --no-print-directory api-get-raw API_PATH='CertificateCollections/$(COLLECTION_ID)' KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) 2>/dev/null \
	 | jq -c --arg q "$$COLLECTION_QUERY" '{Id, Name, Description, Query: $$q, DuplicationField, ShowOnDashboard, Favorite}' \
	 | $(MAKE) -s --no-print-directory api-send-raw API_METHOD=PUT API_PATH=CertificateCollections KEYFACTOR_ENV_FILE=$(KEYFACTOR_ENV_FILE) \
	 | jq -c '{Id, Name, Description, Content}'

api-download-cert:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-download-cert CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Download" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "x-certificateformat: P7B" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"CertID\": $(CERT_ID), \"IncludeChain\": true}" | head -200

api-inspect-cert-download:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-inspect-cert-download CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	RESP=$$(curl -sk -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Download" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "x-certificateformat: P7B" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"CertID\": $(CERT_ID), \"IncludeChain\": true}") && \
	B64=$$(echo "$$RESP" | jq -r '.Content // empty') && \
	if [ -z "$$B64" ] || [ "$$B64" = "null" ]; then echo "No Content field. Full response:"; echo "$$RESP" | jq .; exit 1; fi && \
	TMPF=$$(mktemp /tmp/cert-download-XXXXXX.bin) && \
	printf '%s' "$$B64" | tr -d '\n' | base64 -d > "$$TMPF" && \
	echo "=== P7B download for cert $(CERT_ID) ===" && \
	echo "Decoded: $$(wc -c < $$TMPF | tr -d ' ') bytes" && \
	echo "First 64 bytes:" && xxd -l 64 "$$TMPF" && \
	echo "Last 16 bytes:" && tail -c 16 "$$TMPF" | xxd && \
	rm -f "$$TMPF"

api-recover-cert:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-recover-cert CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Recover" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d '{"CertID": $(CERT_ID), "Password": "$(CERT_PASSWORD)", "IncludeChain": true}' | head -200

api-recover-cert-pfx:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-recover-cert-pfx CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Recover" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d '{"CertID": $(CERT_ID), "Password": "$(CERT_PASSWORD)", "IncludeChain": true, "CertFormat": "PFX"}' | head -200

api-inspect-cert-recover-pfx:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-inspect-cert-recover-pfx CERT_ID=<id> [CERT_PASSWORD=Tftest123456]"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	RESP=$$(curl -sk -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Recover" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "x-certificateformat: PFX" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d "{\"CertID\": $(CERT_ID), \"Password\": \"$(CERT_PASSWORD)\", \"IncludeChain\": true}") && \
	echo "=== JSON keys ===" && echo "$$RESP" | jq 'keys' && \
	B64=$$(echo "$$RESP" | jq -r '.PFX // .PKCS12Blob // .Content // empty') && \
	if [ -z "$$B64" ] || [ "$$B64" = "null" ]; then echo "No PFX blob found. Full response:"; echo "$$RESP" | jq .; exit 1; fi && \
	TMPF=$$(mktemp /tmp/cert-recover-XXXXXX.bin) && \
	printf '%s' "$$B64" | tr -d '\n' | base64 -d > "$$TMPF" && \
	OUTF=/tmp/cert-recover-$(CERT_ID).pfx && cp "$$TMPF" "$$OUTF" && rm -f "$$TMPF" && \
	echo "=== PKCS#12 recover for cert $(CERT_ID) ===" && \
	echo "Saved: $$OUTF" && \
	echo "Decoded: $$(wc -c < $$OUTF | tr -d ' ') bytes" && \
	echo "First 64 bytes:" && xxd -l 64 "$$OUTF" && \
	echo "Last 16 bytes:" && tail -c 16 "$$OUTF" | xxd && \
	echo "=== openssl pkcs12 parse ===" && \
	openssl pkcs12 -in "$$OUTF" -passin "pass:$(CERT_PASSWORD)" -noenc 2>&1 || true

api-recover-cert-pem:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-recover-cert-pem CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk -w "\nHTTP_STATUS: %{http_code}\n" -X POST \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/Recover" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-H "Content-Type: application/json" \
		-K "$$KFAUTH" \
		-d '{"CertID": $(CERT_ID), "Password": "$(CERT_PASSWORD)", "IncludeChain": true, "CertFormat": "PEM"}' | head -200

# ---------------------------------------------------------------------------
# Enrollment pattern API targets
#   make api-list-enrollment-patterns             list all enrollment patterns
#   make api-get-enrollment-pattern EP_ID=<id>   get pattern details (KeyInfo, CAs, etc.)
# ---------------------------------------------------------------------------
EP_ID ?= 1

api-list-enrollment-patterns:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/EnrollmentPatterns" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

## lab-leftovers-ep: List enrollment patterns and security roles whose names
## start with tf-demo, tf-int, "Demo Pattern" or EnrollmentPatternDemo (test and
## enrollment_pattern_demo leftovers). Read-only.
## Usage: make lab-leftovers-ep KEYFACTOR_ENV_FILE=~/.env_<lab>
lab-leftovers-ep:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	echo "Enrollment patterns:" && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/EnrollmentPatterns?ReturnLimit=1000" \
		-H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq -r '[.[] | select(.Name | test("^tf-(demo|int)|^Demo Pattern|^EnrollmentPatternDemo"; "i"))] | "  count=\(length)", (.[] | "  \(.Id) \(.Name)")' && \
	echo "Security roles:" && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Security/Roles?ReturnLimit=1000" \
		-H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 2" \
		-K "$$KFAUTH" | jq -r '[.[] | select(.Name | test("^tf-(demo|int)|^Demo Pattern|^EnrollmentPatternDemo"; "i"))] | "  count=\(length)", (.[] | "  \(.Id) \(.Name)")'

api-get-enrollment-pattern:
	@if [ -z "$(EP_ID)" ]; then echo "Usage: make api-get-enrollment-pattern EP_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/EnrollmentPatterns/$(EP_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

# ---------------------------------------------------------------------------
# PFX enrollment API targets: raw curl against POST /Enrollment/PFX
# Tests all supported key type + size combinations.
#
# RSA:
#   make api-enroll-pfx-rsa-2048  EP_ID=1   RSA 2048
#   make api-enroll-pfx-rsa-3072  EP_ID=1   RSA 3072
#   make api-enroll-pfx-rsa-4096  EP_ID=1   RSA 4096
#   make api-enroll-pfx-rsa-8192  EP_ID=1   RSA 8192
#
# ECC (KeyLength only; curve inferred from size):
#   make api-enroll-pfx-ecc-p256  EP_ID=1   ECC P-256  (KeyLength=256)
#   make api-enroll-pfx-ecc-p384  EP_ID=1   ECC P-384  (KeyLength=384)
#   make api-enroll-pfx-ecc-p521  EP_ID=1   ECC P-521  (KeyLength=521)
#
# ECC (KeyLength + Curve OID both set):
#   make api-enroll-pfx-ecc-p256-both EP_ID=1
#   make api-enroll-pfx-ecc-p384-both EP_ID=1
#   make api-enroll-pfx-ecc-p521-both EP_ID=1
#
# ECC (debugging variants):
#   make api-enroll-pfx-ecc-curve EP_ID=1   KeyType=ECC + Curve OID only (no KeyLength)
#   make api-enroll-pfx-ecc-nokey EP_ID=1   Curve OID only, no KeyType
#
# Ed:
#   make api-enroll-pfx-ed25519   EP_ID=1
#   make api-enroll-pfx-ed448     EP_ID=1
#
# Verify issued cert:
#   make api-check-cert-key CERT_ID=<n>     show KeyAlgorithm/KeySize/Curve
#
# Defaults: EP_ID=1  ENROLL_CA=Sub-CA  ENROLL_CN=tf-curl-debug-ecc.example.com
# Override: make api-enroll-pfx-ecc-p256 EP_ID=2 ENROLL_CA="MyCA" ENROLL_CN="test.example.com"
# ---------------------------------------------------------------------------
ENROLL_CA     ?= Sub-CA
ENROLL_CN     ?= tf-curl-debug-ecc.example.com
ENROLL_PW     ?= Tftest123456
P256_OID      := 1.2.840.10045.3.1.7
P384_OID      := 1.3.132.0.34
P521_OID      := 1.3.132.0.35

# Internal helper: token + curl enrollment + jq summary.
# Each target sets BODY shell var then calls this shared block.
# NOTE: GNU Make $(call) splits on commas so we avoid it; use explicit targets instead.
_ENROLL_HDR = -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 2" -H "x-certificateformat: PFX" -H "Content-Type: application/json"
_ENROLL_JQ  = jq '{disposition: .CertificateInformation.RequestDisposition, id: .CertificateInformation.KeyfactorId, msg: .CertificateInformation.DispositionMessage, err: .Message}'

# --- RSA ---
api-enroll-pfx-rsa-2048:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":2048,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-rsa-3072:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":3072,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-rsa-4096:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":4096,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-rsa-8192:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":8192,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-rsa: api-enroll-pfx-rsa-2048

# --- ECC (KeyLength only ; P-256/P-384/P-521 inferred from size) ---
api-enroll-pfx-ecc-p256:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":256,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ecc-p384:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":384,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ecc-p521:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":521,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- ECC (KeyLength + Curve OID both set) ---
api-enroll-pfx-ecc-p256-both:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":256,\"Curve\":\"$(P256_OID)\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ecc-p384-both:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":384,\"Curve\":\"$(P384_OID)\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ecc-p521-both:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"KeyLength\":521,\"Curve\":\"$(P521_OID)\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- ECC (Curve OID only, no KeyLength; for comparison/debugging) ---
api-enroll-pfx-ecc-curve:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"ECC\",\"Curve\":\"$(P256_OID)\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ecc-keylen: api-enroll-pfx-ecc-p256

api-enroll-pfx-ecc-nokey:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"Curve\":\"$(P256_OID)\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 (EnrollmentPatternId) ---
api-enroll-pfx-ed25519:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed25519\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed448\",\"KeyLength\":448,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 (Template name; UI uses this form; compare against EnrollmentPatternId) ---
ENROLL_TEMPLATE ?= Server_tlsServerAuth-1y

api-enroll-pfx-ed25519-tmpl:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"Template\":\"$(ENROLL_TEMPLATE)\",\"KeyType\":\"Ed25519\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448-tmpl:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"Template\":\"$(ENROLL_TEMPLATE)\",\"KeyType\":\"Ed448\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 (Template + EnrollmentPatternId both set) ---
api-enroll-pfx-ed25519-both:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"Template\":\"$(ENROLL_TEMPLATE)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed25519\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448-both:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"Template\":\"$(ENROLL_TEMPLATE)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed448\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 as AlternativeKeyType (hybrid cert; primary=RSA 2048) ---
api-enroll-pfx-ed25519-altkey:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":2048,\"AlternativeKeyType\":\"Ed25519\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448-altkey:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"RSA\",\"KeyLength\":2048,\"AlternativeKeyType\":\"Ed448\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 with explicit KeyLength ---
api-enroll-pfx-ed25519-255:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed25519\",\"KeyLength\":255,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed25519-256:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed25519\",\"KeyLength\":256,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448-448:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed448\",\"KeyLength\":448,\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Ed25519 / Ed448 with API version 1 (compare against version 2) ---
_ENROLL_HDR_V1 = -H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: 1" -H "x-certificateformat: PFX" -H "Content-Type: application/json"

api-enroll-pfx-ed25519-v1:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed25519\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR_V1) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

api-enroll-pfx-ed448-v1:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	BODY="{\"Subject\":\"CN=$(ENROLL_CN)\",\"CertificateAuthority\":\"$(ENROLL_CA)\",\"EnrollmentPatternId\":$(EP_ID),\"KeyType\":\"Ed448\",\"Password\":\"$(ENROLL_PW)\",\"IncludeChain\":true,\"Timestamp\":\"$$(date -u +%Y-%m-%dT%H:%M:%S.000Z)\"}" && \
	curl -sk -X POST "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Enrollment/PFX" $(_ENROLL_HDR_V1) -K "$$KFAUTH" -d "$$BODY" | $(_ENROLL_JQ)

# --- Check key type of any issued cert ---
api-check-cert-key:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make api-check-cert-key CERT_ID=<id>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/Certificates/$(CERT_ID)?IncludeHasPrivateKey=true" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" \
		| jq '{Id, IssuedCN, KeyAlgorithm, KeySizeInBits, Curve}'

# Certificate store targets
#   make api-list-cert-stores                    list certificate stores (up to 10)
#   make api-list-cert-stores STORE_QUERY=<q>    list stores filtered by query (e.g. STORE_QUERY=K8SCert)
#   make api-get-cert-store STORE_ID=<guid>      get a specific store by GUID
STORE_QUERY ?=
api-list-cert-stores:
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	QUERY="certificateStoreQuery.returnLimit=10"; \
	if [ -n "$(STORE_QUERY)" ]; then QUERY="$$QUERY&certificateStoreQuery.queryString=$(STORE_QUERY)"; fi; \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStores?$$QUERY" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq '[.[] | {Id, ClientMachine, Storepath, CertStoreType, Properties}]'

api-get-cert-store:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make api-get-cert-store STORE_ID=<guid>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(KF_API_TOKEN) && \
	curl -sk "https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-Keyfactor/API}/CertificateStores/$(STORE_ID)" \
		-H "x-keyfactor-requested-with: APIClient" \
		-H "x-keyfactor-api-version: 1" \
		-K "$$KFAUTH" | jq .

.PHONY: release-harness release-harness-dev build release install test testacc testunit testunit-record testunit-record-one testunit-record-csr testunit-record-cert-import testunit-record-keytypes testunit-record-keytypes-pfx testunit-record-keytypes-csr testunit-record-application testunit-record-pam-provider testunit-record-pam-provider-type testunit-record-security-identity testunit-record-security-role testunit-record-cert-store-type testunit-record-cert-store-types testunit-record-cert-store-ds-guid testunit-record-agent-ds testunit-record-permission-set testunit-record-oauth-claim testunit-record-oauth-role testunit-record-oauth-role-ds testunit-record-oauth-role-claim-assoc testunit-record-enrollment-pattern testunit-record-application-schedules testunit-record-cert-authority testunit-record-cert-template testunit-record-cert-deploy testunit-record-template-role-binding testunit-record-template-role-binding-import testunit-record-cert-store-import testunit-record-oauth-role-import testunit-record-oauth-role-claim-assoc-import testunit-record-oauth-role-claim-assoc-multi testunit-record-oauth-role-nil testunit-record-oauth-claim-nil testunit-record-all testunit-check testunit-regenerate-synthetic testunit-ca testint testint-check testint-run testint-debug testint-debug-run testint-deploy-regression api-probe-mgmt-job-schedule api-probe-store-schedule-cause api-probe-store-create-cause api-probe-removal-methods api-list-stores-without-schedule testint-pam testint-ca testint-template testint-keytypes-pfx testint-keytypes-csr testint-oauth-access-token testint-ca-snapshot testint-ca-diff testall lint check vet fmtcheck fmt tag setversion vendor vendor-dev showlines api-list-applications api-list-cas api-get-ca api-list-cas-short api-update-ca api-ca-schema-diff api-ca-gap-fields api-get-application api-create-application api-update-application api-delete-application api-options-application api-list-pam-providers api-get-pam-provider api-delete-pam-provider api-list-pam-provider-types api-get-pam-provider-type api-delete-pam-provider-type api-list-templates api-get-template api-update-template api-list-certs api-get-cert api-download-cert api-inspect-cert-download api-recover-cert api-recover-cert-pfx api-inspect-cert-recover-pfx api-recover-cert-pem api-list-enrollment-patterns api-get-enrollment-pattern api-enroll-pfx-rsa api-enroll-pfx-rsa-2048 api-enroll-pfx-rsa-3072 api-enroll-pfx-rsa-4096 api-enroll-pfx-rsa-8192 api-enroll-pfx-ecc-p256 api-enroll-pfx-ecc-p384 api-enroll-pfx-ecc-p521 api-enroll-pfx-ecc-p256-both api-enroll-pfx-ecc-p384-both api-enroll-pfx-ecc-p521-both api-enroll-pfx-ecc-curve api-enroll-pfx-ecc-keylen api-enroll-pfx-ecc-nokey api-enroll-pfx-ed25519 api-enroll-pfx-ed448 api-enroll-pfx-ed25519-tmpl api-enroll-pfx-ed448-tmpl api-enroll-pfx-ed25519-both api-enroll-pfx-ed448-both api-enroll-pfx-ed25519-altkey api-enroll-pfx-ed448-altkey api-enroll-pfx-ed25519-255 api-enroll-pfx-ed25519-256 api-enroll-pfx-ed448-448 api-enroll-pfx-ed25519-v1 api-enroll-pfx-ed448-v1 api-check-cert-key api-list-agents
.PHONY: testunit-repro-ep-readonly-objects testunit-repro-ep-validate-unknown offline-validate-ep-unknown testunit-repro-collection-query-drift lab-leftovers-ep api-delete-cert api-delete-security-identity api-collection-set-query tfdocs tfdocs-validate tfdocs-preview docs-check docs-review-status docs-review-scope docs-review-mark install-githooks test-docs-gate curl-secrets-selftest


# ===========================================================================
# Investigation probes (kfclab)
#
# Authenticated, read-mostly requests against a Command lab, used to verify
# orchestrator / store / job-history semantics. The lab is whichever one KEYFACTOR_ENV_FILE names; there
# is no default (a run without it stops), and the lab's kubeconfig, kube context and kfclab spec come from
# that same file (KFCLAB_KUBECONFIG, KFCLAB_KUBE_CONTEXT, KFCLAB_SPEC), never from a path baked in here.
#
# Credentials
#   * Read from KEYFACTOR_ENV_FILE (required, no default): KEYFACTOR_HOSTNAME,
#     KEYFACTOR_AUTH_TOKEN_URL, KEYFACTOR_AUTH_CLIENT_ID/_SECRET, KEYFACTOR_API_PATH.
#   * If the env file's OIDC client secret is stale (token endpoint rejects it,
#     e.g. invalid_grant after the lab rotated it), probe-req transparently fetches
#     the CURRENT Command OIDC client id/secret from `kfclab creds` (read-only) and
#     keeps them IN MEMORY for that one request. Nothing is written to disk, so
#     there is no long-lived credential copy to forget about. This is the preferred
#     path; you normally never need probe-env-refresh.
#   * probe-env-refresh is the ONE target that writes creds to disk (for tools that
#     need an env file, e.g. the terraform demo harness). It writes a mode-600 copy
#     to PROBE_ENV_OUT, or to a fresh mktemp file when unset, and prints only the path.
#     The CALLER MUST DELETE THAT FILE when finished.
#   * Bearer tokens and client secrets are never printed. Every response body is
#     passed through PROBE_REDACT (Pkcs12Blob, passwords, secrets, tokens, private-key
#     PEM, secrets embedded in JSON-string fields such as store Properties).
#   * TLS: curl -k by default (lab CA is private). Set PROBE_CACERT=<lab-ca.crt> to verify.
#
# Write scope: stores named tfprobe-* only (create/delete/add/remove refuse otherwise
# unless PROBE_FORCE=1). Remove entries (probe-store-remove) BEFORE deleting a store.
#
# Variables (common)   STORE_ID CERT_ID JOB_ID JOB_HISTORY_ID  PROBE_NAME (store ClientMachine)
#                      PROBE_BASE_MAXID (ignore JobHistory rows <= this id)
#
#   probe-token-check       token endpoint status only (stale-secret check)
#   probe-env-refresh       write a mode-600 env-file copy with live creds; prints path only
#   probe-req               generic request: P_PATH=/X [P_METHOD=GET] [P_BODY=file] [P_VER=1] [P_HDR=1] [P_XHDR='-H "k: v"']
#   probe-agents            agents: id, machine, status, version, capabilities count
#   probe-store-types       K8S* store types: id, short name
#   probe-job-history       raw JobHistory: [PROBE_Q=<QueryString>] [PROBE_SORT=OperationEnd] [PROBE_LIMIT=10]
#   probe-jobs              compact JobHistory rows for PROBE_NAME (> PROBE_BASE_MAXID), oldest first
#   probe-history-order     JobHistoryId vs OperationEnd/Start inversions across recent history
#   probe-job-status        JOB_HISTORY_ID -> /OrchestratorJobs/JobStatus/Data
#   probe-scheduled-jobs    pending jobs (/OrchestratorJobs/ScheduledJobs) [JOB_ID=..|PROBE_NAME=..]
#   probe-unschedule        POST /OrchestratorJobs/Unschedule {JobIds:[JOB_ID,...]}  (JOB_ID comma-separated)
#   probe-reschedule        POST /OrchestratorJobs/Reschedule {JobAuditIds:[JOB_HISTORY_ID]}
#   probe-enroll-pfx        enroll a throwaway PFX cert (PROBE_CN/PROBE_CA/PROBE_EP); prints ids only
#   probe-revoke-cert       revoke a throwaway cert (CERT_ID)
#   probe-create-store      create tfprobe-* K8S store: PROBE_NAME PROBE_AGENT_ID PROBE_STORE_TYPE [PROBE_STORE_PROPS PROBE_STORE_PATH PROBE_STORE_PW]
#   probe-delete-store      delete a tfprobe-* store (STORE_ID)
#   probe-store             GET store + its inventory schedule fields
#   probe-store-inventory   GET store inventory (entry counts, aliases, HasPrivateKey) [P_HDR=1]
#   probe-store-aliases     GET /CertificateStores/Aliases?ids=STORE_ID
#   probe-cert-locations    GET /Certificates/Locations/CERT_ID
#   probe-inventory-schedule POST /CertificateStores/Schedule (PROBE_SCHED, default Immediate)
#   probe-store-add         POST /CertificateStores/Certificates/Add (STORE_ID CERT_ID PROBE_ALIAS PROBE_OVERWRITE PROBE_INCKEY PROBE_SCHED)
#   probe-store-remove      POST /CertificateStores/Certificates/Remove (STORE_ID CERT_ID PROBE_ALIAS PROBE_SCHED)
#   probe-watch             poll; print a line only when jobs/scheduled/inventory/locations change
#   probe-k8s-secret        READ-ONLY kubectl: key names + sizes of one secret (PROBE_SECRET), never values
#   probe-k8s-secrets       READ-ONLY kubectl: list tfprobe-* secrets (names, keys, sizes)
# ===========================================================================
# PROBE_NS is the namespace kfclab deploys into (the same name on every kfclab lab); override it for another layout.
PROBE_NS ?= keyfactor-lab
PROBE_CACERT ?=
PROBE_CURL = curl -s $(if $(PROBE_CACERT),--cacert $(PROBE_CACERT),-k)
PROBE_ENV_OUT ?=
PROBE_FORCE ?=
# PROBE_PREFLIGHT: stop unless the env file names ONE consistent lab (Command and kube on the same host), before kubectl runs.
PROBE_PREFLIGHT = $(CURDIR)/terraform/harness/lab-preflight.sh --env-file "$(KEYFACTOR_ENV_FILE)" --quiet &&

P_METHOD ?= GET
P_PATH ?=
P_BODY ?=
P_VER ?= 1
P_HDR ?=
P_XHDR ?=
PROBE_Q ?=
PROBE_SORT ?=
PROBE_SORT_DIR ?= 1# SortAscending enum: 0=ascending, 1=descending (verified on lab)
PROBE_LIMIT ?= 10
PROBE_JOBLIMIT ?= 300
PROBE_BASE_MAXID ?= 0
PROBE_NAME ?=
PROBE_POLL_SECS ?= 5
PROBE_POLL_MAX ?= 120
STORE_ID ?=
CERT_ID ?=
JOB_ID ?=
JOB_HISTORY_ID ?=

PROBE_AGENT_ID ?=
PROBE_STORE_TYPE ?= 105
PROBE_STORE_PROPS ?= {"KubeSecretType":"opaque","ServerUseSsl":"true"}
PROBE_STORE_PATH ?=
PROBE_STORE_PW ?=
PROBE_ALIAS ?= tfprobe-alias
PROBE_OVERWRITE ?= false
PROBE_INCKEY ?= true
PROBE_SCHED ?= {"Immediate":true}
PROBE_CN ?= tfprobe.lab.local
PROBE_CA ?= OpenBao PKI
PROBE_EP ?= 5
PROBE_SECRET ?=

# jq filter applied to every printed response (exported so no shell quoting is needed).
# Redacts: string values under key names suggesting key material/credentials, PEM private keys,
# and "password/secretvalue/token/privatekey":"..." pairs embedded inside JSON-in-string fields.
define PROBE_REDACT
walk(
  if type=="object" then with_entries(
    if (.key|test("PrivateKey|Pkcs12|Blob|Password|Secret|Token|Pfx|Key$$";"i"))
       and (.value|type=="string") and (.value|length>0)
       and (.key|test("Id$$|Type$$|Name$$|Allowed$$|Required$$|Entry$$")|not)
    then .value="<redacted len=\(.value|length)>" else . end)
  elif type=="string" then
    gsub("-----BEGIN [A-Z ]*PRIVATE KEY-----[^-]*-----END [A-Z ]*PRIVATE KEY-----";"<redacted pem>")
    | gsub("(?<k>password|secretvalue|token|privatekey)(?<m>[\\\\\"]*:[\\\\\"]*)(?<v>[^\\\\\"]+)";"\(.k)\(.m)<redacted>";"i")
  else . end)
endef
export PROBE_REDACT

# Shell snippet: sets $TOKEN (and sources the env file). Uses $PROBE_TOKEN if already set (watch loops),
# else env-file creds, else live creds from kfclab held in memory only. Exits 1 on failure.
PROBE_AUTH_SH = . $(KEYFACTOR_ENV_FILE); \
  if [ -n "$$PROBE_TOKEN" ]; then TOKEN="$$PROBE_TOKEN"; else \
    _t() { printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "$$1" "$$2" | $(PROBE_CURL) -X POST "$$KEYFACTOR_AUTH_TOKEN_URL" -K - 2>/dev/null | jq -r '.access_token // empty' 2>/dev/null; }; \
    TOKEN=$$(_t "$$KEYFACTOR_AUTH_CLIENT_ID" "$$KEYFACTOR_AUTH_CLIENT_SECRET"); \
    if [ -z "$$TOKEN" ]; then \
      echo "probe: env-file creds rejected; using live creds from the kfclab spec in the env file (memory only)" >&2; \
      if [ -z "$$KFCLAB_SPEC" ]; then echo "probe: KFCLAB_SPEC is not set in $(KEYFACTOR_ENV_FILE), so there is no live-credential fallback" >&2; exit 1; fi; \
      _j=$$(kfclab creds -f "$$KFCLAB_SPEC" --format json 2>/dev/null); \
      TOKEN=$$(_t "$$(printf %s "$$_j" | jq -r '.apps[]|select(.app=="Command").credentials[]|select(.label=="OIDC Client ID").value')" "$$(printf %s "$$_j" | jq -r '.apps[]|select(.app=="Command").credentials[]|select(.label=="OIDC Client Secret").value')"); \
      unset _j; \
    fi; \
  fi; \
  if [ -z "$$TOKEN" ]; then echo "probe: token fetch failed" >&2; exit 1; fi

# Shell snippet: refuse to touch a store whose ClientMachine does not start with tfprobe- (needs STORE_ID).
PROBE_GUARD_SH = if [ -z "$(PROBE_FORCE)" ]; then \
    _cm=$$($(MAKE) --no-print-directory -s probe-req P_PATH=/CertificateStores/$(STORE_ID) 2>/dev/null | jq -r '.ClientMachine // empty'); \
    case "$$_cm" in tfprobe-*) ;; *) echo "probe: refusing: store $(STORE_ID) ClientMachine='$$_cm' is not tfprobe-* (PROBE_FORCE=1 to override)" >&2; exit 1;; esac; \
  fi

# probe-token-check: prints only HTTP status and the OAuth error code (never the token or secret)
probe-token-check:
	@. $(KEYFACTOR_ENV_FILE); O=$$(mktemp); \
	printf 'data = "grant_type=client_credentials&client_id=%s&client_secret=%s"\n' "$$KEYFACTOR_AUTH_CLIENT_ID" "$$KEYFACTOR_AUTH_CLIENT_SECRET" \
		| $(PROBE_CURL) -X POST "$$KEYFACTOR_AUTH_TOKEN_URL" -K - -o "$$O" -w 'token endpoint HTTP %{http_code}\n'; \
	jq -r 'if .access_token then "access_token present" else (.error // "unknown") end' "$$O"; rm -f "$$O"

# probe-env-refresh: write a mode-600 copy of KEYFACTOR_ENV_FILE with the current Command OIDC client id/secret
# from `kfclab creds` (read-only). Original untouched. Output path = PROBE_ENV_OUT or a fresh mktemp file; only the
# path is printed. CALLER MUST DELETE THE FILE. Prefer the in-memory fallback in probe-req unless a file is required.
probe-env-refresh:
	@umask 077; OUT="$(PROBE_ENV_OUT)"; if [ -z "$$OUT" ]; then OUT=$$(mktemp -t probe-env.XXXXXX); fi; \
	. $(KEYFACTOR_ENV_FILE); if [ -z "$$KFCLAB_SPEC" ]; then echo "KFCLAB_SPEC is not set in $(KEYFACTOR_ENV_FILE)" >&2; rm -f "$$OUT"; exit 1; fi; \
	J=$$(kfclab creds -f "$$KFCLAB_SPEC" --format json 2>/dev/null) || { echo "kfclab creds failed" >&2; rm -f "$$OUT"; exit 1; }; \
	ID=$$(printf %s "$$J" | jq -r '.apps[]|select(.app=="Command").credentials[]|select(.label=="OIDC Client ID").value'); \
	SEC=$$(printf %s "$$J" | jq -r '.apps[]|select(.app=="Command").credentials[]|select(.label=="OIDC Client Secret").value'); unset J; \
	if [ -z "$$ID" ] || [ -z "$$SEC" ]; then echo "could not extract Command OIDC creds" >&2; rm -f "$$OUT"; exit 1; fi; \
	grep -v '^KEYFACTOR_AUTH_CLIENT_ID=\|^KEYFACTOR_AUTH_CLIENT_SECRET=' $(KEYFACTOR_ENV_FILE) > "$$OUT"; \
	printf 'KEYFACTOR_AUTH_CLIENT_ID=%s\nKEYFACTOR_AUTH_CLIENT_SECRET=%s\n' "$$ID" "$$SEC" >> "$$OUT"; chmod 600 "$$OUT"; \
	echo "$$OUT  (mode 600; delete it when done)"

# probe-req: generic authenticated request. stderr: "HTTP <code> <utc time> t=<secs>"; stdout: redacted body (jq-pretty if JSON).
probe-req:
	@if [ -z "$(P_PATH)" ]; then echo "Usage: make probe-req P_PATH=/Some/Path [P_METHOD=GET] [P_BODY=file.json] [P_VER=1] [P_HDR=1] [P_XHDR='-H \"k: v\"']"; exit 1; fi
	@$(PROBE_AUTH_SH); \
	OUT=$$(mktemp); HDRS=$$(mktemp); trap 'rm -f "$$OUT" "$$HDRS"' EXIT; \
	set --; if [ -n "$(P_BODY)" ]; then set -- --data-binary "@$(P_BODY)"; fi; \
	printf 'header = "Authorization: Bearer %s"\n' "$$TOKEN" | $(PROBE_CURL) -K - -X "$(P_METHOD)" \
		"https://$$KEYFACTOR_HOSTNAME/$${KEYFACTOR_API_PATH:-KeyfactorAPI}$(P_PATH)" \
		-H "x-keyfactor-requested-with: APIClient" -H "x-keyfactor-api-version: $(P_VER)" \
		-H "Content-Type: application/json" $(P_XHDR) "$$@" \
		-D "$$HDRS" -o "$$OUT" -w "%{stderr}HTTP %{http_code} $$(date -u +%FT%TZ) t=%{time_total}s\n"; \
	if [ -n "$(P_HDR)" ]; then grep -iv '^set-cookie\|^authorization' "$$HDRS" >&2; fi; \
	if [ -s "$$OUT" ]; then \
	  K=$$(jq -r '[.. | objects | to_entries[] | select((.key|test("PrivateKey|Pkcs12|Blob|Password|Secret|Token|Pfx|Key$$";"i")) and (.value|type=="string") and (.value|length>0) and (.key|test("Id$$|Type$$|Name$$|Allowed$$|Required$$|Entry$$")|not)) | .key] | unique | join(",")' "$$OUT" 2>/dev/null); \
	  if [ -n "$$K" ]; then echo "probe: secret-looking fields redacted: $$K" >&2; fi; \
	  jq "$$PROBE_REDACT" "$$OUT" 2>/dev/null || { head -c 2000 "$$OUT" | sed -E 's/-----BEGIN [A-Z ]*PRIVATE KEY-----.*/<redacted pem>/'; echo; }; \
	fi

# --- discovery ---
probe-agents:
	@$(MAKE) --no-print-directory -s probe-req P_PATH=/Agents 2>/dev/null | jq -c '.[]|{AgentId,ClientMachine,Status,Version,Capabilities:(.Capabilities|length)}'
probe-store-types:
	@$(MAKE) --no-print-directory -s probe-req P_PATH=/CertificateStoreTypes 2>/dev/null | jq -c '.[]|select(.ShortName|test("K8S"))|{StoreType,ShortName,Name}'

# --- orchestrator jobs ---
# probe-job-history: raw JobHistory with optional QueryString filter / sort / limit
probe-job-history:
	@$(MAKE) --no-print-directory probe-req P_PATH='/OrchestratorJobs/JobHistory?ReturnLimit=$(PROBE_LIMIT)$(if $(PROBE_Q),&QueryString=$(PROBE_Q))$(if $(PROBE_SORT),&SortField=$(PROBE_SORT)&SortAscending=$(PROBE_SORT_DIR))'

# probe-jobs: compact JobHistory rows whose ClientMachine == PROBE_NAME and id > PROBE_BASE_MAXID, ascending by id.
# (JobHistory QueryString cannot filter by store, so rows are matched client-side from the newest PROBE_JOBLIMIT.)
probe-jobs:
	@if [ -z "$(PROBE_NAME)" ]; then echo "Usage: make probe-jobs PROBE_NAME=<store ClientMachine> [PROBE_BASE_MAXID=n] [PROBE_JOBLIMIT=300]"; exit 1; fi
	@$(MAKE) --no-print-directory -s probe-req P_PATH="/OrchestratorJobs/JobHistory?ReturnLimit=$(PROBE_JOBLIMIT)&SortField=OperationEnd&SortAscending=1" 2>/dev/null \
	| jq -c --arg n "$(PROBE_NAME)" --argjson b $(PROBE_BASE_MAXID) '[.[]|select(.ClientMachine==$$n and .JobHistoryId>$$b)]|sort_by(.JobHistoryId)|.[]|{id:.JobHistoryId,job:.JobId,type:.JobType,st:.Status,res:.Result,start:.OperationStart,end:.OperationEnd,msg:(.Message//""|.[0:300])}'

# probe-history-order: does a higher JobHistoryId imply a later OperationEnd/OperationStart? Reports inversions among the newest PROBE_JOBLIMIT rows.
probe-history-order:
	@$(MAKE) --no-print-directory -s probe-req P_PATH="/OrchestratorJobs/JobHistory?ReturnLimit=$(PROBE_JOBLIMIT)&SortField=OperationEnd&SortAscending=1" 2>/dev/null \
	| jq -c '[.[]|select(.OperationEnd!=null)|{id:.JobHistoryId,type:.JobType,m:.ClientMachine,s:.OperationStart,e:.OperationEnd}]|sort_by(.id) as $$r | [range(1;($$r|length))|select($$r[.].e < $$r[.-1].e)|{prev:$$r[.-1],next:$$r[.]}] as $$inv | ([$$r|group_by(.m)[]|sort_by(.id) as $$g|range(1;($$g|length))|select($$g[.].e < $$g[.-1].e)|{prev:$$g[.-1],next:$$g[.]}]) as $$per | ([$$r|group_by(.m)[]|sort_by(.id) as $$g|range(1;($$g|length))|select($$g[.].s < $$g[.-1].s)]|length) as $$sinv | {rows:($$r|length),global_end_inversions:($$inv|length),per_store_end_inversions:($$per|length),per_store_start_inversions:$$sinv,per_store_examples:($$per[0:5]),global_examples:($$inv[0:3])}'

probe-job-status:
	@if [ -z "$(JOB_HISTORY_ID)" ]; then echo "Usage: make probe-job-status JOB_HISTORY_ID=<n>"; exit 1; fi
	@$(MAKE) --no-print-directory probe-req P_PATH='/OrchestratorJobs/JobStatus/Data?JobHistoryId=$(JOB_HISTORY_ID)'

# probe-scheduled-jobs: pending jobs. Filter by JOB_ID, or by PROBE_NAME (Target/ClientMachine); no filter = all (compact).
probe-scheduled-jobs:
	@$(MAKE) --no-print-directory -s probe-req P_PATH='/OrchestratorJobs/ScheduledJobs?ReturnLimit=1000' 2>/dev/null \
	| jq -c --arg j "$(JOB_ID)" --arg n "$(PROBE_NAME)" '.[]|select(($$j==""  or .Id==$$j) and ($$n=="" or .Target==$$n or (.Target|startswith($$n+" - ")) or .ClientMachine==$$n))|{Id,Target,JobType,Schedule,Requested}'

# probe-unschedule: POST /OrchestratorJobs/Unschedule {"JobIds":[...]}. Never sends a Query; JOB_ID is required.
#   make probe-unschedule JOB_ID=<guid>[,<guid>...]
probe-unschedule:
	@if [ -z "$(JOB_ID)" ]; then echo "Usage: make probe-unschedule JOB_ID=<guid>[,<guid>...]"; exit 1; fi
	@F=$$(mktemp) && jq -n --arg j "$(JOB_ID)" '{JobIds:($$j|split(","))}' > $$F && echo "submit_utc=$$(date -u +%FT%TZ) body: $$(jq -c . $$F)" && \
	$(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/OrchestratorJobs/Unschedule P_BODY=$$F; rm -f $$F

# probe-reschedule: POST /OrchestratorJobs/Reschedule {JobAuditIds:[JOB_HISTORY_ID]} (re-run a past job)
probe-reschedule:
	@if [ -z "$(JOB_HISTORY_ID)" ]; then echo "Usage: make probe-reschedule JOB_HISTORY_ID=<n>"; exit 1; fi
	@F=$$(mktemp) && jq -n --argjson i $(JOB_HISTORY_ID) '{JobAuditIds:[$$i]}' > $$F && echo "submit_utc=$$(date -u +%FT%TZ)" && \
	$(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/OrchestratorJobs/Reschedule P_BODY=$$F; rm -f $$F

# --- certificates (throwaway) ---
# probe-enroll-pfx: enroll a throwaway PFX cert; prints disposition + ids only (never the PFX bytes).
probe-enroll-pfx:
	@F=$$(mktemp) && jq -n --arg cn "CN=$(PROBE_CN)" --arg ca "$(PROBE_CA)" --argjson ep $(PROBE_EP) \
		'{Subject:$$cn,CertificateAuthority:$$ca,EnrollmentPatternId:$$ep,KeyType:"RSA",KeyLength:2048,Password:"Tftest123456",IncludeChain:false,Timestamp:(now|todate)}' > $$F && \
	$(MAKE) --no-print-directory -s probe-req P_METHOD=POST P_VER=2 P_XHDR='-H "x-certificateformat: PFX"' P_PATH=/Enrollment/PFX P_BODY=$$F \
	| jq -c 'if .CertificateInformation then {KeyfactorId:.CertificateInformation.KeyfactorId,Serial:.CertificateInformation.SerialNumber,Thumbprint:.CertificateInformation.Thumbprint} else . end' | head -c 1500; rm -f $$F
probe-revoke-cert:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make probe-revoke-cert CERT_ID=<id>"; exit 1; fi
	@F=$$(mktemp) && jq -n --argjson c $(CERT_ID) '{CertificateIds:[$$c],Reason:5,Comment:"tfprobe cleanup",EffectiveDate:(now|todate)}' > $$F && \
	$(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/Certificates/Revoke P_BODY=$$F; rm -f $$F
probe-cert-locations:
	@if [ -z "$(CERT_ID)" ]; then echo "Usage: make probe-cert-locations CERT_ID=<id>"; exit 1; fi
	@$(MAKE) --no-print-directory -s probe-req P_PATH=/Certificates/Locations/$(CERT_ID) 2>/dev/null | jq -c '.'

# --- stores (tfprobe-* only) ---
# probe-create-store: PROBE_NAME must start with tfprobe-. JKS-type stores need PROBE_STORE_PW (store password).
#   make probe-create-store PROBE_NAME=tfprobe-verify-123 PROBE_AGENT_ID=<guid> PROBE_STORE_TYPE=105
probe-create-store:
	@case "$(PROBE_NAME)" in tfprobe-*) ;; *) echo "Usage: make probe-create-store PROBE_NAME=tfprobe-<x> PROBE_AGENT_ID=<guid> [PROBE_STORE_TYPE=105] [PROBE_STORE_PROPS=json] [PROBE_STORE_PATH=ns/secret] [PROBE_STORE_PW=..]"; exit 1;; esac; \
	if [ -z "$(PROBE_AGENT_ID)" ]; then echo "PROBE_AGENT_ID required (see make probe-agents)"; exit 1; fi
	@F=$$(mktemp) && jq -n --arg n "$(PROBE_NAME)" --arg a "$(PROBE_AGENT_ID)" --argjson t $(PROBE_STORE_TYPE) --arg p '$(PROBE_STORE_PROPS)' --arg sp '$(PROBE_STORE_PATH)' --arg pw '$(PROBE_STORE_PW)' \
		'{ClientMachine:$$n,Storepath:(if $$sp!="" then $$sp else "keyfactor-lab/"+$$n end),CertStoreType:$$t,AgentId:$$a,CreateIfMissing:true,Properties:$$p,ServerUsername:"kubeconfig"} + (if $$pw!="" then {Password:{SecretValue:$$pw}} else {} end)' > $$F && \
	$(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/CertificateStores P_BODY=$$F; rm -f $$F
probe-delete-store:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make probe-delete-store STORE_ID=<guid>   (only tfprobe-* stores; remove entries first)"; exit 1; fi
	@$(PROBE_GUARD_SH); $(MAKE) --no-print-directory probe-req P_METHOD=DELETE P_PATH=/CertificateStores/$(STORE_ID)
probe-store:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make probe-store STORE_ID=<guid>"; exit 1; fi
	@$(MAKE) --no-print-directory -s probe-req P_PATH=/CertificateStores/$(STORE_ID) 2>/dev/null | jq -c '{Id,ClientMachine,Storepath,CertStoreType,AgentId,InventorySchedule,CertStoreInventoryJobId,Properties}'
probe-store-inventory:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make probe-store-inventory STORE_ID=<guid> [P_HDR=1]"; exit 1; fi
	@$(MAKE) --no-print-directory probe-req P_HDR=$(P_HDR) P_PATH=/CertificateStores/$(STORE_ID)/Inventory
probe-store-aliases:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make probe-store-aliases STORE_ID=<guid>"; exit 1; fi
	@$(MAKE) --no-print-directory probe-req P_PATH='/CertificateStores/Aliases?ids=$(STORE_ID)'
# probe-inventory-schedule: POST /CertificateStores/Schedule {StoreIds,Schedule}; PROBE_SCHED default {"Immediate":true}
probe-inventory-schedule:
	@if [ -z "$(STORE_ID)" ]; then echo "Usage: make probe-inventory-schedule STORE_ID=<guid> [PROBE_SCHED=json]"; exit 1; fi
	@$(PROBE_GUARD_SH); F=$$(mktemp) && jq -n --arg s "$(STORE_ID)" --argjson sch '$(PROBE_SCHED)' '{StoreIds:[$$s],Schedule:$$sch}' > $$F && \
	echo "submit_utc=$$(date -u +%FT%TZ)" && $(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/CertificateStores/Schedule P_BODY=$$F; rm -f $$F

# probe-store-add / probe-store-remove: exactly what the provider's deploy resource sends. PROBE_SCHED='' omits Schedule.
#   make probe-store-add STORE_ID=<guid> CERT_ID=<id> PROBE_ALIAS=<a> PROBE_OVERWRITE=true|false PROBE_INCKEY=true|false
probe-store-add:
	@if [ -z "$(STORE_ID)" ] || [ -z "$(CERT_ID)" ]; then echo "Usage: make probe-store-add STORE_ID=<guid> CERT_ID=<id> [PROBE_ALIAS= PROBE_OVERWRITE= PROBE_INCKEY= PROBE_SCHED=]"; exit 1; fi
	@$(PROBE_GUARD_SH); F=$$(mktemp) && jq -n --arg s "$(STORE_ID)" --argjson c $(CERT_ID) --arg a "$(PROBE_ALIAS)" --argjson o $(PROBE_OVERWRITE) --argjson k $(PROBE_INCKEY) --arg sch '$(PROBE_SCHED)' \
		'{CertificateId:$$c,CertificateStores:[{CertificateStoreId:$$s,Alias:$$a,Overwrite:$$o,IncludePrivateKey:$$k}]} + (if $$sch=="" then {} else {Schedule:($$sch|fromjson)} end)' > $$F && \
	echo "REQ: $$(jq -c . $$F)"; echo "submit_utc=$$(date -u +%FT%TZ)"; $(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/CertificateStores/Certificates/Add P_BODY=$$F; rm -f $$F
probe-store-remove:
	@if [ -z "$(STORE_ID)" ] || [ -z "$(CERT_ID)" ]; then echo "Usage: make probe-store-remove STORE_ID=<guid> CERT_ID=<id> [PROBE_ALIAS= PROBE_SCHED=]"; exit 1; fi
	@$(PROBE_GUARD_SH); F=$$(mktemp) && jq -n --arg s "$(STORE_ID)" --argjson c $(CERT_ID) --arg a "$(PROBE_ALIAS)" --arg sch '$(PROBE_SCHED)' \
		'{CertificateId:$$c,Alias:$$a,CertificateStores:[{CertificateStoreId:$$s,Alias:$$a}]} + (if $$sch=="" then {} else {Schedule:($$sch|fromjson)} end)' > $$F && \
	echo "REQ: $$(jq -c . $$F)"; echo "submit_utc=$$(date -u +%FT%TZ)"; $(MAKE) --no-print-directory probe-req P_METHOD=POST P_PATH=/CertificateStores/Certificates/Remove P_BODY=$$F; rm -f $$F

# probe-watch: every PROBE_POLL_SECS (max PROBE_POLL_MAX polls) print one line, ONLY when something changed:
#   rows = JobHistory rows for PROBE_NAME with id > PROBE_BASE_MAXID  [id,type,status,end hh:mm]
#   sched = pending ScheduledJobs ids (8 chars) whose Target == PROBE_NAME
#   inv = number of inventory entries for STORE_ID;  loc = locations of CERT_ID on STORE_ID
#   make probe-watch STORE_ID=<guid> PROBE_NAME=<name> [CERT_ID=<id>] [PROBE_BASE_MAXID=<n>]
probe-watch:
	@if [ -z "$(STORE_ID)" ] || [ -z "$(PROBE_NAME)" ]; then echo "Usage: make probe-watch STORE_ID=<guid> PROBE_NAME=<name> [CERT_ID=<id>] [PROBE_BASE_MAXID=n]"; exit 1; fi
	@prev=""; i=0; while [ $$i -lt $(PROBE_POLL_MAX) ]; do i=$$((i+1)); \
	LINE=$$( unset PROBE_TOKEN; $(PROBE_AUTH_SH); export PROBE_TOKEN="$$TOKEN"; \
	R=$$($(MAKE) --no-print-directory -s probe-req P_PATH='/OrchestratorJobs/JobHistory?ReturnLimit=150&SortField=OperationEnd&SortAscending=1' 2>/dev/null | jq -c --arg n "$(PROBE_NAME)" --argjson b $(PROBE_BASE_MAXID) '[.[]|select(.ClientMachine==$$n and .JobHistoryId>$$b)]|sort_by(.JobHistoryId)|map([.JobHistoryId,(.JobType|sub("^K8S";"")),.Status,(.OperationEnd//"null"|.[11:16])])'); \
	S=$$($(MAKE) --no-print-directory -s probe-req P_PATH='/OrchestratorJobs/ScheduledJobs?ReturnLimit=1000' 2>/dev/null | jq -c --arg n "$(PROBE_NAME)" '[.[]|select(.Target==$$n or (.Target|startswith($$n+" - ")))|(.Id[0:8]+":"+.JobType)]'); \
	I=$$($(MAKE) --no-print-directory -s probe-req P_PATH=/CertificateStores/$(STORE_ID)/Inventory 2>/dev/null | jq -c '[.[].Certificates|length]|add//0'); \
	L=""; if [ -n "$(CERT_ID)" ]; then L=$$($(MAKE) --no-print-directory -s probe-req P_PATH=/Certificates/Locations/$(CERT_ID) 2>/dev/null | jq -c '[.Details[]?.Locations[]?|select(.StoreId=="$(STORE_ID)")]|length'); fi; \
	echo "rows=$$R sched=$$S inv=$$I loc=$$L" ); \
	if [ "$$LINE" != "$$prev" ]; then echo "$$(date -u +%T) $$LINE"; prev="$$LINE"; fi; sleep $(PROBE_POLL_SECS); done

# probe-k8s-secret: READ-ONLY kubectl against the cluster of the lab the env file names (kubeconfig and context from KFCLAB_KUBECONFIG / KFCLAB_KUBE_CONTEXT, checked to be the same lab as Command first). Prints type, data key names and base64 lengths; never values.
probe-k8s-secret:
	@if [ -z "$(PROBE_SECRET)" ]; then echo "Usage: make probe-k8s-secret PROBE_SECRET=<name>"; exit 1; fi
	@. $(KEYFACTOR_ENV_FILE) && $(PROBE_PREFLIGHT) kubectl --kubeconfig "$$KFCLAB_KUBECONFIG" --context "$$KFCLAB_KUBE_CONTEXT" -n $(PROBE_NS) get secret $(PROBE_SECRET) -o json 2>&1 | jq -c 'if .data then {name:.metadata.name,type,keys:(.data|to_entries|map({k:.key,b64len:(.value|length)})),created:.metadata.creationTimestamp,rv:.metadata.resourceVersion} else . end'
probe-k8s-secrets:
	@. $(KEYFACTOR_ENV_FILE) && $(PROBE_PREFLIGHT) kubectl --kubeconfig "$$KFCLAB_KUBECONFIG" --context "$$KFCLAB_KUBE_CONTEXT" -n $(PROBE_NS) get secrets -o json 2>&1 | jq -c '.items[]|select(.metadata.name|test("tfprobe"))|{name:.metadata.name,type,keys:((.data//{})|to_entries|map({k:.key,b64len:(.value|length)})),created:.metadata.creationTimestamp}'

.PHONY: probe-token-check probe-env-refresh probe-req probe-agents probe-store-types probe-job-history probe-jobs probe-history-order probe-job-status probe-scheduled-jobs probe-unschedule probe-reschedule probe-enroll-pfx probe-revoke-cert probe-cert-locations probe-create-store probe-delete-store probe-store probe-store-inventory probe-store-aliases probe-inventory-schedule probe-store-add probe-store-remove probe-watch probe-k8s-secret probe-k8s-secrets

# probe-redact-selftest: prove PROBE_REDACT hides secret-looking fields (offline)
probe-redact-selftest:
	@printf '%s' '{"Pkcs12Blob":"AAAABBBB","Password":{"SecretValue":"hunter2"},"access_token":"abc","HasPrivateKey":true,"PrivateKeyAllowed":"Optional","Properties":"{\"KubeSecretType\":\"opaque\",\"ServerPassword\":\"pw1\"}","Note":"-----BEGIN PRIVATE KEY-----\nQUJD\n-----END PRIVATE KEY-----","Alias":"a","KeyType":"RSA"}' | jq -c "$$PROBE_REDACT"
.PHONY: probe-redact-selftest

.PHONY: verify-published-deps verify-published-deps-selftest testint-rc
