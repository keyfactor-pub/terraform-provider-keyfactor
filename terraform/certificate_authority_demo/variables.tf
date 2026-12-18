variable "logical_name" {
  type        = string
  default     = "OpenBao PKI"
  description = "Logical name of the existing lab CA to import (see `make api-list-cas-short`). The Makefile looks the CA up by this name (CA_NAME) and exports the value it finds as TF_VAR_logical_name."
}

variable "host_name" {
  type        = string
  description = "Host name of the existing lab CA to import. No default: it differs from lab to lab, so the Makefile reads it from the CA it looked up by name and exports it as TF_VAR_host_name."
}

variable "ca_type" {
  type        = number
  description = "CA type of the existing lab CA to import (0=DCOM, 1=HTTPS/EJBCA). No default: the Makefile reads it from the CA it looked up by name and exports it as TF_VAR_ca_type."
}
