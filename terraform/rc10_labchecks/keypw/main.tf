# Check A: key_password convergence when Command cannot recover the keystore.
# Both certificates are CSR-enrolled (Command holds no private key) with certificate_format = "PFX", so any
# keystore recovery with a new key_password fails and the provider must warn once and then converge.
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

resource "tls_private_key" "a" {
  algorithm = "RSA"
  rsa_bits  = 2048
}
resource "tls_cert_request" "a" {
  private_key_pem = tls_private_key.a.private_key_pem
  subject {
    common_name = "tf-${var.run_id}-kp-a.example.com"
  }
}
resource "tls_private_key" "late" {
  algorithm = "RSA"
  rsa_bits  = 2048
}
resource "tls_cert_request" "late" {
  private_key_pem = tls_private_key.late.private_key_pem
  subject {
    common_name = "tf-${var.run_id}-kp-late.example.com"
  }
}

resource "keyfactor_certificate" "a" {
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  csr                            = tls_cert_request.a.cert_request_pem
  certificate_format             = "PFX"
  key_password                   = var.kp_a
}

resource "keyfactor_certificate" "late" {
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  csr                            = tls_cert_request.late.cert_request_pem
  certificate_format             = "PFX"
  key_password                   = var.kp_late
}

output "cert_ids" {
  value = { a = keyfactor_certificate.a.certificate_id, late = keyfactor_certificate.late.certificate_id }
}
