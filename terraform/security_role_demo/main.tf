terraform {
  required_providers {
    keyfactor = {
      source  = "keyfactor-pub/keyfactor"
      version = "~> 2.9"
    }
  }
}

provider "keyfactor" {}

# ---------------------------------------------------------------------------
# Legacy (Active Directory / Version 1 permission model) security role.
#
# resourceSecurityRole.Read calls GetSecurityRole and rebuilds state from the
# live Command response, so changes made directly in Command (not through
# Terraform) show up in `terraform plan`.
#
# `make lab-oob-drift` (see GNUmakefile) applies this resource, then mutates
# its permissions directly via a raw Command REST API call (bypassing
# Terraform entirely), then asserts `terraform plan` reports drift instead
# of "No changes".
# ---------------------------------------------------------------------------
resource "keyfactor_role" "demo" {
  name        = "SecurityRoleDemo${var.suffix}"
  description = var.role_description
  permissions = [
    "Certificates:Read",
  ]
}

# ---------------------------------------------------------------------------
# Data source gap fill: read the role back and assert it agrees with the
# resource's own state.
# ---------------------------------------------------------------------------
data "keyfactor_role" "demo" {
  name = keyfactor_role.demo.name

  depends_on = [keyfactor_role.demo]
}

output "role_id" {
  description = "ID of the created security role."
  value       = keyfactor_role.demo.id
}

output "role_name" {
  description = "Name of the created security role."
  value       = keyfactor_role.demo.name
}

output "role_permissions_readback_matches" {
  description = "True if data.keyfactor_role's view of permissions agrees with the resource's own state."
  value       = data.keyfactor_role.demo.permissions == keyfactor_role.demo.permissions
}
