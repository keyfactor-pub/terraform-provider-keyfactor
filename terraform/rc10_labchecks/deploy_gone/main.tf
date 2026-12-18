# Check F, part 2: a certificate deployed with an alias to the store from ../deploy_store (store_id comes from there).

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "certificate_authority" { type = string }
variable "certificate_enrollment_pattern" { type = string }
variable "store_id" { type = string }

resource "keyfactor_certificate" "c" {
  common_name                    = "tf-${var.run_id}-deploy-gone.example.com"
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  use_cn_as_friendly_name        = false
}

resource "keyfactor_certificate_deployment" "d" {
  certificate_id       = keyfactor_certificate.c.certificate_id
  certificate_store_id = var.store_id
  certificate_alias    = "jks/tf-${var.run_id}-deploy-gone"
}
