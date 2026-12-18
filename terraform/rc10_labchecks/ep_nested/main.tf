# Check B: enrollment pattern nested lists (regexes, metadata_fields, policies.primary_key_algorithms).
# var.step selects the list shapes; each step is applied and then planned (expect no changes):
#   1  base:       regexes = [cn(error)]               metadata_fields = []         pka = [RSA]
#   2  insert:     regexes = [o(no error), cn(error)]  (a first entry without error before one with error)
#   3  reorder:    regexes = [cn(error), o(no error)]
#   4  insert:     metadata_fields = [email] and pka = [ECDSA, RSA] (entries inserted before/into the lists)
#   5  remove:     cn's error removed from config (entry otherwise unchanged): Command keeps the error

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
variable "metadata_id" {
  type    = number
  default = 1
}

data "keyfactor_certificate_template" "t" {
  template_name = var.template_name
}

locals {
  cn_err   = { subject_part = "CN", regex = "^tf-.*$", error = "CN must start with tf-" }
  cn_noerr = { subject_part = "CN", regex = "^tf-.*$" }
  o_noerr  = { subject_part = "O", regex = "^Keyfactor.*$" }

  regexes = {
    1 = [local.cn_err]
    2 = [local.o_noerr, local.cn_err]
    3 = [local.cn_err, local.o_noerr]
    4 = [local.cn_err, local.o_noerr]
    5 = [local.cn_noerr, local.o_noerr]
  }
  metadata_fields = {
    1 = []
    2 = []
    3 = []
    4 = [{ metadata_id = var.metadata_id, default_value = "tf-rc10@example.com" }]
    5 = [{ metadata_id = var.metadata_id, default_value = "tf-rc10@example.com" }]
  }
  rsa   = { name = "RSA", bit_lengths = [2048, 4096] }
  ecdsa = { name = "ECDSA", bit_lengths = [256, 384], curves = ["1.2.840.10045.3.1.7", "1.3.132.0.34"] }
  pka = {
    1 = [local.rsa]
    2 = [local.rsa]
    3 = [local.rsa]
    4 = [local.ecdsa, local.rsa]
    5 = [local.ecdsa, local.rsa]
  }
}

resource "keyfactor_enrollment_pattern" "nested" {
  name                     = "tf-${var.run_id}-ep-nested"
  template_id              = data.keyfactor_certificate_template.t.id
  description              = "rc10 lab check: nested lists (throwaway)"
  allowed_enrollment_types = 3
  template_default         = false
  use_ad_permissions       = false
  associated_role_names    = [var.associated_role_name]

  regexes         = local.regexes[var.step]
  metadata_fields = length(local.metadata_fields[var.step]) > 0 ? local.metadata_fields[var.step] : null

  policies = {
    primary_key_algorithms = local.pka[var.step]
  }
}

output "pattern_id" {
  value = keyfactor_enrollment_pattern.nested.id
}
