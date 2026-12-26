package keyfactor

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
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

// updateResource runs the certificate resource's Update against the fake Command, moving from the prior
// state to plan, and returns the response and the resulting state.
func (f *fakeCertLookupCommand) updateResource(t *testing.T, prior, plan CommandCertificate) (*tfsdk.UpdateResourceResponse, CommandCertificate) {
	t.Helper()
	useDefaultPFXPasswordPolicy(t)

	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	req := tfsdk.UpdateResourceRequest{Plan: tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}, State: stateWith(t, schema, prior)}
	resp := &tfsdk.UpdateResourceResponse{State: stateWith(t, schema, prior)}
	res := resourceCommandCertificate{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	require.NotPanics(t, func() { res.Update(ctx, req, resp) })

	var out CommandCertificate
	if !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &out).HasError())
	}
	return resp, out
}

// opensWith reports whether the base64 PKCS#12 keystore opens with password.
func opensWith(t *testing.T, keystore types.String, password string) bool {
	t.Helper()
	require.True(t, isSet(keystore), "the keystore must be populated")
	der, err := base64.StdEncoding.DecodeString(keystore.Value)
	require.NoError(t, err)
	_, cert, err := pkcs12.Decode(der, password)
	return err == nil && cert != nil
}

// A refresh recovers the stored keystore, and the password it protects it with has to be the one reported as
// enrollment_password. When key_password is not set the recovery used to generate a fresh random password
// while enrollment_password kept the one from enrollment, so the refreshed pfx no longer opened with it.
func TestUnitCertificateResourceRead_KeystoreOpensWithEnrollmentPassword(t *testing.T) {
	const enrollmentPassword = "Prior-Enroll-Passw0rd!"

	t.Run("key_password unset uses the stored enrollment_password", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.readResource(t, certResourceState("PFX", "", enrollmentPassword))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, enrollmentPassword, f.password, "the keystore is recovered with the stored enrollment_password")
		assert.Equal(t, enrollmentPassword, out.EnrollmentPassword.Value, "enrollment_password is unchanged")
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value), "the refreshed pfx opens with the reported enrollment_password")
	})

	t.Run("key_password set is used", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.readResource(t, certResourceState("PFX", "My-Own-Passw0rd!", "My-Own-Passw0rd!"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, "My-Own-Passw0rd!", f.password)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
	})

	// No password is stored (for example after an import that could not recover the key): the recovery
	// generates one, and it is reported as enrollment_password, since otherwise nothing could open the
	// keystore that was just stored.
	t.Run("no stored password: the generated one is reported", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.readResource(t, certResourceState("PFX", "", ""))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NotEmpty(t, f.password)
		assert.Equal(t, f.password, out.EnrollmentPassword.Value, "enrollment_password is the password the keystore was recovered with")
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
	})

	// For PEM nothing is protected by the recovery password, so no enrollment_password is invented.
	t.Run("no stored password with PEM leaves enrollment_password null", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.readResource(t, certResourceState("PEM", "", ""))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.EnrollmentPassword.Null, "enrollment_password stays null")
		assert.True(t, isSet(out.PEM))
	})
}

// Update re-downloads the certificate when certificate_format changes. It has to recover the new keystore with
// the stored enrollment_password when key_password is not set, for the same reason as Read: Update leaves
// enrollment_password as it is.
func TestUnitCertificateResourceUpdate_FormatChangeKeystoreOpensWithEnrollmentPassword(t *testing.T) {
	const enrollmentPassword = "Prior-Enroll-Passw0rd!"

	for _, newFormat := range []string{"PFX", "pfx"} {
		t.Run(newFormat, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			prior := certResourceState("PEM", "", enrollmentPassword)
			plan := certResourceState(newFormat, "", enrollmentPassword)

			resp, out := f.updateResource(t, prior, plan)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, enrollmentPassword, f.password, "the keystore is recovered with the stored enrollment_password")
			assert.Equal(t, "PFX", f.formatAsked)
			assert.Equal(t, enrollmentPassword, out.EnrollmentPassword.Value, "enrollment_password is unchanged")
			assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value), "the new pfx opens with enrollment_password")
			assert.Equal(t, newFormat, out.CertificateFormat.Value, "certificate_format is stored as written")
		})
	}

	// A format that only differs in case is not a change: nothing is recovered.
	t.Run("case-only change does not recover", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := certResourceState("PFX", "", enrollmentPassword)
		plan := certResourceState("pfx", "", enrollmentPassword)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Zero(t, f.recoveries, "no recovery for a case-only change")
		assert.Equal(t, "pfx", out.CertificateFormat.Value)
	})
}

// DER is accepted as a CSR enrollment format but nothing produces it: the certificate attributes are PEM
// whatever the value. The description listed it as a valid CSR option, with no hint that it has no effect.
func TestUnitCertificateResource_CertificateFormatDescriptionSaysDERIsNotImplemented(t *testing.T) {
	schema, d := resourceCommandCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError(), "%v", d)

	desc := schema.Attributes["certificate_format"].Description
	assert.Contains(t, desc, "`PEM` and `DER`", "DER is still accepted")
	assert.Contains(t, desc, "`DER` is not implemented")
	assert.Contains(t, desc, "returned in PEM")
	assert.NotContains(t, desc, "Valid CSR enrollment options are")
	assert.True(t, stringContains(VALID_CSR_CERTIFICATE_FORMATS, "DER"), "the validation still accepts DER")
}
