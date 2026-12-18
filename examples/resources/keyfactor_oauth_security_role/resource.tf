data "keyfactor_permission_set" "global_permission_set" {
  name = "Global"
}

resource "keyfactor_oauth_security_role" "full_permissions_example" {
  name              = "Invalid Role Example"
  description       = "NOTE: This will fail with a `400 Redundant permissions detected` error. This example is intended to outline the full set of permissions that can be assigned to a role."
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/",
    "/agents/",
    "/agents/auto_registration/",
    "/agents/auto_registration/modify/",
    "/agents/auto_registration/read/",
    "/agents/management/",
    "/agents/management/mac/",
    "/agents/management/mac/auto-enrollment/",
    "/agents/management/mac/auto-enrollment/management/",
    "/agents/management/mac/auto-enrollment/management/modify/",
    "/agents/management/mac/auto-enrollment/management/read/",
    "/agents/management/modify/",
    "/agents/management/read/",
    "/application_settings/",
    "/application_settings/modify/",
    "/application_settings/read/",
    "/auditing/",
    "/auditing/read/",
    "/certificate_authorities/",
    "/certificate_authorities/modify/",
    "/certificate_authorities/read/",
    "/certificate_stores/",
    "/certificate_stores/modify/",
    "/certificate_stores/read/",
    "/certificate_stores/schedule/",
    "/certificate_templates/",
    "/certificate_templates/modify/",
    "/certificate_templates/read/",
    "/certificates/",
    "/certificates/collections/",
    "/certificates/collections/change_owner/",
    "/certificates/collections/delete/",
    "/certificates/collections/metadata/modify/",
    "/certificates/collections/modify/",
    "/certificates/collections/private_key/import/",
    "/certificates/collections/private_key/read/",
    "/certificates/collections/read/",
    "/certificates/collections/revoke/",
    "/certificates/enrollment/",
    "/certificates/enrollment/csr_generation/",
    "/certificates/enrollment/csr/",
    "/certificates/enrollment/pfx/",
    "/certificates/import/",
    "/certificates/requests/manage/",
    "/dashboard/",
    "/dashboard/read/",
    "/dashboard/risk_header/",
    "/dashboard/risk_header/read/",
    "/identity_providers/",
    "/identity_providers/modify/",
    "/identity_providers/read/",
    "/metadata/",
    "/metadata/types/",
    "/metadata/types/modify/",
    "/metadata/types/read/",
    "/monitoring/",
    "/monitoring/alerts/",
    "/monitoring/alerts/modify/",
    "/monitoring/alerts/read/",
    "/monitoring/alerts/schedule/",
    "/monitoring/alerts/schedule/revocation/",
    "/monitoring/alerts/test/",
    "/monitoring/handlers/",
    "/monitoring/handlers/registration/",
    "/monitoring/handlers/registration/modify/",
    "/monitoring/handlers/registration/read/",
    "/pam/",
    "/pam/modify/",
    "/pam/read/",
    "/portal/",
    "/portal/read/",
    "/reports/",
    "/reports/modify/",
    "/reports/read/",
    "/scripts/",
    "/scripts/modify/",
    "/scripts/read/",
    "/security/",
    "/security/modify/",
    "/security/read/",
    "/ssh/",
    "/ssh/enterprise_admin/",
    "/ssh/server_admin/",
    "/ssh/user/",
    "/ssl/",
    "/ssl/modify/",
    "/ssl/read/",
    "/system_settings/",
    "/system_settings/modify/",
    "/system_settings/read/",
    "/workflows/",
    "/workflows/definitions/",
    "/workflows/definitions/modify/",
    "/workflows/definitions/read/",
    "/workflows/instances/",
    "/workflows/instances/manage/",
    "/workflows/instances/read/",
    "/workflows/instances/read/mine/",
    "/workflows/instances/read/pending/"
  ]
}

resource "keyfactor_oauth_security_role" "certificate_admin_role" {
  name              = "Certificate Admin"
  description       = "A security role created through Terraform"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/certificates/",
    "/metadata/types/read/",
  ]
  # email_address = "foo.bar@example.com"
}

resource "keyfactor_oauth_security_role" "super_admin" {
  name              = "Super Admin"
  description       = "Full access to all of Keyfactor Command"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/"
  ]
}

resource "keyfactor_oauth_security_role" "certificate_admin" {
  name              = "Certificate Full Access"
  description       = "Full access to all of Keyfactor Command certificates"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/certificates/"
  ]
}

resource "keyfactor_oauth_security_role" "collection_admin" {
  name              = "Collection Admin"
  description       = "Full access to all of Keyfactor Command certificate collections"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/certificates/collections/",
  ]
}

resource "keyfactor_oauth_security_role" "collection_five_admin" {
  name              = "Collection 5 Admin"
  description       = "Full access to all of Keyfactor Command certificates in collection 5"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/certificates/collections/read/5/",
    "/certificates/collections/revoke/5/",
    "/certificates/collections/private_key/read/5/",
    "/certificates/collections/change_owner/5/",
    "/certificates/collections/delete/5/",
    "/certificates/collections/metadata/modify/5/",
  ]
}

resource "keyfactor_oauth_security_role" "collection_five_user" {
  name              = "Collection 5 User"
  description       = "Can read/download certificates and private keys in certificate collection 5"
  permission_set_id = data.keyfactor_permission_set.global_permission_set.id
  permissions = [
    "/certificates/collections/read/5/",
    "/certificates/collections/private_key/read/5/",
  ]
}
