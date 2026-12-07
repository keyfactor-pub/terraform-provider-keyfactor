# deployment_overwrite_demo

Opt-in lab checks of `keyfactor_certificate_deployment` and the PFX enrollment path. This demo is **not** part of the
harness. It needs the kfclab K8S orchestrator (it creates a K8S JKS store) and uses its own names (`RUN_ID`, default
`prc`), so it never touches another demo's store or certificates.

## `make lab-overwrite-check`

A deployment to a K8S JKS store moves from certificate A to certificate B:

1. apply with certificate A and `overwrite = false`. Both certificates are PFX enrollments with a provider-generated
   password (no `key_password`); the check verifies that password follows the default composition rules;
2. plan with certificate B and `overwrite = true`: the deployment must be an in-place **update**;
3. apply it, then read the store inventory through the Command API: the alias must hold certificate B and no longer A;
4. plan back to certificate A with `overwrite = false`: the deployment must be a **replacement**. Nothing is applied;
5. plan with certificate B and `overwrite = true` again: no changes.

## `make lab-ed25519-check`

Enrolls one Ed25519 PFX certificate and checks that the stored `private_key` is a PKCS#8 `PRIVATE KEY` block that
`openssl pkey` parses as Ed25519. Not every Command and CA combination can issue an Ed25519 PFX; if the enrollment itself
fails, it fails in Command, before the provider handles a key.

## Usage

```sh
make build                               # into this worktree's terraform/.provider-bin (gitignored), not ~/go/bin
make lab-overwrite-check KEYFACTOR_ENV_FILE=~/.env_kfclab
make lab-ed25519-check   KEYFACTOR_ENV_FILE=~/.env_kfclab
make lab-destroy         KEYFACTOR_ENV_FILE=~/.env_kfclab
make clean
```

`PROVIDER_BIN=<dir>` builds into, and runs against, another directory.

Orchestrator inventory can take minutes, so the checks take a while.
