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
