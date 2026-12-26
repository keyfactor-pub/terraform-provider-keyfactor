# Developing the Keyfactor Provider for Terraform
Thank you for your interest in contributing to the Keyfactor provider. We welcome your contributions. Here you'll 
find information to help you get started with provider development. The best place to get
started with the development of Terraform providers is the [Terraform Plugin Documentation](https://www.terraform.io/plugin).

## Building the Keyfactor Provider
1. Clone the repository
    ```shell
   $ mkdir -p $GOPATH/src/github.com/Keyfactor; cd $GOPATH/src/github.com/Keyfactor
   $ git clone git@github.com:Keyfactor/terraform-provider-keyfactor.git
   ```
2. Enter the directory and build the provider
    ```shell
    $ cd $GOPATH/src/github.com/Keyfactor/terraform-provider-keyfactor
    $ make build
    ```

## Contributing to the provider
### Development Environment
Before working with the provider, [Go](http://www.golang.org) version 1.9+ is required. Ensure that a 
[GOPATH](http://golang.org/doc/code.html#GOPATH) is configured and that `$GOPATH/bin` is added to your `$PATH`. To
compile the provider, run `make build`, which will build the provider and place the binary in `$GOPATH/bin`.

The provider is configured to support debugging with a supported IDE or debugger. To enable this support, the binary
can either be run with the `-debug` flag, or a supported [GoLang IDE can be configured](https://opencredo.com/blogs/running-a-terraform-provider-with-a-debugger/).

### Docs gate
The registry docs in `docs/` are generated (`make tfdocs`) from the provider schema, `templates/` and `examples/`, and
must be current before anything is pushed or merged.

| Target | Purpose |
|--------|---------|
| `make tfdocs` | Regenerate `docs/` with the pinned `tfplugindocs` (`TFPLUGINDOCS_VERSION` in `GNUmakefile`; works in git worktrees and on any architecture) and format `examples/` |
| `make docs-check` | Format-check `examples/`, regenerate, validate, and fail if `docs/` or `examples/` differ from `HEAD`. CI (`generate` job) runs exactly this |
| `make install-githooks` | Opt in to `githooks/pre-push`, which runs `make docs-check` before every push (`git push --no-verify` bypasses it; CI still checks) |
| `make test-docs-gate` | Tests for the gate scripts (no network, no lab) |

Never run a locally installed `tfplugindocs` and never pass `--provider-name keyfactor`: the Makefile passes
`--provider-name terraform-provider-keyfactor` so every `page_title` stays stable.

**Claude Code sessions** additionally require a clean docs review before `git push`, `gh pr create` and `gh pr merge`.
The review is performed by the `tf-docs-reviewer` agent, which records an untracked marker (keyed on a hash of
`docs/` + `examples/` + the `HEAD` tree, stored under the git common dir) with `make docs-review-mark`. Any review
finding blocks until fixed or explicitly waived by the user. `make docs-review-scope` lists the pages to review
(incremental since the last marker on the branch, or full) and `make docs-review-status` reports the marker state.
`make docs-review-mark` is for the reviewer agent only, after a clean review; do not run it to get past the gate.
The hook (`.claude/hooks/docs-gate.sh`) enforces that the steps happened, not that the review was correct; CI
(`make docs-check`) is the deterministic backstop for generation. Register the hook in `.claude/settings.json`:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "\"$CLAUDE_PROJECT_DIR\"/.claude/hooks/docs-gate.sh",
            "timeout": 900
          }
        ]
      }
    ]
  }
}
```

### Running against a lab (demos, harness, integration tests, probes)
Every make target that talks to a Command lab (`make harness*`, the `terraform/*_demo` lab targets, `make testint*`,
`make testunit-record*`, the `api-*` and `probe-*` targets) takes the lab from an env file named by
`KEYFACTOR_ENV_FILE`. **There is no default lab**: without it the target stops, so a run can never go to a lab
by accident.
```bash
$ make -C terraform harness-dev KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
$ make testint-run TEST_NAME=TestIntFoo KEYFACTOR_ENV_FILE=~/.env_kfclab_kind
```
The env file is the single source of the lab's identity. Besides `KEYFACTOR_HOSTNAME` and the OAuth credentials it
declares `KFCLAB_KUBECONFIG`, `KFCLAB_KUBE_CONTEXT` and `KFCLAB_SPEC` (optionally `KFCLAB_LAB_NAME`,
`KFCLAB_AGENT_NAME`); copy [`terraform/lab-env.example`](terraform/lab-env.example). Before any terraform runs, the
harness checks the file declares them, that the kube context exists, and that Command and the kube API server
resolve to the same host address and that the lab answers (one short `GET /Status/HealthCheck`; a lab that is powered
off is "lab unreachable"). `make -C terraform lab-preflight KEYFACTOR_ENV_FILE=...` runs just that check. The lab it
resolved, and its Command version, are recorded in every demo's summary.

A run can take hours, so `make harness*`, `<demo>-run` and `<demo>-lifecycle` hold `caffeinate -i -s -m -w <pid>` on
macOS so the laptop does not sleep mid-run (a sleep resets the lab's connections); `HARNESS_NO_CAFFEINATE=1` opts out.
Each summary records whether the machine slept anyway (`system_sleep`, from `pmset -g log`; `unknown` off macOS).

`make harness` runs one demo at a time. When running demos in parallel batches, use the plan that respects which
demos must not run together (`certificate_pfx_demo` and `ca_schedule_demo` run alone; the two template demos never
share a batch): `make -C terraform harness-batches` prints it, `terraform/harness/isolation.txt` is the list, and a demo
refuses to start next to one it conflicts with (exit 75). Details: [`terraform/harness/README.md`](terraform/harness/README.md).

A demo's Terraform state is local to the worktree, **not to a lab**, so it is tied to the lab it was created against
(`terraform/<demo>/.harness-lab`, written next to the state). Pointing a demo at another lab while its state still
holds the first lab's objects would have Terraform refresh, update or destroy them by ID on the wrong lab, so every
`lab-*` step, `<demo>-cleanup`, `<demo>-run` and `make harness` refuse state that belongs to another lab, or that
records none (state from before the marker existed), before terraform runs. `make -C terraform harness-state-status
KEYFACTOR_ENV_FILE=...` shows what each demo's state belongs to; `make -C terraform <demo>-claim-lab
KEYFACTOR_ENV_FILE=...` records the lab for state you have checked is on it; `HARNESS_ALLOW_LAB_MISMATCH=1` accepts a
mismatch for one run. See "State belongs to a lab" in `terraform/harness/README.md`.

### Running Acceptance Tests
The Terraform Acceptance tests can be run using
```bash
$ make testacc
```
or
```bash
$ go test github.com/Keyfactor/terraform-provider-keyfactor/keyfactor
```
Note that the following environment variables must exist regardless of the test case:
* ```KEYFACTOR_USERNAME```
* ```KEYFACTOR_PASSWORD```
* ```KEYFACTOR_HOSTNAME```
* ```KEYFACTOR_DOMAIN```

#### Certificate data source acceptance tests
* ```KEYFACTOR_CERTIFICATE_ID``` - Note: the certificate ID must exist in Keyfactor.
* ```KEYFACTOR_CERTIFICATE_PASSWORD``` - Should be an actions secret, and be valid for the referenced cert.

#### Certificate resource acceptance tests
* ```KEYFACTOR_CERTIFICATE_TEMPLATE_NAME``` - Note: the template must exist in Keyfactor, allow both CSR and PFX 
enrollments and the executing user should have permissions to enroll with the template.
* ```KEYFACTOR_CERTIFICATE_CA_DOMAIN```
* ```KEYFACTOR_CERTIFICATE_CA_NAME``` - Note: the CA must exist in Keyfactor and have the template specified in `KEYFACTOR_CERTIFICATE_TEMPLATE_NAME`.
* ```KEYFACTOR_CERTIFICATE_PASSWORD``` - Should be an actions secret, and be valid for the referenced cert.

#### Deploy Certificate acceptance tests
The following environment variables must exist to run acceptance tests for the Deploy Certificate resource:
* ```KEYFACTOR_DEPLOY_CERT_STOREID1``` - Note: the certificate store must exist in Keyfactor.
* ```KEYFACTOR_DEPLOY_CERT_STOREID2``` - Note: the certificate store must exist in Keyfactor.

#### Certificate Store data source acceptance tests
* ```KEYFACTOR_CERTIFICATE_STORE_ID``` - Note that the store must exist in Keyfactor.

#### Certificate Store resource acceptance tests
The following environment variables must exist to run acceptance tests for Certificate Store resources:
* ```KEYFACTOR_CERTIFICATE_STORE_CLIENT_MACHINE``` - Note: the client must exist in Keyfactor.
* ```KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID``` - Note: the orchestrator agent must exist in Keyfactor.
* ```KEYFACTOR_CERTIFICATE_STORE_CONTAINER_ID1``` - Note: the container must exist in Keyfactor and be compatible with the store type.
* ```KEYFACTOR_CERTIFICATE_STORE_CONTAINER_ID2``` - Note: the container must exist in Keyfactor and be compatible with the store type.
* ```KEYFACTOR_CERTIFICATE_STORE_PASS``` - Should be an actions secret.

#### Security Role resource acceptance tests
The following environment variable must exist to run acceptance tests for Security Role resources:
* ```KEYFACTOR_SECURITY_ROLE_NAME``` - Note: the role must *NOT* exist in Keyfactor.

#### Security Identity resource acceptance tests
The following environment variable must exist to run acceptance tests for Security Identity resources:
* ```KEYFACTOR_SECURITY_IDENTITY_ACCOUNTNAME``` - Note: the account *must exist in AD*, but *NOT* in Keyfactor.

#### Certificate Template Role Binding resource acceptance tests
The following environment variables must exist to run acceptance tests for the binding of roles to certificate templates.
It's advised that the templates specified by these environment variables are not often used, as Terraform will add 
allowed requesters as Keyfactor roles.
* ```KEYFACTOR_TEMPLATE_ROLE_BINDING_ROLE_NAME``` - Note: the role must exist in Keyfactor.
* ```KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME1``` - Note: the template must exist in Keyfactor.
* ```KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME2``` - Note: the template must exist in Keyfactor.
* ```KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME3``` - Note: the template must exist in Keyfactor.

### Referencing private go repos in import() statement
* The best way to clone private repositories in the import statement is to use SSH. Create an SSH key, import the private
  key to the ~./git directory, and run the following commands
    ```bash
    git config --global url.ssh://git@github.com/.insteadOf https://github.com/
    ```

* Then, export a GOPRIVATE environment variable for the organization or repository.
    ```bash
    go env -w GOPRIVATE=github.com/<organization>
    GIT_TERMINAL_PROMPT=1
    ```

* For example:
    ```bash
    go env -w GOPRIVATE=github.com/Keyfactor
    ```

* Note: The SSH key created above must be authorized for SSO to the Keyfactor Github organization