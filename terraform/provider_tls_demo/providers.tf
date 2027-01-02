# Every provider TLS option under test is a variable so the lab-tls-check target
# can run the same configuration with different settings. A null variable leaves
# the provider attribute unset.
provider "keyfactor" {
  command_ca_certificate = var.command_ca_certificate
  auth_ca_certificate    = var.auth_ca_certificate
  skip_tls_verify        = var.skip_tls_verify
}
