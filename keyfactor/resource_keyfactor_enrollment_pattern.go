package keyfactor

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	v1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// ---------------------------------------------------------------------------
// Schema helpers
// ---------------------------------------------------------------------------

// enrollmentPatternAlgorithmSchema returns the schema for a single entry of
// policies.primary_key_algorithms / policies.alternative_key_algorithms. This
// shape (name-keyed list of {name, bit_lengths, curves}) is deliberately kept
// identical to what data_source_keyfactor_enrollment_pattern.go exposes for
// the same server field -- the SDK v25 EnrollmentPatternsEnrollmentPattern-
// PolicyResponse/-Request already return/accept PrimaryKeyAlgorithms and
// AlternativeKeyAlgorithms as a flat []AlgorithmData{Name,BitLengths,Curves}
// list (unlike the pre-v25 per-algorithm-type KeyInfo{RSA,ECDSA,Ed448,
// Ed25519} shape templatePolicySchema's key_info still models), so no
// conversion between a fixed struct and a name-keyed list is needed here.
func enrollmentPatternAlgorithmSchema() map[string]tfsdk.Attribute {
	return map[string]tfsdk.Attribute{
		"name": {
			Type:        types.StringType,
			Required:    true,
			Description: "Algorithm name, e.g. RSA, ECDSA, Ed448, Ed25519.",
		},
		"bit_lengths": {
			Type:          types.ListType{ElemType: types.Int64Type},
			Optional:      true,
			Computed:      true,
			Description:   "Allowed key bit lengths for this algorithm.",
			PlanModifiers: []tfsdk.AttributePlanModifier{algorithmEntryStateModifier},
		},
		"curves": {
			Type:          types.ListType{ElemType: types.StringType},
			Optional:      true,
			Computed:      true,
			Description:   "Allowed curves for this algorithm, as curve OIDs, for example `1.2.840.10045.3.1.7` for P-256. Command returns curves as OIDs, and the provider sends and reads the values unchanged (it does not convert curve names).",
			PlanModifiers: []tfsdk.AttributePlanModifier{algorithmEntryStateModifier},
		},
	}
}

// enrollmentPatternPolicySchema mirrors the "policies" object exposed by
// data_source_keyfactor_enrollment_pattern.go, with individually
// Optional+Computed subfields (rather than the data source's single flat
// Computed ObjectType) so this resource can actually write policy settings.
func enrollmentPatternPolicySchema() map[string]tfsdk.Attribute {
	return map[string]tfsdk.Attribute{
		"allow_key_reuse": {
			Type:          types.BoolType,
			Optional:      true,
			Computed:      true,
			Description:   "Whether certificate key reuse is allowed.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"allow_wildcards": {
			Type:          types.BoolType,
			Optional:      true,
			Computed:      true,
			Description:   "Whether wildcard SANs are allowed.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"rfc_enforcement": {
			Type:          types.BoolType,
			Optional:      true,
			Computed:      true,
			Description:   "Whether RFC 2818 compliance (require DNS SAN) should be enforced.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"certificate_owner_role": {
			Type:          types.Int64Type,
			Optional:      true,
			Computed:      true,
			Description:   "Certificate owner role: 0=None, 1=Requester, 2=Specified.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"default_certificate_owner_role_id": {
			Type:          types.Int64Type,
			Optional:      true,
			Computed:      true,
			Description:   "ID of the security role that should be set as the owner of the cert during import of new certificates.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"default_certificate_owner_role_name": {
			Type:        types.StringType,
			Computed:    true,
			Description: "Name of the security role that should be set as the owner of the cert during import of new certificates. Read-only, derived from default_certificate_owner_role_id.",
			// followsDriverModifier, not
			// tfsdk.UseStateForUnknown(): this mirror must NOT be pinned
			// to its stale, pre-update-resolved name when
			// default_certificate_owner_role_id itself is changing this
			// apply, since the PUT response resolves the name for the NEW
			// id differently -- pinning the old name causes "Provider
			// produced inconsistent result after apply" once Update()'s
			// response-derived name lands in the final state. See
			// followsDriverModifier's doc comment. The driver path is
			// relative to this nested attribute's own parent object
			// (policies), matching how a sibling attribute within the
			// same nested object is referenced.
			PlanModifiers: []tfsdk.AttributePlanModifier{
				followsDriverModifier[types.Int64]{
					driverPath:  path.Root("policies").AtName("default_certificate_owner_role_id"),
					description: "Uses the prior state value unless policies.default_certificate_owner_role_id is changing this apply, in which case this attribute is left unknown so it can be recomputed from the server's response.",
				},
			},
		},
		"default_certificate_owner_override": {
			Type:          types.BoolType,
			Optional:      true,
			Computed:      true,
			Description:   "Whether the given default_certificate_owner_role_id/name override the global setting.",
			PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
		},
		"primary_key_algorithms": {
			Optional:      true,
			Computed:      true,
			Description:   "Primary (required) key algorithm constraints for enrollment.",
			PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			Attributes:    tfsdk.ListNestedAttributes(enrollmentPatternAlgorithmSchema()),
		},
		"alternative_key_algorithms": {
			Optional:      true,
			Computed:      true,
			Description:   "Alternative (optional) key algorithm constraints for enrollment.",
			PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			Attributes:    tfsdk.ListNestedAttributes(enrollmentPatternAlgorithmSchema()),
		},
	}
}

// ---------------------------------------------------------------------------
// Resource type
// ---------------------------------------------------------------------------

type resourceEnrollmentPatternType struct{}

func (r resourceEnrollmentPatternType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		MarkdownDescription: `
Manages a Keyfactor Command enrollment pattern using the "/EnrollmentPatterns" API.

Enrollment patterns provide a flexible way to streamline certificate enrollment by defining default values, policies, and access configurations for specific certificate templates and certificate authorities. This functionality helps reduce duplication of templates at the CA level while meeting diverse business requirements.

~> **Important:** Enrollment Patterns are only available in Keyfactor Command v25.0+

~> **Note:** ` + "`associated_role_names`/`certificate_authority_ids`" + ` are modeled as Terraform sets, not lists: Keyfactor Command expands them server-side into ` + "`associated_roles`/`certificate_authorities`" + ` rather than echoing back the flat name/ID list that was submitted, and does not guarantee that expansion preserves submission order. A set's equality is membership-based, not order-based, so the provider safely re-derives both attributes from that expansion on every refresh -- meaning changes made directly in Command (e.g. via the UI, outside Terraform) are detected as drift on the next ` + "`terraform plan`" + ` -- without risking a spurious reordering diff.

~> **Role management:** ` + "`associated_role_names`" + ` is **authoritative** — when you declare and change it, the new value replaces the entire role list. When it is undeclared, unchanged, or listed in ` + "`lifecycle { ignore_changes }`" + `, an update re-reads the pattern's current roles from Command immediately before the update and sends those unchanged, so role changes made by ` + "`keyfactor_enrollment_pattern_role_binding`" + ` resources in the same apply are not undone (a very narrow window between that read and the update remains). Use it when Terraform owns this pattern's role membership. For shared patterns where other teams also manage roles, use ` + "`keyfactor_enrollment_pattern_role_binding`" + ` (non-authoritative, additive). Never mix both on the same pattern; see the [RBAC guide](../guides/rbac_collection_scoped_access.md) for the full pattern.

~> **Destroy:** destroying this resource deletes the pattern with Command's ` + "`force`" + ` option, so it is removed even if certificates still reference it. Without ` + "`force`" + ` Command refuses to delete a pattern that is associated with certificates. Per the Command documentation, certificates associated with the pattern are updated to remove the association, and requests pending at the CA, or enrollment workflows suspended, when the pattern is deleted complete without being associated with any pattern. Command does not allow deleting the default enrollment pattern of a template that has more than one pattern; make another pattern the default first.

For full information on enrollment patterns view the [product documentation](https://software.keyfactor.com/Core-OnPrem/v25.3/Content/ReferenceGuide/Enrollment-Pattern-Operations.htm?Highlight=enrollment%20pattern)
`,
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:          types.Int64Type,
				Computed:      true,
				Description:   "The server-assigned ID of the enrollment pattern.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"name": {
				Type:        types.StringType,
				Required:    true,
				Description: "The reference name of the enrollment pattern.",
			},
			"description": {
				Type:          types.StringType,
				Optional:      true,
				Computed:      true,
				Description:   "A description of the enrollment pattern.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},

			"template_id": {
				Type:          types.Int64Type,
				Required:      true,
				Description:   "The ID of the certificate template this enrollment pattern is associated with. Immutable: changing this value forces recreation of the enrollment pattern.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			// template/associated_roles/certificate_authorities are read-only
			// objects Command expands from their input ("driver") attributes
			// template_id / associated_role_names / certificate_authority_ids,
			// so they are Computed-only. Each uses followsDriverModifier: with
			// no prior state (create, or the create half of a replace) it
			// leaves the framework's Unknown in place, so the object plans as
			// "(known after apply)" and Create()'s response-derived value is
			// consistent with the plan. On update it carries the prior state
			// forward unless the driver changes.
			//
			// History: these were once Computed-only with useStateOrNullModifier
			// and failed live with "was null, but now <object>"; Optional was
			// added as a workaround. Optional does not change how they plan.
			// On a create the framework passes a nil AttributeState, so no
			// modifier touches the Unknown. The null comes from
			// useStateOrNullModifier when a resource that already has state
			// holds a null object (for example after an earlier failed or
			// partial apply): the modifier copies that null into the plan,
			// and Update() writes the object Command returns. followsDriverModifier
			// leaves the plan Unknown when the prior value is null. See
			// resource_keyfactor_enrollment_pattern_readonly_objects_unit_test.go.
			"template": {
				Computed:    true,
				Description: "Read-only. The certificate template Command reports for the enrollment pattern, refreshed from Command on every read. Set it with `template_id`.",
				PlanModifiers: []tfsdk.AttributePlanModifier{
					followsDriverModifier[types.Int64]{
						driverPath:  path.Root("template_id"),
						description: "Uses the prior state value unless template_id is changing this apply, in which case this attribute is left unknown so it can be recomputed from the server's response.",
					},
				},
				Attributes: tfsdk.SingleNestedAttributes(
					map[string]tfsdk.Attribute{
						"id":                   {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the certificate template."},
						"template_name":        {Type: types.StringType, Computed: true, Description: "Display name of the certificate template as defined in the CA (Command's `TemplateName`)."},
						"common_name":          {Type: types.StringType, Computed: true, Description: "Short name (common name) of the certificate template as defined in the CA (Command's `CommonName`)."},
						"configuration_tenant": {Type: types.StringType, Computed: true, Description: "Configuration tenant of the certificate template."},
						"requires_approval":    {Type: types.BoolType, Computed: true, Description: "Whether certificate requests for the template require approval."},
						"friendly_name":        {Type: types.StringType, Computed: true, Description: "Friendly name of the certificate template."},
					},
				),
			},

			"template_default": {
				Type:     types.BoolType,
				Optional: true,
				Computed: true,
				Description: "Whether this enrollment pattern is the default pattern for the associated template. A certificate template can have only one default enrollment pattern, which is required for the template to be used for enrollment. If no other enrollment pattern for the template exists or is marked as default, this option is automatically enabled when a new pattern is created. " +
					"Note: if this is the very first enrollment pattern created for its template, Command may automatically mark it as the default regardless of an explicit `template_default = false` here; this provider cannot detect that case ahead of time, so declaring `template_default = false` for what may turn out to be a template's first pattern carries a risk of \"Provider produced inconsistent result after apply\". Leaving this attribute undeclared avoids the risk entirely.",
				// templateDefaultFollowsForceModifier, not plain
				// tfsdk.UseStateForUnknown(): verified live
				// against kfclab that Command's PUT/POST body value for
				// TemplateDefault takes precedence over the
				// forceTemplateDefault query param (Case A) -- declaring
				// ONLY force_template_default = true, with template_default
				// left undeclared (pinned to its prior, non-default state
				// value), sends body TemplateDefault=false alongside
				// forceTemplateDefault=true and is a confirmed silent no-op.
				// Create()/Update() now force plan.TemplateDefault to true
				// whenever force_template_default is genuinely true, so this
				// attribute's plan must resolve to that same known `true`
				// value in that same case, or the pinned prior-state plan
				// disagrees with the forced-true response.
				PlanModifiers: []tfsdk.AttributePlanModifier{templateDefaultFollowsForceModifier{}},
			},
			"use_ad_permissions": {
				Type:          types.BoolType,
				Optional:      true,
				Computed:      true,
				Description:   "Whether Active Directory permissions should be used for certificate enrollment authorization (true) or whether Keyfactor Command security roles should be used (false). If false, at least one value must be provided for associated_role_names.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},

			"associated_role_names": {
				Type:          types.SetType{ElemType: types.StringType},
				Optional:      true,
				Computed:      true,
				Description:   "Names of the security roles associated with the enrollment pattern. Only users holding one of these roles will be able to use the enrollment pattern if use_ad_permissions is false. Modeled as a set (not a list): Command's create/update/GetById responses only ever echo this back as the expanded associated_roles objects, never as a flat name list, and don't guarantee that expansion preserves submission order -- a set's membership-based equality means this attribute is safely re-derived from associated_roles on every refresh (detecting drift from changes made outside Terraform) without risking a spurious reordering diff.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			// Computed-only -- see the comment on "template" above.
			"associated_roles": {
				Computed:    true,
				Description: "Read-only. The security roles (ID and name) Command reports for the enrollment pattern, refreshed from Command on every read. Set them with `associated_role_names` (or manage them with `keyfactor_enrollment_pattern_role_binding`).",
				// followsDriverModifier, not
				// tfsdk.UseStateForUnknown(): this mirror must NOT be pinned
				// to its stale prior membership when associated_role_names
				// itself is changing this apply, or Update()'s genuinely
				// new membership in the final state disagrees with that
				// pinned plan value -- "Provider produced inconsistent
				// result after apply" on this resource's primary update
				// path. See followsDriverModifier's doc comment. T is
				// types.Set (not types.List) because that's the type of
				// the driver attribute (associated_role_names) itself --
				// this mirror attribute stays a List of {id, name} objects.
				PlanModifiers: []tfsdk.AttributePlanModifier{
					followsDriverModifier[types.Set]{
						driverPath:  path.Root("associated_role_names"),
						description: "Uses the prior state value unless associated_role_names is changing this apply, in which case this attribute is left unknown so it can be recomputed from the server's response.",
					},
				},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"id":   {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the security role."},
						"name": {Type: types.StringType, Computed: true, Description: "Name of the security role."},
					},
				),
			},

			"certificate_authority_ids": {
				Type:          types.SetType{ElemType: types.Int64Type},
				Optional:      true,
				Computed:      true,
				Description:   "IDs of the certificate authorities to which the enrollment pattern is restricted, if applicable (see restrict_cas). Modeled as a set (not a list) because Command doesn't guarantee the order it returns them in; the value is re-derived from certificate_authorities on every refresh, so out-of-band changes may show up as drift.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			// Computed-only -- see the comment on "template" above.
			"certificate_authorities": {
				Computed:    true,
				Description: "Read-only. The certificate authorities Command reports the enrollment pattern is restricted to, refreshed from Command on every read. Set them with `certificate_authority_ids` (with `restrict_cas = true`).",
				// followsDriverModifier -- see
				// the identical rationale on associated_roles above,
				// mirrored here for certificate_authority_ids. T is
				// types.Set for the same reason as associated_roles above.
				PlanModifiers: []tfsdk.AttributePlanModifier{
					followsDriverModifier[types.Set]{
						driverPath:  path.Root("certificate_authority_ids"),
						description: "Uses the prior state value unless certificate_authority_ids is changing this apply, in which case this attribute is left unknown so it can be recomputed from the server's response.",
					},
				},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"id":                   {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the certificate authority."},
						"logical_name":         {Type: types.StringType, Computed: true, Description: "Logical name of the certificate authority."},
						"host_name":            {Type: types.StringType, Computed: true, Description: "Host name of the certificate authority."},
						"configuration_tenant": {Type: types.StringType, Computed: true, Description: "Configuration tenant of the certificate authority."},
					},
				),
			},

			"allowed_enrollment_types": {
				Type:          types.Int64Type,
				Optional:      true,
				Computed:      true,
				Description:   "Bitmask of enrollment types allowed for the enrollment pattern: 1=PFX enrollment, 2=CSR enrollment, 4=CSR generation. Add the values to combine them (0=none, 3=PFX and CSR enrollment, 7=all three).",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},

			"regexes": {
				Optional:      true,
				Computed:      true,
				Description:   "Regular expressions specific to this enrollment pattern, used to validate subject data. Regular expressions defined here take precedence over system-wide regular expressions.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"subject_part": {Type: types.StringType, Required: true, Description: "Subject part the regex applies to (for example `CN`, `O`, `OU`, `L`, `ST`, `C` or `E`)."},
						"regex": {
							Description: "Regular expression that the value of the subject part must match.",
							Type:        types.StringType,
							Required:    true,
						},
						"error": {
							Description:   "Error message shown when the value does not match the regex.",
							Type:          types.StringType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{regexEntryStateModifier},
						},
						"case_sensitive": {
							Description:   "Whether the regex match is case sensitive.",
							Type:          types.BoolType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{regexEntryStateModifier},
						},
					},
				),
			},
			"metadata_fields": {
				Optional:      true,
				Computed:      true,
				Description:   "Metadata field settings specific to this enrollment pattern. These take precedence over global-level metadata field settings.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"metadata_id": {Type: types.Int64Type, Required: true, Description: "ID of the metadata field definition."},
						"default_value": {
							Description:   "Default value for the metadata field.",
							Type:          types.StringType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{metadataFieldEntryStateModifier},
						},
						"validation": {
							Description:   "Regular expression used to validate values of the metadata field.",
							Type:          types.StringType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{metadataFieldEntryStateModifier},
						},
						"enrollment": {
							Type:          types.Int64Type,
							Optional:      true,
							Computed:      true,
							Description:   "Enrollment requirement: 0=None, 1=Optional, 2=Required.",
							PlanModifiers: []tfsdk.AttributePlanModifier{metadataFieldEntryStateModifier},
						},
						"message": {
							Description:   "Message shown when a value fails the validation regex.",
							Type:          types.StringType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{metadataFieldEntryStateModifier},
						},
						"case_sensitive": {
							Description:   "Whether the validation regex is case sensitive.",
							Type:          types.BoolType,
							Optional:      true,
							Computed:      true,
							PlanModifiers: []tfsdk.AttributePlanModifier{metadataFieldEntryStateModifier},
						},
					},
				),
			},

			"restrict_cas": {
				Type:          types.BoolType,
				Optional:      true,
				Computed:      true,
				Description:   "Whether the enrollment pattern should be restricted to the certificate authorities listed in certificate_authority_ids. If true, at least one CA must be configured.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},

			"policies": {
				Optional:      true,
				Computed:      true,
				Description:   "Individual policy settings for the enrollment pattern. Policies defined here take precedence over system-wide policies. Keyfactor Command requires a Policies object on every create and update. On create, an undeclared `policies` attribute is sent as an empty policy object (and an undeclared nested attribute is left out), so server-side defaults apply. On update, anything left undeclared keeps the value Command currently has, so removing `policies` (or a nested attribute) from the configuration does not clear it.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
				Attributes:    tfsdk.SingleNestedAttributes(enrollmentPatternPolicySchema()),
			},

			"defaults": {
				Optional:      true,
				Computed:      true,
				Description:   "Default subject values specific to this enrollment pattern. These take precedence over system-wide default subject settings.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"subject_part": {Type: types.StringType, Required: true, Description: "Subject part the default value applies to (for example `CN`, `O`, `OU`, `L`, `ST`, `C` or `E`)."},
						"value":        {Type: types.StringType, Required: true, Description: "Default value for the subject part."},
					},
				),
			},
			"enrollment_fields": {
				Optional:      true,
				Computed:      true,
				Description:   "Custom enrollment fields for CSR/PFX enrollment specific to this enrollment pattern. These are not metadata fields; they are passed through to the CA.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
				Attributes: tfsdk.ListNestedAttributes(
					map[string]tfsdk.Attribute{
						"name":      {Type: types.StringType, Required: true, Description: "Name of the custom enrollment field."},
						"data_type": {Type: types.Int64Type, Required: true, Description: "1=String, 2=MultiValue."},
						"options":   {Type: types.ListType{ElemType: types.StringType}, Optional: true, Description: "Allowed values for the field when it is a multiple-choice field."},
					},
				),
			},

			"force_template_default": {
				Type: types.BoolType,
				// Optional-only (NOT Computed, no plan modifier) --
				// see the full doc comment above Create()'s
				// force_template_default handling for why: this is a
				// write-only, one-shot directive, and a plain
				// Optional attribute's planned value is always exactly
				// the declared config value, which is also exactly
				// what every CRUD path below now writes into the
				// final state (see Create()/Update()'s
				// `newState.ForceTemplateDefault = plan.ForceTemplateDefault`
				// and Read()'s state-preserving assignment) -- so the
				// planned and applied values can never disagree,
				// without needing to plan Unknown at all.
				Optional:    true,
				Description: "Write-only directive: when true, forces this pattern to become the template's default even if another pattern currently holds that status. Not persisted server-side. To un-set the directive, leave this attribute undeclared on a later apply.",
			},
		},
	}, nil
}

func (r resourceEnrollmentPatternType) NewResource(_ context.Context, p tfsdk.Provider) (
	tfsdk.Resource,
	diag.Diagnostics,
) {
	return resourceEnrollmentPattern{p: *(p.(*provider))}, nil
}

// ---------------------------------------------------------------------------
// State model
// ---------------------------------------------------------------------------

type resourceEnrollmentPattern struct {
	p provider
}

type EnrollmentPatternResourceTemplate struct {
	Id                  types.Int64  `tfsdk:"id"`
	TemplateName        types.String `tfsdk:"template_name"`
	CommonName          types.String `tfsdk:"common_name"`
	ConfigurationTenant types.String `tfsdk:"configuration_tenant"`
	RequiresApproval    types.Bool   `tfsdk:"requires_approval"`
	FriendlyName        types.String `tfsdk:"friendly_name"`
}

type EnrollmentPatternResourceRole struct {
	Id   types.Int64  `tfsdk:"id"`
	Name types.String `tfsdk:"name"`
}

type EnrollmentPatternResourceCA struct {
	Id                  types.Int64  `tfsdk:"id"`
	LogicalName         types.String `tfsdk:"logical_name"`
	HostName            types.String `tfsdk:"host_name"`
	ConfigurationTenant types.String `tfsdk:"configuration_tenant"`
}

type EnrollmentPatternResourceRegex struct {
	SubjectPart   types.String `tfsdk:"subject_part"`
	Regex         types.String `tfsdk:"regex"`
	Error         types.String `tfsdk:"error"`
	CaseSensitive types.Bool   `tfsdk:"case_sensitive"`
}

type EnrollmentPatternResourceMetadataField struct {
	MetadataId    types.Int64  `tfsdk:"metadata_id"`
	DefaultValue  types.String `tfsdk:"default_value"`
	Validation    types.String `tfsdk:"validation"`
	Enrollment    types.Int64  `tfsdk:"enrollment"`
	Message       types.String `tfsdk:"message"`
	CaseSensitive types.Bool   `tfsdk:"case_sensitive"`
}

type EnrollmentPatternResourceAlgorithm struct {
	Name       types.String `tfsdk:"name"`
	BitLengths types.List   `tfsdk:"bit_lengths"`
	Curves     types.List   `tfsdk:"curves"`
}

type EnrollmentPatternResourcePolicy struct {
	AllowKeyReuse                   types.Bool                           `tfsdk:"allow_key_reuse"`
	AllowWildcards                  types.Bool                           `tfsdk:"allow_wildcards"`
	RFCEnforcement                  types.Bool                           `tfsdk:"rfc_enforcement"`
	CertificateOwnerRole            types.Int64                          `tfsdk:"certificate_owner_role"`
	DefaultCertificateOwnerRoleId   types.Int64                          `tfsdk:"default_certificate_owner_role_id"`
	DefaultCertificateOwnerRoleName types.String                         `tfsdk:"default_certificate_owner_role_name"`
	DefaultCertificateOwnerOverride types.Bool                           `tfsdk:"default_certificate_owner_override"`
	PrimaryKeyAlgorithms            []EnrollmentPatternResourceAlgorithm `tfsdk:"primary_key_algorithms"`
	AlternativeKeyAlgorithms        []EnrollmentPatternResourceAlgorithm `tfsdk:"alternative_key_algorithms"`
}

type EnrollmentPatternResourceDefault struct {
	SubjectPart types.String `tfsdk:"subject_part"`
	Value       types.String `tfsdk:"value"`
}

type EnrollmentPatternResourceField struct {
	Name     types.String `tfsdk:"name"`
	DataType types.Int64  `tfsdk:"data_type"`
	Options  types.List   `tfsdk:"options"`
}

// KeyfactorEnrollmentPatternState is the Terraform state model for
// keyfactor_enrollment_pattern.
//
// AssociatedRoleNames and CertificateAuthorityIds are backed by Terraform
// Sets, not Lists: Create/Update/GetById (all three share the same
// EnrollmentPatternsEnrollmentPatternResponse shape) never echo back a flat
// name/ID list -- they only ever expand these into AssociatedRoles/
// CertificateAuthorities objects -- and Command does not guarantee that
// expansion preserves submission order. A types.Set's Equal() compares
// membership only (order-independent), so enrollmentPatternResponseToState
// safely DERIVES both fields from that same AssociatedRoles/
// CertificateAuthorities expansion on every Create/Read/Update/Import,
// rather than preserving whatever was last written to Terraform state: any
// reordering Command's expansion might apply is invisible to a Set, while a
// genuine membership change (e.g. a role added/removed directly in the
// Command UI, outside Terraform) still surfaces as drift on the next
// `terraform plan`. This was a deliberate design choice -- see
// KeyfactorCertificateCollectionState's Query field for a case where
// preserving from prior state is still the right call (that field genuinely
// has no server-side expansion to derive from at all).
type KeyfactorEnrollmentPatternState struct {
	ID          types.Int64  `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`

	TemplateId types.Int64                        `tfsdk:"template_id"`
	Template   *EnrollmentPatternResourceTemplate `tfsdk:"template"`

	TemplateDefault  types.Bool `tfsdk:"template_default"`
	UseADPermissions types.Bool `tfsdk:"use_ad_permissions"`

	AssociatedRoleNames types.Set                       `tfsdk:"associated_role_names"`
	AssociatedRoles     []EnrollmentPatternResourceRole `tfsdk:"associated_roles"`

	CertificateAuthorityIds types.Set                     `tfsdk:"certificate_authority_ids"`
	CertificateAuthorities  []EnrollmentPatternResourceCA `tfsdk:"certificate_authorities"`

	AllowedEnrollmentTypes types.Int64 `tfsdk:"allowed_enrollment_types"`

	Regexes        []EnrollmentPatternResourceRegex         `tfsdk:"regexes"`
	MetadataFields []EnrollmentPatternResourceMetadataField `tfsdk:"metadata_fields"`

	RestrictCAs types.Bool `tfsdk:"restrict_cas"`

	Policies *EnrollmentPatternResourcePolicy `tfsdk:"policies"`

	Defaults         []EnrollmentPatternResourceDefault `tfsdk:"defaults"`
	EnrollmentFields []EnrollmentPatternResourceField   `tfsdk:"enrollment_fields"`

	ForceTemplateDefault types.Bool `tfsdk:"force_template_default"`
}

// ---------------------------------------------------------------------------
// Small conversion helpers local to this resource
// ---------------------------------------------------------------------------

// tfSetToStringSlice extracts a []string from a types.Set (associated_role_
// names), returning nil when the set is null/unknown so callers can
// distinguish "nothing to send" from "send an explicit empty list."
func tfSetToStringSlice(ctx context.Context, s types.Set) []string {
	if s.Null || s.Unknown {
		return nil
	}
	var result []string
	s.ElementsAs(ctx, &result, false)
	if result == nil {
		result = []string{}
	}
	return result
}

// tfSetToInt32Slice extracts a []int32 from a types.Set of Int64 elements
// (certificate_authority_ids), returning nil when the set is null/unknown.
func tfSetToInt32Slice(ctx context.Context, s types.Set) []int32 {
	if s.Null || s.Unknown {
		return nil
	}
	var vals []int64
	s.ElementsAs(ctx, &vals, false)
	result := make([]int32, len(vals))
	for i, v := range vals {
		result[i] = int32(v)
	}
	return result
}

// ---------------------------------------------------------------------------
// Audit logging
// ---------------------------------------------------------------------------

// tfBoolLogString/tfInt64LogString/tfStringLogString/tfListLogString render a
// tfsdk attr.Value as a short human-readable string for audit-log lines,
// distinguishing null/unknown from an actual value rather than printing the
// struct's internal representation.
//
// tfStringLogString/tfListLogString %q-escape the actual value (bool/int64
// values need no escaping, since they can't contain control characters).
// This matches the rest of the codebase's established convention for
// logging user/server-controlled strings -- see e.g.
// resource_keyfactor_certificate_authority.go's and resource_keyfactor_
// security_identity.go's %q-escaped log lines -- and closes the CWE-117
// log-injection shape this file's audit-log diffs previously left open: an
// embedded "\n" in, say, an associated_role_names entry or a certificate
// collection query would otherwise forge a second, visually-separate log
// line under this repo's TF_LOG=DEBUG plaintext logging path.
func tfBoolLogString(v types.Bool) string {
	if v.Unknown {
		return "(unknown)"
	}
	if v.Null {
		return "(null)"
	}
	return strconv.FormatBool(v.Value)
}

func tfInt64LogString(v types.Int64) string {
	if v.Unknown {
		return "(unknown)"
	}
	if v.Null {
		return "(null)"
	}
	return strconv.FormatInt(v.Value, 10)
}

func tfStringLogString(v types.String) string {
	if v.Unknown {
		return "(unknown)"
	}
	if v.Null {
		return "(null)"
	}
	return fmt.Sprintf("%q", v.Value)
}

func tfListLogString(ctx context.Context, l types.List) string {
	if l.Unknown {
		return "(unknown)"
	}
	if l.Null {
		return "(null)"
	}
	var vals []string
	l.ElementsAs(ctx, &vals, false)
	if vals == nil {
		// ElementsAs above only succeeds directly for []string; for a list
		// of a different element type, fall back to formatting the raw
		// attr.Value elements so this still produces a readable, non-empty
		// log line instead of silently reporting "[]" for a populated
		// non-string list.
		for _, e := range l.Elems {
			vals = append(vals, fmt.Sprintf("%v", e))
		}
	}
	quoted := make([]string, len(vals))
	for i, v := range vals {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// tfSetLogString is tfListLogString's types.Set counterpart, used for the
// two Set-backed attributes (associated_role_names, certificate_authority_
// ids -- see KeyfactorEnrollmentPatternState's doc comment) in this
// resource's audit-log diffs. Deliberately renders elements sorted, not in
// Elems' incidental order: since a Set's own equality is order-independent,
// two semantically-identical Sets built from responses on different
// requests could otherwise render as visibly different audit-log strings
// (e.g. "[RoleA,RoleB]" vs. "[RoleB,RoleA]"), which would misleadingly look
// like a change to a human reading TF_LOG=DEBUG output even though nothing
// about the actual membership changed.
func tfSetLogString(ctx context.Context, s types.Set) string {
	if s.Unknown {
		return "(unknown)"
	}
	if s.Null {
		return "(null)"
	}
	var vals []string
	s.ElementsAs(ctx, &vals, false)
	if vals == nil {
		// ElementsAs above only succeeds directly for []string; for a set
		// of a different element type (e.g. certificate_authority_ids'
		// Int64 elements), fall back to formatting the raw attr.Value
		// elements so this still produces a readable, non-empty log line
		// instead of silently reporting "[]" for a populated non-string
		// set.
		for _, e := range s.Elems {
			vals = append(vals, fmt.Sprintf("%v", e))
		}
	}
	sort.Strings(vals)
	quoted := make([]string, len(vals))
	for i, v := range vals {
		quoted[i] = fmt.Sprintf("%q", v)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

// genericListLogString renders any []T slice as a short human-readable
// string for audit-log lines, given a per-entry formatter: a nil slice
// (this resource's "undeclared" sentinel -- see e.g.
// buildEnrollmentPatternPolicyRequest's/buildEnrollmentPatternRegexesRequest's
// doc comments for the nil-vs-non-nil-empty distinction that sentinel
// supports) logs as "(null)"; a non-nil (even zero-length) slice renders
// each entry via formatEntry, comma-joined inside "[...]". Factored out of
// five near-identical copy-paste helpers (algorithmListLogString,
// regexListLogString, metadataFieldListLogString, defaultListLogString,
// enrollmentFieldListLogString) that differed only in their per-entry
// formatting. Callers are still responsible for %q-escaping any
// user/server-controlled string content in formatEntry (via
// tfStringLogString etc.) for the same CWE-117 log-injection reason those
// helpers exist.
func genericListLogString[T any](items []T, formatEntry func(T) string) string {
	if items == nil {
		return "(null)"
	}
	entries := make([]string, 0, len(items))
	for _, item := range items {
		entries = append(entries, formatEntry(item))
	}
	return "[" + strings.Join(entries, ",") + "]"
}

// algorithmListLogString renders a []EnrollmentPatternResourceAlgorithm (the
// raw Go slice type backing policies.primary_key_algorithms/alternative_key_
// algorithms -- see EnrollmentPatternResourcePolicy) for audit-log lines,
// %q-escaping name/bit_lengths/curves via tfStringLogString/tfListLogString
// for the same CWE-117 reason those helpers exist.
func algorithmListLogString(ctx context.Context, algos []EnrollmentPatternResourceAlgorithm) string {
	return genericListLogString(algos, func(a EnrollmentPatternResourceAlgorithm) string {
		return fmt.Sprintf(
			"{name:%s,bit_lengths:%s,curves:%s}",
			tfStringLogString(a.Name), tfListLogString(ctx, a.BitLengths), tfListLogString(ctx, a.Curves),
		)
	})
}

// regexListLogString renders a []EnrollmentPatternResourceRegex (the raw Go
// slice type backing the top-level regexes attribute) for audit-log lines --
// see algorithmListLogString's doc comment for the shared rationale.
func regexListLogString(regexes []EnrollmentPatternResourceRegex) string {
	return genericListLogString(regexes, func(rx EnrollmentPatternResourceRegex) string {
		return fmt.Sprintf(
			"{subject_part:%s,regex:%s,error:%s,case_sensitive:%s}",
			tfStringLogString(rx.SubjectPart), tfStringLogString(rx.Regex), tfStringLogString(rx.Error),
			tfBoolLogString(rx.CaseSensitive),
		)
	})
}

// metadataFieldListLogString renders a []EnrollmentPatternResourceMetadataField
// (the raw Go slice type backing the top-level metadata_fields attribute)
// for audit-log lines -- see algorithmListLogString's doc comment for the
// shared rationale. metadata_fields[].enrollment gates required/optional/
// hidden status for enrollment metadata (e.g. a mandatory "Change Ticket
// Number" field), so its default_value/enrollment/validation settings are
// exactly the kind of "how strictly enrollment is validated" control
// already tracked here for regexes/policies.rfc_enforcement.
func metadataFieldListLogString(fields []EnrollmentPatternResourceMetadataField) string {
	return genericListLogString(fields, func(f EnrollmentPatternResourceMetadataField) string {
		return fmt.Sprintf(
			"{metadata_id:%s,default_value:%s,validation:%s,enrollment:%s,message:%s,case_sensitive:%s}",
			tfInt64LogString(f.MetadataId), tfStringLogString(f.DefaultValue), tfStringLogString(f.Validation),
			tfInt64LogString(f.Enrollment), tfStringLogString(f.Message), tfBoolLogString(f.CaseSensitive),
		)
	})
}

// defaultListLogString renders a []EnrollmentPatternResourceDefault (the raw
// Go slice type backing the top-level defaults attribute) for audit-log
// lines -- see algorithmListLogString's doc comment for the shared
// rationale. defaults pre-fills subject content for certificates issued
// through this pattern, affecting the accuracy of what gets issued
// (processing-integrity relevant), so it belongs in the same audit trail as
// the other subject/validation-affecting fields.
func defaultListLogString(defaults []EnrollmentPatternResourceDefault) string {
	return genericListLogString(defaults, func(d EnrollmentPatternResourceDefault) string {
		return fmt.Sprintf("{subject_part:%s,value:%s}", tfStringLogString(d.SubjectPart), tfStringLogString(d.Value))
	})
}

// enrollmentFieldListLogString renders a []EnrollmentPatternResourceField
// (the raw Go slice type backing the top-level enrollment_fields attribute)
// for audit-log lines -- see algorithmListLogString's doc comment for the
// shared rationale. enrollment_fields is CA-passthrough data that ends up in
// issued certificates, so like defaults it affects the accuracy of what
// gets issued.
func enrollmentFieldListLogString(ctx context.Context, fields []EnrollmentPatternResourceField) string {
	return genericListLogString(fields, func(f EnrollmentPatternResourceField) string {
		return fmt.Sprintf(
			"{name:%s,data_type:%s,options:%s}",
			tfStringLogString(f.Name), tfInt64LogString(f.DataType), tfListLogString(ctx, f.Options),
		)
	})
}

// enrollmentPatternPolicyRelevantFieldChanges compares the prior Terraform
// state against the final Update() plan (after preserveUndeclaredEnrollment-
// PatternFields and the associated_role_names/certificate_authority_ids
// fallback have run -- i.e. exactly what is about to be sent to Command) and
// returns one human-readable "field: old -> new" description per changed
// policy-relevant field. Covers the fields this resource can change that
// matter for a compliance audit trail: the reference name of the pattern
// itself (name), which template's default enrollment pattern this is
// (template_default -- see the same-named schema attribute's description:
// "a certificate template can have only one default enrollment pattern,
// which is required for the template to be used for enrollment"), the
// authorization model governing enrollment (use_ad_permissions,
// restrict_cas) and who it grants access to (associated_role_names,
// certificate_authority_ids), which enrollment methods -- and thus
// key-custody model -- are permitted (allowed_enrollment_types: 1=PFX
// enrollment (server-generated key), 2=CSR enrollment, 4=CSR generation, summed
// to combine; 3=PFX and CSR enrollment), how strictly enrollment is validated
// (regexes, metadata_fields, policies.rfc_enforcement,
// policies.allow_wildcards, policies.allow_key_reuse), the cryptographic
// strength allowed (policies.primary_key_algorithms,
// policies.alternative_key_algorithms), the subject content and CA
// passthrough data that ends up in issued certificates (defaults,
// enrollment_fields -- processing-integrity relevant even though neither is
// a classic access-control gate), and who owns the resulting certificates
// (policies.certificate_owner_role,
// policies.default_certificate_owner_role_id/name,
// policies.default_certificate_owner_override), plus the one-shot
// force_template_default directive. Deliberately a pure function (no
// tflog/side effects) so it can be unit tested directly; Update() emits one
// tflog.Info per returned entry.
//
// template_id is deliberately NOT compared here: it is RequiresReplace
// (immutable -- see its schema attribute), so it can never differ between
// prior and updated on a genuine Update() call; a "change" to template_id
// is actually a destroy+create, already visible in Terraform's own plan
// output, and is instead reported on the Create side by
// enrollmentPatternCreationAuditFields below.
//
// policies.default_certificate_owner_role_name is deliberately NOT compared
// here: both `prior`/`updated` at the point this function runs (see
// Update()) are still derived from state/GET responses taken BEFORE the PUT
// that actually applies this update, so this field structurally cannot
// reflect a same-apply change to policies.default_certificate_owner_role_id
// (the id line above already reports that). Update() separately calls
// enrollmentPatternOwnerRoleNameChange, sourced from the actual PUT
// response, after the update has been applied.
func enrollmentPatternPolicyRelevantFieldChanges(
	ctx context.Context,
	prior, updated KeyfactorEnrollmentPatternState,
) []string {
	var changes []string

	appendIfChanged := func(name, oldVal, newVal string) {
		if oldVal != newVal {
			changes = append(changes, fmt.Sprintf("%s: %s -> %s", name, oldVal, newVal))
		}
	}

	appendIfChanged("name", tfStringLogString(prior.Name), tfStringLogString(updated.Name))
	appendIfChanged("template_default", tfBoolLogString(prior.TemplateDefault), tfBoolLogString(updated.TemplateDefault))
	appendIfChanged("use_ad_permissions", tfBoolLogString(prior.UseADPermissions), tfBoolLogString(updated.UseADPermissions))
	appendIfChanged("restrict_cas", tfBoolLogString(prior.RestrictCAs), tfBoolLogString(updated.RestrictCAs))
	appendIfChanged("associated_role_names", tfSetLogString(ctx, prior.AssociatedRoleNames), tfSetLogString(ctx, updated.AssociatedRoleNames))
	appendIfChanged("certificate_authority_ids", tfSetLogString(ctx, prior.CertificateAuthorityIds), tfSetLogString(ctx, updated.CertificateAuthorityIds))
	appendIfChanged("allowed_enrollment_types", tfInt64LogString(prior.AllowedEnrollmentTypes), tfInt64LogString(updated.AllowedEnrollmentTypes))
	appendIfChanged("regexes", regexListLogString(prior.Regexes), regexListLogString(updated.Regexes))
	appendIfChanged(
		"metadata_fields",
		metadataFieldListLogString(prior.MetadataFields), metadataFieldListLogString(updated.MetadataFields),
	)
	appendIfChanged("defaults", defaultListLogString(prior.Defaults), defaultListLogString(updated.Defaults))
	appendIfChanged(
		"enrollment_fields",
		enrollmentFieldListLogString(ctx, prior.EnrollmentFields), enrollmentFieldListLogString(ctx, updated.EnrollmentFields),
	)
	// force_template_default is a one-shot, write-only directive. A naive
	// appendIfChanged("force_template_default", ...) comparison of prior vs.
	// updated would report a "changed" entry (e.g. false -> false, or
	// unrelated null -> false transitions) any time a user declares
	// force_template_default = false (or leaves it declared unchanged) --
	// even though the directive was never actually invoked (only a
	// genuinely true value triggers the ForceTemplateDefault API call at
	// the Update() call site -- false is sent as a no-op equivalent to
	// leaving it unset). Report a change only when the directive is
	// genuinely being invoked this apply (a known, true value on the
	// updated/plan side) -- that is the only case that has any real,
	// auditable effect. force_template_default is a plain Optional
	// attribute whose final state is exactly the last-declared config
	// value -- see the schema attribute's doc comment -- so `prior` here
	// reflects the genuine last-declared value rather than always being
	// Null, but the same "only a true invocation is auditable" gate still
	// applies.
	if !updated.ForceTemplateDefault.Null && !updated.ForceTemplateDefault.Unknown && updated.ForceTemplateDefault.Value {
		changes = append(
			changes, fmt.Sprintf(
				"force_template_default: %s -> %s",
				tfBoolLogString(prior.ForceTemplateDefault), tfBoolLogString(updated.ForceTemplateDefault),
			),
		)
	}

	if prior.Policies != nil || updated.Policies != nil {
		// When either side's Policies pointer is nil (server/plan omitted the
		// policies key entirely), fall back to an explicitly Null-flagged
		// zero value rather than Go's implicit struct zero value. A bare
		// `var o EnrollmentPatternResourcePolicy` zero-value produces
		// types.Bool{Null: false, Value: false} / types.Int64{Null: false,
		// Value: 0} / types.String{Null: false, Value: ""} for every
		// subfield -- none of which are actually flagged Null -- so
		// tfBoolLogString/tfInt64LogString/tfStringLogString would render
		// "false"/"0"/"" instead of the accurate "(null)", misrepresenting a
		// genuinely-absent prior/updated value as a concrete one.
		o, n := enrollmentPatternNullPolicy(), enrollmentPatternNullPolicy()
		if prior.Policies != nil {
			o = *prior.Policies
		}
		if updated.Policies != nil {
			n = *updated.Policies
		}
		appendIfChanged("policies.rfc_enforcement", tfBoolLogString(o.RFCEnforcement), tfBoolLogString(n.RFCEnforcement))
		appendIfChanged("policies.allow_wildcards", tfBoolLogString(o.AllowWildcards), tfBoolLogString(n.AllowWildcards))
		appendIfChanged("policies.allow_key_reuse", tfBoolLogString(o.AllowKeyReuse), tfBoolLogString(n.AllowKeyReuse))
		appendIfChanged("policies.certificate_owner_role", tfInt64LogString(o.CertificateOwnerRole), tfInt64LogString(n.CertificateOwnerRole))
		appendIfChanged(
			"policies.default_certificate_owner_role_id",
			tfInt64LogString(o.DefaultCertificateOwnerRoleId), tfInt64LogString(n.DefaultCertificateOwnerRoleId),
		)
		// policies.default_certificate_owner_role_name is intentionally not
		// compared here -- see this function's doc comment.
		appendIfChanged(
			"policies.default_certificate_owner_override",
			tfBoolLogString(o.DefaultCertificateOwnerOverride), tfBoolLogString(n.DefaultCertificateOwnerOverride),
		)
		appendIfChanged(
			"policies.primary_key_algorithms",
			algorithmListLogString(ctx, o.PrimaryKeyAlgorithms), algorithmListLogString(ctx, n.PrimaryKeyAlgorithms),
		)
		appendIfChanged(
			"policies.alternative_key_algorithms",
			algorithmListLogString(ctx, o.AlternativeKeyAlgorithms), algorithmListLogString(ctx, n.AlternativeKeyAlgorithms),
		)
	}

	return changes
}

// enrollmentPatternNullPolicy returns a zero-value EnrollmentPatternResourcePolicy
// with every scalar subfield explicitly flagged Null, for use as a diff-side
// fallback when the source *EnrollmentPatternResourcePolicy is itself nil --
// see enrollmentPatternPolicyRelevantFieldChanges's doc comment on the
// resulting bare Go zero-value pitfall.
func enrollmentPatternNullPolicy() EnrollmentPatternResourcePolicy {
	return EnrollmentPatternResourcePolicy{
		AllowKeyReuse:                   types.Bool{Null: true},
		AllowWildcards:                  types.Bool{Null: true},
		RFCEnforcement:                  types.Bool{Null: true},
		CertificateOwnerRole:            types.Int64{Null: true},
		DefaultCertificateOwnerRoleId:   types.Int64{Null: true},
		DefaultCertificateOwnerRoleName: types.String{Null: true},
		DefaultCertificateOwnerOverride: types.Bool{Null: true},
	}
}

// enrollmentPatternOwnerRoleNameChange reports a
// "policies.default_certificate_owner_role_name: old -> new" audit line, or
// "" when unchanged. Unlike every other field compared by
// enrollmentPatternPolicyRelevantFieldChanges, this one is NOT safe to
// compare using the prior-state/pre-update-GET-derived `prior`/`updated`
// values that function receives: both sides of that comparison are resolved
// BEFORE the update PUT actually applies (see
// preserveUndeclaredEnrollmentPatternFields's unconditional
// `pp.DefaultCertificateOwnerRoleName = cp.DefaultCertificateOwnerRoleName`,
// sourced from a GET taken immediately before the PUT), so a same-apply
// change to policies.default_certificate_owner_role_id would render this
// field as unchanged even though the name resolves differently once the PUT
// takes effect. Call this instead with `actual` sourced from the Update PUT
// response itself (already fetched by Update() -- no extra API call needed),
// which reflects the genuinely-applied result.
func enrollmentPatternOwnerRoleNameChange(prior, actual *EnrollmentPatternResourcePolicy) string {
	oldName := types.String{Null: true}
	if prior != nil {
		oldName = prior.DefaultCertificateOwnerRoleName
	}
	newName := types.String{Null: true}
	if actual != nil {
		newName = actual.DefaultCertificateOwnerRoleName
	}
	oldStr, newStr := tfStringLogString(oldName), tfStringLogString(newName)
	if oldStr == newStr {
		return ""
	}
	return fmt.Sprintf("policies.default_certificate_owner_role_name: %s -> %s", oldStr, newStr)
}

// enrollmentPatternOwnerRoleNameChangeAttemptedOnFailure reports a
// best-effort "policies.default_certificate_owner_role_name: old ->
// (update failed, new value unresolved)" audit line for use ONLY on the
// Update() PUT-failure path, or "" when no default-certificate-owner-role
// change was even being attempted this apply.
//
// Every other policy-relevant field logs its "attempted" old -> new value
// via enrollmentPatternPolicyRelevantFieldChanges BEFORE the PUT call, so a
// failed update still leaves an audit trail of what was being attempted --
// including policies.default_certificate_owner_role_id, whose id-vs-id
// comparison is safe to make pre-PUT. But
// policies.default_certificate_owner_role_name is deliberately excluded
// from that pre-PUT comparison (see enrollmentPatternPolicyRelevantFieldChanges's
// doc comment) because the resolved name is only known from the PUT
// response itself. That leaves an asymmetry: on a PUT failure, the sibling
// id field always has an audit line, but the name field has none at all --
// an auditor reconstructing a failed ownership-role change sees the raw id
// attempt with no human-readable name context, which becomes unrecoverable
// if the role is later renamed or deleted. This function closes that gap
// with a deliberately limited substitute: it cannot report the attempted
// NEW name (unresolvable without a successful PUT response), but it can
// still report that a change was attempted at all, and the OLD name for
// context, by comparing `prior`'s and `planned`'s
// DefaultCertificateOwnerRoleId (the same signal
// enrollmentPatternPolicyRelevantFieldChanges already trusts pre-PUT for the
// id field).
//
// `prior` should be the unmodified prior state's Policies (state.Policies);
// `planned` should be the final, post-preservation plan Policies actually
// submitted to the PUT (plan.Policies) -- i.e. the same two audit-relevant
// inputs already used elsewhere in Update().
func enrollmentPatternOwnerRoleNameChangeAttemptedOnFailure(prior, planned *EnrollmentPatternResourcePolicy) string {
	oldId := types.Int64{Null: true}
	oldName := types.String{Null: true}
	if prior != nil {
		oldId = prior.DefaultCertificateOwnerRoleId
		oldName = prior.DefaultCertificateOwnerRoleName
	}
	newId := types.Int64{Null: true}
	if planned != nil {
		newId = planned.DefaultCertificateOwnerRoleId
	}
	if tfInt64LogString(oldId) == tfInt64LogString(newId) {
		// No change to the id was even being attempted this apply, so there
		// is nothing role-name-related to report -- matches
		// enrollmentPatternPolicyRelevantFieldChanges's own id comparison,
		// which would likewise have produced no "id: old -> new" line.
		return ""
	}
	return fmt.Sprintf(
		"policies.default_certificate_owner_role_name: %s -> (update failed, new value unresolved)",
		tfStringLogString(oldName),
	)
}

// enrollmentPatternCreationAuditFields renders the same access-control-
// relevant fields enrollmentPatternPolicyRelevantFieldChanges audits on
// every subsequent Update() -- the reference name of the pattern (name) and
// which template it is immutably associated with (template_id -- see
// enrollmentPatternPolicyRelevantFieldChanges's doc comment for why
// template_id is Create-only), which template's default enrollment pattern
// this is (template_default), the authorization model governing enrollment
// (use_ad_permissions, restrict_cas) and who it grants access to
// (associated_role_names, certificate_authority_ids), which enrollment
// methods -- and thus key-custody model -- are permitted
// (allowed_enrollment_types: 1=PFX enrollment (server-generated key), 2=CSR
// enrollment, 4=CSR generation, summed to combine; 3=PFX and CSR enrollment), how
// strictly enrollment is validated (regexes, metadata_fields,
// policies.rfc_enforcement, policies.allow_wildcards,
// policies.allow_key_reuse), the cryptographic strength allowed
// (policies.primary_key_algorithms, policies.alternative_key_algorithms),
// the subject content and CA passthrough data that ends up in issued
// certificates (defaults, enrollment_fields), who owns the resulting
// certificates (policies.certificate_owner_role, policies.default_
// certificate_owner_role_id/name, policies.default_certificate_owner_
// override), and the one-shot force_template_default directive -- as one
// "field: value" string per field, for Create()'s audit-log line.
//
// Unlike enrollmentPatternPolicyRelevantFieldChanges, Create() has no
// pre-update GET to worry about: `created` here is derived directly from the
// Create response itself, so policies.default_certificate_owner_role_name is
// already the genuinely-resolved value and needs no pre-PUT suppression on
// this path.
//
// force_template_default is passed in separately (submittedForceTemplate-
// Default) rather than read off `created`, even though
// `created.ForceTemplateDefault` is now simply
// `plan.ForceTemplateDefault` copied verbatim (see Create()'s
// `newState.ForceTemplateDefault = plan.ForceTemplateDefault` assignment) --
// reading either would render the same value today, but passing the
// pre-reset plan value explicitly keeps this function's contract
// independent of exactly how Create() happens to populate that field.
//
// Create() has no prior Terraform state to diff against (the resource
// doesn't exist yet), so unlike enrollmentPatternPolicyRelevantFieldChanges
// this simply reports what was set rather than an old -> new pair --
// diffing against a synthetic zero-value KeyfactorEnrollmentPatternState
// would render misleading "old" values (e.g. a Go zero-value types.Int64{}
// prints as "0" via tfInt64LogString, not "(null)", since it isn't actually
// flagged Null). Previously Create() logged nothing beyond the bare numeric
// ID (see the tflog call below in Create()), leaving an asymmetric audit
// trail: full field detail for every Update(), none for the initial grant
// of enrollment/CA access -- a gap a SOC2 auditor reconstructing "who was
// granted access to what, and when" would flag. Pure function so it can be
// unit tested directly, matching
// enrollmentPatternPolicyRelevantFieldChanges.
func enrollmentPatternCreationAuditFields(
	ctx context.Context,
	created KeyfactorEnrollmentPatternState,
	submittedForceTemplateDefault types.Bool,
) []string {
	var fields []string
	add := func(name, val string) {
		fields = append(fields, fmt.Sprintf("%s: %s", name, val))
	}

	add("name", tfStringLogString(created.Name))
	add("template_id", tfInt64LogString(created.TemplateId))
	add("template_default", tfBoolLogString(created.TemplateDefault))
	add("use_ad_permissions", tfBoolLogString(created.UseADPermissions))
	add("restrict_cas", tfBoolLogString(created.RestrictCAs))
	add("associated_role_names", tfSetLogString(ctx, created.AssociatedRoleNames))
	add("certificate_authority_ids", tfSetLogString(ctx, created.CertificateAuthorityIds))
	add("allowed_enrollment_types", tfInt64LogString(created.AllowedEnrollmentTypes))
	add("regexes", regexListLogString(created.Regexes))
	add("metadata_fields", metadataFieldListLogString(created.MetadataFields))
	add("defaults", defaultListLogString(created.Defaults))
	add("enrollment_fields", enrollmentFieldListLogString(ctx, created.EnrollmentFields))
	add("force_template_default", tfBoolLogString(submittedForceTemplateDefault))

	if created.Policies != nil {
		p := created.Policies
		add("policies.rfc_enforcement", tfBoolLogString(p.RFCEnforcement))
		add("policies.allow_wildcards", tfBoolLogString(p.AllowWildcards))
		add("policies.allow_key_reuse", tfBoolLogString(p.AllowKeyReuse))
		add("policies.certificate_owner_role", tfInt64LogString(p.CertificateOwnerRole))
		add("policies.default_certificate_owner_role_id", tfInt64LogString(p.DefaultCertificateOwnerRoleId))
		add("policies.default_certificate_owner_role_name", tfStringLogString(p.DefaultCertificateOwnerRoleName))
		add("policies.default_certificate_owner_override", tfBoolLogString(p.DefaultCertificateOwnerOverride))
		add("policies.primary_key_algorithms", algorithmListLogString(ctx, p.PrimaryKeyAlgorithms))
		add("policies.alternative_key_algorithms", algorithmListLogString(ctx, p.AlternativeKeyAlgorithms))
	}

	return fields
}

// ---------------------------------------------------------------------------
// Response -> State conversion
// ---------------------------------------------------------------------------

func enrollmentPatternTemplateResponseToState(t *v1.EnrollmentPatternsEnrollmentPatternTemplateResponse) *EnrollmentPatternResourceTemplate {
	if t == nil {
		return nil
	}
	return &EnrollmentPatternResourceTemplate{
		Id:                  int32PtrToTfInt64(t.Id),
		TemplateName:        nullableStringToTfString(t.TemplateName),
		CommonName:          nullableStringToTfString(t.CommonName),
		ConfigurationTenant: nullableStringToTfString(t.ConfigurationTenant),
		RequiresApproval:    boolPtrToTfBool(t.RequiresApproval),
		FriendlyName:        nullableStringToTfString(t.FriendlyName),
	}
}

// enrollmentPatternCAsToState converts the server's CertificateAuthorities
// response into state. Uses make(..., 0, len) to avoid the nil-vs-non-nil-empty
// collapse bug (see certStoreTypeDefToState doc comment).
func enrollmentPatternCAsToState(cas []v1.EnrollmentPatternsEnrollmentPatternCAResponse) []EnrollmentPatternResourceCA {
	if cas == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceCA, 0, len(cas))
	for _, ca := range cas {
		result = append(
			result, EnrollmentPatternResourceCA{
				Id:                  int32PtrToTfInt64(ca.Id),
				LogicalName:         nullableStringToTfString(ca.LogicalName),
				HostName:            nullableStringToTfString(ca.HostName),
				ConfigurationTenant: nullableStringToTfString(ca.ConfigurationTenant),
			},
		)
	}
	return result
}

// enrollmentPatternRegexesToState maps the server Regexes response to state.
// Returns nil when the outer slice is nil (server omitted the field), so that
// a nil response does not collapse a non-nil-but-empty configured value back
// to Null (which would trigger "Provider produced inconsistent result after
// apply"). Callers that need an empty, non-nil slice must check and convert.
func enrollmentPatternRegexesToState(regexes []v1.EnrollmentPatternsEnrollmentPatternRegexesResponse) []EnrollmentPatternResourceRegex {
	if regexes == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceRegex, 0, len(regexes))
	for _, rx := range regexes {
		result = append(
			result, EnrollmentPatternResourceRegex{
				SubjectPart:   nullableStringToTfString(rx.SubjectPart),
				Regex:         nullableStringToTfString(rx.Regex),
				Error:         nullableStringToTfString(rx.Error),
				CaseSensitive: boolPtrToTfBool(rx.CaseSensitive),
			},
		)
	}
	return result
}

// enrollmentPatternMetadataFieldsToState -- see enrollmentPatternRegexesToState's
// doc comment; identical nil-vs-non-nil-empty fix for MetadataFields.
func enrollmentPatternMetadataFieldsToState(fields []v1.EnrollmentPatternsEnrollmentPatternMetadataFieldResponse) []EnrollmentPatternResourceMetadataField {
	if fields == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceMetadataField, 0, len(fields))
	for _, f := range fields {
		result = append(
			result, EnrollmentPatternResourceMetadataField{
				MetadataId:    int32PtrToTfInt64(f.MetadataId),
				DefaultValue:  nullableStringToTfString(f.DefaultValue),
				Validation:    nullableStringToTfString(f.Validation),
				Enrollment:    enumPtrToTfInt64(f.Enrollment),
				Message:       nullableStringToTfString(f.Message),
				CaseSensitive: boolPtrToTfBool(f.CaseSensitive),
			},
		)
	}
	return result
}

// enrollmentPatternDefaultsToState -- see enrollmentPatternRegexesToState's
// doc comment; identical nil-vs-non-nil-empty fix for Defaults.
func enrollmentPatternDefaultsToState(defaults []v1.EnrollmentPatternsEnrollmentPatternDefaultResponse) []EnrollmentPatternResourceDefault {
	if defaults == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceDefault, 0, len(defaults))
	for _, d := range defaults {
		result = append(
			result, EnrollmentPatternResourceDefault{
				SubjectPart: nullableStringToTfString(d.SubjectPart),
				Value:       nullableStringToTfString(d.Value),
			},
		)
	}
	return result
}

// enrollmentPatternFieldsToState converts the server's EnrollmentFields
// response into state. f.Options is a plain (non-nullable-wrapper) []string
// on the SDK response model: encoding/json only leaves it Go-nil when the
// server's JSON response omits the "Options" key entirely or sends an
// explicit `null`. Any other case (including an explicit `[]`) comes back
// as a non-nil, possibly zero-length slice -- collapsing THAT case to Null
// unconditionally clobbers a known non-null empty-list plan value with Null
// and crashes the apply with "Provider produced inconsistent result after
// apply" whenever `options` genuinely was declared as `options = []` -- see
// TestUnitEnrollmentPatternFieldsToStatePreservesEmptyOptions.
//
// Verified live against kfclab: Command's
// EnrollmentPatterns endpoints echo an explicit `"Options": []` for EVERY
// enrollment field, including ones whose `options` was never declared at
// all -- the "config actually declared options = [...] and the server
// echoed it back" assumption this function's doc comment previously made
// is FALSE. `options` is Optional-only (no Computed, no plan modifier), so
// its planned value is always exactly the declared config value (Null if
// undeclared) -- meaning this function alone cannot distinguish "options
// was declared []" from "options was never declared" from the response
// alone; both arrive as a non-nil, zero-length slice. Reconciling that
// distinction against the actual plan/config value for the corresponding
// entry is the caller's job -- see reconcileEnrollmentFieldsOptionsFromPlan,
// called from Create()/Update() after this function runs.
func enrollmentPatternFieldsToState(fields []v1.EnrollmentPatternsEnrollmentPatternFieldResponse) []EnrollmentPatternResourceField {
	// EnrollmentFields itself (the outer slice, as opposed to each entry's
	// nested Options handled above) is subject to the identical nil-vs-
	// non-nil-empty bug -- see enrollmentPatternRegexesToState's doc comment.
	if fields == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceField, 0, len(fields))
	for _, f := range fields {
		entry := EnrollmentPatternResourceField{
			Name:     nullableStringToTfString(f.Name),
			DataType: enumPtrToTfInt64(f.DataType),
		}
		if f.Options == nil {
			entry.Options = types.List{Null: true, ElemType: types.StringType}
		} else {
			entry.Options = stringSliceToTfList(f.Options)
		}
		result = append(result, entry)
	}
	return result
}

// reconcileEnrollmentFieldsOptionsFromPlan collapses a server-echoed
// `Options: []` back to Null wherever the corresponding PLAN/CONFIG entry
// left `options` undeclared (Null) -- verified
// live against kfclab (see enrollmentPatternFieldsToState's doc comment):
// Command echoes an explicit `"Options": []` for every enrollment field,
// including ones whose `options` was never declared at all, so
// enrollmentPatternFieldsToState alone cannot tell the two cases apart.
// `options` is Optional-only (no Computed, no plan modifier), so its
// planned value for a given entry is always exactly that entry's declared
// config value -- a genuinely-empty `options = []` is a KNOWN non-null
// value the plan promises, and must NOT be collapsed to Null; an
// undeclared `options` is a Null value the plan promises, and MUST be
// collapsed (a non-null-empty final value there is exactly "Provider
// produced inconsistent result after apply").
//
// planFields must be the plan/config-derived []EnrollmentPatternResourceField
// actually submitted this apply (i.e. what buildEnrollmentPatternFieldsRequest
// was given) -- callers only invoke this when planFields is non-nil (the
// top-level enrollment_fields list was genuinely declared this apply); see
// Create()/Update() call sites. responseFields is the same-shape result of
// enrollmentPatternFieldsToState(resp.EnrollmentFields). Matches entries by
// index, which is safe here: responseFields is the server's echo of
// exactly what planFields submitted, in the same request, so order and
// count are preserved. A length mismatch (which should not happen in
// practice) is handled defensively by only reconciling up to the shorter
// length, leaving any extra response entries untouched.
func reconcileEnrollmentFieldsOptionsFromPlan(
	planFields, responseFields []EnrollmentPatternResourceField,
) []EnrollmentPatternResourceField {
	for i := range responseFields {
		if i >= len(planFields) {
			break
		}
		if planFields[i].Options.Null {
			responseFields[i].Options = types.List{Null: true, ElemType: types.StringType}
		}
	}
	return responseFields
}

// algorithmDataResponseToResourceEntry converts a single PrimaryKeyAlgorithms/
// AlternativeKeyAlgorithms entry from the server response into state.
// a.BitLengths/a.Curves are plain (non-nullable-wrapper) slices on the SDK
// response model -- same nil-vs-non-nil-empty distinction as
// enrollmentPatternFieldsToState's Options handling above. primary_key_
// algorithms/alternative_key_algorithms are Optional+Computed with
// tfsdk.UseStateForUnknown(), which only substitutes the prior state when the
// PLAN value is Unknown; an explicitly-declared `curves = []` (legitimate for
// an RSA entry, which has no curves) is a known, non-null plan value that
// UseStateForUnknown never touches, so collapsing a non-nil-but-empty
// response slice to Null unconditionally (the bug -- fixed here) still
// crashes the apply with "Provider produced inconsistent result after
// apply" for that case -- see
// TestUnitAlgorithmDataResponseToResourceEntryPreservesEmptyBitLengthsAndCurves.
func algorithmDataResponseToResourceEntry(a v1.EnrollmentPatternsAlgorithmsAlgorithmDataResponse) EnrollmentPatternResourceAlgorithm {
	entry := EnrollmentPatternResourceAlgorithm{
		Name: nullableStringToTfString(a.Name),
	}
	if a.BitLengths == nil {
		entry.BitLengths = types.List{Null: true, ElemType: types.Int64Type}
	} else {
		entry.BitLengths = types.List{ElemType: types.Int64Type, Elems: convertIntArrayToTerraform(a.BitLengths)}
	}
	if a.Curves == nil {
		entry.Curves = types.List{Null: true, ElemType: types.StringType}
	} else {
		entry.Curves = stringSliceToTfList(a.Curves)
	}
	return entry
}

func enrollmentPatternPolicyResponseToState(p *v1.EnrollmentPatternsEnrollmentPatternPolicyResponse) *EnrollmentPatternResourcePolicy {
	if p == nil {
		return nil
	}
	pol := &EnrollmentPatternResourcePolicy{
		AllowKeyReuse:                   nullableBoolToTfBool(p.AllowKeyReuse),
		AllowWildcards:                  nullableBoolToTfBool(p.AllowWildcards),
		RFCEnforcement:                  nullableBoolToTfBool(p.RFCEnforcement),
		CertificateOwnerRole:            enumPtrToTfInt64(p.CertificateOwnerRole),
		DefaultCertificateOwnerRoleId:   nullableInt32ToTfInt64(p.DefaultCertificateOwnerRoleId),
		DefaultCertificateOwnerRoleName: nullableStringToTfString(p.DefaultCertificateOwnerRoleName),
		DefaultCertificateOwnerOverride: boolPtrToTfBool(p.DefaultCertificateOwnerOverride),
	}
	// PrimaryKeyAlgorithms/AlternativeKeyAlgorithms themselves (the outer
	// slices, as opposed to each entry's nested BitLengths/Curves handled by
	// algorithmDataResponseToResourceEntry above) are subject to the
	// identical nil-vs-non-nil-empty bug -- see enrollmentPatternRegexesToState's
	// doc comment. Appending onto a nil-initialized
	// pol.PrimaryKeyAlgorithms/AlternativeKeyAlgorithms (the bug -- fixed
	// here) would collapse a non-nil-but-empty response
	// (`primary_key_algorithms = []`) back to nil/Null.
	if p.PrimaryKeyAlgorithms != nil {
		pol.PrimaryKeyAlgorithms = make([]EnrollmentPatternResourceAlgorithm, 0, len(p.PrimaryKeyAlgorithms))
		for _, algo := range p.PrimaryKeyAlgorithms {
			pol.PrimaryKeyAlgorithms = append(pol.PrimaryKeyAlgorithms, algorithmDataResponseToResourceEntry(algo))
		}
	}
	if p.AlternativeKeyAlgorithms != nil {
		pol.AlternativeKeyAlgorithms = make([]EnrollmentPatternResourceAlgorithm, 0, len(p.AlternativeKeyAlgorithms))
		for _, algo := range p.AlternativeKeyAlgorithms {
			pol.AlternativeKeyAlgorithms = append(pol.AlternativeKeyAlgorithms, algorithmDataResponseToResourceEntry(algo))
		}
	}
	return pol
}

// alwaysUnknownModifier (removed) used to plan
// force_template_default as Unknown so Core would tolerate the always-Null
// final state every CRUD path forced it to. That papered over the real
// problem instead of fixing it: a declared `force_template_default = true`
// is a perfectly legitimate, KNOWN config value, and Core rejects an
// Unknown planned value over a known non-null config value on an
// Optional+Computed attribute outright ("planned value
// cty.UnknownVal(cty.Bool) does not match config value cty.True") -- the
// same inconsistency this modifier was trying to avoid, just moved earlier
// (at plan time instead of apply time). force_template_default is now
// declared plain Optional (no Computed, no plan modifier at all -- see its
// schema attribute above): a non-Computed attribute's planned value is
// always exactly the declared config value, and every CRUD path below now
// writes that SAME value into the final state (Create()/Update()'s
// `newState.ForceTemplateDefault = plan.ForceTemplateDefault`; Read()'s
// state-preserving assignment, since Command never returns this field),
// so the planned and applied values can never disagree, in any case,
// without needing an Unknown plan at all.

// followsDriverModifier resolves a read-only, server-derived attribute's
// plan the way tfsdk.UseStateForUnknown would (prior state value carried
// forward) EXCEPT when a sibling "driver" attribute at driverPath is
// itself changing this apply, in which case the plan is left Unknown so a
// fresh, server-derived value can be written into the final state without
// Core rejecting the apply as "inconsistent." Mirrors
// displayNameFollowsFriendlyNameModifier's shape in resource_keyfactor_
// certificate_template.go; T lets one generic implementation cover every
// "computed mirror pinned to prior state while Update() writes a
// response-derived value" case in this resource instead of hand-
// duplicating the same logic per mirror attribute:
//   - certificate_authorities follows certificate_authority_ids (identical
//     shape for the CA-restriction mirror).
//   - policies.default_certificate_owner_role_name follows
//     policies.default_certificate_owner_role_id: changing the id must NOT
//     leave the stale, pre-update-resolved name
//     pinned, since the PUT response resolves the name for the NEW id
//     differently.
//
// T must be a concrete attr.Value-implementing type that Config/State's
// reflection-based GetAttribute can decode into (e.g. types.List,
// types.Int64) -- see the callers below for the shapes currently needed.
type followsDriverModifier[T attr.Value] struct {
	driverPath  path.Path
	description string
}

func (m followsDriverModifier[T]) Description(_ context.Context) string {
	return m.description
}

func (m followsDriverModifier[T]) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m followsDriverModifier[T]) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return
	}
	if req.AttributeState.IsNull() {
		return
	}
	if !resp.AttributePlan.IsUnknown() {
		return
	}
	if req.AttributeConfig.IsUnknown() {
		return
	}

	var driverConfig, driverState T
	if diags := req.Config.GetAttribute(ctx, m.driverPath, &driverConfig); diags.HasError() {
		return
	}
	if diags := req.State.GetAttribute(ctx, m.driverPath, &driverState); diags.HasError() {
		return
	}

	switch {
	case driverConfig.IsUnknown():
		// Cannot yet tell whether the driver is changing (it depends on
		// another not-yet-applied value) -- be conservative and leave
		// this attribute unknown too.
		return
	case driverConfig.IsNull():
		// Driver undeclared: it will resolve to the prior state value via
		// its own plan modifier, so it is NOT changing.
		resp.AttributePlan = req.AttributeState
	case !driverState.IsNull() && driverConfig.Equal(driverState):
		// Driver explicitly re-declared with its current value: not
		// changing.
		resp.AttributePlan = req.AttributeState
	default:
		// Driver is changing (newly declared, or declared with a value
		// different from current state) -- leave this attribute Unknown
		// so the server's post-update response is free to set the new
		// value.
	}
}

// sameListEntryStateModifier is the plan modifier for an Optional+Computed
// attribute nested inside a list-nested attribute (regexes,
// metadata_fields, policies.*_key_algorithms). It works like
// tfsdk.UseStateForUnknown(), but only when the list entry it belongs to
// is the same entry as the prior state entry at that position.
//
// tfsdk.UseStateForUnknown() is not safe on these attributes. The framework
// runs a nested attribute's plan modifiers against the prior state AT THE
// SAME LIST INDEX. When the practitioner inserts, removes or reorders
// entries, the prior state entry at index i is a different entry, so an
// undeclared attribute was planned to another entry's value. Update() never
// sent that value (it builds the PUT from config), so Command's
// full-replace PUT stored its own default and Terraform failed the apply
// with "Provider produced inconsistent result after apply".
//
// "Same entry" means every identity attribute (the entry's Required
// attributes: subject_part+regex, metadata_id, name) is known and equal in
// config and in prior state at this index. Only then is the prior value
// carried forward. Update() sends that carried value (see
// carryPlannedNestedComputedValues), so an attribute that was removed from
// an unchanged entry keeps its current value, like the other
// Optional+Computed attributes of this resource. Otherwise the plan stays
// unknown ("known after apply") and Command's response sets the value.
//
// The modifier only replaces an unknown plan. With no change anywhere in the
// resource the framework does not mark anything unknown, so a no-op plan
// shows no diff either way.
type sameListEntryStateModifier struct {
	identityAttributes []string
}

var (
	regexEntryStateModifier         = sameListEntryStateModifier{identityAttributes: []string{"subject_part", "regex"}}
	metadataFieldEntryStateModifier = sameListEntryStateModifier{identityAttributes: []string{"metadata_id"}}
	algorithmEntryStateModifier     = sameListEntryStateModifier{identityAttributes: []string{"name"}}
)

func (m sameListEntryStateModifier) Description(_ context.Context) string {
	return fmt.Sprintf(
		"Uses the prior state value when the list entry at this position has the same %s in the configuration and in the prior state; otherwise the value is unknown until apply.",
		strings.Join(m.identityAttributes, " and "),
	)
}

func (m sameListEntryStateModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m sameListEntryStateModifier) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return
	}
	if req.AttributeState.IsNull() || req.AttributeState.IsUnknown() {
		return
	}
	if !resp.AttributePlan.IsUnknown() || req.AttributeConfig.IsUnknown() {
		return
	}
	if sameListEntry(ctx, req.Config, req.State, req.AttributePath.ParentPath(), m.identityAttributes) {
		resp.AttributePlan = req.AttributeState
	}
}

// sameListEntry reports whether the list entry at entryPath has the same,
// known identity attributes in config and in prior state.
func sameListEntry(ctx context.Context, config tfsdk.Config, state tfsdk.State, entryPath path.Path, identity []string) bool {
	var configEntry, stateEntry types.Object
	if d := config.GetAttribute(ctx, entryPath, &configEntry); d.HasError() {
		return false
	}
	if d := state.GetAttribute(ctx, entryPath, &stateEntry); d.HasError() {
		return false
	}
	if configEntry.Null || configEntry.Unknown || stateEntry.Null || stateEntry.Unknown {
		return false
	}
	for _, name := range identity {
		cv, okC := configEntry.Attrs[name]
		sv, okS := stateEntry.Attrs[name]
		if !okC || !okS || cv.IsNull() || cv.IsUnknown() || !cv.Equal(sv) {
			return false
		}
	}
	return true
}

// carryPlannedNestedComputedValues copies the planned value of each
// undeclared Optional+Computed attribute of a regexes, metadata_fields or
// policies.*_key_algorithms entry into cfg, which Update() decoded from
// config. sameListEntryStateModifier plans such an attribute to its prior
// state value; without this copy the PUT would leave it out, Command would
// store its default, and the result would not match the plan. A planned
// value that is still unknown is left out of the PUT as before. A list whose
// planned value cannot be decoded (for example an unknown list) is skipped.
func carryPlannedNestedComputedValues(ctx context.Context, planned tfsdk.Plan, cfg *KeyfactorEnrollmentPatternState) {
	if cfg.Regexes != nil {
		var p []EnrollmentPatternResourceRegex
		if d := planned.GetAttribute(ctx, path.Root("regexes"), &p); !d.HasError() {
			mergePlannedRegexes(cfg.Regexes, p)
		}
	}
	if cfg.MetadataFields != nil {
		var p []EnrollmentPatternResourceMetadataField
		if d := planned.GetAttribute(ctx, path.Root("metadata_fields"), &p); !d.HasError() {
			mergePlannedMetadataFields(cfg.MetadataFields, p)
		}
	}
	if cfg.Policies != nil {
		if cfg.Policies.PrimaryKeyAlgorithms != nil {
			var p []EnrollmentPatternResourceAlgorithm
			if d := planned.GetAttribute(ctx, path.Root("policies").AtName("primary_key_algorithms"), &p); !d.HasError() {
				mergePlannedAlgorithms(cfg.Policies.PrimaryKeyAlgorithms, p)
			}
		}
		if cfg.Policies.AlternativeKeyAlgorithms != nil {
			var p []EnrollmentPatternResourceAlgorithm
			if d := planned.GetAttribute(ctx, path.Root("policies").AtName("alternative_key_algorithms"), &p); !d.HasError() {
				mergePlannedAlgorithms(cfg.Policies.AlternativeKeyAlgorithms, p)
			}
		}
	}
}

// plannedOverNull returns planned when the config value is null and the
// planned value is known and non-null; otherwise it returns cfg unchanged.
func plannedOverNull[T attr.Value](cfg, planned T) T {
	if cfg.IsNull() && !planned.IsNull() && !planned.IsUnknown() {
		return planned
	}
	return cfg
}

// mergePlannedRegexes fills cfg's undeclared error/case_sensitive values
// from the planned entry at the same index, when that entry is the same
// entry (same subject_part and regex).
func mergePlannedRegexes(cfg, planned []EnrollmentPatternResourceRegex) {
	for i := range cfg {
		if i >= len(planned) || !cfg[i].SubjectPart.Equal(planned[i].SubjectPart) || !cfg[i].Regex.Equal(planned[i].Regex) {
			continue
		}
		cfg[i].Error = plannedOverNull(cfg[i].Error, planned[i].Error)
		cfg[i].CaseSensitive = plannedOverNull(cfg[i].CaseSensitive, planned[i].CaseSensitive)
	}
}

// mergePlannedMetadataFields -- see mergePlannedRegexes; the identity is
// metadata_id.
func mergePlannedMetadataFields(cfg, planned []EnrollmentPatternResourceMetadataField) {
	for i := range cfg {
		if i >= len(planned) || !cfg[i].MetadataId.Equal(planned[i].MetadataId) {
			continue
		}
		cfg[i].DefaultValue = plannedOverNull(cfg[i].DefaultValue, planned[i].DefaultValue)
		cfg[i].Validation = plannedOverNull(cfg[i].Validation, planned[i].Validation)
		cfg[i].Enrollment = plannedOverNull(cfg[i].Enrollment, planned[i].Enrollment)
		cfg[i].Message = plannedOverNull(cfg[i].Message, planned[i].Message)
		cfg[i].CaseSensitive = plannedOverNull(cfg[i].CaseSensitive, planned[i].CaseSensitive)
	}
}

// mergePlannedAlgorithms -- see mergePlannedRegexes; the identity is name.
func mergePlannedAlgorithms(cfg, planned []EnrollmentPatternResourceAlgorithm) {
	for i := range cfg {
		if i >= len(planned) || !cfg[i].Name.Equal(planned[i].Name) {
			continue
		}
		cfg[i].BitLengths = plannedOverNull(cfg[i].BitLengths, planned[i].BitLengths)
		cfg[i].Curves = plannedOverNull(cfg[i].Curves, planned[i].Curves)
	}
}

// templateDefaultFollowsForceModifier resolves template_default's plan the
// way tfsdk.UseStateForUnknown() would (prior state value carried forward)
// EXCEPT when force_template_default is genuinely being invoked this apply
// (a known, true config value), in which case template_default plans to a
// KNOWN `true` directly.
//
// Verified live against kfclab: Command's PUT/POST body value for
// TemplateDefault takes precedence over the forceTemplateDefault query
// param -- declaring ONLY force_template_default = true, with
// template_default left undeclared (and therefore pinned by
// tfsdk.UseStateForUnknown() to its prior, non-default state value), sends
// body TemplateDefault=false alongside forceTemplateDefault=true on the
// wire, which Command silently treats as a no-op (confirmed: neither this
// pattern nor the template's existing default pattern changed). Create()/
// Update() now force plan.TemplateDefault to true whenever
// force_template_default is genuinely true (see the comment above each
// CRUD path's `plan.TemplateDefault = types.Bool{Value: true}` override),
// and live testing confirms Command then deterministically honors that
// body value -- so this modifier plans the SAME known `true` rather than
// Unknown. Planning Unknown here was an earlier version's approach and
// reintroduced the identical perpetual-diff bug class the alwaysUnknownModifier
// removal already documents for force_template_default itself: as long as
// force_template_default stayed declared true,
// every subsequent plan showed "template_default = ... -> (known after
// apply)" forever, even with nothing left to actually change. Planning a
// known value both avoids that AND surfaces the real change (e.g. "false ->
// true") in `terraform plan` output instead of hiding it behind a
// placeholder. This modifier is the template_default-specific counterpart
// to followsDriverModifier[T]: instead of comparing a driver's
// config-vs-state equality, it checks force_template_default's OWN config
// value directly, since that's what actually triggers the override in
// Create()/Update().
type templateDefaultFollowsForceModifier struct{}

func (m templateDefaultFollowsForceModifier) Description(_ context.Context) string {
	return "Uses the prior state value unless force_template_default is true this apply, in which case this attribute plans to true directly."
}

func (m templateDefaultFollowsForceModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m templateDefaultFollowsForceModifier) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return
	}

	var forceConfig types.Bool
	if diags := req.Config.GetAttribute(ctx, path.Root("force_template_default"), &forceConfig); diags.HasError() {
		return
	}
	if !forceConfig.Null && !forceConfig.Unknown && forceConfig.Value {
		// force_template_default is genuinely being invoked this apply --
		// Create()/Update() force the request body's TemplateDefault to
		// true (see the comment above each CRUD path's override), and
		// live testing against kfclab confirms Command honors a body
		// value of true unconditionally (demoting whichever pattern
		// previously held default status). Plan a KNOWN `true` directly,
		// not Unknown: the response is deterministically true in this
		// branch, and planning a known value (rather than Unknown) is
		// also what keeps this stable across repeated applies -- an
		// earlier version of this modifier planned Unknown here, which
		// produced "template_default = ... -> (known after apply)" on
		// EVERY subsequent plan for as long as force_template_default
		// stayed declared true, even once nothing was actually changing
		// anymore (the same perpetual-diff bug class documented on
		// alwaysUnknownModifier's removal for force_template_default
		// itself).
		resp.AttributePlan = types.Bool{Value: true}
		return
	}

	// Not forced -- behave exactly like tfsdk.UseStateForUnknown().
	if req.AttributeState.IsNull() {
		return
	}
	if !resp.AttributePlan.IsUnknown() {
		return
	}
	if req.AttributeConfig.IsUnknown() {
		return
	}
	resp.AttributePlan = req.AttributeState
}

// enrollmentPatternAssociatedRolesToState converts the server's
// AssociatedRoles response into state. AssociatedRoles is a plain
// (non-nullable-wrapper) []T on EnrollmentPatternsEnrollmentPatternResponse
// (`json:"AssociatedRoles,omitempty"`), so it is Go-nil only when the
// server's JSON omits the key entirely; an explicit `[]` decodes to a
// non-nil, zero-length slice. Building the result by appending onto a
// nil-initialized Go slice collapses that non-nil-but-empty case back to nil
// regardless, which the framework's reflection layer encodes as a null list
// -- clobbering a known non-null empty-list plan value and crashing the
// apply with "Provider produced inconsistent result after apply." Uses
// make(..., 0, len) to avoid this.
func enrollmentPatternAssociatedRolesToState(roles []v1.EnrollmentPatternsEnrollmentPatternAssociatedRoleResponse) []EnrollmentPatternResourceRole {
	if roles == nil {
		return nil
	}
	result := make([]EnrollmentPatternResourceRole, 0, len(roles))
	for _, role := range roles {
		result = append(
			result, EnrollmentPatternResourceRole{
				Id:   int32PtrToTfInt64(role.Id),
				Name: nullableStringToTfString(role.Name),
			},
		)
	}
	return result
}

// enrollmentPatternAssociatedRoleNamesToSet derives associated_role_names
// directly from the same AssociatedRoles expansion the server returns,
// rather than preserving whatever was last written to Terraform state --
// see KeyfactorEnrollmentPatternState's doc comment for why a Set (not a
// List) makes this safe regardless of the expansion's actual order. Mirrors
// nil-vs-non-nil-empty handling: a Go-nil response slice (server omitted the
// field entirely) resolves to a proper Null Set with ElemType set (NOT the
// Go zero-value types.Set{}, which the framework's encoder rejects with
// "cannot convert Set to tftypes.Value if ElemType field is not set").
func enrollmentPatternAssociatedRoleNamesToSet(roles []v1.EnrollmentPatternsEnrollmentPatternAssociatedRoleResponse) types.Set {
	if roles == nil {
		return types.Set{Null: true, ElemType: types.StringType}
	}
	elems := make([]attr.Value, 0, len(roles))
	for _, role := range roles {
		if name := role.Name.Get(); name != nil {
			elems = append(elems, types.String{Value: *name})
		}
	}
	return types.Set{Elems: elems, ElemType: types.StringType}
}

// enrollmentPatternCAIdsToSet derives certificate_authority_ids from the
// server's CertificateAuthorities expansion. A nil response slice (server
// omitted the field) resolves to a proper Null Set with ElemType set.
func enrollmentPatternCAIdsToSet(cas []v1.EnrollmentPatternsEnrollmentPatternCAResponse) types.Set {
	if cas == nil {
		return types.Set{Null: true, ElemType: types.Int64Type}
	}
	elems := make([]attr.Value, 0, len(cas))
	for _, ca := range cas {
		if ca.Id != nil {
			elems = append(elems, types.Int64{Value: int64(*ca.Id)})
		}
	}
	return types.Set{Elems: elems, ElemType: types.Int64Type}
}

// enrollmentPatternResponseToState maps the shared Create/Update/GetById
// response shape (EnrollmentPatternsEnrollmentPatternResponse) onto Terraform
// state. Callers are responsible for re-applying ForceTemplateDefault, which
// this function cannot populate from any response (Command never persists
// it -- it's a one-shot directive, not a stored setting).
// Both AssociatedRoleNames and CertificateAuthorityIds are derived here from
// the server response -- see KeyfactorEnrollmentPatternState's doc comment
// for the full Set-based design rationale.
func enrollmentPatternResponseToState(resp *v1.EnrollmentPatternsEnrollmentPatternResponse) KeyfactorEnrollmentPatternState {
	state := KeyfactorEnrollmentPatternState{}

	if resp.Id != nil {
		state.ID = types.Int64{Value: int64(*resp.Id)}
	} else {
		state.ID = types.Int64{Null: true}
	}
	state.Name = nullableStringToTfString(resp.Name)
	state.Description = nullableStringToTfString(resp.Description)

	state.Template = enrollmentPatternTemplateResponseToState(resp.Template)
	if resp.Template != nil && resp.Template.Id != nil {
		state.TemplateId = types.Int64{Value: int64(*resp.Template.Id)}
	} else {
		state.TemplateId = types.Int64{Null: true}
	}

	state.TemplateDefault = boolPtrToTfBool(resp.TemplateDefault)
	state.UseADPermissions = boolPtrToTfBool(resp.UseADPermissions)

	state.AssociatedRoleNames = enrollmentPatternAssociatedRoleNamesToSet(resp.AssociatedRoles)
	state.AssociatedRoles = enrollmentPatternAssociatedRolesToState(resp.AssociatedRoles)

	state.CertificateAuthorityIds = enrollmentPatternCAIdsToSet(resp.CertificateAuthorities)
	state.CertificateAuthorities = enrollmentPatternCAsToState(resp.CertificateAuthorities)

	state.AllowedEnrollmentTypes = enumPtrToTfInt64(resp.AllowedEnrollmentTypes)

	state.Regexes = enrollmentPatternRegexesToState(resp.Regexes)
	state.MetadataFields = enrollmentPatternMetadataFieldsToState(resp.MetadataFields)

	state.RestrictCAs = boolPtrToTfBool(resp.RestrictCAs)

	state.Policies = enrollmentPatternPolicyResponseToState(resp.Policies)

	state.Defaults = enrollmentPatternDefaultsToState(resp.Defaults)
	state.EnrollmentFields = enrollmentPatternFieldsToState(resp.EnrollmentFields)

	return state
}

// ---------------------------------------------------------------------------
// State -> Request conversion
// ---------------------------------------------------------------------------

// buildEnrollmentPatternPolicyRequest is always called, even when plan is
// nil, because Command 25.5.x rejects Create/Update requests that omit
// Policies entirely (error 0xA0F00003) -- see EnrollmentPatternsEnrollment-
// PatternCreateRequest.Policies, which has no `omitempty` tag and is a value
// (not pointer) field, so a zero-value struct still serializes as `{}`.
func buildEnrollmentPatternPolicyRequest(ctx context.Context, p *EnrollmentPatternResourcePolicy) v1.EnrollmentPatternsEnrollmentPatternPolicyRequest {
	req := v1.EnrollmentPatternsEnrollmentPatternPolicyRequest{}
	if p == nil {
		return req
	}
	if !p.AllowKeyReuse.Null && !p.AllowKeyReuse.Unknown {
		req.SetAllowKeyReuse(p.AllowKeyReuse.Value)
	}
	if !p.AllowWildcards.Null && !p.AllowWildcards.Unknown {
		req.SetAllowWildcards(p.AllowWildcards.Value)
	}
	if !p.RFCEnforcement.Null && !p.RFCEnforcement.Unknown {
		req.SetRFCEnforcement(p.RFCEnforcement.Value)
	}
	if !p.CertificateOwnerRole.Null && !p.CertificateOwnerRole.Unknown {
		role := v1.CSSCMSCoreEnumsTemplateCertificateOwnerRole(int32(p.CertificateOwnerRole.Value))
		req.CertificateOwnerRole = &role
	}
	if !p.DefaultCertificateOwnerRoleId.Null && !p.DefaultCertificateOwnerRoleId.Unknown {
		req.SetDefaultCertificateOwnerRoleId(int32(p.DefaultCertificateOwnerRoleId.Value))
	}
	// default_certificate_owner_role_name is Computed-only (server-derived);
	// there is no plan-side value to send.
	if !p.DefaultCertificateOwnerOverride.Null && !p.DefaultCertificateOwnerOverride.Unknown {
		req.SetDefaultCertificateOwnerOverride(p.DefaultCertificateOwnerOverride.Value)
	}
	// nil vs non-nil-empty matters here: the generated request models'
	// ToMap()/MarshalJSON() (see model_enrollment_patterns_enrollment_
	// pattern_policy_request.go) include a list field in the request body
	// whenever it is non-nil -- even zero-length -- and omit it only when
	// it is Go-nil. That means a non-nil empty slice IS how this SDK
	// expresses "explicitly clear this list back to empty" (unlike a
	// struct's own `encoding/json:"...,omitempty"` tag, which these
	// generated types don't actually rely on for marshaling). Gating on
	// `len(p.X) > 0` (the bug -- fixed here) treated a plan-declared empty
	// list (`primary_key_algorithms = []`) identically to an undeclared
	// one, silently omitting the field from the request instead of
	// clearing it server-side -- see
	// TestUnitBuildEnrollmentPatternPolicyRequestPreservesEmptyAlgorithmLists.
	if p.PrimaryKeyAlgorithms != nil {
		req.SetPrimaryKeyAlgorithms(buildAlgorithmDataRequestV2List(ctx, p.PrimaryKeyAlgorithms))
	}
	if p.AlternativeKeyAlgorithms != nil {
		req.SetAlternativeKeyAlgorithms(buildAlgorithmDataRequestV2List(ctx, p.AlternativeKeyAlgorithms))
	}
	return req
}

// buildAlgorithmDataRequestV2List preserves the nil-vs-non-nil-empty
// distinction of its input: a non-nil algos (even zero-length) must produce
// a non-nil result, or buildEnrollmentPatternPolicyRequest's `!= nil` gate
// above would be defeated by this function silently collapsing it back to
// nil (the same append-onto-nil-slice bug already fixed for the response
// conversion helpers above).
func buildAlgorithmDataRequestV2List(ctx context.Context, algos []EnrollmentPatternResourceAlgorithm) []v1.EnrollmentPatternsAlgorithmsAlgorithmDataRequestV2 {
	if algos == nil {
		return nil
	}
	result := make([]v1.EnrollmentPatternsAlgorithmsAlgorithmDataRequestV2, 0, len(algos))
	for _, a := range algos {
		entry := v1.EnrollmentPatternsAlgorithmsAlgorithmDataRequestV2{Name: a.Name.Value}
		if !a.BitLengths.Null && !a.BitLengths.Unknown {
			var lengths []int64
			a.BitLengths.ElementsAs(ctx, &lengths, false)
			for _, l := range lengths {
				entry.BitLengths = append(entry.BitLengths, int32(l))
			}
		}
		if !a.Curves.Null && !a.Curves.Unknown {
			var curves []string
			a.Curves.ElementsAs(ctx, &curves, false)
			entry.Curves = curves
		}
		result = append(result, entry)
	}
	return result
}

// buildEnrollmentPatternRegexesRequest preserves the nil-vs-non-nil-empty
// distinction of its input -- see buildAlgorithmDataRequestV2List's doc
// comment; a non-nil plan (even zero-length) must produce a non-nil result
// so the request models' ToMap() includes an explicit `"Regexes": []`
// instead of omitting the field.
func buildEnrollmentPatternRegexesRequest(plan []EnrollmentPatternResourceRegex) []v1.EnrollmentPatternsEnrollmentPatternRegexesRequest {
	if plan == nil {
		return nil
	}
	result := make([]v1.EnrollmentPatternsEnrollmentPatternRegexesRequest, 0, len(plan))
	for _, rx := range plan {
		entry := v1.EnrollmentPatternsEnrollmentPatternRegexesRequest{}
		entry.SetSubjectPart(rx.SubjectPart.Value)
		if !rx.Regex.Null && !rx.Regex.Unknown {
			entry.SetRegex(rx.Regex.Value)
		}
		if !rx.Error.Null && !rx.Error.Unknown {
			entry.SetError(rx.Error.Value)
		}
		if !rx.CaseSensitive.Null && !rx.CaseSensitive.Unknown {
			entry.SetCaseSensitive(rx.CaseSensitive.Value)
		}
		result = append(result, entry)
	}
	return result
}

// buildEnrollmentPatternMetadataFieldsRequest -- see
// buildEnrollmentPatternRegexesRequest's doc comment; identical
// nil-vs-non-nil-empty preservation for MetadataFields.
func buildEnrollmentPatternMetadataFieldsRequest(plan []EnrollmentPatternResourceMetadataField) []v1.EnrollmentPatternsEnrollmentPatternMetadataFieldRequest {
	if plan == nil {
		return nil
	}
	result := make([]v1.EnrollmentPatternsEnrollmentPatternMetadataFieldRequest, 0, len(plan))
	for _, mf := range plan {
		entry := v1.EnrollmentPatternsEnrollmentPatternMetadataFieldRequest{}
		entry.SetMetadataId(int32(mf.MetadataId.Value))
		if !mf.DefaultValue.Null && !mf.DefaultValue.Unknown {
			entry.SetDefaultValue(mf.DefaultValue.Value)
		}
		if !mf.Validation.Null && !mf.Validation.Unknown {
			entry.SetValidation(mf.Validation.Value)
		}
		if !mf.Enrollment.Null && !mf.Enrollment.Unknown {
			entry.SetEnrollment(v1.CSSCMSCoreEnumsMetadataTypeEnrollment(int32(mf.Enrollment.Value)))
		}
		if !mf.Message.Null && !mf.Message.Unknown {
			entry.SetMessage(mf.Message.Value)
		}
		if !mf.CaseSensitive.Null && !mf.CaseSensitive.Unknown {
			entry.SetCaseSensitive(mf.CaseSensitive.Value)
		}
		result = append(result, entry)
	}
	return result
}

// buildEnrollmentPatternDefaultsRequest -- see
// buildEnrollmentPatternRegexesRequest's doc comment; identical
// nil-vs-non-nil-empty preservation for Defaults.
func buildEnrollmentPatternDefaultsRequest(plan []EnrollmentPatternResourceDefault) []v1.EnrollmentPatternsEnrollmentPatternDefaultRequest {
	if plan == nil {
		return nil
	}
	result := make([]v1.EnrollmentPatternsEnrollmentPatternDefaultRequest, 0, len(plan))
	for _, d := range plan {
		entry := v1.EnrollmentPatternsEnrollmentPatternDefaultRequest{}
		entry.SetSubjectPart(d.SubjectPart.Value)
		entry.SetValue(d.Value.Value)
		result = append(result, entry)
	}
	return result
}

// buildEnrollmentPatternFieldsRequest -- see
// buildEnrollmentPatternRegexesRequest's doc comment; identical
// nil-vs-non-nil-empty preservation for EnrollmentFields.
func buildEnrollmentPatternFieldsRequest(ctx context.Context, plan []EnrollmentPatternResourceField) []v1.EnrollmentPatternsEnrollmentPatternFieldRequest {
	if plan == nil {
		return nil
	}
	result := make([]v1.EnrollmentPatternsEnrollmentPatternFieldRequest, 0, len(plan))
	for _, f := range plan {
		entry := v1.EnrollmentPatternsEnrollmentPatternFieldRequest{}
		entry.SetName(f.Name.Value)
		if !f.DataType.Null && !f.DataType.Unknown {
			entry.SetDataType(int32(f.DataType.Value))
		}
		if !f.Options.Null && !f.Options.Unknown {
			var opts []string
			f.Options.ElementsAs(ctx, &opts, false)
			entry.SetOptions(opts)
		}
		result = append(result, entry)
	}
	return result
}

// enrollmentPatternCommonSetter is the shared subset of setter methods
// implemented by both EnrollmentPatternsEnrollmentPatternCreateRequest and
// EnrollmentPatternsEnrollmentPatternRequest. It lets setEnrollmentPatternCommonFields
// populate the identical fields without duplicating the logic.
type enrollmentPatternCommonSetter interface {
	SetDescription(v string)
	SetTemplateDefault(v bool)
	SetUseADPermissions(v bool)
	SetCertificateAuthorities(v []int32)
	SetAllowedEnrollmentTypes(v int32)
	SetRegexes(v []v1.EnrollmentPatternsEnrollmentPatternRegexesRequest)
	SetMetadataFields(v []v1.EnrollmentPatternsEnrollmentPatternMetadataFieldRequest)
	SetRestrictCAs(v bool)
	SetDefaults(v []v1.EnrollmentPatternsEnrollmentPatternDefaultRequest)
	SetEnrollmentFields(v []v1.EnrollmentPatternsEnrollmentPatternFieldRequest)
}

// setEnrollmentPatternCommonFields populates the fields shared between the
// create and update request bodies. Fields unique to one request type
// (TemplateId for create, AssociatedRoles for update) are handled by the
// individual builders.
//
// nil vs non-nil-empty (NOT len > 0) is the deliberate gate on list fields --
// see buildEnrollmentPatternPolicyRequest's doc comment for why: the request
// models' ToMap() sends an explicit `[]` for any non-nil list, so a
// plan-declared empty list (e.g. `regexes = []`) must reach the setter with a
// non-nil empty slice to actually clear the field server-side.
func setEnrollmentPatternCommonFields(ctx context.Context, req enrollmentPatternCommonSetter, plan KeyfactorEnrollmentPatternState) {
	if !plan.Description.Null && !plan.Description.Unknown {
		req.SetDescription(plan.Description.Value)
	}
	if !plan.TemplateDefault.Null && !plan.TemplateDefault.Unknown {
		req.SetTemplateDefault(plan.TemplateDefault.Value)
	}
	if !plan.UseADPermissions.Null && !plan.UseADPermissions.Unknown {
		req.SetUseADPermissions(plan.UseADPermissions.Value)
	}
	if caIds := tfSetToInt32Slice(ctx, plan.CertificateAuthorityIds); caIds != nil {
		req.SetCertificateAuthorities(caIds)
	}
	if !plan.AllowedEnrollmentTypes.Null && !plan.AllowedEnrollmentTypes.Unknown {
		req.SetAllowedEnrollmentTypes(int32(plan.AllowedEnrollmentTypes.Value))
	}
	if plan.Regexes != nil {
		req.SetRegexes(buildEnrollmentPatternRegexesRequest(plan.Regexes))
	}
	if plan.MetadataFields != nil {
		req.SetMetadataFields(buildEnrollmentPatternMetadataFieldsRequest(plan.MetadataFields))
	}
	if !plan.RestrictCAs.Null && !plan.RestrictCAs.Unknown {
		req.SetRestrictCAs(plan.RestrictCAs.Value)
	}
	if plan.Defaults != nil {
		req.SetDefaults(buildEnrollmentPatternDefaultsRequest(plan.Defaults))
	}
	if plan.EnrollmentFields != nil {
		req.SetEnrollmentFields(buildEnrollmentPatternFieldsRequest(ctx, plan.EnrollmentFields))
	}
}

// buildEnrollmentPatternCreateRequest builds the POST /EnrollmentPatterns
// body. template_id/name/policies are always sent (Template and Name are
// required scalar fields on the SDK struct; Policies per the "always send
// Policies" note on buildEnrollmentPatternPolicyRequest).
func buildEnrollmentPatternCreateRequest(ctx context.Context, plan KeyfactorEnrollmentPatternState) v1.EnrollmentPatternsEnrollmentPatternCreateRequest {
	req := *v1.NewEnrollmentPatternsEnrollmentPatternCreateRequest(
		int32(plan.TemplateId.Value), plan.Name.Value, buildEnrollmentPatternPolicyRequest(ctx, plan.Policies),
	)
	setEnrollmentPatternCommonFields(ctx, &req, plan)
	if roles := tfSetToStringSlice(ctx, plan.AssociatedRoleNames); roles != nil {
		req.SetAssociatedRoles(roles)
	}
	return req
}

// buildEnrollmentPatternUpdateRequest builds the PUT /EnrollmentPatterns/{id}
// body. There is no Template field -- the template is immutable after create
// (enforced by template_id's RequiresReplace plan modifier).
//
// Associated roles are sourced from plan.AssociatedRoleNames (the
// authoritative config value, or its preserved fallback from the pre-update
// GET set by preserveUndeclaredEnrollmentPatternFields when config leaves
// the field undeclared). When the set is nil/unknown, no roles are sent and
// Command's default applies.
func buildEnrollmentPatternUpdateRequest(ctx context.Context, plan KeyfactorEnrollmentPatternState) v1.EnrollmentPatternsEnrollmentPatternRequest {
	req := *v1.NewEnrollmentPatternsEnrollmentPatternRequest(
		plan.Name.Value, buildEnrollmentPatternPolicyRequest(ctx, plan.Policies),
	)
	setEnrollmentPatternCommonFields(ctx, &req, plan)
	if roles := tfSetToStringSlice(ctx, plan.AssociatedRoleNames); roles != nil {
		req.SetAssociatedRoles(roles)
	}
	return req
}

// enrollmentPatternRoleNamesAuthoritative reports whether Update() should send
// the PLAN's associated_role_names verbatim in the PUT, as opposed to the
// roles from the fresh pre-PUT GET.
//
// Only an explicitly declared AND changed value is authoritative:
//   - config null (undeclared): the plan merely carries prior state forward
//     (useStateOrNullModifier), so it is a stale snapshot -> not authoritative.
//   - config declared but plan == prior state (value unchanged, or pinned to
//     state by lifecycle { ignore_changes = [associated_role_names] }, which
//     Terraform Core implements by substituting prior state into the plan) ->
//     not authoritative.
//   - config declared and plan != prior state (including a config that is still
//     unknown at plan time) -> authoritative.
//
// This exists so keyfactor_enrollment_pattern_role_binding changes made after
// the refresh (same apply or concurrent) are not clobbered by a stale PUT.
func enrollmentPatternRoleNamesAuthoritative(config, plan, state types.Set) bool {
	if config.Null {
		return false
	}
	return !plan.Equal(state)
}

// preserveUndeclaredEnrollmentPatternFields extends the same read-modify-
// write pattern used by preserveUndeclaredTemplateFields (resource_keyfactor_
// certificate_template.go) to this resource: PUT /EnrollmentPatterns/
// {id} is a full-replace endpoint, so any Optional+Computed field left
// Null/Unknown on plan would otherwise be omitted from the request and
// cleared server-side instead of left unchanged. current must come from a
// GET performed immediately before the update (see Update()).
//
// AssociatedRoleNames/CertificateAuthorityIds ARE handled here, like every
// other field: enrollmentPatternResponseToState derives both directly
// from this same fresh GET's AssociatedRoles/CertificateAuthorities
// expansion (see its doc comment and KeyfactorEnrollmentPatternState's doc
// comment), so `c.AssociatedRoleNames`/`c.CertificateAuthorityIds` reflect
// the server's actual current membership at the moment of this Update()
// call -- a strictly better fallback than this resource's own, potentially
// stale, prior Terraform state.
func preserveUndeclaredEnrollmentPatternFields(
	plan *KeyfactorEnrollmentPatternState,
	current *v1.EnrollmentPatternsEnrollmentPatternResponse,
) {
	if current == nil {
		return
	}
	c := enrollmentPatternResponseToState(current)

	if plan.AssociatedRoleNames.Null || plan.AssociatedRoleNames.Unknown {
		plan.AssociatedRoleNames = c.AssociatedRoleNames
	}
	if plan.CertificateAuthorityIds.Null || plan.CertificateAuthorityIds.Unknown {
		plan.CertificateAuthorityIds = c.CertificateAuthorityIds
	}
	if plan.Description.Null || plan.Description.Unknown {
		plan.Description = c.Description
	}
	if plan.TemplateDefault.Null || plan.TemplateDefault.Unknown {
		plan.TemplateDefault = c.TemplateDefault
	}
	if plan.UseADPermissions.Null || plan.UseADPermissions.Unknown {
		plan.UseADPermissions = c.UseADPermissions
	}
	if plan.AllowedEnrollmentTypes.Null || plan.AllowedEnrollmentTypes.Unknown {
		plan.AllowedEnrollmentTypes = c.AllowedEnrollmentTypes
	}
	if plan.RestrictCAs.Null || plan.RestrictCAs.Unknown {
		plan.RestrictCAs = c.RestrictCAs
	}
	if plan.Regexes == nil {
		plan.Regexes = c.Regexes
	}
	if plan.MetadataFields == nil {
		plan.MetadataFields = c.MetadataFields
	}
	if plan.Defaults == nil {
		plan.Defaults = c.Defaults
	}
	if plan.EnrollmentFields == nil {
		plan.EnrollmentFields = c.EnrollmentFields
	}

	if plan.Policies == nil {
		plan.Policies = c.Policies
	} else if c.Policies != nil {
		pp, cp := plan.Policies, c.Policies
		if pp.AllowKeyReuse.Null || pp.AllowKeyReuse.Unknown {
			pp.AllowKeyReuse = cp.AllowKeyReuse
		}
		if pp.AllowWildcards.Null || pp.AllowWildcards.Unknown {
			pp.AllowWildcards = cp.AllowWildcards
		}
		if pp.RFCEnforcement.Null || pp.RFCEnforcement.Unknown {
			pp.RFCEnforcement = cp.RFCEnforcement
		}
		if pp.CertificateOwnerRole.Null || pp.CertificateOwnerRole.Unknown {
			pp.CertificateOwnerRole = cp.CertificateOwnerRole
		}
		if pp.DefaultCertificateOwnerRoleId.Null || pp.DefaultCertificateOwnerRoleId.Unknown {
			pp.DefaultCertificateOwnerRoleId = cp.DefaultCertificateOwnerRoleId
		}
		if pp.DefaultCertificateOwnerOverride.Null || pp.DefaultCertificateOwnerOverride.Unknown {
			pp.DefaultCertificateOwnerOverride = cp.DefaultCertificateOwnerOverride
		}
		if pp.PrimaryKeyAlgorithms == nil {
			pp.PrimaryKeyAlgorithms = cp.PrimaryKeyAlgorithms
		}
		if pp.AlternativeKeyAlgorithms == nil {
			pp.AlternativeKeyAlgorithms = cp.AlternativeKeyAlgorithms
		}
		// Always server-derived; never plan-settable.
		pp.DefaultCertificateOwnerRoleName = cp.DefaultCertificateOwnerRoleName
	}
}

// ---------------------------------------------------------------------------
// Config validation
// ---------------------------------------------------------------------------

// ValidateConfig rejects config-time constraint violations before plan/apply
// ever runs -- see validateEnrollmentPatternConfigConstraints for the checks
// performed. Follows the same pattern as resourceCertificateAuthority.
// ValidateConfig (resource_keyfactor_certificate_authority.go).
func (r resourceEnrollmentPattern) ValidateConfig(
	ctx context.Context,
	request tfsdk.ValidateResourceConfigRequest,
	response *tfsdk.ValidateResourceConfigResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPattern.ValidateConfig")

	config, diags := enrollmentPatternValidateConfigInputs(ctx, request.Config)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	response.Diagnostics.Append(validateEnrollmentPatternConfigConstraints(config)...)

	LogFunctionExit(ctx, "resourceEnrollmentPattern.ValidateConfig")
}

// enrollmentPatternValidateConfigInputs reads only the attributes that
// validateEnrollmentPatternConfigConstraints checks, each into its own
// attr.Value-typed field (types.Bool / types.Set), and leaves every other
// field of the returned model at its Go zero value.
//
// It deliberately does NOT decode the whole configuration with
// request.Config.Get into KeyfactorEnrollmentPatternState: that model holds
// regexes, metadata_fields, policies and the policies.*_key_algorithms lists
// as Go slices/struct pointers, which cannot represent an unknown value.
// During `terraform validate` (and the validate step of plan) input
// variables, locals derived from them, and values chained from other
// resources are unknown, so a variable-driven list made the whole decode
// fail with "Value Conversion Error ... unhandled unknown value" before any
// check ran. Reading the root attributes individually keeps an unknown in
// those lists from affecting validation at all; an unknown value in one of
// the checked attributes stays Unknown in its types.* field, which the
// constraint checks already skip. Terraform calls ValidateConfig again once
// the values are known.
func enrollmentPatternValidateConfigInputs(ctx context.Context, config tfsdk.Config) (KeyfactorEnrollmentPatternState, diag.Diagnostics) {
	var (
		out   KeyfactorEnrollmentPatternState
		diags diag.Diagnostics
	)
	// A null or wholly unknown configuration has nothing to check yet.
	if config.Raw.IsNull() || !config.Raw.IsKnown() {
		return out, diags
	}
	diags.Append(config.GetAttribute(ctx, path.Root("restrict_cas"), &out.RestrictCAs)...)
	diags.Append(config.GetAttribute(ctx, path.Root("certificate_authority_ids"), &out.CertificateAuthorityIds)...)
	diags.Append(config.GetAttribute(ctx, path.Root("use_ad_permissions"), &out.UseADPermissions)...)
	diags.Append(config.GetAttribute(ctx, path.Root("associated_role_names"), &out.AssociatedRoleNames)...)
	diags.Append(config.GetAttribute(ctx, path.Root("force_template_default"), &out.ForceTemplateDefault)...)
	diags.Append(config.GetAttribute(ctx, path.Root("template_default"), &out.TemplateDefault)...)
	return out, diags
}

// validateEnrollmentPatternConfigConstraints enforces two cross-field
// constraints that this resource's own schema descriptions document:
//
//  1. restrict_cas's description states "If true, at least one CA must be
//     configured" -- reject restrict_cas=true paired with an empty/undeclared
//     certificate_authority_ids.
//  2. use_ad_permissions's description states "If false, at least one value
//     must be provided for associated_role_names" -- reject
//     use_ad_permissions=false paired with an empty/undeclared
//     associated_role_names.
//
// A third, softer case is also flagged (as a warning, not an error):
// certificate_authority_ids declared non-empty while restrict_cas is
// explicitly false. Per restrict_cas's own description, the CA restriction
// only applies "if applicable (see restrict_cas)" -- i.e. only when
// restrict_cas is true -- so declaring certificate_authority_ids without
// restrict_cas=true is very likely a config mistake (the list is silently
// inert). This is deliberately a warning rather than a hard error: unlike
// the two required-value checks above, there is no live-lab confirmation
// that Command itself rejects or even meaningfully ignores this combination,
// and forcing an error here risks rejecting an otherwise legitimate config
// that stages certificate_authority_ids ahead of a later restrict_cas=true
// change.
//
// A null/unknown value for any attribute involved is never an error (or
// warning): ValidateConfig only ever sees Config, which cannot resolve a
// value that isn't known yet (e.g. a value chained from another
// not-yet-applied resource). Only explicitly configured, known values are
// checked. Factored out of ValidateConfig so it can be unit tested directly
// against a KeyfactorEnrollmentPatternState value.
func validateEnrollmentPatternConfigConstraints(cfg KeyfactorEnrollmentPatternState) diag.Diagnostics {
	var diags diag.Diagnostics

	restrictCAsKnown := !cfg.RestrictCAs.Null && !cfg.RestrictCAs.Unknown
	caIdsKnown := !cfg.CertificateAuthorityIds.Null && !cfg.CertificateAuthorityIds.Unknown
	caIdsDeclaredNonEmpty := caIdsKnown && len(cfg.CertificateAuthorityIds.Elems) > 0
	// caIdsKnownEmpty is deliberately narrower than "null or empty": a
	// Null/Unknown certificate_authority_ids is NOT a config error on its
	// own -- per this function's own doc comment above ("A null/unknown
	// value for any attribute involved is never an error"), it means
	// "undeclared," which preserveUndeclaredEnrollmentPatternFields's
	// fallback (via Update()'s pre-update GET) explicitly supports
	// falling back to existing server-side CAs for. Only a KNOWN,
	// explicitly-empty list (`certificate_authority_ids = []`) is a
	// genuine config error here. Treating Null the same as known-empty
	// would incorrectly hard-error "requires at least one entry in
	// certificate_authority_ids" on the ordinary import-then-manage flow
	// (certificate_authority_ids is always null immediately after
	// import) even though CAs exist server-side and restrict_cas=true is
	// legitimately being preserved from state.
	caIdsKnownEmpty := caIdsKnown && len(cfg.CertificateAuthorityIds.Elems) == 0

	if restrictCAsKnown && cfg.RestrictCAs.Value && caIdsKnownEmpty {
		diags.AddAttributeError(
			path.Root("certificate_authority_ids"),
			"Missing certificate authorities for restrict_cas",
			"restrict_cas is set to true, which requires at least one entry in certificate_authority_ids.",
		)
	}

	if restrictCAsKnown && !cfg.RestrictCAs.Value && caIdsDeclaredNonEmpty {
		diags.AddAttributeWarning(
			path.Root("certificate_authority_ids"),
			"certificate_authority_ids has no effect",
			"certificate_authority_ids is declared, but restrict_cas is explicitly false, so the enrollment "+
				"pattern is not restricted to these certificate authorities. Set restrict_cas = true to enforce "+
				"this restriction, or remove certificate_authority_ids if it is not needed.",
		)
	}

	useADKnown := !cfg.UseADPermissions.Null && !cfg.UseADPermissions.Unknown
	if useADKnown && !cfg.UseADPermissions.Value {
		rolesKnown := !cfg.AssociatedRoleNames.Null && !cfg.AssociatedRoleNames.Unknown
		// rolesKnownEmpty -- see caIdsKnownEmpty's doc comment above for
		// the identical null-vs-known-empty rationale: a Null/Unknown
		// associated_role_names is "undeclared," not an error, since
		// preserveUndeclaredEnrollmentPatternFields's fallback explicitly
		// supports preserving existing membership for it.
		rolesKnownEmpty := rolesKnown && len(cfg.AssociatedRoleNames.Elems) == 0
		if rolesKnownEmpty {
			diags.AddAttributeError(
				path.Root("associated_role_names"),
				"Missing associated roles for use_ad_permissions = false",
				"use_ad_permissions is set to false, which requires at least one entry in associated_role_names.",
			)
		}
	}

	// force_template_default's own description
	// says it "forces this pattern to become the template's default" --
	// Create()/Update() now honor that literally by forcing the request
	// body's TemplateDefault to true whenever force_template_default is
	// true, overriding whatever template_default itself would otherwise
	// resolve to. An explicit, KNOWN `template_default = false` declared
	// in the SAME config as `force_template_default = true` is therefore
	// a direct contradiction the provider would otherwise silently
	// resolve in the directive's favor -- reject it instead of guessing
	// which the user actually meant. A null/unknown value for either
	// attribute is never flagged, for the same reason every other check
	// in this function isn't: ValidateConfig only sees Config, which
	// cannot resolve a not-yet-known chained value.
	forceKnownTrue := !cfg.ForceTemplateDefault.Null && !cfg.ForceTemplateDefault.Unknown && cfg.ForceTemplateDefault.Value
	templateDefaultKnownFalse := !cfg.TemplateDefault.Null && !cfg.TemplateDefault.Unknown && !cfg.TemplateDefault.Value
	if forceKnownTrue && templateDefaultKnownFalse {
		diags.AddAttributeError(
			path.Root("template_default"),
			"Contradictory force_template_default and template_default",
			"force_template_default is set to true (forcing this pattern to become the template's default), "+
				"but template_default is explicitly set to false in the same configuration. Remove one of the "+
				"two, or leave template_default undeclared, to avoid the ambiguity.",
		)
	}

	return diags
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r resourceEnrollmentPattern) Create(
	ctx context.Context,
	request tfsdk.CreateResourceRequest,
	response *tfsdk.CreateResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPattern.Create")

	// Decode from Config, not Plan. On Create there is no prior resource
	// state at all, so every Computed-only/Optional+Computed attribute this
	// schema derives entirely from the server response (template,
	// associated_roles, certificate_authorities, and Policies' nested
	// primary_key_algorithms/alternative_key_algorithms) is planned Unknown
	// by the framework's default Computed handling -- correctly so, since
	// Create()'s response below is what actually fills them in. But several
	// of these fields are backed by raw Go slice/struct types in
	// KeyfactorEnrollmentPatternState (not attr.Value types like
	// types.List), which cannot represent an Unknown tftypes value at all:
	// decoding request.Plan (which legitimately contains Unknown for them)
	// through the framework's reflection-based Get panics^Wfails with
	// "Value Conversion Error: unhandled unknown value" before this
	// function's own logic ever runs -- reproduced live against kfclab
	// (terraform/enrollment_pattern_demo, "policies = {}" left with its
	// primary_key_algorithms/alternative_key_algorithms sub-fields
	// undeclared). Config never contains this problem for these attributes:
	// they are Computed-only or Optional+Computed-and-undeclared, so Config
	// -- which reflects only what the user actually wrote in HCL, never the
	// framework's own "known after apply" placeholders -- always resolves
	// them to Null, which every one of these raw Go types can decode fine.
	// (Config CAN still be Unknown for a genuinely Optional attribute whose
	// value chains from another not-yet-applied resource; that pre-existing,
	// unrelated edge case is unchanged by this fix.) Update() is unaffected:
	// it always has prior state, so useStateOrNullModifier already carries
	// these fields forward as a known value instead of leaving them Unknown.
	var plan KeyfactorEnrollmentPatternState
	diags := request.Config.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	if plan.TemplateId.Null || plan.TemplateId.Unknown {
		response.Diagnostics.AddError(
			"Missing template_id.",
			"template_id is required to create an enrollment pattern.",
		)
		return
	}

	// Verified live against kfclab:
	// Command's PUT/POST body value for TemplateDefault takes precedence
	// over the forceTemplateDefault query param -- sending force alongside
	// a body that doesn't ALSO say true is a confirmed silent no-op. Force
	// plan.TemplateDefault to true whenever force_template_default is
	// genuinely true so the directive actually does what its own
	// description promises ("forces this pattern to become the template's
	// default"). templateDefaultFollowsForceModifier (see its doc
	// comment) is what keeps this from disagreeing with Core's
	// plan-validity/consistency checks.
	if !plan.ForceTemplateDefault.Null && !plan.ForceTemplateDefault.Unknown && plan.ForceTemplateDefault.Value {
		plan.TemplateDefault = types.Bool{Value: true}
	}

	body := buildEnrollmentPatternCreateRequest(ctx, plan)

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	LogFunctionCall(ctx, "EnrollmentPatternApi.CreateEnrollmentPatterns")
	req := patternApi.NewCreateEnrollmentPatternsRequest(ctx).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		EnrollmentPatternsEnrollmentPatternCreateRequest(body)
	if !plan.ForceTemplateDefault.Null && !plan.ForceTemplateDefault.Unknown {
		req = req.ForceTemplateDefault(plan.ForceTemplateDefault.Value)
	}
	resp, httpResp, err := req.Execute()
	LogFunctionReturned(ctx, "EnrollmentPatternApi.CreateEnrollmentPatterns")
	if err != nil {
		respBody := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error creating enrollment pattern.",
			fmt.Sprintf("Could not create enrollment pattern %q: %s. Details: %s", plan.Name.Value, err.Error(), respBody),
		)
		return
	}
	if resp == nil {
		response.Diagnostics.Append(nilAPIResponseDiagnostics(
			"Error creating enrollment pattern.",
			fmt.Sprintf("creating enrollment pattern %q", plan.Name.Value),
		)...)
		return
	}

	newState := enrollmentPatternResponseToState(resp)
	// Command echoes an explicit "Options": [] for
	// every enrollment field regardless of whether options was actually
	// declared, so reconcile against what plan.EnrollmentFields (decoded
	// from Config, i.e. exactly what was submitted) actually declared per
	// entry before this value reaches the final state.
	if plan.EnrollmentFields != nil {
		newState.EnrollmentFields = reconcileEnrollmentFieldsOptionsFromPlan(plan.EnrollmentFields, newState.EnrollmentFields)
	}
	// associated_role_names/certificate_authority_ids need no special
	// handling here: enrollmentPatternResponseToState above already derived
	// both directly from this Create response's AssociatedRoles/
	// CertificateAuthorities expansion (see its doc comment), which is
	// always a known, properly-typed value (Null or a concrete Set) --
	// never Unknown -- regardless of whether they were declared in config.
	// force_template_default is Optional-only: its
	// planned value is always exactly the declared config value (Null if
	// undeclared), so the final state must echo that same value back --
	// not hardcode Null -- or Core would reject a declared `true` (or any
	// other non-null value) as inconsistent. plan is decoded from Config
	// (see the comment above), so plan.ForceTemplateDefault is never
	// Unknown here except when genuinely chained from another resource not
	// yet applied -- which by the time this Create() actually executes has
	// already resolved to a concrete value.
	newState.ForceTemplateDefault = plan.ForceTemplateDefault

	tflog.Debug(ctx, fmt.Sprintf("Created enrollment pattern ID %d", newState.ID.Value))
	// Field-level audit logging for the access-control-relevant fields set
	// on this initial create -- see enrollmentPatternCreationAuditFields's
	// doc comment. Info level matches
	// the level already used for the equivalent Update() diff logging
	// below (these fields -- role names, CA ids, policy enum settings --
	// are not free-text search content, unlike certificate_collection's
	// query field).
	for _, field := range enrollmentPatternCreationAuditFields(ctx, newState, plan.ForceTemplateDefault) {
		tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %d field set on create: %s", newState.ID.Value, field))
	}

	diags = response.State.Set(ctx, &newState)
	response.Diagnostics.Append(diags...)
	LogFunctionExit(ctx, "resourceEnrollmentPattern.Create")
}

func (r resourceEnrollmentPattern) Read(
	ctx context.Context,
	request tfsdk.ReadResourceRequest,
	response *tfsdk.ReadResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPattern.Read")

	var state KeyfactorEnrollmentPatternState
	diags := request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, fmt.Sprintf("Reading enrollment pattern ID %d", state.ID.Value))

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	LogFunctionCall(ctx, "EnrollmentPatternApi.GetEnrollmentPatternsById")
	resp, httpResp, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, int32(state.ID.Value)).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		Execute()
	LogFunctionReturned(ctx, "EnrollmentPatternApi.GetEnrollmentPatternsById")
	if err != nil {
		if httpResp != nil && httpResp.StatusCode == http.StatusNotFound {
			tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %d not found, removing from state", state.ID.Value))
			response.State.RemoveResource(ctx)
			return
		}
		body := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error reading enrollment pattern.",
			fmt.Sprintf("Could not read enrollment pattern %d: %s. Details: %s", state.ID.Value, err.Error(), body),
		)
		return
	}
	if resp == nil {
		response.Diagnostics.Append(nilAPIResponseDiagnostics(
			"Error reading enrollment pattern.",
			fmt.Sprintf("reading enrollment pattern %d", state.ID.Value),
		)...)
		return
	}

	newState := enrollmentPatternResponseToState(resp)

	// Reconcile the same Options null-vs-empty
	// ambiguity as Create()/Update() (see reconcileEnrollmentFieldsOptionsFromPlan's
	// doc comment), using PRIOR STATE (not plan/config -- Read() has no
	// plan) as the reference for "was this entry's options genuinely
	// null." Without this, a plain refresh would silently replace a
	// correctly-null options with the server's echoed "[]", causing a
	// spurious "options: null -> []" diff (and, if that state then feeds a
	// subsequent Update(), the same Core rejection this reconciliation
	// avoids elsewhere).
	if state.EnrollmentFields != nil {
		newState.EnrollmentFields = reconcileEnrollmentFieldsOptionsFromPlan(state.EnrollmentFields, newState.EnrollmentFields)
	}

	// associated_role_names/certificate_authority_ids need no special
	// handling here: enrollmentPatternResponseToState above already derived
	// both from this GetById response's AssociatedRoles/
	// CertificateAuthorities expansion (see its doc comment and
	// KeyfactorEnrollmentPatternState's doc comment) -- this is the
	// self-healing drift-detection behavior: if either was changed directly
	// in Command (e.g. via the UI) since the last apply, this refresh now
	// surfaces that as a diff on the next `terraform plan` instead of
	// silently pinning to whatever Terraform last wrote.
	//
	// force_template_default is never returned by Command (it's a one-shot
	// directive, not a persisted setting) -- preserve the last-declared
	// value from prior state rather than hardcoding Null:
	// force_template_default is Optional-only, so its plan is
	// always exactly the declared config value, and a plain refresh
	// (nothing declared differently) must not silently clear it.
	newState.ForceTemplateDefault = state.ForceTemplateDefault

	diags = response.State.Set(ctx, &newState)
	response.Diagnostics.Append(diags...)
	LogFunctionExit(ctx, "resourceEnrollmentPattern.Read")
}

func (r resourceEnrollmentPattern) Update(
	ctx context.Context,
	request tfsdk.UpdateResourceRequest,
	response *tfsdk.UpdateResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPattern.Update")

	// Decode from Config, not Plan -- mirrors Create()'s handling (see the
	// comment above Create()'s request.Config.Get call). Several fields
	// (Template, AssociatedRoles, CertificateAuthorities, Policies'
	// PrimaryKeyAlgorithms/AlternativeKeyAlgorithms) are backed by raw Go
	// slice/struct types that cannot represent an Unknown tftypes value.
	// On Update() these are normally carried forward from prior state by
	// useStateOrNullModifier, but that modifier leaves the plan genuinely
	// Unknown whenever the attribute's OWN config value is itself Unknown
	// -- e.g. primary_key_algorithms chaining a value from another
	// resource not yet applied in the same run. Decoding request.Plan in
	// that case crashes with "Value Conversion Error: unhandled unknown
	// value". Config never has this
	// problem for these attributes: they are Computed-only or left
	// undeclared, both of which Config always resolves to Null. Since plan
	// is now sourced from Config, it also doubles as the reliable "did the
	// user actually declare this attribute" signal (see
	// preserveUndeclaredTemplateFields's discussion of the same
	// distinction in resource_keyfactor_certificate_template.go), so the
	// previously-separate `config` decode is no longer needed.
	var plan KeyfactorEnrollmentPatternState
	diags := request.Config.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// associated_role_names is a types.Set (not a raw Go slice), so it can
	// safely represent an Unknown value without panicking. We must pull it
	// from request.Plan -- not request.Config -- so that
	// lifecycle { ignore_changes = [associated_role_names] } works correctly:
	// Terraform Core injects the prior state value into the Plan when a field
	// is ignored, but Config always holds the literal config expression.
	// Using Config here would send only the config-declared roles (missing any
	// roles previously added by role_binding resources), producing an
	// "inconsistent result after apply" error on every update.
	//
	// plan was decoded from Config above, so plan.AssociatedRoleNames is still
	// the CONFIG value here: capture it before the Plan value overwrites it.
	configRoleNames := plan.AssociatedRoleNames
	var planRoleNames types.Set
	if planDiags := request.Plan.GetAttribute(ctx, path.Root("associated_role_names"), &planRoleNames); !planDiags.HasError() {
		plan.AssociatedRoleNames = planRoleNames
	} else {
		planRoleNames = plan.AssociatedRoleNames
	}

	var state KeyfactorEnrollmentPatternState
	diags = request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// The plan's role list is the refresh-time snapshot. Unless the practitioner
	// explicitly declared a CHANGED associated_role_names, it must not be sent
	// verbatim: keyfactor_enrollment_pattern_role_binding resources add/remove
	// roles on the same pattern independently (often in the same apply), and
	// PUT /EnrollmentPatterns/{id} replaces the whole role list, so a stale
	// snapshot would silently undo those changes. In that case drop the plan
	// value so preserveUndeclaredEnrollmentPatternFields substitutes the roles
	// from the fresh pre-PUT GET below.
	//
	// This narrows, but does not close, the race: a role_binding write that
	// lands between that GET and this PUT is still overwritten (Command offers
	// no ETag/If-Match or per-role endpoint to make the pair atomic). The
	// binding resource's own verify-and-retry loop repairs the case where the
	// binding write is the one that loses, but not this one; avoid applying
	// bindings and pattern changes to the same pattern concurrently.
	rolesAuthoritative := enrollmentPatternRoleNamesAuthoritative(configRoleNames, planRoleNames, state.AssociatedRoleNames)
	if !rolesAuthoritative {
		plan.AssociatedRoleNames = types.Set{Null: true, ElemType: types.StringType}
	}

	// Config never populates id -- it's computed-only, never written by a
	// user -- so always fall back to prior state for it.
	plan.ID = state.ID

	// Send the planned value of each undeclared nested Optional+Computed
	// attribute that sameListEntryStateModifier carried forward from prior
	// state, so Command stores the value the plan promised. See
	// carryPlannedNestedComputedValues.
	carryPlannedNestedComputedValues(ctx, request.Plan, &plan)

	// Captured BEFORE preserveUndeclaredEnrollmentPatternFields mutates
	// plan.EnrollmentFields (when undeclared, it falls back to a fresh
	// pre-update GET's response) -- the reconciliation
	// below needs the ORIGINAL, genuinely-declared-this-apply value (or nil
	// if enrollment_fields itself was undeclared) to know which entries'
	// options were truly left undeclared vs. genuinely configured empty.
	originalPlanEnrollmentFields := plan.EnrollmentFields

	tflog.Info(ctx, fmt.Sprintf("Updating enrollment pattern ID %d", plan.ID.Value))

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	// Fresh GET immediately before update -- PUT /EnrollmentPatterns/{id} is a
	// full-replace endpoint; see preserveUndeclaredEnrollmentPatternFields.
	LogFunctionCall(ctx, "EnrollmentPatternApi.GetEnrollmentPatternsById (pre-update)")
	current, httpResp, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, int32(plan.ID.Value)).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		Execute()
	LogFunctionReturned(ctx, "EnrollmentPatternApi.GetEnrollmentPatternsById (pre-update)")
	if err != nil {
		body := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error reading enrollment pattern before update.",
			fmt.Sprintf(
				"Could not read enrollment pattern %d to preserve its current field values: %s. Details: %s",
				plan.ID.Value, err.Error(), body,
			),
		)
		return
	}
	if current == nil {
		response.Diagnostics.Append(nilAPIResponseDiagnostics(
			"Error reading enrollment pattern before update.",
			fmt.Sprintf("reading enrollment pattern %d to preserve its current field values", plan.ID.Value),
		)...)
		return
	}
	// preserveUndeclaredEnrollmentPatternFields covers associated_role_names/
	// certificate_authority_ids (falling back to the fresh GET's derived value
	// when config leaves either Null or Unknown -- e.g. `associated_role_names =
	// [keyfactor_security_role.my_role.name]` where that role is created in
	// the same apply) -- see its doc comment. Without that Unknown handling,
	// plan.AssociatedRoleNames/CertificateAuthorityIds would stay Unknown all
	// the way into newState below, and a final state must never contain an
	// Unknown value.
	preserveUndeclaredEnrollmentPatternFields(&plan, current)

	// Verified live against kfclab:
	// Command's PUT/POST body value for TemplateDefault takes precedence
	// over the forceTemplateDefault query param -- force the request
	// body's TemplateDefault to true whenever force_template_default
	// is genuinely true, since Command ignores the forceTemplateDefault
	// query param unless the body ALSO says true.
	if !plan.ForceTemplateDefault.Null && !plan.ForceTemplateDefault.Unknown && plan.ForceTemplateDefault.Value {
		plan.TemplateDefault = types.Bool{Value: true}
	}

	// Audit-log old (prior state) vs new (final plan, post preservation)
	// values for policy-relevant fields before the API call actually
	// applies them. state is the
	// unmodified prior Terraform state; plan at this point already
	// reflects preserveUndeclaredEnrollmentPatternFields and the
	// associated_role_names/certificate_authority_ids fallback above, i.e.
	// exactly what buildEnrollmentPatternUpdateRequest is about to send.
	for _, change := range enrollmentPatternPolicyRelevantFieldChanges(ctx, state, plan) {
		tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %d field change on update: %s", plan.ID.Value, change))
	}

	updateBody := buildEnrollmentPatternUpdateRequest(ctx, plan)

	LogFunctionCall(ctx, "EnrollmentPatternApi.UpdateEnrollmentPatternsById")
	req := patternApi.NewUpdateEnrollmentPatternsByIdRequest(ctx, int32(plan.ID.Value)).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		EnrollmentPatternsEnrollmentPatternRequest(updateBody)
	if !plan.ForceTemplateDefault.Null && !plan.ForceTemplateDefault.Unknown {
		req = req.ForceTemplateDefault(plan.ForceTemplateDefault.Value)
	}
	resp, httpResp, err := req.Execute()
	LogFunctionReturned(ctx, "EnrollmentPatternApi.UpdateEnrollmentPatternsById")
	if err != nil {
		// policies.default_certificate_owner_role_name otherwise has ZERO
		// audit signal on this failure path -- its sibling id field always
		// logs an "attempted" line pre-PUT (see
		// enrollmentPatternPolicyRelevantFieldChanges above), but the name
		// field's real audit call (enrollmentPatternOwnerRoleNameChange)
		// only runs after a successful PUT response, which we don't have
		// here. Log a best-effort substitute instead of leaving this field
		// silent.
		if change := enrollmentPatternOwnerRoleNameChangeAttemptedOnFailure(state.Policies, plan.Policies); change != "" {
			tflog.Info(
				ctx,
				fmt.Sprintf("Enrollment pattern %d field change attempted on failed update: %s", plan.ID.Value, change),
			)
		}
		respBody := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error updating enrollment pattern.",
			fmt.Sprintf("Could not update enrollment pattern %d: %s. Details: %s", plan.ID.Value, err.Error(), respBody),
		)
		return
	}
	if resp == nil {
		response.Diagnostics.Append(nilAPIResponseDiagnostics(
			"Error updating enrollment pattern.",
			fmt.Sprintf("updating enrollment pattern %d", plan.ID.Value),
		)...)
		return
	}

	newState := enrollmentPatternResponseToState(resp)
	// When the roles were NOT authoritative this apply (see rolesAuthoritative
	// above), the PUT sent the server's current roles, which can legitimately
	// differ from the planned (refresh-time) value -- that is the whole point.
	// Terraform Core requires the post-apply value of an attribute whose plan
	// was known to equal that plan, so report the planned values here rather
	// than the response's; the next refresh re-derives both from the server.
	if !rolesAuthoritative {
		if !planRoleNames.Unknown {
			newState.AssociatedRoleNames = planRoleNames
		}
		newState.AssociatedRoles = state.AssociatedRoles
	}
	// associated_role_names/certificate_authority_ids need no special
	// handling here: enrollmentPatternResponseToState above already derived
	// both directly from this PUT response's AssociatedRoles/
	// CertificateAuthorities expansion -- the server's actual, freshly-
	// persisted membership, which should match what buildEnrollmentPattern-
	// UpdateRequest sent from `plan` above (see preserveUndeclaredEnrollment
	// PatternFields's doc comment for the undeclared-field fallback that
	// determined `plan`'s value in that case).
	// force_template_default: see the identical comment on Create()'s
	// equivalent assignment above -- plan is
	// decoded from Config, so this is exactly the value the user declared
	// (or Null if undeclared) this apply.
	newState.ForceTemplateDefault = plan.ForceTemplateDefault
	// Reconcile the Options null-vs-empty ambiguity
	// (see reconcileEnrollmentFieldsOptionsFromPlan's doc comment) using
	// whichever reference reflects "was this entry's options genuinely
	// declared null this apply": if enrollment_fields was declared this
	// apply, use the ORIGINAL plan/config value (captured above, before
	// preserveUndeclaredEnrollmentPatternFields could overwrite it from
	// the pre-update GET); if it was left undeclared entirely, fall back
	// to prior Terraform state -- mirroring Read()'s identical treatment,
	// since the PUT resent state's own values via preservation and the
	// response should echo them back unchanged.
	if originalPlanEnrollmentFields != nil {
		newState.EnrollmentFields = reconcileEnrollmentFieldsOptionsFromPlan(originalPlanEnrollmentFields, newState.EnrollmentFields)
	} else if state.EnrollmentFields != nil {
		newState.EnrollmentFields = reconcileEnrollmentFieldsOptionsFromPlan(state.EnrollmentFields, newState.EnrollmentFields)
	}

	// policies.default_certificate_owner_role_name can only be audited
	// accurately AFTER the update has actually been applied -- see
	// enrollmentPatternOwnerRoleNameChange's doc comment. newState.Policies here is derived from `resp`,
	// the PUT response itself, so this reuses data already fetched rather
	// than issuing an extra GET.
	if change := enrollmentPatternOwnerRoleNameChange(state.Policies, newState.Policies); change != "" {
		tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %d field change on update: %s", plan.ID.Value, change))
	}

	diags = response.State.Set(ctx, &newState)
	response.Diagnostics.Append(diags...)
	LogFunctionExit(ctx, "resourceEnrollmentPattern.Update")
}

func (r resourceEnrollmentPattern) Delete(
	ctx context.Context,
	request tfsdk.DeleteResourceRequest,
	response *tfsdk.DeleteResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPattern.Delete")

	var state KeyfactorEnrollmentPatternState
	diags := request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, fmt.Sprintf("Deleting enrollment pattern ID %d", state.ID.Value))

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	LogFunctionCall(ctx, "EnrollmentPatternApi.DeleteEnrollmentPatternsById")
	// force=true always: without it Command refuses (HTTP 400, 0xA0110045, "enrollment pattern is associated
	// with certificates") to delete a pattern that any certificate was ever enrolled through, so destroy could
	// not remove it. Command updates the certificates to remove the association.
	httpResp, err := patternApi.NewDeleteEnrollmentPatternsByIdRequest(ctx, int32(state.ID.Value)).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		Force(true).
		Execute()
	LogFunctionReturned(ctx, "EnrollmentPatternApi.DeleteEnrollmentPatternsById")
	if err != nil {
		if httpResp != nil && httpResp.StatusCode == http.StatusNotFound {
			tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %d already deleted", state.ID.Value))
			return
		}
		body := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error deleting enrollment pattern.",
			fmt.Sprintf("Could not delete enrollment pattern %d: %s. Details: %s", state.ID.Value, err.Error(), body),
		)
		return
	}

	LogFunctionExit(ctx, "resourceEnrollmentPattern.Delete")
}

func (r resourceEnrollmentPattern) ImportState(
	ctx context.Context,
	request tfsdk.ImportResourceStateRequest,
	response *tfsdk.ImportResourceStateResponse,
) {
	tflog.Info(ctx, fmt.Sprintf("ImportState called on enrollment pattern with ID %q", request.ID))

	var id int
	if numericID, parseErr := strconv.Atoi(request.ID); parseErr == nil {
		// Numeric ID path — preserved unchanged.
		id = numericID
	} else {
		// Non-numeric: treat as a pattern name and resolve to an ID.
		tflog.Debug(ctx, fmt.Sprintf("Import ID %q is not numeric; querying by name", request.ID))
		found, err := getEnrollmentPatternByName(ctx, r.p.sdkClient, request.ID)
		if err != nil {
			response.Diagnostics.AddError(
				"Error importing enrollment pattern by name.",
				fmt.Sprintf("Could not find enrollment pattern %q by name: %s", request.ID, err.Error()),
			)
			return
		}
		id = int(found.GetId())
		tflog.Debug(ctx, fmt.Sprintf("Resolved enrollment pattern name %q to ID %d", request.ID, id))
	}

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	resp, httpResp, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, int32(id)).
		XKeyfactorRequestedWith("APIClient").
		XKeyfactorApiVersion("1").
		Execute()
	if err != nil {
		if httpResp != nil && httpResp.StatusCode == http.StatusNotFound {
			response.Diagnostics.AddError(
				"Enrollment pattern not found.",
				fmt.Sprintf("Could not find enrollment pattern %d to import: %s", id, err.Error()),
			)
			return
		}
		body := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error importing enrollment pattern.",
			fmt.Sprintf("Could not read enrollment pattern %d: %s. Details: %s", id, err.Error(), body),
		)
		return
	}
	if resp == nil {
		response.Diagnostics.Append(nilAPIResponseDiagnostics(
			"Error importing enrollment pattern.",
			fmt.Sprintf("reading enrollment pattern %d to import", id),
		)...)
		return
	}

	// associated_role_names/certificate_authority_ids need no special
	// handling here: enrollmentPatternResponseToState derives both directly
	// from this GetById response's AssociatedRoles/CertificateAuthorities
	// expansion (see its doc comment), so an imported pattern's real
	// membership is populated immediately -- unlike an earlier version of
	// this resource, which hardcoded both to Null on import (forcing the
	// user to re-declare them from scratch to bring them under management).
	newState := enrollmentPatternResponseToState(resp)
	newState.ForceTemplateDefault = types.Bool{Null: true}

	diags := response.State.Set(ctx, &newState)
	response.Diagnostics.Append(diags...)
}
