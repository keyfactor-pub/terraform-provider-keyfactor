provider "keyfactor" {
  username = "COMMAND\\your_username"
  password = "your_api_password"
  hostname = "mykfinstance.kfdelivery.com"
}

data "keyfactor_oauth_security_role" "existing_oauth_role" {
  name = "InstanceOwner"
}

output "existing_oauth_role" {
  value = {
    id                = data.keyfactor_oauth_security_role.existing_oauth_role.id
    name              = data.keyfactor_oauth_security_role.existing_oauth_role.name
    description       = data.keyfactor_oauth_security_role.existing_oauth_role.description
    permission_set_id = data.keyfactor_oauth_security_role.existing_oauth_role.permission_set_id
    permissions       = data.keyfactor_oauth_security_role.existing_oauth_role.permissions
    email_address     = data.keyfactor_oauth_security_role.existing_oauth_role.email_address
  }
}
