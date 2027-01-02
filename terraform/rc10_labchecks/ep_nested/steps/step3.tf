# step 3 (see ../main.tf)
resource "keyfactor_enrollment_pattern" "nested" {
  name                     = "tf-${var.run_id}-ep-nested"
  template_id              = data.keyfactor_certificate_template.t.id
  description              = "rc10 lab check: nested lists (throwaway)"
  allowed_enrollment_types = 3
  template_default         = false
  use_ad_permissions       = false
  associated_role_names    = [var.associated_role_name]

  regexes = [
    { subject_part = "CN", regex = "^tf-.*$", error = "CN must start with tf-" },
    { subject_part = "O", regex = "^Keyfactor.*$" },
  ]

  policies = {
    primary_key_algorithms = [
      { name = "RSA", bit_lengths = [2048, 4096] },
    ]
  }
}
