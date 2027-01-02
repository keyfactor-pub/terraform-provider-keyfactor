locals {
  # Use exactly one of certificate_template or certificate_enrollment_pattern.
  # Set the unused one to null so the provider's XOR validation is satisfied.
  tmpl    = var.certificate_template != "" ? var.certificate_template : null
  pattern = var.certificate_enrollment_pattern != "" ? var.certificate_enrollment_pattern : null

  # var.suffix defaults to "_TF" for non-DNS resource naming (roles,
  # applications, etc.), but an underscore embedded in a certificate common
  # name / SAN makes this lab's EJBCA/OpenBao backend reject the enrollment
  # outright with a generic "invalid custom extension or certificate policy
  # OIDs" error (confirmed 2026-08-08: identical CSR/PFX requests succeed
  # with a hyphen in the hostname and fail only with an underscore -- this
  # is CA-side hostname/RFC policy enforcement, not a provider bug).
  # dns_suffix swaps underscores for hyphens so hostnames stay DNS-valid
  # regardless of what var.suffix is set to.
  dns_suffix = replace(var.suffix, "_", "-")
}

# -------------------------------------------------------------------------
# Example 1: Minimal PFX enrollment
#
# The simplest possible certificate : only the required fields.
# Keyfactor Command picks the key algorithm and size from the template
# defaults. The signed certificate and private key are returned in PEM
# format (provider default).
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "minimal_pfx" {
  common_name                    = "tf-demo-minimal-pfx${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name
}

# -------------------------------------------------------------------------
# Example 2: Full PFX enrollment
#
# Demonstrates every commonly used field:
#   - Explicit EC P-521 key algorithm
#   - DNS and IP SANs
#   - Custom metadata fields (in-place updatable : no certificate replacement)
#   - Automatic renewal config (in-place updatable : no certificate replacement)
#   - Explicit PEM output format
#
# The template must have KeyRetention enabled for the private key to be returned.
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "full_pfx" {
  common_name                    = "tf-demo-full-pfx${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  # Explicit key algorithm : EC P-521
  key_type = "ECC"
  curve    = "P-521"

  # Subject alternative names
  dns_sans = [
    "tf-demo-full-pfx${local.dns_suffix}.example.com",
    "alt.tf-demo-full-pfx${local.dns_suffix}.example.com",
  ]
  ip_sans = ["10.0.0.1", "10.1.0.2"]

  # Custom metadata tracked in Command (in-place updatable; cleared on server when omitted).
  # Only "Email-Contact" is set -- kfclab defines no "Owner" metadata field, and Command
  # rejects unknown metadata field names with "Invalid Metadata Name: 'Owner'" (confirmed
  # 2026-08-07, see certificate_csr_demo for the same fix). Setting metadata_email=""
  # omits this block entirely, same as removing it from config.
  metadata = var.metadata_email != "" ? {
    "Email-Contact" = var.metadata_email
  } : null

  # Trigger automatic renewal when fewer than renew_days remain (in-place updatable; disabled when 0)
  # Setting renew_days=0 omits this block : same as removing it from config.
  renewal_config = var.renew_days > 0 ? {
    renew_days = var.renew_days
  } : null

  # certificate_format = "PEM"
}

# -------------------------------------------------------------------------
# Example 3: RSA 2048-bit key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "rsa_2048" {
  common_name                    = "tf-demo-rsa2048${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "RSA"
  key_size = 2048
}

# -------------------------------------------------------------------------
# Example 4: RSA 3072-bit key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "rsa_3072" {
  common_name                    = "tf-demo-rsa3072${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "RSA"
  key_size = 3072
}

# -------------------------------------------------------------------------
# Example 5: RSA 4096-bit key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "rsa_4096" {
  common_name                    = "tf-demo-rsa4096${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "RSA"
  key_size = 4096
}

# -------------------------------------------------------------------------
# Example 6: RSA 8192-bit key
#
# Very large key : enrollment may take longer than other key sizes.
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "rsa_8192" {
  common_name                    = "tf-demo-rsa8192${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "RSA"
  key_size = 8192
}

# -------------------------------------------------------------------------
# Example 7: ECC P-256 key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "ecc_p256" {
  common_name                    = "tf-demo-ecc256${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "ECC"
  curve    = "P-256"
}

# -------------------------------------------------------------------------
# Example 8: ECC P-384 key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "ecc_p384" {
  common_name                    = "tf-demo-ecc384${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "ECC"
  curve    = "P-384"
}

# -------------------------------------------------------------------------
# Example 9: ECC P-521 key
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "ecc_p521" {
  common_name                    = "tf-demo-ecc521${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "ECC"
  curve    = "P-521"
}

# -------------------------------------------------------------------------
# Example 10: Ed25519 key
#
# Requires Command v11.7+ and a CA configured to issue Ed25519 certificates.
# Not all CAs or templates support this algorithm : the enrollment will fail
# with a CA error if it is not supported.
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "ed25519" {
  common_name                    = "tf-demo-ed25519${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "Ed25519"
}

# -------------------------------------------------------------------------
# Example 11: Ed448 key
#
# OFF BY DEFAULT (var.enable_ed448 = false). The kfclab OpenBao CA rejects
# Ed448 ("...invalid custom extension or certificate policy OIDs..."), so with
# it on the first apply fails and leaves the other certificates enrolled and
# unrevoked. Turn it on only against a CA that issues Ed448:
#   make lifecycle TF_VAR_enable_ed448=true
#
# Requires Command v11.7+ and a CA explicitly configured for Ed448.
# Not widely supported : the enrollment will fail with a CA error if the
# CA or template does not support this algorithm.
# -------------------------------------------------------------------------
resource "keyfactor_certificate" "ed448" {
  count = var.enable_ed448 ? 1 : 0

  common_name                    = "tf-demo-ed448${local.dns_suffix}.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name

  key_type = "Ed448"
}
