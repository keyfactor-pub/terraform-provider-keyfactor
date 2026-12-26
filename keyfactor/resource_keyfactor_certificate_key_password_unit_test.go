package keyfactor

import (
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	oldKeystorePassword = "Old-Keystore-Passw0rd!"
	newKeystorePassword = "New-Keystore-Passw0rd!"
)

// pfxProtectedBy is a PFX of the fake Command's certificate protected by password, as it would be stored in
// the state after the keystore was recovered with that password.
func (f *fakeCertLookupCommand) pfxProtectedBy(t *testing.T, password string) types.String {
	t.Helper()
	der, err := pkcs12.Encode(rand.Reader, f.key, f.cert, nil, password)
	require.NoError(t, err)
	return types.String{Value: base64.StdEncoding.EncodeToString(der)}
}

// keystoreState is the state of a certificate whose pfx is protected by enrollmentPassword, with key_password
// as given ("" for unset).
func (f *fakeCertLookupCommand) keystoreState(t *testing.T, format, keyPassword, enrollmentPassword string) CommandCertificate {
	t.Helper()
	st := certResourceState(format, keyPassword, enrollmentPassword)
	if effectiveCertificateFormat(format) == "PFX" && enrollmentPassword != "" {
		st.PFX = f.pfxProtectedBy(t, enrollmentPassword)
	}
	return st
}

// A refresh recovers the keystore with key_password when it is set, so enrollment_password has to follow it:
// it kept the password from enrollment, and after an in-place key_password change the refreshed pfx no longer
// opened with the reported enrollment_password.
func TestUnitCertificateResourceRead_KeyPasswordChangeKeepsKeystoreOpenable(t *testing.T) {
	t.Run("pfx", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", newKeystorePassword, oldKeystorePassword)
		resp, out := f.readResource(t, prior)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, newKeystorePassword, f.password, "the keystore is recovered with key_password")
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value, "enrollment_password is the password the keystore was recovered with")
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value), "the refreshed pfx opens with the reported enrollment_password")
	})

	for _, format := range []string{"JKS", "ZIP"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, out := f.readResource(t, certResourceState(format, newKeystorePassword, oldKeystorePassword))

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, format, f.formatAsked)
			assert.Equal(t, newKeystorePassword, f.password)
			assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
			if format == "JKS" {
				assert.True(t, isSet(out.JKS))
			} else {
				assert.True(t, isSet(out.Zip))
			}
		})
	}

	// Nothing is protected by the password for PEM, so enrollment_password is left as it is.
	t.Run("pem leaves enrollment_password alone", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.readResource(t, certResourceState("PEM", newKeystorePassword, oldKeystorePassword))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, oldKeystorePassword, out.EnrollmentPassword.Value)
	})
}

// planKeystoreAttributes plans the attributes Update can change when the keystore is refreshed
// (enrollment_password, pfx, jks and zip) the way the framework does for a change from prior to desired: each
// starts Unknown (a computed attribute of a resource that has a diff) and goes through the schema's plan
// modifiers. It returns the plan Update is given.
func planKeystoreAttributes(t *testing.T, prior, desired CommandCertificate) CommandCertificate {
	t.Helper()
	schema, d := resourceCommandCertificateType{}.GetSchema(t.Context())
	require.False(t, d.HasError(), "%v", d)

	// What the configuration says: computed attributes are not configured.
	config := desired
	config.EnrollmentPassword, config.PFX, config.JKS, config.Zip = types.String{Null: true}, types.String{Null: true}, types.String{Null: true}, types.String{Null: true}

	// What the framework proposes before the modifiers run: everything computed carries over from the state,
	// except the attributes the modifiers are exercised on, which are Unknown.
	proposed := desired
	proposed.PFX, proposed.JKS, proposed.Zip = prior.PFX, prior.JKS, prior.Zip
	proposed.EnrollmentPassword = prior.EnrollmentPassword
	proposed.PrivateKey = prior.PrivateKey
	unknown := proposed
	unknown.EnrollmentPassword, unknown.PFX, unknown.JKS, unknown.Zip = types.String{Unknown: true}, types.String{Unknown: true}, types.String{Unknown: true}, types.String{Unknown: true}

	plan := proposed
	for name, dst := range map[string]*types.String{
		"enrollment_password": &plan.EnrollmentPassword,
		"pfx":                 &plan.PFX,
		"jks":                 &plan.JKS,
		"zip":                 &plan.Zip,
	} {
		got, ok := planAttribute(t, schema, name, config, unknown, prior).(types.String)
		require.True(t, ok, name)
		*dst = got
	}
	return plan
}

// assertAppliedMatchesPlan is Terraform's post-apply check: a value that was planned as known has to be the
// one Update returns ("Provider produced inconsistent result after apply").
func assertAppliedMatchesPlan(t *testing.T, name string, planned, applied attr.Value) {
	t.Helper()
	if planned.IsUnknown() {
		return
	}
	assert.True(t, planned.Equal(applied), "%s was planned as %v but applied as %v: Provider produced inconsistent result after apply", name, planned, applied)
}

func assertKeystoreAttributesConsistent(t *testing.T, plan, out CommandCertificate) {
	t.Helper()
	assertAppliedMatchesPlan(t, "enrollment_password", plan.EnrollmentPassword, out.EnrollmentPassword)
	assertAppliedMatchesPlan(t, "pfx", plan.PFX, out.PFX)
	assertAppliedMatchesPlan(t, "jks", plan.JKS, out.JKS)
	assertAppliedMatchesPlan(t, "zip", plan.Zip, out.Zip)
	assertAppliedMatchesPlan(t, "key_password", plan.KeyPassword, out.KeyPassword)
}

// key_password changes in place. Update used to leave the pfx and enrollment_password alone, so the first
// refresh afterwards recovered the keystore with the new key_password and the reported enrollment_password no
// longer opened it. Update now recovers the keystore with the new password and reports it as
// enrollment_password, and the plan leaves both unknown so that is a valid result.
func TestUnitCertificateResourceUpdate_KeyPasswordChangeRefreshesKeystore(t *testing.T) {
	t.Run("key_password changed", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", oldKeystorePassword, oldKeystorePassword)
		desired := prior
		desired.KeyPassword = types.String{Value: newKeystorePassword}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.True(t, plan.EnrollmentPassword.Unknown, "enrollment_password is planned as known after apply")
		assert.True(t, plan.PFX.Unknown, "pfx is planned as known after apply")

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, 1, f.recoveries)
		assert.Equal(t, newKeystorePassword, f.password, "the keystore is recovered with the new key_password")
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
		assert.Equal(t, newKeystorePassword, out.KeyPassword.Value)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value), "the stored pfx opens with the reported enrollment_password")
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	t.Run("key_password set for the first time", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", "", oldKeystorePassword) // enrolled with a generated password
		desired := prior
		desired.KeyPassword = types.String{Value: newKeystorePassword}
		plan := planKeystoreAttributes(t, prior, desired)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	// Removing key_password keeps recovering with the stored enrollment_password, which is the password that
	// protects the stored keystore: nothing to refresh, and nothing planned as unknown.
	t.Run("key_password removed", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", newKeystorePassword, newKeystorePassword)
		desired := prior
		desired.KeyPassword = types.String{Null: true}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.False(t, plan.EnrollmentPassword.Unknown, "enrollment_password does not change")
		assert.False(t, plan.PFX.Unknown, "pfx does not change")

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Zero(t, f.recoveries, "nothing is recovered")
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	// key_password is the same as the reported enrollment_password: nothing changes, so nothing is recovered.
	t.Run("unrelated change", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", newKeystorePassword, newKeystorePassword)
		desired := prior
		desired.FriendlyName = types.String{Value: "renamed"}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.False(t, plan.EnrollmentPassword.Unknown)
		assert.False(t, plan.PFX.Unknown)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Zero(t, f.recoveries)
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	// For PEM the password protects nothing that is stored, so a key_password change leaves everything alone.
	t.Run("pem", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := certResourceState("PEM", oldKeystorePassword, oldKeystorePassword)
		desired := prior
		desired.KeyPassword = types.String{Value: newKeystorePassword}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.False(t, plan.EnrollmentPassword.Unknown)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Zero(t, f.recoveries)
		assert.Equal(t, oldKeystorePassword, out.EnrollmentPassword.Value)
		assertKeystoreAttributesConsistent(t, plan, out)
	})
}

// A format change recovers the new keystore with key_password when it is set, so enrollment_password has to
// become that password, and the plan has to leave it unknown for that to be a valid result.
func TestUnitCertificateResourceUpdate_FormatChangeReportsTheKeystorePassword(t *testing.T) {
	t.Run("key_password differs from enrollment_password", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PEM", newKeystorePassword, oldKeystorePassword)
		desired := prior
		desired.CertificateFormat = types.String{Value: "PFX"}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.True(t, plan.EnrollmentPassword.Unknown)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, newKeystorePassword, f.password)
		assert.Equal(t, newKeystorePassword, out.EnrollmentPassword.Value)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value), "the new pfx opens with the reported enrollment_password")
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	t.Run("only enrollment_password is stored", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := certResourceState("PEM", "", oldKeystorePassword)
		desired := prior
		desired.CertificateFormat = types.String{Value: "PFX"}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.False(t, plan.EnrollmentPassword.Unknown, "it keeps protecting the keystore")

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, oldKeystorePassword, f.password)
		assert.Equal(t, oldKeystorePassword, out.EnrollmentPassword.Value)
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	// No password is stored (a certificate imported without a recovered key): the recovery generates one,
	// and it has to be reported, since nothing else could open the keystore that was just stored.
	t.Run("no password is stored", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := certResourceState("PEM", "", "")
		desired := prior
		desired.CertificateFormat = types.String{Value: "PFX"}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.True(t, plan.EnrollmentPassword.Unknown)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NotEmpty(t, f.password)
		assert.Equal(t, f.password, out.EnrollmentPassword.Value, "enrollment_password is the password the keystore was recovered with")
		assert.True(t, opensWith(t, out.PFX, out.EnrollmentPassword.Value))
		assertKeystoreAttributesConsistent(t, plan, out)
	})

	// A format that is not a keystore stores nothing that password protects.
	t.Run("to pem", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		prior := f.keystoreState(t, "PFX", newKeystorePassword, oldKeystorePassword)
		desired := prior
		desired.CertificateFormat = types.String{Value: "PEM"}
		plan := planKeystoreAttributes(t, prior, desired)

		assert.False(t, plan.EnrollmentPassword.Unknown)

		resp, out := f.updateResource(t, prior, plan)

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, oldKeystorePassword, out.EnrollmentPassword.Value)
		assertKeystoreAttributesConsistent(t, plan, out)
	})
}

// The helper that decides whether the keystore password changes is the single place the plan modifiers and
// Update agree on.
func TestUnitKeystorePasswordWillChange(t *testing.T) {
	str := func(v string) types.String {
		if v == "" {
			return types.String{Null: true}
		}
		return types.String{Value: v}
	}
	cases := []struct {
		name                    string
		planFormat, stateFormat string
		keyPassword, enrollment types.String
		want                    bool
	}{
		{"key_password differs", "PFX", "PFX", str("new"), str("old"), true},
		{"key_password same", "PFX", "PFX", str("same"), str("same"), false},
		{"key_password removed", "PFX", "PFX", str(""), str("old"), false},
		{"key_password set, nothing stored", "PFX", "PFX", str("new"), str(""), true},
		{"key_password unknown", "JKS", "JKS", types.String{Unknown: true}, str("old"), true},
		{"nothing set or stored, format unchanged", "PFX", "PFX", str(""), str(""), false},
		{"nothing set or stored, format changed", "PFX", "PEM", str(""), str(""), true},
		{"format changed, only enrollment_password", "ZIP", "PEM", str(""), str("old"), false},
		{"format changed, key_password differs", "PFX", "PEM", str("new"), str("old"), true},
		{"pem never protected", "PEM", "PFX", str("new"), str("old"), false},
		{"store is pem", "STORE", "PFX", str("new"), str("old"), false},
		{"unset format is pem", "", "PFX", str("new"), str("old"), false},
		{"lower case format", "pfx", "pfx", str("new"), str("old"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, keystorePasswordWillChange(tc.planFormat, tc.stateFormat, tc.keyPassword, tc.enrollment))
		})
	}
}
