# Offline check: `terraform validate` of keyfactor_enrollment_pattern with variable-driven lists.
#
# During validate every input variable (and every local derived from one) is unknown, so regexes,
# metadata_fields and policies.*_key_algorithms reach the provider's ValidateConfig as unknown
# values. Before the fix this failed with "Value Conversion Error ... unhandled unknown value".
#
# Run from the repo root: make offline-validate-ep-unknown
# It never configures the provider or contacts Command: validate does neither.

terraform {
  required_providers {
    keyfactor = {
      source = "keyfactor-pub/keyfactor"
    }
  }
}

provider "keyfactor" {}

variable "step" {
  type    = string
  default = "a"
}

variable "metadata_fields" {
  type = list(object({
    metadata_id   = number
    default_value = optional(string)
  }))
  default = []
}

variable "primary_key_algorithms" {
  type = list(object({
    name = string
  }))
  default = [{ name = "RSA" }]
}

locals {
  regexes = {
    a = [{ subject_part = "CN", regex = ".*", error = null, case_sensitive = null }]
    b = []
  }
}

resource "keyfactor_enrollment_pattern" "variable_lists" {
  name               = "tf-offline-validate-unknown"
  template_id        = 1
  use_ad_permissions = true

  regexes         = local.regexes[var.step]
  metadata_fields = var.metadata_fields

  policies = {
    primary_key_algorithms     = var.primary_key_algorithms
    alternative_key_algorithms = var.primary_key_algorithms
  }
}
