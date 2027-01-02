# Check F, part 1: the throwaway K8S JKS store the deployment goes to. It has its own state so that, once the store
# is deleted outside Terraform, the deployment config (../deploy_gone) holds only the certificate and deployment.

variable "run_id" {
  type    = string
  default = "rc10"
}
variable "namespace" {
  type    = string
  default = "default"
}

data "keyfactor_agents" "k8s" {
  status_filter     = 2
  capability_filter = "K8SJKS"
}

resource "keyfactor_certificate_store" "jks" {
  client_machine     = "k8s-orchestrator-tf-${var.run_id}-gone"
  store_path         = "${var.namespace}/tf-${var.run_id}-deploy-gone-jks"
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

output "store_id" {
  value = keyfactor_certificate_store.jks.id
}
