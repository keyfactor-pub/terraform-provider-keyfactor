variable "suffix" {
  type        = string
  default     = "_TF"
  description = "Suffix appended to the probe CA's logical_name to avoid collisions across runs."
}

variable "variant" {
  type        = string
  default     = "oauth"
  description = "Which write-only secret the probe CA carries: oauth (client_secret), cert (auth_certificate + auth_certificate_password), explicit (explicit_user + explicit_password) or live (oauth against a reachable gateway, see the GNUmakefile)."
  validation {
    condition     = contains(["oauth", "cert", "explicit", "live"], var.variant)
    error_message = "variant must be oauth, cert, explicit or live."
  }
}

variable "declare_secret" {
  type        = bool
  default     = true
  description = "Whether the configuration declares the variant's secret(s). false omits them: the PUT that follows carries none."
}

variable "known_secret" {
  type        = string
  default     = "probe-secret-not-a-real-credential"
  sensitive   = true
  description = "The value of the oauth client_secret / explicit_password. A throwaway for the unreachable variants; the GNUmakefile passes the lab's own OAuth client secret from the env file (never printed) for the live variant."
}

variable "host_name" {
  type        = string
  default     = "fake-tfdemo-secret-probe-ca.invalid.test"
  description = "Unreachable host name for the throwaway variants (force_save bypasses Command's connectivity test). The live variant is given a reachable gateway."
}

variable "force_save" {
  type        = bool
  default     = true
  description = "force_save for the probe CA: true bypasses Command's connectivity test; the live variant sets false so Command tests the stored credential."
}

variable "token_url" {
  type        = string
  default     = "https://idp.invalid.test/oauth/token"
  description = "OAuth token URL of the probe CA (oauth and live variants)."
}

variable "client_id" {
  type        = string
  default     = "tf-secret-probe"
  description = "OAuth client id of the probe CA (oauth and live variants)."
}

variable "scope" {
  type        = string
  default     = ""
  description = "OAuth scope of the probe CA; empty leaves it unset."
}

variable "audience" {
  type        = string
  default     = ""
  description = "OAuth audience of the probe CA; empty leaves it unset."
}

variable "monitor_thresholds" {
  type        = bool
  default     = false
  description = "Toggled to force an Update() whose request carries no secret."
}

variable "auth_certificate_password" {
  type        = string
  default     = "fakepassword"
  description = "Password of the throwaway authcert.pfx (cert variant; see `make authcert`)."
}
