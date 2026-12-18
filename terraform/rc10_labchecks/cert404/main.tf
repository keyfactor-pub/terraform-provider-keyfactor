# Cert 404: a certificate deleted from Command outside Terraform must leave the state with a
# "Certificate not found" warning, and the next plan must create it again.
#   cert "plain":  no collection_id
#   cert "scoped": collection_id set (the read is scoped to a collection; the provider re-reads it unscoped)
# use_collection = false leaves the scoped certificate (and the collection) out.

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "certificate_authority" { type = string }
variable "certificate_enrollment_pattern" { type = string }
variable "use_collection" {
  type    = bool
  default = true
}

resource "keyfactor_certificate" "plain" {
  common_name                    = "tf-${var.run_id}-404-plain.example.com"
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  use_cn_as_friendly_name        = false
}

resource "keyfactor_certificate_collection" "scope" {
  count             = var.use_collection ? 1 : 0
  name              = "tf-${var.run_id}-404-collection"
  description       = "rc10 lab check: cert 404 with collection_id (throwaway)"
  query             = "CN -contains \"tf-${var.run_id}-404\""
  show_on_dashboard = false
}

resource "keyfactor_certificate" "scoped" {
  count                          = var.use_collection ? 1 : 0
  common_name                    = "tf-${var.run_id}-404-scoped.example.com"
  certificate_authority          = var.certificate_authority
  certificate_enrollment_pattern = var.certificate_enrollment_pattern
  use_cn_as_friendly_name        = false
  collection_id                  = keyfactor_certificate_collection.scope[0].id
}

output "cert_ids" {
  value = {
    plain  = keyfactor_certificate.plain.certificate_id
    scoped = var.use_collection ? keyfactor_certificate.scoped[0].certificate_id : null
  }
}
