variable "suffix" {
  type        = string
  default     = "_TF"
  description = "Suffix appended to certificate common names to avoid conflicts with existing certificates."
}

variable "certificate_authority" {
  type        = string
  default     = "OpenBao PKI"
  description = "Keyfactor CA logical name. For Windows CAs use \"Host\\\\LogicalName\"; for EJBCA/AnyCA gateways use just the logical name (e.g. \"OpenBao PKI\", the kfclab default)."
}

variable "certificate_template" {
  type        = string
  default     = ""
  description = "Short name of the certificate template to use for enrollment. Mutually exclusive with certificate_enrollment_pattern."
}

variable "certificate_enrollment_pattern" {
  type        = string
  default     = "Lab - AnyCA (lab-role)"
  description = "Name of the enrollment pattern to use (Command v25+ / EJBCA). Mutually exclusive with certificate_template. Defaults to the kfclab lab's pattern; set to \"\" and certificate_template instead for labs without enrollment patterns (pre-v25)."
}

variable "key_password" {
  type        = string
  default     = "Tftest123456"
  sensitive   = true
  description = "Password used to protect the PKCS#12/PFX output. Required for private key recovery."
}

variable "metadata_email" {
  type        = string
  default     = "infosec@example.com"
  description = "Value for the Email-Contact metadata field on the full_pfx certificate. kfclab only defines the Email-Contact metadata field (see lab inventory) -- there is no \"Owner\" field on this lab, so this demo no longer sets one (a previous version did, and Command rejected it with \"Invalid Metadata Name: 'Owner'\"). Set to \"\" to omit the metadata block entirely."
}

# renew_days must stay WELL BELOW the validity of the certificates the lab CA issues.
# kfclab's OpenBao CA issues ~30-day certificates; with the previous default of 30 (and
# lab-update's 60) the certificate was always inside its renewal window, so the provider
# (correctly) planned a replacement on every plan: the "in-place update path" step really
# replaced the certificate and the drift check never converged. 7 (and 10 in `make
# lab-update`) leave about three weeks of headroom. Replacement inside the renewal window
# is exercised deliberately, and only there, by `make lab-expiry-revoke-check` in
# ../certificate_csr_demo.
variable "renew_days" {
  type        = number
  default     = 7
  description = "Trigger automatic renewal when fewer than this many days remain before expiry (full_pfx only). Keep it well below the validity of the certificates your CA issues (kfclab's CA issues about 30 days), or the certificate is always inside the renewal window and every plan replaces it."
}

variable "enable_ed448" {
  type        = bool
  default     = false
  description = "Also enroll an Ed448 certificate. Off by default: the kfclab OpenBao CA rejects Ed448 (\"invalid custom extension or certificate policy OIDs\"), which would fail the first apply and leave the other certificates enrolled. Set true (TF_VAR_enable_ed448=true) only against a CA that issues Ed448."
}

variable "use_cn_as_friendly_name" {
  type        = bool
  default     = false
  description = "PFX friendly_name behavior. Command 25.5 on kfclab rejects PFX enrollment with \"Friendly Name is not allowed\" when this defaults to true (the provider's own default) -- confirmed 2026-08-07. Defaults to false here so PFX enrollment succeeds on this lab; see keyfactor_certificate's use_cn_as_friendly_name description for the \"allow custom friendly name\" Application Setting this otherwise depends on."
}
