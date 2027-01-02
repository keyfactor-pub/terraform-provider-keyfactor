// Package keyfactor provides Terraform provider functionality for interacting with Keyfactor Command
// for certificate lifecycle management.
package keyfactor

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// dataSourceCertificateType defines a data source for retrieving certificate-related
// information from Keyfactor Command.
//
// This data source allows users to query and inspect certificate attributes such
// as the subject name, locality, organization, state, country, and more.
type dataSourceCertificateType struct{}

// GetSchema defines the schema for the data source. It specifies the attributes
// available for use within the data source, their types, and metadata.
//
// Attributes:
//   - csr: deprecated and always null; Command does not return a certificate's CSR when it is looked up.
//   - key_password: Password used to recover a private key from Keyfactor Command. If no value
//     is provided, a random password will be generated for key recovery.
//   - common_name: Subject common name (CN) of the certificate.
//   - locality: Subject locality (L) of the certificate.
//   - organization: Subject organization (O) of the certificate.
//   - state: Subject state (ST) of the certificate.
//   - country: Subject country (C) of the certificate.
//   - organizational_unit: Subject organizational unit (OU) of the certificate.
//   - certificate_authority: Name of the certificate authority (CA) to deploy the certificate with.
//   - certificate_template: Short name of the certificate template to be used.
//   - dns_sans: List of DNS subject alternative names (DNS SANs) associated with the certificate.
//   - uri_sans: List of URI subject alternative names (URI SANs) associated with the certificate.
//
// Returns:
//   - tfsdk.Schema: The defined schema for the data source.
//   - diag.Diagnostics: Any diagnostics encountered in the schema generation process.
func (r dataSourceCertificateType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"csr": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description: "Deprecated: this attribute is always null. Keyfactor Command does not return the certificate " +
					"signing request (CSR) when a certificate is looked up, so the provider has nothing to populate it with.",
				DeprecationMessage: "`csr` is always null and will be removed in a future major version: Keyfactor Command does not " +
					"return a certificate's signing request when it is looked up.",
			},
			"key_password": {
				Type:     types.StringType,
				Optional: true,
				//PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Sensitive:   true,
				Description: "Password used to recover the private key from Keyfactor Command. NOTE: If no value is provided a random password will be generated for key recovery. A configured value is kept (as a sensitive value) in the Terraform state; it does not encrypt the private key stored in state.",
			},
			"common_name": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject common name (CN) of the certificate.",
			},
			"locality": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject locality (L) of the certificate",
			},
			"organization": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject organization (O) of the certificate",
			},
			"state": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject state (ST) of the certificate",
			},
			"country": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject country of the certificate",
			},
			"organizational_unit": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Subject organizational unit (OU) of the certificate",
			},
			"certificate_authority": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	return strings.EqualFold(old, new)
				//},
				Description: "Name of the certificate authority (CA) that issued the certificate. Ex: Example Company CA 1",
			},
			"certificate_template": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description: "Display name of the certificate template the certificate was issued from, as Keyfactor Command records it on the certificate, " +
					"for example `Server (tlsServerAuth-1y)`. This is not the template's short name (for example `Server_tlsServerAuth-1y`).",
			},
			"certificate_enrollment_pattern": {
				Type:          types.StringType,
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description: "Name of the enrollment pattern the certificate was enrolled with, as recorded by Keyfactor Command (read-only). " +
					"If the pattern's name cannot be looked up (for example on Keyfactor Command versions without enrollment patterns), or the certificate has no pattern, " +
					"the numeric pattern ID as a string is returned instead (`0` means no pattern).",
			},
			"owner_role_name": {
				Type:     types.StringType,
				Computed: true,
				Description: "Name of the security role assigned as the certificate owner, as recorded by Keyfactor Command (read-only). " +
					"Only populated on Keyfactor Command versions v12.3.0 and later.",
				//PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"dns_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "List of DNS subject alternative names (DNS SANs) of the certificate. Ex: www.example.com",
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	// For some reason Terraform detects this particular function as having drift; this function
				//	// gives us a definitive answer.
				//	return !d.HasChange(k)
				//},
			},
			"uri_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "List of URI subject alternative names (URI SANs) of the certificate. Ex: https://www.example.com",
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	// For some reason Terraform detects this particular function as having drift; this function
				//	// gives us a definitive answer.
				//	return !d.HasChange(k)
				//},
			},
			"ip_sans": {
				Type:          types.ListType{ElemType: types.StringType},
				Computed:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "List of IP subject alternative names (IP SANs) of the certificate. Ex: 192.168.0.200",
				//DiffSuppressFunc: func(k, old, new string, d *schema.ResourceData) bool {
				//	// For some reason Terraform detects this particular function as having drift; this function
				//	// gives us a definitive answer.
				//	return !d.HasChange(k)
				//},
			},
			"certificate_format": {
				Type:     types.StringType,
				Optional: true,
				Description: "Optional: The format of the returned certificate and keystore attributes. " +
					"Valid options are: `PEM`, `PFX`, `JKS` and `ZIP` (the value is not case-sensitive). " +
					"`STORE` is also accepted but is an internal value that should not be set: it behaves the same as `PEM`. " +
					"Defaults to `PEM`.",
				//Validators: []tfsdk.AttributeValidator{},
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"metadata": {
				Type: types.MapType{
					ElemType: types.StringType,
				},
				Optional:    true,
				Description: "Metadata key-value pairs of the certificate, populated from Keyfactor Command by the lookup",
			},
			"serial_number": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Serial number of the certificate",
			},
			"issuer_dn": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Issuer distinguished name that signed the certificate",
			},
			"thumbprint": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Thumbprint of the certificate",
			},
			"not_before": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Not Before date of the certificate",
			},
			"not_after": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Not After date of the certificate",
			},
			"id": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Read-only alias of `identifier` for Terraform framework compatibility.",
			},
			"identifier": {
				Type:     types.StringType,
				Required: true,
				Description: "Keyfactor certificate identifier. This can be any of the following values: thumbprint, CN, " +
					"or Keyfactor Command Certificate ID. If using CN to look up a certificate, the CN must be an exact " +
					"match. If multiple certificates match the CN, the one with the newest import date into Keyfactor " +
					"Command is returned. The import date is when Command imported the certificate, not when it was " +
					"issued, so it can differ from the certificate's `not_before` date.",
			},
			"collection_id": {
				Type:        types.Int64Type,
				Required:    false,
				Optional:    true,
				Description: "Optional certificate collection identifier used to ensure user access to the certificate.",
			},
			"command_request_id": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "ID of the Keyfactor Command certificate request (enrollment request) that issued this certificate, from the certificate record's `CertRequestId`. Null when Command reports no request ID.",
			},
			"certificate_id": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "Keyfactor Command certificate ID.",
			},
			"certificate_pem": {
				Type:        types.StringType,
				Computed:    true,
				Description: "PEM formatted certificate",
			},
			"ca_certificate": {
				Type:        types.StringType,
				Computed:    true,
				Description: "PEM formatted CA certificate",
			},
			"certificate_chain": {
				Type:        types.StringType,
				Computed:    true,
				Description: "PEM formatted full certificate chain",
			},
			"private_key": {
				Type:        types.StringType,
				Computed:    true,
				Sensitive:   true,
				Description: "PEM formatted private key, returned if the certificate template has KeyRetention set to a value other than None and the certificate was not enrolled using a CSR. The PEM type depends on the key algorithm: `RSA PRIVATE KEY` (PKCS#1) for RSA keys, `EC PRIVATE KEY` (SEC1) for ECC keys, and `PRIVATE KEY` (PKCS#8) for Ed25519 keys. Only returned when `certificate_format` is `PEM` (the default).",
			},
			"enrollment_password": {
				Type:      types.StringType,
				Computed:  true,
				Sensitive: true,
				Description: "The password that unlocks the `pfx`, `jks` and `zip` keystores. " +
					"When `certificate_format` is one of those formats and Command returns the keystore, it is the `key_password` value if specified, otherwise a random password generated by the provider; " +
					"either way it is the password the keystore was recovered with, so it always opens the returned keystore. " +
					"If Command does not return a keystore (for example because the private key cannot be recovered; the certificate template has KeyRetention set to None), " +
					"or for `PEM` (the default), it is the configured `key_password`, or null if none was configured. " +
					"Generated passwords follow the provider's `pfx_password_length`, `pfx_password_min_uppercases`, `pfx_password_min_digits` and `pfx_password_max_special_chars` settings, " +
					"which default to a length of " + fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_LEN) + " with a minimum of " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_UPPER_COUNT) + " uppercase, " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_NUMBER_COUNT) + " numeric, and " +
					fmt.Sprintf("%d", DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT) + " special characters.",
			},
			"jks": {
				Type:        types.StringType,
				Computed:    true,
				Sensitive:   true,
				Description: "Base64 encoded JKS keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None, and the certificate was not enrolled using a CSR.",
			},
			"pfx": {
				Type:        types.StringType,
				Computed:    true,
				Sensitive:   true,
				Description: "Base64 encoded PFX keystore containing the certificate, private key (if available), and certificate chain. Only returned if the certificate template has KeyRetention set to a value other than None.",
			},
			"zip": {
				Type:        types.StringType,
				Computed:    true,
				Sensitive:   true,
				Description: "Base64 encoded ZIP archive containing the certificate, private key (if available), and certificate chain in PEM and DER formats. Only returned if the certificate template has KeyRetention set to a value other than None.",
			},
			"use_cn_as_friendly_name": {
				Type:          types.BoolType,
				Computed:      true,
				Description:   "Accepted for compatibility with the `keyfactor_certificate` resource; the lookup does not use it and a configured value is echoed back unchanged.",
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"friendly_name": {
				Type:     types.StringType,
				Computed: true,
				Description: "Accepted for compatibility with the `keyfactor_certificate` resource; the lookup does not use it and a configured value is echoed back unchanged. " +
					"The friendly name Command stores for the certificate is not returned by this data source.",
				Optional:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"is_expired": {
				Type:          types.BoolType,
				Computed:      true,
				Description:   "Whether the certificate is expired",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"is_revoked": {
				Type:          types.BoolType,
				Computed:      true,
				Description:   "Whether the certificate is revoked",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"is_pending_revocation": {
				Type:        types.BoolType,
				Computed:    true,
				Description: "Whether the certificate is pending revocation",
			},
			"revocation_effective_date": {
				Type:        types.StringType,
				Computed:    true,
				Description: "The effective date of the certificate revocation",
			},
			"expiry_warn_days": {
				Type:     types.Int64Type,
				Optional: true,
				Description: fmt.Sprintf(
					"Number of days before expiry at which the lookup emits a warning about the certificate. "+
						"Defaults to %d days.", DEFAULT_EXPIRY_WARNING_DAYS,
				),
			},
			"key_type": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Key algorithm of the issued certificate (e.g. RSA, ECC, Ed25519).",
			},
			"key_size": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "Key size in bits of the issued certificate (e.g. 2048, 4096, 256).",
			},
			"curve": {
				Type:        types.StringType,
				Computed:    true,
				Description: "ECC curve name of the issued certificate (e.g. P-256, P-384, P-521).",
			},
		},
		Description:         "Reads an existing certificate from Keyfactor Command using the `/Certificates` API",
		MarkdownDescription: `Reads an existing certificate from Keyfactor Command using the "/Certificates" API.`,
	}, nil
}

// NewDataSource initializes and returns a new instance of the `dataSourceCertificate` with the provided provider.
func (r dataSourceCertificateType) NewDataSource(ctx context.Context, p tfsdk.Provider) (
	tfsdk.DataSource,
	diag.Diagnostics,
) {
	return dataSourceCertificate{
		p: *(p.(*provider)),
	}, nil
}

// resolveDataSourceCertificateFormat resolves the data source's certificate_format. The value is
// case-insensitive, like the resource's. It returns the format to request from Command and the
// format that decides which attributes are populated, and false when the value is not valid.
//
//   - unset: recover as PFX (which yields the private key) and populate the PEM attributes;
//   - STORE: an internal value that behaves as PEM everywhere else (see effectiveCertificateFormat),
//     so it requests and populates PEM;
//   - PEM, PFX, JKS, ZIP: requested and populated as given.
func resolveDataSourceCertificateFormat(configured string) (request, output string, ok bool) {
	format := strings.ToUpper(strings.TrimSpace(configured))
	if format == "" {
		return DEFAULT_CERTIFICATE_RECOVER_FORMAT, "PEM", true
	}
	if !stringContains(VALID_CERTIFICATE_FORMATS, format) {
		return "", "", false
	}
	effective := effectiveCertificateFormat(format)
	return effective, effective, true
}

// dataSourceCertificate represents a data source for retrieving certificate-related information from the provider.
type dataSourceCertificate struct {
	p provider
}

// Read executes the "read" operation for the data source. This method is called
// to query for data from Keyfactor Command and populate the attributes defined in the schema.
//
// Inputs:
// - ctx (context.Context): The context for the read operation, used for logging or other context-sensitive tasks.
// - req (tfsdk.ReadDataSourceRequest): The request object containing input data for the read operation.
// - resp (tfsdk.ReadDataSourceResponse): The response object used to send data back to Terraform.
//
// Behavior:
//   - The Read method retrieves the certificate data from the Keyfactor Command API
//     based on input criteria and sets the results into the response object as resource attributes.
func (r dataSourceCertificate) Read(
	ctx context.Context,
	request tfsdk.ReadDataSourceRequest,
	response *tfsdk.ReadDataSourceResponse,
) {
	var state DataCommandCertificate
	tflog.Info(ctx, "Reading terraform data resource 'certificate'.")

	// Extract initial config into state and append errors if necessary
	response.Diagnostics.Append(request.Config.Get(ctx, &state)...)
	if response.Diagnostics.HasError() {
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
	if hasAPIErrors(ctx, apiErr, state.ID.Value, &response.Diagnostics) {
		// hasAPIErrors has recorded the error. Stop here: nothing was read, so there is no certificate to
		// recover a key for. Carrying on sent certificate ID 0 (an id that is not a number) or an unread id to
		// the key recovery and added a second, unrelated error that hid the real cause.
		tflog.Warn(ctx, fmt.Sprintf("Failed to retrieve certificate from GET /Certificates/%d", certificateID))
		return
	}

	if certGetResp != nil {
		certificateID = certGetResp.Id
	}

	// Attempt to recover or download certificate from Command. certificateFormat is what is requested
	// from Command; outputFormat decides which attributes are populated (certificate_format as written
	// in the configuration is still what is stored back in the state).
	certificateFormat, outputFormat, formatOK := resolveDataSourceCertificateFormat(state.CertificateFormat.Value)
	if !formatOK {
		response.Diagnostics.AddError(
			ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
			fmt.Sprintf(
				"Certificate format '%s' is not valid. Valid formats are: %s.",
				state.CertificateFormat.Value,
				strings.Join(VALID_CERTIFICATE_FORMATS, ", "),
			),
		)
		return
	}

	keyPassword := state.KeyPassword.Value
	if state.KeyPassword.Null || state.KeyPassword.Value == "" {
		generated, pwErr := generatePassword(
			PFXPasswordLength,
			PFXPasswordSpecialChars,
			PFXPasswordDigits,
			PFXPasswordUpperCases,
		)
		if pwErr != nil {
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
				fmt.Sprintf("Unable to generate a private key recovery password: %s", pwErr),
			)
			return
		}
		keyPassword = generated
	}

	// The same password must protect the recovered keystore and be reported as enrollment_password:
	// when key_password is not set, keyPassword is the generated one. (Passing state.KeyPassword.Value
	// here made the recovery generate a second, unrelated password, so a recovered PFX/JKS/ZIP could
	// not be opened with the reported enrollment_password.)
	leafPEM, chainPEM, pKeyPEM, rawData, rDiags := recoverOrDownloadCertificate(
		ctx,
		certificateID,
		collectionIdInt,
		keyPassword,
		r.p.client,
		certificateFormat,
	)

	// Handle leaf PEM encoding for certificates without private keys
	var (
		ownerRoleName     string
		enrollmentPattern string
	)
	if certGetResp != nil {
		if leafPEM == "" {
			if certGetResp.ContentBytes == "" && rawData != nil {
				leafPEM, _ = encodeCertificate(ctx, *rawData, certificateID)
			} else {
				leafPEM, _ = encodeCertificate(ctx, certGetResp.ContentBytes, certificateID)
			}
		}

		ownerRoleName = certGetResp.OwnerRoleName
		enrollmentPattern = fmt.Sprintf("%d", certGetResp.EnrollmentPatternId)
		enrollmentPatternName, epErr := r.p.client.GetEnrollmentPattern(certGetResp.EnrollmentPatternId)
		if epErr == nil && enrollmentPatternName != nil && enrollmentPatternName.Name != "" {
			enrollmentPattern = enrollmentPatternName.Name
		}
	}

	if leafPEM == "" {
		response.Diagnostics.Append(rDiags...)
		if !rDiags.HasError() {
			response.Diagnostics.AddError(
				ERR_SUMMARY_CERTIFICATE_RESOURCE_READ,
				fmt.Sprintf(
					"Failed to retrieve certificate '%s' from Keyfactor Command. "+
						"Please check the certificate ID and try again.", state.ID.Value,
				),
			)
		}

		return
	}

	// Guard against upstream paths returning a CA/root as the leaf (see resource Read).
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

	sn := leaf.SerialNumber.String()
	issuerDN := leaf.Issuer.String()
	tp, _ := api.GetCertificateThumbprint(leaf)
	fullChain := chainPEM
	if !strings.Contains(fullChain, leafPEM) {
		fullChain = leafPEM + chainPEM
	}

	caName := state.CertificateAuthority.Value
	templateName := state.CertificateTemplate.Value
	metadata := state.Metadata

	var warningDays int
	if state.ExpiryWarningDays.Null || state.ExpiryWarningDays.Unknown {
		warningDays = DEFAULT_EXPIRY_WARNING_DAYS
	} else {
		warningDays = int(state.ExpiryWarningDays.Value)
	}

	var (
		revoked bool
		expired bool
		cDiags  diag.Diagnostics
	)
	// checkCertDiags returns (revoked, expiring, expired, diags): is_expired is the third value, not the second.
	revoked, _, expired, cDiags = checkCertDiags(ctx, certGetResp, warningDays, leaf)
	response.Diagnostics.Append(cDiags...)

	var (
		revEffDate string
		requestID  int
	)
	if certGetResp != nil {
		caName = certGetResp.CertificateAuthorityName
		certificateID = certGetResp.Id
		templateName = certGetResp.TemplateName
		metadata = flattenMetadata(certGetResp.Metadata)
		revEffDate = certGetResp.RevocationEffDate
		requestID = certGetResp.CertRequestId
	}

	tflog.Debug(ctx, "Creating state object for certificate.")
	notBeforeStr := leaf.NotBefore.UTC().Format(time.RFC3339)
	notAfterStr := leaf.NotAfter.UTC().Format(time.RFC3339)
	result := DataCommandCertificate{
		ID: state.ID,
		// Command does not return a certificate's CSR when it is looked up, so this is always null.
		CSR:          types.String{Null: true},
		CommonName:   types.String{Value: leaf.Subject.CommonName, Null: false},
		Locality:     types.String{Value: strings.Join(leaf.Subject.Locality, ","), Null: false},
		State:        types.String{Value: strings.Join(leaf.Subject.Province, ","), Null: false},
		Country:      types.String{Value: strings.Join(leaf.Subject.Country, ","), Null: false},
		Organization: types.String{Value: strings.Join(leaf.Subject.Organization, ","), Null: false},
		OrganizationalUnit: types.String{
			Value: strings.Join(leaf.Subject.OrganizationalUnit, ","),
			Null:  false,
		},
		DNSSANs:            DNSSANStoTerraform(leaf.DNSNames, false),
		IPSANs:             IPSANStoTerraform(leaf.IPAddresses, false),
		URISANs:            URISANStoTerraform(leaf.URIs, false),
		SerialNumber:       types.String{Value: sn, Null: isNullString(sn)},
		IssuerDN:           types.String{Value: issuerDN, Null: isNullString(issuerDN)},
		Thumbprint:         types.String{Value: tp, Null: isNullString(tp)},
		PEM:                types.String{Null: true},
		PEMCACert:          types.String{Null: true},
		PEMChain:           types.String{Null: true},
		PrivateKey:         types.String{Null: true},
		JKS:                types.String{Null: true},
		PFX:                types.String{Null: true},
		Zip:                types.String{Null: true},
		CertificateFormat:  state.CertificateFormat,
		KeyPassword:        state.KeyPassword,
		EnrollmentPassword: state.KeyPassword,
		CertificateAuthority: types.String{
			Value: caName,
			Null:  isNullString(caName),
		},
		// The template Command records for the certificate. An enrollment pattern does not hide it: the pattern
		// is reported separately in certificate_enrollment_pattern.
		CertificateTemplate: types.String{
			Value: templateName,
			Null:  isNullString(templateName),
		},
		Metadata:            metadata,
		CertificateId:       types.Int64{Value: int64(certificateID), Null: isNullId(certificateID)},
		RequestId:           types.Int64{Value: int64(requestID), Null: isNullId(requestID)},
		CollectionId:        state.CollectionId,
		FriendlyName:        state.FriendlyName,
		UseCNAsFriendlyName: state.UseCNAsFriendlyName,
		ExpiryWarningDays:   state.ExpiryWarningDays,
		IsExpired: types.Bool{
			Value: expired,
		},
		IsRevoked: types.Bool{
			Value: revoked,
		},
		IsPendingRevocation: types.Bool{
			Value: certGetResp != nil && strings.Contains(strings.ToLower(certGetResp.CertStateString), "pending"),
		},
		OwnerRoleName:     types.String{Value: ownerRoleName, Null: isNullString(ownerRoleName)},
		EnrollmentPattern: types.String{Value: enrollmentPattern, Null: isNullString(enrollmentPattern)},
		RevocationEffDate: types.String{
			Value: revEffDate,
			Null:  isNullString(revEffDate),
		},
		NotBefore: types.String{
			Value: notBeforeStr,
			Null:  isNullString(notBeforeStr),
		},
		NotAfter: types.String{
			Value: notAfterStr,
			Null:  isNullString(notAfterStr),
		},
		KeyType: types.String{Null: true},
		KeySize: types.Int64{Null: true},
		Curve:   types.String{Null: true},
	}

	if certGetResp != nil {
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

	switch outputFormat {
	case "PEM":
		result.PEM = types.String{Value: leafPEM, Null: isNullString(leafPEM)}
		result.PEMCACert = types.String{Value: chainPEM, Null: isNullString(chainPEM)}
		result.PEMChain = types.String{Value: fullChain, Null: isNullString(fullChain)}
		result.PrivateKey = types.String{Value: pKeyPEM, Null: isNullString(pKeyPEM)}
	case "PFX":
		if rawData != nil && *rawData != "" {
			result.PFX = types.String{Value: *rawData, Null: isNullString(*rawData)}
			result.EnrollmentPassword = types.String{Value: keyPassword, Null: isNullString(keyPassword)}
		}
	case "JKS":
		if rawData != nil && *rawData != "" {
			result.JKS = types.String{Value: *rawData, Null: isNullString(*rawData)}
			result.EnrollmentPassword = types.String{Value: keyPassword, Null: isNullString(keyPassword)}
		}
	case "ZIP":
		if rawData != nil && *rawData != "" {
			result.Zip = types.String{Value: *rawData, Null: isNullString(*rawData)}
			result.EnrollmentPassword = types.String{Value: keyPassword, Null: isNullString(keyPassword)}
		}
	}

	// Set state
	tflog.Debug(ctx, "Setting state")
	result.syncTfId()
	diags := response.State.Set(ctx, &result)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

}

//// processCertificate handles the main logic for recovering or downloading certificates.
//func processCertificate(
//	ctx context.Context,
//	context *api.GetCertificateContext,
//	id, collectionID int,
//	password string,
//	client *api.Client,
//) (leaf x509.Certificate, leafPEM, chainPEM, pKeyPEM string, metadata types.Map, diagnostics diag.Diagnostics) {
//	if context == nil && id > UNKNOWN_CERTIFICATE_ID {
//		leafPEM, chainPEM, pKeyPEM, metadata = recoverOrDownloadCertificate(
//			ctx,
//			id,
//			collectionID,
//			password,
//			client,
//			diags,
//		)
//	} else if context != nil {
//		// Process certificate from context
//		certBytes, decodeErr := base64.StdEncoding.DecodeString(context.ContentBytes)
//		if diags.HasError() {
//			return
//		}
//		leaf = x509.Certificate{Raw: certBytes}
//		metadata = flattenMetadata(context.Metadata)
//	}
//	return
//}
