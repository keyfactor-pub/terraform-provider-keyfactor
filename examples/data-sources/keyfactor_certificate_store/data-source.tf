provider "keyfactor" {
  username = "COMMAND\\your_username"
  password = "your_api_password"
  hostname = "mykfinstance.kfdelivery.com"
}

# Look the store up by client_machine and store_path (both are required unless `id` is set)
data "keyfactor_certificate_store" "k8s_cluster_store_lookup" {
  client_machine = "192.168.0.4"
  store_path     = "/home/azureuser/certs"
}

# application_name (or container_name for pre-v25 compatibility) is populated on the result:
# data.keyfactor_certificate_store.k8s_cluster_store_lookup.application_name
