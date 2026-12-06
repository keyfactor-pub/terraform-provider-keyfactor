variable "run_id" {
  type        = string
  default     = "prc"
  description = "Tag used in the certificate common names and the store path so concurrent demos never share resources."
}

variable "namespace" {
  type        = string
  default     = "default"
  description = "Kubernetes namespace of the K8S JKS secret that backs the store."
}

variable "keystore_password" {
  type        = string
  default     = "Tftest123456"
  sensitive   = true
  description = "Password of the JKS keystore in the backing secret."
}

variable "inventory_schedule" {
  type        = string
  default     = "30m"
  description = "Inventory schedule of the store. It must have one: without a schedule the provider cannot confirm a deployment."
}

variable "certificate_authority" {
  type        = string
  default     = "OpenBao PKI"
  description = "Keyfactor CA logical name."
}

variable "certificate_template" {
  type        = string
  default     = ""
  description = "Template short name. Mutually exclusive with certificate_enrollment_pattern; empty uses the pattern."
}

variable "certificate_enrollment_pattern" {
  type        = string
  default     = "Lab - AnyCA (lab-role)"
  description = "Enrollment pattern name (Command v25+). Mutually exclusive with certificate_template."
}

variable "use_cn_as_friendly_name" {
  type        = bool
  default     = false
  description = "Command 25.5 on kfclab rejects PFX enrollment with a friendly name, so this is false."
}

variable "use_cert_b" {
  type        = bool
  default     = false
  description = "Deploy certificate B instead of certificate A. Flipping it changes certificate_id."
}

variable "overwrite" {
  type        = bool
  default     = false
  description = "overwrite on the deployment."
}

variable "try_ed25519" {
  type        = bool
  default     = false
  description = "Also enroll an Ed25519 PFX certificate (used by lab-ed25519-check only)."
}
