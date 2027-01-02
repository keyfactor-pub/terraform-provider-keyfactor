#!/bin/bash
# release-tf.sh <terraform arguments...>
#
# `terraform` as the demos run it under PROVIDER_MODE=release (demo-common.mk's TF): before it runs terraform it
#   * writes the exact-version override file (zz_release_provider_override.tf) into the directory terraform
#     will work in, so every command sees `version = "<release>"` instead of the demo's own `~> 2.9`
#     (an override file REPLACES the committed constraint; it does not intersect with it), and
#   * for `terraform init`, forgets a previous keyfactor install and lock entry first, so keyfactor is installed
#     afresh from the verified mirror and nothing left in .terraform can stand in for it.
# Then it execs terraform (RELEASE_TERRAFORM, default `terraform`; TF_CLI_CONFIG_FILE comes from the caller).
#
# Environment: HARNESS_RELEASE_VERSION (required), RELEASE_TERRAFORM.
# Nothing here touches the network; the override is removed when the demo's lifecycle ends (GNUmakefile).
HERE=$(cd "$(dirname "$0")" && pwd)
ver=${HARNESS_RELEASE_VERSION:-}
if [ -z "$ver" ]; then echo "release-tf: HARNESS_RELEASE_VERSION is not set; refusing to run terraform without a pinned release version" >&2; exit 1; fi
dir=.
args=("$@")
case ${1:-} in -chdir=*) dir=${1#-chdir=}; args=("${@:2}") ;; esac
sub=${args[0]:-}
# only a directory that holds terraform configuration gets the override (terraform version, fmt of a bare dir, ... do not)
if ls "$dir"/*.tf >/dev/null 2>&1; then
  "$HERE/release-provider.sh" override-write --version "$ver" --demo "$dir" || exit 1
  if [ "$sub" = init ]; then "$HERE/release-provider.sh" pre-init --version "$ver" --demo "$dir" || exit 1; fi
fi
exec "${RELEASE_TERRAFORM:-terraform}" "$@"
