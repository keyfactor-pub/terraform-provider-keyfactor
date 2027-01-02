# Certificate CSR Enrollment Demo

End-to-end demonstration of `keyfactor_certificate` CSR enrollment: eleven certificates
covering the minimal case, a fully configured example, and one certificate per key
algorithm (RSA-2048/3072/4096/8192, ECC P-256/P-384/P-521, Ed25519, Ed448). Private keys
are generated locally: RSA and ECC via `hashicorp/tls`, Ed448 via OpenSSL through the
`hashicorp/external` data source. Includes import and zero-drift verification.

> **Security note:** Private keys are stored in Terraform state. Use a remote backend
> with encryption at rest (e.g. S3 + KMS, Terraform Cloud) for any non-demo workload.

## Prerequisites

| Requirement | Details |
|---|---|
| Go ≥ 1.21 | Required to build the provider |
| Terraform ≥ 1.3 | CLI must be on `$PATH` |
| Python 3 | Used by `_export_ids.py` and `gen_ed448_csr.sh` |
| OpenSSL ≥ 1.1.1 (not LibreSSL) | Only for Ed448 key/CSR generation, i.e. only with `enable_ed448 = true`. macOS's `/usr/bin/openssl` is LibreSSL and has no Ed448; `gen_ed448_csr.sh` then fails with OpenSSL's own error. |
| Keyfactor Command ≥ v11.7 | OAuth credentials required |

### Environment variables

```bash
# Keyfactor auth
export KEYFACTOR_HOSTNAME=your-command-host.example.com
export KEYFACTOR_AUTH_CLIENT_ID=your-client-id
export KEYFACTOR_AUTH_CLIENT_SECRET=your-client-secret
export KEYFACTOR_AUTH_TOKEN_URL=https://auth.example.com/connect/token

# Optional: skip TLS verification for self-signed certs
export KEYFACTOR_SKIP_VERIFY=true

# Certificate enrollment targets
export TF_VAR_certificate_authority="OpenBao PKI"          # or "MyHost\\LogicalName" for Windows CAs
export TF_VAR_certificate_template="AnyCA_lab-role"
```

> **Key algorithm support:** Ed25519 and Ed448 require a CA explicitly configured for those
> algorithms. ECC key support depends on the template's allowed key algorithms.

> **Ed448 is off by default.** `enable_ed448` defaults to `false`: the kfclab OpenBao CA rejects
> Ed448 ("invalid custom extension or certificate policy OIDs"), which fails the first apply and
> leaves the other certificates enrolled. Against a CA that issues Ed448, run for example
> `make lifecycle TF_VAR_enable_ed448=true` (needs OpenSSL ≥ 1.1.1, not LibreSSL, for `gen_ed448_csr.sh`).
> With it off, the `ed448` entries in the outputs are `null`.

> **`renew_days` and certificate validity:** `renew_days` defaults to 7 (`make lab-update` uses 10).
> kfclab's CA issues ~30-day certificates, so a `renew_days` of 30 or more leaves the certificate
> permanently inside its renewal window and every plan replaces it. Keep it well below the CA's
> certificate validity; `make lab-expiry-revoke-check` covers the inside-the-window case deliberately.

> **Ed448 stale key conflict:** `gen_ed448_csr.sh` reuses the private key from
> `.ed448_key.pem` across runs to produce a deterministic CSR. If an old cert with the
> same subject and key is still active on the server, enrollment will fail with a conflict
> error. Delete `.ed448_key.pem` before running `make apply` to force a new key.

## Files

| File | Purpose |
|---|---|
| `versions.tf` | `terraform` block and `required_providers` |
| `providers.tf` | Provider configurations (keyfactor, tls, external) |
| `variables.tf` | Input variables (suffix, CA, template, metadata, renew_days) |
| `keys.tf` | `tls_private_key`, `tls_cert_request`, and Ed448 `external` data source |
| `certificates.tf` | Eleven `keyfactor_certificate` resources (CSR enrollment) |
| `outputs.tf` | Output values (thumbprints, key types, IDs, PEMs, private keys) |
| `gen_ed448_csr.sh` | OpenSSL wrapper that generates a stable Ed448 key + CSR |
| `_export_ids.py` | Extracts `tf_name → certificate_id` pairs from state JSON |
| `.terraformrc` | Dev override for the locally built Keyfactor provider binary |
| `GNUmakefile` | All workflow targets |

## Quickstart

```bash
# 1. Build and install the Keyfactor provider locally
make build

# 2. Initialize Terraform (also downloads hashicorp/tls from the registry)
make init

# 3a. Full lifecycle using a lab env file (recommended; there is no default lab)
#     Default suffix: _CSR_DEMO
make lifecycle KEYFACTOR_ENV_FILE=~/.env_<lab>

# 3b. Or set env vars manually and run individual steps
export KEYFACTOR_HOSTNAME=... # see Environment variables above
make apply
make lab-update    # modify metadata/renew_days; also tests full→minimal (omit block = clear from server)
make import-all
make apply         # reconcile: writes write-only params (enrollment_pattern, CSR) into state
make drift-check   # strict: fails on anything but write-only attributes and documented known drift
make destroy

# 3c. Use a custom CN suffix to avoid conflicts with other runs
make lifecycle SUFFIX=_STAGING
```

## Individual targets

```
make build          Compile the provider (module mode) and install it to this worktree's terraform/.provider-bin (not ~/go/bin)
make init           terraform init (downloads hashicorp/tls)
make validate       terraform validate
make plan           terraform plan
make apply          Generate keys + CSRs, enroll 11 certificates
make import-all     Capture state, remove certificates, re-import each by certificate ID
make post-import-check  Report-only plan right after import-all: lists every diff that is not write-only (documented gaps: ../known-drift/); POST_IMPORT_STRICT=1 fails
make drift-check    Final STRICT check (plan -out + ../drift-check.sh): fails on anything but write-only attributes and documented known drift
make destroy        terraform destroy -auto-approve
make clean          Remove generated files
```

### Lab convenience targets

These targets source `KEYFACTOR_ENV_FILE` (required: there is no default lab; see [`../lab-env.example`](../lab-env.example)) automatically and set
`TF_VAR_certificate_authority`, `TF_VAR_certificate_enrollment_pattern`, and
`KEYFACTOR_CLIENT_TIMEOUT` before delegating to the base target.

```
make lifecycle        Full test: apply → update (apply+plan+minimal+plan) → import-all → post-import-check → apply (reconcile) → drift-check → destroy
make lab-plan         Plan using lab credentials
make lab-apply        Apply using lab credentials
make lab-update       Apply with updated metadata/renew_days + full→minimal; verifies in-place update
make lab-import-all   Import all certificates using lab credentials
make lab-drift-check  Drift-check using lab credentials
make lab-destroy      Destroy using lab credentials
```

Override any lab setting on the command line:

```bash
make KEYFACTOR_ENV_FILE=~/.env_prod LAB_CA="PROD-OpenBao-PKI" LAB_PATTERN="" lifecycle
```

### Expiry and revocation check (opt-in)

`make lab-expiry-revoke-check` is **not** part of the harness. It uses its own small configuration in
`expiry_revoke_check/` to show what makes `keyfactor_certificate` plan a replacement when a certificate is
revoked or inside its renewal window. It enrolls five test certificates, revokes three of them out of band
(`POST /Certificates/Revoke`), records `terraform plan` before and after (the second time with
`renew_days` widened past the certificate's remaining validity), prints one row per case, and always ends by
destroying everything and listing each certificate id with its final Command state.

```bash
make lab-expiry-revoke-check \
  KEYFACTOR_ENV_FILE=<env file> \
  EXPIRY_PROVIDER_BIN_DIR=<dir for the dev provider build> \
  EXPIRY_OUT=<dir for plans and logs; they hold private keys, delete afterwards>
```

What it shows on the kfclab (30-day certificates): a revoked certificate plans no changes whether or not
`renewal_config` is set (`is_revoked` is informational); a certificate inside the renewal window with
`renewal_config` plans a replacement forced by `renewal_config.renew_eligible`, revoked or not; a certificate
without `renewal_config` plans no changes. A certificate that has really expired cannot be produced on that lab
without changing shared templates, so expiry is covered by the "inside the window" case, which takes the same
code path (time left <= window).

## Certificate inventory

| Resource | Common name | Key algorithm |
|---|---|---|
| `minimal_csr` | `tf-demo-minimal-csr<SUFFIX>.example.com` | RSA 2048 |
| `full_csr` | `tf-demo-full-csr<SUFFIX>.example.com` | ECC P-521, SANs, metadata, renewal |
| `rsa_2048` | `tf-demo-csr-rsa2048<SUFFIX>.example.com` | RSA 2048 |
| `rsa_3072` | `tf-demo-csr-rsa3072<SUFFIX>.example.com` | RSA 3072 |
| `rsa_4096` | `tf-demo-csr-rsa4096<SUFFIX>.example.com` | RSA 4096 |
| `rsa_8192` | `tf-demo-csr-rsa8192<SUFFIX>.example.com` | RSA 8192 |
| `ecc_p256` | `tf-demo-csr-ecc256<SUFFIX>.example.com` | ECC P-256 |
| `ecc_p384` | `tf-demo-csr-ecc384<SUFFIX>.example.com` | ECC P-384 |
| `ecc_p521` | `tf-demo-csr-ecc521<SUFFIX>.example.com` | ECC P-521 |
| `ed25519` | `tf-demo-csr-ed25519<SUFFIX>.example.com` | Ed25519 |
| `ed448` | `tf-demo-csr-ed448<SUFFIX>.example.com` | Ed448 (OpenSSL via external); only with `enable_ed448 = true` |

## How it works

1. **`make apply`** first generates private keys and CSRs locally. RSA and ECC keys use
   `tls_private_key` and `tls_cert_request`; the Ed448 key/CSR is generated by
   `gen_ed448_csr.sh` via the `external` data source (OpenSSL required). Each CSR is
   then submitted to Keyfactor Command for signing. The signed certificate PEM is
   returned; the private key never leaves the local machine (or Terraform state).

2. **`make import-all`** captures `terraform show -json` → `tf_state.json`, runs
   `_export_ids.py` to extract `tf_name → certificate_id` pairs for the
   `keyfactor_certificate` resources, removes them from state, and re-imports each by its
   integer certificate ID. The `tls_private_key` and `tls_cert_request` resources are
   left in state untouched.

3. **`make drift-check`** is the strict final check (`plan -out` + `../drift-check.sh`): it passes only when the plan is empty apart from write-only attributes and documented known drift.

4. **`make destroy`** deletes all eleven certificates from Command and destroys the local
   key material from state.

## Import identifier

Certificates are imported by their **integer certificate ID**:

```bash
terraform import keyfactor_certificate.rsa_2048 1042
```

## Key differences from PFX enrollment

| | PFX enrollment | CSR enrollment |
|---|---|---|
| Key generation | Keyfactor Command (server-side) | Local (`hashicorp/tls`) |
| Private key in state | Yes (via `private_key` attribute) | Yes (via `tls_private_key`) |
| `key_password` required | Yes | No |
| `key_type` / `key_size` / `curve` | Set in HCL | Embedded in CSR: **cannot** be set in HCL |
| Key recovery on import | Attempted via Command key archival API during `import`; run reconcile `apply` with `key_password` to populate `private_key` in state | Key stays local; import recovers cert only |
