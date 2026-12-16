variable "template_name" {
  type        = string
  default     = "AnyCA_lab-role"
  description = "Common name, display name, or integer ID of an existing certificate template to associate the demo enrollment pattern with. Defaults to the kfclab lab's AnyCA_lab-role template."
}

variable "suffix" {
  type        = string
  default     = "_TF"
  description = "Suffix appended to the enrollment pattern name to avoid conflicts with other lab resources."
}

variable "description_override" {
  type        = string
  default     = ""
  description = "Override for the enrollment pattern description during lab-update testing."
}

# ---------------------------------------------------------------------------
# Driver-attribute variables (full-review Phase 1 required tests, item 3):
# lab-update exercises these to actually CHANGE the role binding,
# certificate_authority_ids, and policies.default_certificate_owner_role_id
# in place -- the exact update paths findings F2/F4 fixed. Both roles and
# both CAs referenced below already exist in kfclab by default.
#
# force_template_default is deliberately NOT exercised by this demo (see
# main.tf's comment on the resource block): it is validated instead by the
# dedicated TestUnitKeyfactorEnrollmentPatternResource_MirrorFieldsFollowDriverOnUpdate
# Go test (resource_keyfactor_enrollment_pattern_mirror_fix_unit_test.go),
# which can safely undo the shared-lab-fixture side effect
# force_template_default = true causes (stealing TemplateDefault status
# from whichever pattern currently holds it for the template) via an
# out-of-band restore call after asserting the fix. A Makefile-driven
# terraform lifecycle has no equivalent safe place to do that: if this
# demo's own pattern became the template's default, its own `destroy` step
# would fail outright (Command refuses to delete a default pattern while
# other patterns exist for the same template) and would leave kfclab's
# shared "Lab - ..." seed pattern un-defaulted for every other demo/test
# that assumes it still holds that status.
# ---------------------------------------------------------------------------

variable "associated_role_name" {
  type        = string
  default     = "InstanceAdmin"
  description = "Security role name set as the bootstrap entry in associated_role_names on the keyfactor_enrollment_pattern resource (lifecycle.ignore_changes means this is only applied on create). Must be a role that already exists in Keyfactor Command."
}

variable "binding_role_name" {
  type        = string
  default     = "Administrator"
  description = "Security role name for keyfactor_enrollment_pattern_role_binding. This is the second role, managed additively via the binding resource. lab-update switches the binding to the demo's own spare role instead (binding_use_spare_role) to exercise role membership management through the binding resource."
}

variable "binding_use_spare_role" {
  type        = bool
  default     = false
  description = "When true, keyfactor_enrollment_pattern_role_binding.demo binds the demo's own keyfactor_role.spare instead of binding_role_name. lab-update sets it to exercise the binding's in-place role change, then reverts it."
}

variable "owner_role_name" {
  type        = string
  default     = "Administrator"
  description = "Security role name for policies.default_certificate_owner_role_id. Must be a role Command lets own certificates: InstanceAdmin cannot on Command 26 (0xA011000F Role has Certificate Ownership disabled), and the API has no field that says which roles can, so the built-in Administrator role is the default (see the OWNER_ROLE comment in GNUmakefile). Changed during lab-update to exercise the policies.default_certificate_owner_role_name mirror follow-the-driver fix (full-review finding F4)."
}

variable "ca_name" {
  type        = string
  default     = "OpenBao PKI"
  description = "Certificate authority logical name for certificate_authority_ids. Changed during lab-update to exercise the certificate_authorities mirror follow-the-driver fix (full-review finding F2)."
}

# ---------------------------------------------------------------------------
# PR #219 finding #4 scenario (see GNUmakefile's lab-ignore-changes-race).
# When true, a SECOND role_binding is created for the demo's own spare role
# (keyfactor_role.spare, created by this configuration). Default false (no
# second binding) leaves the rest of the lifecycle unchanged.
# ---------------------------------------------------------------------------
variable "second_binding_use_spare_role" {
  type        = bool
  default     = false
  description = "When true, a second keyfactor_enrollment_pattern_role_binding binds the demo's own keyfactor_role.spare to the pattern. False disables the second binding."
}
