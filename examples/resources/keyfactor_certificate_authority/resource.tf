# Third-party CA (EJBCA) with OAuth authentication
variable "ejbca_client_secret" {
  type      = string
  sensitive = true
}

resource "keyfactor_certificate_authority" "ejbca" {
  logical_name         = "My-EJBCA-CA"
  host_name            = "https://ejbca.example.com:8443/ejbca"
  ca_type              = 1
  forest_root          = "ejbca"
  configuration_tenant = "ejbca"

  key_retention = "Indefinite"

  allow_one_click_renewals            = true
  new_end_entity_on_renew_and_reissue = true

  full_scan_interval_minutes        = 60
  incremental_scan_interval_minutes = 10

  token_url     = "https://auth.example.com/oauth2/token"
  client_id     = "my-client-id"
  client_secret = var.ejbca_client_secret
}

# Import an existing CA
# terraform import keyfactor_certificate_authority.ejbca 1
