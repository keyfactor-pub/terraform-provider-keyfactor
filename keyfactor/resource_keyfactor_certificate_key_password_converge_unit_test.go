package keyfactor

// Regression tests: a key_password change on a PFX certificate whose private key Command cannot recover (key
// retention off, no Recover permission, a CSR-enrolled certificate) has to converge.
//
// The plan left enrollment_password and pfx unknown whenever the configured key_password differed from the
// stored enrollment_password, and Update tried to recover the keystore with it. When that failed, Update kept
// the old enrollment_password (the stored pfx still opens only with it) but stored the new key_password, so
// every later plan showed the same in-place update again, forever. A key_password the state already holds is
// now not a change: the keystore is not recovered again on the next plan, and the refresh keeps trying with
// key_password, so the pair still converges when the key becomes recoverable.

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitCertificateResourceUpdate_KeyPasswordChangeConvergesWhenKeyIsNotRecoverable(t *testing.T) {
	for name, priorKeyPassword := range map[string]string{
		"key_password changed":                oldKeystorePassword,
		"key_password set for the first time": "", // enrolled with a generated password
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			f.noPrivateKey = true // Command cannot recover the private key
			prior := f.keystoreState(t, "PFX", priorKeyPassword, oldKeystorePassword)
			desired := prior
			desired.KeyPassword = types.String{Value: newKeystorePassword}

			// First apply: the keystore is recovered with the new key_password, which fails.
			plan := planKeystoreAttributes(t, prior, desired)
			require.True(t, plan.EnrollmentPassword.Unknown, "the first plan tries to re-protect the keystore")
			resp, applied := f.updateResource(t, prior, plan)
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Contains(t, warningSummaries(resp.Diagnostics), "Certificate keystore not refreshed")
			assert.Equal(t, 1, f.recoveries)
			assert.Equal(t, newKeystorePassword, applied.KeyPassword.Value)
			assert.Equal(t, oldKeystorePassword, applied.EnrollmentPassword.Value, "the stored pfx still opens only with the old password")
			assert.True(t, opensWith(t, applied.PFX, applied.EnrollmentPassword.Value))
			assertKeystoreAttributesConsistent(t, plan, applied)

			// Refresh: still nothing to recover, so enrollment_password is left as it is. (Read stores no pfx it
			// could not recover; that is unchanged here.)
			readResp, refreshed := f.readResource(t, applied)
			require.False(t, readResp.Diagnostics.HasError(), "%v", readResp.Diagnostics)
			assert.Equal(t, oldKeystorePassword, refreshed.EnrollmentPassword.Value)
			assert.Equal(t, newKeystorePassword, refreshed.KeyPassword.Value)

			// Second plan with the same configuration: nothing left to do. It used to plan enrollment_password
			// and pfx as unknown again, an in-place update on every plan.
			// (The configuration is the refreshed state: key_password is the new one, nothing else changes.)
			plan2 := planKeystoreAttributes(t, refreshed, refreshed)
			assert.False(t, plan2.EnrollmentPassword.Unknown, "enrollment_password is not planned to change again")
			assert.False(t, plan2.PFX.Unknown, "pfx is not planned to change again")

			// And an unrelated change does not try again either.
			unrelated := refreshed
			unrelated.FriendlyName = types.String{Value: "renamed"}
			plan3 := planKeystoreAttributes(t, refreshed, unrelated)
			assert.False(t, plan3.EnrollmentPassword.Unknown)
			before := f.recoveries
			resp2, applied2 := f.updateResource(t, refreshed, plan3)
			require.False(t, resp2.Diagnostics.HasError(), "%v", resp2.Diagnostics)
			assert.Equal(t, before, f.recoveries, "Update does not recover the keystore again")
			assert.NotContains(t, warningSummaries(resp2.Diagnostics), "Certificate keystore not refreshed")
			assertKeystoreAttributesConsistent(t, plan3, applied2)
		})
	}
}

// The re-protection still happens once the key can be recovered: the refresh recovers with key_password and
// reports it as enrollment_password, so the stored keystore and enrollment_password become the new pair.
func TestUnitCertificateResourceRead_KeyPasswordConvergesOnceKeyIsRecoverable(t *testing.T) {
	f := newFakeCertLookupCommand(t)
	f.noPrivateKey = true
	prior := f.keystoreState(t, "PFX", oldKeystorePassword, oldKeystorePassword)
	desired := prior
	desired.KeyPassword = types.String{Value: newKeystorePassword}
	_, applied := f.updateResource(t, prior, planKeystoreAttributes(t, prior, desired))
	require.Equal(t, oldKeystorePassword, applied.EnrollmentPassword.Value)

	f.noPrivateKey = false // e.g. the Recover permission was granted
	resp, refreshed := f.readResource(t, applied)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, newKeystorePassword, f.password, "the refresh recovers with key_password")
	assert.Equal(t, newKeystorePassword, refreshed.EnrollmentPassword.Value)
	assert.True(t, opensWith(t, refreshed.PFX, refreshed.EnrollmentPassword.Value))

	plan := planKeystoreAttributes(t, refreshed, desired)
	assert.False(t, plan.EnrollmentPassword.Unknown)
	assert.False(t, plan.PFX.Unknown)
}

// keystoreWillBeReprotected is keystorePasswordWillChange, except that a key_password the state already holds
// is not a change while the format stays the same.
func TestUnitKeystoreWillBeReprotected(t *testing.T) {
	str := func(v string) types.String {
		if v == "" {
			return types.String{Null: true}
		}
		return types.String{Value: v}
	}
	unknown := types.String{Unknown: true}
	cases := []struct {
		name                                string
		planFormat, stateFormat             string
		keyPassword, stateKeyPw, enrollment types.String
		want                                bool
	}{
		{"key_password changed", "PFX", "PFX", str("new"), str("old"), str("old"), true},
		{"key_password set for the first time", "PFX", "PFX", str("new"), str(""), str("gen"), true},
		{"key_password already in state, keystore not recovered", "PFX", "PFX", str("new"), str("new"), str("old"), false},
		{"key_password already in state, jks", "JKS", "JKS", str("new"), str("new"), str("old"), false},
		{"key_password already in state, zip, lower case", "zip", "ZIP", str("new"), str("new"), str("old"), false},
		{"key_password changed again after a failed recovery", "PFX", "PFX", str("newer"), str("new"), str("old"), true},
		{"key_password changed back to the enrollment_password", "PFX", "PFX", str("old"), str("new"), str("old"), false},
		{"key_password unknown", "PFX", "PFX", unknown, str("new"), str("old"), true},
		{"key_password in state unknown", "PFX", "PFX", str("new"), unknown, str("old"), true},
		{"key_password same and matching", "PFX", "PFX", str("same"), str("same"), str("same"), false},
		{"key_password removed", "PFX", "PFX", str(""), str("old"), str("old"), false},
		{"format changed, key_password already in state", "PFX", "PEM", str("new"), str("new"), str("old"), true},
		{"format changed, nothing stored", "PFX", "PEM", str(""), str(""), str(""), true},
		{"pem never protected", "PEM", "PEM", str("new"), str("old"), str("old"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, keystoreWillBeReprotected(tc.planFormat, tc.stateFormat, tc.keyPassword, tc.stateKeyPw, tc.enrollment))
		})
	}
}
