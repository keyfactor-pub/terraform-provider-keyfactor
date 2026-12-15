variable "template_short_name" {
  type        = string
  default     = "AnyCA_lab-role"
  description = "Short name (or integer ID) of an existing certificate template to import. Defaults to AnyCA_lab-role. The Makefile resolves the template's ID by this name on the lab it runs against (no baked-in ID) and exports the name as TF_VAR_template_short_name."
}

variable "friendly_name_override" {
  type        = string
  default     = null
  description = "friendly_name to set on the template. Leave unset (null, the default) to leave friendly_name unmanaged: nothing about it is planned or changed. An explicit empty string is a real value: it sets friendly_name to empty. lab-update sets a new name to exercise Update(), then sets this back to the value captured from the Command API before the change (which can be empty) through -var-file."
}
