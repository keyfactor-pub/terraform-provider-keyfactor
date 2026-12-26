# EP variables: regexes from local.regexes[var.step], metadata_fields and policies.primary_key_algorithms from input
# variables. Before fix/v2.10-ep-validate-unknown this failed `terraform validate` and plan with
# "Value Conversion Error: unhandled unknown value". Steps come from steps/s<N>.tfvars.

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "step" {
  type    = number
  default = 1
}
variable "template_name" {
  type    = string
  default = "AnyCA_lab-role"
}
variable "associated_role_name" {
  type    = string
  default = "InstanceAdmin"
}
variable "metadata_fields" {
  type = list(object({
    metadata_id   = number
    default_value = string
  }))
  default = null
}
variable "primary_key_algorithms" {
  type = list(object({
    name        = string
    bit_lengths = list(number)
    curves      = optional(list(string))
  }))
}

data "keyfactor_certificate_template" "t" {
  identifier = var.template_name
}

locals {
  cn_err  = { subject_part = "CN", regex = "^tf-.*$", error = "CN must start with tf-" }
  o_noerr = { subject_part = "O", regex = "^Keyfactor.*$" }
  regexes = {
    1 = [local.cn_err]
    2 = [local.o_noerr, local.cn_err]
  }
}

resource "keyfactor_enrollment_pattern" "vars" {
  name                     = "tf-${var.run_id}-ep-vars"
  template_id              = data.keyfactor_certificate_template.t.id
  description              = "rc10 lab check: variable-driven lists (throwaway)"
  allowed_enrollment_types = 3
  template_default         = false
  use_ad_permissions       = false
  associated_role_names    = [var.associated_role_name]

  regexes         = local.regexes[var.step]
  metadata_fields = var.metadata_fields

  policies = {
    primary_key_algorithms = var.primary_key_algorithms
  }
}

output "pattern_id" {
  value = keyfactor_enrollment_pattern.vars.id
}
