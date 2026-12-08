# terraform/harness: quiet runner, drift report, isolation

Helpers behind `make <demo>-run`, `make harness`, `make harness-run` in
`terraform/GNUmakefile`. Nothing here changes what a demo's own `lifecycle`
does; it wraps it.

## Which lab (read this first)

There is **no default lab**. Every target that talks to a lab needs `KEYFACTOR_ENV_FILE=<env file>`; without it
`make` (or `run.sh`) stops at once. The env file is the single source of the lab's identity: besides
`KEYFACTOR_HOSTNAME` and the OAuth credentials it declares

| Key | Meaning |
|---|---|
| `KFCLAB_KUBECONFIG` | kubeconfig of the lab's Kubernetes cluster (write it unquoted, `~/...` expands when sourced) |
| `KFCLAB_KUBE_CONTEXT` | context inside that kubeconfig |
| `KFCLAB_SPEC` | the lab's kfclab spec (`make lab-env-refresh` and the probes read live credentials from it) |
| `KFCLAB_LAB_NAME` | optional label for reports (default: the kube context) |
| `KFCLAB_AGENT_NAME` | optional, release_validation_demo: orchestrator agent to use when a lab has several |

`../lab-env.example` is the template. Before any terraform runs, `lab-preflight.sh` (also `make lab-preflight`,
run first by `make harness`, `<demo>-run`, `<demo>-lifecycle` through `lab-env-check`, and by the demos that
use the lab's cluster) checks, and stops the run when any of it fails:

1. the env file is named, readable, and declares the four required keys (a value exported in your shell does not count);
2. the kubeconfig and spec exist and the kube context exists in that kubeconfig;
3. `KEYFACTOR_HOSTNAME` and the context's API server resolve to a **common host address**. Command on `127.0.0.1`
   with kube on `10.0.0.25` is two labs; kind is `127.0.0.1` for both and the remote lab `10.0.0.25` for both.
   (Names like `command.127.0.0.1.nip.io` are read as the address they encode, without DNS.)
4. (`--check-health`, which `make lab-preflight`, `make harness`, `run.sh` and every demo's `lab-env-check` pass) the
   lab **answers**: one unauthenticated `GET /Status/HealthCheck` (5s to connect, 10s in all). The checks above are
   static, so they pass for a lab that is powered off. No answer at all (refused, timed out, DNS or TLS failure) is
   `lab unreachable`; a 5xx (command-api NotReady behind the ingress, the database down) is `lab not healthy`;
   anything else (Command 26.2.2 answers 204 without credentials; a lab that wants a token answers 401) means Command
   is answering. Credentials are `make lab-env-check`'s business.

Exit codes: 2 not configured, 3 different labs, 4 cannot check (kubectl missing, a host does not resolve), 5 the lab
does not answer; `run.sh` turns any of them into exit 6 / status `LAB_PREFLIGHT_FAIL` with nothing started and no log
written. The identity it found (label, Command host and version, kube server and context) is printed at the start and
end of `make harness`, shown on the second line of every `<demo>-run` summary, and recorded in each
`summary.json` (`lab`) and results line (`lab`, `lab_command_host`, `lab_command_version`, ...). The Command version
is read once (by `make harness`, or by `run.sh` for a lone `<demo>-run`) and exported as `LABPF_COMMAND_VERSION`, so
the demo's own `lab-env-check` prints it too instead of `version=unknown`.
Test seams (`LABPF_RESOLVER`, `LABPF_KUBECTL`, `LABPF_COMMAND_VERSION`, `LABPF_VERSION_FETCH`, `LABPF_HEALTHCHECK`)
replace a provider, not a check.

Lab objects are found by name, not by ID (`../lab-resolve.sh`): the CA in certificate_authority_demo, the template
in certificate_template_demo and the orchestrator agent in release_validation_demo; enrollment_pattern_demo
checks its default certificate owner role the same way (`lab-resolve.sh role`, read-only: it exists, is enabled and
valid). The lookup requires exactly one match and stops with the list of what does exist. No role field says whether
the role may own certificates (InstanceAdmin may not on Command 26), so that is left to Command: the demo defaults to
Administrator, and see its README for `lab-update`.

## State belongs to a lab

A demo's Terraform state (`terraform/<demo>/terraform.tfstate`) is **local to the worktree, not to a lab**. State
left by a run against one lab and then refreshed against another has Terraform plan, apply, clean up or destroy the
first lab's object IDs on the second, where the same small integer IDs can be unrelated objects (certificates,
stores, roles). So the harness ties each state to the lab it was created against and refuses anything else.

* **Marker.** `terraform/<demo>/.harness-lab` (gitignored, mode 600), written by `state-lab-guard.sh`, holds the
  identity `lab-preflight.sh` computes: the label, the Command host (`KEYFACTOR_HOSTNAME`) and the kube context
  (`KFCLAB_KUBE_CONTEXT`); the **Command host and the kube context decide whether two runs are the same lab**
  (two env files for one lab pass, the same host with another kube context does not). The kube server, env file and
  time are recorded for the messages. A demo that runs terraform in a second directory (k8s_orchestrator_demo's
  `.ipk-upgrade`, certificate_csr_demo's `expiry_revoke_check`) has a marker there too.
* **Rule, per directory.** Empty or absent state: the current lab is recorded and the run goes on. State recorded
  for this lab: ok. State recorded for **another** lab: refused (exit 7). **Non-empty state with no marker** (made
  before the marker existed, or an unreadable marker): refused (exit 8), because nothing says which lab it is on.
  A state file that cannot be read counts as non-empty. The refusal names both labs, how many resources are at
  stake, and what to do; **nothing runs, and the state and the marker are not touched**.
* **Where it runs.** Every step through a demo's `$(LAB_ENV)` (all `lab-*` targets: plan, apply, import-all,
  post-import-check, reconcile, drift-check, destroy, the out-of-band `lab-oob-*` steps, ...) runs the guard right
  after sourcing the env file, before the lab is asked anything. In addition: `<demo>-lifecycle` checks up front
  (before build and `lab-env-check`), `<demo>-cleanup` (cleanup.sh) will not destroy such state (exit 1, and the
  `HARNESS-CLEANUP` line says why), `<demo>-run` (run.sh) refuses with exit 7 / status `LAB_STATE_MISMATCH` and writes
  no log, and `make harness` checks every demo's state once before the first demo starts (`NOT RUN`, exit 7). A
  plain `make -C terraform/<demo> plan` (no `lab-` prefix, credentials from your shell) is not guarded: it has no env
  file to identify a lab by.
* **After a destroy.** `lab-destroy` drops the marker when the destroy left the state empty (a failed destroy keeps it).
* **Dry runs.** `make -n` still runs a recipe line that contains `$(MAKE)`, which is every `lab-*` line; under
  `make -n` the guard only verifies and never writes a marker.

What to do when it refuses:

| Situation | Do |
|---|---|
| State is another lab's, you meant that lab | Run with that lab's `KEYFACTOR_ENV_FILE`. |
| State is stale (that lab is gone, nothing real left) | Discard it first (`make -C terraform/<demo> clean`, or move `terraform.tfstate*` aside) after checking nothing real is left behind on that lab. A fresh directory is then taken for the current lab. |
| No lab recorded (legacy state) | Check which lab the resources are on (`terraform state list`, `terraform state show`, the Command UI). If it is this lab: `make <demo>-claim-lab KEYFACTOR_ENV_FILE=...` (from `terraform/`) or `make lab-state-claim KEYFACTOR_ENV_FILE=...` (in the demo directory). `claim` also re-owns state recorded for another lab, for when two env files really are one lab. |
| You know what you are doing, once | `HARNESS_ALLOW_LAB_MISMATCH=1 make ...`. Only the value `1` counts. The guard prints a loud warning at every step and leaves the marker as it was; it is not a claim. |

`make harness-state-status KEYFACTOR_ENV_FILE=...` lists what every demo's state belongs to (`ok`, `empty`,
`MISMATCH`, `UNMARKED`, `absent`) and fails when a demo's state may not be used with that lab: run it before a
harness run on a worktree that has been used before. `make -C terraform/<demo> lab-state-scan` shows one demo.
Limits: a lab re-created under the same host and kube context name looks like the same lab (its old IDs are simply
gone, which is the original, harmless case); and only `terraform.tfstate` is read, not `.terraform` or the backup files.

## Commands (run from `terraform/`)

```bash
make PROVIDER_MODE=dev KEYFACTOR_ENV_FILE=~/.env_kfclab_kind certificate_collection_demo-run
make PROVIDER_MODE=dev KEYFACTOR_ENV_FILE=~/.env_kfclab_kind harness-run   # every demo, one compact block each + results table
make KEYFACTOR_ENV_FILE=~/.env_<lab> lab-preflight   # which lab is that env file? checks only, creates nothing
make KEYFACTOR_ENV_FILE=~/.env_<lab> harness-state-status   # which lab does each demo's local state belong to? read-only
make <demo>-claim-lab KEYFACTOR_ENV_FILE=~/.env_<lab>   # record that lab for state you have checked is on it
make harness KEYFACTOR_ENV_FILE=~/.env_<lab>         # legacy verbose harness (streams full output, still logs)
make <demo>-lifecycle                        # unchanged entry point (now: lock + auto-cleanup on failure)
make <demo>-cleanup                          # destroy what this worktree's state still tracks
make harness-test                            # offline tests (no lab, no terraform; no KEYFACTOR_ENV_FILE needed)
make harness-batches                         # which demos may run at the same time, in batches of 3 (no lab needed)
make harness-tighten-perms                   # chmod 600 leftover state/plan/secret files
DRIFT_FAIL=1 make <demo>-run                 # status DRIFT exits 3 (default: reported, exit 0)
```

(Every command that talks to a lab also needs `KEYFACTOR_ENV_FILE`; the short forms below leave it out for brevity.)

`<demo>-run` exit code = the lifecycle's exit code (130/143 if interrupted, 3 for
DRIFT with `DRIFT_FAIL=1`, 4 for INVALID and 5 for a strict drift-check.sh failure, both when the lifecycle itself
exited 0), 6 when the lab preflight failed (see Which lab), 7 when the demo's local Terraform state belongs to another lab
or records none (`LAB_STATE_MISMATCH`, see State belongs to a lab).

## Keeping the machine awake

A laptop that sleeps mid-run freezes it for minutes at a time, and the lab's connections reset when it wakes (one
run saw 48 sleeps; three demos failed on connection resets, and a batch took 4h26m instead of 27 minutes). So
`make harness`, `run.sh` (`<demo>-run`) and every `<demo>-lifecycle` hold

```
caffeinate -i -s -m -w <pid>      # no idle sleep, no system sleep (on AC power), no disk sleep; released when <pid> exits
```

whenever `caffeinate` exists (macOS), for the pid of the run itself, so it cannot outlive it. The outermost entry
point starts it and exports `HARNESS_AWAKE_PID`; everything below shares that one (`inherited`). `<demo>-lifecycle`
goes through `keep-awake.sh`, which `exec`s the lifecycle, so a lifecycle started by hand is covered too.
`HARNESS_NO_CAFFEINATE=1` opts out. A lid closed on battery, or a battery that runs out, still sleeps the machine
(`-s` only holds on AC power), so the run also **records** whether it slept:

| Where | What |
|---|---|
| `summary.json` | `keep_awake` (`mode`: `caffeinate`, `inherited`, `disabled`, `unavailable`, `dry-run`, plus the caffeinate pid) and `system_sleep` (`result`: `none`, `slept` or `unknown`; `events`, `first`, `last`, `reason`) |
| `harness-results.jsonl` | `keep_awake`, `system_sleep`, `system_sleep_events` |
| the printed summary | `keep-awake: caffeinate; system sleep: none during the run`, or `SLEPT N time(s) ... connection resets and timeouts in this log may be the sleep's doing` |
| `make harness` | the same for the whole run, under the results table (`Keep-awake: ...`) |

`sleep-check.sh <start> <end>` counts the `Sleep` and `Clamshell Sleep` events `pmset -g log` has between the two
instants (every entry, 'Maintenance Sleep' after a DarkWake included, so it can exceed the number of separate sleeps). It answers `unknown` where it cannot know (not macOS, no `pmset`, a log with no entries), never `none`.
A run that slept keeps its status: the line is a record, not a verdict. Test seams: `HARNESS_CAFFEINATE`,
`HARNESS_PMSET`, `HARNESS_UNAME`.

## Batches and isolation

`make harness` runs the demos one at a time. To save wall-clock time the demos can be run in parallel batches (three
at a time: one fresh agent or shell per batch, each running its demos side by side). That is only safe for demos that
do not interfere. `isolation.txt` records the ones that do:

| Demo | Rule | Why |
|---|---|---|
| `certificate_pfx_demo` | exclusive | RSA-8192 key generation loads Command for about 6 minutes; command-api goes NotReady for whatever else is running, and a short ingress read timeout cuts the enrollment off with a 504 |
| `ca_schedule_demo` | exclusive | its weekly CA schedule makes every `GET /CertificateAuthority` fail while the CA exists (SDK #185), so any demo that looks up a CA fails |
| `certificate_template_demo`, `template_role_binding_demo` | group `shared-template` | both edit the same lab certificate template (template 6 on the remote lab); a concurrent edit shows up as an inconsistent `allowed_requesters` |

`exclusive` runs alone; demos of one `group` never share a batch. Add a line to `isolation.txt` when a demo starts
to share a lab object or to load Command heavily (the reason is shown in the plan and in the refusal below).

```bash
make -C terraform harness-batches                   # the plan: DEMOS order kept, batches of up to 3 that respect isolation.txt
make -C terraform harness-batches BATCH=4           # just batch 4's demos, on one line (for a script)
make -C terraform harness-batches BATCH_SIZE=2      # smaller batches
make -C terraform harness-batches BATCH_FILL=1      # tighter packing: a later demo may fill an earlier batch's free slot
```

By default the order is strict: demos go into the current batch in turn, and one that does not fit (the batch is
full, or it conflicts with a demo already in it) closes the batch, so nothing runs ahead of a demo that precedes it
in `DEMOS` (cheap, read-mostly demos first, certificate-issuing and K8S-heavy last). That leaves a few short batches
(the plan says why each stopped short); `BATCH_FILL=1` fills them from later in the list and gives fewer batches.
The plan needs no lab. Run the batches one after the other, each batch's demos in parallel
(`( make <demo>-run ... ) &` per demo, each in its own subshell, then `wait`).

`with-lock.sh` enforces the same list: a demo that starts while a conflicting one is running (any worktree or session
on this machine, judged by the other demos' live locks) refuses with exit 75 and a `HARNESS-ISOLATION` message naming
it, instead of failing later with an error that looks like a provider bug. `HARNESS_NO_ISOLATION=1` skips that check
(not the per-demo lock), for example when the two runs are against different labs.

## What `-run` writes

| File | Content |
|---|---|
| `.harness-logs/<demo>-<UTC>.log` | full output (raw: may contain secrets; dir 700, file 600, gitignored) |
| `.harness-logs/<demo>-<UTC>.summary.json` | `kf-harness-summary/v1`, secret-redacted excerpts |
| `harness-results.jsonl` | one compact JSON line per run (gitignored) |
| `harness-results.txt` | `demo,status,detail` CSV, only written by `harness`/`harness-run` (as before) |

Status: `PASS | FAIL | SKIP | DRIFT | INTERRUPTED | AUTH_PREFLIGHT_FAIL`, plus `INVALID` and
`PASS (drift: N attrs)` from `classify-log.sh`, the classifier `make harness-classify-selftest` also runs. The
wrapper's own status is the default; `classify-log.sh` overrides it for the cases below and, for a log that has
`drift-check.sh` verdict lines, for the plan-text `DRIFT` (see Drift):

* `INVALID`: `PROVIDER_MODE=dev` but the log shows terraform installing `keyfactor-pub/keyfactor` from the registry
  (the run did not test this checkout), whatever the exit code. Exit code 4 when the lifecycle itself exited 0.
* `FAIL` when a strict `drift-check.sh` check reported N > 0 attrs (`DRIFT: N attrs ... mode=strict`) although the
  lifecycle exited 0: a strict drift failure is never a PASS. Exit code 5.
* `PASS (drift: N attrs)`: the wrapper found the run clean, but a report-mode `drift-check.sh` check
  (post-import-check) listed N attributes that are neither write-only nor documented known drift.

Known-drift counts from `drift-check.sh` go in the CSV `detail` column.

stdout is about 8 lines on green and at most about 50 on red: header, step list with plan counts,
failing step/phase/exit and the `make` error chain, the error blocks (secret-redacted, 14 lines each,
3 blocks max), cleanup outcome, log path, and `next: sed -n "A,Bp" <log>` for the failing block.

Quiet flags exported to terraform (verified with `terraform <cmd> -help` on 1.17.1; injected via
`TF_CLI_ARGS_<cmd>`, so no makefile edits): `TF_IN_AUTOMATION=1`; `-no-color -input=false` on
init/import/plan/apply/destroy; `-compact-warnings` on plan/apply/destroy; `-no-color` on
validate/show/output. `terraform state rm` accepts none of them.

## Drift

Two mechanisms, chosen per log by `HARNESS_DRIFT_SCRAPE` (default `verdict`):

1. **`drift-check.sh` verdicts (the default for a log that has them).** Every demo's `drift-check` is strict
   (plan JSON, write-only allowlist, referenced known-drift lists) and its `post-import-check` is report-mode;
   both print `DRIFT: N attrs not allowlisted (...)` verdict lines. A log with such lines is judged by them:
   `PASS`, `PASS (drift: N attrs)` (report-mode N > 0), or `FAIL` for a strict N > 0 (never a PASS). Plan text
   also lists the write-only attributes that `drift-check.sh` ignores, so it is not re-judged.
2. **Plan-text scrape.** A log with NO verdict line is judged by scraping its plan text (the rest of this
   section): status `DRIFT`. `HARNESS_DRIFT_SCRAPE=plan-text` applies the scrape to every log, even where
   verdict lines exist (then every demo whose plan text lists write-only attributes shows `DRIFT`, unless its
   `drift-allowlist.txt` covers them).

`drift-check` (and the plan after each update) used to be a plain `terraform plan`, so the lifecycle exits 0
even when the plan shows changes. The parser reads every `terraform plan` step in the log (`Plan: N to
add...` / `No changes.` and the `# addr will be updated in-place` blocks) and reports DRIFT when any
shows changes that are not allowlisted. Plan text, not `-detailed-exitcode`, because make collapses
every failure to exit 2 and 19 recipes would have to change; both agree (`-detailed-exitcode` gives 0/2).

Per-demo allowlist: `terraform/<demo>/drift-allowlist.txt`, one rule per line:

```
# <phase-glob>  <address-glob>               <attr>[,attr...]   # reason (required)
drift-check     keyfactor_pam_provider.demo  param_values       # secret param_value is write-only
```

Rules: only in-place updates can be allowlisted; every changed attribute of a resource must be listed;
a missing reason or a blanket `* * *` rule is rejected (and shown in the summary). Allowlisted drift is
still listed in the summary (`drift_allowed`).

## Isolation

* Dev mode builds into `terraform/.provider-bin` (this worktree only, never `~/go/bin`) in module mode
  (`GOWORK=off GOFLAGS=-mod=readonly`: the versions pinned in go.mod, no vendor/ and no go.work), and
  `terraform/.terraformrc.dev` is generated from that path at make-parse time. The run prints
  `==> Provider binary: <path> (sha256 ...)` and records it in the summary. `PROVIDER_BIN=<dir>` builds into and
  runs against another directory, with its own `<dir>/.terraformrc.dev`.
* Dev mode fails closed: the `terraformrc` target (a prerequisite of `init`, `validate` and every demo's
  `lifecycle`) stops the demo when the provider binary is missing, and `init` fails when terraform installs
  `keyfactor-pub/keyfactor` from the registry or does not report the dev overrides. The run is then also
  classified `INVALID` (see Status).
* `<demo>-lifecycle` takes a per-demo lock shared by all worktrees of the user
  (`~/.cache/kf-terraform-harness/locks`, override `KF_HARNESS_LOCK_DIR`; bypass `HARNESS_NO_LOCK=1`).
  A second run of the same demo from another worktree is refused with exit 75, because they would fight
  over the same lab objects. The same lock refuses a demo that `isolation.txt` says must not run next to one
  that is running (see Batches and isolation).
* `SUFFIX` defaults to `_TF` everywhere, and some demos use FIXED lab names (k8s_orchestrator_demo:
  client_machine `k8s-orchestrator-tf-demo`, stores/secrets `tf-demo-*`; certificate_authority_demo and
  certificate_template_demo import shared lab objects by design). The lock prevents concurrent
  collisions; it cannot prevent a sequential run from another worktree finding leftovers. For
  concurrent work from two worktrees on suffix-aware demos, give each its own suffix:
  `make SUFFIX=_wt2 <demo>-run`. Making k8s_orchestrator_demo suffix-aware needs a `name_suffix`
  variable (default empty, so existing lab names stay) threaded through stores.tf/deployments.tf and its
  GNUmakefile; not done here.

## Failure cleanup

If a demo's lifecycle exits non-zero, `<demo>-lifecycle` runs `<demo>-cleanup` (harness/cleanup.sh)
and still exits with the lifecycle's original code. Terraform state is local to each demo directory, so
`lab-destroy` only touches what this worktree's state tracks (what this demo applied). It is skipped
when state is empty (demos with their own cleanup are usually already empty) and never runs for
certificate_authority_demo / certificate_template_demo (shared objects, `NO_CLEANUP_REASON_*` in
GNUmakefile). The outcome is printed as `HARNESS-CLEANUP: ... state_before=N ran=0|1 destroy_exit=rc
state_after=M` and shown in the summary. An interrupted run is NOT cleaned automatically; run
`make <demo>-cleanup`.

## Files / permissions

`umask 077` is set in `UNSET_BASIC` and `LAB_ENV` (demo-common.mk), so `terraform.tfstate*`,
`tf_state.json` (plaintext sensitive values) and plan files are created owner-only. Terraform keeps the
mode of an existing state file, so `run.sh` also chmods leftovers after each run.

## Offline tests

`make harness-test` (about 530 checks). Fixtures: `fixtures/green.log`, `fixtures/red.log` are real
recorded runs (sanitized); `fixtures/drift.log`, `fixtures/secrets.log` and the two `fixtures/kubeconfig-*.yaml`
are synthetic and say so on line 1. The lab-targeting cases (no default lab, same-lab check, lookups by name,
refusal to start on a missing, mixed or unreachable lab) inject the resolver, kubectl, the Command API, the HealthCheck
and version lookups (`LABPF_RESOLVER`, `LABPF_KUBECTL`, `LABRES_FETCH`, `LABPF_HEALTHCHECK`, `LABPF_VERSION_FETCH`); the
keep-awake and sleep-record cases inject caffeinate, pmset and uname (`HARNESS_CAFFEINATE`, `HARNESS_PMSET`,
`HARNESS_UNAME`), and `lab-update`'s owner-role fallback runs against a fake `make`; the real kubectl is also run against the fixture kubeconfigs
when it is installed (the run prints `SKIP` otherwise). The state-to-lab guard cases (match, mismatch, unmarked legacy state, empty state, the override, claim, release, dry runs) run `state-lab-guard.sh` directly and through a scratch copy of `terraform/` with a fake `terraform` on `PATH`. The parser is `parse-log.pl` (perl, core modules only, because it is a line state machine);
everything else is bash + jq.
