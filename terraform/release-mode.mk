## terraform/release-mode.mk
##
## PROVIDER_MODE=release: run the demos against a provider taken ONLY from a GitHub release tag
## (for example an RC the Terraform registry does not carry), with nothing built or vendored locally.
##
##   make -C terraform harness PROVIDER_MODE=release PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE=~/.env_<lab>
##   make -C terraform <demo>-lifecycle PROVIDER_MODE=release PROVIDER_VERSION=2.10.0-rc.9 KEYFACTOR_ENV_FILE=...
##
## PROVIDER_VERSION is the release version WITHOUT the leading v (2.10.0-rc.9 is the tag v2.10.0-rc.9) and is
## REQUIRED in this mode: it is an error to run PROVIDER_MODE=release without one, and an error to give
## PROVIDER_VERSION without PROVIDER_MODE=release (a forgotten PROVIDER_MODE would test the registry's
## provider and report PASS), except for the release-provider-* targets, which only need the version.
##
## How it works (harness/release-provider.sh has the details and the checks):
##   * `release-provider-fetch` downloads the release's zip for this host, SHA256SUMS and SHA256SUMS.sig,
##     verifies the signature against the provider's signing key from the registry in an ISOLATED GNUPGHOME,
##     verifies the zip's sha256, and lays it out as a packed filesystem mirror under
##     terraform/.provider-release/<version>/ (gitignored) next to a generated CLI config.
##   * the CLI config lets keyfactor-pub/keyfactor come ONLY from that mirror (direct { exclude }) and has no
##     dev_overrides; every other provider resolves normally.
##   * each demo's committed `version = "~> 2.9"` is replaced by the exact version through a generated override
##     file (zz_release_provider_override.tf, gitignored, removed when the demo's lifecycle ends) written by
##     harness/release-tf.sh, the wrapper every terraform call of the demos goes through in this mode.
##   * after `terraform init` the installed provider is checked (tf_init_guard in demo-common.mk): exactly this
##     version, the installed binary byte-identical to the one in the verified zip, no dev_overrides.
## Nothing is built (`make build` refuses in this mode) and no vendor/ or go.work is consulted.

PROVIDER_VERSION ?=

RELEASE_MK_DIR        := $(patsubst %/,%,$(dir $(abspath $(lastword $(MAKEFILE_LIST)))))
RELEASE_SH            := $(RELEASE_MK_DIR)/harness/release-provider.sh
RELEASE_TF            := $(RELEASE_MK_DIR)/harness/release-tf.sh
RELEASE_ROOT          := $(RELEASE_MK_DIR)/.provider-release
RELEASE_DIR           := $(RELEASE_ROOT)/$(PROVIDER_VERSION)
RELEASE_RC            := $(RELEASE_DIR)/terraformrc
RELEASE_OVERRIDE_FILE := zz_release_provider_override.tf

ifeq ($(filter registry dev release,$(PROVIDER_MODE)),)
$(error PROVIDER_MODE=$(PROVIDER_MODE) is not one of registry, dev, release)
endif

# PROVIDER_VERSION ends up in file names, URLs and shell commands: refuse anything but letters, digits, '.' and
# '-' here (so quoting it below is safe), and let release-provider.sh's check-version apply the exact grammar.
RELEASE_VERSION_CHARS := 0 1 2 3 4 5 6 7 8 9 a b c d e f g h i j k l m n o p q r s t u v w x y z A B C D E F G H I J K L M N O P Q R S T U V W X Y Z . -
release_strip = $(if $(2),$(call release_strip,$(subst $(firstword $(2)),,$(1)),$(wordlist 2,$(words $(2)),$(2))),$(1))

ifneq ($(strip $(PROVIDER_VERSION)),)
ifneq ($(call release_strip,$(PROVIDER_VERSION),$(RELEASE_VERSION_CHARS)),)
$(error PROVIDER_VERSION='$(PROVIDER_VERSION)' has characters other than letters, digits, '.' and '-')
endif
RELEASE_VERSION_ERR := $(shell $(RELEASE_SH) check-version '$(PROVIDER_VERSION)' 2>&1)
ifneq ($(strip $(RELEASE_VERSION_ERR)),)
$(error $(RELEASE_VERSION_ERR))
endif
endif

ifeq ($(PROVIDER_MODE),release)
ifeq ($(strip $(PROVIDER_VERSION)),)
$(error PROVIDER_MODE=release needs PROVIDER_VERSION=<version without the leading v, e.g. 2.10.0-rc.9>: the GitHub release (tag v<version>) the demos must run against)
endif
else
# PROVIDER_VERSION=... given on the command line in another mode: the run would not use it. The release-provider-*
# targets (fetch/verify/deps-check) are the exception: they only need the version.
ifeq ($(origin PROVIDER_VERSION),command line)
ifneq ($(filter-out release-provider-%,$(MAKECMDGOALS)),)
$(error PROVIDER_VERSION=$(PROVIDER_VERSION) was given but PROVIDER_MODE=$(PROVIDER_MODE): only PROVIDER_MODE=release uses it. Add PROVIDER_MODE=release (or drop PROVIDER_VERSION))
endif
endif
endif
