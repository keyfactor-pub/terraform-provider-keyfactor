variable "command_ca_certificate" {
  type        = string
  default     = null
  description = "Path to the CA certificate to trust for the Keyfactor Command API. Null leaves the attribute unset."
}

variable "auth_ca_certificate" {
  type        = string
  default     = null
  description = "Path to the CA certificate to trust for the OAuth identity provider. Null leaves the attribute unset."
}

variable "skip_tls_verify" {
  type        = bool
  default     = null
  description = "Provider skip_tls_verify. Null leaves the attribute unset, so KEYFACTOR_SKIP_VERIFY decides."
}

variable "role_name" {
  type        = string
  default     = "Administrator"
  description = "Name of a security role that exists in Command. The data source only exists to make the provider connect."
}
