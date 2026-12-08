terraform {
  required_providers {
    keyfactor = {
      source  = "keyfactor-pub/keyfactor"
      version = "~> 2.9"
    }
  }
}

provider "keyfactor" {}

# ---------------------------------------------------------------------------
# keyfactor_certificate_template import + update demo.
#
# Templates cannot be CREATED via the Command API -- this resource must be
# imported by integer ID (`make lab-import-existing`, or `terraform import
# keyfactor_certificate_template.demo <id>`) against an existing template.
# This demo targets the "AnyCA_lab-role" template by default (TEMPLATE_SHORT_NAME), which the
# Makefile looks up BY NAME on the lab it runs against and imports by the ID it finds there.
#
# KNOWN LAB CONSTRAINT: some Command instances reject ANY template update
# with "Error updating template in Keyfactor: 'Policies' cannot be empty" --
# keyfactor-go-client/v3's UpdateTemplateArg has no `Policies` field at all,
# so this looks like a genuine SDK/Command-API-version gap (Command now
# requires a field the SDK's request model doesn't send), not a config
# mistake in this demo. See terraform/template_role_binding_demo/main.tf for
# the same constraint noted independently.
#
# ISSUE #195 STATUS (verified live against kfclab, 2026-08-08, with a locally
# built fix/harness-bugs provider -- fix commit 24fb266): the "0xA011000F:
# Enrollment Pattern needs to have at least one associated role" 400 this
# section used to describe is FIXED -- Update() now does a fresh GET and
# preserves the template's real AllowedRequesters whenever allowed_requesters
# is left undeclared in config (preserveAllowedRequesters,
# resource_keyfactor_certificate_template.go), so the PUT itself no longer
# clears it. Confirmed server-side (raw GET after apply): the template's real
# AllowedRequesters/KeyRetention/FriendlyName all land correctly.
#
# NEW GAP found by that same verification: `make lab-update` still FAILS --
# now with "Provider produced inconsistent result after apply" on THREE
# attributes (display_name, allowed_requesters, key_retention) whenever
# allowed_requesters is left undeclared. Root cause: allowed_requesters is
# Optional but NOT Computed (no UseStateForUnknown), so the framework's
# plan/apply consistency check requires the post-apply value to exactly equal
# the planned value (null, since it's undeclared) for this attribute --
# preserveAllowedRequesters intentionally returns the REAL non-null value
# instead, which the framework correctly flags as invalid for a non-Computed
# attribute. The fix corrected the underlying data-loss bug but did not
# change allowed_requesters (or the fields it seems to drag along,
# display_name/key_retention) to Computed+UseStateForUnknown, which is what
# the framework requires to let a provider return a value other than what
# was planned. Filed for follow-up; not yet fixed as of fix/harness-bugs
# commit 2ffd63c.
#
# This demo exists specifically to SURFACE these failures clearly (a FAIL on
# `make lab-update`, not a crash) rather than to guarantee updates work here.
# If the lab's Command instance does NOT have the gap above, `make lab-update`
# passes normally.
# ---------------------------------------------------------------------------
data "keyfactor_certificate_template" "demo" {
  identifier = var.template_short_name
}

resource "keyfactor_certificate_template" "demo" {
  # Populated by `terraform import` -- see GNUmakefile's lab-import-existing.
  # friendly_name is the one field this demo mutates to exercise Update();
  # see variables.tf's friendly_name_override.
  #
  # null (the default) leaves friendly_name UNMANAGED. The attribute is Optional+Computed with
  # UseStateForUnknown (keyfactor/resource_keyfactor_certificate_template.go:359-365), so an unset value
  # plans as the current state value: no diff, and nothing in the plan wants to rename the template.
  # When another attribute does force an Update, Update() reads the template fresh first and
  # preserveUndeclaredTemplateFields fills a null/unknown friendly_name from that read
  # (resource_keyfactor_certificate_template.go:1599, :1306-1308) before buildTemplateUpdateRequest
  # builds the PUT (:1040-1048), so the server's own value goes back unchanged. A plain
  # `terraform apply` therefore never renames the SHARED lab template.
  #
  # An earlier version defaulted this to the data source's display_name. For a template whose
  # friendly_name is empty display_name is "AnyCA (lab-role)", so the final drift-check wanted
  # friendly_name "" -> "AnyCA (lab-role)" and a plain apply would have renamed the template. Only an
  # explicit override changes it now; an empty string is valid, hence null (not "") means unset.
  # lab-update sets a new name through the override, then restores the original (possibly "") through
  # the override too; see GNUmakefile's lab-update.
  friendly_name = var.friendly_name_override
}

output "template_id" {
  description = "Integer ID of the imported certificate template."
  value       = data.keyfactor_certificate_template.demo.id
}

output "template_display_name" {
  description = "Current display name of the template, as read via the data source."
  value       = data.keyfactor_certificate_template.demo.display_name
}

output "resource_friendly_name" {
  description = "friendly_name currently in Terraform state for the managed resource."
  value       = keyfactor_certificate_template.demo.friendly_name
}
