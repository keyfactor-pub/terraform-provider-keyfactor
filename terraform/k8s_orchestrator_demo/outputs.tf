output "agent_id" {
  description = "Agent ID used for all K8S stores."
  value       = local.agent_id
}

output "store_ids" {
  description = "IDs of the created K8S certificate stores."
  value = {
    k8s_tls_secret    = keyfactor_certificate_store.k8s_tls_secret.id
    k8s_opaque_secret = keyfactor_certificate_store.k8s_opaque_secret.id
    k8s_cert          = keyfactor_certificate_store.k8s_cert.id
    k8s_jks           = keyfactor_certificate_store.k8s_jks.id
    k8s_jks_buddy     = keyfactor_certificate_store.k8s_jks_buddy.id
    k8s_pkcs12        = keyfactor_certificate_store.k8s_pkcs12.id
    k8s_pkcs12_buddy  = keyfactor_certificate_store.k8s_pkcs12_buddy.id
    k8s_ns            = keyfactor_certificate_store.k8s_ns.id
    k8s_cluster       = keyfactor_certificate_store.k8s_cluster.id
  }
}

output "opaque_certificate_id" {
  description = "Command certificate ID deployed by keyfactor_certificate_deployment.opaque_secret (used by the lab-ipk-oob-* targets)."
  value       = keyfactor_certificate.demo.certificate_id
}

output "ns_cluster_deployment_aliases" {
  description = "Aliases of the K8SNS / K8SCluster deployments (verification aid for the UO job tally and `kubectl get secret`)."
  value = {
    ns_tls             = keyfactor_certificate_deployment.ns_tls.certificate_alias
    ns_opaque_longform = [for d in keyfactor_certificate_deployment.ns_opaque_longform : d.certificate_alias]
    cluster_tls        = keyfactor_certificate_deployment.cluster_tls.certificate_alias
  }
}
