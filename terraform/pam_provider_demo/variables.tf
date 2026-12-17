variable "suffix" {
  type        = string
  default     = "_TF"
  description = "Suffix appended to the PAM provider name to avoid conflicts across runs."
}

variable "vault_host" {
  type        = string
  description = "Hostname of the lab's OpenBao/Vault instance. No default: the Vault belongs to one lab, so a default would point a run against another lab at it. Supply it through TF_VAR_vault_host (the lab env file is the natural place), next to TF_VAR_vault_token."
}

variable "vault_token" {
  type        = string
  sensitive   = true
  default     = null
  description = "Vault token for the PAM provider's secret parameter. No default -- supply via TF_VAR_vault_token. This is a write-only secret parameter; Command never returns it, so it cannot be read back or drift-checked."
}

variable "vault_path_prefix" {
  type        = string
  default     = "secret/kfclab"
  description = "Secret path prefix in Vault/OpenBao for this PAM provider."
}

variable "clear_param_values" {
  type        = bool
  default     = false
  description = "Declare param_values = [] (an explicit empty list) instead of the three parameter values. Only lab-oob-clear-params-check sets it."
}
