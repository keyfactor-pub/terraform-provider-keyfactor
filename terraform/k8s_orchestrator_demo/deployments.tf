# ---------------------------------------------------------------------------
# Certificate enrollment
# ---------------------------------------------------------------------------
locals {
  tmpl    = var.certificate_template != "" ? var.certificate_template : null
  pattern = var.certificate_enrollment_pattern != "" ? var.certificate_enrollment_pattern : null
}

resource "keyfactor_certificate" "demo" {
  common_name                    = "tf-k8s-demo.example.com"
  certificate_authority          = var.certificate_authority
  certificate_template           = local.tmpl
  certificate_enrollment_pattern = local.pattern
  key_password                   = var.key_password
  use_cn_as_friendly_name        = var.use_cn_as_friendly_name
}

# ---------------------------------------------------------------------------
# Deploy to all stores that support add-certificate operations.
#
# K8SNS and K8SCluster are NOT discovery-only: on Command 26.x their store types
# report SupportedOperations Add=true, Remove=true, PrivateKeyAllowed=Optional and
# CustomAliasAllowed=Required, so each deployment below must carry a
# certificate_alias that names the target secret. The alias both selects the secret
# type (tls|opaque) and the secret name; see the alias formats below.
#
# K8SCert manages Kubernetes CSR objects (certificates.k8s.io/v1) which are
# read-only : the Add operation is not supported by this store type.
#
# Alias format per store type (from k8s-orchestrator docs):
#   K8STLSSecr  : Command's own CertificateStoreTypes metadata marks this store type
#                 CustomAliasAllowed = "Forbidden": supplying certificate_alias (or
#                 overwrite) is invalid and Command rejects the deploy request before
#                 any orchestrator job is dispatched. The cert is placed into the
#                 store's backing secret by store path alone : no alias needed.
#   K8SSecret   : same as K8STLSSecr.
#   K8SJKS      : "<CertificateDataFieldName>/<keystore-alias>"
#                 CertificateDataFieldName defaults to "jks" when not set.
#                 Example: "jks/my-cert"
#   K8SPKCS12   : "<CertificateDataFieldName>/<keystore-alias>"
#                 CertificateDataFieldName defaults to ".p12" when not set.
#                 Example: ".p12/my-cert"
#   K8SNS       : "<tls|opaque>/<secret_name>" or "secrets/<tls|opaque>/<secret_name>"
#                 The secret lives in the store's namespace (store_path). The extension
#                 accepts both forms for Add/Remove but its Inventory reports the short
#                 "<type>/<name>" form, which is what the provider's inventory
#                 verification matches against. Examples: "tls/tf-k8s-demo-ns" (used by
#                 ns_tls below) and "secrets/opaque/tf-k8s-demo-ns-opaque" (ns_opaque_longform,
#                 opt-in: see var.ns_long_alias_deployment).
#   K8SCluster  : "<namespace>/secrets/<tls|opaque>/<secret_name>" (also what Inventory
#                 reports). Example: "default/secrets/tls/tf-k8s-demo-cluster".
#
# `overwrite` is deliberately not set on the K8SNS/K8SCluster deployments (nor on
# jks/pkcs12): Command only accepts overwrite = true for an alias it already tracks in
# the store's inventory, so it is invalid on a first deploy.
# ---------------------------------------------------------------------------

resource "keyfactor_certificate_deployment" "tls_secret" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_tls_secret.id
  # K8STLSSecr: no certificate_alias / overwrite here : see the CustomAliasAllowed
  # note above. This resource uses full inventory-based verification (the default
  # apply behavior): the resource waits for the deployed certificate to appear in
  # the store's inventory before completing.
}

resource "keyfactor_certificate_deployment" "opaque_secret" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_opaque_secret.id
  # Opt-in knobs (null = attribute unset); see the lab-ipk-* make targets.
  include_private_key  = var.opaque_include_private_key
  skip_removal         = var.opaque_skip_removal
  # K8SSecret: same pattern as tls_secret above.
}

resource "keyfactor_certificate_deployment" "jks" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_jks.id
  certificate_alias    = "jks/tf-k8s-demo"
}

resource "keyfactor_certificate_deployment" "jks_buddy" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_jks_buddy.id
  certificate_alias    = "jks/tf-k8s-demo"
}

resource "keyfactor_certificate_deployment" "pkcs12" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_pkcs12.id
  certificate_alias    = ".p12/tf-k8s-demo"
}

resource "keyfactor_certificate_deployment" "pkcs12_buddy" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_pkcs12_buddy.id
  certificate_alias    = ".p12/tf-k8s-demo"
}

# K8SNS (short-form alias, the form real deployments use). Creates K8S secret
# "tf-k8s-demo-ns" of type kubernetes.io/tls in the store's namespace.
resource "keyfactor_certificate_deployment" "ns_tls" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_ns.id
  certificate_alias    = "tls/tf-k8s-demo-ns"
}

# K8SNS (documented long-form alias "secrets/<type>/<name>"). Opt-in, see the note on
# var.ns_long_alias_deployment: the provider's exact-match inventory verification cannot
# find a long-form alias because K8SNS Inventory reports "<type>/<name>". Serialized after
# ns_tls so two Management jobs never target the same store concurrently.
resource "keyfactor_certificate_deployment" "ns_opaque_longform" {
  count                = var.ns_long_alias_deployment ? 1 : 0
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_ns.id
  certificate_alias    = "secrets/opaque/tf-k8s-demo-ns-opaque"
  depends_on           = [keyfactor_certificate_deployment.ns_tls]
}

# K8SCluster: alias is "<namespace>/secrets/<type>/<name>". Creates K8S secret
# "tf-k8s-demo-cluster" of type kubernetes.io/tls in var.namespace.
resource "keyfactor_certificate_deployment" "cluster_tls" {
  certificate_id       = keyfactor_certificate.demo.certificate_id
  certificate_store_id = keyfactor_certificate_store.k8s_cluster.id
  certificate_alias    = "${var.namespace}/secrets/tls/tf-k8s-demo-cluster"
}
