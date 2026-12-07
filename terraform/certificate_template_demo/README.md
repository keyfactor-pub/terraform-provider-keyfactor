# certificate_template_demo

Import + update demo for `keyfactor_certificate_template`. Templates cannot
be created via the Command API; this resource is always **imported**, never
created.

## What it covers

- `data.keyfactor_certificate_template` lookup
- `keyfactor_certificate_template` import + `friendly_name` update, then a restore of the
  original value (verified through the Command API)

## Known lab constraint

Some Command instances reject **any** template update with:

```
Error updating template in Keyfactor: 'Policies' cannot be empty
```

This looks like a genuine SDK/Command-API-version gap (`keyfactor-go-client/v3`'s
`UpdateTemplateArg` has no `Policies` field at all). `make lab-update` reports
this as a clear `FAIL`, not a harness crash; surfacing it is the point of
this demo on labs with the gap.

## Variables

| Variable | Default | Description |
|---|---|---|
| `template_short_name` | `AnyCA_lab-role` | Template to import. The Makefile looks it up by this name (`TEMPLATE_SHORT_NAME`) and imports the ID it finds; no baked-in ID. |
| `friendly_name_override` | `null` | friendly_name to set. Unset (`null`) leaves `friendly_name` **unmanaged**: it is not planned or changed, so a plain `terraform apply` never renames the shared template. An explicit `""` is a real value and sets it empty. `lab-update` sets a new name, then restores the original. |

## Shared template: `lab-update` changes it and puts it back

The template (`AnyCA_lab-role` by default) is shared lab state, so `make lab-update`:

1. imports the template if it is not in state;
2. reads the template's current `FriendlyName` from the Command API and writes it to
   `.orig_friendly_name.tfvars.json` (gitignored). An existing file means an earlier run did not
   restore the template, so this step fails instead of capturing the already-changed name;
3. applies a new `friendly_name` (a failure here is the known provider gap, see above);
4. **always** restores the captured value, even when step 3 failed, through
   `-var-file=.orig_friendly_name.tfvars.json`, then reads `FriendlyName` back from the API and fails
   if it differs from the captured value. The original can be empty; an empty `friendly_name_override`
   is a real value, not "unset". On success the capture file is removed.

If a run is interrupted or the restore fails, run `make lab-restore-friendly-name` to retry it from the
capture file. A restore the lab will not accept (for example Command refusing to clear the name back to
empty) fails loudly with the API's current value; it is never reported as a success.

## Running

```sh
make build
make init
make lab-import-existing KEYFACTOR_ENV_FILE=~/.env_<lab>   # no default lab; the template ID is looked up by name
make lab-update
```
