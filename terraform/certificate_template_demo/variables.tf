variable "template_short_name" {
  type        = string
  default     = "AnyCA_lab-role"
  description = "Short name (or integer ID) of an existing certificate template to import. Defaults to the kfclab lab's AnyCA_lab-role template (id 6 per lab inventory)."
}

variable "friendly_name_override" {
  type        = string
  default     = null
  description = "friendly_name to set on the template. Leave unset (null, the default) to leave friendly_name unmanaged: nothing about it is planned or changed. An explicit empty string is a real value: it sets friendly_name to empty. lab-update sets a new name to exercise Update(), then sets this back to the value captured from the Command API before the change (which can be empty) through -var-file."
}
