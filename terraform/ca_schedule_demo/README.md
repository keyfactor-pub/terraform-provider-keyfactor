# ca_schedule_demo

`keyfactor_certificate_authority` CA-schedule lifecycle validation: Interval
schedule updates, out-of-band preservation of an undeclared schedule across an
unrelated update (Interval, Daily, Weekly and Monthly shapes, which the provider
reads as null and must send back unchanged because Command's PUT replaces the
whole CA), the plan warning that Command holds a schedule Terraform does not
manage, a declared interval replacing a schedule of another kind (with a
warning), and the first apply after an import preserving the schedules.

Creates a brand-new, deliberately unreachable CA (`force_save = true`)
instead of touching any of the lab's real CA connections; see `main.tf`'s
header comment for the full design rationale, and `GNUmakefile`'s header for
the exact step-by-step variant walk.

## What it covers

- `keyfactor_certificate_authority`: Interval schedule in-place update,
  out-of-band Interval-shaped schedule preservation across an unrelated
  update, import round-trip, CA deletion when the CA carries an active
  schedule (fix #194: no more OAuth/Client-Certificate auth field mixing on
  the clear-schedules-before-delete fallback).
- Schedules the provider does not model (steps 4-8). The provider manages
  Interval schedules only, so a Daily, Weekly or Monthly schedule reads as
  null; Command's PUT replaces the whole CA, so the provider must send such a
  schedule back unchanged on every update (it reads the CA again just before
  the PUT) or Command clears it. Each of steps 4, 5 and 6 seeds one kind
  out-of-band, checks that `terraform plan` reads it and warns that Terraform
  does not manage it, applies an unrelated change and checks that the schedule
  survived. Step 7 checks the other direction: a declared
  `full_scan_interval_minutes` replaces a Daily FullScan (with a warning).
  Step 8 checks that the first apply after an import preserves them. A FAIL
  in steps 4-8 is a regression (before the fix every one of them wiped the
  schedule; a Weekly schedule used to crash every `terraform` command that
  read the CA, SDK issue #185, fixed in the SDK).

## Known lab constraint

Some Command instances reject `PUT /CertificateAuthority` (Update) for any
HTTPS CA lacking an Authentication Certificate, even under `forceSave=true`.
`authcert.pfx` is a throwaway self-signed cert generated solely to satisfy
this: never used for real authentication, never committed (gitignored).
Not yet confirmed whether kfclab's Command has the same requirement.

## Variables

See `variables.tf`: `suffix`, `host_name`, `full_scan_interval_minutes`,
`incremental_scan_interval_minutes`, `monitor_thresholds`,
`auth_certificate_password`.

## Running

```sh
make build
make authcert   # generate throwaway authcert.pfx (one-time, gitignored)
make init
make lifecycle
```
