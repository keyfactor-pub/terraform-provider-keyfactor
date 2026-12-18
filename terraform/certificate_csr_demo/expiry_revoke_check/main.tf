# Evidence harness for "what makes keyfactor_certificate plan a replacement
# when the certificate is revoked or expired?". Driven by the
# `lab-expiry-revoke-check` target in ../GNUmakefile; not part of the demo
# harness. Every certificate is enrolled from a locally generated CSR.
locals {
  tmpl       = var.certificate_template != "" ? var.certificate_template : null
  pattern    = var.certificate_enrollment_pattern != "" ? var.certificate_enrollment_pattern : null
  dns_suffix = replace(var.suffix, "_", "-")

  renew_days = {
    for k, v in var.cases : k => (var.window_renew_days > 0 && contains(var.window_cases, k)) ? var.window_renew_days : v.renew_days
  }
}

resource "tls_private_key" "case" {
  for_each  = var.cases
  algorithm = "RSA"
  rsa_bits  = 2048
}

resource "tls_cert_request" "case" {
  for_each        = var.cases
  private_key_pem = tls_private_key.case[each.key].private_key_pem
  subject {
    common_name = "tf-${replace(each.key, "_", "-")}${local.dns_suffix}.example.com"
  }
}

resource "keyfactor_certificate" "case" {
  for_each = var.cases

  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  csr                            = tls_cert_request.case[each.key].cert_request_pem

  renewal_config = local.renew_days[each.key] > 0 ? {
    renew_days = local.renew_days[each.key]
  } : null
}

output "certificate_ids" {
  description = "Command certificate id per case."
  value       = { for k, c in keyfactor_certificate.case : k => c.id }
}
