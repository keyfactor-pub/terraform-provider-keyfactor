# release_validation_demo

Trimmed release-gate smoke test: one apply exercises agent lookup, PFX + CSR
certificate enrollment, 6 K8S certificate store types, and 4 certificate
deployments.

## What it covers

- `data.keyfactor_agent`
- `keyfactor_certificate` (1 PFX, 1 CSR via the `hashicorp/tls` provider)
- `keyfactor_certificate_store`: K8STLSSecr, K8SSecret, K8SJKS, K8SPKCS12, K8SNS, K8SCluster
- `keyfactor_certificate_deployment` (tls_secret, opaque_secret, jks, pkcs12)

Deliberately narrower than `k8s_orchestrator_demo` (no K8SCert, no
buddy-password JKS/PKCS12 variants); this demo is a fast pass across common
surfaces, not a deep per-feature test.

## Variables

See `variables.tf`. Defaults target the kfclab lab: `certificate_authority =
"OpenBao PKI"`, `certificate_enrollment_pattern = "Lab - AnyCA (lab-role)"`.

`agent_identifier` has no default. The Makefile resolves the orchestrator agent on the lab it runs against and
verifies it (it must exist, be approved and have a K8S capability): `AGENT_NAME=<client machine>` on the command
line, else `KFCLAB_AGENT_NAME` from the lab env file, else the one approved K8S-capable agent. With no name and
more than one candidate it stops and lists them. A lab with several agents (the remote kfclab has more than
one UO) should declare `KFCLAB_AGENT_NAME=kfclab-uo-secondary-uo` in its env file to keep running against the same one.

kfclab's K8S orchestrators use in-cluster pod-identity auth by default (no
kubeconfig needed). Set `k8s_server_password_file` only for orchestrators
without that RBAC binding.

## Running

```sh
make build
make init
make lifecycle KEYFACTOR_ENV_FILE=~/.env_<lab>   # there is no default lab
```

## Lifecycle and drift checks

`make lifecycle` runs apply, import-all, **post-import-check**, reconcile, **drift-check**, destroy.

- `import-all` re-imports the two certificates and the six stores by ID. The four
  `keyfactor_certificate_deployment` resources are not imported (the resource does not implement
  import) and stay in state.
- `post-import-check` plans straight after the import and lists every diff that is not a write-only
  attribute (report mode: it prints, it does not fail; `POST_IMPORT_STRICT=1` makes it fail). The known
  store and certificate import gaps are listed in [`../known-drift/`](../known-drift/) and show as
  `KNOWN-DRIFT` lines.
- `reconcile` applies the configuration again, which settles those gaps.
- `drift-check` is strict: it fails on anything that is not a write-only attribute or documented known
  drift.
