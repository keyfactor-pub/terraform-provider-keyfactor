package keyfactor

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useDefaultPFXPasswordPolicy sets the generated-password settings the provider applies when it is configured
// (the unit tests do not configure it) and restores them when the test ends.
func useDefaultPFXPasswordPolicy(t *testing.T) {
	t.Helper()
	oldLen, oldDigits, oldSpecial, oldUpper := PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases
	PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases = DEFAULT_PFX_PASSWORD_LEN, DEFAULT_PFX_PASSWORD_NUMBER_COUNT, DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT, DEFAULT_PFX_PASSWORD_UPPER_COUNT
	t.Cleanup(func() {
		PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases = oldLen, oldDigits, oldSpecial, oldUpper
	})
}

// certResourceState is the prior state of a keyfactor_certificate resource for certificate 7 (the one the
// fake Command serves): format is certificate_format as written ("" for unset), and keyPassword and
// enrollmentPassword are the stored passwords ("" for null).
func certResourceState(format, keyPassword, enrollmentPassword string) CommandCertificate {
	nullStr := types.String{Null: true}
	nullList := types.List{Null: true, ElemType: types.StringType}
	optional := func(v string) types.String {
		if v == "" {
			return nullStr
		}
		return types.String{Value: v}
	}
	return CommandCertificate{
		TfId:                types.String{Value: "7"},
		ID:                  types.String{Value: "7"},
		CSR:                 nullStr,
		FriendlyName:        nullStr,
		UseCNAsFriendlyName: types.Bool{Null: true},
		CommonName:          types.String{Value: "lookup.example.com"},
		Locality:            nullStr, State: nullStr, Country: nullStr, Organization: nullStr, OrganizationalUnit: nullStr,
		DNSSANs: nullList, IPSANs: nullList, URISANs: nullList,
		SerialNumber: nullStr, IssuerDN: nullStr, Thumbprint: nullStr,
		PEM: nullStr, PEMCACert: nullStr, PEMChain: nullStr, PFX: nullStr, JKS: nullStr, Zip: nullStr,
		PrivateKey:           nullStr,
		KeyPassword:          optional(keyPassword),
		EnrollmentPassword:   optional(enrollmentPassword),
		CertificateAuthority: nullStr, CertificateTemplate: nullStr,
		RequestId:         types.Int64{Null: true},
		CertificateId:     types.Int64{Value: 7},
		Metadata:          types.Map{Null: true, ElemType: types.StringType},
		CollectionId:      types.Int64{Value: 0},
		ExpiryWarningDays: types.Int64{Null: true},
		IsExpired:         types.Bool{Value: false}, IsRevoked: types.Bool{Value: false}, IsPendingRevocation: types.Bool{Value: false},
		CertificateFormat: optional(format),
		OwnerRoleName:     nullStr, EnrollmentPattern: nullStr,
		NotBefore: nullStr, NotAfter: nullStr, RevocationEffDate: nullStr,
		RevokeOnDestroy: types.Bool{Null: true},
		KeyType:         nullStr, KeySize: types.Int64{Null: true}, Curve: nullStr,
	}
}

// readResource runs the certificate resource's Read against the fake Command with the given prior state and
// returns the response and the refreshed state.
func (f *fakeCertLookupCommand) readResource(t *testing.T, prior CommandCertificate) (*tfsdk.ReadResourceResponse, CommandCertificate) {
	t.Helper()
	useDefaultPFXPasswordPolicy(t)

	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	req := tfsdk.ReadResourceRequest{State: stateWith(t, schema, prior)}
	resp := &tfsdk.ReadResourceResponse{State: stateWith(t, schema, prior)}
	res := resourceCommandCertificate{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	require.NotPanics(t, func() { res.Read(ctx, req, resp) })

	var out CommandCertificate
	if !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &out).HasError())
	}
	return resp, out
}

// The configured certificate_format is kept as written (a rewritten value would be a diff against the config),
// but the refresh must treat it case-insensitively, as the data source, the plan modifiers and Update do:
// "pfx" used to refresh as PEM and leave pfx, jks and zip null, because only the upper-case values matched.
func TestUnitCertificateResourceRead_FormatIsCaseInsensitive(t *testing.T) {
	const password = "My-Own-Passw0rd!"

	type populated struct{ pem, pfx, jks, zip bool }
	cases := []struct {
		format string
		want   populated
	}{
		{"PFX", populated{pfx: true}},
		{"pfx", populated{pfx: true}},
		{"Pfx", populated{pfx: true}},
		{"JKS", populated{jks: true}},
		{"jks", populated{jks: true}},
		{"ZIP", populated{zip: true}},
		{"zip", populated{zip: true}},
		{"PEM", populated{pem: true}},
		{"pem", populated{pem: true}},
		{"STORE", populated{pem: true}},
		{"store", populated{pem: true}},
		{"", populated{pem: true}}, // not set
	}
	for _, tc := range cases {
		name := tc.format
		if name == "" {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, out := f.readResource(t, certResourceState(tc.format, password, password))

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, tc.want, populated{
				pem: isSet(out.PEM),
				pfx: isSet(out.PFX),
				jks: isSet(out.JKS),
				zip: isSet(out.Zip),
			}, "which of certificate_pem, pfx, jks and zip are populated for certificate_format %q", tc.format)

			if tc.format == "" {
				assert.True(t, out.CertificateFormat.Null, "an unset certificate_format stays unset")
			} else {
				assert.Equal(t, tc.format, out.CertificateFormat.Value, "the configured value is stored as written")
			}
			if strings.ToUpper(tc.format) == "PFX" {
				assert.Equal(t, "PFX", f.formatAsked, "Command is asked for the upper-case format")
			}
		})
	}
}
