# v2.10.0

## Upgrade notes

- **An explicit `skip_tls_verify` now always beats `KEYFACTOR_SKIP_VERIFY`.** Only `skip_tls_verify = true` used to be honoured, so `skip_tls_verify = false` could not override `KEYFACTOR_SKIP_VERIFY=true`: the environment variable silently turned TLS verification off. If a provider block sets `skip_tls_verify = false` and you rely on that environment variable to reach a server with an untrusted certificate, TLS verification is now enforced and the connection fails; remove the attribute or set it to `true`.
- **`auth_ca_certificate` is now applied.** It was accepted but never used. When it (or `KEYFACTOR_AUTH_CA_CERT`) is set, the CA is trusted when the provider connects to the OAuth identity provider's token endpoint. The provider has one trust store for the Command API and the identity provider, so the CA is trusted for both. With `command_ca_certificate` set, the two connections trust only those two CAs. Without it, they trust the auth CA and the system root certificates: on Linux and other Unix systems the complete system trust, read the way Go reads it (the system bundle file and certificate directories, or `SSL_CERT_FILE` and `SSL_CERT_DIR`); on macOS and Windows without `SSL_CERT_FILE` the auth CA is not applied and a warning says how to apply it (set `command_ca_certificate`, or `SSL_CERT_FILE` to a PEM bundle of the roots to trust). The schema used to name `KEYFACTOR_CA_CERT` as its environment variable; that variable still sets `command_ca_certificate` only. An unreadable or invalid value is an error. It has no effect with an access token, basic or Kerberos authentication.
- **A `keyfactor_certificate_deployment` is now updated in place when `certificate_id` changes and `overwrite = true`,** instead of being destroyed and re-created. This applies only when `certificate_alias` is set and `include_private_key` is not `false`; every other `certificate_id` change still replaces the deployment. In place, the new certificate is deployed to the same alias with overwrite, replacing the existing entry, and nothing is removed first. Plans that used to show a replacement for such a change now show an update.
- **An Ed25519 `private_key` is now a valid PKCS#8 `PRIVATE KEY` PEM block** (`keyfactor_certificate` resource and data source), no longer a block labelled `OPENSSH PRIVATE KEY` holding only the raw seed or a `PRIVATE KEY` block holding raw bytes, neither of which any tool could parse. The stored value changes on the first refresh after upgrading, and anything that consumed the old block must be updated. RSA (`RSA PRIVATE KEY`) and EC (`EC PRIVATE KEY`) keys are unchanged.
- **`keyfactor_certificate_deployment` waits are now bounded (default 60m).** Create, Update and Delete no longer wait indefinitely for the store inventory; set `deployment_timeout` (for example `"2h"`) if your orchestrators need longer. `max_inventory_wait`, when set, still takes the place of `deployment_timeout` as the bound (`0` skips the wait). See "Certificate Deployments" below.
- **`keyfactor_certificate_deployment` now follows the Command job, and changes how a removal is detected.** It records the deployment job (`last_job_id`, `last_job_history_id`) and a `deployment_status` of `confirmed`, `pending` or `failed`. A refresh removes a deployment from state (so the next apply redeploys it) only on evidence: a successful inventory job of the store that is newer than the deployment job and does not list the certificate. Until then it keeps the deployment and warns, instead of reporting it removed. It is also only reported for a deployment that inventory has confirmed (the new computed `inventory_confirmed`: the certificate was listed for the store at least once for this deployment); one that was never confirmed (for example created with `max_inventory_wait = 0`, a wait that timed out, or a job that failed or reported success without the entry appearing) is kept with a warning and not redeployed, so a deployment that never reached its store is not submitted again on every apply. Stores without an inventory schedule are no longer special-cased: Command assigns a daily inventory schedule when a certificate is first added to a store that has none. **Upgrading:** a deployment created by an earlier version records no job, so the first refresh after the upgrade uses the store's newest successful inventory job as the baseline: a certificate that is not listed for its store is kept with a warning until the first refresh that finds it listed, which confirms the deployment and, when it can, records the baseline (a state written by a build that had `inventory_confirmed` but no job tracking is reported as removed only if the store has a successful inventory job on record and its inventory lacks the certificate). From then on a removal needs a newer successful inventory job. The new attributes are computed, so no plan change is shown for existing deployments: the first refresh that finds the certificate listed sets `deployment_status` (`confirmed`), `inventory_confirmed` and `last_job_history_id` (the baseline; it stays unset if the store has no successful inventory job or its job history cannot be read, and the next refresh that finds the certificate tries again), and `last_job_id` stays unset until the next create or update submits a deployment job.

## Known limitations

- **A `keyfactor_template_role_binding` apply omits template settings the provider cannot carry, and Command may clear them.** Every `Create`, `Update` and `Delete` sends a full `PUT /Templates`. The legacy template model this resource uses has no `CertificateCleanupEnabled`, `TimeAfterExpiration`, `TimeAfterExpirationUnits`, `DeleteWithArchivedKey`, `AllowOneClickRenewals` or `TemplateDefaults` field, so they are omitted from that PUT, and Command's PUT Templates documentation says omitted fields are cleared. On Command 25.5.1 this was observed for `AllowOneClickRenewals` (`true` to `false`). If a template needs those settings, re-apply them after a binding change. The resource description and its deprecation warning now say this. Moving the resource to the newer SDK template model, which has those fields, would fix it.
- **`keyfactor_enrollment_pattern_role_binding` has a lost-update window on role removal.** A concurrent writer's stale PUT can restore a removed role after Terraform reports success. Don't manage a pattern's roles from both `keyfactor_enrollment_pattern.associated_role_names` and binding resources, or from concurrent applies. After removing access, re-run plan/apply or check the pattern in Command.
- **`keyfactor_identity` (resource and data source, deprecated) may miss identities past the first page.** Identities are looked up with a single unpaged `GET /Security/Identities` request. If Command pages that response, identities past the first page could be reported as missing, and the resource could be removed from state. This is a possible limitation and is unverified; no lab has AD identities.

## Known limitations (Command 26)

- **A role that must own certificates needs "Enable Certificate Ownership" turned on, and the provider cannot do that yet.** Command 26 has a per-role Enable Certificate Ownership setting (the `EnableCertOwnership` field of the `Security/Roles` API v2; API v1 does not return it, and Command 25 does not have it). A role with the setting off cannot be a certificate owner: for example, setting it as an enrollment pattern's default certificate owner (`policies.default_certificate_owner_role_id`) fails with `0xA011000F "Role has Certificate Ownership disabled"`. `keyfactor_role` has no attribute for this setting, so the provider neither reads nor sets it. Turn it on in the Command portal (System Settings > Security Roles and Claims > the role > Details) for each role that must own certificates. Full Command 26 support is planned for a future release.

## Enrollment Patterns

### Features

- feat: Add `keyfactor_enrollment_pattern` resource for full lifecycle management (create, read, update, delete, import) of Command enrollment patterns, including policies, default subject values, regexes, enrollment/metadata fields, and CA/role restrictions. Requires Keyfactor Command v25.0+.
- feat: Add the `keyfactor_enrollment_pattern_role_binding` resource: one role bound to one enrollment pattern per resource (`enrollment_pattern_name`, `role_name`), so several configurations can each manage their own roles on a shared pattern without declaring `associated_role_names` for it. Because Command replaces a pattern's whole role list in one call and has no concurrency check, `Create` and `Delete` re-read the pattern, change only their own role and verify the result, retrying with backoff (up to 8 attempts); that narrows, but does not eliminate, the lost-update window, so avoid running more than one `terraform apply` at the same time against the same pattern. Import with `<enrollment_pattern_name>//<role_name>`. Requires Command v25.0+.
- feat: `keyfactor_enrollment_pattern` can be imported by name as well as by numeric ID: an `import` ID that is not a number is looked up as the pattern name.
- feat: HTTP 429 (Too Many Requests) responses are retried by `keyfactor_enrollment_pattern_role_binding` and `keyfactor_oauth_security_role_claim_association`, waiting the `Retry-After` time the server asks for (capped at 60 seconds per wait, and within the provider's maximum client timeout overall) instead of failing; other retries use a jittered exponential backoff.
- feat: The `keyfactor_enrollment_pattern` data source gains the `template_short_name` lookup (with the optional `template_default` filter, to select the default or a non-default pattern for a template); `identifier` is now optional, and exactly one of `identifier` and `template_short_name` must be set. An `identifier` lookup lists up to 10000 patterns in one request, so a pattern beyond the API's default first page is found (with a warning if the list may be truncated), matches an exact name first and then the numeric ID, and fails if the value matches two different patterns. The pattern's `enrollment_fields` are read with one extra GET by ID (only for a pattern that has enrollment fields), because the listing carries only each field's name, data type and options.

### Fixes

- fix: `keyfactor_enrollment_pattern_role_binding` `Create` and `Delete` now retry when Command 26 answers HTTP 409 Conflict (error `0xA0060000`, "The lock could not be acquired") to an enrollment pattern update that is changing a security role while another update to that role is in progress, the same way (and with the same limits) as `keyfactor_oauth_security_role_claim_association` above. Previously the second of several concurrent role bindings failed instead of waiting its turn. **Behavior change (for review):** Command 26 also answers the second of two concurrent updates to the same enrollment pattern with HTTP 500 (`0x80131904`, "Keyfactor encountered an error processing the request"; its log shows a duplicate-key error on the pattern's policy rows, and the request is rolled back), so these two operations retry a 5xx response from that update as well, with the same backoff and limit.
- fix: **behavior change (for review):** destroying a `keyfactor_enrollment_pattern` now deletes it with Command's `force` option. It used to fail with HTTP 400 (`0xA0110045`, "enrollment pattern is associated with certificates") for any pattern that had a certificate enrolled through it, so such a pattern could not be destroyed. The pattern is now removed even if certificates still reference it; per the Command documentation those certificates are updated to remove the association, and requests pending at the CA, or enrollment workflows suspended, when the pattern is deleted complete without an association to any pattern. Command still refuses to delete the default enrollment pattern of a template that has more than one pattern.
- fix: **behavior change from earlier v2.10.0 release candidates (through `v2.10.0-rc.8`), for review:** `keyfactor_enrollment_pattern`'s `template`, `associated_roles` and `certificate_authorities` are now read-only (Computed) instead of Optional+Computed. They are the expanded objects Command returns; set them through `template_id`, `associated_role_names` and `certificate_authority_ids`. A configuration that sets any of the three to a value, even an empty `{}` (`template`) or `[]` (`associated_roles`, `certificate_authorities`), is now rejected at validation with "Invalid Configuration for Read-Only Attribute" (nested values in them were already rejected); setting one to `null` is accepted, the same as leaving it out. `regexes[].regex` is now Required instead of Optional+Computed, so a `regexes` entry without `regex` fails validation with "Incorrect attribute value type" (`attribute "regex" is required`); `regex = ""` is still accepted. On update, a prior state that holds a null `template` now plans `template` as "(known after apply)" instead of carrying the null forward, which fixes a possible "Provider produced inconsistent result after apply".
- fix: **behavior change (for review):** `keyfactor_enrollment_pattern` no longer fails with "Provider produced inconsistent result after apply" when a `regexes`, `metadata_fields` or `policies.*_key_algorithms` entry is inserted, reordered or has a nested attribute removed. An undeclared nested attribute is now planned from the prior value only when the entry at that position is the same entry (same `subject_part` and `regex`, `metadata_id`, or `name`); otherwise it is known after apply. Command's current value of an undeclared nested attribute is now sent on update, so removing such an attribute keeps its value and an entry whose value differs from Command's default no longer fails to apply.
- fix: `terraform validate` and `terraform plan` no longer fail with "Value Conversion Error ... unhandled unknown value" when a `keyfactor_enrollment_pattern`'s `regexes`, `metadata_fields`, `policies` or `policies.*_key_algorithms` come from a variable, a local derived from one, or another resource. The resource's config validation now reads only the attributes it checks (`restrict_cas`, `certificate_authority_ids`, `use_ad_permissions`, `associated_role_names`, `force_template_default`, `template_default`) and skips a check while its inputs are unknown; the checks still run once the values are known.
- fix: `keyfactor_enrollment_pattern_role_binding` `Read` and `Delete` now treat the pattern as gone only when Command's list of enrollment patterns holds no pattern with that name (the list answers a missing name with an empty list). An HTTP 404 or other error from that lookup, for example from a proxy or a wrong API path, used to make `Read` drop the binding from state and `Delete` report success without removing the role; it is now an error and the binding stays in state. A 404 from the by-ID GET, PUT or verify GET of the pattern during `Delete` is also an error now, because it cannot be told apart from a proxy's 404; once the pattern really is deleted, the next refresh drops the binding.

## Certificate Collections

### Features

- feat: Add `keyfactor_certificate_collection` resource to manage certificate collections (name, query, description, dashboard/favorite flags).
- feat: Add `keyfactor_certificate_collection` data source to look up an existing certificate collection by name or ID.
- feat: `keyfactor_certificate_collection` can be imported by name as well as by numeric ID: an `import` ID that is not a number is looked up as the collection name.

### Fixes

- fix: **behavior change (for review):** a `keyfactor_certificate_collection` `query` changed outside Terraform (e.g. in the Command UI) is now detected. The provider compares the server's `content` with the last-applied `content` and, if it changed, refreshes `query` so the plan shows the drift. Previously the change was hidden, and the next unrelated in-place update failed with "Provider produced inconsistent result after apply" while silently reverting it. Server-side normalization of an unchanged query still produces no diff.

## Template Role Bindings

### Deprecations

- docs: Command 25.1.1 deprecates `AllowedRequesters` / `UseAllowedRequesters` on `PUT /Templates` (they may be removed in a future release) and replaces them with enrollment patterns' associated roles. Command documents the template-level list as populated from the default enrollment policy, which the provider maps to the template's default enrollment pattern; `keyfactor_template_role_binding` never updates other enrollment patterns' roles. `keyfactor_template_role_binding` still works by writing that field, so its `Create`, `Update` and `Delete` now end with a warning that says so and points to `keyfactor_enrollment_pattern` (`associated_role_names`) and `keyfactor_enrollment_pattern_role_binding` for per-pattern roles. The warning appears on every apply of that resource, including on Command versions before 25.1.1, where the field is not deprecated; a plan or refresh does not show it. The `use_allowed_requesters` and `allowed_requesters` descriptions on the `keyfactor_certificate_template` resource and data source, and the `keyfactor_template_role_binding` description, carry the same notice and link the Command [PUT Templates documentation](https://software.keyfactor.com/Core-OnPrem/v25.5/Content/WebAPI/KeyfactorAPI/TemplatesPUT.htm). This supersedes the unreleased v2.9.3 hotfix, which will not ship; v2.10.0 contains what it changed.

### Fixes

- fix: changing `keyfactor_template_role_binding`'s `role_name` to a different role now replaces the binding instead of updating it in place; a change that only differs in letter case (Command matches role names case-insensitively) is still applied in place
- fix: **behavior change (for review):** `keyfactor_template_role_binding` now notices a role that was detached from a template outside Terraform, either removed from the template's allowed requesters or with the template's allowed requesters list no longer enforced. Refresh used to check only that each template still existed, so the binding kept reporting the template as attached and the next plan showed no change. A template the role is no longer attached to is now removed from the binding's state with a warning, so the next plan shows the template to re-attach. When the role is attached to none of the recorded templates any more, the binding stays in state with an empty `template_short_names` (as it already does when every recorded template was deleted) and the next plan shows an in-place update. A configuration that lists a template the role was never attached to outside Terraform is unaffected.

## Certificate Templates

### Fixes

- fix: on the `keyfactor_certificate_template` data source, `template_policy` and every attribute nested beneath it (`key_info` and its `rsa`, `ecdsa`, `ed25519` and `ed448` attributes) are now declared output-only in the schema, and the `template_policy` description says so. The nested attributes were declared optional, so the generated documentation listed them as arguments you can set. They never were: the data source does not read a configured value, and Terraform already rejected any configuration that sets `template_policy` on it ("Invalid Configuration for Read-Only Attribute"). No working configuration changes; a configuration that sets `template_policy` on the data source has never validated, and the argument should be removed. Terraform now also reports an error for each nested attribute you set
- fix: the `keyfactor_certificate_template` data source, looked up by name (`common_name`, `template_name` or `display_name`), now reads the template list page by page instead of only Command's default first page of 50, so a template beyond the first 50 is found instead of reported as not found. `/Templates` cannot filter by name, so the match is still made by the provider, on the same three fields and still ignoring case. A lookup by ID is unchanged. If Command ignores the paging parameter, or the list is not exhausted after 1000 pages of 100, the lookup now fails saying so instead of reporting the template missing
- fix: `keyfactor_certificate_template` no longer plans `certificate_cleanup_enabled`, `time_after_expiration`, `time_after_expiration_units` and `delete_with_archived_key` as "(known after apply)" on an update that changes some other attribute. They were the only Optional+Computed scalars in the schema without a plan modifier, so an update plan listed them as changing even though the configuration did not declare them; they now keep the value Command holds, as `friendly_name`, `key_retention` and the other scalars do. A value you declare is still sent and still wins.

## Certificates

### Fixes

- fix: a PFX enrollment that a proxy or gateway in front of Command answers with an HTML 502, 503 or 504 page is now treated like a client-side timeout: Create searches Command for the certificate it may have issued and adopts it, instead of leaving it orphaned, and the error names the status instead of `http: ContentLength=N with Body length M`. Fixed in `keyfactor-go-client/v3` (see Chores).
- fix: a CSR enrollment or certificate store create that times out, or gets a 502, 503 or 504, now says the object may exist in Command and points to `terraform import`, as the PFX enrollment already did.
- fix: **behavior change (for review):** `keyfactor_certificate`'s `owner_role_name` is now Optional+Computed. When the server held an owner and the config did not declare `owner_role_name` (it was removed from config, set outside Terraform, assigned by default at enrollment, or present when the certificate was imported), every plan showed `owner_role_name: "<owner>" -> null` and no apply could settle it: an undeclared owner is never changed, so the next refresh wrote the owner back. An undeclared `owner_role_name` now reports the owner the server holds and plans no change. A declared value is still compared with the server and still applied, and `""` still clears the owner. The consequence is that a change made outside Terraform is shown as a difference only while `owner_role_name` is declared; an omitted attribute follows the server. `ImportState` now also reports the owner for every kind of import (it read the owner only when it had to build the PEM from the certificate record, so an import that downloaded or recovered the certificate left it null until the refresh that follows).
- fix: the recovery of an orphaned certificate after a PFX enrollment times out (or gets a 502, 503 or 504) now keeps searching Command for up to 5 minutes instead of searching once. A slow enrollment (an RSA-8192 certificate took about 4.6 minutes on a lab) can still be running in Command when the proxy in front of it gives up at about 3 minutes, so a single search right after the failure found nothing and the certificate Command issued moments later was left orphaned. The search is repeated about 15, 30 and then every 60 seconds (each wait varied by up to 20%) until it finds the certificate or the 5 minutes pass, and it stops at once if the apply is cancelled. The match rules are unchanged on every attempt (identity, subject, SANs, template, CA and the issued-after time), and an ambiguous result still fails at once rather than being waited out. When it gives up, the error says how long it searched and how many attempts it made.
- fix: a CSR enrollment that times out (or gets a 502, 503 or 504) is now recovered the way a PFX enrollment is: Create searches Command for the certificate it may have issued and adopts it, instead of failing and leaving the next apply to enroll the same CSR again and pile up a duplicate. It uses the same search (repeated for up to 5 minutes, about 15, 30 and then 60 seconds apart) and the same rules (subject, SANs, template or enrollment pattern, certificate authority, requester identity, and issued after the request started), and requires one more: the certificate must carry the CSR's public key, so a certificate for the same name but another key is never adopted. More than one match is not adopted unless the requester name chooses one (see below), and is not retried. The adopted certificate fills state exactly as a normal CSR enrollment does, and the adoption is reported as a warning. When nothing is adopted, the error says how long the search ran and how many attempts it made.
- fix: **behavior change (for review):** the recovery of an orphaned certificate after a PFX or CSR enrollment times out (or gets a 502, 503 or 504) now uses the requester name according to the authentication in use. With basic authentication, and with Kerberos when `kerberos_username` and the realm are known (`kerberos_realm`, or a `user@REALM` username), a certificate recorded under a requester name that isn't the provider's own is not adopted, as before; when that leaves no certificate, the error now names the requester Command recorded and the names the provider recognizes. With OAuth (client credentials or an access token), and with Kerberos without `kerberos_username` or without a known realm, the provider can't know the requester name Command records: for OAuth client credentials, Command can record the identity provider's service account for the client instead of the client ID. A certificate Command did issue was then not adopted: the apply failed and the next apply enrolled a duplicate. With these, the requester name is now used only to choose between several certificates that match every other rule: a single match is adopted without comparing it, and of several, the one recorded under the provider's own identity is adopted if it is the only one, with a warning that says so. When several certificates match and none can be chosen, the error lists their IDs, serial numbers and issue times. A CSR enrollment still also requires the certificate to carry the CSR's public key. Unit tests only
- security: the random passwords the provider generates for PFX enrollment and private key recovery now come from `crypto/rand`, with unbiased character selection and a cryptographically random shuffle, instead of the predictable `math/rand`. Length and composition rules are unchanged. If the system random number generator fails, the operation fails with an error and, for enrollment, nothing is submitted
- fix: an Ed25519 `private_key` is now a valid PKCS#8 `PRIVATE KEY` block (see Upgrade notes), and an Ed448 key recovered in PEM format no longer fails with "Unsupported private key type"
- fix: the `keyfactor_certificate` data source now accepts `certificate_format` in any case, as the resource does, and stops with an error on an invalid value instead of continuing to read; `STORE` is treated as `PEM`, as in the resource, instead of leaving every certificate, chain, private key and keystore attribute empty
- fix: the `keyfactor_certificate` data source now reports the password the keystore was actually recovered with as `enrollment_password` when `key_password` is not set; before, it reported an unrelated generated password and a recovered PFX, JKS or ZIP could not be opened with it
- fix: the `keyfactor_certificate` data source now populates `certificate_template` whenever Command returns the certificate's template name; before, it was always null, because the attribute was also cleared whenever an enrollment pattern value was present and that value is always set (`0` when the certificate has no pattern)
- fix: the `keyfactor_certificate` data source now populates `command_request_id` from the certificate's Command request ID; it was never set, so it was always `0`. It is null when Command returns no request ID
- fix: the `keyfactor_certificate` data source's `is_expired` now reports whether the certificate has expired. It was bound to the "expiring soon" result instead, so a certificate inside the `expiry_warn_days` window reported `is_expired = true` and a certificate that had actually expired reported `false`. The expired and expiring warnings also no longer fail with a nil pointer dereference when Command's certificate response is not available
- fix: the `keyfactor_certificate` resource now refreshes a `certificate_format` written in lower or mixed case (`pfx`, `Jks`) as that format. `Read` only recognised the upper-case values, so `pfx` refreshed as PEM and `pfx`, `jks` and `zip` read back null; the configured value is still stored as written
- fix: the `keyfactor_certificate` resource now keeps the `pfx`, `jks` and `zip` keystores it refreshes (and re-downloads when `certificate_format` changes) openable with `enrollment_password`. They are recovered with `key_password` when it is set and otherwise with the stored `enrollment_password`, and whichever was used is reported as `enrollment_password` whenever a keystore is stored (see the `key_password` entry below); before, the recovery generated a new random password, so the stored keystore no longer opened with the unchanged `enrollment_password`. If no password is stored at all, `Read` and a `certificate_format` change to `PFX`, `JKS` or `ZIP` now report the one they generated as `enrollment_password` when they store a keystore
- fix: changing `key_password` of a `keyfactor_certificate` in place now keeps `enrollment_password` the password that protects the stored `pfx`, `jks` or `zip`. `Update` kept the previous `enrollment_password` (and keystore) while the next refresh recovered the keystore with the new `key_password`, so the reported `enrollment_password` no longer opened it. `Update` now recovers the keystore with the new `key_password` and reports it as `enrollment_password`, and the plan shows `enrollment_password` and that keystore as known after apply when the change will do so; a refresh reports the password it recovered the keystore with. When `key_password` changes and `certificate_format` does not, and Command cannot return the keystore, `Update` keeps the stored keystore and `enrollment_password` and warns. A `key_password` that is removed, or a change that leaves it equal to `enrollment_password`, recovers nothing
- fix: `is_expired` is now reported for a revoked certificate, on both the `keyfactor_certificate` resource and data source. The expiry check returned as soon as it found the certificate revoked, so `is_expired` was always `false` for a revoked certificate, whatever its validity period. A revoked certificate keeps the single "Certificate Revoked" warning it had; no extra expiry warning is added for it
- fix: the `keyfactor_certificate` data source no longer reports `enrollment_password` for a `pfx`, `jks` or `zip` keystore that Command returned empty; it checked only that the recovered data was not nil, so a null keystore was reported alongside the generated password, which the resource's check for empty data already avoided
- fix: a certificate lookup by common name, thumbprint or request ID (the `keyfactor_certificate` data source, and the lookups the resource makes) whose retry for the list of matching certificates fails now returns that error instead of crashing the provider with a nil-pointer panic. Fixed in `keyfactor-go-client/v3` `v3.7.0`
- fix: recovering a certificate's private key no longer crashes the provider with a nil-pointer panic when Command answers with HTTP 200 and an empty `PFX` field; the recovery now fails with an error saying the field is empty. Fixed in `keyfactor-go-client/v3` `v3.7.0`
- fix: the `keyfactor_certificate` data source now stops at the error when it cannot read the certificate from Command (for example on an HTTP 503). It used to go on and try to recover the private key for a certificate it had not read, which for a certificate given by thumbprint or common name sent certificate ID 0 and added a second error ("certID, thumbprint, or serial number AND issuer DN required") that hid the real cause. The read failure is now the only error reported, and no key recovery request is made.
- fix: importing a `keyfactor_certificate` now reports `command_request_id` for every certificate. The import read the request ID only when it had to encode the certificate from Command's record, so a certificate that was recovered or downloaded (the usual case) was imported without one.
- fix: **behavior change (for review):** `keyfactor_certificate`'s `command_request_id` now keeps the request ID of the certificate. A refresh replaced it with `0`, so the attribute read `0` for every certificate after its first refresh; a CSR enrollment stored `0` instead of the request ID Command assigned; and an update stored `0` whatever the plan said. The update case was hidden by the refresh and would have failed with "Provider produced inconsistent result after apply" once the refresh kept the real value, so all three are fixed together. A state that holds `0` from an earlier version is corrected by the next refresh (a certificate Command reports no request ID for reads `0`, as before, on Command 26.2.2 that is every certificate).
- fix: the `keyfactor_certificate` resource's refresh and import now stop at the error when they cannot read the certificate from Command (for example on an HTTP 503), as the data source does. They used to go on and try to recover the private key or download a certificate that had not been read, which added unrelated errors that hid the real cause (and, for an id that is not a number, sent certificate ID 0 to Command); an import could also dereference the missing certificate record. The read failure is now the only error, no recovery or download request is made, and a failed refresh leaves the state as it was. The import error now names the id being imported (it was empty). A certificate that Command no longer has is still an error on refresh, as before.
- chore: the `keyfactor_certificate` data source's `csr` attribute is deprecated. It was never populated, and Command does not return a certificate's CSR when it is looked up; it is always null
- docs: the `keyfactor_certificate` resource's `is_expired` and `is_revoked` no longer claim that a true value makes Terraform plan a replacement. They never did: the replacement modifier on each is skipped by the framework because the attribute is computed and has no configured value, so they are informational. What replaces a certificate for expiry is `renewal_config`: with a positive `renew_days`, when the time left until `not_after` is within `renew_days` days, or the certificate has already expired, the plan replaces it and marks `renewal_config.renew_eligible` as forcing replacement. `renewal_config` does not consider revocation (to re-enroll a revoked certificate, replace it with `terraform apply -replace=<address>`). The `renewal_config`, `renew_days` and `renew_eligible` descriptions now say this. Verified against the lab with an opt-in `make lab-expiry-revoke-check` in `terraform/certificate_csr_demo`. No behaviour change.
- docs: the `keyfactor_certificate` resource's `renewal_config`, `renew_days`, `renew_eligible` and `is_expired` descriptions now say that renewal-based replacement needs a positive `renew_days`, and they no longer say what a `renew_days` of `0` or a negative value does. The positive-`renew_days` wording is read from the code, not verified against the lab. No behaviour change
- docs: the `keyfactor_certificate` resource's `key_password` and `enrollment_password` descriptions now say that, when `certificate_format` is `PFX`, `JKS` or `ZIP`, a changed `key_password` can make the provider try to recover the keystore again with it. With `PEM` (the default) no keystore is stored and `enrollment_password` is left as it is. No behaviour change
- fix: a `key_password` change on a `PFX`/`JKS`/`ZIP` `keyfactor_certificate` whose private key Command cannot recover (key retention off, no Recover permission, CSR-enrolled) no longer shows an in-place update on every plan. The apply warns once ("Certificate keystore not refreshed"), and the refresh keeps trying to recover with the new `key_password`, reporting it as `enrollment_password` once recovery succeeds.
- fix: **behavior change (for review):** a `keyfactor_certificate` deleted from Keyfactor Command outside Terraform is now removed from state on refresh with a warning, and the next plan re-creates it. Previously every refresh failed. Only Command's own 404 "not found" response triggers this; for a `collection_id`-scoped read it is confirmed with an unscoped read first. Other errors, including a 404 with no Command message (for example a wrong API path), stay errors. Importing an id that does not exist still fails.
- fix: **behavior change (for review):** `keyfactor_certificate` Create now fails when Keyfactor Command answers a PFX or CSR enrollment without a certificate ID (`KeyfactorID` 0), instead of reporting success and storing id `0`. That happened for any disposition other than `PENDING`, including an `ISSUED` request whose certificate Command did not keep (seen through an AnyCA gateway with a template that does not store certificates in Command), and for every such CSR enrollment, which had no `PENDING` handling at all. Every later plan and destroy then failed with "Could not retrieve certificate '0'" until `terraform state rm`. The error names the subject CN, the `RequestDisposition`, the `DispositionMessage` and the Command request ID, and nothing is saved to state. Pre-existing since v2.9.2.

## Certificate Deployments

### Behavior changes

- **behavior change:** `keyfactor_certificate_deployment` waits are now bounded. Create, Update and Delete used to wait indefinitely for the store inventory to confirm the change (this reverses 140ea4e, "wait indefinitely"); they now stop after the new optional `deployment_timeout` (a Go duration string such as `"90m"`, default `"60m"`). Raise it if your orchestrators check in slowly. `max_inventory_wait`, when set, takes the place of `deployment_timeout` for the wait (see below). On Create/Update, a wait that expires (or is interrupted with Ctrl-C) now writes the deployment to state and shows a warning that the job was submitted but is not yet confirmed in the store inventory (run `terraform plan`/`refresh` later); on Delete it is an error and the deployment is kept in state, because the remove job may still complete (run the destroy again). `Ctrl-C` is now honored during the wait.

- **behavior change:** a `keyfactor_certificate_deployment` is confirmed only by the store contents (the certificate's locations or the store inventory), never by the job result alone: some orchestrators report success for an entry they never keep. If the job succeeds and a store inventory that ran after it still lacks the certificate, Create/Update stop waiting early and record `deployment_status = "pending"` with a warning.
- **behavior change:** a deployment job that Command reports as finally failed (completed with a failure result and not going to be retried) is recorded with `deployment_status = "failed"` and a warning that names the job and its message, instead of the apply waiting for an inventory that never comes. A job that failed but that Command will retry (`CompletedWillRetry`) stays `pending`. Set `fail_on_job_failure = true` to make a final failure that create or update sees while it follows the job an error instead (nothing is recorded on Create; the previous state is kept on Update). It has no effect on a job that create or update does not follow to its end: with `max_inventory_wait = 0`, or when the wait (`deployment_timeout`, or a bounded `max_inventory_wait`) ends before the job has failed, the deployment is recorded `pending` and a job that fails afterwards is never an error; the next refresh that finds the job finally failed (and the certificate not listed for the store) records `deployment_status = "failed"` with a warning. `last_job_history_id` is recorded once the job has completed, so it is not set in those cases until that refresh. A removal job that destroy follows and that fails always makes destroy fail and keeps the deployment in state; with `max_inventory_wait = 0` destroy does not follow the removal job, and a bounded `max_inventory_wait` that expires before the job has failed drops the deployment from state with a warning.
- **behavior change:** Create no longer skips the wait for a store that has no inventory schedule; the job is followed to completion, and the store contents confirm it.

### Features

- feat: `keyfactor_certificate_deployment` accepts an optional `deployment_timeout` (see above). It is validated at plan time (must parse and be greater than zero) and changing it updates the deployment in place.
- feat: `keyfactor_certificate_deployment` has the computed attributes `deployment_status` (`pending`, `confirmed` or `failed`), `last_job_id` (the Command job to look for in Orchestrator Jobs) and `last_job_history_id`, and the optional `fail_on_job_failure`.
- feat: when Command rejects a deployment because a job for the same store, certificate and alias is already pending (`0xA011000D`), the provider waits on that job instead of failing or submitting another. Destroy does the same for a pending removal.
- feat: `keyfactor_certificate_deployment` now detects a certificate that was removed from its store outside Terraform. `Read` checks whether the certificate (which still exists in Command) is deployed to the store and alias, using the certificate's locations first and then the store inventory; on positive evidence of removal it drops the deployment from state with a warning, so the next apply redeploys it. The evidence is the one described under "Behavior changes" (a successful store inventory that ran after the deployment and still lacks the certificate) and, in addition, the deployment must have been confirmed by inventory at least once (see `inventory_confirmed` below): a deployment that inventory never confirmed is kept with a warning and never redeployed by this detection. If the store itself was deleted, `Read` fails with an explanatory error and keeps the prior state. Command only accepts `overwrite = true` for an entry it knows by name, so set `certificate_alias` to the entry name for stores without aliases. PR #228
- feat: Add `include_private_key` (default `true`) to `keyfactor_certificate_deployment` so a certificate can be deployed to a store without its private key (for example a trust store). Changing it replaces the deployment. With `false`, the deployment is refused if an entry already exists under the target `certificate_alias`, because an existing entry may carry a private key that cannot be stripped
- feat: Add `max_inventory_wait` to `keyfactor_certificate_deployment` to control how long `Create`, `Update` and `Delete` wait for the store inventory to confirm the deployment (or its removal). Not set (null): the wait is bounded by `deployment_timeout` (default `"60m"`); this replaces the earlier indefinite wait. `0`: do not wait or verify (fire and forget): the job is submitted and a warning says verification was skipped. Greater than `0`: wait up to that many seconds, then carry on with a warning instead of an error if the inventory has not confirmed it yet. A negative value is rejected at plan time (the value must be at least 0). When set, it takes the place of `deployment_timeout` for the wait. The value also bounds the check `Delete` makes after submitting the removal job, so `0` skips that check and a bounded wait lets a destroy finish with a warning before the inventory shows the removal (an expired `deployment_timeout` on destroy, by contrast, is an error that keeps the deployment in state). A store with no inventory schedule is no longer special-cased: the deployment job is followed to completion.
- feat: Add the computed attribute `inventory_confirmed` to `keyfactor_certificate_deployment`: `true` once the store inventory (or the certificate's locations in Command) has shown the certificate in the store at least once for this deployment. Until then `Read` does not report the deployment as removed from its store, so the next apply does not submit it again. This matters when `max_inventory_wait` is `0` (verification skipped) or a bounded wait times out before the orchestrator has run the job and its inventory: the deployment stays unconfirmed, and the next refresh that finds the certificate in the store confirms it, after which a removal outside Terraform is detected as described above. `Create` and `Update` set it from what they verified (an existing entry that the inventory shows, or a wait that the store contents confirmed; it is `true` exactly when `deployment_status` is `confirmed`, and unlike `deployment_status` it is the gate for removal detection). A deployment created by an earlier provider version has no value until its first refresh, which confirms it if the certificate is in the store; one that is not yet in the store at that refresh is kept unconfirmed. If a deployment job fails and the certificate never arrives, the deployment stays unconfirmed and is never redeployed automatically: use `terraform apply -replace=<address>`. `keyfactor_certificate_deployment` has no import, so there is no import behavior to define.

### Fixes

- fix: `overwrite` now keeps a `certificate_id` change in place (see Upgrade notes). The plan modifier that was meant to do this was defined but never attached, so `certificate_id` always replaced the deployment. A planned `certificate_id` that is not yet known still counts as a change.
- fix: a refresh no longer reports a deployment as removed (and so redeploys it on the next apply) merely because the store has not been inventoried since the deployment, for example after a Create whose wait timed out, or while the deployment job is still queued or retrying.
- fix: the Create warning "Deployment submitted without inventory schedule." (which also appeared when the schedule could not be read) is gone along with the schedule check.
- fix: **behavior change (for review):** `keyfactor_certificate_deployment` now treats a Command job that is still listed in the scheduled jobs as finished when its newest job history record is `Completed` (with a `Success`, `Warning` or `Failure` result) and that record ended after the listing was requested (the listing's `Requested` time is strictly before the record's `OperationEnd`). Command can keep listing a job for hours or days after it completed (seen on Command 25.5.1 and 26.2.2), and the provider took every listed job for a queued one. A deployment whose job had succeeded minutes after the request therefore waited out the whole `deployment_timeout` (default `60m`) and ended "not yet confirmed"; a job that had failed was not reported as failed; `last_job_history_id` stayed unset; and destroy refused the removal with "The deployment job is still pending in Command". Now the wait ends as soon as the store shows the certificate (or a later store inventory does not), a finally failed job is recorded as `deployment_status = "failed"` (an error with `fail_on_job_failure = true`), and a refresh records the history record of such a job. A listed job stays queued when either time is missing or not an RFC 3339 time with a zone, or when it was requested after the record ended (a retried job), exactly as before; a job without a history record is still queued; and one whose newest record is `CompletedWillRetry` is still being retried. On destroy, a deployment job that is final in this sense no longer blocks the removal: when Command refuses the removal because of such a job, the removal is submitted once more, and if Command refuses it again the error says the job completed and is still listed (unschedule it in Command, Orchestrator Jobs) instead of calling it pending. The provider does not unschedule anything. Not changed: when Command rejects a deployment because a job for the entry is already pending (`0xA011000D`), the job to wait on is still picked from the scheduled jobs of the store without looking at their history, so a listed job that has long completed can be chosen or make the choice ambiguous; the wait then judges that job by its history as above.
- fix: **behavior change (for review):** `keyfactor_certificate_deployment` now reads the store first on every poll of the wait, and the job is only a fallback. An add is confirmed as soon as the store shows the deployed certificate itself at the alias (its locations or the store inventory, matched by certificate id: a different certificate at the alias, for example the one being replaced with `overwrite`, never confirms it), and a removal as soon as the store no longer lists it, whatever the job's status says. Before, the wait first needed the job to look finished, and Command keeps finished jobs listed in the scheduled jobs for hours or days while the job history's end time is only minute-precise, so a job that was requested and finished in the same minute could keep the wait running until `deployment_timeout` although the store already showed the result. The job's status and the timeout now decide only what the store cannot settle: a job that failed for good while the store does not show the change (still `failed`, or an error with `fail_on_job_failure = true` for create and update, and an error that keeps the deployment for destroy), a job that succeeded while a later inventory still disagrees, or a wait that ran out. Two consequences are intended. A deployment whose job is recorded as failed but whose certificate is in the store is now `confirmed` (no warning, and no error even with `fail_on_job_failure = true`), and a removal whose job is recorded as failed but whose certificate is gone is now confirmed and the deployment leaves state. A state that was already there before the job was submitted is no evidence of the job: a removal counts the certificate's absence only if the store listed the certificate before the removal was submitted or a store inventory ran after the submission (otherwise the job decides), and an add whose certificate was already listed at the alias is confirmed only once the job has succeeded or such an inventory ran. When the store confirms before the job is seen to have finished, `last_job_history_id` is recorded only if the job's newest history record is final at that moment (a non-final record is never recorded); the next refresh records it once the job is final. If Command's job lists cannot be read, the store contents alone decide, as before.
- fix: when a `keyfactor_certificate_deployment`'s certificate store was deleted outside Terraform, refresh now reports "Certificate store not found." (with recovery steps) instead of a generic "Deployment read error.". Command answers the store's inventory with the same 404 as the store, and the inventory read came first.
- fix: **behavior change (for review):** `terraform destroy -refresh=false`, as the store-not-found error advises, now works for a `keyfactor_certificate_deployment` whose store was deleted: no removal job is submitted (Command would refuse it) and the deployment is removed from state with a warning. Only Command's own answer for a missing store (an HTTP 404 with "Unable to locate a certificate store ...") counts as a deleted store. A proxy's or IIS's 404 page (for example for a wrong API path), an OAuth token endpoint that answers 404, or any other "not found" now fails the destroy with "Certificate store lookup error." and keeps the deployment in state, because the certificate may still be in the store. Any other store read failure is not treated as a deleted store.
- fix: **behavior change (for review):** a refresh removes a `keyfactor_certificate_deployment` from state because its certificate is gone only when Keyfactor Command answers the certificate read with an HTTP 404 "not found". Any other failure is a "Deployment read error." that keeps the state, as in releases before v2.10.0: "not found" text on another status, a proxy's 404 page, a transport error (for example for certificate ID 404), or an OAuth token endpoint that answers 404; earlier v2.10.0 release candidates removed the deployment on those failures, and an OAuth token endpoint that answers 404 removed every deployment from state in one refresh.
- fix: **behavior change (for review):** destroying an alias-less `keyfactor_certificate_deployment` that the store inventory does not list (or whose inventory cannot be read) no longer drops it from state when the certificate lookup fails (a 5xx, a timeout, an authentication or proxy error); it fails with "Certificate removal error." and keeps state, because the certificate may still be in the store. Only Command's own 404 for the certificate removes it from state without a removal job. Earlier releases dropped it on any lookup failure. With `skip_removal = true` a destroy now reads nothing from Command (no store, inventory or certificate lookup), so it cannot fail this way: the deployment is removed from state without a warning, where earlier releases looked the certificate up first and showed a "Certificate removal error." warning when that lookup failed.
- fix: **behavior change (for review):** destroying a `keyfactor_certificate_deployment` no longer drops it from state, without a removal job, when the certificate read or the removal request fails with something other than Keyfactor Command's own HTTP 404 "not found" (for example "not found" text on another status, a proxy's 404 page, a transport error, or an OAuth token endpoint that answers 404). It fails with "Certificate deployment error" and keeps the deployment in state, because the certificate may still be in the store. Command's 404 for the certificate, or for the store on the removal request, still removes it from state with a warning. Earlier releases also dropped it on those other failures.

## Security Identities

### Fixes

- fix: the warning for a numeric `roles` entry no longer says the role "was not found by name". It says the value was looked up as a role ID first, names the role it resolved to, and notes that a role literally named like the number is not used while a role with that ID exists. The warning is raised at apply, when the role is resolved during create or update, never at plan time (the 2.9.2 release notes and the attribute description said plan/apply)
- fix: `keyfactor_identity` `Delete` is now retried with the same bounded retry as `keyfactor_application` (see Applications) when Command answers with a server error, since identities can be destroyed in parallel in the same way
- fix: `keyfactor_identity` `Read` now removes the identity from state when no identity in Command matches its `account_name` (deleted or renamed outside Terraform), so the next plan recreates it. It used to write the prior state back, so a missing identity was never noticed. **behavior change:** a configuration whose plan was clean while the identity was missing now plans to create it again. `Read` and `ImportState` also now stop at a failure to list identities and report only that error; `ImportState` used to add a second "Unable to find identity" error on top of it, and a list failure must not be read as "the identity is gone"
- fix: `keyfactor_identity` now matches `account_name` without regard to case, in `Read`, `ImportState` and the data source. Active Directory account names are case-insensitive, and the resource's role handling already treated them so, but `Read` and `ImportState` compared them exactly, so an identity that Command lists with different casing (`DOMAIN\User` for `domain\user`) would have read as missing. When `Read` finds the identity under different casing it keeps the `account_name` already in state, so the plan does not show a replacement over a difference in case, and an imported identity keeps the casing of the import ID
- fix: the `keyfactor_identity` data source now fails with "Security identity not found." when no identity matches `account_name` (matched without regard to case; the result keeps the `account_name` as configured). It used to return a result with `id`, `identity_type`, `valid` and `roles` all null and no error. **behavior change:** a configuration that read a missing identity without noticing now fails at plan time

## Security Roles

### Fixes

- fix: `keyfactor_role` `Delete` is now retried with the same bounded retry as `keyfactor_application` (see Applications) when Command answers with a server error, since roles can be destroyed in parallel in the same way

## Applications

### Fixes

- fix: `keyfactor_application` `Delete` is now retried when Command answers with a server error, so `terraform destroy` of several applications no longer fails on one of them. Command runs each delete as a SQL transaction, and when sibling applications are destroyed in parallel two of them can deadlock; SQL Server picks one as the victim and Command returns HTTP 500 with only "Keyfactor encountered an error processing the request" (seen on Command 25.5.1, where destroying 7 applications failed on one of them every time; the server log named the deadlock). The delete is tried up to 5 times in all, waiting about 2, 4, 8 and 16 seconds (with jitter, 30 seconds at most) between tries. Only a 5xx, Command's generic server error text, or a message that names a deadlock is retried; a 4xx is reported at once. A "not found" on a retry counts as success (an earlier try had completed the delete). When every try fails, the error says how many attempts were made and keeps Command's message. `Create` is not retried, since repeating it could create a duplicate.

## Certificate Stores

### Fixes

- fix: the error shown when creating or updating a certificate store fails, and when the properties Command returns for a store cannot be parsed, no longer prints a literal `%s`, and no longer repeats the summary in the detail.
- fix: creating or updating a `keyfactor_certificate_store` no longer crashes the provider with a nil-pointer panic when the orchestrator agent lookup returns no agent and no error. It reports "Agent Not Found" and names the `agent_identifier` that matched no orchestrator agent.
- fix: `keyfactor_certificate_store` `Delete` is now retried with the same bounded retry as `keyfactor_application` (see Applications) when Command answers with a server error, since stores can be destroyed in parallel in the same way
- fix: `Create` and `Update` now send `server_username`, `server_password`, and every `properties` entry that the store type defines with type `Secret`, to Command as a secret value (`{"value":{"SecretValue":"<the string>"}}`) instead of as a bare string, which is how they have been sent since v2.8.0 (`Create` always sent them that way; v2.7.1's `Update` sent `server_username` and `server_password` as secret values, and a change in v2.8.0 dropped that). A `server_password` that is a JSON document, such as a `jsonencode()`d CyberArk reference, was rejected on Command 25.1.1 with `The 'ServerPassword' property with the value '...' is invalid`. Other `properties` entries and `server_use_ssl` are sent as before. The string is sent as it is and never parsed, so this does not add support for PAM provider references in these attributes. A `properties` entry sent as a secret value is also redacted from `Update`'s debug log, whatever its name. Regression reported in [#158](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/158)
- fix: **behavior change (for review):** `keyfactor_certificate_store` and its data source on Command 26 and later. Command 26 assigns certificate stores to orchestrator pools and answers every store with `"AgentId": null`, `"AgentAssigned": false` and an `OrchestratorPool` object (Command 25 returns the agent GUID and `true`). On Command 26+ `agent_id` is therefore an empty string and `agent_assigned` is `false`, as Command reports them (nothing is invented), and the schema descriptions now say so. `agent_identifier` is kept as configured by create, refresh and update on every Command version (tests now pin this). `terraform import` of a store on Command 26+ can no longer learn the agent, so `agent_identifier` is now **null** after import (it was the empty string): the first plan after import shows it changing to the configured value, and an apply sets it. On Command 25 import still records the agent GUID. Exposing the orchestrator pool as an attribute is planned for 2.10.1.
- fix: **behavior change (for review):** a `keyfactor_certificate_store` `properties` entry that the store type defines as Secret is now flagged with a warning at apply, because `properties` is not sensitive and the value appears in plan output and is stored in plain text in state (a `sensitive` variable hides it from the plan diff only). The update response trace log now redacts the store type's Secret properties and any SecretValue, not only ServerUsername/ServerPassword/Password.
- fix: **behavior change (for review):** `keyfactor_certificate_store` `Read` no longer fails every refresh when the store was deleted outside Terraform; the only way out used to be `terraform state rm`. When Command answers `GET CertificateStores/{id}` with HTTP 404 and its own "Unable to locate a certificate store ..." message, the store is removed from the state with a "Certificate store not found" warning, and the next plan creates it again. Every other failed read stays an error, including a 404 without Command's message (such as a proxy's 404 page for a wrong API path), a 403 and a 5xx. Importing a store id that does not exist still fails, and the `keyfactor_certificate_store` data source still errors for a missing store.

## Certificate Store Types

### Fixes

- fix: `keyfactor_certificate_store_type` `Delete` is now retried with the same bounded retry as `keyfactor_application` (see Applications) when Command answers with a server error, since store types can be destroyed in parallel in the same way
- fix: `properties = []` and `entry_parameters = []` on an existing `keyfactor_certificate_store_type` are now sent to Command as empty lists on `Update`, so removing every property or entry parameter clears them. They were omitted from the request, so the existing definitions were left in place. An attribute that is not set in config is still omitted and leaves the definitions untouched

## Provider Configuration

### Fixes

- fix: `skip_tls_verify = false` now overrides `KEYFACTOR_SKIP_VERIFY=true` (precedence is the configured value, then the environment variable, then `false`; see Upgrade notes). The environment variable is also normalised for the process, because the authentication library re-reads it and let it override the configured value, including for the API clients the provider builds. Only `skip_tls_verify = true` was honoured before. This closes a way for an environment variable to silently disable TLS verification against what the configuration said
- fix: `auth_ca_certificate` is now applied to the connection to the OAuth identity provider (see Upgrade notes), and its schema description names the correct environment variable, `KEYFACTOR_AUTH_CA_CERT`. A CA the provider cannot load is an error and nothing is contacted
- chore: the provider's `appkey` attribute is deprecated. It never had an effect: API key authentication was never implemented, the `KEYFACTOR_APPKEY` environment variable was never read, and neither the authentication library nor Command has an API key mechanism. It is still accepted so existing configurations keep working, and now produces a deprecation warning
- fix: **behavior change (for review):** `auth_ca_certificate` / `KEYFACTOR_AUTH_CA_CERT` without `command_ca_certificate` no longer replaces the system trust of the Keyfactor Command API connection. On Linux and other Unix systems the complete system trust is kept: the provider reads the system root certificates the way Go does (`SSL_CERT_FILE` or the first system bundle file found, plus every certificate file in `SSL_CERT_DIR` or in the system certificate directories such as `/etc/ssl/certs` and `/etc/pki/tls/certs`) and trusts the auth CA with them. On macOS and Windows without `SSL_CERT_FILE`, where the system trust store cannot be read in full (on macOS it includes certificates added to a keychain), the auth CA is not applied and a warning says how to apply it: set `command_ca_certificate`, or set `SSL_CERT_FILE` to a PEM bundle of the roots to trust. The same warning is raised when no system root certificate can be read. With `command_ca_certificate` set, trust is still limited to the configured CAs. `auth_ca_certificate` with an access token or non-OAuth authentication now raises a warning diagnostic.
- fix: `request_timeout` / `KEYFACTOR_CLIENT_TIMEOUT` now also bounds the requests the provider sends through `keyfactor-go-client-sdk` (for example enrollment patterns, certificate collections and security roles). The SDK rebuilt its authentication config from the provider's server config without the timeout, so those requests always used the 60 second default. Fixed in `keyfactor-go-client-sdk/v25` `v25.2.0` (see Chores). `TestUnitProviderRequestTimeout_BoundsSDKAndGoClientRequests` checks, with OAuth and basic authentication and no lab, that a request to a server that stalls is cut off at `request_timeout` on both API clients
- fix: Kerberos/SPNEGO authentication now works. Before this release, a provider configured for Kerberos (`kerberos_realm`, `kerberos_keytab` or `kerberos_ccache`, or their environment variables) failed at Configure with "unsupported auth type", because the client libraries did not support Kerberos. Configure now passes its own Kerberos authentication, made with the Kerberos client of `keyfactor-auth-client-go` `v1.7.1`, to its client libraries; `keyfactor-go-client/v3` `v3.7.1` and `keyfactor-go-client-sdk/v25` `v25.2.1` also add Kerberos support of their own (see Chores). Unit tests with a fake KDC and a fake Command server check password, keytab and credential cache logins through the provider's Configure, with no lab; it has not been tested against Active Directory
- fix: `kerberos_disable_pafxfast` (and `KEYFACTOR_AUTH_KRB_DISABLE_PAFXFAST`) now applies to the provider's Kerberos login, which the client libraries share (see the next entry). Its description now says that setting the attribute to `false` does not override the environment variable
- fix: with Kerberos password or keytab credentials, the provider logs in to the KDC once each time Terraform configures the provider (for example, once for a plan and once for the apply) and shares that login with its client libraries (`keyfactor-go-client` and the SDK's v1 and v2 clients). A wrong password or keytab fails after one login attempt, before Command is contacted. `request_timeout` bounds every request to Command, and a credential cache never logs in to the KDC. Basic and OAuth authentication are unchanged
- fix: **behavior change (for review):** `kerberos_username` or `kerberos_password` (or `KEYFACTOR_AUTH_KRB_USERNAME` / `KEYFACTOR_AUTH_KRB_PASSWORD`) now selects Kerberos authentication when no complete basic or OAuth credentials are configured. Before, only `kerberos_realm`, `kerberos_keytab` or `kerberos_ccache` did, so a config with only `kerberos_username = "user@REALM"` and `kerberos_password` failed with "unable to authenticate with provided credentials", although the `kerberos_username` description says user@REALM is accepted. The realm is now taken from the username. A username without @REALM and with no `kerberos_realm`, `kerberos_keytab` or `kerberos_ccache` fails with an error that says what to set, before the KDC or Command is contacted. Next to complete basic or OAuth credentials, `kerberos_username` and `kerberos_password` are still ignored, and a warning now says so. `kerberos_realm`, `kerberos_keytab` and `kerberos_ccache` still select Kerberos ahead of basic and OAuth. The `kerberos_username` and `kerberos_password` descriptions say this. Unit tests with a fake KDC and a fake Command server, no lab
- fix: **behavior change (for review):** with Kerberos authentication, the recovery of a certificate after a PFX or CSR enrollment times out (or gets a 502, 503 or 504) now accepts the requester names Command may record for the provider's Kerberos principal: `user`, `user@REALM`, `REALM\user` and `DOMAIN\user`, `DOMAIN` being the realm's first label, in any letter case. Before, only the bare username matched, so a certificate recorded as `DOMAIN\user` or `user@REALM` was not adopted: the apply failed and the next apply enrolled a duplicate. A different user still does not match, and neither does a qualified name when the realm is unknown; without a known realm, the requester name only chooses between several matching certificates (see Certificates). A credential cache without `kerberos_username`, basic matching, and every other discriminator are unchanged. Unit tests only; the name forms Command records have not been checked against Active Directory

## OAuth Security

### Fixes

- fix: `keyfactor_oauth_security_role_claim_association` `Create` and `Delete` now retry when Command 26 answers HTTP 409 Conflict (error `0xA0060000`, "Unable to modify 'Security Role' with Id N. The lock could not be acquired"). Command 26 refuses the second of two concurrent updates to the same security role with that response, and these operations treated it as fatal, so applying or destroying several claim associations on one role in the same run failed on whichever came second. The 409 is now retried like a 429, with the same backoff (up to 8 attempts) and honouring `Retry-After` when Command sends one; if the 409 persists the error carries Command's own message. Any other error status still fails at once. Command 25.5.1 does not return this 409 (it accepts both updates, which the existing re-read and verify already handled).
- fix: `keyfactor_oauth_security_role_claim_association` `Create` and `Delete` no longer lose a claim when another apply changes the same role at the same time. Command replaces a role's whole claim list in one call and has no concurrency check, so each operation now re-reads the role, changes only its own claim and verifies the result, retrying with backoff (up to 8 attempts, honouring `Retry-After` on HTTP 429). That narrows, but does not eliminate, the lost-update window, so avoid running more than one `terraform apply` at the same time against the same role.
- fix: `keyfactor_oauth_security_role` `Update` and `keyfactor_oauth_security_role_claim_association` `Create`/`Delete` no longer crash the provider when Command returns one of the role's claims without a `Provider` sub-object (for example, Command 25.5.1 with Authentik OIDC), but such a claim can no longer be re-sent safely: the role PUT replaces the whole claim list and has no way to leave the scheme out, and an empty scheme can clear a provider association Command has but omitted. So when any claim of the role, or the claim being added, has no `Provider` sub-object or a `Provider` with a null or empty authentication scheme, `Update`, `Create` and `Delete` stop with an error that names the claim (ID, type and value) before anything is sent. **Behavior change from earlier v2.10.0 release candidates, for review:** these claims used to be sent with an empty scheme and a warning (or, for a null scheme, without one).
- fix: the same operations no longer crash the provider when Command returns one of the role's claims without a description, an `Id`, a claim type or a claim value. A claim without a description is sent back with an empty description, which is how a claim without one is sent anyway. A claim without an `Id` is kept. A claim without a claim type or a claim value cannot be rewritten safely, because the update replaces the whole claim list, so the operation now stops with an error naming the claim (ID) and changes nothing instead of crashing. The state mapping of a single Active Directory claim no longer crashes when Command returns it without a claim value
- fix: `keyfactor_oauth_security_role_claim_association` `Create` no longer crashes the provider when the claim it adds, as Command returns it, leaves out an optional field. A claim without a `Provider` sub-object, or with a `Provider` whose authentication scheme is null or empty, is no longer added: as the entry above describes, `Create` stops with an error that names the claim (ID, type and value) before anything is sent. **Behavior change from earlier v2.10.0 release candidates, for review:** such a claim used to be added with an empty scheme and a warning (or, for a null scheme, without one). A claim without a description is added with an empty description. A claim without a claim type or a claim value cannot be added safely, because a blank would add a different claim, so `Create` stops with an error naming the claim (ID) before it sends anything to the role. `Create`, `Delete`, `Read` and import no longer crash when Command answers a role request with a success status and an empty body; they report an error instead (`Read` and `Delete` keep the association in state)

## Name and Value Lookups

### Fixes

- fix: lookups by name or value that contain a backslash or a double quote are now escaped for Command's query language, so the name or value is looked up as itself. This covers security role names, OAuth claim values, certificate collection names, enrollment pattern names, an enrollment pattern data source's `template_short_name`, and the common-name search `keyfactor_certificate` runs to recover an orphaned enrollment. Command treats a backslash as an escape character, so such a value used to fail with `Invalid escaped character` (a role name or claim value like `DOMAIN\user`), or was rejected outright by the provider (a double quote, or a trailing backslash). Known remaining gap: `keyfactor_identity` resolves a declared role name through keyfactor-go-client's `GetSecurityRole`, which still builds its query without escaping, so a role name with a backslash or a quote there is not looked up correctly until that library is fixed.
- fix: the `keyfactor_permission_set` data source no longer panics when Command returns the permission set it matched without an ID. It now reports an error that names the permission set.

## Certificate Authorities

### Fixes

- fix: **behavior change (for review):** `keyfactor_certificate_authority`'s `last_scan` is no longer carried from state into an update plan. Command changes it on every synchronization of the CA, so a plan made before a synchronization and applied after it failed with "Provider produced inconsistent result after apply: .last_scan", because the plan had promised the value from state. A plan that changes the resource now shows `last_scan` as "(known after apply)" and the state records the time Command reports; a plan with no change is unaffected.
- fix: **behavior change (for review):** `keyfactor_certificate_authority` no longer clears a full scan, incremental scan or threshold check schedule that Command holds as a Daily, Weekly, Monthly, Exactly once or Immediate schedule. The provider manages interval schedules only (`full_scan_interval_minutes`, `incremental_scan_interval_minutes`, `threshold_check_interval_minutes`), so a schedule of another kind read as null, and every update left it out of the request, which Command's full-replace PUT turns into "clear this schedule". The three attributes are Optional+Computed with `UseStateForUnknown`, which does nothing when the prior value is null, so the plan could not carry anything either: after an import, or once a schedule was set outside Terraform, any apply (even one that changed an unrelated attribute) wiped the schedules. Update now reads the certificate authority again just before the PUT and, for every schedule whose `*_interval_minutes` attribute the configuration does not set, sends the schedule Command holds unchanged (one extra read per update; the update stops with an error if that read fails). Setting an `*_interval_minutes` attribute still replaces whatever schedule Command holds with that interval schedule, and the apply now warns when what it replaces is a schedule of another kind. Removing an attribute from the configuration keeps the schedule Command holds; it never cleared it, and still does not. Refresh and import now warn when Command holds a schedule that Terraform does not manage (the attribute still reads as null). The fallback that clears the scan schedules so a certificate authority with Windows Task Scheduler entries can be deleted now records the schedules first and, if the delete is still refused, restores them as they were, of any kind (it restored interval schedules only). Daily, Weekly and Monthly schedules are not modeled as attributes in this release. The attribute descriptions and generated docs say all of this.
- fix: **behavior change (for review):** importing a `keyfactor_certificate_authority` no longer puts the empty string in `explicit_password`, `auth_certificate`, `auth_certificate_password` and `client_secret`; they are now null, as for a certificate authority that Terraform created without them. They cannot be read back, and `ImportState` left them unset, which is the known empty string in state, so a configuration that did not declare them (null) planned `"" -> null` for each, and the first plan after every import was an in-place update (with the computed attributes Command returns as null shown as "(known after apply)"). A configuration that declares none of them now plans no change right after an import. One that declares any of them still plans an update, because the value has to be sent. A state that an earlier version wrote with `""` needs no migration: the first apply stores null and the plan after it is empty. This does not change what an update sends to Command.
- fix: listing certificate authorities no longer fails with `json: cannot unmarshal string into Go value of type int32` when any CA has a weekly schedule that Command returns with day names (`"Monday"`), which broke every CA lookup by name. Fixed in `keyfactor-go-client-sdk/v25` (see Chores).
- fix: the `keyfactor_certificate_authority` data source, looked up by name, now reads the certificate authority list page by page instead of only Command's default first page of 50, so a certificate authority beyond the first 50 is found instead of reported as not found. The name is still matched by the provider, ignoring case. A lookup by ID is not paged. If Command ignores the paging parameter, or the list is not exhausted after 1000 pages of 100, the lookup now fails saying so instead of reporting the certificate authority missing
- fix: `keyfactor_certificate_authority` no longer crashes the provider with a nil-pointer panic when Command answers a create, read, update or import request with a 2xx status and an empty body; the operation fails with an error saying the response was empty. An empty answer to the read an update makes before its PUT now stops the update, as a failed read already did, instead of sending a PUT that cleared every schedule the configuration does not manage, and an empty answer to the read the delete fallback makes before clearing the CA's schedules stops it before anything is cleared.
- fix: the `keyfactor_certificate_authority` data source, looked up by ID, no longer crashes the provider with a nil-pointer panic when Command answers with a 2xx status and an empty body; the lookup fails with an error saying the response was empty.

## Agents

### Fixes

- fix: the `keyfactor_agent` data source, when `agent_identifier` matches several agents, now chooses only among the approved ones, the one seen most recently. It used to start from the first agent listed whatever its status, so an unapproved agent listed first was returned when it was newer than the approved one or had never been seen, and an approved agent that had never been seen was never replaced by one that had. An agent whose `last_seen` is empty or not a timestamp counts as the oldest. **behavior change:** when several agents match and none is approved, the data source now fails with "Approved Agent Not Found" instead of returning the first one. A lookup that matches a single agent is unchanged and returns it whatever its status. The "Multiple Agents Found" warning now names the agent that was chosen instead of claiming to return the most recently seen agent
- fix: the `keyfactor_agents` data source now returns every agent rather than only the first 50 Command lists. It sent one unpaged `GET /Agents`, which Command answers with its default first page of 50, so agents beyond it were never returned and `status_filter`, `client_machine_filter` and `capability_filter` applied only to that first page. The list is now read page by page and the filters apply to the whole list; the order of the agents, the filters and the attributes returned are unchanged. If a page fails, Command ignores the paging parameter, or the list is not exhausted after 1000 pages of 100, the read now fails saying so instead of returning a partial list

## PAM Providers

### Fixes

- fix: the `keyfactor_pam_provider` data source now reports `remote` and `area` as null when Command's response omits them, as the `keyfactor_pam_provider` resource does. It used to report `remote = false` and `area = 0`, values Command did not return. A value Command does return, including an explicit `false` or `0`, is reported as returned
- fix: the `keyfactor_pam_provider` data source, looked up by name, now reads the PAM provider list page by page instead of only Command's default first page of 50, so a PAM provider beyond the first 50 is found instead of reported as not found. The name is still matched exactly, including its case. A lookup by ID is unchanged. If Command ignores the paging parameter, or the list is not exhausted after 1000 pages of 100, the lookup now fails saying so instead of reporting the PAM provider missing
- fix: `keyfactor_pam_provider_type` `parameters[].data_type` now reads as null when Command's response omits it, instead of `0`, a real data type value Command did not return. A value Command does return, including `0`, is reported as returned
- fix: **behavior change (for review):** setting `keyfactor_pam_provider` `param_values = []` (removing every parameter value) now reaches Command. The empty list used to collapse to "not declared" before the update request was built, so the request left the old parameter values in place and the next plan showed the same removal again. An empty list is now sent as an empty list; a `param_values` that is not declared in the configuration is still left out of the request. Command still enforces the required parameters of the provider type, so `param_values = []` on a provider type that has required parameters (the Hashicorp-Vault type requires `Host` and `Path`, checked on Command 26.2.2) now fails with Command's HTTP 400 ("The following parameters are missing for PAM provider definition of type ..."), where it used to do nothing silently.

## Chores

- chore(deps): `keyfactor-go-client/v3` `v3.6.0 → v3.7.1` (through `v3.7.0-rc.2`, `v3.7.0-rc.3` and `v3.7.0`). `v3.7.0` returns a typed HTTP error for every non-2xx response, where `v3.6.0` lost the status of a response whose body was not Command's JSON error document. It also reads and closes every 200 and 204 response body before returning it, so a caller that does not close the body no longer leaks its connection; the 502, 503 and 504 handling and the `Delete` retry on any 5xx depend on it. It also adds `GetJobHistory` and `GetScheduledJobs`, which `keyfactor_certificate_deployment` uses to follow the Command job, and a `CommandError` with Command's error codes, reached with `errors.As` through the `HTTPError`. From `v3.7.0-rc.3` (after `v2.10.0-rc.10`), `RecoverCertificate` no longer panics when Command answers a private key recovery with HTTP 200 and an empty `PFX` field; it returns an error instead (see Certificates). `v3.7.1` (after `v2.10.0-rc.12`) supports Kerberos and passes `kerberos_disable_pafxfast` on to the authentication library (see Provider Configuration)
- chore(deps): `keyfactor-auth-client-go` `v1.6.0 → v1.7.1` (through `v1.7.0`). From `v1.7.1` (after `v2.10.0-rc.12`), with password or keytab credentials, the authentication library logs in to the KDC once for each Kerberos client and reuses that login for later requests, instead of logging in again for every request. `keyfactor-go-client/v3` `v3.7.1` and `keyfactor-go-client-sdk/v25` `v25.2.1` both require `v1.7.1`
- chore(deps): `keyfactor-go-client-sdk` `v24.1.2-rc.4 → v25.2.1` (module path bumped `v24 → v25`; through `v25.2.0-rc.5`, `v25.2.0-rc.6` and `v25.2.0`). It reads a weekly schedule's day of the week given as a name (`"Monday"`) as well as an integer, which the certificate authority listing fix depends on. From `v25.2.0-rc.6` (after `v2.10.0-rc.10`), the SDK client builds its HTTP client with the provider's `request_timeout` (see Provider Configuration), and a day of the week that is neither an integer nor a day name fails with an error that says so. `v25.2.1` (after `v2.10.0-rc.12`) supports Kerberos and passes `kerberos_disable_pafxfast` on to the authentication library (see Provider Configuration), and returns an error, instead of panicking, when it cannot build its HTTP client
- chore(deps): the v2.10.0 GA release pins only GA tags of these libraries: `keyfactor-auth-client-go` `v1.7.1`, `keyfactor-go-client/v3` `v3.7.1` and `keyfactor-go-client-sdk/v25` `v25.2.1`. The `v3.7.0` and `v25.2.0` tags that `v2.10.0-rc.12` pinned point at the same commits as `v3.7.0-rc.3` and `v25.2.0-rc.6`, with identical module contents. The release workflow's GA-dependency guard (`scripts/check_ga_release_deps.sh`) refuses a GA tag while any of the three is pinned to a release candidate
- chore(deps): `google.golang.org/grpc` `v1.82.1 → v1.83.2`, an indirect dependency through the Terraform plugin libraries. The new grpc version also moves these modules built into the provider: `golang.org/x/net` `v0.55.0 → v0.58.0`, `golang.org/x/crypto` `v0.52.0 → v0.55.0`, `golang.org/x/text` `v0.37.0 → v0.41.0` and `golang.org/x/sys` `v0.45.0 → v0.47.0`
- chore(deps): `golang.org/x/net` `v0.58.0 → v0.65.0`, which also moves these modules built into the provider: `golang.org/x/crypto` `v0.55.0 → v0.61.0`, `golang.org/x/sys` `v0.47.0 → v0.51.0` and `golang.org/x/text` `v0.41.0 → v0.45.0`. `golang.org/x/net` `v0.60.0` and later require Go 1.26 (see the next entry). `golang.org/x/mod`, `golang.org/x/sync` and `golang.org/x/tools` move in `go.mod`, and `golang.org/x/term` and `golang.org/x/telemetry` in `go.sum` only; none of them is built into the provider
- chore: the provider is built with Go 1.26.12 (`go.mod` now has `go 1.26.0` and `toolchain go1.26.12`; `v2.10.0-rc.13` was built with Go 1.25.0). Building from source now needs Go 1.26 or later; Go 1.21 to 1.26.11 download and switch to Go 1.26.12 by themselves unless `GOTOOLCHAIN` is set to `local`, and Go 1.26.12 and later build with themselves. The release and test workflows build with the toolchain `go.mod` names: `actions/setup-go` installs the Go on the `go` line, the `go` command then switches to the `toolchain` line (`GOTOOLCHAIN=auto`, now set in both workflows), and a new workflow step fails the job if the `go` command runs any other version
- chore: the root `GNUmakefile`'s `api-*` targets no longer put the OAuth client secret or the bearer token on a `curl` command line, where `ps` shows it to every local user. The client secret now reaches `curl` as a config on its standard input and the bearer header through a mode-600 file that is removed when the target ends (`KF_API_TOKEN` in `terraform/kf-curl-auth.mk`). `make curl-secrets-selftest` checks this with no lab: a scan of the make files and scripts, and real targets run against a stub `curl`.
- chore: `enrollment_pattern_demo`'s `lab-update` now recognises Command's "Role has Certificate Ownership disabled" refusal however Terraform wrapped it. Terraform splits long diagnostics across lines (the message arrived as "...Certificate Ownership" and "disabled."), so the plain `grep` missed it and the fallback to the default owner role never ran: the step failed on the kind lab (Command 26). The match now goes through the new `terraform/diag-grep.sh` (`DIAG_GREP` in `demo-common.mk`), which reads the output as one line and drops the ANSI colour escapes Terraform prints when it is not run with `-no-color`; `store_container_demo`'s repro175 check of Terraform's error text uses it too. `make -C terraform diag-grep-selftest` runs the real recipe against wrapped and boxed diagnostics with no lab.
- chore: `keyfactor/version.go`, `tag.sh` and the `GNUmakefile` `VERSION` (the `make install` plugin directory) now name 2.10.0; they still named `2.10.0-rc.3` and `2.9.2`.
- chore: **behavior change (for review):** `api-ca-gateway-trust` and `ca_secret_probe` (VARIANT=live) send the lab's OAuth client secret only to a CA TokenURL on the lab's own token host (or `KEYFACTOR_TOKEN_URL_HOST_ALLOWLIST`), over https; `api-ca-gateway-trust` honours `KEYFACTOR_SKIP_VERIFY` / `KEYFACTOR_CA_CERT` instead of `curl -k`.

# v2.9.2

## Upgrade notes

- **`request_timeout` is now actually enforced.** It was previously accepted in config but ignored — the real timeout was always the `KEYFACTOR_CLIENT_TIMEOUT` env var, or 60s. If a small `request_timeout` seemed to "work" before, it may now time out for real on long operations like PFX enrollment — raise it if applies that used to succeed start failing. A timed-out request also no longer retries silently; it now surfaces immediately as a Terraform error.
- **Omitting an attribute from config now means "leave unmanaged," not "clear it."** Affects `keyfactor_certificate.owner_role_name`, `keyfactor_identity.roles`, `keyfactor_security_role.permissions`, `keyfactor_certificate_store.container_name`/`application_name`, and `keyfactor_certificate_template.allowed_requesters`/`template_regexes`/`template_defaults`/`enrollment_fields`/`metadata_fields`. If your config relied on simply omitting one of these to keep it cleared, set it explicitly to `""` or `[]` instead. Related: `keyfactor_certificate`'s `dns_sans`/`ip_sans`/`uri_sans` are now Optional+Computed, so omitting one is also a no-op rather than forcing a replace.
- **Refresh behavior changed for three resources.** `keyfactor_security_role` and `keyfactor_security_identity` now detect changes made outside Terraform on `Read` instead of always re-asserting state. `keyfactor_certificate_store_type` now correctly detects out-of-band deletion without misreading gateway/5xx errors as deletion. `keyfactor_certificate_deployment`'s `Delete` now succeeds with a warning if the certificate was already removed outside Terraform.

## Template Role Bindings

### Fixes

- fix: `keyfactor_template_role_binding` no longer fails with `'Policies' cannot be empty` on Command 25.x, and no longer clears a template's retention, enrollment/metadata, regex, approval, or `KeyUsage` settings as a side effect of an unrelated binding change. Fixes [#190](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/190)

## Certificate Templates

### Fixes

- fix: `keyfactor_certificate_template` `Update` no longer clears `allowed_requesters` (or other undeclared attributes on Command 25.x) when config doesn't set them. Fixes [#195](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/195)
- fix: explicit empty lists (`allowed_requesters`, `template_regexes`, `template_defaults`, `enrollment_fields`, `metadata_fields`) now clear correctly instead of silently refilling or getting stuck in a permanent diff
- fix: `Update` no longer re-grants a role that `keyfactor_template_role_binding` already revoked earlier in the same apply

## Certificates

### Fixes

- fix: `dns_sans`/`ip_sans`/`uri_sans` no longer force a destroy+recreate on the first plan after `terraform import`. Fixes [#197](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/197)
- fix: `owner_role_name` no longer clears ownership as a side effect of an unrelated `Update` when omitted from config; an explicit `owner_role_name = ""` is now the deliberate way to clear it
- fix: PFX enrollment now recovers automatically when the client times out but Command actually issued the certificate, instead of leaving Terraform state empty while a real certificate exists — a recovery surfaces as a warning diagnostic
- fix: `Update` no longer disagrees with `ImportState` on `friendly_name`/`use_cn_as_friendly_name`, fixing "provider produced inconsistent result after apply" on the first apply right after `terraform import`

## Certificate Deployments

### Fixes

- fix: `Create`'s deployment-validation failure diagnostic now reports the actual validation error instead of the initial pre-check result

## Security Identities

### Fixes

- fix: `Update` no longer clears `roles` when config omits the attribute
- fix: `Read` now detects roles added/removed outside Terraform instead of always re-asserting state
- fix: `Read` no longer manufactures an unresolvable diff from role-name casing or ID-vs-name differences when the actual role set is unchanged; genuinely different role sets still surface as drift
- fix: a `roles` entry that looks like a number (e.g. `"7"`) now resolves as a role ID first, with a plan/apply warning whenever that happens — this is opt-in-by-default so an existing config with a numeric `roles` entry that previously silently no-op'd doesn't start granting a real role on a routine upgrade without notice
- security: role-lookup debug logging no longer lets an embedded newline in a declared role forge additional log lines

## Security Roles

### Fixes

- fix: `Update` no longer sends `permissions: null` (clearing every permission) when config omits the `permissions` attribute
- fix: `Update` now surfaces real server-side permission drift instead of always trusting the plan's declared order, and resends current permissions explicitly when config omits them (Command's `PUT /Security/Roles` is a full-replace endpoint)
- fix: `Read` now detects name/description/permission changes made outside Terraform instead of always re-asserting state

## Certificate Stores

### Fixes

- fix: `Update` no longer clears an existing container/application assignment when config doesn't declare it. Fixes [#175](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/175)
- fix: container/application name lookup now retries instead of nulling the name on a single transient failure
- fix: `store_type` no longer reads back as Command's display name after import, which was forcing every imported store into a spurious destroy+recreate. Fixes [#196](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/196)

## Certificate Store Types

### Fixes

- fix: `entry_parameters = []` (and `properties = []`) no longer reads back as `null`. Fixes [#192](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/192)
- fix: boolean fields explicitly set to `false` (`local_store`, `server_required`, `power_shell`, `blueprint_allowed`) are now actually sent to Command instead of silently dropped

## Provider Configuration

### Fixes

- fix: `request_timeout` is now honored on long-running Command API calls (e.g. PFX enrollment) instead of silently falling back to the SDK's ~60s default
- fix: corrected the `request_timeout` config/env/default precedence logic and its logging

## OAuth Security

### Fixes

- fix: `keyfactor_oauth_security_role_claim_association` `Read`/`Create`/`Delete` no longer crash the provider on a transport-level API failure (DNS, connection, or TLS errors) — this now surfaces as a normal Terraform diagnostic
- fix: `Create`/`Delete` no longer panic when the associated role's name, description, or permission set is null on the server

## Certificate Authorities

### Fixes

- fix: `key_retention = "2"` no longer produces an inconsistent-result error on apply. Fixes [#191](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/191)
- fix: destroying a client-certificate-auth CA no longer fails with an OAuth/client-certificate field conflict. Fixes [#194](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/194)
- fix: switching a CA between OAuth and client-certificate authentication in one apply no longer fails
- fix: `properties` no longer shows a perpetual diff when Command's stored JSON differs from state only in key order or whitespace
- fix: auth-certificate metadata (`auth_certificate_issued_dn`/`_issuer_dn`/`_thumbprint`) now reads as `null` instead of an empty string when no auth certificate is configured
- fix: `enforce_unique_dn`/`new_end_entity_on_renew_and_reissue` conflicts and HTTPS CA requirements are now caught at plan time instead of failing on apply
- fix: `allowed_enrollment_types`/`use_allowed_requesters`/`allowed_requesters` are no longer rejected just because `standalone = false`
- docs: `explicit_password`, `auth_certificate`, `auth_certificate_password`, and `client_secret` now note that removing them from config clears the credential on the next apply

## Chores

- chore(deps): `keyfactor-go-client/v3` `v3.5.6-rc.1 → v3.6.0`
- chore(deps): `keyfactor-auth-client-go` `v1.5.0 → v1.6.0`
- chore(deps): `keyfactor-go-client-sdk/v24` `v24.1.1 → v24.1.2-rc.4`
- chore(deps): `golang.org/x/crypto` `v0.47.0 → v0.52.0`
- chore(deps): `google.golang.org/grpc` `v1.79.3 → v1.82.1`
- chore(deps): `golang.org/x/net` `v0.49.0 → v0.55.0`, plus transitive dependency updates
- chore(deps): minimum Go toolchain moves `1.24 → 1.25`

# v2.9.1

## Template Role Bindings

### Fixes

- fix: `keyfactor_template_role_binding` no longer fails with `Error template name not found` when a template in `template_short_names` sorts beyond the first 50 templates. The template lookup now pages through the full template list instead of reading only Command's default first page of 50, so instances with more than 50 certificate templates can bind any template by short name.

## Certificates

### Fixes
- fix: `keyfactor_certificate` no longer crashes the provider with a nil-pointer dereference (SIGSEGV) during an in-place update when the certificate-context `GET /Certificates/{id}` fails or returns an empty response. `Update` now fails closed with a clear diagnostic instead of panicking; previously this surfaced as a `Plugin did not respond` / plugin crash mid-`apply` (observed when flipping `certificate_format` to PFX).

## Chores

- chore(deps): bump `keyfactor-go-client/v3` to `v3.5.6`. `GetTemplates` now paginates automatically, with a max-page safety bound, per-iteration response-body close, and audit logging.

# v2.9.0

## Certificates

### Fixes

- fix: `keyfactor_certificate` no longer returns the root CA as the leaf (`certificate_pem` / `common_name` / subject fields) when Keyfactor Command returns a non-leaf-first chain (e.g. externally-rooted chains returned root-first). The provider now re-selects the true end-entity leaf from the combined certificate + chain set, independent of chain ordering. Covers the P7B download, PFX recovery, and PEM recovery (`UnpackPEM`) paths. Previously this poisoned state and forced certificate replacement on every plan
- fix: `keyfactor_certificate` `certificate_pem`, `certificate_chain`, and `ca_certificate` no longer drift on every plan due to CRLF line endings. Command's enrollment responses are normalized to LF on enroll so Create and Read produce byte-identical state

## Certificate Stores

### Features

- feat: `keyfactor_certificate_store` import now accepts container-scoped IDs: `containers/<idOrName>/stores/<guid>` and the explicit `stores/<guid>` form, in addition to the legacy bare `<guid>`. The container-scoped form only requires read permission on the named container, resolving an import-permissions gap for users without read-on-all-stores

### Fixes

- fix: `keyfactor_certificate_store` `application_name` no longer causes "inconsistent result after apply" when set via interpolation (Unknown at plan time, resolved during apply). The container name is now resolved via a by-ID lookup with a plan/state hint fallback instead of a paginated scan that could miss a freshly-created container

# v2.8.1

## Certificates

### Fixes

- fix: `keyfactor_certificate` `certificate_authority` is now `Optional+Computed`: no longer required when using `certificate_template` or `certificate_enrollment_pattern`. Command auto-selects a CA when omitted
- fix: `keyfactor_certificate` automatically resolves the associated enrollment pattern when only `certificate_template` is specified on Command v25+, enabling backwards-compatible configs to work without CA enrollment permissions; returns a clear error if the template has multiple patterns with no unique default
- fix: `keyfactor_certificate` `collection_id`, `use_cn_as_friendly_name`, and `friendly_name` no longer cause "inconsistent result after apply". Read now preserves these write-only enrollment parameters from state instead of returning null
- fix: `keyfactor_certificate` `certificate_authority` is now populated from the server response when omitted from config (enrollment pattern auto-selection); previously it remained null even when the server recorded which CA issued the certificate

## OAuth Security

### Fixes

- fix: `keyfactor_oauth_security_role` Update no longer silently wipes all claim associations. The provider now reads existing claims before PUT and preserves them
- fix: `keyfactor_oauth_security_claim` Update no longer causes perpetual plan drift. The Command Security Claims API exhibits eventual consistency (POST/PUT responses and immediate re-reads return the pre-update `description`). Provider now stores plan values to avoid spurious drift
- fix: `keyfactor_oauth_security_role` Create and ImportState no longer panic when the API response has a nil `Id` field; a diagnostic error is returned instead
- fix: `keyfactor_oauth_security_claim` Create no longer panics when the API response has a nil `Id` field; a diagnostic error is returned instead
- fix: nil HTTP response body dereferences in `keyfactor_oauth_security_role` and `keyfactor_oauth_security_claim` error handling paths
- fix: OAuth pre-fetched `access_token` authentication mode now correctly forwards the token to the auth client; previously the SDK silently dropped `access_token`, `audience`, and `scopes` fields, causing fallback to environment variables or config file credentials

## Certificate Authorities

### Fixes

- fix: `keyfactor_certificate_authority` resource and data source now expose `use_for_enrollment`, `certificate_cleanup_enabled`, `delete_with_archived_key`, `time_after_expiration`, and `time_after_expiration_units`. These fields were present in the Keyfactor Command API but were accidentally omitted from the provider
- fix: `keyfactor_certificate_authority` `key_retention` field now accepts either the named form (`Disabled`, `Indefinite`, `AfterExpiration`, `FromIssuance`) or its numeric string equivalent (`"0"`–`"3"`); state is always stored as the named form. **Breaking change**: bare integer values (`key_retention = 1`) must be updated to string form (`key_retention = "Indefinite"`); existing state is migrated automatically via schema version upgrade. Fixes [#161](https://github.com/keyfactor-pub/terraform-provider-keyfactor/issues/161)
- fix: `keyfactor_certificate_authority` Read no longer corrupts server settings (e.g. `use_for_enrollment`, scan schedules) due to nil pointer zero-value coercion on update
- fix: `keyfactor_certificate_authority` Delete no longer incorrectly clears scan schedules on EJBCA/HTTPS CAs when the CA has associated certificates

## Certificate Stores

### Fixes

- fix: `keyfactor_certificate_store` now supports `application_name` as an alias for `container_name` (preferred on Command v25.x+); both fields are fully supported and interchangeable without forcing resource replacement
- fix: `keyfactor_certificate_store` `inventory_schedule` is now `Computed`: no longer drops to null when omitted from config
- fix: `keyfactor_certificate_store` Read now populates `application_name`, `container_name`, and `inventory_schedule` correctly from the server response

## Certificates

### Fixes

- fix: `keyfactor_certificate` `collection_id` no longer causes perpetual plan drift or forces resource replacement on in-place updates

## PAM Providers

### Fixes

- fix: `keyfactor_pam_provider` `remote` and `area` fields no longer cause "inconsistent result after apply". Read now uses null-safe pointer helpers instead of `GetRemote()`/`GetArea()` which returned Go zero values when the server omitted these optional fields
- fix: `keyfactor_pam_provider_type` `parameters[].display_name` and `instance_level` fields no longer cause "inconsistent result after apply" for the same reason

## Applications

### Fixes

- fix: `keyfactor_application` data source lookup by name now works correctly when the Command server has more than 50 applications. `ListApplications` previously fetched only the first page of 50 results; it now paginates to return all applications
- fix: `keyfactor_application` `schedule_immediate` no longer causes "inconsistent result after apply". Create and Update paths now preserve the write-only trigger field from plan, matching the existing Read-path logic
- fix: `keyfactor_application` `schedule_daily_time`, `schedule_weekly_time`, `schedule_monthly_time`, `schedule_exactly_once_time` no longer drift after Update. Server advances the date to the next occurrence; provider now preserves the user-supplied datetime when only the date portion changed

## Certificate Templates

### Fixes

- fix: `keyfactor_certificate_template` `template_policy.allow_key_reuse`, `allow_wildcards`, `rfc_enforcement`, `certificate_owner_role` no longer cause "inconsistent result after apply". Missing `else { Null: true }` branches caused Go zero values (`false`/`0`) to be stored when the server returned null for these optional policy fields

## Certificate Stores

### Fixes

- fix: `keyfactor_certificate_store` `display_name` (Computed) is now populated in Create, Read, Update, and ImportState paths. Previously it was never set, causing "inconsistent result after apply" on first apply

# v2.8.0

## Applications

### Features

- feat: `keyfactor_application` resource and data source

## Agents

### Features

- feat: `keyfactor_agents` data source for listing all orchestrator agents

## Certificate Authorities

### Features

- feat: `keyfactor_certificate_authority` resource and data source with import support

## Certificate Store Types

### Features

- feat: `keyfactor_certificate_store_type` resource and data source
- feat: `keyfactor_certificate_store_types` data source for listing all store types

## Certificate Templates

### Features

- feat: `keyfactor_certificate_template` resource and data source (replaces legacy SDK-based data source)

## Certificates

### Features

- feat: `keyfactor_certificate` resource now supports `key_type`, `key_size`, and `curve` fields for PFX enrollment, allowing explicit control over key algorithm (`RSA`, `ECC`, `Ed25519`, `Ed448`) and key size/curve. These fields are also populated on read and available as read-only attributes on the `keyfactor_certificate` data source.

### Fixes

- fix: `keyfactor_certificate` `certificate_template` and `enrollment_pattern` can now be specified together (#146)
- fix: `keyfactor_certificate` changing `certificate_format` no longer forces resource replacement (#150)
- fix: `keyfactor_certificate` serial number and thumbprint normalized to uppercase hex

## Certificate Stores

### Features

- feat: `keyfactor_certificate_store` data source now supports lookup by GUID via the `id` field; `client_machine` and `store_path` are no longer required when `id` is provided

## Certificate Deployments

### Fixes

- fix: `keyfactor_certificate_deployment` overwrite semantics corrected; K8S store credential support fixed

## PAM Providers

### Features

- feat: `keyfactor_pam_provider` resource and data source
- feat: `keyfactor_pam_provider_type` resource and data source

# 2.7.1

## Certificates

### Fixes:

- fix(data): `keyfactor_certificate` data source schema updated and properly unpacks PFX format recovery.
- fix(data): `keyfactor_certificate` data source handles `certificate_format="PEM"` properly.

# v2.7.0

## Certificate Deployments

### Features

- feat(deployments): `keyfactor_certificate_deployment` Add support for `skip_removal` parameter to skip removal of
  existing certificates during a renewal/replacement of a certificate. Defaults to `false`.

## Certificates

### Features
- feat(certificates): `keyfactor_certificate` Add calculated fields `not_before`, `not_after` and `revocation_effective_date` to represent the
  certificate validity period.
- feat(certificates): `keyfactor_certificate` Add `revoke_on_destroy` parameter to allow for renew/`destroy` operations without revoking the certificate. Defaults to `true`.

### Fixes
- fix(certificates): `keyfactor_certificate` resource CSR enrollment now correctly passes default `certificate_format` as `PEM` when not specified.
- fix(certificates): `keyfactor_certificate` will now use `not_after` for calculating expiry.

# v2.6.0

## Enrollment Patterns

### Features

- feat(enrollment_patterns): Add new data source `keyfactor_enrollment_pattern` to look up enrollment patterns by name
  or ID.

## Certificates

### Features

- feat(certificates): `keyfactor_certificate` Add support for `owner_role_name` which can be referenced by name or ID.
- feat(certificates): `keyfactor_certificate` Add support for `enrollment_pattern` which can be referenced by name or
  ID.
- feat(certificates): `keyfactor_certificate` Add support for `certificate_format`, supported formats are
  `[PEM, JKS, PFX, ZIP]`, and defaults to `PEM`.

# v2.5.1

### Certificates

#### Fixes

- fix(certificates): `keyfactor_certificate` resource CSR enrollment response not parsing certificates properly.
- fix(certificates): `keyfactor_certificate` resource CSR enrollment does not fail on empty `[]Diagnotic`
- fix(certificates): `keyfactor_certificate` resource CSR enrollment sets `IsExpired,IsRevoked,IsPendingRevocation`
  explicitly to `false`
- fix(certificates): `keyfactor_certificate` resource CSR enrollment sets subject fields to state values to prevent
  inconsistent state.
- fix(certificates): `keyfactor_certificate` resource CSR enrollment sets `renew_eligible` to known on update.
- fix(certificates): `keyfactor_certificate` resource updates use state values for immutable fields.
- fix(certificates): `keyfactor_certificate` resource `renewal_config` block correctly triggers based on `renew_days`
- fix(certificates): `keyfactor_certificate` resource PFX enrollments w/ `renewal_config` block now correctly sets
  `renew_eligible` to `false` on create.
- fix(certificates): `keyfactor_certificate` resource `renew_eligible` calculation correction.

#### Chores

- chore(certificates): Update documentation for `keyfactor_certificate` `renewal_config` verbiage to be more clear on
  how it works.

### Authentication

#### Fixes

- fix(deps): Bump `keyfactor-go-client-sdk` to `v24.0.2` to fix scopes not being set on OAuth requests.

# v2.5.0

### OAuth Security Roles

#### Features

* feat(oauth_security_roles): Add support to read and manage security roles in Keyfactor Command (v2 API compatibility)

### OAuth Security Claims

#### Features

* feat(oauth_security_claims): Add support to read and manage security claims in Keyfactor Command

### OAuth Security Role Claims Association

#### Features

* feat(oauth_security_role_claim_association): Add support to associate an OAuth security claim to an OAuth security
  role resource.

### Security Roles

#### Chores

* chore(roles): Update documentation for Security Roles to reference list of possible permission values.

# v2.4.0

### Certificates

#### Fixes

* fix(certificates): Fix `inconsistent state` error on updates by including expiry and renewal params.
* fix(certificates): Remove comma escaping logic for enrollment subject parameters.

### Certificate Deployments

#### Features

* feat(deployments): Add support `overwrite` flag. *NOTE*: As of Keyfactor Command v12.0 if `overwrite=true` then the
  API will check if the certificate alias exists before scheduling a job.
* feat(deployments): Add support for `redeploy` flag. Which will force a certificate to be `undeployed` and then
  `redeployed`.

### Roles

* chore(docs): Add deprecation notice to `keyfactor_role` resources to be replaced with `keyfactor_security_role`
  resource.
* chore(docs): Add deprecation notice to `keyfactor_identity` resource to be replaced with `keyfactor_security_claim`
  resource.

# v2.3.0

### Certificates

#### Features

* 74e58f7 feat(certificates): Add checks for `expired` and `expiring` certificates. The provider will now warn when a
  cert is going to expire within `30` days. *NOTE* In order for this check to happen a `plan` must be run.
* 74e58f7 feat(certificates): Add check for `revoked` certificates. The provider will warn if during a `plan` it
  discovers the certificate is revoked. *NOTE* In order for this check to work a user must have `Certificates - Read`
  permissions either at the global or collection level.
* 74e58f7 feat(certificates): Add `renewal_config` block that allows for specifying renewal behavior. *NOTE* for
  renewals to work on existing certificate resources an `apply` must be run to apply the configuration first and then a
  subsequent `plan` operation.

#### Fixes

* 74e58f7 fix(certificates): Use `collection_id` when invoking `/Certificates/{id}/Download`
* 74e58f7 fix(certificates): Escape certificate subject parameters that include `,`

# v2.2.0

### Provider

#### Features

* 3acc244 feat(provider): Add parameters for PFX auto password generation.
* 77ab278 feat(provider): Add parameter for custom Keyfactor Command API Path
* 77ab278 feat(provider): Add parameters for oauth to Keyfactor Command API
* 77ab278 feat(provider): Add parameter for customer CA cert to use when connecting to Keyfactor Command API
* 77ab278 feat(provider): Add parameter for skipping TLS verification when connecting to Keyfactor Command API

### Certificates

#### Features

* 4de79ae feat(certificates): Add `friendly name` as a configurable. Default behavior remains the same and will continue
  to pass `CN` as `friendly name`.

#### Fixes

* 4de79ae fix(certs): Resolve `inconsistent state` issues on `metadata` `update` operations, by including
  `collection_id`

# v2.1.11

### Certificates

#### Fixes

* c6621a5 fix(certificates): CSR enrollments set `certificate_pem` on create.
* c6621a5 fix(certificates): Fix JSON refs in request model for `certificate/download`.

# v2.1.10

### Certificates

#### Fixes

* 128827b fix(certificates):  CSR enrollments now correctly handle `collection_id`.

# v2.1.9

### Certificates

#### Fixes

* fa3aaab fix(certificates): Remove template lookup API call as it's not needed for V2 PFX enrollments.

# v2.1.8

### Certificates

#### Fixes

* 027e500 fix(certificate): Allow for recovery using `collection_id`.
* 47a026d fix(certificate): Allow for blind wait on certificate requests that require approval.

# v2.1.7

### Certificates

#### Fixes

* 4202a3a fix(certificates): `keyfactor_certificate` resources now allow for passing of `collection_id` to the `enroll`
  method.

# v2.1.6

### Client

#### Features

* 9808312 feat(client): `keyfactor_client` now allows for global `request_timeout` to be set. Default is 30 seconds.

#### Fixes

* 9808312 fix(client): `keyfactor_client` now retries any 'Context Deadline Exceeded' errors.

### Certificates

#### Fixes

* 4d01ddd fix(certificates): `keyfactor_certificate` resources now handle enrollments requests that require approvals.
  #90

### Deployments

#### Fixes

* d7c3b46 fix(deployments): `keyfactor_certificate_deployment` resources now handles deployments that require entry
  parameters. #91

# v2.1.5

### Certificate Stores

#### Fixes

* 47f4d9c fix(stores): `keyfactor_certificate_store` resources allow for empty and null 'properties'.
* 47f4d9c fix(stores): `keyfactor_certificate_store` resources allow for 'ServerUsername', 'ServerPassword' and '
  ServerUseSsl', special properties to also be defined in the 'properties' field for legacy provider support. The
  explicit fields 'server_username', 'server_password' and 'server_use_ssl' will take precedence.

# v2.1.4

### Certificates

#### Fixes

* b0d1a49 fix(certificates): `keyfactor_certificate` data and resource types will not store auto password used to
  recover private key. `auto_password` has been removed from schema and state.
* b0d1a49 fix(certificates): `keyfactor_certificate` resource type will no longer trigger replacement if `key_password`
  is changed. #74 #79 #80
* b0d1a49 fix(certificates): When looking up a certificate by CN, `IncludeHasPrivateKey` is now included in the call to
  the Command API.
* b0d1a49 fix(certificates): `keyfactor_certificate` resource updates `ca_cert` use correct field.
* b0d1a49 fix(certificates): `keyfactor_certificate` resource updates `key_password` will now use plan value.
* b0d1a49 fix(certificates): `keyfactor_certificate` resource updates `certificate_id` field now included using state
  value.
* b0d1a49 fix(certificates): When sorting SAN lists, if length varies don't even try to sort as there is obviously a
  change and replacement must be triggered.

# v2.1.3

### Certificates

#### Fixes

* bb5498d fix(certificates): Sort SANs in the same order as state when they come back from the Command API. #66

# v2.1.2

### Certificates

#### Fixes

* e0f6c7c fix(certificates): Sort SANs when they come back from the Command API. #66

# v2.1.1

### Certificates

#### Fixes

* 0f5d1fe fix(certificates): `key_password` now takes correct precedence #72 #75
* 594677d fix(certificates): Treat deleted certs as needing replacement. #73

# v2.1.0

### Certificates

#### Fixes

* c619ce4 fix(certificates): Handle template shortname != template display name #67
* 5c2280f fix(certificates): Empty and null SAN lists #66
* e9b0de7 fix(certificates): `keyfactor_certificate` data sources now allow for null and empty password. If cert has
  private key but no password is provided no private key will be returned. #65

#### Features

* f5eabee feat(certificates): Certificate enrollments now will create a password automatically for PFX enrollments and
  populate that password in the `auto_password` field. If a `key_password` is provided `auto_password` will be set to
  the
  same value. ( #68 )

# v2.0.0

### Breaking Changes

#### Certificates

* `keyfactor_certificate` resources data structure flattened, subject attributes are now part of main object.
* `keyfactor_certificate` data and resource types `certificate_chain` now returns a full chain, including the leaf
  certificate.

#### Certificate Stores

* `keyfactor_certificate_store` resource definitions can now look up agent via GUID or `ClientMachine` via new
  attribute `agent_identifier`.
* `keyfactor_certificate_store` data sources can no longer be looked up by GUID. Instead, a combination
  of `ClientMachine` and `StorePath` will be used.
* `keyfactor_certificate_store` resource `properties` now supports special properties `ServerUseSsl`, `ServerUsername`
  and `ServerPassword`.
* `keyfactor_certificate_store` resource `store_password` can now be set to a non-empty value.

### Agents

#### Features

* feat(agents): Agent data source implemented for Keyfactor Command 10.x.

### Certificates

### Features

* 11c8209 feat(certificate): Certificate lookups can now be done using `cn`, `thumbprint` or `id`. BREAKING CHANGE:
  certificate model has been flattened, subject attributes are now part of main object.
* d69ce77 feat(certificates): `ca_certificate` attribute added to both data and resource types. #45

#### Fixes

* 140ea4e fix(certificate): `CertificateId` field added to track the Keyfactor Command certificate integer ID.
* a884694 fix(certificate): `keyfactor_certificate` metadata is correctly added on cert creation
* a884694 fix(certificate): `keyfactor_certificate` CustomFriendlyName set to CN fix(
  certificate): `keyfactor_certificate` Command returns IssuerDN on POST a string with spaces, on GET returns a string
  w/o spaces. READ will now add spaces to prevent inconsistent state.
* a884694 fix(certificate): `keyfactor_certificate` Optional string and int params now evaluate to null correctly on
  READ and UPDATE.
* a884694 fix(certificate): `keyfactor_certificate` IMPORT downloads cert and chain in correct order now.

### Certificate Stores

#### Features

* c553510 feat(stores): Store data sources can now be looked up by ClientMachine and StorePath combination as opposed to
  GUID.
* 3bef18b feat(stores): Store model now has explicit attributes for Command "special"
  fields: `ServerUsername`, `ServerPassword`, `StorePassword` and `ServerUseSsl` and will no longer be presented in
  the `Properties` attribute map on either data or resource definitions.
* 6b1df0a feat(stores): Allow agent to be specified via ClientMachine name or GUID.

#### Fixes

* c553510 fix(stores): Store data sources now parse and populate properties correctly.
* 4b6b89d fix(stores): Empty container name now evaluates to null properly on read.
* e62cd38 fix(stores): Set `StorePassword` to `No Value` when `password` field is not provided.
* 46f5f01 fix(stores)!: Updating a cert store is now compatible w/ Command 10.x. #49, #48
* 6b1df0a fix(stores): The following fields are now computed on resource
  definitions: `agent_id`, `container_id`, `agent_assigned`, `set_new_password_allowed` BREAKING CHANGE: Store resource
  definitions `agent_id` is not a computed value and is replaced by `agent_identifier` to allow for lookup of agent via
  GUID or ClientMachine name.
* 6b1df0a fix(stores): Data source added `DisplayName`

### Deployments

#### Fixes

* 140ea4e fix(deployments): Deployments now do not artificially time out, and will wait indefinitely to verify a
  certificate has been deployed.
* 140ea4e fix(deployments): Destroy now waits and verifies if a certificate has been undeployed.
* 140ea4e fix(deployments): Create now checks that both alias and cert ID are deployed as opposed to just checking
  alias.

### Provider

#### Fixes

* bd331bf fix(provider): Adding retry logic when connecting to Keyfactor Command to prevent "first connection" timeout
  error.

# v1.0.3

### Templates

#### Fixes

* fix(templates): resource `keyfactor_template_binding` ID is not updated during update.
* fix(templates): resource `keyfactor_template_binding` unbinding of roles to templates diff logic flaw.

# v1.0.0

* Initial release of the Keyfactor Terraform Provider
