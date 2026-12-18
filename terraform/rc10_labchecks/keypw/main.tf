# Check A: key_password convergence.
# Intended: a certificate whose keystore Command cannot recover (template KeyRetention None, or CSR-enrolled with
# certificate_format = "PFX"), so changing key_password gives the "Certificate keystore not refreshed" warning once.
# Neither exists on kfclab: every template retains keys, and the provider rejects key_password and
# certificate_format = "PFX" on a CSR enrollment. So these are PFX enrollments whose key IS recoverable: the
# check is that key_password changes (and key_password added later) converge to "No changes", warning or not.
#   cert "a":    key_password set at create (kp_a), then changed
#   cert "late": created without key_password, key_password added later (kp_late)

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "certificate_authority" { type = string }
variable "certificate_enrollment_pattern" { type = string }
variable "kp_a" {
  type      = string
  default   = null
  sensitive = true
}
variable "kp_late" {
  type      = string
  default   = null
  sensitive = true
}

resource "keyfactor_certificate" "a" {
  common_name                    = "tf-${var.run_id}-kp-a.example.com"
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  use_cn_as_friendly_name        = false
  certificate_format             = "PFX"
  key_password                   = var.kp_a
}

resource "keyfactor_certificate" "late" {
  common_name                    = "tf-${var.run_id}-kp-late.example.com"
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  use_cn_as_friendly_name        = false
  certificate_format             = "PFX"
  key_password                   = var.kp_late
}

output "cert_ids" {
  value = { a = keyfactor_certificate.a.certificate_id, late = keyfactor_certificate.late.certificate_id }
}
