# Offline: restrict_cas = true with certificate_authority_ids = [] must still fail `terraform validate`.
resource "keyfactor_enrollment_pattern" "bad" {
  name                      = "tf-rc10-ep-restrict-invalid"
  template_id               = 1
  allowed_enrollment_types  = 3
  use_ad_permissions        = false
  associated_role_names     = ["InstanceAdmin"]
  restrict_cas              = true
  certificate_authority_ids = []
}
