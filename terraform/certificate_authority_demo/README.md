# certificate_authority_demo

Import/read smoke test for `keyfactor_certificate_authority`. Deliberately
**import-only**, with `lifecycle { prevent_destroy = true }`; this demo never
creates, updates, or destroys a CA connection; it targets the lab's real,
already-configured "OpenBao PKI" CA (id 2).

## What it covers

- `keyfactor_certificate_authority` import + drift-check against a real,
  shared CA connection (never mutated).

## Variables

| Variable | Default | Description |
|---|---|---|
| `logical_name` | `OpenBao PKI` | Logical name of the lab CA to import. |
| `host_name` | `https://gateway-gateway-openbao.lab.local/AnyGatewayREST/ejbca` | Host of the lab CA to import. |
| `ca_type` | `1` | 0=DCOM, 1=HTTPS/AnyCA REST Gateway. |

## Running

```sh
make build
make init
make lab-import-existing CA_ID=2
make lab-drift-check
```

`make apply` / `make destroy` are intentionally disabled; see `GNUmakefile`.

The import step is re-runnable. This demo never destroys, so its state persists between lifecycles; if the
CA is already in state, `import-existing` first runs `terraform state rm` on it (local state only, the lab
CA is never touched) and then imports it again, so every run exercises the full import round-trip instead
of failing with "Resource already managed by Terraform".

## The drift-check is strict, and the CA noise is documented

`make lab-drift-check` fails on any planned change that is not a write-only attribute or documented
known drift. This demo imports the CA and never applies, so the plan right after import still lists the
CA's computed attributes (`agent`, `allowed_requesters`, `audience`, `threshold_check_interval_minutes`,
...) as `(known after apply)`. Those are listed in [`../known-drift/ca-import-noise.txt`](../known-drift/ca-import-noise.txt)
and printed as `KNOWN-DRIFT ...` lines. An attribute that is not on that list fails the demo: either the
import regressed or the list needs a new entry with a reference.
