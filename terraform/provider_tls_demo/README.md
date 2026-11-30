# provider_tls_demo

Opt-in lab check of the provider's TLS options. It is **not** part of the harness and creates nothing in Command.

Each scenario is a `terraform plan` of one data source, which makes the provider authenticate to the OAuth identity
provider and to Command with different `auth_ca_certificate`, `command_ca_certificate` and `skip_tls_verify` settings.
`KEYFACTOR_SKIP_VERIFY=true` is exported for every scenario.

| Scenario | Expected |
|---|---|
| `auth_ca_certificate` = lab CA, `skip_tls_verify = false` | connects: the CA is applied, and TLS is really verified |
| `command_ca_certificate` and `auth_ca_certificate` = lab CA, `skip_tls_verify = false` | connects |
| `auth_ca_certificate` = a CA that issued nothing, `skip_tls_verify = false` | fails on certificate verification |
| `KEYFACTOR_AUTH_CA_CERT` = lab CA, attribute unset, `skip_tls_verify = false` | connects |
| attribute = lab CA, `KEYFACTOR_AUTH_CA_CERT` = a wrong CA | connects: the attribute wins |
| no CA, `skip_tls_verify = false` | fails on certificate verification: the explicit `false` beats the environment variable |
| no CA, `skip_tls_verify` unset | connects: the environment variable still applies |

The lab's Command API and Authentik both present certificates from the lab root CA (the `lab-ca-bundle` ConfigMap, fetched
read-only by `make lab-ca`).

## Usage

Build the provider into a private directory, so a provider another run installed in `~/go/bin` is not replaced, then run:

```sh
GOBIN=/tmp/tfprov go install ../..
make lab-tls-check PROVIDER_BIN=/tmp/tfprov KEYFACTOR_ENV_FILE=~/.env_kfclab
make clean
```

`make lab-tls-check` writes a gitignored `.terraformrc` that points `dev_overrides` at `PROVIDER_BIN`, and exits non-zero
if any scenario does not behave as expected.
