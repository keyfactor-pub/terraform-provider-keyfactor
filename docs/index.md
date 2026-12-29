---
page_title: "keyfactor Provider"
description: |-
  Terraform provider for managing Keyfactor Command resources: certificates, certificate stores, templates, security roles and identities, and more.
---

# keyfactor Provider

## Overview

The Terraform provider for Keyfactor Command enables management of Keyfactor Command resources with HashiCorp Terraform.
Below are currently supported resources:

| Command Resource  | Keyfactor Command Doc                                                                                                              | Terraform Resource                                                                                                                               |
|-------------------|------------------------------------------------------------------------------------------------------------------------------------|--------------------------------------------------------------------------------------------------------------------------------------------------|
| Certificate       | [Certificate](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/Certificates.htm)                     | [keyfactor_certificate](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate)                       |
| Certificate Store | [Certificate Store](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/CertificateStores.htm)          | [keyfactor_certificate_store](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate_store)           |
| Orchestration Job | [Certificate Store Certificates Add/Remove](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/CertificateStores.htm) | [keyfactor_certificate_deployment](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate_deployment) |
| OAuth Security Role | [OAuth Security Role](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityRolesandIdentities.htm) | [keyfactor_oauth_security_role](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_role) 	|
| OAuth Security Claim | [OAuth Security Claims](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityClaims.htm) 	 | [keyfactor_oauth_security_claim](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_claim) 			|
| OAuth Security Role Claim Association | [OAuth Security Claim Roles](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityClaimsGETRoles.htm) | [keyfactor_oauth_security_role_claim_association](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_role_claim_association) |
| Certificate Template Role Binding | [Certificate Templates](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/TemplatesPut.htm) | [keyfactor_template_role_binding](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/template_role_binding) |
| Security Identity (deprecated) | [Security Identity](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/Security.htm) 	| [keyfactor_identity](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/identity) 									|
| Security Roles (deprecated) | [Security Roles](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityRolesandIdentities.htm) | [keyfactor_role](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/role) 								|

## Support

In the [Keyfactor Community](https://www.keyfactor.com/community/), we welcome contributions. Keyfactor Community
software is open-source and community-supported, meaning that **no SLA** is applicable. 
This means customers can report Bugs, Feature Requests, 
Documentation amendment or questions as well as requests for customer
information required for setup that needs Keyfactor access to obtain. Such requests do not follow normal SLA commitments
for response or resolution. If you have a support issue, please open a support ticket via the Keyfactor Support Portal
at https://support.keyfactor.com/ and Keyfactor will address issues as resources become available.

## Compatibility

| Keyfactor Command Version | Terraform Provider Version |
|---------------------------|----------------------------|
| 26.x                      | 2.10.x                     |
| 25.x                      | 2.10.x                     |
| 25.x                      | 2.9.x                      |
| 24.x                      | 2.5.x                      |
| 12.x                      | 2.2.x                      |
| 11.x                      | 2.2.x                      |
| 10.x                      | 2.0.x                      |
| 9.x                       | 1.0.x                      |

## Example Usage

```terraform
# Each provider block below is an alternative way to authenticate: use ONE of them.
# A configuration normally has a single, unaliased provider "keyfactor" block. The `alias`
# on every block except the first is there only so this page, which lists every
# authentication method, is itself a valid configuration; you do not need an alias.

# basic auth configuration example
provider "keyfactor" {
  username = "COMMAND\\your_username"
  password = "your_api_password"
  hostname = "mykfinstance.kfdelivery.com"
  domain   = "mydomain.com"
}

# oauth configuration example
provider "keyfactor" {
  client_id     = "my_oauth_client_id"
  client_secret = "my_oauth_client_secret"
  scopes        = "enroll,agents,cert:admin" # These are example, fictitious, scopes and will vary based on identity provider.
  token_url     = "https://mykfinstance.kfdelivery.com:8444/realms/Keyfactor/protocol/openid-connect/token"
  hostname      = "mykfinstance.kfdelivery.com"

  alias = "keyfactor_command_oauth" # Only needed here so the examples on this page validate together
}

# kerberos auth - password-based
provider "keyfactor" {
  hostname          = "mykfinstance.kfdelivery.com"
  kerberos_realm    = "EXAMPLE.COM"
  kerberos_username = "svc_terraform"
  kerberos_password = "your_kerberos_password"
  kerberos_config   = "/etc/krb5.conf" # optional, defaults to /etc/krb5.conf

  # Disable PA-FX-FAST if authenticating against Active Directory
  kerberos_disable_pafxfast = true

  alias = "keyfactor_command_kerberos_password" # Only needed here so the examples on this page validate together
}

# kerberos auth - keytab-based (no password required)
provider "keyfactor" {
  hostname          = "mykfinstance.kfdelivery.com"
  kerberos_realm    = "EXAMPLE.COM"
  kerberos_username = "svc_terraform"
  kerberos_keytab   = "/etc/keyfactor/svc_terraform.keytab"

  alias = "keyfactor_command_kerberos_keytab" # Only needed here so the examples on this page validate together
}

# kerberos auth - credential cache (ccache)
provider "keyfactor" {
  hostname        = "mykfinstance.kfdelivery.com"
  kerberos_ccache = "/tmp/krb5cc_1000" # path to an existing ccache obtained via kinit

  alias = "keyfactor_command_kerberos_ccache" # Only needed here so the examples on this page validate together
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `access_token` (String, Sensitive) Access token for OAuth authentication. This can also be set via the `KEYFACTOR_AUTH_ACCESS_TOKEN` environment variable.
- `api_path` (String) Path to Keyfactor Command API. Default value is `KeyfactorAPI`. This can also be set via the `KEYFACTOR_API_PATH` environment variable.
- `appkey` (String, Sensitive, Deprecated) Deprecated: this attribute has no effect and is not used for authentication. The provider has never implemented API key authentication, and Keyfactor Command does not provide it. The `KEYFACTOR_APPKEY` environment variable is not read either. Authenticate with `username` and `password`, OAuth credentials or Kerberos instead.
- `audience` (String) OAuth audience to request when authenticating. This can also be set via the `KEYFACTOR_AUTH_AUDIENCE` environment variable.
- `auth_ca_certificate` (String) Path to a CA certificate, in PEM format, to trust when connecting to the OAuth identity provider's token endpoint. Only used with OAuth client credentials authentication (it has no effect with `access_token`, basic or Kerberos authentication). The provider uses one trust store for the Keyfactor Command API and the identity provider, so this certificate is trusted for both connections. With `command_ca_certificate` set, the two connections trust only those two certificates. Without `command_ca_certificate`, they trust this certificate and the system root certificates. On Linux and other Unix systems the provider reads those the way Go does: the first system bundle file found (or `SSL_CERT_FILE`) and every certificate file in the system certificate directories (or in the colon-separated `SSL_CERT_DIR`). On macOS and Windows the system trust store cannot be read in full (on macOS it includes certificates added to a keychain), so without `SSL_CERT_FILE` this certificate is not applied, a warning says so, and both connections use the system trust store; with `SSL_CERT_FILE`, the certificates in that file are trusted with it. The same warning is raised if no system root certificate can be read. To apply this certificate in those cases, set `command_ca_certificate`, or set `SSL_CERT_FILE` to a PEM bundle of the root certificates to trust. This can also be set via the `KEYFACTOR_AUTH_CA_CERT` environment variable.
- `client_id` (String) Client ID for OAuth authentication. This can also be set via the `KEYFACTOR_AUTH_CLIENT_ID` environment variable.
- `client_secret` (String, Sensitive) Client secret for OAuth authentication. This can also be set via the `KEYFACTOR_AUTH_CLIENT_SECRET` environment variable.
- `command_ca_certificate` (String) Path to CA certificate to use when connecting to the Keyfactor Command API in PEM format. When it is set, the system CA certificates are not used: the provider trusts only this certificate and, with OAuth client credentials authentication, `auth_ca_certificate`, if set. This can also be set via the `KEYFACTOR_CA_CERT` environment variable.
- `domain` (String) Domain that Keyfactor Command instance is hosted on. This can also be set via the `KEYFACTOR_DOMAIN` environment variable.
- `hostname` (String) Hostname of Keyfactor Command instance. Ex: keyfactor.examplecompany.com. This can also be set via the `KEYFACTOR_HOSTNAME` environment variable.
- `kerberos_ccache` (String) Path to the Kerberos credential cache file for ccache-based authentication. This can also be set via the `KEYFACTOR_AUTH_KRB_CCACHE` environment variable.
- `kerberos_config` (String) Path to the krb5.conf Kerberos configuration file. Defaults to /etc/krb5.conf. This can also be set via the `KEYFACTOR_AUTH_KRB_CONFIG` environment variable.
- `kerberos_disable_pafxfast` (Boolean) Disable PA-FX-FAST for Active Directory Kerberos compatibility. Default value is `false`. This can also be set via the `KEYFACTOR_AUTH_KRB_DISABLE_PAFXFAST` environment variable. PA-FX-FAST is disabled when this attribute is `true` or when `KEYFACTOR_AUTH_KRB_DISABLE_PAFXFAST` is set to `true` or `1`, so setting this attribute to `false` does not override the environment variable.
- `kerberos_keytab` (String) Path to the Kerberos keytab file for keytab-based authentication. This can also be set via the `KEYFACTOR_AUTH_KRB_KEYTAB` environment variable.
- `kerberos_password` (String, Sensitive) Password for password-based Kerberos authentication. Like `kerberos_username`, setting it selects Kerberos authentication when no complete basic or OAuth credentials are configured. This can also be set via the `KEYFACTOR_AUTH_KRB_PASSWORD` environment variable.
- `kerberos_realm` (String) Kerberos realm for Kerberos/SPNEGO authentication (e.g. EXAMPLE.COM). This can also be set via the `KEYFACTOR_AUTH_KRB_REALM` environment variable.
- `kerberos_spn` (String) Service Principal Name for Kerberos authentication. Auto-generated from hostname if omitted. This can also be set via the `KEYFACTOR_AUTH_KRB_SPN` environment variable.
- `kerberos_username` (String) Kerberos principal username for password or keytab-based authentication. Accepts user@REALM format, which sets the realm when `kerberos_realm` is not set. Unless `kerberos_realm` or `kerberos_ccache` is set, the username must be in user@REALM format. Setting this attribute or `kerberos_password` selects Kerberos authentication when no complete basic (`username` and `password`) or OAuth credentials are configured. When they are, they are used instead and a warning says that the Kerberos settings are ignored; `kerberos_realm`, `kerberos_keytab` and `kerberos_ccache` select Kerberos ahead of them. This can also be set via the `KEYFACTOR_AUTH_KRB_USERNAME` environment variable.
- `password` (String, Sensitive) Password of Keyfactor Command service account. This can also be set via the `KEYFACTOR_PASSWORD` environment variable.
- `pfx_password_length` (Number) The length of password to use when generating a PFX. Default value is `12`.
- `pfx_password_max_special_chars` (Number) The maximum number of special characters to use when generating a PFX password. Default value is `0`.
- `pfx_password_min_digits` (Number) The minimum number of digits to use when generating a PFX password. Default value is `4`.
- `pfx_password_min_uppercases` (Number) The minimum number of uppercase letters to use when generating a PFX password. Default value is `4`.
- `request_timeout` (Number) Global timeout, in seconds, for HTTP requests to Keyfactor Command instance. This value is enforced as the HTTP client timeout on every API request the provider makes, not just a subset. A value that is too small can cause otherwise-valid, long-running operations (e.g. PFX enrollment) to fail with a timeout error. Values above 3600 are clamped to 3600. This can also be set via the `KEYFACTOR_CLIENT_TIMEOUT` environment variable. Default value is `60`.
- `scopes` (String) A list of comma separated OAuth scopes to request when authenticating. This can also be set via the `KEYFACTOR_AUTH_SCOPES` environment variable.
- `skip_tls_verify` (Boolean) Skip TLS verification when connecting to Keyfactor Command API and identity provider. A value set here, `true` or `false`, always takes precedence over the environment variable. Default value is `false`. This can also be set via the `KEYFACTOR_SKIP_VERIFY` environment variable.
- `token_url` (String) OAuth token URL for Keyfactor Command instance. This can also be set via the `KEYFACTOR_AUTH_TOKEN_URL` environment variable.
- `username` (String) Username of Keyfactor Command service account. This can also be set via the `KEYFACTOR_USERNAME` environment variable.
