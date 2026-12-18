# Check B: enrollment pattern nested lists (regexes, metadata_fields, policies.primary_key_algorithms).
# The resource lives in pattern.tf, copied from steps/step<N>.tf by `make ep-step STEP_N=<N>` (gitignored copy).
# The lists are literals on purpose: a list driven by a variable fails `terraform validate`/plan with
# "Value Conversion Error: unhandled unknown value" (ValidateConfig decodes into Go slices, and variables are unknown
# in the validate walk), reported separately. Steps (each applied, then planned, expect no changes):
#   1  base:     regexes = [cn(error)]                metadata_fields unset      pka = [RSA]
#   2  insert:   regexes = [o(no error), cn(error)]   (a first entry without error before one with error)
#   3  reorder:  regexes = [cn(error), o(no error)]
#   4  insert:   metadata_fields = [email], pka = [ECDSA, RSA]
#   5  remove:   cn's error removed from config (entry otherwise unchanged): Command is expected to keep it

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "template_name" {
  type    = string
  default = "AnyCA_lab-role"
}
variable "associated_role_name" {
  type    = string
  default = "InstanceAdmin"
}

data "keyfactor_certificate_template" "t" {
  identifier = var.template_name
}

output "pattern_id" {
  value = keyfactor_enrollment_pattern.nested.id
}
