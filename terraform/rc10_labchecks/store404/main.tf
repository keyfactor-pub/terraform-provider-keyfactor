# Store 404: a store deleted outside Terraform must leave the state with a "Certificate store not found" warning,
# the next plan must create it again, and importing the deleted id must still fail.
# ghost = true only declares a second block to import the deleted id into (never applied).

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "namespace" {
  type    = string
  default = "default"
}
variable "ghost" {
  type    = bool
  default = false
}

data "keyfactor_agents" "k8s" {
  status_filter     = 2
  capability_filter = "K8SJKS"
}

resource "keyfactor_certificate_store" "s" {
  client_machine     = "k8s-orchestrator-tf-${var.run_id}-s404"
  store_path         = "${var.namespace}/tf-${var.run_id}-store404-jks"
  agent_identifier   = data.keyfactor_agents.k8s.agents[0].agent_id
  store_type         = "K8SJKS"
  store_password     = "Tftest123456"
  server_username    = "kubeconfig"
  server_use_ssl     = true
  inventory_schedule = "30m"
  create_if_missing  = true
  properties = {
    KubeSecretType           = "jks"
    CertificateDataFieldName = "jks"
  }
}

resource "keyfactor_certificate_store" "ghost" {
  count              = var.ghost ? 1 : 0
  client_machine     = "k8s-orchestrator-tf-${var.run_id}-s404-ghost"
  store_path         = "${var.namespace}/tf-${var.run_id}-store404-ghost"
  agent_identifier   = data.keyfactor_agents.k8s.agents[0].agent_id
  store_type         = "K8SJKS"
  server_username    = "kubeconfig"
  server_use_ssl     = true
  inventory_schedule = "30m"
}

output "store_id" {
  value = keyfactor_certificate_store.s.id
}
