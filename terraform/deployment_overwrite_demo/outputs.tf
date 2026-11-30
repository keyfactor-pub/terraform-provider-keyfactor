output "certificate_a_id" {
  value = keyfactor_certificate.a.certificate_id
}

output "certificate_b_id" {
  value = keyfactor_certificate.b.certificate_id
}

output "store_id" {
  value = keyfactor_certificate_store.jks.id
}

output "deployed_alias" {
  value = local.deployed_alias
}

# The generated PFX password of certificate A: lab-overwrite-check checks its composition.
output "enrollment_password_a" {
  value     = keyfactor_certificate.a.enrollment_password
  sensitive = true
}

output "ed25519_private_key" {
  value     = var.try_ed25519 ? keyfactor_certificate.ed25519[0].private_key : null
  sensitive = true
}
