---
page_title: "Resource keyfactor_certificate - terraform-provider-keyfactor"
subcategory: ""
description: |-
  Manages a certificate in Keyfactor Command using the /Enrollment and /Certificates APIs
---

# Resource keyfactor_certificate

Manages a certificate in Keyfactor Command using the `/Enrollment` and `/Certificates` APIs

## Example Usage

### Minimal PFX enrollment (certificate_template — pre-v25)

```terraform
# Minimal PFX enrollment — server generates the private key.
# For Command v25+, replace certificate_template with certificate_enrollment_pattern.
resource "keyfactor_certificate" "pfx" {
  common_name           = "my.example.com"
  certificate_authority = "MYCA\\My Issuing CA"
  certificate_template  = "2yrWebServer"
  key_password          = "MyStr0ngPassw0rd!"
}
```

### Minimal PFX enrollment (certificate_enrollment_pattern — v25+)

```terraform
# Minimal PFX enrollment using an enrollment pattern (Command v25+).
# certificate_authority is optional — Command automatically selects a CA
# associated with the pattern. Specify it only to pin to a particular CA.
resource "keyfactor_certificate" "pfx_pattern" {
  common_name                    = "my.example.com"
  certificate_enrollment_pattern = "2yrWebServer"
  key_password                   = "MyStr0ngPassw0rd!"
}
```

### Minimal CSR enrollment (certificate_template — pre-v25)

```terraform
# Minimal CSR enrollment — the private key never leaves the client.
resource "tls_private_key" "example" {
  algorithm = "RSA"
  rsa_bits  = 4096
}

resource "tls_cert_request" "example" {
  private_key_pem = tls_private_key.example.private_key_pem
  subject {
    common_name = "my.example.com"
  }
}

resource "keyfactor_certificate" "csr" {
  csr                   = tls_cert_request.example.cert_request_pem
  certificate_authority = "MYCA\\My Issuing CA"
  certificate_template  = "2yrWebServer"
}
```

### Minimal CSR enrollment (certificate_enrollment_pattern — v25+)

```terraform
# Minimal CSR enrollment using an enrollment pattern (Command v25+).
# certificate_authority is optional — Command automatically selects a CA
# associated with the pattern. Specify it only to pin to a particular CA.
resource "tls_private_key" "example_pattern" {
  algorithm = "RSA"
  rsa_bits  = 4096
}

resource "tls_cert_request" "example_pattern" {
  private_key_pem = tls_private_key.example_pattern.private_key_pem
  subject {
    common_name = "my.example.com"
  }
}

resource "keyfactor_certificate" "csr_pattern" {
  csr                            = tls_cert_request.example_pattern.cert_request_pem
  certificate_enrollment_pattern = "2yrWebServer"
}
```

### Full PFX enrollment (certificate_template — pre-v25)

```terraform
# PFX enrollment with the commonly used optional fields — Command pre-v25 style.
resource "keyfactor_certificate" "pfx_full" {
  # Subject fields
  common_name         = "my.example.com"
  country             = "US"
  state               = "Ohio"
  locality            = "Cleveland"
  organization        = "Acme Corp"
  organizational_unit = "Engineering"

  # SANs
  dns_sans = ["my.example.com", "alt.example.com"]
  ip_sans  = ["192.168.1.10"]
  uri_sans = ["spiffe://cluster.local/ns/default/sa/my-service"]

  # Enrollment method
  certificate_authority = "MYCA\\My Issuing CA"
  certificate_template  = "2yrWebServer"

  # Key options (omit to accept CA defaults)
  key_type     = "RSA"
  key_size     = 4096
  key_password = "MyStr0ngPassw0rd!"

  # Display / organization
  friendly_name   = "my-cert"
  owner_role_name = "my-role"
  collection_id   = 6

  # Lifecycle
  expiry_warn_days = 90

  renewal_config = {
    renew_days      = 30
    revoke_on_renew = true
    force_renewal   = false
  }

  # Metadata keys must already exist in Keyfactor Command
  metadata = {
    "Email-Contact" = "admin@example.com"
    "Owner"         = "platform-team@example.com"
  }
}
```

### Full PFX enrollment (certificate_enrollment_pattern — v25+)

```terraform
# Command v25+ style — use certificate_enrollment_pattern instead of certificate_template.
resource "keyfactor_certificate" "pfx_full" {
  # Subject fields
  common_name         = "my.example.com"
  country             = "US"
  state               = "Ohio"
  locality            = "Cleveland"
  organization        = "Acme Corp"
  organizational_unit = "Engineering"

  # SANs
  dns_sans = ["my.example.com", "alt.example.com"]
  ip_sans  = ["192.168.1.10"]
  uri_sans = ["spiffe://cluster.local/ns/default/sa/my-service"]

  # Enrollment method
  # certificate_authority is optional when using an enrollment pattern —
  # Command automatically selects a CA associated with the pattern.
  # Specify it only if you need to pin to a particular CA.
  # certificate_authority          = "MYCA\\My Issuing CA"
  certificate_enrollment_pattern = "2yrWebServer"

  # Key options (omit to accept CA defaults)
  key_type     = "RSA"
  key_size     = 4096
  key_password = "MyStr0ngPassw0rd!"

  # Display / organization
  friendly_name   = "my-cert"
  owner_role_name = "my-role"
  collection_id   = 6

  # Lifecycle
  expiry_warn_days = 90

  renewal_config = {
    renew_days      = 30
    revoke_on_renew = true
    force_renewal   = false
  }

  # Metadata keys must already exist in Keyfactor Command
  metadata = {
    "Email-Contact" = "admin@example.com"
    "Owner"         = "platform-team@example.com"
  }
}
```

### Full CSR enrollment (certificate_template — pre-v25)

```terraform
# Full CSR enrollment with all subject fields and optional settings — Command pre-v25 style.
resource "tls_private_key" "csr_full" {
  algorithm = "RSA"
  rsa_bits  = 4096
}

resource "tls_cert_request" "csr_full" {
  private_key_pem = tls_private_key.csr_full.private_key_pem

  subject {
    common_name         = "my.example.com"
    organization        = "Acme Corp"
    country             = "US"
    locality            = "Cleveland"
    organizational_unit = "Engineering"
    province            = "Ohio"
    street_address      = "123 Main St"
  }
}

resource "keyfactor_certificate" "csr_full" {
  csr = tls_cert_request.csr_full.cert_request_pem

  # Enrollment method
  certificate_authority = "MYCA\\My Issuing CA"
  certificate_template  = "2yrWebServer"

  # Display / organization
  owner_role_name = "my-role"
  collection_id   = 6

  # Lifecycle
  expiry_warn_days = 90

  renewal_config = {
    renew_days      = 30
    revoke_on_renew = true
    force_renewal   = false
  }

  # Metadata keys must already exist in Keyfactor Command
  metadata = {
    "Email-Contact" = "admin@example.com"
    "Owner"         = "platform-team@example.com"
  }
}
```

### Full CSR enrollment (certificate_enrollment_pattern — v25+)

```terraform
# Command v25+ style — use certificate_enrollment_pattern instead of certificate_template.
resource "tls_private_key" "csr_full" {
  algorithm = "RSA"
  rsa_bits  = 4096
}

resource "tls_cert_request" "csr_full" {
  private_key_pem = tls_private_key.csr_full.private_key_pem

  subject {
    common_name         = "my.example.com"
    organization        = "Acme Corp"
    country             = "US"
    locality            = "Cleveland"
    organizational_unit = "Engineering"
    province            = "Ohio"
    street_address      = "123 Main St"
  }
}

resource "keyfactor_certificate" "csr_full" {
  csr = tls_cert_request.csr_full.cert_request_pem

  # Enrollment method
  # certificate_authority is optional when using an enrollment pattern —
  # Command automatically selects a CA associated with the pattern.
  # Specify it only if you need to pin to a particular CA.
  # certificate_authority          = "MYCA\\My Issuing CA"
  certificate_enrollment_pattern = "2yrWebServer"

  # Display / organization
  owner_role_name = "my-role"
  collection_id   = 6

  # Lifecycle
  expiry_warn_days = 90

  renewal_config = {
    renew_days      = 30
    revoke_on_renew = true
    force_renewal   = false
  }

  # Metadata keys must already exist in Keyfactor Command
  metadata = {
    "Email-Contact" = "admin@example.com"
    "Owner"         = "platform-team@example.com"
  }
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `certificate_authority` (String) Name of the certificate authority to use for enrollment. Optional when using a certificate template or enrollment pattern: Command will automatically select a CA associated with the template or pattern. Required when enrolling against a standalone CA. Changing this forces the certificate to be replaced. Example: "MYCA\\My Issuing CA"
- `certificate_enrollment_pattern` (String) Either the `name` or internal `ID` (integer) indicating the enrollment pattern to use when requesting the certificate. If this value is not provided, the default enrollment pattern defined for the template provided in the request (see `certificate_template`) will be used.

At least one of `certificate_template` or `certificate_enrollment_pattern` must be set: the provider rejects a configuration that sets neither at plan time. If both are provided, the settings from the enrollment pattern take precedence, and the enrollment will fail if the template does not match the one defined by the specified enrollment pattern. IMPORTANT: Requires Keyfactor Command v25.1.0+
- `certificate_format` (String) Optional: The output format to return the enrolled certificate in. Valid PFX enrollment options are: `PEM`, `PFX`, `JKS` and `ZIP` (case-insensitive). `STORE` is also accepted for PFX enrollment, but it is an internal value that behaves the same as `PEM` (it is what an unset value resolves to) and should not be set. CSR enrollment accepts `PEM` and `DER`, but the certificate is returned in PEM either way: `DER` is not implemented, and the certificate attributes (`certificate_pem`, `certificate_chain` and `ca_certificate`) are always PEM. Defaults to: `PEM`
- `certificate_template` (String) A string that sets the name of the certificate template that should be used to issue the certificate. The template short name should be used. See also `certificate_enrollment_pattern`.

At least one of `certificate_template` or `certificate_enrollment_pattern` must be set: the provider rejects a configuration that sets neither at plan time. If both are provided, the settings from the enrollment pattern take precedence, and the enrollment will fail if the template does not match the one defined by the specified enrollment pattern.

Important:  The template must be configured with at least one enrollment pattern in order to be used for enrollment (see POST Enrollment Patterns in the Command API).
Note:  Command deprecates this parameter as of Keyfactor Command v25.1.0 and it may be removed in a future release. The provider itself does not mark the attribute deprecated.
- `collection_id` (Number) Optional certificate collection ID. This is required if enrollment permissions have been granted at the collection level. NOTE: This will *not* assign the cert to the specified collection ID; assignment is based the collection's associated query. For more information on collection permissions see the Keyfactor Command docs: https://software.keyfactor.com/Core-OnPrem/Current/Content/ReferenceGuide/CertificatePermissions.htm?Highlight=collection%20permissions
- `common_name` (String) Subject common name (CN) of the certificate. Changing this forces the certificate to be replaced.
- `country` (String) Subject country of the certificate
- `csr` (String) Base-64 encoded certificate signing request (CSR)
- `curve` (String) ECC curve name for PFX enrollment (e.g. P-256, P-384, P-521). Only relevant when key_type=ECC. Populated from the issued certificate on read. Cannot be set when `csr` is also set.
- `dns_sans` (List of String) List of DNS names to use as subjects of the certificate. NOTE: This field **does not work with CSR enrollments**, all SANs should be included in the CSR. Additional SANs added by the CA during enrollment **will not** be reflected in this field. Computed: on `terraform import`, this is populated from the actual certificate's SANs so that a subsequent plan matching the imported certificate's real SAN list shows no drift; declaring a different list still forces replacement. Removing this attribute from config (as opposed to changing its values) leaves it unmanaged and is a no-op; it does not force replacement.
- `expiry_warn_days` (Number) Number of days before expiry to warn about the certificate. Defaults to 30 days.
- `friendly_name` (String) Only applicable for PFX enrollments. A friendly name for the certificate. If not provided, the common name will be used unless `use_cn_as_friendly_name` is set to `false`.
- `ip_sans` (List of String) List of IP addresses to use as subject alternative names of the certificate. NOTE: This field **does not work with CSR enrollments**, all SANs should be included in the CSR. Additional SANs added by the CA during enrollment **will not** be reflected in this field. Computed: on `terraform import`, this is populated from the actual certificate's SANs so that a subsequent plan matching the imported certificate's real SAN list shows no drift; declaring a different list still forces replacement. Removing this attribute from config (as opposed to changing its values) leaves it unmanaged and is a no-op; it does not force replacement.
- `key_password` (String, Sensitive) Password used to recover the private key from Keyfactor Command. NOTE: If no value is provided a random password will be generated for key recovery. A configured value is kept (as a sensitive value) in the Terraform state; it does not encrypt the private key stored in state. Changing it updates the certificate in place. When `certificate_format` is `PFX`, `JKS` or `ZIP`, the `pfx`, `jks` or `zip` keystore is recovered again with the new password, which `enrollment_password` then reports; if Command cannot return the keystore, the stored keystore and `enrollment_password` are kept and the apply warns. When `certificate_format` is `PEM` (the default), no keystore is stored, so changing it recovers nothing and `enrollment_password` keeps the value it had at enrollment. Also note that if a password is provided it must meet any password complexity requirements enforced by the CA template or creation will fail. Auto-generated passwords follow the provider's `pfx_password_length`, `pfx_password_min_uppercases`, `pfx_password_min_digits` and `pfx_password_max_special_chars` settings (see the provider schema for the defaults).
- `key_size` (Number) Key size in bits for PFX enrollment (e.g. 2048, 4096 for RSA; 256, 384, 521 for ECC). If omitted, the CA/template default is used. Populated from the issued certificate on read. Cannot be set when `csr` is also set.
- `key_type` (String) Key algorithm for PFX enrollment: RSA, ECC, Ed25519, Ed448. If omitted, the CA/template default is used. Populated from the issued certificate on read. Cannot be set when `csr` is also set.
- `locality` (String) Subject locality (L) of the certificate
- `metadata` (Map of String) Metadata key-value pairs to be attached to certificate. Omitting this attribute (null) leaves the metadata currently on the server unmanaged: it is not cleared. Changes to the declared map are applied in-place (no certificate replacement).
- `organization` (String) Subject organization (O) of the certificate
- `organizational_unit` (String) Subject organizational unit (OU) of the certificate
- `owner_role_name` (String) A string containing the name of the security role assigned as the certificate owner. This name must match the existing name of the security role.

**Note:** Omitting `owner_role_name` from config leaves ownership unmanaged; Terraform never sends a clearing value, though drift from an out-of-band owner change is still surfaced on plan/refresh. Setting it to an explicit empty string (`owner_role_name = ""`) clears the certificate's owner.

Expanded Change Owner Permission: A user who holds the Certificates > Expanded Change Owner permission can set the certificate owner to any role within the permission sets they are a member of. This permission setting overrides the Certificates > Collections > Change Owner permission (both Global and Collection-level) if both are set.

Collections > Change Owner Permission:

Global or Collection Level:No Default Value: A user who holds only the Certificates > Collections > Change Owner permission at either the Global or Collection level can set the certificate owner to any role they belong to if there is not a default value populated from the enrollment pattern or existing certificate on a renewal.
Global or Collection Level:Default Value: A user who holds only the Certificates > Collections > Change Owner permission at either the Global or Collection level can change the default certificate owner to any role they belong to. If the default value populated from the enrollment pattern or existing certificate on a renewal is not a role held by the acting user, the this value will not be populated in the Certificate Owner Role field. The user will still be allowed to add a new owner value.
Note:  To assign a certificate owner, one of OwnerRoleId or OwnerRoleName is required, not both. A certificate owner is required if the enrollment pattern or system-wide settings Certificate Owner Role policy has been configured as Required.

**Important:** Only compatible with Keyfactor Command versions v12.3.0 and later.
- `renewal_config` (Attributes) Configuration for certificate renewal.

This block is what makes Terraform replace (re-enroll) a certificate that is about to expire or has expired. With a
`renew_days` of at least `1`, the next plan replaces the certificate when the time left until `not_after` is no more than
`renew_days` days, or when it has already expired; a `renew_days` of `0` or a negative value disables renewal. Without
this block nothing replaces a certificate for being expiring, expired or revoked;
`is_expired`, `is_revoked` and `expiry_warn_days` only report or warn. The block does not look at revocation: a revoked
certificate is replaced only when it is also inside the renewal window.

**Important:** This does not deploy the updated certificate to associated certificate store locations. To deploy the updated
certificate you must define a "keyfactor_certificate_deployment" Terraform resource that references this
certificate or deploy via the Command UI. (see [below for nested schema](#nestedatt--renewal_config))
- `revoke_on_destroy` (Boolean) Whether to revoke the certificate on resource `destroy`. IMPORTANT: If set to `false` the certificate will not be revoked on `destroy`ing operations. This means the certificate will need to be revoked outside of Terraform. Revocation on destroy is also skipped when `renewal_config.revoke_on_renew` is `false`. Defaults to `true`.
- `state` (String) Subject state (ST) of the certificate
- `uri_sans` (List of String) List of URIs to use as subjects of the certificate. NOTE: This field **does not work with CSR enrollments**, all SANs should be included in the CSR. Additional SANs added by the CA during enrollment **will not** be reflected in this field. Computed: on `terraform import`, this is populated from the actual certificate's SANs so that a subsequent plan matching the imported certificate's real SAN list shows no drift; declaring a different list still forces replacement. Removing this attribute from config (as opposed to changing its values) leaves it unmanaged and is a no-op; it does not force replacement.
- `use_cn_as_friendly_name` (Boolean) Only applicable for PFX enrollments. Use the common name as the friendly name for the certificate. Defaults to `true`. NOTE: Keyfactor Command must be configured to `allow custom friendly name` for this to work under `Application Settings > Enrollment > PFX`.

### Read-Only

- `ca_certificate` (String) PEM formatted CA certificate
- `certificate_chain` (String) PEM formatted full certificate chain
- `certificate_id` (Number) Keyfactor Command certificate ID.
- `certificate_pem` (String) PEM formatted certificate
- `command_request_id` (Number) Keyfactor request ID.
- `enrollment_password` (String, Sensitive) The password that protects the PKCS#12 (PFX) returned by Command when the certificate is enrolled, and that unlocks the `pfx`, `jks` and `zip` keystores. For PFX enrollment it is the `key_password` value if specified, otherwise a random password generated by the provider, and it is always stored in state, whatever the template's KeyRetention setting. When `certificate_format` is `PFX`, `JKS` or `ZIP` it always matches the keystores in state: when `key_password` is set or changed later, the keystores are recovered again with it and `enrollment_password` becomes that value (if Command cannot return the keystore, the stored keystore and `enrollment_password` are kept and the apply warns). When `certificate_format` is `PEM` (the default), no keystore is stored and `enrollment_password` keeps the value it had at enrollment; it can change only when `certificate_format` changes to `PFX`, `JKS` or `ZIP`. It is null for CSR enrollment. After `terraform import` it is a one-time password the provider generated to recover the private key, and is set only if the private key could be recovered. Generated passwords follow the provider's `pfx_password_length`, `pfx_password_min_uppercases`, `pfx_password_min_digits` and `pfx_password_max_special_chars` settings, which default to a length of 12 with a minimum of 4 uppercase, 4 numeric, and 0 special characters.
- `id` (String) Read-only alias of `identifier` for Terraform framework compatibility.
- `identifier` (String) Read-only. Keyfactor Command identifier of the certificate managed by this resource: the Keyfactor Command certificate ID, as a string.
- `is_expired` (Boolean) Whether the certificate is expired, as of the last refresh. Informational only: this attribute does not make Terraform replace the certificate. An expired certificate is replaced on the next apply only when `renewal_config` is set with a `renew_days` of at least `1`, because an expired certificate is then always inside the renewal window (see `renewal_config.renew_days`). Without `renewal_config`, nothing replaces an expired certificate, and `terraform plan` shows no changes for it. A `renew_days` of `0` or a negative value disables renewal, so nothing replaces it either. To re-enroll it, replace it explicitly, for example with `terraform apply -replace=<resource address>`.
- `is_pending_revocation` (Boolean) Whether the certificate is pending revocation
- `is_revoked` (Boolean) Whether the certificate is revoked, as of the last refresh. Informational only: this attribute does not make Terraform replace the certificate, and `renewal_config` does not look at revocation either. A revoked certificate is replaced on the next apply only when `renewal_config` is set with a `renew_days` of at least `1` and the certificate is also inside the renewal window (see `renewal_config.renew_days`). Otherwise `terraform plan` shows no changes for it and refresh only reports a "Certificate Revoked" warning. To re-enroll a revoked certificate that is not inside the renewal window, replace it explicitly, for example with `terraform apply -replace=<resource address>`.
- `issuer_dn` (String) Issuer distinguished name that signed the certificate
- `jks` (String, Sensitive) Base64 encoded JKS keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None, and the certificate was not enrolled using a CSR.
- `not_after` (String) Not After date of enrolled certificate
- `not_before` (String) Not Before date of enrolled certificate
- `pfx` (String, Sensitive) Base64 encoded PFX keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None.
- `private_key` (String, Sensitive) PEM formatted private key, returned if the certificate template has KeyRetention set to a value other than None and the certificate was not enrolled using a CSR. The PEM type depends on the key algorithm: `RSA PRIVATE KEY` (PKCS#1) for RSA keys, `EC PRIVATE KEY` (SEC1) for ECC keys, and `PRIVATE KEY` (PKCS#8) for Ed25519 keys.
- `revocation_effective_date` (String) The effective date of the certificate revocation
- `serial_number` (String) Serial number of newly enrolled certificate
- `thumbprint` (String) Thumbprint of newly enrolled certificate
- `zip` (String, Sensitive) Base64 encoded ZIP archive containing the certificate, private key (if available), and certificate chain in PEM and DER formats. Only returned if the certificate template has KeyRetention set to a value other than None.

<a id="nestedatt--renewal_config"></a>
### Nested Schema for `renewal_config`

Required:

- `renew_days` (Number) The renewal window, in days. It must be at least `1` to enable renewal: `0` or a negative value disables it, and nothing is replaced for expiry. When the time left until the certificate's `not_after` is no more than this many days, or the certificate has already expired, the next plan replaces (re-enrolls) the certificate; the plan marks `renew_eligible` as forcing the replacement. The window is evaluated against the value in your configuration, so raising `renew_days` past the time the certificate has left replaces it in the same plan. Revocation is not considered: a revoked certificate is replaced only when it is also inside this window.

Optional:

- `force_renewal` (Boolean) Will force certificate to be renewed
- `revoke_on_renew` (Boolean) Whether the existing certificate should be revoked on renewal. When `false`, the certificate is also not revoked when the resource is destroyed, regardless of `revoke_on_destroy`.

Read-Only:

- `renew_eligible` (Boolean) Calculated value indicating whether the certificate is inside the renewal window (the time left until `not_after` is no more than `renew_days` days, or the certificate has already expired), as of the last refresh. This is the attribute that forces a replacement: when the plan finds the certificate inside the window, it reports `renew_eligible` as `# forces replacement`. That needs a `renew_days` of at least `1`: with `0` or a negative value there is no renewal window and nothing is replaced for expiry. Revocation does not change it.

## Import

Import is supported using the following syntax:

```shell
terraform import keyfactor_certificate.mycert 65 # Where this is the ID of the certificate on Keyfactor
```
