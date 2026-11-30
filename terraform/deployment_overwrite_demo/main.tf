# A K8S JKS store, two PFX certificates enrolled with a provider-generated password
# (no key_password), and one deployment whose certificate_id moves from A to B.
# See the GNUmakefile for the check that runs it.

locals {
  tmpl             = var.certificate_template != "" ? var.certificate_template : null
  pattern          = var.certificate_enrollment_pattern != "" ? var.certificate_enrollment_pattern : null
  client_machine   = "k8s-orchestrator-tf-${var.run_id}"
  deployed_alias   = "jks/tf-${var.run_id}-overwrite"
  deployed_cert_id = var.use_cert_b ? keyfactor_certificate.b.certificate_id : keyfactor_certificate.a.certificate_id
}

data "keyfactor_agents" "k8s" {
  status_filter     = 2        # Approved only
  capability_filter = "K8SJKS" # Any agent with the K8S JKS capability
}

resource "keyfactor_certificate_store" "jks" {
  client_machine     = local.client_machine
  store_path         = "${var.namespace}/tf-${var.run_id}-overwrite-jks"
  agent_identifier   = data.keyfactor_agents.k8s.agents[0].agent_id
  store_type         = "K8SJKS"
  store_password     = var.keystore_password
  server_username    = "kubeconfig"
  server_use_ssl     = true
  inventory_schedule = var.inventory_schedule
  create_if_missing  = true
  properties = {
    KubeSecretType           = "jks"
    CertificateDataFieldName = "jks"
  }
}

resource "keyfactor_certificate" "a" {
  common_name                    = "tf-${var.run_id}-overwrite-a.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name
}

resource "keyfactor_certificate" "b" {
  common_name                    = "tf-${var.run_id}-overwrite-b.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name
}

resource "keyfactor_certificate_deployment" "jks" {
  certificate_id       = local.deployed_cert_id
  certificate_store_id = keyfactor_certificate_store.jks.id
  certificate_alias    = local.deployed_alias
  overwrite            = var.overwrite
}

# Ed25519 key, PFX enrollment: the provider unpacks the PFX and must emit a PKCS#8 private key.
resource "keyfactor_certificate" "ed25519" {
  count = var.try_ed25519 ? 1 : 0

  common_name                    = "tf-${var.run_id}-overwrite-ed25519.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name
  key_type                       = "Ed25519"
}
