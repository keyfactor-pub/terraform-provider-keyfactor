variable "k8s_credentials_file" {
  type        = string
  description = "Path to the standard kubeconfig file used by the kubernetes provider (for the kubernetes_secret buddy-password resources only -- Keyfactor's own K8S stores use in-cluster pod identity, see k8s_server_password_file below). No default, on purpose: it must be the kubeconfig of the SAME lab Command is running against, and the lab env file is the single source of that (KFCLAB_KUBECONFIG). The Makefile exports it as TF_VAR_k8s_credentials_file after the lab-preflight check."

  validation {
    condition     = length(trimspace(var.k8s_credentials_file)) > 0
    error_message = "k8s_credentials_file is empty. Set KFCLAB_KUBECONFIG in the lab env file; the Makefile exports it as TF_VAR_k8s_credentials_file."
  }
}

variable "k8s_context" {
  type        = string
  description = "Context inside k8s_credentials_file that the kubernetes provider uses. No default, on purpose: with no context the provider silently uses the kubeconfig's current-context, which may be a different lab's cluster. The lab env file declares it (KFCLAB_KUBE_CONTEXT) and the Makefile exports it as TF_VAR_k8s_context after the lab-preflight check."

  validation {
    condition     = length(trimspace(var.k8s_context)) > 0
    error_message = "k8s_context is empty. Set KFCLAB_KUBE_CONTEXT in the lab env file; the Makefile exports it as TF_VAR_k8s_context."
  }
}

variable "k8s_server_password_file" {
  type        = string
  description = "Path to a flat kubeconfig JSON to use as server_password for Keyfactor K8S stores. Leave empty (default) to use kfclab's in-cluster pod-identity auth (server_username=\"kubeconfig\", no password) -- only set this for orchestrators NOT configured with the k8s-orch-rbac ServiceAccount/ClusterRole binding."
  default     = ""
}

variable "namespace" {
  type        = string
  description = "Kubernetes namespace to use for store paths."
  default     = "default"
}

variable "keystore_password" {
  type        = string
  description = "Password for K8SJKS and K8SPKCS12 keystores (required by Command)."
  default     = "Tftest123456"
  sensitive   = true
}

variable "inventory_schedule" {
  type        = string
  default     = "immediate"
  description = <<-EOT
    Inventory schedule applied to all K8S certificate stores.

    Accepted formats:
      "immediate"          : trigger inventory on next orchestrator check-in (one-shot)
      "Nm"                 : every N minutes (e.g. "30m")
      "Nh"                 : every N hours, N < 24 (e.g. "6h")
      "Daily at HH:MM:SS"  : once per day at the specified UTC time (e.g. "Daily at 12:00:00")

    CAVEAT : "immediate" drift: Command treats "immediate" as a one-shot trigger.
    Once the inventory job runs successfully (or exhausts retries) Command removes the
    schedule, so the next `terraform plan` will show the store drifting from "immediate"
    to an empty/daily schedule. This is expected behaviour.  Use a persistent schedule
    (e.g. "Daily at 12:00:00") to avoid perpetual drift after the first apply.
  EOT
}

variable "create_if_missing" {
  type        = bool
  description = "Whether to schedule a store create job on apply. Set to true to auto-create the backing K8S secret if it does not exist."
  default     = true
}

# ---------------------------------------------------------------------------
# Certificate enrollment variables
# ---------------------------------------------------------------------------

variable "certificate_authority" {
  type        = string
  default     = "OpenBao PKI"
  description = "Keyfactor CA logical name. For Windows CAs use \"Host\\\\LogicalName\"; for EJBCA/AnyCA gateways use just the logical name (e.g. \"OpenBao PKI\", the kfclab default)."
}

variable "certificate_template" {
  type        = string
  default     = ""
  description = "Short name of the certificate template to use for enrollment. Mutually exclusive with certificate_enrollment_pattern; leave empty (default) to use certificate_enrollment_pattern instead."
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

variable "use_cn_as_friendly_name" {
  type        = bool
  default     = false
  description = "PFX friendly_name behavior. Command 25.5 on kfclab rejects PFX enrollment with \"Friendly Name is not allowed\" when this defaults to true (the provider's own default) -- confirmed 2026-08-07. Defaults to false here so PFX enrollment succeeds on this lab."
}

# ---------------------------------------------------------------------------
# Opt-in knobs for the keyfactor_certificate_deployment.opaque_secret resource,
# used by the `lab-ipk-*` make targets (include_private_key / skip_removal
# regression checks). Both default to null, which leaves the attribute unset, so
# the normal lifecycle is unchanged.
# ---------------------------------------------------------------------------
variable "tls_deployment_timeout" {
  type        = string
  default     = null
  description = "deployment_timeout for keyfactor_certificate_deployment.tls_secret (Go duration string). null (default) leaves the attribute unset (provider default: 60m)."
}

# ---------------------------------------------------------------------------
# OPT-IN failing-job demo (see the lab-failjob-* make targets). Off by default, so
# the normal lifecycle is unchanged.
# ---------------------------------------------------------------------------
variable "failing_job_demo" {
  type        = bool
  default     = false
  description = "Create keyfactor_certificate_deployment.failing_job: a SECOND certificate deployed WITHOUT its private key to the already keyed opaque-secret store. The K8S orchestrator refuses that overwrite, so the job fails and is retried."
}

variable "failing_job_timeout" {
  type        = string
  default     = null
  description = "deployment_timeout for keyfactor_certificate_deployment.failing_job. null leaves the attribute unset (provider default: 60m)."
}

variable "failing_job_fail_on_job_failure" {
  type        = bool
  default     = null
  description = "fail_on_job_failure for keyfactor_certificate_deployment.failing_job. null leaves the attribute unset (default false)."
}

variable "opaque_include_private_key" {
  type        = bool
  default     = null
  description = "include_private_key for keyfactor_certificate_deployment.opaque_secret. null (default) leaves the attribute unset (provider default: true)."
}

variable "opaque_skip_removal" {
  type        = bool
  default     = null
  description = "skip_removal for keyfactor_certificate_deployment.opaque_secret. null (default) leaves the attribute unset."
}
