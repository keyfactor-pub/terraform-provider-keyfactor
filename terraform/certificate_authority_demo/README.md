# certificate_authority_demo

Import/read smoke test for `keyfactor_certificate_authority`. Deliberately
**import-only**, with `lifecycle { prevent_destroy = true }`; this demo never
creates, updates, or destroys a CA connection; it targets the lab's real,
already-configured "OpenBao PKI" CA, which it finds by name (no baked-in ID, so it also works on a lab where that CA has another ID).

## What it covers

- `keyfactor_certificate_authority` import + drift-check against a real,
  shared CA connection (never mutated).

## Variables

| Variable | Default | Description |
|---|---|---|
| `logical_name` | `OpenBao PKI` | Logical name of the lab CA to import. |
| `host_name` | none | Host of the lab CA to import. Read from the CA found by name and exported as `TF_VAR_host_name`. |
| `ca_type` | none | 0=DCOM, 1=HTTPS/AnyCA REST Gateway. Read from the CA found by name and exported as `TF_VAR_ca_type`. |

## Running

```sh
make build
make init
make lab-import-existing KEYFACTOR_ENV_FILE=~/.env_<lab>   # CA_NAME='OpenBao PKI' unless overridden
make lab-drift-check KEYFACTOR_ENV_FILE=~/.env_<lab>
```

There is no default lab: `KEYFACTOR_ENV_FILE` must name the lab's env file (see [`../lab-env.example`](../lab-env.example)).
`lab-import-existing` and `lab-drift-check` look the CA up by logical name (`CA_NAME`) through the Command API
(`../lab-resolve.sh`) and fail with the list of CAs that do exist when there is no exact match.

`make apply` / `make destroy` are intentionally disabled; see `GNUmakefile`.

The import step is re-runnable. This demo never destroys, so its state persists between lifecycles; if the
CA is already in state, `import-existing` first runs `terraform state rm` on it (local state only, the lab
CA is never touched) and then imports it again, so every run exercises the full import round-trip instead
of failing with "Resource already managed by Terraform".

## The drift-check is strict and expects an empty plan

`make lab-drift-check` fails on any planned change that is not a write-only attribute or documented
known drift. This demo imports the CA and never applies, and its configuration declares no write-only
attribute. `ImportState` leaves the write-only secrets null, so the plan right after import is expected to
be empty, with no known-drift list. (Earlier versions imported the secrets as `""`, which planned an
update and listed the CA's computed attributes (`agent`, `allowed_requesters`, `audience`, ...) as
`(known after apply)`; those were tolerated through
[`../known-drift/ca-import-noise.txt`](../known-drift/ca-import-noise.txt).) Not yet confirmed against a
lab: if the check fails, it is an import regression, and the raw API response of the CA shows what drifts.
