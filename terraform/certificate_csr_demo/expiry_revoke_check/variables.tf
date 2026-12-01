variable "suffix" {
  type        = string
  default     = "-expchk"
  description = "Suffix appended to every common name so the test certificates are easy to identify (and never collide with another demo's certificates). Keep it free of underscores: the lab CA rejects them in a hostname."
}

variable "certificate_authority" {
  type        = string
  default     = "OpenBao PKI"
  description = "Command CA logical name."
}

variable "certificate_template" {
  type        = string
  default     = ""
  description = "Short name of the certificate template. Mutually exclusive with certificate_enrollment_pattern."
}

variable "certificate_enrollment_pattern" {
  type        = string
  default     = "Lab - AnyCA (lab-role)"
  description = "Enrollment pattern name (Command v25+). Mutually exclusive with certificate_template."
}

# One certificate per case. renew_days = 0 omits renewal_config entirely.
variable "cases" {
  type = map(object({ renew_days = number }))
  default = {
    # Revoked out of band, no renewal_config.
    c1_revoked_norc = { renew_days = 0 }
    # Revoked out of band, renewal_config with a window far smaller than the validity.
    c2_revoked_rc = { renew_days = 1 }
    # Not revoked; the window is widened past the remaining validity in the "window" pass.
    c3_window_rc = { renew_days = 1 }
    # Not revoked, no renewal_config: the control that shows nothing triggers.
    c4_norc_control = { renew_days = 0 }
    # Revoked out of band AND the window is widened in the "window" pass.
    c5_revoked_window_rc = { renew_days = 1 }
  }
}

# Second plan pass: when greater than 0, replaces renew_days for every case in window_cases. The
# kfclab roles issue certificates valid for 30 days, so 60 days puts those certificates inside their
# renewal window, which is the same code path as an already-expired certificate (time remaining <= window).
variable "window_renew_days" {
  type    = number
  default = 0
}

variable "window_cases" {
  type    = list(string)
  default = ["c3_window_rc", "c5_revoked_window_rc"]
}
