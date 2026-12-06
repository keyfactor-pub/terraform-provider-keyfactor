# Reading a data source makes `terraform plan` configure the provider, which
# authenticates to the identity provider and to Command with the TLS settings
# under test. Nothing is created.
data "keyfactor_oauth_security_role" "probe" {
  name = var.role_name
}

output "probe_role_id" {
  value = data.keyfactor_oauth_security_role.probe.id
}
