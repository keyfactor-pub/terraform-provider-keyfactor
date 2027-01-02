package keyfactor

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	v1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type dataSourceCertificateTemplateType struct{}

func (d dataSourceCertificateTemplateType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	// Build from the resource schema, adding identifier and making all fields Computed.
	return tfsdk.Schema{
		Description: "Reads a Keyfactor Command Certificate Template by integer ID, common name, template name or display name.",
		Attributes: map[string]tfsdk.Attribute{
			"identifier": {
				Type:        types.StringType,
				Required:    true,
				Description: "Integer ID, common name, template name or display name of the template to look up. A value made up only of digits is always treated as the integer ID. Names are matched case-insensitively against the common name, template name and display name; if more than one template matches, the first one Command returns is used. The data source fails if no template matches.",
			},
			"id": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "Integer ID of the certificate template.",
			},
			"common_name": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Short name (common name) of the template.",
			},
			"template_name": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Display name of the template.",
			},
			"display_name": {
				Description: "Display name of the template as defined in the CA.",
				Type:        types.StringType,
				Computed:    true,
			},
			"oid": {
				Description: "OID of the template.",
				Type:        types.StringType,
				Computed:    true,
			},
			"key_size": {
				Description: "Minimum key size from the CA.",
				Type:        types.StringType,
				Computed:    true,
			},
			"key_type": {
				Description: "Key type from the CA (e.g. RSA, ECC).",
				Type:        types.StringType,
				Computed:    true,
			},
			"key_types": {
				Description: "Human-readable list of all supported key types.",
				Type:        types.StringType,
				Computed:    true,
			},
			"forest_root": {
				Description: "Forest root the template belongs to.",
				Type:        types.StringType,
				Computed:    true,
			},
			"configuration_tenant": {
				Description: "Configuration tenant the template belongs to, as reported by Command.",
				Type:        types.StringType,
				Computed:    true,
			},
			"key_archival": {
				Description: "Whether key archival is configured on the template.",
				Type:        types.BoolType,
				Computed:    true,
			},
			"friendly_name": {
				Description: "Friendly name of the template.",
				Type:        types.StringType,
				Computed:    true,
			},
			"key_retention": {
				Description: "Key retention policy: 0=None (Command also calls this Disabled), 1=Indefinite, 2=AfterExpiration, 3=FromIssuance.",
				Type:        types.Int64Type,
				Computed:    true,
			},
			"key_retention_days": {
				Description: "Number of days to retain private keys.",
				Type:        types.Int64Type,
				Computed:    true,
			},
			"allowed_enrollment_types": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "Bitmask of allowed enrollment types: 1=PFX enrollment, 2=CSR enrollment, 4=CSR generation. Add the values to combine them (0=none, 3=PFX and CSR enrollment, 7=all three). Command deprecates this template field in v25+ in favor of enrollment patterns.",
			},
			"use_allowed_requesters": {
				Description: "Whether enrollment is restricted to specific requesters. Deprecated in Command v25+: only reflects the template's default enrollment pattern. See PUT /Templates docs: https://software.keyfactor.com/Core-OnPrem/v25.5/Content/WebAPI/KeyfactorAPI/TemplatesPUT.htm",
				Type:        types.BoolType,
				Computed:    true,
			},
			"allowed_requesters": {
				Description: "Security roles allowed to enroll. Deprecated in Command v25+: only reflects the template's default enrollment pattern (for per-pattern roles use keyfactor_enrollment_pattern or keyfactor_enrollment_pattern_role_binding). See PUT /Templates docs: https://software.keyfactor.com/Core-OnPrem/v25.5/Content/WebAPI/KeyfactorAPI/TemplatesPUT.htm",
				Type:        types.ListType{ElemType: types.StringType},
				Computed:    true,
			},
			"requires_approval": {
				Description: "Whether certificate enrollments require approval.",
				Type:        types.BoolType,
				Computed:    true,
			},
			"allow_one_click_renewals": {
				Description: "Whether one-click renewals are allowed.",
				Type:        types.BoolType,
				Computed:    true,
			},
			"key_usage": {
				Description: "Key usage bitmask.",
				Type:        types.Int64Type,
				Computed:    true,
			},

			"template_policy": {
				Description: "Enrollment policy settings of the template, as reported by Command. Output only: this attribute is computed and cannot be set in configuration.",
				Computed:    true,
				Attributes:  tfsdk.SingleNestedAttributes(computedOnlyAttributes(templatePolicySchema())),
			},

			"template_regexes": {
				Description: "Subject field regex validation rules.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"subject_part":   {Type: types.StringType, Computed: true, Description: "Subject part the regex applies to (for example `CN`, `O`, `OU`, `L`, `ST`, `C` or `E`)."},
					"regex":          {Type: types.StringType, Computed: true, Description: "Regular expression that the value of the subject part must match."},
					"error":          {Type: types.StringType, Computed: true, Description: "Error message shown when the value does not match the regex."},
					"case_sensitive": {Type: types.BoolType, Computed: true, Description: "Whether the regex match is case sensitive."},
				}),
			},
			"template_defaults": {
				Description: "Default values for subject fields.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"subject_part": {Type: types.StringType, Computed: true, Description: "Subject part the default value applies to (for example `CN`, `O`, `OU`, `L`, `ST`, `C` or `E`)."},
					"value":        {Type: types.StringType, Computed: true, Description: "Default value for the subject part."},
				}),
			},
			"enrollment_fields": {
				Description: "Custom enrollment fields for CSR/PFX enrollment.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"id":        {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the enrollment field."},
					"name":      {Type: types.StringType, Computed: true, Description: "Name of the custom enrollment field."},
					"data_type": {Type: types.Int64Type, Computed: true, Description: "Data type of the enrollment field: 1=String, 2=MultiValue."},
					"options":   {Type: types.ListType{ElemType: types.StringType}, Computed: true, Description: "Allowed values for the field when `data_type` is multi-value."},
				}),
			},
			"metadata_fields": {
				Description: "Metadata field associations for the template.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"id":             {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the template metadata field association."},
					"metadata_id":    {Type: types.Int64Type, Computed: true, Description: "ID of the metadata field definition."},
					"default_value":  {Type: types.StringType, Computed: true, Description: "Default value for the metadata field."},
					"validation":     {Type: types.StringType, Computed: true, Description: "Regular expression used to validate values of the metadata field."},
					"enrollment":     {Type: types.Int64Type, Computed: true, Description: "Enrollment requirement: 0=None, 1=Optional, 2=Required."},
					"message":        {Type: types.StringType, Computed: true, Description: "Message shown when a value fails the validation regex."},
					"case_sensitive": {Type: types.BoolType, Computed: true, Description: "Whether the validation regex is case sensitive."},
				}),
			},
			"extended_key_usages": {
				Description: "Extended key usages defined on the template.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"id":           {Type: types.Int64Type, Computed: true, Description: "Keyfactor Command ID of the extended key usage."},
					"oid":          {Type: types.StringType, Computed: true, Description: "Object identifier (OID) of the extended key usage."},
					"display_name": {Type: types.StringType, Computed: true, Description: "Display name of the extended key usage."},
				}),
			},
			"key_algorithms": {
				Description: "Supported key algorithms reported by the CA.",
				Computed:    true,
				Attributes: tfsdk.ListNestedAttributes(map[string]tfsdk.Attribute{
					"algorithm":   {Type: types.StringType, Computed: true, Description: "Name of the key algorithm as reported by Command (for example `RSA`, `ECDSA`, `Ed25519` or `Ed448`)."},
					"bit_lengths": {Type: types.ListType{ElemType: types.Int64Type}, Computed: true, Description: "Key bit lengths supported for the algorithm."},
					"curves":      {Type: types.ListType{ElemType: types.StringType}, Computed: true, Description: "Curve OIDs supported for the algorithm, where applicable (for example for `ECDSA`)."},
				}),
			},

			"manageability":               {Type: types.Int64Type, Computed: true, Description: "Manageability level of the template (Command v25+)."},
			"certificate_cleanup_enabled": {Type: types.BoolType, Computed: true, Description: "Whether expired certificate cleanup is enabled (Command v25+)."},
			"time_after_expiration":       {Type: types.Int64Type, Computed: true, Description: "Time after expiration before cleanup eligibility (Command v25+)."},
			"time_after_expiration_units": {Type: types.Int64Type, Computed: true, Description: "Units for time_after_expiration: 0=Days, 1=Weeks, 2=Months (Command v25+)."},
			"delete_with_archived_key":    {Type: types.BoolType, Computed: true, Description: "Whether to delete certificates with archived keys during cleanup (Command v25+)."},
		},
	}, nil
}

// computedOnlyAttributes returns a deep copy of attrs in which every attribute,
// at every nesting level, is Computed only: Required and Optional are cleared
// and plan modifiers and validators are dropped, since neither applies to a
// data source output. The template data source reuses the certificate template
// resource's nested schema (templatePolicySchema) so the two stay in sync, but
// that schema marks its leaves Optional+Computed because the resource accepts
// configuration for them. Without this conversion the generated data source
// docs list those leaves under "Optional:" even though the parent attribute is
// read-only and Terraform rejects any configuration for it.
func computedOnlyAttributes(attrs map[string]tfsdk.Attribute) map[string]tfsdk.Attribute {
	out := make(map[string]tfsdk.Attribute, len(attrs))
	for name, a := range attrs { // a is a copy, so the input map is not mutated
		a.Required = false
		a.Optional = false
		a.Computed = true
		a.PlanModifiers = nil
		a.Validators = nil
		if a.Attributes != nil {
			inner := computedOnlyAttributes(a.Attributes.GetAttributes())
			switch a.Attributes.GetNestingMode() {
			case tfsdk.NestingModeSingle:
				a.Attributes = tfsdk.SingleNestedAttributes(inner)
			case tfsdk.NestingModeList:
				a.Attributes = tfsdk.ListNestedAttributes(inner)
			case tfsdk.NestingModeSet:
				a.Attributes = tfsdk.SetNestedAttributes(inner)
			case tfsdk.NestingModeMap:
				a.Attributes = tfsdk.MapNestedAttributes(inner)
			}
		}
		out[name] = a
	}
	return out
}

func (d dataSourceCertificateTemplateType) NewDataSource(_ context.Context, p tfsdk.Provider) (tfsdk.DataSource, diag.Diagnostics) {
	return dataSourceCertificateTemplate{p: *(p.(*provider))}, nil
}

type dataSourceCertificateTemplate struct {
	p provider
}

type KeyfactorCertificateTemplateDataSource struct {
	Identifier types.String `tfsdk:"identifier"`

	// Same fields as resource state
	ID                     types.Int64  `tfsdk:"id"`
	CommonName             types.String `tfsdk:"common_name"`
	TemplateName           types.String `tfsdk:"template_name"`
	DisplayName            types.String `tfsdk:"display_name"`
	OID                    types.String `tfsdk:"oid"`
	KeySize                types.String `tfsdk:"key_size"`
	KeyType                types.String `tfsdk:"key_type"`
	KeyTypes               types.String `tfsdk:"key_types"`
	ForestRoot             types.String `tfsdk:"forest_root"`
	ConfigurationTenant    types.String `tfsdk:"configuration_tenant"`
	KeyArchival            types.Bool   `tfsdk:"key_archival"`
	FriendlyName           types.String `tfsdk:"friendly_name"`
	KeyRetention           types.Int64  `tfsdk:"key_retention"`
	KeyRetentionDays       types.Int64  `tfsdk:"key_retention_days"`
	AllowedEnrollmentTypes types.Int64  `tfsdk:"allowed_enrollment_types"`
	UseAllowedRequesters   types.Bool   `tfsdk:"use_allowed_requesters"`
	AllowedRequesters      types.List   `tfsdk:"allowed_requesters"`
	RequiresApproval       types.Bool   `tfsdk:"requires_approval"`
	AllowOneClickRenewals  types.Bool   `tfsdk:"allow_one_click_renewals"`
	KeyUsage               types.Int64  `tfsdk:"key_usage"`

	TemplatePolicy    *TemplatePolicyState           `tfsdk:"template_policy"`
	TemplateRegexes   []TemplateRegexEntry           `tfsdk:"template_regexes"`
	TemplateDefaults  []TemplateDefaultEntry         `tfsdk:"template_defaults"`
	EnrollmentFields  []TemplateEnrollmentFieldEntry `tfsdk:"enrollment_fields"`
	MetadataFields    []TemplateMetadataFieldEntry   `tfsdk:"metadata_fields"`
	ExtendedKeyUsages []TemplateEKUEntry             `tfsdk:"extended_key_usages"`
	KeyAlgorithms     []TemplateKeyAlgorithmEntry    `tfsdk:"key_algorithms"`

	Manageability             types.Int64 `tfsdk:"manageability"`
	CertificateCleanupEnabled types.Bool  `tfsdk:"certificate_cleanup_enabled"`
	TimeAfterExpiration       types.Int64 `tfsdk:"time_after_expiration"`
	TimeAfterExpirationUnits  types.Int64 `tfsdk:"time_after_expiration_units"`
	DeleteWithArchivedKey     types.Bool  `tfsdk:"delete_with_archived_key"`
}

func (d dataSourceCertificateTemplate) Read(ctx context.Context, request tfsdk.ReadDataSourceRequest, response *tfsdk.ReadDataSourceResponse) {
	LogFunctionEntry(ctx, "dataSourceCertificateTemplate.Read")

	var config KeyfactorCertificateTemplateDataSource
	diags := request.Config.Get(ctx, &config)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	identifier := config.Identifier.Value
	tflog.Info(ctx, fmt.Sprintf("Reading certificate template with identifier %q", identifier))

	templateAPI := d.p.sdkClient.V1.TemplateApi

	// Try as integer ID first
	if id, err := strconv.Atoi(identifier); err == nil {
		req := templateAPI.NewGetTemplatesByIdRequest(ctx, int32(id))
		resp, httpResp, err := req.Execute()
		if err != nil {
			body := readHTTPResponseBody(httpResp)
			response.Diagnostics.AddError(
				"Error reading certificate template.",
				fmt.Sprintf("Could not read template %d: %s. Details: %s", id, err.Error(), body),
			)
			return
		}
		rs := templateResponseToState(resp)
		state := templateResourceToDataSource(rs, config.Identifier)
		diags = response.State.Set(ctx, &state)
		response.Diagnostics.Append(diags...)
		LogFunctionExit(ctx, "dataSourceCertificateTemplate.Read")
		return
	}

	// Search by name (CommonName, TemplateName or DisplayName match). GET /Templates cannot filter by
	// name, so the list is read page by page (it is 50 templates a page by default) and matched here.
	t, found, listResp, err := findInPagedList(ctx, "certificate templates",
		func(page, pageSize int32) ([]v1.TemplatesTemplateCollectionRetrievalResponse, *http.Response, error) {
			return templateAPI.NewGetTemplatesRequest(ctx).PageReturned(page).ReturnLimit(pageSize).Execute()
		},
		func(t v1.TemplatesTemplateCollectionRetrievalResponse) int32 { return t.GetId() },
		func(t v1.TemplatesTemplateCollectionRetrievalResponse) bool {
			return strings.EqualFold(t.GetCommonName(), identifier) ||
				strings.EqualFold(t.GetTemplateName(), identifier) ||
				strings.EqualFold(t.GetDisplayName(), identifier)
		})
	if err != nil {
		body := readHTTPResponseBody(listResp)
		response.Diagnostics.AddError(
			"Error listing certificate templates.",
			fmt.Sprintf("Could not list templates: %s. Details: %s", err.Error(), body),
		)
		return
	}
	if !found {
		response.Diagnostics.AddError(
			"Certificate template not found.",
			fmt.Sprintf("No template with identifier %q was found.", identifier),
		)
		return
	}

	// Fetch full details by ID
	detailReq := templateAPI.NewGetTemplatesByIdRequest(ctx, t.GetId())
	resp, httpResp, err := detailReq.Execute()
	if err != nil {
		body := readHTTPResponseBody(httpResp)
		response.Diagnostics.AddError(
			"Error reading certificate template.",
			fmt.Sprintf("Could not read template %d: %s. Details: %s", t.GetId(), err.Error(), body),
		)
		return
	}
	rs := templateResponseToState(resp)
	state := templateResourceToDataSource(rs, config.Identifier)
	diags = response.State.Set(ctx, &state)
	response.Diagnostics.Append(diags...)
	LogFunctionExit(ctx, "dataSourceCertificateTemplate.Read")
}

func templateResourceToDataSource(rs KeyfactorCertificateTemplateState, identifier types.String) KeyfactorCertificateTemplateDataSource {
	return KeyfactorCertificateTemplateDataSource{
		Identifier:             identifier,
		ID:                     rs.ID,
		CommonName:             rs.CommonName,
		TemplateName:           rs.TemplateName,
		DisplayName:            rs.DisplayName,
		OID:                    rs.OID,
		KeySize:                rs.KeySize,
		KeyType:                rs.KeyType,
		KeyTypes:               rs.KeyTypes,
		ForestRoot:             rs.ForestRoot,
		ConfigurationTenant:    rs.ConfigurationTenant,
		KeyArchival:            rs.KeyArchival,
		FriendlyName:           rs.FriendlyName,
		KeyRetention:           rs.KeyRetention,
		KeyRetentionDays:       rs.KeyRetentionDays,
		AllowedEnrollmentTypes: rs.AllowedEnrollmentTypes,
		UseAllowedRequesters:   rs.UseAllowedRequesters,
		AllowedRequesters:      rs.AllowedRequesters,
		RequiresApproval:       rs.RequiresApproval,
		AllowOneClickRenewals:  rs.AllowOneClickRenewals,
		KeyUsage:               rs.KeyUsage,

		TemplatePolicy:    rs.TemplatePolicy,
		TemplateRegexes:   rs.TemplateRegexes,
		TemplateDefaults:  rs.TemplateDefaults,
		EnrollmentFields:  rs.EnrollmentFields,
		MetadataFields:    rs.MetadataFields,
		ExtendedKeyUsages: rs.ExtendedKeyUsages,
		KeyAlgorithms:     rs.KeyAlgorithms,

		Manageability:             rs.Manageability,
		CertificateCleanupEnabled: rs.CertificateCleanupEnabled,
		TimeAfterExpiration:       rs.TimeAfterExpiration,
		TimeAfterExpirationUnits:  rs.TimeAfterExpirationUnits,
		DeleteWithArchivedKey:     rs.DeleteWithArchivedKey,
	}
}
