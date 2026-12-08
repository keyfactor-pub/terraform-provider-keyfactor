# K8S Orchestrator Demo

End-to-end demonstration of `keyfactor_certificate_store` resources for all Kubernetes
store types: K8STLSSecr, K8SSecret, K8SCert, K8SJKS (+ buddy-pass variant), K8SPKCS12
(+ buddy-pass variant), K8SNS, and K8SCluster. Includes certificate enrollment,
deployment into stores, import, and zero-drift verification.

## Prerequisites

| Requirement | Details |
|---|---|
| Go ≥ 1.21 | Required to build the provider |
| Terraform ≥ 1.3 | CLI must be on `$PATH` |
| Python 3 | Used by `_export_ids.py` |
| Keyfactor Command ≥ v11 | OAuth credentials required |
| Approved K8S orchestrator | Agent must be approved and have `K8STLSSecr` capability |
| Kubeconfig JSON | Flat kubeconfig used as `server_password` for all K8S stores |

### Environment variables

```bash
# Keyfactor auth
export KEYFACTOR_HOSTNAME=your-command-host.example.com
export KEYFACTOR_AUTH_CLIENT_ID=your-client-id
export KEYFACTOR_AUTH_CLIENT_SECRET=your-client-secret
export KEYFACTOR_AUTH_TOKEN_URL=https://auth.example.com/connect/token

# Optional: skip TLS verification for self-signed certs
export KEYFACTOR_SKIP_VERIFY=true

# Certificate enrollment
export TF_VAR_certificate_authority="OpenBao PKI"          # or "MyHost\\LogicalName" for Windows CAs
export TF_VAR_certificate_template="AnyCA_lab-role"

# K8S kubeconfig (path to flat JSON file used as server_password)
export TF_VAR_k8s_server_password_file=/path/to/sa-context.json
```

### Which lab, which cluster

The demo creates Kubernetes secrets (`kubernetes_secret`) beside the Command stores, so the cluster it uses must
be the lab Command runs on. There is no default kubeconfig or context: both come from the lab env file
(`KEYFACTOR_ENV_FILE`, required, no default lab), which declares `KFCLAB_KUBECONFIG` and `KFCLAB_KUBE_CONTEXT`
(template: [`../lab-env.example`](../lab-env.example)). The lab targets run `../harness/lab-preflight.sh` first: the
env file must declare them, the context must exist in that kubeconfig, and `KEYFACTOR_HOSTNAME` and the kube API
server must resolve to the same host address, otherwise nothing runs. The Makefile then exports
`TF_VAR_k8s_credentials_file` and `TF_VAR_k8s_context` for the kubernetes provider (`config_context`) and runs
`kubectl` with `--kubeconfig "$KFCLAB_KUBECONFIG" --context "$KFCLAB_KUBE_CONTEXT"`.

> **inventory_schedule caveat:** `"immediate"` is a one-shot trigger: Command removes
> the schedule once the inventory job runs (or exhausts retries). Subsequent plans show
> drift from `"immediate"` to empty. Use `"Daily at HH:MM:SS"` for a persistent schedule
> that survives re-plans. The lab convenience targets default to `"Daily at 12:00:00"`.

## Files

| File | Purpose |
|---|---|
| `main.tf` | Provider config, data sources, outputs |
| `stores.tf` | Nine `keyfactor_certificate_store` resources (one per K8S store type) |
| `deployments.tf` | `keyfactor_certificate_deployment` resources |
| `variables.tf` | Input variables (schedule, namespace, passwords, CA, template) |
| `outputs.tf` | Output values (store IDs, agent ID) |
| `_export_ids.py` | Extracts `tf_name → store_id` pairs from state JSON |
| `.terraformrc` | Dev override for the locally built provider binary |
| `GNUmakefile` | All workflow targets |

## Quickstart

```bash
# 1. Build and install the Keyfactor provider locally
make build

# 2. Initialize Terraform
make init

# 3a. Full lifecycle using a lab env file (recommended; there is no default lab)
make lifecycle KEYFACTOR_ENV_FILE=~/.env_<lab>

# 3b. Or set env vars manually and run individual steps
export KEYFACTOR_HOSTNAME=... # see Environment variables above
make apply
make import-all
make apply         # reconcile after import
make drift-check   # strict: fails on anything but write-only attributes and documented known drift
make destroy
```

## Individual targets

```
make build          Compile the provider (module mode) and install it to this worktree's terraform/.provider-bin (not ~/go/bin)
make init           terraform init
make validate       terraform validate
make plan           terraform plan
make apply          Create all K8S certificate stores
make import-all     Capture state, remove stores, re-import each by store ID
make post-import-check  Report-only plan right after import-all: lists every diff that is not write-only (documented gaps: ../known-drift/); POST_IMPORT_STRICT=1 fails
make drift-check    Final STRICT check (plan -out + ../drift-check.sh): fails on anything but write-only attributes and documented known drift
make destroy        terraform destroy -auto-approve
make clean          Remove generated files
```

### Lab convenience targets

These targets source `KEYFACTOR_ENV_FILE` (required; there is no default lab) automatically and use
`"Daily at 12:00:00"` for `inventory_schedule` (avoids `"immediate"` drift).

```
make lifecycle          Full test: apply → update → import-all → post-import-check → apply (reconcile) → drift-check → destroy
make lab-plan           Plan using lab credentials
make lab-apply          Apply using lab credentials (inventory_schedule="Daily at 12:00:00")
make lab-update         Update inventory_schedule + create_if_missing; verify in-place update + revert
make lab-import-all     Import all stores using lab credentials
make lab-drift-check    Drift-check using lab credentials
make lab-destroy        Destroy using lab credentials
```

Override any lab setting on the command line:

```bash
make KEYFACTOR_ENV_FILE=~/.env_prod lifecycle
```

### lab-update detail

`make lab-update` runs two steps:

1. **Update**: sets `inventory_schedule="Daily at 14:00:00"` and `create_if_missing=false`; applies; plans (expect "No changes").
2. **Revert**: restores `inventory_schedule="Daily at 12:00:00"` and `create_if_missing=true`; applies; plans (expect "No changes").

Both steps verify in-place update: no store should be destroyed and re-created.

## Store inventory

| Resource | Store type | Store path |
|---|---|---|
| `k8s_tls_secret` | K8STLSSecr | `<namespace>/tf-demo-tls-secret` |
| `k8s_opaque_secret` | K8SSecret | `<namespace>/tf-demo-opaque-secret` |
| `k8s_cert` | K8SCert | `<namespace>` |
| `k8s_jks` | K8SJKS | `<namespace>/tf-demo-jks` |
| `k8s_jks_buddy` | K8SJKS | `<namespace>/tf-demo-jks-buddy` (PasswordIsK8SSecret) |
| `k8s_pkcs12` | K8SPKCS12 | `<namespace>/tf-demo-pkcs12` |
| `k8s_pkcs12_buddy` | K8SPKCS12 | `<namespace>/tf-demo-pkcs12-buddy` (PasswordIsK8SSecret) |
| `k8s_ns` | K8SNS | `<namespace>` |
| `k8s_cluster` | K8SCluster | `<namespace>` |

## Import identifier

Stores are imported by their **store ID** (UUID):

```bash
terraform import keyfactor_certificate_store.k8s_tls_secret "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
```

## Deployment alias formats

| Store type | Alias format | Notes |
|---|---|---|
| K8STLSSecr / K8SSecret | *(none required)* | Cert placed into backing secret by store path |
| K8SJKS | `jks/<keystore-alias>` | Field name `jks` set via `CertificateDataFieldName` |
| K8SPKCS12 | `.p12/<keystore-alias>` | Field name `.p12` set via `CertificateDataFieldName` |
| K8SCert / K8SNS / K8SCluster | *(not applicable)* | Inventory/discovery only: Add not supported |

All `keyfactor_certificate_deployment` resources in this demo, including `tls_secret` and
`opaque_secret` (K8STLSSecr / K8SSecret), use full inventory-based verification: `apply`
waits for the deployed certificate to appear in the target store's inventory before
completing. Previously, `tls_secret` and `opaque_secret` required a
`skip_inventory_validation = true` workaround because the k8s-orchestrator extension's
Management (Add) job for these two store types silently failed to write the K8s Secret's
data while still reporting `Result: Success` in Command's JobHistory
([Keyfactor/k8s-orchestrator#91](https://github.com/Keyfactor/k8s-orchestrator/issues/91)).

That issue is still **open upstream** as of this writing; its fix
([PR #92](https://github.com/Keyfactor/k8s-orchestrator/pull/92)) has not merged to
`main` and has not shipped in a GA release; it is only present in the prerelease tags
`2.0.1-rc.0`, `2.0.1-rc.1`, and `2.0.1-rc.2`. GA `2.0.0` does **not** include the fix.
This demo's own lab happens to run a local dev build with the fix already applied,
which is why `tls_secret`/`opaque_secret` inventory verification passes there; that is
a property of this specific lab's orchestrator build, not a guarantee for readers running
against their own agent. If inventory verification hangs or fails for these two store
types in your environment, confirm your K8S orchestrator build includes the #91 fix
(a `2.0.1-rc.*` prerelease or later) before assuming a provider bug.

Also note: `certificate_alias` and `overwrite` must **not** be set on `tls_secret` /
`opaque_secret`: Command's `CertificateStoreTypes` metadata marks `CustomAliasAllowed`
as `Forbidden` for K8STLSSecr and K8SSecret, and supplying either field causes Command
to reject the deploy request outright (before any orchestrator job is dispatched).
