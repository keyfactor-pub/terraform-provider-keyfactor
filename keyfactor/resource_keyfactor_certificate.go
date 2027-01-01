package keyfactor

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Plan modifier instance used in the schema:
// PlanModifiers: []tfsdk.AttributePlanModifier{ replaceIfNotAfterWithinRenewalDays },
var replaceIfNotAfterWithinRenewalDays tfsdk.AttributePlanModifier = renewEligibleReplaceOnExpiryWindow{}

// Custom plan modifier for renewal eligibility window
type renewEligibleReplaceOnExpiryWindow struct{}

func (m renewEligibleReplaceOnExpiryWindow) Description(ctx context.Context) string {
	return "Require replace when time until not_after is within or exceeds renew_days."
}

func (m renewEligibleReplaceOnExpiryWindow) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m renewEligibleReplaceOnExpiryWindow) Modify(
	ctx context.Context,
	req tfsdk.ModifyAttributePlanRequest,
	resp *tfsdk.ModifyAttributePlanResponse,
) {
	// Need existing state to evaluate current certificate expiry
	if req.State.Raw.IsNull() {
		return
	}

	// Read not_after (RFC3339) from state
	var notAfter types.String
	if diags := req.State.GetAttribute(ctx, path.Root("not_after"), &notAfter); diags.HasError() {
		return
	}
	if notAfter.Unknown || notAfter.Null || notAfter.Value == "" {
		return
	}

	// Read renew_days from plan; if unknown/null, fallback to state
	var renewDays types.Int64
	if diags := req.Plan.GetAttribute(
		ctx,
		path.Root("renewal_config").AtName("renew_days"),
		&renewDays,
	); diags.HasError() {
		// ignore and fallback to state below
	}
	if renewDays.Unknown || renewDays.Null || renewDays.Value <= 0 {
		_ = req.State.GetAttribute(ctx, path.Root("renewal_config").AtName("renew_days"), &renewDays)
	}
	if renewDays.Unknown || renewDays.Null || renewDays.Value <= 0 {
		return
	}

	// Parse not_after and compute time remaining
	na, err := time.Parse(time.RFC3339, notAfter.Value)
	if err != nil {
		return
	}
	timeRemaining := time.Until(na)
	renewWindow := time.Duration(renewDays.Value) * 24 * time.Hour

	// Force replacement if within or past the renewal window
	if timeRemaining <= renewWindow {
		resp.RequiresReplace = true
	}
}

// privateKeyPlanModifier handles plan modifications for the private_key attribute.
//
// Normal case (state non-null): preserves the state value (same as UseStateForUnknown).
//
// Post-import case (state null, key_password in config): returns Unknown so the
// Update function is free to attempt key recovery with the provided key_password
// without triggering a "provider produced inconsistent result" error.
//
// No-recovery case (state null, no key_password): resolves to null (same as
// useStateOrNullModifier), suppressing spurious "(known after apply)" noise.
type privateKeyPlanModifier struct{}

func (m privateKeyPlanModifier) Description(_ context.Context) string {
	return "Preserves prior private_key state; enables recovery after import when key_password is set."
}

func (m privateKeyPlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m privateKeyPlanModifier) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return
	}
	// Only act when the plan value is Unknown (Computed, not supplied in config).
	if !resp.AttributePlan.IsUnknown() {
		return
	}
	if req.AttributeConfig.IsUnknown() || req.AttributeState.IsUnknown() {
		return
	}

	var config CommandCertificate
	var state CommandCertificate
	configOk := !req.Config.Get(ctx, &config).HasError()
	stateOk := !req.State.Get(ctx, &state).HasError()

	// When certificate_format is changing, leave Unknown so the Update function
	// can populate (or clear) private_key as appropriate for the new format.
	if configOk && stateOk {
		if effectiveCertificateFormat(config.CertificateFormat.Value) != effectiveCertificateFormat(state.CertificateFormat.Value) {
			return // leave Unknown : format is changing
		}
	}

	// State has a known value : preserve it.
	if !req.AttributeState.IsNull() {
		resp.AttributePlan = req.AttributeState
		return
	}
	// State is null (e.g. first plan after import). If key_password is set in
	// the config, recovery is possible in Update : leave plan as Unknown.
	if configOk {
		if !config.KeyPassword.IsNull() && !config.KeyPassword.Unknown && config.KeyPassword.Value != "" {
			return // leave plan Unknown : Update will attempt recovery
		}
	}
	// Also allow recovery if enrollment_password is already in state (prior
	// enrollment with auto-generated password).
	if stateOk {
		if !state.EnrollmentPassword.IsNull() && state.EnrollmentPassword.Value != "" {
			return // leave plan Unknown : Update can use enrollment_password
		}
	}
	// No recovery path available : resolve to null.
	resp.AttributePlan = req.AttributeState
}

// formatDependentModifier is a plan modifier for format-specific output fields
// (certificate_pem, certificate_chain, ca_certificate, pfx, jks, zip).
//
// When certificate_format is stable (not changing), it behaves like
// useStateOrNullModifier: preserves the prior state value to suppress
// spurious "(known after apply)" noise.
//
// When certificate_format is changing (e.g. PEM → PFX), it leaves the plan
// Unknown so the Update function is free to populate the correct field for
// the new format without triggering a "provider produced inconsistent result"
// error.
//
// keystoreFormat is set (PFX, JKS or ZIP) on the keystore attribute for that format. It is also left Unknown
// while the certificate_format is stable but the keystore is going to be recovered again with a different
// password (key_password changed in place), see keystoreWillBeReprotected: Update then stores a new keystore.
type formatDependentModifier struct {
	keystoreFormat string
}

func (m formatDependentModifier) Description(_ context.Context) string {
	return "Preserves state for stable certificate_format; leaves Unknown when format is changing."
}

func (m formatDependentModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m formatDependentModifier) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return
	}
	if !resp.AttributePlan.IsUnknown() {
		return
	}
	if req.AttributeConfig.IsUnknown() || req.AttributeState.IsUnknown() {
		return
	}
	// When certificate_format is changing, leave Unknown so the provider can
	// return the value appropriate for the new format.
	var config CommandCertificate
	var state CommandCertificate
	if diags := req.Config.Get(ctx, &config); diags.HasError() {
		return
	}
	if diags := req.State.Get(ctx, &state); diags.HasError() {
		return
	}
	if effectiveCertificateFormat(config.CertificateFormat.Value) != effectiveCertificateFormat(state.CertificateFormat.Value) {
		return // leave Unknown : format is changing, value will differ
	}
	if m.keystoreFormat != "" && effectiveCertificateFormat(config.CertificateFormat.Value) == m.keystoreFormat &&
		keystoreWillBeReprotected(config.CertificateFormat.Value, state.CertificateFormat.Value, config.KeyPassword, state.KeyPassword, state.EnrollmentPassword) {
		return // leave Unknown : the keystore is recovered again with a different password
	}
	// Format is stable : preserve state (or null if state is null).
	resp.AttributePlan = req.AttributeState
}

// enrollmentPasswordModifier is the plan modifier for enrollment_password. It behaves like
// useStateOrNullModifier (the prior state value is kept, so an unrelated change does not show the password as
// "known after apply"), except when Update is going to store a keystore that is protected by a different
// password (key_password changed in place, or the format changed to a keystore with no password stored: see
// keystoreWillBeReprotected). Update then reports that password as enrollment_password, so the plan has to
// leave it Unknown; a plan that kept the old value would be "Provider produced inconsistent result after
// apply".
type enrollmentPasswordModifier struct{}

func (m enrollmentPasswordModifier) Description(_ context.Context) string {
	return "Uses prior state value if known, except when the keystore is going to be protected by a different password."
}

func (m enrollmentPasswordModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m enrollmentPasswordModifier) Modify(ctx context.Context, req tfsdk.ModifyAttributePlanRequest, resp *tfsdk.ModifyAttributePlanResponse) {
	if req.AttributeState == nil || resp.AttributePlan == nil || req.AttributeConfig == nil {
		return // creating the resource
	}
	if !resp.AttributePlan.IsUnknown() || req.AttributeConfig.IsUnknown() || req.AttributeState.IsUnknown() {
		return
	}

	var keyPassword, stateKeyPassword, planFormat, stateFormat types.String
	diags := req.Config.GetAttribute(ctx, path.Root("key_password"), &keyPassword)
	diags.Append(req.State.GetAttribute(ctx, path.Root("key_password"), &stateKeyPassword)...)
	diags.Append(req.Config.GetAttribute(ctx, path.Root("certificate_format"), &planFormat)...)
	diags.Append(req.State.GetAttribute(ctx, path.Root("certificate_format"), &stateFormat)...)
	stateEnrollmentPassword, isString := req.AttributeState.(types.String)
	if !diags.HasError() && isString &&
		(planFormat.IsUnknown() || keystoreWillBeReprotected(planFormat.Value, stateFormat.Value, keyPassword, stateKeyPassword, stateEnrollmentPassword)) {
		return // leave Unknown : Update reports the password that protects the keystore it stores
	}

	useStateOrNullModifier{}.Modify(ctx, req, resp)
}

type resourceCommandCertificateType struct{}

func (r resourceCommandCertificateType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Read-only alias of `identifier` for Terraform framework compatibility.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"csr": {
				Type:          types.StringType,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{RequiresReplaceIfPreviouslySet()},
				Description:   "Base-64 encoded certificate signing request (CSR)",
			},
			"key_password": {
				Type:     types.StringType,
				Optional: true,
				//PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Sensitive:   true,
				Description: "Password used to recover the private key from Keyfactor Command. NOTE: If no value is provided a random password will be generated for key recovery. A configured value is kept (as a sensitive value) in the Terraform state; it does not encrypt the private key stored in state. Changing it updates the certificate in place. When `certificate_format` is `PFX`, `JKS` or `ZIP`, changing it can make the provider try to recover the `pfx`, `jks` or `zip` keystore again with the new password. When `certificate_format` is `PEM` (the default), no keystore is stored and `enrollment_password` is left as it is. Also note that if a password is provided it must meet any password complexity requirements enforced by the CA template or creation will fail. Auto-generated passwords follow the provider's `pfx_password_length`, `pfx_password_min_uppercases`, `pfx_password_min_digits` and `pfx_password_max_special_chars` settings (see the provider schema for the defaults).",
			},
			"common_name": {
				Type:     types.StringType,
				Computed: false,
				//Required:      true,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject common name (CN) of the certificate. Changing this forces the certificate to be replaced.",
			},
			"locality": {
				Type:          types.StringType,
				Computed:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject locality (L) of the certificate",
			},
			"organization": {
				Type:          types.StringType,
				Computed:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject organization (O) of the certificate",
			},
			"state": {
				Type:          types.StringType,
				Computed:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject state (ST) of the certificate",
			},
			"country": {
				Type:          types.StringType,
				Computed:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject country of the certificate",
			},
			"organizational_unit": {
				Type:          types.StringType,
				Computed:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject organizational unit (OU) of the certificate",
			},
			"certificate_authority": {
				Type:          types.StringType,
				Optional:      true,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), tfsdk.RequiresReplace()},
				Description:   "Name of the certificate authority to use for enrollment. Optional when using a certificate template or enrollment pattern: Command will automatically select a CA associated with the template or pattern. Required when enrolling against a standalone CA. Changing this forces the certificate to be replaced. Example: \"MYCA\\\\My Issuing CA\"",
			},
			"certificate_template": {
				Type:          types.StringType,
				Required:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{RequiresReplaceIfPreviouslySet()},
				Description:   "A string that sets the name of the certificate template that should be used to issue the certificate. The template short name should be used. See also `certificate_enrollment_pattern`. At least one of `certificate_template` or `certificate_enrollment_pattern` must be set: the provider rejects a configuration that sets neither at plan time. If both are provided and the enrollment pattern resolves, the enrollment pattern takes precedence: the template is not sent with the enrollment request, and the template linked to the enrollment pattern is used. Important: the template must be configured with at least one enrollment pattern in order to be used for enrollment (see POST Enrollment Patterns in the Command API). Note: Command deprecates this parameter as of Keyfactor Command v25.1.0 and it may be removed in a future release. The provider itself does not mark the attribute deprecated.",
				Validators: []tfsdk.AttributeValidator{
					atLeastOneOfValidator{otherAttr: "certificate_enrollment_pattern"},
				},
			},
			"certificate_enrollment_pattern": {
				Type:          types.StringType,
				Required:      false,
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{RequiresReplaceIfPreviouslySet()},
				Description: "Either the `name` or internal `ID` (" +
					"integer) indicating the enrollment pattern to use when" +
					" requesting the certificate. If this value is not provided, the default enrollment pattern defined for the template provided in the request (see `certificate_template`) will be used. At least one of `certificate_template` or `certificate_enrollment_pattern` must be set: the provider rejects a configuration that sets neither at plan time. If both are provided and the enrollment pattern resolves, the enrollment pattern takes precedence: the template is not sent with the enrollment request, and the template linked to the enrollment pattern is used. IMPORTANT: Requires Keyfactor Command v25.1.0+",
				Validators: []tfsdk.AttributeValidator{
					atLeastOneOfValidator{otherAttr: "certificate_template"},
				},
			},
			"dns_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Optional:      true,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), tfsdk.RequiresReplace()},
				Description: "List of DNS names to use as subjects of the certificate. " +
					"NOTE: This field **does not work with CSR enrollments**, " +
					"all SANs should be included in the CSR. " +
					"Additional SANs added by the CA during enrollment **will" +
					" not** be reflected in this field. Computed: on `terraform import`, this is populated " +
					"from the actual certificate's SANs so that a subsequent plan matching the imported " +
					"certificate's real SAN list shows no drift; declaring a different list still forces " +
					"replacement. Removing this attribute from config (as opposed to " +
					"changing its values) leaves it unmanaged and is a no-op; it does not force replacement.",
			},
			"uri_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Optional:      true,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), tfsdk.RequiresReplace()},
				Description: "List of URIs to use as subjects of the certificate. " +
					"NOTE: This field **does not work with CSR enrollments**, " +
					"all SANs should be included in the CSR. " +
					"Additional SANs added by the CA during enrollment **will" +
					" not** be reflected in this field. Computed: on `terraform import`, this is populated " +
					"from the actual certificate's SANs so that a subsequent plan matching the imported " +
					"certificate's real SAN list shows no drift; declaring a different list still forces " +
					"replacement. Removing this attribute from config (as opposed to " +
					"changing its values) leaves it unmanaged and is a no-op; it does not force replacement.",
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	// For some reason Terraform detects this particular function as having drift; this function
				//	// gives us a definitive answer.
				//	return !d.HasChange(k)
				//},
			},
			"ip_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Optional:      true,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), tfsdk.RequiresReplace()},
				Description: "List of IP addresses to use as subject alternative names of the certificate. " +
					"NOTE: This field **does not work with CSR enrollments**, " +
					"all SANs should be included in the CSR. " +
					"Additional SANs added by the CA during enrollment **will" +
					" not** be reflected in this field. Computed: on `terraform import`, this is populated " +
					"from the actual certificate's SANs so that a subsequent plan matching the imported " +
					"certificate's real SAN list shows no drift; declaring a different list still forces " +
					"replacement. Removing this attribute from config (as opposed to " +
					"changing its values) leaves it unmanaged and is a no-op; it does not force replacement.",
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	// For some reason Terraform detects this particular function as having drift; this function
				//	// gives us a definitive answer.
				//	return !d.HasChange(k)
				//},
			},
			"certificate_format": {
				Type:     types.StringType,
				Optional: true,
				Description: "Optional: The output format to return the enrolled certificate in. " +
					"Valid PFX enrollment options are: `PEM`, `PFX`, `JKS` and `ZIP` (case-insensitive). " +
					"`STORE` is also accepted for PFX enrollment, but it is an internal value that behaves the same as `PEM` (it is what an unset value resolves to) and should not be set. " +
					"CSR enrollment accepts `PEM` and `DER`, but the certificate is returned in PEM either way: `DER` is not implemented, and the certificate attributes (`certificate_pem`, `certificate_chain` and `ca_certificate`) are always PEM. Defaults to: `PEM`",
				//Validators: []tfsdk.AttributeValidator{},
			},
			"metadata": {
				Type: types.MapType{
					ElemType: types.StringType,
				},
				Optional:      true,
				Computed:      true,
				Description:   "Metadata key-value pairs to be attached to certificate. Omitting this attribute (null) leaves the metadata currently on the server unmanaged: it is not cleared. Changes to the declared map are applied in-place (no certificate replacement).",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			"serial_number": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Serial number of newly enrolled certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"issuer_dn": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Issuer distinguished name that signed the certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"thumbprint": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Thumbprint of newly enrolled certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"not_before": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Not Before date of enrolled certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"not_after": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "Not After date of enrolled certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"identifier": {
				Type:          types.StringType,
				Required:      false,
				Computed:      true,
				Description:   "Read-only. Keyfactor Command identifier of the certificate managed by this resource: the Keyfactor Command certificate ID, as a string.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"collection_id": {
				Type:     types.Int64Type,
				Computed: false,
				Optional: true,
				Description: "Optional certificate collection ID. This is required if enrollment permissions have been " +
					"granted at the collection level. NOTE: This will *not* assign the cert to the specified collection ID; " +
					"assignment is based the collection's associated query. For more information on collection permissions see " +
					"the Keyfactor Command docs: https://software.keyfactor.com/Core-OnPrem/Current/Content/ReferenceGuide/CertificatePermissions.htm?Highlight=collection%20permissions",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			"owner_role_name": {
				Type:     types.StringType,
				Optional: true,
				// Computed so that an owner the server holds but the config does not declare (removed from
				// config, set out of band, assigned by default at enrollment, or imported) is reported
				// without a plan that tries to remove it. useStateOrNullModifier, not UseStateForUnknown: with
				// this framework version UseStateForUnknown does nothing when the prior state is null, which
				// would leave the plan Unknown.
				Computed: true,
				Description: "Optional owner role name. " +
					"This is required if the certificate template being used requires an owner role to be set during" +
					" enrollment. Only compatible with Keyfactor Command versions v12.3.0 and later. " +
					"Omitting this attribute leaves ownership unmanaged: the attribute reports the owner the server holds " +
					"(for example one assigned by default at enrollment or set outside Terraform) and Terraform never changes it. " +
					"A change made outside Terraform is shown as a difference only when owner_role_name is declared. " +
					"An explicit empty string (\"\") declaratively clears the certificate's owner.",
				MarkdownDescription: "A string containing the name of the security role assigned as the certificate owner. This name must match the existing name of the security role. " +
					"**Note:** Omitting `owner_role_name` from config leaves ownership unmanaged: the attribute reports the owner the server holds (for example one assigned by default at enrollment, set outside Terraform, or present when the certificate was imported), and Terraform never sends a value to change or clear it. " +
					"A change made outside Terraform is shown as a difference only when `owner_role_name` is declared. Setting it to an explicit empty string (`owner_role_name = \"\"`) clears the certificate's owner. " +
					"**Permissions:** a user who holds the Certificates > Expanded Change Owner permission can set the certificate owner to any role within the permission sets they are a member of; this permission overrides the Certificates > Collections > Change Owner permission (both Global and Collection-level) if both are set. " +
					"A user who holds only the Certificates > Collections > Change Owner permission, at either the Global or Collection level, can set the certificate owner to any role they belong to when no default value is populated from the enrollment pattern or from the existing certificate on a renewal. " +
					"When a default value is populated, that user can change it to any role they belong to; if the default role is not one the user holds, it is not populated in the Certificate Owner Role field, and the user can still add a new owner value. " +
					"A certificate owner is required if the enrollment pattern or the system-wide Certificate Owner Role policy is configured as Required. " +
					"**Important:** Only compatible with Keyfactor Command versions v12.3.0 and later.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			"certificate_id": {
				Type:          types.Int64Type,
				Computed:      true,
				Description:   "Keyfactor Command certificate ID.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"command_request_id": {
				Type:          types.Int64Type,
				Computed:      true,
				Description:   "ID of the Keyfactor Command certificate request (enrollment request) that issued this certificate, as Command reports it in the certificate record's `CertRequestId`, or the request ID returned by the enrollment. `0` when Command reports no request ID (for example a PFX enrollment, or a Command version that does not report one); a refresh keeps the value already in state rather than replacing it with `0`.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"certificate_pem": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "PEM formatted certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{}},
			},
			"ca_certificate": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "PEM formatted CA certificate",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{}},
			},
			"certificate_chain": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "PEM formatted full certificate chain",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{}},
			},
			"private_key": {
				Type:          types.StringType,
				Computed:      true,
				Sensitive:     true,
				Description:   "PEM formatted private key, returned if the certificate template has KeyRetention set to a value other than None and the certificate was not enrolled using a CSR. The PEM type depends on the key algorithm: `RSA PRIVATE KEY` (PKCS#1) for RSA keys, `EC PRIVATE KEY` (SEC1) for ECC keys, and `PRIVATE KEY` (PKCS#8) for Ed25519 keys.",
				PlanModifiers: []tfsdk.AttributePlanModifier{privateKeyPlanModifier{}},
			},
			"enrollment_password": {
				Type:      types.StringType,
				Computed:  true,
				Sensitive: true,
				Description: "The password that protects the PKCS#12 (PFX) returned by Command when the certificate is enrolled, and that unlocks the `pfx`, `jks` and `zip` keystores. " +
					"For PFX enrollment it is the `key_password` value if specified, otherwise a random password generated by the provider, and it is always stored in state, whatever the template's KeyRetention setting. " +
					"When `certificate_format` is `PFX`, `JKS` or `ZIP` it always matches the keystores in state; setting or changing `key_password` later can make the provider try to recover the keystores again with it. " +
					"When `certificate_format` is `PEM` (the default), no keystore is stored and `enrollment_password` is left as it is. " +
					"It is null for CSR enrollment. After `terraform import` it is a one-time password the provider generated to recover the private key, and is set only if the private key could be recovered. " +
					"Generated passwords follow the provider's `pfx_password_length`, `pfx_password_min_uppercases`, `pfx_password_min_digits` and `pfx_password_max_special_chars` settings, " +
					"which default to a length of " + fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_LEN) + " with a minimum of " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_UPPER_COUNT) + " uppercase, " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_NUMBER_COUNT) + " numeric, and " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT) + " special characters.",
				PlanModifiers: []tfsdk.AttributePlanModifier{enrollmentPasswordModifier{}},
			},
			"jks": {
				Type:          types.StringType,
				Computed:      true,
				Sensitive:     true,
				Description:   "Base64 encoded JKS keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None, and the certificate was not enrolled using a CSR.",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{keystoreFormat: "JKS"}},
			},
			"pfx": {
				Type:          types.StringType,
				Computed:      true,
				Sensitive:     true,
				Description:   "Base64 encoded PFX keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None.",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{keystoreFormat: "PFX"}},
			},
			"zip": {
				Type:          types.StringType,
				Computed:      true,
				Sensitive:     true,
				Description:   "Base64 encoded ZIP archive containing the certificate, private key (if available), and certificate chain in PEM and DER formats. Only returned if the certificate template has KeyRetention set to a value other than None.",
				PlanModifiers: []tfsdk.AttributePlanModifier{formatDependentModifier{keystoreFormat: "ZIP"}},
			},
			"use_cn_as_friendly_name": {
				Type:     types.BoolType,
				Computed: false,
				Description: "Only applicable for PFX enrollments. Use the common name as the friendly name for the" +
					" certificate. Defaults to `true`. " +
					"NOTE: Keyfactor Command must be configured to `allow custom friendly name` for this to work" +
					" under `Application Settings > Enrollment > PFX`.",
				Optional: true,
			},
			"friendly_name": {
				Type:     types.StringType,
				Computed: false,
				Description: "Only applicable for PFX enrollments. A friendly name for the certificate. " +
					"If not provided, " +
					"the common name will be used unless `use_cn_as_friendly_name` is set to `false`.",
				Optional: true,
			},
			"is_expired": {
				Type:     types.BoolType,
				Computed: true,
				Description: "Whether the certificate is expired, as of the last refresh. Informational only: this attribute " +
					"does not make Terraform replace the certificate. With `renewal_config` set and a positive " +
					"`renew_days`, the next plan replaces an expired certificate (see `renewal_config.renew_days`). " +
					"Without `renewal_config`, expiry does not cause a replacement. To re-enroll an expired " +
					"certificate, replace it explicitly, for example with `terraform apply -replace=<resource address>`.",
				// NOTE: this RequiresReplaceIf never fires. The framework skips RequiresReplaceIf when the
				// attribute is Computed and its config value is null, which is always the case here, so the
				// replacement is driven only by renewal_config (see renewEligibleReplaceOnExpiryWindow).
				// Confirmed for is_revoked against a real lab plan (is_expired has the same modifier shape);
				// kept as is to leave provider behaviour unchanged.
				PlanModifiers: []tfsdk.AttributePlanModifier{
					tfsdk.UseStateForUnknown(),
					tfsdk.RequiresReplaceIf(
						func(_ context.Context, stateVal attr.Value, _ attr.Value, _ path.Path) (bool, diag.Diagnostics) {
							b, ok := stateVal.(types.Bool)
							return ok && b.Value, nil
						},
						"Certificate is expired and must be re-enrolled.",
						"Certificate is expired and must be re-enrolled.",
					),
				},
			},
			"is_revoked": {
				Type:     types.BoolType,
				Computed: true,
				Description: "Whether the certificate is revoked, as of the last refresh. Informational only: this attribute " +
					"does not make Terraform replace the certificate, and `renewal_config` does not consider revocation " +
					"either (see `renewal_config.renew_days`). To re-enroll a revoked certificate, replace it explicitly, " +
					"for example with `terraform apply -replace=<resource address>`.",
				// NOTE: this RequiresReplaceIf never fires; see the note on is_expired.
				PlanModifiers: []tfsdk.AttributePlanModifier{
					tfsdk.UseStateForUnknown(),
					tfsdk.RequiresReplaceIf(
						func(_ context.Context, stateVal attr.Value, _ attr.Value, _ path.Path) (bool, diag.Diagnostics) {
							b, ok := stateVal.(types.Bool)
							return ok && b.Value, nil
						},
						"Certificate is revoked and must be re-enrolled.",
						"Certificate is revoked and must be re-enrolled.",
					),
				},
			},
			"is_pending_revocation": {
				Type:          types.BoolType,
				Computed:      true,
				Description:   "Whether the certificate is pending revocation",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown()},
			},
			"revocation_effective_date": {
				Type:          types.StringType,
				Computed:      true,
				Description:   "The effective date of the certificate revocation",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}},
			},
			"revoke_on_destroy": {
				Type:        types.BoolType,
				Optional:    true,
				Description: "Whether to revoke the certificate on resource `destroy`. IMPORTANT: If set to `false` the certificate will not be revoked on `destroy`ing operations. This means the certificate will need to be revoked outside of Terraform. Revocation on destroy is also skipped when `renewal_config.revoke_on_renew` is `false`. Defaults to `true`.",
			},
			"expiry_warn_days": {
				Type:     types.Int64Type,
				Optional: true,
				Description: fmt.Sprintf(
					"Number of days before expiry to warn about the certificate. "+
						"Defaults to %d days.", DEFAULT_EXPIRY_WARNING_DAYS,
				),
			},
			"renewal_config": {
				Attributes: tfsdk.SingleNestedAttributes(
					map[string]tfsdk.Attribute{
						"force_renewal": {
							Type:        types.BoolType,
							Description: "Will force certificate to be renewed",
							Optional:    true,
							PlanModifiers: []tfsdk.AttributePlanModifier{
								tfsdk.RequiresReplaceIf(
									// The conditional function
									func(
										ctx context.Context,
										state attr.Value,
										config attr.Value,
										path path.Path,
									) (bool, diag.Diagnostics) {
										tflog.Debug(ctx, "Checking if 'force_renewal' is set to true")
										if state == nil {
											tflog.Debug(ctx, "State is nil, returning false for 'force_renewal'")
											return false, nil
										}
										forceRenewal, ok := config.(types.Bool)
										if ok && forceRenewal.Value {
											tflog.Debug(
												ctx, "force_renewal is true, "+
													"this resource will be forced to replace",
											)
											return true, nil
										}
										return false, nil
									},
									"Triggers resource replacement when 'force_renewal' is set to true.",
									`
Triggers replacement of resource when true.

> [!IMPORTANT] 
> This field will automatically be set to "true" when the certificate is eligible for renewal. If you do not wish to 
> auto renew the certificate, you must explicitly set this to "false".

`,
								),
							},
						},
						"renew_days": {
							Type:     types.Int64Type,
							Required: true,
							Description: "The renewal window, in days. Set a positive value to enable renewal-based replacement. With a positive value, when the time left until the certificate's `not_after` is " +
								"no more than this many days, or the certificate has already expired, the next plan " +
								"replaces (re-enrolls) the certificate; the plan marks `renew_eligible` as forcing the " +
								"replacement. Revocation is not considered.",
							//PlanModifiers:,
						},
						"renew_eligible": {
							Type:     types.BoolType,
							Computed: true,
							Description: "Calculated value. This is the attribute that forces a replacement: with a positive " +
								"`renew_days`, when the plan finds the certificate inside the renewal window " +
								"(the time left until `not_after` is no more than `renew_days` days, or the certificate has " +
								"already expired), it reports `renew_eligible` as `# forces replacement`. " +
								"Revocation does not change it.",
							PlanModifiers: []tfsdk.AttributePlanModifier{
								replaceIfNotAfterWithinRenewalDays,
							},
						},
						"revoke_on_renew": {
							Type:        types.BoolType,
							Optional:    true,
							Description: "Whether the existing certificate should be revoked on renewal. When `false`, the certificate is also not revoked when the resource is destroyed, regardless of `revoke_on_destroy`.",
						},
					},
				),
				Optional: true,
				//PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				//PlanModifiers: []tfsdk.AttributePlanModifier{
				//	tfsdk.RequiresReplaceIf(
				//		// The conditional function
				//		func(
				//			ctx context.Context,
				//			state attr.Value,
				//			plan attr.Value,
				//			path path.Path,
				//		) (bool, diag.Diagnostics) {
				//			tflog.Debug(ctx, "Checking if 'renew_eligible' is set to true")
				//			if state == nil {
				//				tflog.Debug(
				//					ctx,
				//					"State does not contain `renewal_config`, returning false for plan modifier",
				//				)
				//				return false, nil
				//			}
				//			if plan == nil {
				//				tflog.Debug(
				//					ctx,
				//					"Plan does not contain `renewal_config`, returning false for plan modifier",
				//				)
				//				return false, nil
				//			}
				//			stateRenewConfig, stateRenewConfigOk := state.(types.Object)
				//			if !stateRenewConfigOk {
				//				tflog.Debug(
				//					ctx,
				//					"State `renewal_config` is not an Object, returning false for plan modifier",
				//				)
				//				return false, nil
				//			}
				//
				//			tflog.Debug(ctx, "Parsing plan `renewal_config`")
				//			planObj, planRenewConfigOk := plan.(types.Object)
				//			if !planRenewConfigOk {
				//				tflog.Debug(
				//					ctx,
				//					"Plan `renewal_config` is not an Object, returning false for plan modifier",
				//				)
				//				return false, nil
				//			} else if planObj.IsNull() {
				//				tflog.Debug(ctx, "`renewal_config` is null in plan, returning false for plan modifier")
				//				return false, nil
				//			}
				//
				//			tflog.Debug(ctx, "Parsing plan `force_renewal`")
				//			planForceRenewalAttr, planForceRenewalOk := planObj.Attrs["force_renewal"]
				//			if planForceRenewalOk {
				//				tflog.Debug(ctx, "`force_renewal` is set in plan, checking value")
				//				if planForceRenewalAttr.Type(ctx) == types.BoolType && planForceRenewalAttr.(types.Bool).Value {
				//					tflog.Debug(
				//						ctx,
				//						"`force_renewal` is true in plan, returning true for plan modifier",
				//					)
				//					return true, nil
				//				}
				//			}
				//
				//			tflog.Debug(ctx, "Parsing state `renewal_config`")
				//			stateForceRenewalAttr, stateRenewConfigOk := stateRenewConfig.Attrs["force_renewal"]
				//			if stateRenewConfigOk {
				//				tflog.Debug(ctx, "`force_renewal` is set in state, checking value")
				//				if stateForceRenewalAttr.Type(ctx) == types.BoolType && stateForceRenewalAttr.(types.Bool).Value {
				//					tflog.Debug(ctx, "`force_renewal` is true in state, checking plan value is false")
				//					if planForceRenewalAttr != nil && !planForceRenewalAttr.IsNull() &&
				//						!planForceRenewalAttr.(types.Bool).Value {
				//						tflog.Debug(
				//							ctx, "force_renewal is true in state and false in plan, "+
				//								"plan value takes precedence, returning false plan modifier",
				//						)
				//						return false, nil
				//					}
				//					tflog.Debug(ctx, "`force_renewal` is true, returning true for plan modifier")
				//					return true, nil
				//				}
				//			}
				//
				//			tflog.Debug(ctx, "Parsing state `renew_eligible`")
				//			renewEligibleAttr, stateRenewEligibleOk := stateRenewConfig.Attrs["renew_eligible"]
				//			if stateRenewEligibleOk {
				//				tflog.Debug(ctx, "`renew_eligible` is set in state, checking value")
				//				if renewEligibleAttr.Type(ctx) == types.BoolType && renewEligibleAttr.(types.Bool).Value {
				//					tflog.Debug(ctx, "renew_eligible is true, returning true for plan modifier")
				//					return true, nil
				//				}
				//			}
				//			tflog.Debug(ctx, "No conditions met for plan modifier, returning false")
				//			return false, nil
				//		},
				//		"Triggers resource replacement when 'renew_eligible' or `force_renewal` are"+
				//			" calculated or set to `true`.",
				//		"Triggers resource replacement when 'renew_eligible' or `force_renewal` are"+
				//			" set to `true`.",
				//	),
				//},
				Computed: false,
				Description: "Configuration for certificate renewal. " +
					"This block is what makes Terraform replace (re-enroll) a certificate that is about to expire or " +
					"has expired. With a positive `renew_days`, the next plan replaces the certificate when the " +
					"time left until `not_after` is no more than `renew_days` days, or when it has already expired. " +
					"Without this block nothing replaces " +
					"a certificate for being expiring, expired or revoked; `is_expired`, `is_revoked` and " +
					"`expiry_warn_days` only report or warn. The block does not consider revocation. " +
					"IMPORTANT: This does not deploy the updated certificate to associated certificate store" +
					" locations/endpoints. " +
					"To deploy the updated certificate you must define a `keyfactor_certificate_deployment` resource" +
					" or deploy via the Command UI.",
				MarkdownDescription: "Configuration for certificate renewal. " +
					"This block is what makes Terraform replace (re-enroll) a certificate that is about to expire or has expired. " +
					"With a positive `renew_days`, the next plan replaces the certificate when the time left until `not_after` is no more than `renew_days` days, or when it has already expired. " +
					"Without this block nothing replaces a certificate for being expiring, expired or revoked; `is_expired`, `is_revoked` and `expiry_warn_days` only report or warn. The block does not consider revocation. " +
					"**Important:** This does not deploy the updated certificate to associated certificate store locations. To deploy the updated certificate you must define a `keyfactor_certificate_deployment` resource that references this certificate or deploy via the Command UI.",
			},
			"key_type": {
				Type:     types.StringType,
				Optional: true,
				Computed: true,
				Description: "Key algorithm for PFX enrollment: `RSA`, `ECC`, `Ed25519` or `Ed448`. " +
					"If omitted, the CA/template default is used. " +
					"Populated from the issued certificate on read. " +
					"Cannot be set when `csr` is also set. " +
					"Write the value exactly as listed, case included, and write `curve` as `P-256`, `P-384` or `P-521` rather than an alias such as `prime256v1`: " +
					"the certificate reads back with the listed name, so any other spelling makes Terraform plan a replacement on every run. " +
					"For the same reason, do not set `ECDSA`: it is accepted as a legacy alias of `ECC`, but the certificate reads back as `ECC`; use `ECC`.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), RequiresReplaceIfPreviouslySet()},
				Validators: []tfsdk.AttributeValidator{
					conflictsWithAttrValidator{otherAttr: "csr"},
				},
			},
			"key_size": {
				Type:     types.Int64Type,
				Optional: true,
				Computed: true,
				Description: "Key size in bits for PFX enrollment (e.g. 2048, 4096 for RSA; 256, 384, 521 for ECC). " +
					"If omitted, the CA/template default is used. " +
					"Populated from the issued certificate on read. " +
					"Cannot be set when `csr` is also set.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.UseStateForUnknown(), RequiresReplaceIfPreviouslySet()},
				Validators: []tfsdk.AttributeValidator{
					conflictsWithAttrValidator{otherAttr: "csr"},
				},
			},
			"curve": {
				Type:     types.StringType,
				Optional: true,
				Computed: true,
				Description: "ECC curve name for PFX enrollment (e.g. P-256, P-384, P-521). " +
					"Only relevant when key_type=ECC. " +
					"Populated from the issued certificate on read. " +
					"Cannot be set when `csr` is also set.",
				PlanModifiers: []tfsdk.AttributePlanModifier{useStateOrNullModifier{}, RequiresReplaceIfPreviouslySet()},
				Validators: []tfsdk.AttributeValidator{
					conflictsWithAttrValidator{otherAttr: "csr"},
				},
			},
		},
		Description: "Manages a certificate in Keyfactor Command using the `/Enrollment` and `/Certificates` APIs",
	}, nil
}

func (r resourceCommandCertificateType) NewResource(_ context.Context, p tfsdk.Provider) (
	tfsdk.Resource,
	diag.Diagnostics,
) {
	return resourceCommandCertificate{
		p: *(p.(*provider)),
	}, nil
}

type resourceCommandCertificate struct {
	p provider
}

func (r resourceCommandCertificate) Create(
	ctx context.Context,
	request tfsdk.CreateResourceRequest,
	response *tfsdk.CreateResourceResponse,
) {
	tflog.Info(ctx, "Create called on certificate resource")
	tflog.Debug(ctx, "Checking provider configuration")
	if !r.p.configured {
		response.Diagnostics.AddError(
			"Provider not configured",
			"The provider hasn't been configured before apply, likely because it depends on an unknown value from another resource. This leads to weird stuff happening, so we'd prefer if you didn't do that. Thanks!",
		)
		return
	}

	// Retrieve values from plan
	var plan CommandCertificate
	diags := request.Plan.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	certificateId := plan.ID.Value
	collectionId := plan.CollectionId.Value
	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "collection_id", collectionId)
	tflog.Info(ctx, "Create called on certificate resource")

	//sans := plan.SANs
	//metadata := plan.Metadata.Elems
	csr := plan.CSR.Value
	// If CSR and CommonName are both set, or neither are set, error
	if (plan.CSR.IsNull() && plan.CommonName.IsNull()) || (!plan.CSR.IsNull() && !plan.CommonName.IsNull()) || (csr == "" && plan.CommonName.IsNull()) {
		tflog.Error(ctx, "Invalid resource definition, CSR and CN are both null")
		response.Diagnostics.AddError(
			ERR_SUMMARY_INVALID_CERTIFICATE_RESOURCE,
			"You must provide either a CSR or a CN to create a certificate.",
		)
		return
	}
	if !plan.CSR.IsNull() && csr != "" { //Enroll CSR
		tflog.Debug(ctx, "Calling enrollCSR()")
		result, csrErr := r.enrollCSR(ctx, csr, &plan)
		if csrErr != nil && len(csrErr) > 0 {
			response.Diagnostics.Append(csrErr...)
			if csrErr.HasError() {
				return
			}

		}

		tflog.Debug(ctx, "Setting state")
		result.syncTfId()
		diags = response.State.Set(ctx, result)
		response.Diagnostics.Append(diags...)
		if response.Diagnostics.HasError() {
			tflog.Error(ctx, "Error setting state")
			return
		}

		return
	} else { //Enroll PFX
		tflog.Debug(ctx, "Calling enrollPFXV2()")
		result, pfxErr := r.enrollPFXV2(ctx, &plan)
		// Append unconditionally (mirroring the CSR branch above) so a
		// successful-but-warning-carrying result -- e.g. the orphan-recovery
		// "adopted a possibly-orphaned certificate" warning -- is not silently
		// dropped: Diagnostics.HasError() is only true for SeverityError, so
		// checking it before appending would discard any warning-only diags on
		// the non-error path.
		if len(pfxErr) > 0 {
			response.Diagnostics.Append(pfxErr...)
		}
		if pfxErr.HasError() {
			return
		}

		if result == nil {
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				"empty response returned from Keyfactor Command after PFX enrollment",
			)
			return
		}

		tflog.Debug(ctx, "Setting state")
		result.syncTfId()
		diags = response.State.Set(ctx, *result)
		response.Diagnostics.Append(diags...)
		if response.Diagnostics.HasError() {
			tflog.Error(ctx, "Error setting state")
			return
		}
	}

}

// preserveWriteOnlyEnrollmentFieldsFromState copies the write-only enrollment
// parameters from the prior Terraform state into the result struct that the
// Read path returns. The Keyfactor Command server does not echo these fields
// back on certificate GET responses, so if Read returned null/zero for them
// after Create the framework would surface "Provider produced inconsistent
// result after apply" because Create wrote the plan values into state.
//
// Fields preserved:
//   - collection_id: server has no concept of collection context on a stored
//     certificate; only meaningful at enrollment / lookup time.
//   - friendly_name: write-only enrollment parameter (CustomFriendlyName).
//   - use_cn_as_friendly_name: write-only enrollment parameter; the server
//     does not store this flag separately from the resolved friendly name.
//
// This helper exists primarily as a stable, directly-testable seam so a unit
// test can validate the fix for the "inconsistent result after apply"
// regression that existed in v2.8.0, without needing a full VCR cassette
// round-trip through Read.
func preserveWriteOnlyEnrollmentFieldsFromState(state CommandCertificate, result *CommandCertificate) {
	if result == nil {
		return
	}
	result.CollectionId = state.CollectionId
	result.FriendlyName = state.FriendlyName
	result.UseCNAsFriendlyName = state.UseCNAsFriendlyName
}

// ownerRoleNameForRead implements sentinel stability for owner_role_name's
// attribute contract: an explicit "" plan/config value declaratively clears
// the certificate's owner, while omitting the attribute entirely (Null)
// leaves ownership unmanaged. Command's GET /Certificates response cannot
// distinguish those two cases -- both report an empty OwnerRoleName -- so
// this reconstructs the right state value from serverOwnerRoleName (the
// server's current truth) and priorOwnerRoleName (the attribute's value
// before this Read):
//
//   - A non-empty serverOwnerRoleName always wins and is surfaced as-is, even
//     over a stale "" sentinel in prior state -- a real owner set out-of-band
//     (or by this resource's own prior Update) must always be drift-visible.
//   - An empty serverOwnerRoleName keeps the "" sentinel ONLY if prior state
//     itself already held it (Known, non-null, ""), so a declared
//     owner_role_name = "" stays settled against config instead of
//     collapsing to Null and manufacturing a permanent "" -> null -> ""
//     diff.
//   - Otherwise (empty serverOwnerRoleName, prior state Null/Unknown/never
//     the sentinel), the attribute was never declared/managed -- return
//     Null.
func ownerRoleNameForRead(serverOwnerRoleName string, priorOwnerRoleName types.String) types.String {
	if serverOwnerRoleName != "" {
		return types.String{Value: serverOwnerRoleName}
	}
	if !priorOwnerRoleName.Null && !priorOwnerRoleName.Unknown && priorOwnerRoleName.Value == "" {
		return types.String{Value: ""}
	}
	return types.String{Null: true}
}

// requestIDForRead is the command_request_id Read stores: the request ID Command reports for the certificate, or
// the value already in state when Command reports none (an unset request ID is 0, and 0 is never a real one), so
// a refresh keeps what Create or ImportState stored. When neither has one it is 0, the value a certificate without
// a request ID has always had here (and what a PFX enrollment stores), never null: UseStateForUnknown does not
// carry a null value forward, so every plan that changes something else would show it as "(known after apply)"
// (Command 26.2.2 reports no request ID for any certificate). Read used to leave the attribute out of its result,
// which replaced a real request ID with 0 on the first refresh.
func requestIDForRead(certGetResp *api.GetCertificateResponse, prior types.Int64) types.Int64 {
	if certGetResp != nil && certGetResp.CertRequestId > 0 {
		return types.Int64{Value: int64(certGetResp.CertRequestId)}
	}
	if prior.Unknown || prior.Null {
		return types.Int64{Value: 0}
	}
	return prior
}

// requestIDFromPlanOrRecord is the command_request_id Update stores. An update never changes the certificate's
// request ID, and the plan carries the one in state (UseStateForUnknown), so a known planned value is stored as
// it is: Terraform rejects an apply that stores anything else. A plan with nothing to carry (no request ID in
// state) leaves it unknown, and an unknown value must never reach the state, so it is learned from the certificate
// record Update has just read, as Read does.
func requestIDFromPlanOrRecord(plan types.Int64, certGetResp *api.GetCertificateResponse, state types.Int64) types.Int64 {
	if !plan.Unknown {
		return plan
	}
	return requestIDForRead(certGetResp, state)
}

// requestIDFromEnrollment is the command_request_id stored for a new certificate: the request ID of the
// enrollment, or 0 when the response carried none (as a PFX enrollment stores it; see requestIDForRead).
func requestIDFromEnrollment(requestID int) types.Int64 {
	return types.Int64{Value: int64(requestID)}
}

func (r resourceCommandCertificate) Read(
	ctx context.Context,
	request tfsdk.ReadResourceRequest,
	response *tfsdk.ReadResourceResponse,
) {
	var state CommandCertificate
	tflog.Info(ctx, "Read called on CommandCertificate resource")
	if response == nil {
		tflog.Warn(ctx, "nil ReadResourceResponse")
	}

	tflog.Debug(ctx, "Reading state file")
	diags := request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		tflog.Error(ctx, "Error reading state file")
		return
	}

	// Determine certificate ID type and resolve CN or thumbprint
	certificateID, idTypeErr := strconv.Atoi(state.ID.Value)
	if idTypeErr != nil {
		certificateID = UNKNOWN_CERTIFICATE_ID
	}
	collectionIdInt := int(state.CollectionId.Value)

	thumbprint, commonName := determineCertificateIdType(state.ID.Value)
	logInitialCertificateFields(ctx, certificateID, commonName, thumbprint, collectionIdInt)

	// Prepare args for API call
	apiArgs := prepareCertificateContextArgs(certificateID, collectionIdInt, thumbprint, commonName)

	// Fetch certificate context
	certGetResp, apiErr := r.p.client.GetCertificateContext(apiArgs)
	if isCertificateNotFoundError(apiErr) && certificateConfirmedGone(ctx, r.p.client, apiArgs) {
		// The certificate was deleted from Command outside Terraform. Remove it from the state so the next plan
		// re-creates it, as other resources do for a 404. Any other failed read stays a hard error below.
		// (ImportState does not do this: importing an id that does not exist is an error.)
		tflog.Warn(ctx, fmt.Sprintf("Certificate '%s' was not found in Keyfactor Command, removing it from the state: %s", state.ID.Value, apiErr))
		response.Diagnostics.AddWarning(
			"Certificate not found",
			fmt.Sprintf(
				"Certificate '%s' no longer exists in Keyfactor Command (%s). It has been removed from the Terraform "+
					"state, and the next plan will create it again.", state.ID.Value, apiErr,
			),
		)
		response.State.RemoveResource(ctx)
		return
	}
	if certificateRecordUnavailable(ctx, certGetResp, apiErr, state.ID.Value, &response.Diagnostics) {
		// The error is recorded. Stop here, leaving the state as it was: nothing was read, so there is no
		// certificate to recover or download, and carrying on only added errors that hid the real one (and
		// sent certificate ID 0 to the client when the id is not a number).
		tflog.Warn(ctx, fmt.Sprintf("Failed to retrieve certificate from GET /Certificates/%s", state.ID.Value))
		return
	}

	// certificate_format is not case-sensitive and is stored as it was written ("pfx"), so the value is
	// normalised before anything branches on it: certificateFormat is what Command is asked for, and
	// outputFormat ("PEM" for an unset or STORE format) decides which attributes are populated.
	certificateFormat := strings.ToUpper(strings.TrimSpace(state.CertificateFormat.Value))
	if certificateFormat == "" {
		certificateFormat = DEFAULT_CERTIFICATE_ENROLLMENT_FORMAT
	}
	outputFormat := effectiveCertificateFormat(certificateFormat)

	// The password the keystore is recovered with: key_password, else the enrollment_password already in
	// state. It is reported as enrollment_password below when a keystore is stored. RecoverCertificate
	// requires a non-empty password (it encrypts the PFX response with it), so generate one if neither stored
	// password is available.
	recoverPassword := keystoreRecoveryPassword(state.KeyPassword, state.EnrollmentPassword)
	if recoverPassword == "" {
		generated, pwErr := generatePassword(PFXPasswordLength, PFXPasswordSpecialChars, PFXPasswordDigits, PFXPasswordUpperCases)
		if pwErr != nil {
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
				fmt.Sprintf("Unable to generate a private key recovery password: %s", pwErr),
			)
			return
		}
		recoverPassword = generated
	}

	// Attempt to recover or download certificate from Command
	leafPEM, chainPEM, pKeyPEM, rawData, rDiags := recoverOrDownloadCertificate(
		ctx,
		certificateID,
		collectionIdInt,
		recoverPassword,
		r.p.client,
		certificateFormat,
	)

	// If the configured format (e.g. "STORE"→PEM) doesn't return the private key,
	// do a secondary PFX recovery attempt so that private_key stays populated in
	// state and drift-check doesn't report "changed outside Terraform".
	if pKeyPEM == "" && certGetResp != nil && certGetResp.HasPrivateKey {
		pKeyPEM, _, _, _, _ = recoverPrivateKeyFromKeyfactorCommand(
			ctx, certificateID, collectionIdInt, recoverPassword, r.p.client, "PFX",
		)
	}

	// Handle leaf PEM encoding for certificates without private keys
	if certGetResp != nil && leafPEM == "" {
		leafPEM, _ = encodeCertificate(ctx, certGetResp.ContentBytes, certificateID)
	} else if rawData != nil && leafPEM == "" {
		leafPEM, _ = encodeCertificate(ctx, rawData, certificateID)
	}

	if leafPEM == "" {
		response.Diagnostics.Append(rDiags...)
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
			fmt.Sprintf(
				"Failed to retrieve certificate '%s' from Keyfactor Command. "+
					"Please check the certificate ID and try again.", state.ID.Value,
			),
		)
		return
	}

	// Guard against upstream paths returning a CA/root as the leaf when Command
	// sends a non-leaf-first chain (e.g. UnpackPEM's certificates[0] or
	// DecodeChain's last-cert fallback). Re-select the true leaf from leaf+chain.
	leafPEM, chainPEM = reselectLeafFromChain(ctx, leafPEM, chainPEM)

	leaf, lDiags := parseLeafCert(
		ctx,
		leafPEM,
	)
	response.Diagnostics.Append(lDiags...)
	if response.Diagnostics.HasError() {
		tflog.Error(ctx, "Error parsing certificate")
		return
	} else if leaf == nil {
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
			fmt.Sprintf(
				"Failed to parse certificate '%s' from Keyfactor Command. "+
					"Please check the certificate ID and try again.", state.ID.Value,
			),
		)
		return
	}

	notBeforeStr := leaf.NotBefore.UTC().Format(time.RFC3339)
	notAfterStr := leaf.NotAfter.UTC().Format(time.RFC3339)
	sn := normalizeSerialNumber(leaf.SerialNumber.String())
	issuerDN := leaf.Issuer.String()
	tp, _ := api.GetCertificateThumbprint(leaf)
	tp = normalizeThumbprint(tp)
	fullChain := chainPEM
	if !strings.Contains(fullChain, leafPEM) {
		fullChain = leafPEM + chainPEM
	}

	caName := state.CertificateAuthority.Value
	templateName := state.CertificateTemplate.Value
	metadata := state.Metadata

	cn, l, s, c, o, ou := parseSubjectToTfState(*leaf)
	var warningDays int
	if state.ExpiryWarningDays.Null || state.ExpiryWarningDays.Unknown || state.ExpiryWarningDays.Value <= 0 {
		warningDays = DEFAULT_EXPIRY_WARNING_DAYS
	} else {
		warningDays = int(state.ExpiryWarningDays.Value)
	}

	var (
		revoked bool
		expired bool
		//expiring bool
		cDiags diag.Diagnostics
	)
	tflog.Debug(ctx, "Calling checkCertDiags()")
	revoked, _, expired, cDiags = checkCertDiags(ctx, certGetResp, warningDays, leaf)
	response.Diagnostics.Append(cDiags...)
	if certGetResp != nil {
		// Preserve the user's original certificate_authority value when the server
		// returns a fully-qualified name (e.g. "hostname\\LogicalName") but the user
		// specified only the logical name.  This prevents spurious plan drift on
		// an attribute that carries RequiresReplace semantics.
		remoteCaName := certGetResp.CertificateAuthorityName
		if remoteCaName != "" {
			if caName == "" {
				// caName empty (e.g., enrollment-pattern enrollment with no
				// user-supplied certificate_authority): populate from server so
				// the resource reflects which CA actually issued the cert.
				caName = remoteCaName
			} else if remoteCaName != caName {
				// Check if the remote CA name ends with the state value (logical name match)
				if !strings.HasSuffix(remoteCaName, "\\"+caName) && !strings.HasSuffix(remoteCaName, "\\\\"+caName) {
					caName = remoteCaName
				} else {
					tflog.Debug(
						ctx,
						fmt.Sprintf(
							"Preserving user-supplied certificate_authority %q (remote returned %q)",
							caName,
							remoteCaName,
						),
					)
				}
			}
		}
		certificateID = certGetResp.Id
		//templateName = certGetResp.TemplateName
		metadata = flattenMetadata(certGetResp.Metadata)
	}

	renewalConfig := state.RenewalConfig
	if state.RenewalConfig != nil {
		tflog.Debug(ctx, "RenewalConfig is not nil, checking renewal eligibility")
		renewalConfig = &CertificateAutoRenewConfig{
			ForceRenewal: state.RenewalConfig.ForceRenewal,
			RenewDays:    state.RenewalConfig.RenewDays,
			//RenewEligible: types.Bool{
			//	Value: renewEligible,
			//},
			RevokeOnRenew: state.RenewalConfig.RevokeOnRenew,
		}
		if state.RenewalConfig.RenewDays.Value != 0 {
			ctx = tflog.SetField(ctx, "renew_days", state.RenewalConfig.RenewDays.Value)
			tflog.Info(ctx, "Checking if certificate is eligible for renewal.")
			renewDays := int(state.RenewalConfig.RenewDays.Value)
			renewEligible, _, _ := isExpiring(ctx, leaf, renewDays)
			renewalConfig.RenewEligible = types.Bool{
				Unknown: false,
				Null:    false,
				Value:   renewEligible,
			}
			if renewEligible {
				tflog.Debug(ctx, "Certificate is eligible for renewal, setting `force_renewal` to true")
				renewalConfig.ForceRenewal = types.Bool{
					Unknown: false,
					Null:    false,
					Value:   true, // Force this to true to trigger plan modifier replacement on next run
				}

				if !state.CommonName.IsNull() {
					diags.AddWarning(
						"Certificate renewal eligible",
						fmt.Sprintf(
							"Certificate with common name '%s'(%s) is eligible for renewal, "+
								"please run `terraform apply` to renew it.",
							state.CommonName.Value, state.ID.Value,
						),
					)
				} else {

					diags.AddWarning(
						"Certificate renewal eligible",
						fmt.Sprintf(
							"Certificate '%s' is eligible for renewal, please run `terraform apply` to renew it.",
							state.ID.Value,
						),
					)

				}

			}
		} else {
			renewalConfig.RenewEligible = state.RenewalConfig.RenewEligible
		}
	}

	if !state.CSR.IsNull() {
		// Check if DNSSANs, IPSANs, and URISANs are empty and set them to null if they are
		if len(state.DNSSANs.Elems) != 0 {
			diags.AddWarning(
				"`dns_sans` are set but not used in CSR enrollment.",
				"The `dns_sans` field is not used in CSR enrollment, "+
					"they will be ignored. Please include the SANs in the CSR instead.",
			)
		}
		if len(state.IPSANs.Elems) != 0 {
			diags.AddWarning(
				"`ip_sans` are set but not used in CSR enrollment.",
				"The `ip_sans` field is not used in CSR enrollment, "+
					"they will be ignored. Please include the SANs in the CSR instead.",
			)
		}

		if len(state.URISANs.Elems) != 0 {
			diags.AddWarning(
				"`uri_sans` are set but not used in CSR enrollment.",
				"The `uri_sans` field is not used in CSR enrollment, "+
					"they will be ignored. Please include the SANs in the CSR instead.",
			)
		}
	}

	enrollmentPatternId := certGetResp.EnrollmentPatternId
	enrollmentPatternIdStr := fmt.Sprintf("%d", enrollmentPatternId)

	var enrollmentPatternName string

	if state.EnrollmentPattern.Value != enrollmentPatternIdStr {
		enrollmentPatternResp, epnErr := r.p.client.GetEnrollmentPattern(enrollmentPatternId)
		if epnErr != nil {
			tflog.Warn(ctx, fmt.Sprintf("Failed to retrieve enrollment pattern name for ID %d", enrollmentPatternId))
			if !state.EnrollmentPattern.Unknown && !state.EnrollmentPattern.Null {
				enrollmentPatternName = state.EnrollmentPattern.Value
			}
		} else {
			enrollmentPatternNamePtr := enrollmentPatternResp.Name
			if enrollmentPatternNamePtr != "" {
				enrollmentPatternName = enrollmentPatternNamePtr
			} else {
				enrollmentPatternName = fmt.Sprintf("%d", enrollmentPatternId)
			}
		}
	} else {
		enrollmentPatternName = state.EnrollmentPattern.Value
	}

	var serverOwnerRoleName string
	if certGetResp != nil {
		serverOwnerRoleName = certGetResp.OwnerRoleName
	}
	tflog.Debug(ctx, "Creating state object for certificate.")
	result := CommandCertificate{
		ID:                 state.ID,
		CSR:                state.CSR,
		CommonName:         cn,
		Locality:           l,
		State:              s,
		Country:            c,
		Organization:       o,
		OrganizationalUnit: ou,
		DNSSANs:            state.DNSSANs,
		IPSANs:             state.IPSANs,
		URISANs:            state.URISANs,
		SerialNumber:       types.String{Value: sn, Null: isNullString(sn)},
		IssuerDN:           types.String{Value: issuerDN, Null: isNullString(issuerDN)},
		Thumbprint:         types.String{Value: tp, Null: isNullString(tp)},
		//PEM:                types.String{Value: leafPEM, Null: isNullString(leafPEM) || certificateFormat == "PEM"},
		//PEMCACert:          types.String{Value: chainPEM, Null: isNullString(chainPEM) || certificateFormat == "PEM"},
		//PEMChain:           types.String{Value: fullChain, Null: isNullString(fullChain) || certificateFormat == "PEM"},
		//PrivateKey:         types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM) || certificateFormat == "PEM"},
		PEM:                types.String{Null: true},
		PEMCACert:          types.String{Null: true},
		PEMChain:           types.String{Null: true},
		PrivateKey:         types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)},
		PFX:                types.String{Null: true},
		JKS:                types.String{Null: true},
		Zip:                types.String{Null: true},
		KeyPassword:        state.KeyPassword,
		EnrollmentPassword: state.EnrollmentPassword,
		CertificateAuthority: types.String{
			Value: caName,
			Null:  isNullString(caName),
		},
		CertificateFormat: state.CertificateFormat,
		//CertificateTemplate: types.String{Value: templateName, Null: isNullString(templateName)},
		Metadata:          metadata,
		CertificateId:     types.Int64{Value: int64(certificateID), Null: isNullId(certificateID)},
		RequestId:         requestIDForRead(certGetResp, state.RequestId),
		ExpiryWarningDays: state.ExpiryWarningDays,
		IsExpired: types.Bool{
			Value: expired,
		},
		IsRevoked: types.Bool{
			Value: revoked,
		},
		IsPendingRevocation: types.Bool{
			Value: certGetResp != nil && strings.Contains(strings.ToLower(certGetResp.CertStateString), "pending"),
		},
		RenewalConfig: renewalConfig,
		// owner_role_name attribute contract: omitting it from config leaves
		// ownership unmanaged; an explicit "" declaratively clears it. The
		// wire (Command's GET /Certificates response) cannot distinguish "no
		// owner" from "the declared clear sentinel" -- both report "" -- so
		// sentinel stability must be reconstructed here: if the server
		// reports a real owner, that always wins (drift-visible, even over a
		// stale sentinel); otherwise, keep state at the "" sentinel only if
		// prior state itself already held it, and fall back to Null
		// (unmanaged) otherwise. Without this, an explicit owner_role_name =
		// "" would collapse straight to Null on every Read, manufacturing a
		// permanent "" -> null -> "" diff since config still declares "".
		OwnerRoleName:       ownerRoleNameForRead(serverOwnerRoleName, state.OwnerRoleName),
		EnrollmentPattern:   state.EnrollmentPattern,   // This may be mutated below
		CertificateTemplate: state.CertificateTemplate, // This may be mutated below
		NotBefore: types.String{
			Value: notBeforeStr,
			Null:  isNullString(notBeforeStr),
		},
		NotAfter: types.String{
			Value: notAfterStr,
			Null:  isNullString(notAfterStr),
		},
		RevocationEffDate: state.RevocationEffDate,
		RevokeOnDestroy:   state.RevokeOnDestroy,
		KeyType:           state.KeyType,
		KeySize:           state.KeySize,
		Curve:             state.Curve,
	}

	// Preserve write-only enrollment fields (collection_id, friendly_name,
	// use_cn_as_friendly_name) that the server does not return on GET. Without
	// this, Create -> Read produces "Provider produced inconsistent result
	// after apply" because the plan value would be replaced by null.
	preserveWriteOnlyEnrollmentFieldsFromState(state, &result)

	if certGetResp != nil {
		if certGetResp.RevocationEffDate != "" {
			result.RevocationEffDate = types.String{
				Value: certGetResp.RevocationEffDate,
				Null:  isNullString(certGetResp.RevocationEffDate),
			}
		}
		if certGetResp.KeyAlgorithm != "" {
			result.KeyType = types.String{Value: normalizeKeyAlgorithm(certGetResp.KeyAlgorithm)}
		}
		if certGetResp.KeySizeInBits > 0 {
			result.KeySize = types.Int64{Value: int64(certGetResp.KeySizeInBits)}
		}
		if certGetResp.Curve != "" {
			result.Curve = types.String{Value: curveOIDToName(certGetResp.Curve)}
		}

	}

	// handle template name + enrollment pattern sets
	// Both may be set (enrollment pattern takes precedence per API docs).
	// Update state values if the server returned different names.
	if !state.EnrollmentPattern.Null && !state.EnrollmentPattern.Unknown {
		if state.EnrollmentPattern.Value != enrollmentPatternName {
			result.EnrollmentPattern = types.String{
				Value: enrollmentPatternName,
				Null:  isNullString(enrollmentPatternName),
			}
			tflog.Debug(
				ctx,
				fmt.Sprintf(
					"Setting enrollment pattern name to '%s' from fetched value",
					enrollmentPatternName,
				),
			)
		}
	}
	if !state.CertificateTemplate.Null && !state.CertificateTemplate.Unknown {
		if state.CertificateTemplate.Value != templateName {
			result.CertificateTemplate = types.String{
				Value: templateName,
				Null:  isNullString(templateName),
			}
			tflog.Debug(
				ctx,
				fmt.Sprintf("Setting template name to '%s' from fetched value", templateName),
			)
		}
	}
	// If only template is set (no enrollment pattern), null out enrollment pattern
	// to avoid forcing a replacement on next run.
	if !state.CertificateTemplate.Null && (state.EnrollmentPattern.Null || state.EnrollmentPattern.Unknown) {
		result.EnrollmentPattern = types.String{
			Null: true,
		}
	}

	if !state.CSR.IsNull() {
		// CSR cert in normal operation: preserve subject fields from state.
		// (The CN/SANs live in the CSR, not the config, so we must not let
		// the cert parse overwrite what was there.)
		result.CommonName = state.CommonName
		result.Locality = state.Locality
		result.State = state.State
		result.Country = state.Country
		result.Organization = state.Organization
		result.OrganizationalUnit = state.OrganizationalUnit
	} else if certGetResp != nil && !certGetResp.HasPrivateKey {
		// CSR cert after import: CSR is null in state (it was never stored
		// during import), but the cert has no server-side private key, so
		// this must be a CSR-enrolled cert.  The Terraform config will not
		// set common_name / SANs (they are embedded in the CSR), so preserve
		// nulls to avoid RequiresReplace drift on every post-import plan.
		result.CommonName = state.CommonName
		result.Locality = state.Locality
		result.State = state.State
		result.Country = state.Country
		result.Organization = state.Organization
		result.OrganizationalUnit = state.OrganizationalUnit
	}

	switch outputFormat {
	case "PEM":
		result.PEM = types.String{Value: leafPEM, Null: isNullString(leafPEM)}
		result.PEMCACert = types.String{Value: chainPEM, Null: isNullString(chainPEM)}
		result.PEMChain = types.String{Value: fullChain, Null: isNullString(fullChain)}
		result.PrivateKey = types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)}
	case "JKS":
		if rawData != nil {
			result.JKS = types.String{Value: *rawData, Null: isNullString(*rawData)}
		}
	case "PFX":
		if rawData != nil {
			result.PFX = types.String{Value: *rawData, Null: isNullString(*rawData)}
		}
	case "ZIP":
		if rawData != nil {
			result.Zip = types.String{Value: *rawData, Null: isNullString(*rawData)}
		}
	default:
		// should never happen due to validation
		tflog.Warn(ctx, fmt.Sprintf("Unknown certificate format '%s'", state.CertificateFormat.Value))
		result.PEM = types.String{Value: leafPEM, Null: isNullString(leafPEM)}
		result.PEMCACert = types.String{Value: chainPEM, Null: isNullString(chainPEM)}
		result.PEMChain = types.String{Value: fullChain, Null: isNullString(fullChain)}
		result.PrivateKey = types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)}
	}

	// The keystore that was just recovered is protected by recoverPassword, so that is the password that has
	// to be reported as enrollment_password, or the stored pfx, jks or zip could not be opened with it. It is
	// the one already stored unless key_password is set and differs from it (key_password changed in place, or
	// a state that kept the previous password), or no password was stored at all and one was generated above.
	// (For PEM the password protects nothing that is stored, so enrollment_password is left as it is.)
	if rawData != nil && *rawData != "" && isKeystoreFormat(outputFormat) {
		result.EnrollmentPassword = types.String{Value: recoverPassword}
	}

	// ca_certificate is public issuer information that never changes for a given
	// certificate. If the format-specific download path did not populate it (e.g.
	// STORE/PFX/JKS/ZIP formats, or when key_password is absent after import),
	// fall back to the prior state value so it doesn't oscillate on every plan.
	if result.PEMCACert.IsNull() && !state.PEMCACert.IsNull() {
		result.PEMCACert = state.PEMCACert
	}

	// Set state
	tflog.Debug(ctx, "Setting state")
	result.syncTfId()
	sDiags := response.State.Set(ctx, &result)
	response.Diagnostics.Append(sDiags...)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}

// certificateOwnerRoleChanged reports whether Update should send a
// PUT /Certificates/{id}/Owner request. owner_role_name's attribute
// contract: omitting it from config (plan Null/Unknown) means ownership is
// unmanaged -- Terraform must never send a clearing value just because the
// attribute wasn't declared. Only a genuinely Known plan value (including an
// explicit "" clear sentinel) that differs from the prior state's value
// triggers a change.
func certificateOwnerRoleChanged(plan, state CommandCertificate) bool {
	if plan.OwnerRoleName.Null || plan.OwnerRoleName.Unknown {
		return false
	}
	return plan.OwnerRoleName.Value != state.OwnerRoleName.Value
}

// ownerChangeRequestForPlan builds the PUT /Certificates/{id}/Owner payload
// for a declared owner_role_name plan value. Only called when
// certificateOwnerRoleChanged reports a change, so ownerRoleName is always a
// Known plan value here (never Null/Unknown).
//
// An explicit empty string ("") is the declarative "clear ownership"
// sentinel: per the Keyfactor Command API (PUT /Certificates/{id}/Owner
// Swagger doc: "If removing the owner, leave both empty"), a request with
// both NewRoleId and NewRoleName unset clears the certificate's owner --
// confirmed against a v25.x lab: HTTP 204, subsequent GET shows
// OwnerRoleId/OwnerRoleName null. api.OwnerRequest's fields are `omitempty`
// pointers, so &api.OwnerRequest{} serializes to exactly `{}` (a non-nil
// pointer to an empty string, by contrast, is NOT omitted by encoding/json --
// omitempty only checks for a nil pointer -- so this must be a genuinely nil
// field, not `NewRoleName: &""`).
//
// A non-empty value may be either a numeric role ID or a role name; try
// parsing as an int first and fall back to treating it as a name.
func ownerChangeRequestForPlan(ownerRoleName string) *api.OwnerRequest {
	if ownerRoleName == "" {
		return &api.OwnerRequest{}
	}
	if ownerInt, convErr := strconv.Atoi(ownerRoleName); convErr == nil {
		return &api.OwnerRequest{NewRoleId: &ownerInt}
	}
	return &api.OwnerRequest{NewRoleName: &ownerRoleName}
}

func (r resourceCommandCertificate) Update(
	ctx context.Context,
	request tfsdk.UpdateResourceRequest,
	response *tfsdk.UpdateResourceResponse,
) {
	tflog.Info(ctx, "Update called on certificate resource")
	// Get plan values
	var plan CommandCertificate
	tflog.Debug(ctx, "Reading plan file")
	diags := request.Plan.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		tflog.Error(ctx, "Error reading plan file")
		return
	}

	// Get current state
	var state CommandCertificate
	tflog.Debug(ctx, "Reading state file")
	diags = request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		tflog.Debug(ctx, "Error reading state file")
		return
	}

	csr := plan.CSR.Value

	if (plan.CSR.IsNull() && plan.CommonName.IsNull()) || (!plan.CSR.IsNull() && !plan.CommonName.IsNull()) || (csr == "" && plan.CommonName.IsNull()) {
		tflog.Error(
			ctx,
			"Invalid certificate resource definition, must provide either a CSR or a CN to create a certificate",
		)
		response.Diagnostics.AddError(
			ERR_SUMMARY_INVALID_CERTIFICATE_RESOURCE,
			"You must provide either a CSR or a CN to create a certificate.",
		)
		return
	}

	// Use plan.CollectionId so that when the user changes collection_id in config,
	// the API call uses the new value (collection context is a permission hint, not
	// a resource-identity field).
	collectionIdInt := int(plan.CollectionId.Value)

	thumbprint, commonName := determineCertificateIdType(state.ID.Value)
	certificateID := int(state.CertificateId.Value)
	logInitialCertificateFields(ctx, certificateID, commonName, thumbprint, collectionIdInt)

	// Prepare args for API call
	apiArgs := prepareCertificateContextArgs(certificateID, collectionIdInt, thumbprint, commonName)

	var (
		revoked bool
		expired bool
		//expiring bool
		cDiags diag.Diagnostics
	)

	var warningDays int
	if plan.ExpiryWarningDays.Null || plan.ExpiryWarningDays.Unknown || plan.ExpiryWarningDays.Value <= 0 {
		warningDays = DEFAULT_EXPIRY_WARNING_DAYS
	} else {
		warningDays = int(plan.ExpiryWarningDays.Value)
	}

	// Fetch certificate context
	certGetResp, apiErr := r.p.client.GetCertificateContext(apiArgs)
	if hasAPIErrors(ctx, apiErr, state.ID.Value, &response.Diagnostics) {
		// GetCertificateContext returns (nil, err) on failure; hasAPIErrors has
		// already appended an error diagnostic. We MUST return here, otherwise
		// the certGetResp.ContentBytes dereference below panics with a nil
		// pointer (SIGSEGV). The Read path was hardened with certGetResp != nil
		// guards in v2.9.0; this aligns Update with that behavior.
		tflog.Error(ctx, fmt.Sprintf("Failed to retrieve certificate from GET /Certificates/%d", certificateID))
		return
	}
	if certGetResp == nil {
		// Defensive: GET returned no error but a nil response. Returning here
		// prevents a nil-pointer dereference on certGetResp.ContentBytes below.
		tflog.Error(ctx, fmt.Sprintf("GET /Certificates/%d returned a nil response", certificateID))
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_UPDATE,
			fmt.Sprintf(
				"Could not retrieve certificate '%s' from Keyfactor Command during update: "+
					"the API returned an empty response.", state.ID.Value,
			),
		)
		return
	}

	leaf, lDiags := parseLeafCert(
		ctx,
		certGetResp.ContentBytes,
	)
	if lDiags.HasError() {
		//this should never happen unless state has been manually manipulated
		response.Diagnostics.Append(lDiags...)
		return
	}

	tflog.Debug(ctx, "Calling checkCertDiags()")
	revoked, _, expired, cDiags = checkCertDiags(ctx, certGetResp, warningDays, leaf)
	response.Diagnostics.Append(cDiags...)
	//if certGetResp != nil {
	//	caName = certGetResp.CertificateAuthorityName
	//	certificateID = certGetResp.Id
	//	//templateName = certGetResp.TemplateName
	//	metadata = flattenMetadata(certGetResp.Metadata)
	//}

	renewalConfig := plan.RenewalConfig
	if plan.RenewalConfig != nil {
		renewalConfig = &CertificateAutoRenewConfig{
			ForceRenewal: plan.RenewalConfig.ForceRenewal,
			RenewDays:    plan.RenewalConfig.RenewDays,
			//RenewEligible: types.Bool{
			//	Value: renewEligible,
			//},
			RevokeOnRenew: plan.RenewalConfig.RevokeOnRenew,
		}
		if plan.RenewalConfig.RenewDays.Value != 0 {
			ctx = tflog.SetField(ctx, "renew_days", plan.RenewalConfig.RenewDays.Value)
			tflog.Info(ctx, "Checking if certificate is eligible for renewal.")
			renewDays := int(plan.RenewalConfig.RenewDays.Value)
			renewEligible, _, _ := isExpiring(ctx, leaf, renewDays)
			renewalConfig.RenewEligible = types.Bool{
				Unknown: false,
				Null:    false,
				Value:   renewEligible,
			}
		}
	}

	// Check if ownerrolename has changed. certificateOwnerRoleChanged refuses
	// to fire when config omits owner_role_name (plan Null/Unknown) --
	// ownership stays unmanaged in that case, never cleared as a side effect
	// of an unrelated Update.
	if certificateOwnerRoleChanged(plan, state) {
		tflog.Debug(ctx, "OwnerRoleName has changed, updating certificate owner role.")
		ownerRequest := ownerChangeRequestForPlan(plan.OwnerRoleName.Value)

		oErr := r.p.client.ChangeCertificateOwnerRole(certificateID, ownerRequest)
		if oErr != nil {
			response.Diagnostics.AddError(
				"Certificate owner update error.",
				fmt.Sprintf(
					"Could not update cert '%s''s owner role to %s on Keyfactor: ",
					state.ID.Value, plan.OwnerRoleName.Value,
				)+oErr.Error(),
			)
			return
		}
	}

	if csr != "" {
		tflog.Debug(ctx, "Creating certificate from CSR.")

		var dnsSANs []string
		var ipSANs []string
		var uriSANs []string
		var planMetadata map[string]string
		var stateMetadata map[string]string
		response.Diagnostics.Append(state.DNSSANs.ElementsAs(ctx, &dnsSANs, true)...)
		response.Diagnostics.Append(state.IPSANs.ElementsAs(ctx, &ipSANs, true)...)
		response.Diagnostics.Append(state.URISANs.ElementsAs(ctx, &uriSANs, true)...)
		response.Diagnostics.Append(plan.Metadata.ElementsAs(ctx, &planMetadata, false)...)
		response.Diagnostics.Append(state.Metadata.ElementsAs(ctx, &stateMetadata, false)...)

		//diags = request.Plan.Get(ctx, &metadata)

		if response.Diagnostics.HasError() {
			return
		}

		certificateIdInt, cIdErr := strconv.Atoi(state.ID.Value)
		if cIdErr != nil {
			certificateIdInt = int(state.CertificateId.Value)
		}

		sans := append(dnsSANs, ipSANs...)
		sans = append(sans, uriSANs...)

		tflog.Debug(ctx, fmt.Sprintf("Creating certificate with SANs: %s", sans))
		metaInterface := make(map[string]interface{})
		for k, v := range planMetadata {
			metaInterface[k] = v
		}
		if !plan.Metadata.Equal(state.Metadata) {
			tflog.Debug(ctx, "Metadata is updated. Attempting to update metadata on Keyfactor.")

			err := r.p.client.UpdateMetadata(
				&api.UpdateMetadataArgs{
					CertID:   certificateIdInt,
					Metadata: metaInterface,
				},
			)
			if err != nil {
				response.Diagnostics.AddError(
					"Certificate metadata update error.",
					fmt.Sprintf("Could not update cert '%s''s metadata on Keyfactor: ", state.ID.Value)+err.Error(),
				)
				return
			}
		}

		// Set state
		var result = CommandCertificate{
			ID:                   types.String{Value: state.ID.Value},
			CSR:                  plan.CSR,
			CommonName:           plan.CommonName,
			Locality:             plan.Locality,
			State:                plan.State,
			Country:              plan.Country,
			Organization:         plan.Organization,
			OrganizationalUnit:   plan.OrganizationalUnit,
			DNSSANs:              knownListFromPlan(plan.DNSSANs),
			IPSANs:               knownListFromPlan(plan.IPSANs),
			URISANs:              knownListFromPlan(plan.URISANs),
			SerialNumber:         state.SerialNumber,
			IssuerDN:             state.IssuerDN,
			Thumbprint:           state.Thumbprint,
			PEM:                  state.PEM,
			PEMCACert:            state.PEMCACert,
			PEMChain:             state.PEMChain,
			PrivateKey:           state.PrivateKey,
			KeyPassword:          plan.KeyPassword,
			EnrollmentPassword:   state.EnrollmentPassword,
			CertificateId:        state.CertificateId,
			RequestId:            requestIDFromPlanOrRecord(plan.RequestId, certGetResp, state.RequestId),
			CertificateAuthority: knownStringFromPlan(plan.CertificateAuthority),
			CertificateTemplate:  plan.CertificateTemplate,
			Metadata:             knownMetadataFromPlan(plan.Metadata),
			// friendly_name/use_cn_as_friendly_name are plain Optional (not Computed)
			// attributes: Terraform's plan has already resolved their final value from
			// config before Update ever runs, so the provider has no discretion here.
			// Using state.X served the OLD value whenever config changed or removed
			// these fields, disagreeing with Terraform's own plan and producing
			// "provider produced inconsistent result after apply".
			UseCNAsFriendlyName: plan.UseCNAsFriendlyName,
			FriendlyName:        plan.FriendlyName,
			CollectionId:        plan.CollectionId,
			ExpiryWarningDays:   plan.ExpiryWarningDays,
			IsExpired: types.Bool{
				Value: expired,
			},
			IsRevoked: types.Bool{
				Value: revoked,
			},
			IsPendingRevocation: types.Bool{
				Value: certGetResp != nil && strings.Contains(strings.ToLower(certGetResp.CertStateString), "pending"),
			},
			RenewalConfig: renewalConfig,

			CertificateFormat: plan.CertificateFormat,
			EnrollmentPattern: plan.EnrollmentPattern,
			OwnerRoleName:     ownerRoleNameFromPlanOrState(plan.OwnerRoleName, state.OwnerRoleName),
			PFX:               state.PFX,
			JKS:               state.JKS,
			Zip:               state.Zip,
			NotBefore:         state.NotBefore,
			NotAfter:          state.NotAfter,
			RevocationEffDate: state.RevocationEffDate,
			RevokeOnDestroy:   plan.RevokeOnDestroy,
			KeyType:           state.KeyType,
			KeySize:           state.KeySize,
			Curve:             state.Curve,
		}

		if (certGetResp != nil) && (certGetResp.RevocationEffDate != "") {
			result.RevocationEffDate = types.String{
				Value: certGetResp.RevocationEffDate,
				Null:  isNullString(certGetResp.RevocationEffDate),
			}
		}

		if !state.CSR.IsNull() {
			result.CommonName = state.CommonName
			result.Locality = state.Locality
			result.State = state.State
			result.Country = state.Country
			result.Organization = state.Organization
			result.OrganizationalUnit = state.OrganizationalUnit

		}

		// Set state
		tflog.Debug(ctx, "Setting state")
		result.syncTfId()
		diags = response.State.Set(ctx, &result)
		response.Diagnostics.Append(diags...)
		if response.Diagnostics.HasError() {
			return
		}
	} else {
		//check if metadata is updated
		var planMetadata map[string]string
		var stateMetadata map[string]string
		tflog.Debug(ctx, "Reading metadata from state and plan")
		response.Diagnostics.Append(plan.Metadata.ElementsAs(ctx, &planMetadata, false)...)
		tflog.Debug(ctx, "Reading metadata from state and plan")
		response.Diagnostics.Append(state.Metadata.ElementsAs(ctx, &stateMetadata, false)...)
		if response.Diagnostics.HasError() {
			return
		}

		if !plan.Metadata.Equal(state.Metadata) {
			tflog.Debug(ctx, "Metadata is updated. Attempting to update metadata on Keyfactor.")

			// Convert map[string]string to map[string]interface{}
			planMetadataInterface := make(map[string]interface{})
			for k, v := range planMetadata {
				tflog.Trace(ctx, fmt.Sprintf("Setting metadata key %s to value %s", k, v))
				planMetadataInterface[k] = v
			}
			tflog.Info(
				ctx,
				fmt.Sprintf("Updating metadata for certificate '%s' on Keyfactor Command.", state.ID.Value),
			)
			err := r.p.client.UpdateMetadata(
				&api.UpdateMetadataArgs{
					CertID:   int(state.CertificateId.Value),
					Metadata: planMetadataInterface,
				},
			)
			if err != nil {
				response.Diagnostics.AddError(
					"Certificate metadata update error.",
					fmt.Sprintf("Could not update cert '%s''s metadata on Keyfactor: ", state.ID.Value)+err.Error(),
				)
				return
			}
		}

		// Set state
		tflog.Debug(ctx, "Updating CommandCertificate state object")
		var result = CommandCertificate{
			ID:                   state.ID,
			CSR:                  state.CSR,
			CommonName:           state.CommonName,
			Locality:             state.Locality,
			State:                state.State,
			Country:              state.Country,
			Organization:         state.Organization,
			OrganizationalUnit:   state.OrganizationalUnit,
			DNSSANs:              state.DNSSANs,
			IPSANs:               state.IPSANs,
			URISANs:              state.URISANs,
			SerialNumber:         state.SerialNumber,
			IssuerDN:             state.IssuerDN,
			Thumbprint:           state.Thumbprint,
			PEM:                  state.PEM,
			PEMCACert:            state.PEMCACert,
			PEMChain:             state.PEMChain,
			PrivateKey:           state.PrivateKey,
			KeyPassword:          plan.KeyPassword,
			EnrollmentPassword:   state.EnrollmentPassword,
			CertificateId:        state.CertificateId,
			RequestId:            requestIDFromPlanOrRecord(plan.RequestId, certGetResp, state.RequestId),
			CertificateAuthority: state.CertificateAuthority,
			CertificateTemplate:  plan.CertificateTemplate,
			Metadata:             knownMetadataFromPlan(plan.Metadata),
			// friendly_name/use_cn_as_friendly_name are plain Optional (not Computed)
			// attributes: Terraform's plan has already resolved their final value from
			// config before Update ever runs, so the provider has no discretion here.
			// Using state.X served the OLD value whenever config changed or removed
			// these fields, disagreeing with Terraform's own plan and producing
			// "provider produced inconsistent result after apply".
			UseCNAsFriendlyName: plan.UseCNAsFriendlyName,
			FriendlyName:        plan.FriendlyName,
			CollectionId:        plan.CollectionId,
			ExpiryWarningDays:   plan.ExpiryWarningDays,
			IsExpired: types.Bool{
				Value: expired,
			},
			IsRevoked: types.Bool{
				Value: revoked,
			},
			IsPendingRevocation: types.Bool{
				Value: certGetResp != nil && strings.Contains(strings.ToLower(certGetResp.CertStateString), "pending"),
			},
			RenewalConfig: renewalConfig,

			CertificateFormat: plan.CertificateFormat,
			EnrollmentPattern: plan.EnrollmentPattern,
			OwnerRoleName:     ownerRoleNameFromPlanOrState(plan.OwnerRoleName, state.OwnerRoleName),
			PFX:               state.PFX,
			JKS:               state.JKS,
			Zip:               state.Zip,
			NotBefore:         state.NotBefore,
			NotAfter:          state.NotAfter,
			RevocationEffDate: state.RevocationEffDate,
			RevokeOnDestroy:   plan.RevokeOnDestroy,
			KeyType:           state.KeyType,
			KeySize:           state.KeySize,
			Curve:             state.Curve,
		}

		if (certGetResp != nil) && (certGetResp.RevocationEffDate != "") {
			result.RevocationEffDate = types.String{
				Value: certGetResp.RevocationEffDate,
				Null:  isNullString(certGetResp.RevocationEffDate),
			}
		}

		// If the effective certificate_format changed, re-download in the new
		// format so that format-specific state fields (PEM, PFX, JKS, Zip) are
		// refreshed without forcing resource recreation.
		//
		// Normalize: "" and "STORE" both produce PEM output in Read, so they
		// are effectively equivalent and don't require a re-download.
		effectivePlanFmt := effectiveCertificateFormat(plan.CertificateFormat.Value)
		effectiveStateFmt := effectiveCertificateFormat(state.CertificateFormat.Value)
		formatChanged := effectivePlanFmt != effectiveStateFmt

		// The password that protects the keystore this Update stores: key_password if it is set, else the
		// enrollment_password already in state. A keystore the format change stores with neither gets a new
		// generated password. Whichever it is, it is reported as enrollment_password below, so the stored
		// pfx, jks or zip always opens with it. (The plan modifiers leave enrollment_password and the keystore
		// unknown in exactly the cases keystoreWillBeReprotected reports.)
		keystorePassword := keystoreRecoveryPassword(plan.KeyPassword, state.EnrollmentPassword)
		if keystorePassword == "" && formatChanged && isKeystoreFormat(effectivePlanFmt) {
			generated, pwErr := generatePassword(PFXPasswordLength, PFXPasswordSpecialChars, PFXPasswordDigits, PFXPasswordUpperCases)
			if pwErr != nil {
				response.Diagnostics.AddError(
					ERR_SUMMARY_CERTIFICATE_RESOURCE_UPDATE,
					fmt.Sprintf("Unable to generate a private key recovery password: %s", pwErr),
				)
				return
			}
			keystorePassword = generated
		}

		if !formatChanged && keystoreWillBeReprotected(effectivePlanFmt, effectiveStateFmt, plan.KeyPassword, state.KeyPassword, state.EnrollmentPassword) {
			// key_password changed in place. The stored keystore is still protected by the previous password,
			// and the next refresh would recover it with key_password, leaving the reported enrollment_password
			// unable to open it. Recover it now, so the stored keystore and enrollment_password change together.
			tflog.Info(ctx, "key_password no longer matches the keystore password, recovering the keystore with it.")
			_, _, _, ksRawData, ksDiags := recoverOrDownloadCertificate(
				ctx,
				int(state.CertificateId.Value),
				int(plan.CollectionId.Value),
				keystorePassword,
				r.p.client,
				effectivePlanFmt,
			)
			if !ksDiags.HasError() && result.setKeystore(effectivePlanFmt, ksRawData) {
				result.EnrollmentPassword = types.String{Value: keystorePassword}
			} else {
				// Command did not return a keystore (for example the private key is not retained). The stored
				// keystore and enrollment_password are still the pair they were: keep both. The new key_password
				// is stored, so the next plan does not try again (see keystoreWillBeReprotected); a later refresh
				// that recovers the keystore with it reports it as enrollment_password.
				tflog.Warn(ctx, "The keystore could not be recovered with the new key_password; keeping the stored keystore and enrollment_password.")
				response.Diagnostics.AddWarning(
					"Certificate keystore not refreshed",
					fmt.Sprintf(
						"Could not recover the %s keystore of certificate '%s' with the new key_password, so the stored keystore "+
							"and enrollment_password are unchanged.", effectivePlanFmt, state.ID.Value,
					),
				)
			}
		}

		if formatChanged {
			tflog.Info(
				ctx, fmt.Sprintf(
					"certificate_format changed from %q to %q (effective: %q → %q), re-downloading certificate.",
					state.CertificateFormat.Value, plan.CertificateFormat.Value,
					effectiveStateFmt, effectivePlanFmt,
				),
			)
			dlLeafPEM, dlChainPEM, dlPKeyPEM, dlRawData, dlDiags := recoverOrDownloadCertificate(
				ctx,
				int(state.CertificateId.Value),
				int(plan.CollectionId.Value),
				keystorePassword,
				r.p.client,
				effectivePlanFmt,
			)
			if dlDiags.HasError() {
				response.Diagnostics.Append(dlDiags...)
			} else {
				// Clear all format-specific fields
				result.PEM = types.String{Null: true}
				result.PEMCACert = types.String{Null: true}
				result.PEMChain = types.String{Null: true}
				result.PrivateKey = types.String{Null: true}
				result.PFX = types.String{Null: true}
				result.JKS = types.String{Null: true}
				result.Zip = types.String{Null: true}

				switch effectivePlanFmt {
				case "PEM":
					dlFullChain := dlChainPEM
					if !strings.Contains(dlFullChain, dlLeafPEM) {
						dlFullChain = dlLeafPEM + dlChainPEM
					}
					result.PEM = types.String{Value: dlLeafPEM, Null: isNullString(dlLeafPEM)}
					result.PEMCACert = types.String{Value: dlChainPEM, Null: isNullString(dlChainPEM)}
					result.PEMChain = types.String{Value: dlFullChain, Null: isNullString(dlFullChain)}
					result.PrivateKey = types.String{Value: dlPKeyPEM, Null: isNullString(dlPKeyPEM)}
				case "JKS", "PFX", "ZIP":
					// The new keystore is protected by keystorePassword, so that is what enrollment_password
					// has to report (it is not necessarily the one it held).
					if result.setKeystore(effectivePlanFmt, dlRawData) {
						result.EnrollmentPassword = types.String{Value: keystorePassword}
					}
				}
			}
		}

		// Post-import private key recovery.
		//
		// privateKeyPlanModifier leaves plan.PrivateKey as Unknown when
		// state.PrivateKey is null and key_password is in the config.  That
		// signals here to attempt key recovery so that the private key is
		// populated on the first reconcile apply after import.
		//
		// If recovery fails (e.g. key is not archived in Command) we simply
		// store null : the plan was Unknown so either outcome is valid and no
		// "inconsistent result" error is raised.
		// Only attempt key recovery when the effective format is PEM : for PFX/JKS/ZIP
		// the private key is embedded in the binary blob; private_key must stay null.
		if plan.PrivateKey.Unknown && certGetResp != nil && certGetResp.HasPrivateKey &&
			effectivePlanFmt == "PEM" {
			recoverPassword := plan.KeyPassword.Value
			if recoverPassword == "" {
				recoverPassword = state.EnrollmentPassword.Value
			}
			if recoverPassword != "" {
				tflog.Debug(ctx, fmt.Sprintf(
					"Attempting post-import private key recovery for certificate %v",
					state.CertificateId.Value,
				))
				pKeyPEM, _, _, _, rDiags := recoverPrivateKeyFromKeyfactorCommand(
					ctx,
					int(state.CertificateId.Value),
					int(plan.CollectionId.Value),
					recoverPassword,
					r.p.client,
					"PFX",
				)
				if !rDiags.HasError() && pKeyPEM != "" {
					tflog.Debug(ctx, "Post-import private key recovery succeeded.")
					result.PrivateKey = types.String{Value: pKeyPEM}
				} else {
					tflog.Debug(ctx, "Post-import private key recovery failed; private_key remains null.")
					result.PrivateKey = types.String{Null: true}
				}
			} else {
				result.PrivateKey = types.String{Null: true}
			}
		}

		result.syncTfId()
		diags = response.State.Set(ctx, result)
		response.Diagnostics.Append(diags...)
		if response.Diagnostics.HasError() {
			tflog.Error(ctx, "Error setting state")
			return
		}
	}
}

func (r resourceCommandCertificate) Delete(
	ctx context.Context,
	request tfsdk.DeleteResourceRequest,
	response *tfsdk.DeleteResourceResponse,
) {
	tflog.Info(ctx, "Delete called on certificate resource")
	var state CommandCertificate
	tflog.Debug(ctx, "Reading state file")
	diags := request.State.Get(ctx, &state)
	kfClient := r.p.client

	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		tflog.Error(ctx, "Error reading state file")
		return
	}

	// Get order ID from state
	certificateId := state.ID.Value
	ctx = tflog.SetField(ctx, "certificate_id", certificateId)

	if certificateId == "" {
		tflog.Warn(ctx, "Certificate ID is empty, removing empty certificate from state.")
		response.Diagnostics.AddWarning(
			"Certificate ID is empty.",
			"Delete called on empty ID. Removing empty certificate from state.",
		)
		response.State.RemoveResource(ctx)
		return
	}

	tflog.Debug(ctx, "Parsing certificate ID")
	certificateIdInt, cIdErr := strconv.Atoi(state.ID.Value)
	tflog.Debug(ctx, "Parsing certificate CN")
	certificateCN := state.CommonName.Value
	tflog.Debug(ctx, "Parsing certificate thumbprint")
	certificateThumbprint := state.Thumbprint.Value
	if cIdErr != nil {
		if certificateThumbprint == "" && certificateCN == "" {
			tflog.Error(ctx, "Invalid Certificate ID")
			response.Diagnostics.AddError(
				"Invalid Certificate ID",
				"Certificate ID is not an integer, unable to call revoke API.",
			)
		}
		return
	}

	collectionID := state.CollectionId.Value
	collectionIdInt := int(collectionID)

	ctx = tflog.SetField(ctx, "collection_id", collectionID)
	ctx = tflog.SetField(ctx, "certificate_id", certificateIdInt)
	ctx = tflog.SetField(ctx, "certificate_cn", certificateCN)
	ctx = tflog.SetField(ctx, "certificate_thumbprint", certificateThumbprint)

	if state.RenewalConfig != nil && !state.RenewalConfig.RevokeOnRenew.Null && !state.RenewalConfig.RevokeOnRenew.Value {
		// Remove resource from state without revocation
		tflog.Debug(ctx, "RevokeOnRenew is false, skipping revocation for certificate.")
		response.State.RemoveResource(ctx)
		tflog.Info(ctx, fmt.Sprintf("Certificate '%s' removed from state.", certificateId))
		return
	}

	if !state.RevokeOnDestroy.Null && !state.RevokeOnDestroy.Value {
		tflog.Debug(ctx, "RevokeOnDestroy is false, skipping revocation for certificate.")
		response.State.RemoveResource(ctx)
		tflog.Info(ctx, fmt.Sprintf("Certificate '%s' removed from state.", certificateId))
		return
	}

	tflog.Info(ctx, fmt.Sprintf("Revoking certificate %v on Keyfactor Command", certificateId))

	tflog.Debug(ctx, "Creating RevokeCertArgs")
	revokeArgs := &api.RevokeCertArgs{
		CertificateIds: []int{certificateIdInt}, // Certificate ID expects array of integers
		Reason:         5,                       // reason = 5 means Cessation of Operation
		Comment:        "Terraform destroy called on provider with associated cert ID",
	}

	if collectionIdInt > 0 {
		tflog.Debug(ctx, "Setting collection ID on API request")
		revokeArgs.CollectionId = collectionIdInt
	}

	tflog.Debug(ctx, "Calling RevokeCert")
	err := kfClient.RevokeCert(revokeArgs)
	if err != nil {

		if strings.Contains(err.Error(), "has previously been revoked") { // EJBCA specific?
			response.Diagnostics.AddWarning(
				"Certificate previously revoked",
				fmt.Sprintf("%s", err.Error()),
			)
		} else {
			tflog.Error(ctx, fmt.Sprintf("Error revoking certificate '%d' on Keyfactor Command", certificateIdInt))
			response.Diagnostics.AddError(
				"Certificate revocation error.",
				fmt.Sprintf("Keyfactor Command could not revoke cert '%s' : ", state.ID.Value)+err.Error(),
			)
			return
		}
	}

	// Remove resource from state
	tflog.Debug(ctx, "Removing certificate from state")
	response.State.RemoveResource(ctx)
	tflog.Info(ctx, fmt.Sprintf("Certificate '%s' removed from state.", certificateId))
}

func (r resourceCommandCertificate) ImportState(
	ctx context.Context,
	request tfsdk.ImportResourceStateRequest,
	response *tfsdk.ImportResourceStateResponse,
) {
	tflog.Info(ctx, "ImportState called on certificate resource")
	var state CommandCertificate
	if response.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Read called on certificate resource")
	certificateId := request.ID
	ctx = tflog.SetField(ctx, "certificate_id", certificateId)

	certificateIdInt, _ := strconv.Atoi(certificateId)

	// Prepare args for API call
	// Use of collection_id to import is not currently supported
	apiArgs := prepareCertificateContextArgs(certificateIdInt, 0, request.ID, request.ID)

	// Fetch certificate context
	certGetResp, apiErr := r.p.client.GetCertificateContext(apiArgs)
	// (state is a fresh, empty model here, so the id to report is the one being imported.)
	if certificateRecordUnavailable(ctx, certGetResp, apiErr, certificateId, &response.Diagnostics) {
		// The error is recorded. Stop here: nothing was read, so there is nothing to recover or download, and
		// carrying on added errors that hid the real one and could dereference the missing record below.
		tflog.Warn(ctx, fmt.Sprintf("Failed to retrieve certificate from GET /Certificates/%s", certificateId))
		return
	}

	tflog.Info(ctx, fmt.Sprintf("Attempting to retrieve certificate '%s' from Keyfactor Command.", certificateId))

	var (
		leafPEM          string
		chainPEM         string
		pKeyPEM          string
		rawData          *string
		importRecoverPwd string
	)

	// CSR-enrolled certificates have no server-side private key.  Attempting
	// PFX recovery for those certs always fails, so use the PEM download path
	// directly.  For PFX-enrolled certs (HasPrivateKey==true) we still attempt
	// recovery so that the private_key attribute is populated in state.
	if certGetResp != nil && !certGetResp.HasPrivateKey {
		tflog.Debug(ctx, "Certificate has no server-side private key (CSR enrollment); using PEM download path")
		leafPEM, chainPEM, _, _ = downloadCertificateFromKeyfactorCommand(ctx, certificateIdInt, 0, r.p.client)
	} else {
		tflog.Debug(ctx, "Calling recoverOrDownloadCertificate")
		var rDiags diag.Diagnostics
		// Generate a one-time password for import recovery. RecoverCertificate
		// uses this to encrypt the PFX response (it is NOT the original enrollment
		// password). Any non-empty password works. We store it as EnrollmentPassword
		// so that subsequent Read calls can re-recover the key without a reconcile apply.
		var pwErr error
		importRecoverPwd, pwErr = generatePassword(PFXPasswordLength, PFXPasswordSpecialChars, PFXPasswordDigits, PFXPasswordUpperCases)
		if pwErr != nil {
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
				fmt.Sprintf("Unable to generate a private key recovery password for import: %s", pwErr),
			)
			return
		}
		leafPEM, chainPEM, pKeyPEM, rawData, rDiags = recoverOrDownloadCertificate(
			ctx,
			certificateIdInt,
			int(state.CollectionId.Value),
			importRecoverPwd,
			r.p.client,
			"PFX",
		)

		if rDiags.HasError() {
			tflog.Error(ctx, fmt.Sprintf("Error retrieving certificate '%s' from Keyfactor Command.", certificateId))
			response.Diagnostics.Append(rDiags...)
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
				fmt.Sprintf("Could not retrieve certificate '%s' from Keyfactor Command", certificateId),
			)
			return
		}

		// PFX download without the user-supplied key_password returns the encrypted
		// blob but cannot extract the chain cert.  Fetch it separately so that
		// ca_certificate is populated in the imported state and does not show as
		// "(known after apply)" on every subsequent plan.
		if chainPEM == "" {
			_, chainPEM, _, _ = downloadCertificateFromKeyfactorCommand(ctx, certificateIdInt, 0, r.p.client)
		}
	}
	_ = rawData

	var (
		ownerRoleName string
		requestId     int
	)

	// The owner and the request ID are part of the certificate record, whichever way the PEM was obtained: they
	// used to be read only when the PEM had to be encoded from the record below, so an import that recovered or
	// downloaded the certificate (the usual case) imported neither, and only the refresh that follows an import
	// filled the owner in. (Read does not refresh command_request_id, so it stayed empty until the next apply.)
	if certGetResp != nil {
		ownerRoleName = certGetResp.OwnerRoleName
		requestId = certGetResp.CertRequestId
	}

	// Handle leaf PEM encoding for certificates without private keys
	if certGetResp != nil && leafPEM == "" {
		leafPEM, _ = encodeCertificate(ctx, certGetResp.ContentBytes, certGetResp.Id)
	} else if rawData != nil && leafPEM == "" {
		leafPEM, _ = encodeCertificate(ctx, rawData, certGetResp.Id)
	}

	if leafPEM == "" {
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
			fmt.Sprintf(
				"Failed to retrieve certificate '%s' from Keyfactor Command. "+
					"Please check the certificate ID and try again.", state.ID.Value,
			),
		)
		return
	}

	// Guard against upstream paths returning a CA/root as the leaf (see Read).
	leafPEM, chainPEM = reselectLeafFromChain(ctx, leafPEM, chainPEM)

	leaf, lDiags := parseLeafCert(ctx, leafPEM)
	response.Diagnostics.Append(lDiags...)
	if response.Diagnostics.HasError() || leaf == nil {
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
			fmt.Sprintf(
				"Failed to parse certificate '%s' during import. "+
					"Please check the certificate ID and try again.", state.ID.Value,
			),
		)
		return
	}
	sn := normalizeSerialNumber(leaf.SerialNumber.String())
	issuerDN := leaf.Issuer.String()
	tp, _ := api.GetCertificateThumbprint(leaf)
	tp = normalizeThumbprint(tp)
	fullChain := chainPEM
	if !strings.Contains(fullChain, leafPEM) {
		fullChain = leafPEM + chainPEM
	}

	caName := state.CertificateAuthority.Value
	templateName := state.CertificateTemplate.Value
	metadata := state.Metadata
	if certGetResp != nil {
		// Info that can only be retrieved with `Read Certificates` permissions
		remoteCaName := certGetResp.CertificateAuthorityName
		if remoteCaName != "" {
			if caName == "" {
				// caName is empty (import path or enrollment-pattern create with
				// no user-supplied certificate_authority): extract the logical
				// name from the server-returned CA path.  Handles Windows
				// "HOST\\LogicalName" and EJBCA URL format
				// "http://ejbca.../ejbca\\LogicalName" so that state stores the
				// short logical name and matches the typical user-supplied
				// certificate_authority value without causing drift.
				if idx := strings.LastIndex(remoteCaName, "\\"); idx >= 0 {
					caName = remoteCaName[idx+1:]
				} else {
					caName = remoteCaName
				}
			} else if remoteCaName != caName {
				if !strings.HasSuffix(remoteCaName, "\\"+caName) && !strings.HasSuffix(remoteCaName, "\\\\"+caName) {
					caName = remoteCaName
				} else {
					tflog.Debug(
						ctx,
						fmt.Sprintf(
							"Preserving user-supplied certificate_authority %q (remote returned %q)",
							caName,
							remoteCaName,
						),
					)
				}
			}
		}
		certificateIdInt = certGetResp.Id
		// Do not update templateName from server during import: certificate_template
		// and certificate_enrollment_pattern are write-only enrollment parameters
		// that cannot be recovered from the certificate record.  Leaving templateName
		// as "" stores null in state; users should add lifecycle.ignore_changes for
		// these attributes after importing certs enrolled via enrollment patterns.
		// templateName = certGetResp.TemplateName
		metadata = flattenMetadata(certGetResp.Metadata)
		revoked := isRevoked(certGetResp)
		if revoked {
			response.Diagnostics.AddWarning(
				"Certificate revoked",
				fmt.Sprintf("Certificate '%s' is revoked", state.ID.Value),
			)
		}
	}

	cn, l, s, c, o, ou := parseSubjectToTfState(*leaf)

	tflog.Debug(ctx, "Creating CommandCertificate object")
	var result = CommandCertificate{
		ID:                 types.String{Value: certificateId},
		CSR:                types.String{Null: true}, // write-only; not recoverable from server
		CommonName:         cn,
		Locality:           l,
		State:              s,
		Country:            c,
		Organization:       o,
		OrganizationalUnit: ou,
		DNSSANs:            DNSSANStoTerraform(leaf.DNSNames, false),
		IPSANs:             IPSANStoTerraform(leaf.IPAddresses, false),
		URISANs:            URISANStoTerraform(leaf.URIs, false),
		SerialNumber:       types.String{Value: sn, Null: isNullString(sn)},
		IssuerDN:           types.String{Value: issuerDN, Null: isNullString(issuerDN)},
		Thumbprint:         types.String{Value: tp, Null: isNullString(tp)},
		PEM:                types.String{Value: leafPEM, Null: isNullString(leafPEM)},
		PEMCACert:          types.String{Value: chainPEM, Null: isNullString(chainPEM)},
		PEMChain:           types.String{Value: fullChain, Null: isNullString(fullChain)},
		PrivateKey:         types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)},
		KeyPassword:        types.String{Null: true}, // write-only; not recoverable from server
		// Store the recovery password only when key recovery succeeded, enabling
		// subsequent Read calls to re-recover the private key without a reconcile apply.
		EnrollmentPassword: types.String{Value: importRecoverPwd, Null: isNullString(pKeyPEM)},
		CertificateAuthority: types.String{
			Value: caName,
			Null:  isNullString(caName),
		},
		CertificateTemplate: types.String{Value: templateName, Null: isNullString(templateName)},
		Metadata:            metadata,
		CertificateId:       types.Int64{Value: int64(certificateIdInt), Null: isNullId(certificateIdInt)},
		// collection_id, friendly_name, and use_cn_as_friendly_name have no
		// server-side recoverable value during import (state is always a fresh
		// zero-valued struct here, not a prior import). Setting them from state.X
		// would produce a KNOWN zero value (0/""/false) rather than an explicit
		// null, which disagrees with the null Update() writes for these attributes
		// once config doesn't set them -- causing "provider produced inconsistent
		// result after apply" on the very first reconcile apply after import.
		CollectionId:        types.Int64{Null: true},
		FriendlyName:        types.String{Null: true},
		UseCNAsFriendlyName: types.Bool{Null: true},
		RequestId:           types.Int64{Value: int64(requestId), Null: isNullId(requestId)},
		ExpiryWarningDays:   types.Int64{Null: true},  // write-only; isNullId(0)==true means not set
		IsExpired:           types.Bool{Value: false}, // Set to false as we just enrolled the certificate
		IsRevoked:           types.Bool{Value: false}, // Set to false as we just enrolled the certificate
		IsPendingRevocation: types.Bool{Null: true},   // Set to false as we just enrolled the certificate
		RenewalConfig:       state.RenewalConfig,
		CertificateFormat:   types.String{Null: true}, // write-only; isNullString("")==true means not set
		OwnerRoleName:       types.String{Value: ownerRoleName, Null: isNullString(ownerRoleName)},
		EnrollmentPattern:   types.String{Null: true}, // write-only; not recoverable after import (like CertificateTemplate)
		NotBefore:           state.NotBefore,
		NotAfter:            state.NotAfter,
		RevocationEffDate:   state.RevocationEffDate,
		RevokeOnDestroy:     types.Bool{Null: true}, // write-only; false means not set
		KeyType:             state.KeyType,
		KeySize:             state.KeySize,
		Curve:               state.Curve,
	}

	// For CSR-enrolled certificates, subject fields (CN, SANs, locality, etc.)
	// are embedded in the CSR and are not set in the Terraform config.
	// Null them out so post-import plans show only in-place changes for
	// write-only enrollment params rather than triggering replacement.
	if certGetResp != nil && !certGetResp.HasPrivateKey {
		result.CommonName = types.String{Null: true}
		result.Locality = types.String{Null: true}
		result.State = types.String{Null: true}
		result.Country = types.String{Null: true}
		result.Organization = types.String{Null: true}
		result.OrganizationalUnit = types.String{Null: true}
		result.DNSSANs = DNSSANStoTerraform(nil, false)
		result.IPSANs = IPSANStoTerraform(nil, false)
		result.URISANs = URISANStoTerraform(nil, false)
	}

	if certGetResp != nil {
		if certGetResp.RevocationEffDate != "" {
			result.RevocationEffDate = types.String{
				Value: certGetResp.RevocationEffDate,
				Null:  isNullString(certGetResp.RevocationEffDate),
			}
		}
		if certGetResp.NotBefore != "" {
			result.NotBefore = types.String{
				Value: certGetResp.NotBefore,
				Null:  isNullString(certGetResp.NotBefore),
			}
		}
		if certGetResp.NotAfter != "" {
			result.NotAfter = types.String{
				Value: certGetResp.NotAfter,
				Null:  isNullString(certGetResp.NotAfter),
			}
		}
		if certGetResp.KeyAlgorithm != "" {
			result.KeyType = types.String{Value: normalizeKeyAlgorithm(certGetResp.KeyAlgorithm)}
		}
		if certGetResp.KeySizeInBits > 0 {
			result.KeySize = types.Int64{Value: int64(certGetResp.KeySizeInBits)}
		}
		if certGetResp.Curve != "" {
			result.Curve = types.String{Value: curveOIDToName(certGetResp.Curve)}
		}
	}

	// Set state
	tflog.Debug(ctx, "Setting state")
	result.syncTfId()
	diags := response.State.Set(ctx, &result)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		tflog.Error(ctx, "Error setting state")
		return
	}
	tflog.Info(ctx, fmt.Sprintf("Certificate '%s' imported into state.", certificateId))
}

func (r resourceCommandCertificate) CertLookupByRequestID(
	ctx context.Context,
	requestID int,
	collectionId int,
) (*api.GetCertificateResponse, error) {
	certArgs := &api.GetCertificateContextArgs{
		IncludeMetadata:      boolToPointer(true),
		IncludeLocations:     boolToPointer(true),
		IncludeHasPrivateKey: boolToPointer(true),
		CollectionId:         intToPointer(collectionId),
		Id:                   0,
		CommonName:           "",
		Thumbprint:           "",
		RequestId:            requestID,
	}
	certResp, err := r.p.client.GetCertificateContext(certArgs)
	if err != nil {
		return nil, err
	}
	return certResp, nil
}

func (r resourceCommandCertificate) WaitForPendingCert(
	ctx context.Context,
	enrollResponse *api.EnrollResponseV2,
	cn string,
	collectionId int,
) (*api.GetCertificateResponse, error) {
	tflog.Debug(ctx, "Enter WaitForPendingCert")
	sleepDuration := 1 * time.Second
	isPending := true
	ctx = tflog.SetField(ctx, "certificate_request_id", enrollResponse.CertificateInformation.KeyfactorRequestID)
	ctx = tflog.SetField(ctx, "common_name", cn)
	ctx = tflog.SetField(ctx, "sleep_duration", sleepDuration)
	ctx = tflog.SetField(ctx, "is_pending", isPending)
	tflog.Info(ctx, "Waiting for certificate request to be approved.")

	for i := 0; i < MAX_ITERATIONS; i++ {
		tflog.Info(
			ctx,
			fmt.Sprintf(
				"Certificate %d for %s is pending approvals, waiting on approval.",
				enrollResponse.CertificateInformation.KeyfactorRequestID,
				cn,
			),
		)
		tflog.Debug(ctx, "Looking for a certificate with request ID on Keyfactor Command")
		certResp, err := r.CertLookupByRequestID(
			ctx,
			enrollResponse.CertificateInformation.KeyfactorRequestID,
			collectionId,
		)
		if err != nil {
			tflog.Error(
				ctx,
				fmt.Sprintf(
					"Error looking up certificate with request ID %d on Keyfactor Command: ",
					enrollResponse.CertificateInformation.KeyfactorRequestID,
				)+err.Error(),
			)
			// increment sleep duration
			tflog.Debug(ctx, fmt.Sprintf("Sleeping for %v", sleepDuration))
			time.Sleep(sleepDuration)
			sleepDuration *= SLEEP_DURATION_MULTIPLIER
			if sleepDuration > MAX_WAIT_SECONDS*time.Second {
				sleepDuration = MAX_WAIT_SECONDS * time.Second
			}
			continue
		}
		if certResp != nil && certResp.CertRequestId == enrollResponse.CertificateInformation.KeyfactorRequestID {
			tflog.Info(
				ctx,
				fmt.Sprintf(
					"Certificate '%s' found with request ID '%d' so approval must have occurred.",
					cn,
					enrollResponse.CertificateInformation.KeyfactorRequestID,
				),
			)
			return certResp, nil
		}
		// increment sleep duration
		tflog.Debug(ctx, fmt.Sprintf("Sleeping for %v", sleepDuration))
		time.Sleep(sleepDuration)
		sleepDuration *= SLEEP_DURATION_MULTIPLIER
		if sleepDuration > MAX_WAIT_SECONDS*time.Second {
			sleepDuration = MAX_WAIT_SECONDS * time.Second
		}
	}
	tflog.Warn(
		ctx,
		fmt.Sprintf(
			"Certificate request '%d' for '%s' is still pending approvals after '%d' iterations",
			enrollResponse.CertificateInformation.KeyfactorRequestID,
			cn,
			MAX_ITERATIONS,
		),
	)
	return nil, fmt.Errorf(
		"certificate request '%d' for '%s' is still pending approvals, waiting on approval",
		enrollResponse.CertificateInformation.KeyfactorRequestID,
		cn,
	)
}

// enrollmentWithoutCertificateIDDetail is the Create error for an enrollment response that carries no certificate
// ID (KeyfactorID 0). Command answers that way for a request that did not produce a certificate it keeps: one that
// is still pending, was denied or failed, or was issued by a template or CA configured not to store certificates in
// Command. Only the subject CN and the response's disposition fields are reported, never key material.
func enrollmentWithoutCertificateIDDetail(method, commonName string, info api.CertificateInformation) string {
	if commonName == "" {
		commonName = "(none)"
	}
	disposition := info.RequestDisposition
	if disposition == "" {
		disposition = "(none)"
	}
	message := info.DispositionMessage
	if message == "" {
		message = "(none)"
	}
	requestID := "(none)"
	if info.KeyfactorRequestID != 0 {
		requestID = fmt.Sprint(info.KeyfactorRequestID)
	}
	return fmt.Sprintf(
		"Keyfactor Command answered the %s enrollment for CN '%s' without a certificate ID (KeyfactorID 0), so "+
			"there is no certificate for Terraform to manage and nothing was saved to state. "+
			"Request disposition: %s. Disposition message: %s. Command request ID: %s. "+
			"A disposition other than ISSUED means the CA did not issue a certificate, for example because the "+
			"request was denied, failed or is waiting for approval or external validation. An ISSUED disposition "+
			"without a certificate ID can mean the certificate template or CA is set up not to store issued "+
			"certificates in Keyfactor Command; Terraform can only manage certificates that Command keeps. "+
			"Check the request in Keyfactor Command before applying again.",
		method, commonName, disposition, message, requestID,
	)
}

func (r resourceCommandCertificate) HandlePendingCert(
	ctx context.Context,
	enrollResponse *api.EnrollResponseV2,
	cn string,
	collectionId int,
) (*api.GetCertificateResponse, error) {
	tflog.Info(ctx, "Certificate is pending approval, waiting on approval.")
	tflog.Debug(ctx, "Enter HandlePendingCert")
	sleepDuration := 1 * time.Second
	isPending := true
	ctx = tflog.SetField(ctx, "certificate_id", enrollResponse.CertificateInformation.KeyfactorRequestID)
	ctx = tflog.SetField(ctx, "common_name", cn)
	ctx = tflog.SetField(ctx, "sleep_duration", sleepDuration)
	ctx = tflog.SetField(ctx, "is_pending", isPending)
	for i := 0; i < MAX_ITERATIONS; i++ {
		tflog.Info(
			ctx,
			fmt.Sprintf(
				"Certificate %d for %s is pending approvals, waiting on approval.",
				enrollResponse.CertificateInformation.KeyfactorRequestID,
				cn,
			),
		)

		tflog.Debug(ctx, "Fetching pending certificates from Keyfactor Command")
		pendingCertsResponse, lpErr := r.p.client.ListPendingCertificates(nil) //todo: can I pass collection ID?

		tflog.Debug(ctx, "Fetching certificates pending external validation from Keyfactor Command")
		pendingExternalResponse, lpeErr := r.p.client.ListExternalValidationPendingCertificates(nil) //todo: can I pass collection ID?

		if lpErr != nil || lpeErr != nil {
			if lpErr != nil {
				return nil, fmt.Errorf(
					"Could not retrieve pending certificates from Keyfactor Command: %s",
					lpErr.Error(),
				)
			}
			return nil, fmt.Errorf("Could not retrieve pending certificates from Keyfactor Command: %s", lpeErr.Error())
		}

		if isPending {
			tflog.Debug(
				ctx,
				"Iterating through pending certificates from Keyfactor Command to check if certificate is still pending",
			)
			if len(pendingCertsResponse) > 0 || len(pendingExternalResponse) > 0 {
				tflog.Debug(
					ctx,
					"Iterating through certificates pending internal validation from Keyfactor Command",
				)
				for _, cert := range pendingCertsResponse {
					if cert.Id == enrollResponse.CertificateInformation.KeyfactorRequestID {
						tflog.Info(
							ctx,
							fmt.Sprintf(
								"Certificate %d for %s is pending approvals, waiting on approval for %ss.",
								enrollResponse.CertificateInformation.KeyfactorRequestID,
								cn,
								sleepDuration,
							),
						)
						tflog.Debug(ctx, fmt.Sprintf("Sleeping for %v", sleepDuration))
						time.Sleep(sleepDuration)
						sleepDuration *= SLEEP_DURATION_MULTIPLIER
						tflog.Debug(ctx, "Incrementing sleep duration for next loop")
						if sleepDuration > MAX_WAIT_SECONDS*time.Second {
							sleepDuration = MAX_WAIT_SECONDS * time.Second
						}
						isPending = true
						tflog.Debug(
							ctx,
							fmt.Sprintf(
								"Certificate %d is still pending approvals, sleeping for %v",
								enrollResponse.CertificateInformation.KeyfactorRequestID,
								sleepDuration,
							),
						)
						break
					}
					tflog.Debug(
						ctx,
						fmt.Sprintf(
							"Certificate %d is not pending internal approvals",
							enrollResponse.CertificateInformation.KeyfactorRequestID,
						),
					)
					isPending = false
				}
			} else {
				if i < MAX_APPROVAL_WAIT_LOOPS {
					tflog.Debug(
						ctx,
						"No pending certificates from Keyfactor Command checking if approval has occurred.",
					)
					approveResp, _ := r.CertLookupByRequestID(
						ctx,
						enrollResponse.CertificateInformation.KeyfactorRequestID,
						collectionId,
					) //todo: pass collection ID
					if approveResp != nil && approveResp.CertRequestId == enrollResponse.CertificateInformation.KeyfactorRequestID {
						tflog.Debug(ctx, "Certificate found so approval must have occurred.")
						return approveResp, nil
					}

					tflog.Debug(ctx, "Allowing time for Keyfactor Command to generate certificate approval.")
					tflog.Info(
						ctx,
						fmt.Sprintf(
							"No pending certificates from Keyfactor Command, will check again in %d seconds.",
							sleepDuration,
						),
					)
					time.Sleep(sleepDuration)
					sleepDuration *= SLEEP_DURATION_MULTIPLIER
					continue
				}
				tflog.Debug(
					ctx,
					"No pending certificates from Keyfactor Command so this approval or denial must have occurred.",
				)
				isPending = false
			}
			if !isPending {
				tflog.Debug(
					ctx,
					"Iterating through certificates pending external validation from Keyfactor Command",
				)
				for _, cert := range pendingExternalResponse {
					if cert.Id == enrollResponse.CertificateInformation.KeyfactorRequestID {
						tflog.Info(
							ctx,
							fmt.Sprintf(
								"Certificate %d for %s is pending approvals, waiting on approval for %ss.",
								enrollResponse.CertificateInformation.KeyfactorRequestID,
								cn,
								sleepDuration,
							),
						)
						time.Sleep(sleepDuration)
						sleepDuration *= SLEEP_DURATION_MULTIPLIER
						if sleepDuration > MAX_WAIT_SECONDS*time.Second {
							sleepDuration = MAX_WAIT_SECONDS * time.Second
						}
						isPending = true
						tflog.Debug(
							ctx,
							fmt.Sprintf(
								"Certificate %d is still pending approvals, sleeping for %v",
								enrollResponse.CertificateInformation.KeyfactorRequestID,
								sleepDuration,
							),
						)
						break
					}
					tflog.Debug(
						ctx,
						fmt.Sprintf(
							"Certificate %d is not pending external approvals",
							enrollResponse.CertificateInformation.KeyfactorRequestID,
						),
					)
					isPending = false
				}
			}
		}
		if !isPending {
			tflog.Info(
				ctx,
				fmt.Sprintf(
					"Certificate %d is not pending approvals, checking if it was denied",
					enrollResponse.CertificateInformation.KeyfactorRequestID,
				),
			)
			deniedCertsResponse, _ := r.p.client.ListDeniedCertificates(nil)
			for _, cert := range deniedCertsResponse {
				if cert.Id == enrollResponse.CertificateInformation.KeyfactorRequestID {
					errMsg := fmt.Sprintf(
						"Certificate request '%d' for %s was denied ",
						enrollResponse.CertificateInformation.KeyfactorRequestID,
						cn,
					)
					tflog.Error(ctx, errMsg)
					return nil, fmt.Errorf("%s", errMsg)
				}
			}
			tflog.Info(
				ctx,
				fmt.Sprintf(
					"Certificate %d is not pending approvals, checking if it was approved",
					enrollResponse.CertificateInformation.KeyfactorRequestID,
				),
			)
			time.Sleep(MAX_WAIT_SECONDS * time.Second) // Allow command to generate cert
			break
		}
	}
	// Look up the certificate by its certificate request ID
	certResponse, gErr := r.CertLookupByRequestID(
		ctx,
		enrollResponse.CertificateInformation.KeyfactorRequestID,
		collectionId,
	)
	if gErr != nil {
		return nil, gErr
	}
	return certResponse, nil
}

func (r resourceCommandCertificate) enrollPFXV2(ctx context.Context, plan *CommandCertificate) (
	*CommandCertificate,
	diag.Diagnostics,
) {

	var (
		autoPassword   string
		lookupPassword string
		pKeyPEM        string
		leafPEM        string
		chainPEM       string
		pChain         []string
		//rawData        *string
	)

	collectionId := plan.CollectionId.Value
	collectionIdInt := int(collectionId)

	tflog.Info(ctx, "Resource is PFX certificate enrollment.")
	diags := diag.Diagnostics{}
	if plan.KeyPassword.Value == "" {
		tflog.Debug(ctx, "No password provided, generating random enrollment password.")

		var pwErr error
		autoPassword, pwErr = generatePassword(
			PFXPasswordLength,
			PFXPasswordSpecialChars,
			PFXPasswordDigits,
			PFXPasswordUpperCases,
		)
		if pwErr != nil {
			// Do not enroll: a PFX protected by an empty or predictable password would expose the private key.
			diags.AddError(
				"Unable to generate an enrollment password",
				fmt.Sprintf("Generating a random PFX enrollment password failed, so no enrollment was submitted: %s", pwErr),
			)
			return nil, diags
		}
		lookupPassword = autoPassword
	} else {
		tflog.Debug(ctx, "Password provided, using provided password as enrollment password.")
		lookupPassword = plan.KeyPassword.Value
	}

	useCNAsFriendlyName := true // Defaults to true for backwards compatability
	if !plan.UseCNAsFriendlyName.Null {
		useCNAsFriendlyName = plan.UseCNAsFriendlyName.Value
	}

	var friendlyName = plan.FriendlyName.Value
	if friendlyName == "" && useCNAsFriendlyName {
		friendlyName = plan.CommonName.Value
	}

	dnsSANs, ipSANs, uriSANs, dnsSANsDiags := r.parseSans(ctx, plan)
	if dnsSANsDiags.HasError() {
		// Do not enroll with SANs that could not be read from the plan: that would issue a
		// certificate for the wrong identity.
		diags.Append(dnsSANsDiags...)
		return nil, diags
	}

	metadata, metadataErr := r.parseMetadata(ctx, plan)
	if metadataErr.HasError() {
		diags.Append(metadataErr...)
		return nil, diags
	}

	certificateFormat := DEFAULT_CERTIFICATE_ENROLLMENT_FORMAT
	if !plan.CertificateFormat.IsNull() {
		certificateFormat = strings.ToUpper(fmt.Sprintf("%s", plan.CertificateFormat.Value))
		//check if certificate format is valid by seeing if it's in the list of valid formats
		if !stringContains(VALID_CERTIFICATE_FORMATS, certificateFormat) {
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"Invalid certificate format '%s'. Valid formats are: %s",
					certificateFormat,
					strings.Join(VALID_CERTIFICATE_FORMATS, ", "),
				),
			)
			return nil, diags
		} else if certificateFormat == "PEM" {
			tflog.Warn(
				ctx, "PEM format selected for PFX enrollment. "+
					"But Golang can't decrypt the response so force PFX and decode later.",
			)
			certificateFormat = DEFAULT_CERTIFICATE_ENROLLMENT_FORMAT
		}
	}
	ctx = tflog.SetField(ctx, "certificate_format", certificateFormat)

	var enrollmentPatternId int
	if !plan.EnrollmentPattern.IsNull() {
		// try to convert string to int
		var erpErr error
		var convErr error

		enrollmentPatternId, convErr = strconv.Atoi(plan.EnrollmentPattern.Value)
		if convErr != nil {
			tflog.Debug(ctx, "Enrollment pattern is not an integer, looking up by name.")
			enrollmentPatternId, erpErr = r.LookupEnrollmentPatternIDByName(
				ctx,
				plan.EnrollmentPattern.Value,
			) // API PERMISSIONS: Enrollment Pattern - READ
			if erpErr != nil {
				diags.AddError(
					ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
					fmt.Sprintf(
						"Could not find enrollment pattern '%s' on Keyfactor: %s",
						plan.EnrollmentPattern.Value,
						erpErr.Error(),
					),
				)
				return nil, diags
			}
		}

	} else if !plan.CertificateTemplate.IsNull() && plan.CertificateTemplate.Value != "" {
		// No enrollment pattern specified but a template was given.  On v25+
		// Command servers require an enrollment pattern : look up the default
		// one for this template. On pre-v25 servers this returns (0, nil) and
		// enrollment proceeds with the template name alone.
		var epErr error
		enrollmentPatternId, epErr = r.LookupEnrollmentPatternIDByTemplateName(
			ctx,
			plan.CertificateTemplate.Value,
		)
		if epErr != nil {
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"Could not look up enrollment pattern for template '%s': %s",
					plan.CertificateTemplate.Value,
					epErr.Error(),
				),
			)
			return nil, diags
		}
	}

	// When an enrollment pattern is used, do not also send the Template name.
	// On v25+ EJBCA, sending both causes the API to validate that the template
	// name matches the pattern's linked template exactly (by short name), which
	// fails when the user supplied the display name.  The enrollment pattern
	// already encodes the template; omitting Template is safe per the API docs.
	enrollTemplate := plan.CertificateTemplate.Value
	if enrollmentPatternId > 0 {
		enrollTemplate = ""
	}

	tflog.Debug(ctx, "Creating API request.")
	PFXArgs := &api.EnrollPFXFctArgsV2{
		CustomFriendlyName:          friendlyName,
		Password:                    lookupPassword,
		PopulateMissingValuesFromAD: false, //TODO: Add support for this
		CertificateAuthority:        plan.CertificateAuthority.Value,
		Template:                    enrollTemplate,
		IncludeChain:                true,              //TODO: Add support for this
		CertFormat:                  certificateFormat, // Get certificate from data source
		EnrollmentPatternId:         enrollmentPatternId,
		OwnerRoleName:               plan.OwnerRoleName.Value,
		SANs: &api.SANs{
			IP4: ipSANs,
			IP6: nil, //TODO: ipv6 SANs support
			DNS: dnsSANs,
			URI: uriSANs,
		},
		Metadata: metadata,
		Subject: &api.CertificateSubject{
			SubjectCommonName:         plan.CommonName.Value,
			SubjectLocality:           plan.Locality.Value,
			SubjectOrganization:       plan.Organization.Value,
			SubjectCountry:            plan.Country.Value,
			SubjectOrganizationalUnit: plan.OrganizationalUnit.Value,
			SubjectState:              plan.State.Value,
		},
	}
	if !plan.KeyType.Null && !plan.KeyType.Unknown && plan.KeyType.Value != "" {
		// Normalize "ECDSA" → "ECC" : the Command API only accepts "ECC".
		kt := plan.KeyType.Value
		if strings.EqualFold(kt, "ECDSA") {
			kt = "ECC"
		}
		PFXArgs.KeyType = kt

		// The Command API requires KeyLength alongside KeyType for all algorithms.
		// For Ed25519/Ed448 the size is fixed; for ECC derive it from key_size or
		// curve; for RSA use key_size directly.
		switch {
		case strings.EqualFold(kt, "Ed25519"):
			PFXArgs.KeyLength = 255
		case strings.EqualFold(kt, "Ed448"):
			PFXArgs.KeyLength = 448
		case strings.EqualFold(kt, "ECC"):
			if !plan.KeySize.Null && !plan.KeySize.Unknown && plan.KeySize.Value > 0 {
				PFXArgs.KeyLength = int(plan.KeySize.Value)
			} else if !plan.Curve.Null && !plan.Curve.Unknown && plan.Curve.Value != "" {
				PFXArgs.KeyLength = curveNameToKeyLength(plan.Curve.Value)
			}
		default: // RSA and any future types
			if !plan.KeySize.Null && !plan.KeySize.Unknown && plan.KeySize.Value > 0 {
				PFXArgs.KeyLength = int(plan.KeySize.Value)
			}
		}
	}
	if !plan.Curve.Null && !plan.Curve.Unknown && plan.Curve.Value != "" {
		// Curve OID alongside KeyLength further constrains the exact curve for ECC.
		PFXArgs.Curve = curveNameToOID(plan.Curve.Value)
	}
	tflog.Debug(ctx, "API PFXArgs created.")

	//convert PFX args to JSON string for logging purposes only -- PFXArgs
	// itself (with the real password) is what actually gets sent to
	// EnrollPFXV2 below; this jsonData is never transmitted.
	//
	// Log a REDACTED COPY with the plaintext enrollment password already
	// replaced, rather than marshaling PFXArgs directly and relying on
	// tflog.MaskMessageStrings/MaskAllFieldValuesStrings to strip the raw
	// password as a literal substring out of the rendered text afterward.
	// Confirmed by direct reproduction: encoding/json escapes '"' and '\\'
	// when serializing the Password field, so a password containing either
	// character no longer appears as a contiguous substring of the raw
	// password in the JSON output, and the substring mask misses it --
	// the same JSON-escaping case as
	// redactUpdateStoreFctArgsForLogging in helpers.go. Redacting the value
	// itself before marshaling covers every escaped form.
	tflog.Debug(ctx, "Converting PFXArgs to JSON.")
	redactedPFXArgs := *PFXArgs
	redactedPFXArgs.Password = redactedSecretLogPlaceholder
	jsonData, err := json.Marshal(&redactedPFXArgs)
	if err != nil {
		tflog.Error(ctx, "Error converting PFXArgs to JSON.")
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			"Could not convert PFXArgs to JSON: "+err.Error(),
		)
		return nil, diags
	}
	ctx = tflog.SetField(ctx, "pfx_args", string(jsonData))

	tflog.Debug(ctx, fmt.Sprintf("PFXArgs: %s", string(jsonData)))
	tflog.Debug(ctx, fmt.Sprintf("Creating PFX certificate %s on Keyfactor.", PFXArgs.Subject.SubjectCommonName))
	tflog.Debug(ctx, "Calling EnrollPFXV2.")
	enrollStartTime := time.Now().UTC()
	enrollResponse, err := r.p.client.EnrollPFXV2(PFXArgs)
	if err != nil && isTimeoutShapedError(err) {
		// The request timed out (client-side, or a 502/503/504 from a proxy in
		// front of Command), but Command may have completed the
		// enrollment server-side before the response reached us. Blindly
		// returning this error would cause the next apply to enroll AGAIN,
		// piling up duplicate certificates on every retry. Attempt to recover
		// the orphaned certificate (if any) and adopt it instead.
		tflog.Warn(
			ctx, fmt.Sprintf(
				"PFX enrollment for '%s' returned a timeout-shaped error (%s); attempting to recover a "+
					"possibly-orphaned certificate from Keyfactor Command before failing.",
				PFXArgs.Subject.SubjectCommonName, err.Error(),
			),
		)
		orphanCriteria := newOrphanRecoveryCriteria(
			ctx, r.p.client, orphanRecoveryRequest{
				Subject:              PFXArgs.Subject,
				SANs:                 PFXArgs.SANs,
				Template:             PFXArgs.Template,
				CertificateAuthority: PFXArgs.CertificateAuthority,
				EnrollmentPatternId:  PFXArgs.EnrollmentPatternId,
				EnrollStartTime:      enrollStartTime,
			},
		)
		recovered, recoverDiags := recoverOrphanedPFXEnrollment(
			ctx, r.p.client, r.p.sdkClient, orphanCriteria, collectionIdInt, lookupPassword, certificateFormat,
		)
		if recovered != nil {
			// The recovery's own warnings (only warnings come with a recovered
			// certificate), such as the note that the requester name chose it
			// among several matches, precede the adoption warning, as for CSR.
			diags.Append(recoverDiags...)
			// Surfaced through diagnostics (not just tflog.Warn, which TF_LOG
			// discards by default) so a normal `terraform apply` shows the
			// operator that state was bound to a heuristically-matched
			// certificate rather than one observed being created directly.
			diags.AddWarning(
				"Adopted a possibly-orphaned certificate after an enrollment timeout",
				fmt.Sprintf(
					"PFX enrollment for CN '%s' returned a timeout or gateway error, but Keyfactor Command had "+
						"already issued certificate ID %d (subject %q) matching every available discriminator "+
						"from this request (subject, SANs, template, certificate authority, and requester "+
						"identity where verifiable). Terraform is adopting it into state instead of retrying "+
						"enrollment, which would have created a duplicate. This match is heuristic, not a "+
						"direct observation of enrollment succeeding -- if this certificate is unexpected, "+
						"verify it in Keyfactor Command.",
					PFXArgs.Subject.SubjectCommonName, recovered.CertificateInformation.KeyfactorID,
					formatCertificateSubjectDN(PFXArgs.Subject),
				),
			)
			tflog.Warn(
				ctx, fmt.Sprintf(
					"Recovered orphaned certificate %d (CN '%s') after an enrollment timeout; adopting it "+
						"instead of retrying enrollment, which would have created a duplicate.",
					recovered.CertificateInformation.KeyfactorID, PFXArgs.Subject.SubjectCommonName,
				),
			)
			enrollResponse = recovered
			err = nil
		} else {
			diags.Append(recoverDiags...)
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"Could not create certificate %s on Keyfactor: %s. This looks like a timeout (a client-side "+
						"timeout, or a 502, 503 or 504 from a proxy or gateway in front of Command); "+
						"the enrollment may have succeeded on the server despite it. Check Keyfactor Command for "+
						"a certificate matching CN '%s' issued on or after %s, and use `terraform import` to "+
						"adopt it if found, rather than re-applying (which may create a duplicate).",
					PFXArgs.Subject.SubjectCommonName, err.Error(), PFXArgs.Subject.SubjectCommonName,
					enrollStartTime.Format(time.RFC3339),
				),
			)
			return nil, diags
		}
	}
	if err != nil {
		tflog.Error(ctx, "No response from Keyfactor Command after PFX enrollment.")
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			fmt.Sprintf(
				"Could not create certificate %s on Keyfactor: ",
				PFXArgs.Subject.SubjectCommonName,
			)+err.Error(),
		)
		return nil, diags
	}
	enrolledId := enrollResponse.CertificateInformation.KeyfactorID
	ctx = tflog.SetField(ctx, "enrolled_id", enrolledId)
	enrolledThumbprint := enrollResponse.CertificateInformation.Thumbprint
	ctx = tflog.SetField(ctx, "enrolled_thumbprint", enrolledThumbprint)
	enrolledSerialNumber := enrollResponse.CertificateInformation.SerialNumber
	ctx = tflog.SetField(ctx, "enrolled_serial_number", enrolledSerialNumber)
	enrolledIssuerDN := enrollResponse.CertificateInformation.IssuerDN
	ctx = tflog.SetField(ctx, "enrolled_issuer_dn", enrolledIssuerDN)
	// check if request is pending approvals
	if enrollResponse.CertificateInformation.RequestDisposition == "PENDING" {
		// call HandlePendingCert
		tflog.Debug(ctx, fmt.Sprintf("Certificate %s is pending approval.", PFXArgs.Subject.SubjectCommonName))
		tflog.Debug(
			ctx,
			fmt.Sprintf("Calling HandlePendingCert for certificate %s.", PFXArgs.Subject.SubjectCommonName),
		)
		approvedCert, pErr := r.HandlePendingCert(
			ctx,
			enrollResponse,
			PFXArgs.Subject.SubjectCommonName,
			int(collectionId),
		)
		ERROR_PENDING_CERTS_PERMISSIONS := "does not have any of the required permissions: Alerts - Read"
		if pErr != nil {
			//check if error contains 401
			if strings.Contains(pErr.Error(), "401") || strings.Contains(
				pErr.Error(),
				ERROR_PENDING_CERTS_PERMISSIONS,
			) {
				tflog.Warn(ctx, "Unauthorized to list pending certificate requests.")
				waitResp, waitErr := r.WaitForPendingCert(
					ctx,
					enrollResponse,
					plan.CommonName.Value,
					int(collectionId),
				)
				if waitErr != nil {
					tflog.Error(
						ctx,
						fmt.Sprintf("Error handling pending certificate %s.", PFXArgs.Subject.SubjectCommonName),
					)
					diags.AddError(
						ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
						fmt.Sprintf(
							"Could not create certificate '%s' on Keyfactor Command: ",
							PFXArgs.Subject.SubjectCommonName,
						)+pErr.Error(),
					)
					return nil, diags
				}
				approvedCert = waitResp
			} else {
				tflog.Error(
					ctx,
					fmt.Sprintf("Error handling pending certificate %s.", PFXArgs.Subject.SubjectCommonName),
				)
				diags.AddError(
					ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
					fmt.Sprintf(
						"Could not create certificate '%s' on Keyfactor Command: ",
						PFXArgs.Subject.SubjectCommonName,
					)+pErr.Error(),
				)
				return nil, diags
			}
		}
		if approvedCert == nil {
			tflog.Error(
				ctx,
				fmt.Sprintf("Certificate '%s' is pending approval.", PFXArgs.Subject.SubjectCommonName),
			)
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"No response recieved on create certificate '%s' on Keyfactor Command: ",
					PFXArgs.Subject.SubjectCommonName,
				)+errTextOr(pErr, "the pending certificate request returned neither a certificate nor an error"),
			)
			return nil, diags
		}

		enrolledId = approvedCert.Id
		ctx = tflog.SetField(ctx, "enrolled_id", enrolledId)
		enrolledThumbprint = approvedCert.Thumbprint
		ctx = tflog.SetField(ctx, "enrolled_thumbprint", enrolledThumbprint)
		enrolledSerialNumber = approvedCert.SerialNumber
		ctx = tflog.SetField(ctx, "enrolled_serial_number", enrolledSerialNumber)
		enrolledIssuerDN = approvedCert.IssuerDN
		ctx = tflog.SetField(ctx, "enrolled_issuer_dn", enrolledIssuerDN)
		tflog.Info(
			ctx,
			fmt.Sprintf(
				"Certificate %s (%d) has been approved and created.",
				PFXArgs.Subject.SubjectCommonName,
				enrolledId,
			),
		)
	}

	// Without a certificate ID there is nothing to track: storing id 0 makes every later plan and destroy fail
	// with "Could not retrieve certificate '0'" until the resource is removed from state by hand.
	if enrolledId == 0 {
		tflog.Error(
			ctx, "PFX enrollment returned no certificate ID.", map[string]interface{}{
				"request_disposition": enrollResponse.CertificateInformation.RequestDisposition,
				"disposition_message": enrollResponse.CertificateInformation.DispositionMessage,
				"request_id":          enrollResponse.CertificateInformation.KeyfactorRequestID,
			},
		)
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			enrollmentWithoutCertificateIDDetail(
				"PFX", PFXArgs.Subject.SubjectCommonName, enrollResponse.CertificateInformation,
			),
		)
		return nil, diags
	}

	// Set state
	tflog.Info(
		ctx,
		fmt.Sprintf("Setting state for certificate '%s'(%d).", PFXArgs.Subject.SubjectCommonName, enrolledId),
	)
	tflog.Debug(ctx, "Creating state object")

	if plan.RenewalConfig != nil {
		tflog.Debug(ctx, "RenewalConfig is not nil, setting renewal_eligible to false.")
		plan.RenewalConfig.RenewEligible = types.Bool{
			Unknown: false,
			Value:   false,
		} // Set to false as we just enrolled the certificate
	}

	var result = CommandCertificate{
		ID:                 types.String{Value: fmt.Sprintf("%v", enrolledId)},
		CSR:                plan.CSR,
		CommonName:         plan.CommonName,
		Organization:       plan.Organization,
		OrganizationalUnit: plan.OrganizationalUnit,
		Locality:           plan.Locality,
		State:              plan.State,
		Country:            plan.Country,
		DNSSANs:            knownListFromPlan(plan.DNSSANs),
		IPSANs:             knownListFromPlan(plan.IPSANs),
		URISANs:            knownListFromPlan(plan.URISANs),
		SerialNumber:       types.String{Value: normalizeSerialNumber(enrolledSerialNumber)},
		IssuerDN:           types.String{Value: enrolledIssuerDN},
		Thumbprint:         types.String{Value: normalizeThumbprint(enrolledThumbprint)},
		//PEM:                  types.String{Value: leafPEM}, //This is set below depending out output format
		//PEMCACert:            types.String{Value: chainPEM}, //This is set below depending out output format
		//PEMChain:             types.String{Value: chainPEM}, //This is set below depending out output format
		//PrivateKey:           types.String{Value: pKeyPEM}, //This is set below depending out output format
		KeyPassword:          plan.KeyPassword,
		EnrollmentPassword:   types.String{Value: lookupPassword, Null: isNullString(lookupPassword)},
		CertificateAuthority: knownStringFromPlan(plan.CertificateAuthority),
		CertificateTemplate:  plan.CertificateTemplate,
		CertificateId:        types.Int64{Value: int64(enrolledId)},
		RequestId:            types.Int64{Value: int64(enrollResponse.CertificateInformation.KeyfactorRequestID)},
		Metadata:             knownMetadataFromPlan(plan.Metadata),
		CollectionId:         plan.CollectionId,
		FriendlyName:         plan.FriendlyName,
		UseCNAsFriendlyName:  plan.UseCNAsFriendlyName,
		ExpiryWarningDays:    plan.ExpiryWarningDays,
		IsExpired:            types.Bool{Value: false}, // Set to false as we just enrolled the certificate
		IsRevoked:            types.Bool{Value: false}, // Set to false as we just enrolled the certificate
		IsPendingRevocation:  types.Bool{Value: false}, // Newly enrolled certificates are not pending revocation
		RenewalConfig:        plan.RenewalConfig,
		CertificateFormat:    plan.CertificateFormat,
		OwnerRoleName:        knownStringFromPlan(plan.OwnerRoleName),
		EnrollmentPattern:    plan.EnrollmentPattern,
		NotBefore:            types.String{Null: true}, // Not provided in enroll response
		NotAfter:             types.String{Null: true}, // Not provided in enroll response
		RevocationEffDate:    types.String{Null: true}, // Not provided in enroll response
		RevokeOnDestroy:      plan.RevokeOnDestroy,
		KeyType:              knownStringFromPlan(plan.KeyType),
		KeySize:              knownInt64FromPlan(plan.KeySize),
		Curve:                knownStringFromPlan(plan.Curve),
	}

	switch certificateFormat {
	case "JKS":
		tflog.Debug(ctx, "Certificate format is JKS, setting JKS as the content of the PKCS12 blob.")
		result.JKS = types.String{
			Value: enrollResponse.CertificateInformation.PKCS12Blob,
			Null:  isNullString(enrollResponse.CertificateInformation.PKCS12Blob),
		}
		result.PEM = types.String{Null: true}
		result.PEMCACert = types.String{Null: true}
		result.PEMChain = types.String{Null: true}
		result.PrivateKey = types.String{Null: true}
	case "ZIP":
		tflog.Debug(ctx, "Certificate format is ZIP, setting ZIP as the content of the PKCS12 blob.")
		result.Zip = types.String{
			Value: enrollResponse.CertificateInformation.PKCS12Blob,
			Null:  isNullString(enrollResponse.CertificateInformation.PKCS12Blob),
		}
		result.PEM = types.String{Null: true}
		result.PEMCACert = types.String{Null: true}
		result.PEMChain = types.String{Null: true}
		result.PrivateKey = types.String{Null: true}
	case "PFX", DEFAULT_CERTIFICATE_ENROLLMENT_FORMAT:
		result.PEM = types.String{Null: true}
		result.PEMCACert = types.String{Null: true}
		result.PEMChain = types.String{Null: true}
		result.PrivateKey = types.String{Null: true}

		result.JKS = types.String{Null: true}
		result.Zip = types.String{Null: true}
		result.PFX = types.String{Null: true}

		if certificateFormat == "PFX" {
			tflog.Debug(ctx, "Certificate format is PFX, setting PFX as the content of the PKCS12 blob.")
			result.PFX = types.String{
				Value: enrollResponse.CertificateInformation.PKCS12Blob,
				Null:  isNullString(enrollResponse.CertificateInformation.PKCS12Blob),
			}
			return &result, diags
		}

		tflog.Debug(ctx, "Unpacking PKCS12 blob to PEM")
		var (
			pfxErr error
		)
		pKeyPEM, leafPEM, pChain, pfxErr = unpackPKCS12(
			enrollResponse.CertificateInformation.PKCS12Blob,
			lookupPassword,
		)
		chainPEM = strings.Join(pChain, "")

		if pfxErr != nil {
			// If the PKCS#12 contains a key algorithm unsupported by Go's pkcs12/x509
			// libraries (e.g. Ed448, OID 1.3.101.113), private key extraction is not
			// possible at all : skip it and fall back to a PEM download for cert data.
			if strings.Contains(pfxErr.Error(), "unknown algorithm") {
				tflog.Warn(ctx, fmt.Sprintf(
					"Cannot extract private key from PFX for certificate %d : unsupported algorithm: %v",
					enrolledId, pfxErr,
				))
				leafPEM, chainPEM, _, _ = downloadCertificateFromKeyfactorCommand(ctx, enrolledId, collectionIdInt, r.p.client)
				// pKeyPEM remains empty; PrivateKey will be null in state
			} else {
				tflog.Error(ctx, "Error unpacking PKCS12 blob, attempting to recover private key.")
				//attempt to recover private key
				var rErr diag.Diagnostics
				pKeyPEM, leafPEM, chainPEM, _, rErr = recoverPrivateKeyFromKeyfactorCommand(
					ctx,
					enrolledId,
					collectionIdInt,
					lookupPassword,
					r.p.client,
					"PFX",
				)
				diags.Append(rErr...)
				if diags.HasError() {
					diags.AddError(
						"Private key recovery failed.",
						"Could not recover private key from Keyfactor Command: "+pfxErr.Error(),
					)
					return nil, diags
				}
			}
		}

		leafPEM = normalizePEMLineEndings(leafPEM)
		chainPEM = normalizePEMLineEndings(chainPEM)
		result.PEM = types.String{Value: leafPEM, Null: isNullString(leafPEM)}
		result.PEMCACert = types.String{Value: chainPEM, Null: isNullString(chainPEM)}
		result.PEMChain = types.String{Value: leafPEM + chainPEM, Null: isNullString(leafPEM + chainPEM)}
		result.PrivateKey = types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)}
		// Parse leaf to populate validity window fields from the enrolled certificate.
		if leafPEM != "" {
			if leafObj, leafParseErr := parseLeafCert(ctx, leafPEM); !leafParseErr.HasError() && leafObj != nil {
				result.NotBefore = types.String{Value: leafObj.NotBefore.UTC().Format(time.RFC3339)}
				result.NotAfter = types.String{Value: leafObj.NotAfter.UTC().Format(time.RFC3339)}
				result.IsExpired = types.Bool{Value: time.Now().After(leafObj.NotAfter)}
			}
		}
	default:
		tflog.Error(ctx, "Invalid certificate format, this should have been caught earlier.")
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			fmt.Sprintf(
				"Invalid certificate format '%s'. Valid formats are: %s",
				certificateFormat,
				strings.Join(VALID_CERTIFICATE_FORMATS, ", "),
			),
		)
		return nil, diags
	}

	return &result, diags
}

// ParseCertSubjectAltNames parses a PEM-encoded X.509 certificate
// and returns DNS names, IP addresses, and URIs from its SAN extension.
func ParseCertSubjectAltNames(certPEM string) ([]string, []net.IP, []*url.URL, error) {
	// Decode PEM block
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, nil, nil, fmt.Errorf("failed to decode PEM block containing certificate")
	}

	// Parse the certificate
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to parse certificate: %w", err)
	}

	// Extract SANs
	dnsNames := cert.DNSNames
	ipAddresses := cert.IPAddresses
	uris := cert.URIs

	return dnsNames, ipAddresses, uris, nil
}

// ParseCSRSubjectAltNames takes a PEM-encoded CSR and extracts the DNS names,
// IP addresses, and URIs from the SAN extension.
func (r resourceCommandCertificate) ParseCSRSubjectAltNames(csrPEM string) ([]string, []net.IP, []*url.URL, error) {
	// Decode PEM block
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return nil, nil, nil, fmt.Errorf("failed to decode PEM block containing CSR")
	}

	// Parse the CSR
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to parse CSR: %w", err)
	}

	// Check for signature validity (optional but recommended)
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, nil, fmt.Errorf("invalid CSR signature: %w", err)
	}

	// Extract SANs
	dnsNames := csr.DNSNames
	ipAddresses := csr.IPAddresses
	uris := csr.URIs

	return dnsNames, ipAddresses, uris, nil
}

func (r resourceCommandCertificate) parseSans(ctx context.Context, plan *CommandCertificate) (
	[]string, []string,
	[]string, diag.Diagnostics,
) {
	var dnsSANs []string
	var ipSANs []string
	var uriSANs []string
	diags := diag.Diagnostics{}

	tflog.Debug(ctx, fmt.Sprintf("Parsing DNS SANs: %s", plan.DNSSANs))
	diags.Append(plan.DNSSANs.ElementsAs(ctx, &dnsSANs, true)...)
	tflog.Debug(ctx, fmt.Sprintf("Parsing IP SANs: %s", plan.IPSANs))
	diags.Append(plan.IPSANs.ElementsAs(ctx, &ipSANs, true)...)
	tflog.Debug(ctx, fmt.Sprintf("Parsing URI SANs: %s", plan.URISANs))
	diags.Append(plan.URISANs.ElementsAs(ctx, &uriSANs, true)...)

	return dnsSANs, ipSANs, uriSANs, diags
}

func (r resourceCommandCertificate) LookupEnrollmentPatternIDByName(
	ctx context.Context,
	patternName string,
) (int, error) {
	tflog.Debug(ctx, fmt.Sprintf("Looking up enrollment pattern ID for pattern name: %s", patternName))
	patterns, err := r.p.client.GetEnrollmentPatterns()
	if err != nil {
		return 0, fmt.Errorf("could not list enrollment patterns: %w", err)
	}
	for _, pattern := range patterns {
		if pattern.Name != "" && pattern.Name == patternName {
			tflog.Debug(
				ctx,
				fmt.Sprintf("Found enrollment pattern ID %d for pattern name: %s", pattern.ID, patternName),
			)
			return pattern.ID, nil
		}
	}
	return 0, fmt.Errorf("enrollment pattern with name '%s' not found", patternName)
}

// resolveTemplateIDByName looks up a certificate template's numeric ID by
// name, accepting either the short name (GetTemplateResponse.CommonName) or
// the display name (GetTemplateResponse.TemplateName) -- Command's naming is
// inverted from what the field names suggest (confirmed against a real
// enrollment/certificate round-trip): CommonName is the short identifier
// used in enrollment requests (e.g. "Server_tlsServerAuth-1y") and
// TemplateName is the display name shown in the UI and on certificate
// records (e.g. "Server (tlsServerAuth-1y)"). Callers may reasonably supply
// either form, so both are checked.
//
// Returns (0, nil) if no template matches by either name -- callers should
// treat that as "could not resolve," not a hard error, and fall back to a
// name-based comparison rather than failing the caller's operation outright.
func resolveTemplateIDByName(ctx context.Context, client *api.Client, templateName string) (int, error) {
	if templateName == "" || client == nil {
		return 0, nil
	}
	templates, err := client.GetTemplates()
	if err != nil {
		return 0, err
	}
	for _, t := range templates {
		if strings.EqualFold(t.CommonName, templateName) || strings.EqualFold(t.TemplateName, templateName) {
			tflog.Debug(ctx, fmt.Sprintf("Resolved template '%s' to ID %d", templateName, t.Id))
			return t.Id, nil
		}
	}
	return 0, nil
}

// LookupEnrollmentPatternIDByTemplateName finds the enrollment pattern for the
// given template short name. The resolution policy is:
//
//   - 0 matches → return (0, nil) : fall through to direct template enrollment
//     (pre-v25 / standalone CA).
//   - 1 match → return that pattern's ID : unambiguous.
//   - 2+ matches, exactly one has TemplateDefault=true → return the default's ID.
//   - 2+ matches, zero or 2+ have TemplateDefault=true → return an error so the
//     user must set certificate_enrollment_pattern explicitly.
func (r resourceCommandCertificate) LookupEnrollmentPatternIDByTemplateName(
	ctx context.Context,
	templateName string,
) (int, error) {
	tflog.Debug(ctx, fmt.Sprintf("Looking up default enrollment pattern for template: %s", templateName))
	patterns, err := r.p.client.GetEnrollmentPatterns()
	if err != nil {
		// Pre-v25 servers may return 404/501 : treat as "not found" and fall through.
		tflog.Warn(ctx, fmt.Sprintf("Could not list enrollment patterns (may be pre-v25): %s", err.Error()))
		return 0, nil
	}

	// Collect all patterns linked to this template.
	type match struct {
		id              int
		name            string
		templateDefault bool
	}
	var matches []match
	for _, pattern := range patterns {
		if pattern.Template != nil && pattern.Template.TemplateName == templateName {
			matches = append(matches, match{
				id:              pattern.ID,
				name:            pattern.Name,
				templateDefault: pattern.TemplateDefault,
			})
		}
	}

	switch len(matches) {
	case 0:
		tflog.Debug(ctx, fmt.Sprintf("No enrollment pattern found for template '%s', proceeding without one", templateName))
		return 0, nil
	case 1:
		tflog.Debug(ctx, fmt.Sprintf(
			"Found enrollment pattern '%s' (ID=%d) for template '%s'",
			matches[0].name, matches[0].id, templateName,
		))
		return matches[0].id, nil
	default:
		// 2+ matches : look for a unique default.
		var defaults []match
		for _, m := range matches {
			if m.templateDefault {
				defaults = append(defaults, m)
			}
		}
		if len(defaults) == 1 {
			tflog.Debug(ctx, fmt.Sprintf(
				"Found default enrollment pattern '%s' (ID=%d) for template '%s' (%d total patterns)",
				defaults[0].name, defaults[0].id, templateName, len(matches),
			))
			return defaults[0].id, nil
		}
		return 0, fmt.Errorf(
			"template %q has %d associated enrollment patterns with no unique default; "+
				"set certificate_enrollment_pattern explicitly to disambiguate",
			templateName, len(matches),
		)
	}
}

// normalizeKeyAlgorithm maps OID strings returned by EJBCA and some CA
// implementations to the provider's canonical key-type names.  If the value
// is already a friendly name or is unrecognized it is returned unchanged.
func normalizeKeyAlgorithm(algo string) string {
	switch algo {
	case "1.2.840.113549.1.1.1":
		return "RSA"
	case "1.2.840.10045.2.1":
		return "ECC"
	case "ECDSA":
		return "ECC"
	case "1.3.101.112":
		return "Ed25519"
	case "1.3.101.113":
		return "Ed448"
	default:
		return algo
	}
}

// curveNameToKeyLength returns the KeyLength value the Command API needs for
// a given ECC curve name. Returns 0 if the curve is unrecognized (caller
// should leave KeyLength unset rather than send 0).
func curveNameToKeyLength(curve string) int {
	switch curve {
	case "P-256", "prime256v1", "secp256r1":
		return 256
	case "P-384", "secp384r1":
		return 384
	case "P-521", "secp521r1":
		return 521
	default:
		return 0
	}
}

// curveNameToOID converts a user-friendly ECC curve name to the OID string
// required by the Keyfactor Command PFX enrollment API.  Per the API docs,
// "ECC curves must be specified using the OID for the ECC algorithm."
// If the value is already an OID or unrecognized it is returned unchanged.
func curveNameToOID(curve string) string {
	switch curve {
	case "P-256", "prime256v1", "secp256r1":
		return "1.2.840.10045.3.1.7"
	case "P-384", "secp384r1":
		return "1.3.132.0.34"
	case "P-521", "secp521r1":
		return "1.3.132.0.35"
	default:
		return curve // pass through if already OID or unknown name
	}
}

// curveOIDToName converts an OID returned by the API back to the user-friendly
// curve name stored in provider state.
func curveOIDToName(oid string) string {
	switch oid {
	case "1.2.840.10045.3.1.7":
		return "P-256"
	case "1.3.132.0.34":
		return "P-384"
	case "1.3.132.0.35":
		return "P-521"
	default:
		return oid
	}
}

// knownMetadataFromPlan returns plan.Metadata if it is a known value, or an
// empty map if it is Unknown (i.e. Computed and not set in config). This
// ensures the provider never stores an unknown metadata value in state.
func knownMetadataFromPlan(m types.Map) types.Map {
	if m.Unknown {
		return types.Map{ElemType: types.StringType, Elems: map[string]attr.Value{}}
	}
	return m
}

// knownStringFromPlan returns plan value if known, otherwise types.String{Null: true}.
// Prevents storing Unknown in state for Computed string fields.
func knownStringFromPlan(s types.String) types.String {
	if s.Unknown {
		return types.String{Null: true}
	}
	return s
}

// ownerRoleNameFromPlanOrState is the owner_role_name that Update stores. owner_role_name is Computed, so the
// plan carries the prior state's owner when config does not declare one (see useStateOrNullModifier) and a
// declared value (including the "" clear sentinel) otherwise. Should the plan still be Unknown, which would be
// rejected as an unknown value after apply, the owner already in state is kept (Update changed nothing about
// it), or null when state has none either.
func ownerRoleNameFromPlanOrState(plan, state types.String) types.String {
	if !plan.Unknown {
		return plan
	}
	return knownStringFromPlan(state)
}

// knownInt64FromPlan returns plan value if known, otherwise types.Int64{Null: true}.
// Prevents storing Unknown in state for Computed int64 fields.
func knownInt64FromPlan(i types.Int64) types.Int64 {
	if i.Unknown {
		return types.Int64{Null: true}
	}
	return i
}

// knownListFromPlan returns the plan value if known, otherwise a null list
// with the same element type. Prevents storing Unknown in state for Computed
// list fields such as dns_sans/ip_sans/uri_sans -- those attributes became
// Optional+Computed (with UseStateForUnknown) so dns_sans/ip_sans/uri_sans
// are populated on import instead of forcing a spurious replacement; a fresh
// Create() whose config doesn't declare them plans them Unknown (no prior
// state exists yet for UseStateForUnknown to carry forward), and the final
// state Create() returns must never contain an Unknown value.
func knownListFromPlan(l types.List) types.List {
	if l.Unknown {
		return types.List{Null: true, ElemType: l.ElemType}
	}
	return l
}

func (r resourceCommandCertificate) parseMetadata(
	ctx context.Context,
	plan *CommandCertificate,
) (map[string]interface{}, diag.Diagnostics) {
	// iterate over metadata map and convert to map[string]interface{}
	tflog.Debug(ctx, fmt.Sprintf("Parsing metadata: %s", plan.Metadata))
	metaDataElms := plan.Metadata.Elems
	metadata := make(map[string]interface{})
	for k, elm := range metaDataElms {
		metadata[k] = strings.Replace(elm.String(), "\"", "", -1)
	}
	return metadata, nil
}

func (r resourceCommandCertificate) enrollCSR(
	ctx context.Context, csr string,
	plan *CommandCertificate,
) (
	*CommandCertificate,
	diag.Diagnostics,
) {
	//ensure that conflicting values are not set
	diags := diag.Diagnostics{}
	if plan.CommonName.Value != "" || plan.Organization.Value != "" || plan.OrganizationalUnit.Value != "" || plan.Locality.Value != "" || plan.State.Value != "" || plan.Country.Value != "" || plan.PrivateKey.Value != "" || plan.KeyPassword.Value != "" {
		diags.AddError(
			ERR_SUMMARY_INVALID_CERTIFICATE_RESOURCE,
			"You cannot set the private_key, password, common_name, organization, organizational_unit, locality, state, or country when using a CSR.",
		)
		return nil, diags
	}

	tflog.Debug(ctx, "Calling parseSans()")
	dnsSANs, ipSANs, uriSANs, dnsSANsDiags := r.parseSans(ctx, plan)
	if dnsSANsDiags.HasError() {
		// Do not enroll with SANs that could not be read from the plan: that would issue a
		// certificate for the wrong identity.
		diags.Append(dnsSANsDiags...)
		return nil, diags
	}

	metadata, metadataDiags := r.parseMetadata(ctx, plan)
	if metadataDiags.HasError() {
		diags.Append(metadataDiags...)
		return nil, diags
	}

	certificateFormat := DEFAULT_CERTIFICATE_CSR_ENROLLMENT_FORMAT
	if !plan.CertificateFormat.IsNull() {
		certificateFormat = strings.ToUpper(fmt.Sprintf("%s", plan.CertificateFormat.Value))
		//check if certificate format is valid by seeing if it's in the list of valid formats
		if !stringContains(VALID_CSR_CERTIFICATE_FORMATS, certificateFormat) {
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"Invalid certificate format '%s'. Valid formats are: %s",
					certificateFormat,
					strings.Join(VALID_CSR_CERTIFICATE_FORMATS, ", "),
				),
			)
			return nil, diags
		}
	}
	ctx = tflog.SetField(ctx, "certificate_format", certificateFormat)

	var enrollmentPatternId int
	if !plan.EnrollmentPattern.IsNull() {
		// try to convert string to int
		var erpErr error
		var convErr error

		enrollmentPatternId, convErr = strconv.Atoi(plan.EnrollmentPattern.Value)
		if convErr != nil {
			tflog.Debug(ctx, "Enrollment pattern is not an integer, looking up by name.")
			enrollmentPatternId, erpErr = r.LookupEnrollmentPatternIDByName(
				ctx,
				plan.EnrollmentPattern.Value,
			) // API PERMISSIONS: Enrollment Pattern - READ
			if erpErr != nil {
				diags.AddError(
					ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
					fmt.Sprintf(
						"Could not find enrollment pattern '%s' on Keyfactor: %s",
						plan.EnrollmentPattern.Value,
						erpErr.Error(),
					),
				)
				return nil, diags
			}
		}

	} else if !plan.CertificateTemplate.IsNull() && plan.CertificateTemplate.Value != "" {
		// No enrollment pattern specified but a template was given.  On v25+
		// Command servers require an enrollment pattern : look up the default
		// one for this template. On pre-v25 servers this returns (0, nil) and
		// enrollment proceeds with the template name alone.
		var epErr error
		enrollmentPatternId, epErr = r.LookupEnrollmentPatternIDByTemplateName(
			ctx,
			plan.CertificateTemplate.Value,
		)
		if epErr != nil {
			diags.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
				fmt.Sprintf(
					"Could not look up enrollment pattern for template '%s': %s",
					plan.CertificateTemplate.Value,
					epErr.Error(),
				),
			)
			return nil, diags
		}
	}

	// When an enrollment pattern is used, do not also send the Template name.
	// See the same comment in enrollPFXV2 for details.
	enrollCSRTemplate := plan.CertificateTemplate.Value
	if enrollmentPatternId > 0 {
		enrollCSRTemplate = ""
	}

	tflog.Debug(ctx, "Creating certificate from CSR.")
	CSRArgs := &api.EnrollCSRFctArgs{
		CSR:                  csr,
		CertificateAuthority: plan.CertificateAuthority.Value,
		Template:             enrollCSRTemplate,
		EnrollmentPatternId:  enrollmentPatternId,
		IncludeChain:         true,
		CertFormat:           certificateFormat,
		SANs: &api.SANs{
			IP4: ipSANs,
			IP6: nil, //TODO: ipv6 SANs support
			DNS: dnsSANs,
			URI: uriSANs,
		},
		Metadata:      metadata,
		OwnerRoleName: plan.OwnerRoleName.Value,
	}
	tflog.Trace(
		ctx, "Passing args to Keyfactor API.", map[string]interface{}{
			"args": CSRArgs,
		},
	)
	enrollStartTime := time.Now().UTC()
	enrollResponse, err := r.p.client.EnrollCSR(CSRArgs)
	if err != nil && isTimeoutShapedError(err) {
		// The request timed out (client-side, or a 502/503/504 from a proxy in front of Command), but Command may
		// have issued the certificate anyway; failing here would make the next apply enroll the same CSR again.
		// Look for that certificate and adopt it when exactly one satisfies every discriminator and carries the
		// CSR's public key (see recoverOrphanedCSREnrollment). The adopted response then takes the same path to
		// state as a normal one.
		recovered, recoverDiags := recoverTimedOutCSREnrollment(
			ctx, r.p.client, r.p.sdkClient, CSRArgs, int(plan.CollectionId.Value), enrollStartTime,
		)
		diags.Append(recoverDiags...)
		if recovered != nil {
			enrollResponse = recovered
			err = nil
		}
	}
	if err != nil {
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			"Could not create certificate in Keyfactor: "+err.Error()+timeoutShapedCreateNote(err, "the certificate"),
		)
		return nil, diags
	}

	// A response without a certificate ID (a PENDING, DENIED or FAILED request, or an ISSUED one that Command did
	// not keep) leaves nothing to track: storing id 0 makes every later plan and destroy fail.
	if enrollResponse.CertificateInformation.KeyfactorID == 0 {
		csrCommonName := ""
		if parsed, pErr := parseCSRForOrphanRecovery(csr); pErr == nil && parsed.Subject != nil {
			csrCommonName = parsed.Subject.SubjectCommonName
		}
		tflog.Error(
			ctx, "CSR enrollment returned no certificate ID.", map[string]interface{}{
				"request_disposition": enrollResponse.CertificateInformation.RequestDisposition,
				"disposition_message": enrollResponse.CertificateInformation.DispositionMessage,
				"request_id":          enrollResponse.CertificateInformation.KeyfactorRequestID,
			},
		)
		diags.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE,
			enrollmentWithoutCertificateIDDetail("CSR", csrCommonName, enrollResponse.CertificateInformation),
		)
		return nil, diags
	}

	//Collection

	// iterate through CertificateInformation.Certificates and concatenate
	var (
		fullChain string
		caCert    string
		leaf      string
	)

	for i, cert := range enrollResponse.CertificateInformation.Certificates {
		cert = normalizePEMLineEndings(cert)
		// split by \r\n and remove first line if '#' is present
		tflog.Trace(ctx, fmt.Sprintf("Processing certificate %d: %s", i, cert))
		if strings.Contains(cert, "#") {
			tflog.Debug(ctx, "Certificate contains '#', removing first line.")
			parts := strings.SplitN(cert, "\n", 2)
			if len(parts) > 1 {
				cert = strings.Join(parts[1:], "")
			} else {
				tflog.Warn(ctx, "Certificate contains '#' but no newline character. Skipping first line removal.")
			}
		}

		fullChain += cert
		tflog.Trace(ctx, fmt.Sprintf("Full chain after adding certificate %d: %s", i, fullChain))
		if i > 0 { //caCert returns full chain minus leaf
			tflog.Trace(ctx, fmt.Sprintf("Adding certificate %d to CA cert chain.", i))
			caCert += cert
		} else {
			// assume 0th certificate is the leaf
			leaf = cert
			tflog.Trace(ctx, fmt.Sprintf("Leaf certificate: %s", leaf))
		}

	}

	// Set state
	if plan.RenewalConfig != nil {
		plan.RenewalConfig.RenewEligible = types.Bool{
			Value: false, // Assume not eligible for renewal as this is a new certificate
		} // Assume not eligible for renewal as this is a new certificate
	}

	// Check if DNSSANs, IPSANs, and URISANs are empty and set them to null if they are
	if len(plan.DNSSANs.Elems) != 0 {
		diags.AddWarning(
			"`dns_sans` are set but not used in CSR enrollment.",
			"The `dns_sans` field is not used in CSR enrollment, "+
				"they will be ignored. Please include the SANs in the CSR instead.",
		)
	}
	if len(plan.IPSANs.Elems) != 0 {
		diags.AddWarning(
			"`ip_sans` are set but not used in CSR enrollment.",
			"The `ip_sans` field is not used in CSR enrollment, "+
				"they will be ignored. Please include the SANs in the CSR instead.",
		)
	}
	if len(plan.URISANs.Elems) != 0 {
		diags.AddWarning(
			"`uri_sans` are set but not used in CSR enrollment.",
			"The `uri_sans` field is not used in CSR enrollment, "+
				"they will be ignored. Please include the SANs in the CSR instead.",
		)
	}

	var result = CommandCertificate{
		ID: types.String{
			Value: fmt.Sprintf(
				"%v",
				enrollResponse.CertificateInformation.KeyfactorID,
			),
		},
		CSR:                types.String{Value: csr},
		CommonName:         plan.CommonName,
		Organization:       plan.Organization,
		OrganizationalUnit: plan.OrganizationalUnit,
		Locality:           plan.Locality,
		State:              plan.State,
		Country:            plan.Country,
		DNSSANs:            knownListFromPlan(plan.DNSSANs),
		IPSANs:             knownListFromPlan(plan.IPSANs),
		URISANs:            knownListFromPlan(plan.URISANs),
		SerialNumber:       types.String{Value: normalizeSerialNumber(enrollResponse.CertificateInformation.SerialNumber)},
		IssuerDN:           types.String{Value: enrollResponse.CertificateInformation.IssuerDN},
		Thumbprint:         types.String{Value: normalizeThumbprint(enrollResponse.CertificateInformation.Thumbprint)},
		PEM:                types.String{Value: leaf},
		PEMCACert:          types.String{Value: caCert},
		PEMChain:           types.String{Value: fullChain},
		PrivateKey: types.String{
			Value: plan.PrivateKey.Value,
			Null:  true,
		}, // Null because CSR enrollment does not provide a private key
		KeyPassword: types.String{
			Value: plan.KeyPassword.Value,
			Null:  true,
		}, // Null because CSR enrollment does not provide a private key
		EnrollmentPassword:   types.String{Null: true}, // Null because CSR enrollment does not provide an enrollment password
		CertificateAuthority: knownStringFromPlan(plan.CertificateAuthority),
		CertificateId:        types.Int64{Value: int64(enrollResponse.CertificateInformation.KeyfactorID)},
		RequestId:            requestIDFromEnrollment(enrollResponse.CertificateInformation.KeyfactorRequestID),
		CertificateTemplate:  plan.CertificateTemplate,
		Metadata:             knownMetadataFromPlan(plan.Metadata),
		CollectionId:         plan.CollectionId,
		FriendlyName:         plan.FriendlyName,
		UseCNAsFriendlyName:  plan.UseCNAsFriendlyName,
		ExpiryWarningDays:    plan.ExpiryWarningDays,
		IsExpired:            types.Bool{Value: false}, //Assuming the certificate is not expired as it should be newly created
		IsRevoked:            types.Bool{Value: false}, //Assuming the certificate is not revoked as it should be newly created
		IsPendingRevocation:  types.Bool{Value: false}, // Newly enrolled certificates are not pending revocation
		RenewalConfig:        plan.RenewalConfig,
		EnrollmentPattern:    plan.EnrollmentPattern,
		CertificateFormat:    plan.CertificateFormat,
		OwnerRoleName:        knownStringFromPlan(plan.OwnerRoleName),
		PFX:                  types.String{Null: true}, // Null because CSR enrollment does not provide a PFX
		JKS:                  types.String{Null: true}, // Null because CSR enrollment does not provide a JKS
		Zip:                  types.String{Null: true}, // Null because CSR enrollment does not provide a ZIP
		NotBefore:            types.String{Null: true}, // Null because CSR enrollment does not provide NotBefore
		NotAfter:             types.String{Null: true}, // Null because CSR enrollment does not provide NotAfter
		RevocationEffDate:    types.String{Null: true}, // Not provided in enroll response
		RevokeOnDestroy:      plan.RevokeOnDestroy,
		KeyType:              types.String{Null: true}, // Not applicable for CSR enrollment
		KeySize:              types.Int64{Null: true},  // Not applicable for CSR enrollment
		Curve:                types.String{Null: true}, // Not applicable for CSR enrollment
	}

	leafObj, leafErr := parseLeafCert(ctx, leaf)
	if leafErr == nil {
		result.NotBefore = types.String{Value: leafObj.NotBefore.Format(time.RFC3339)}
		result.NotAfter = types.String{Value: leafObj.NotAfter.Format(time.RFC3339)}
		result.IsExpired = types.Bool{Value: time.Now().After(leafObj.NotAfter)}
	}

	return &result, diags
}
