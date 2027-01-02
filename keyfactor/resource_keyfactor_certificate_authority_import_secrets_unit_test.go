package keyfactor

// Regression tests for the write-only secrets of keyfactor_certificate_authority after an import.
//
// explicit_password, auth_certificate, auth_certificate_password and client_secret are write-only: Command
// never returns them. ImportState built its state from caResponseToState, which leaves them unset, and an
// unset types.String is the KNOWN empty string "", not null. The state of an imported CA therefore held "" for
// all four, and a configuration that does not declare them (null) planned `"" -> null` on every one of them:
// the first plan after every import was an in-place update, and so was the first apply, which also turns
// every Computed attribute that the server left null into "(known after apply)" and (before the schedule fix)
// sent a PUT that dropped whatever the plan could not carry. A CA created by Terraform without these
// attributes holds null, so import now does too.
//
// A configuration that declares one of them still plans an update after an import: the value cannot be read
// back, so it has to be sent. That is the nature of a write-only attribute and is not changed.

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var caWriteOnlySecrets = []string{"explicit_password", "auth_certificate", "auth_certificate_password", "client_secret"}

func TestUnitCAImportLeavesTheWriteOnlySecretsNull(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)

	imported, diags := h.importState("7")
	require.Empty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityError))
	refreshed := h.imported("7")

	for name, st := range map[string]tftypes.Value{"ImportState": imported, "ImportState followed by Read": refreshed} {
		for _, attr := range caWriteOnlySecrets {
			v := h.attrs(st)[attr]
			assert.True(t, v.IsKnown() && v.IsNull(), "%s: %s must be null (it cannot be read back, and a configuration that omits it is null), got %s", name, attr, v)
		}
	}
}

// The case that made the first plan after every import an update.
func TestUnitCAFirstPlanAfterImportIsEmptyWhenNoSecretIsDeclared(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	prior := h.imported("7")

	planned := h.plan(prior, h.config(minimalCAConfig(0)))

	if !planned.Equal(prior) {
		diffs, err := planned.Diff(prior)
		require.NoError(t, err)
		var names []string
		for _, d := range diffs {
			names = append(names, d.Path.String())
		}
		t.Fatalf("a configuration that declares no write-only attribute must plan no change right after an import; the plan changes %v", names)
	}
}

// A declared secret cannot be read back, so it is still sent: the plan is an update, and only because of it.
func TestUnitCAFirstPlanAfterImportUpdatesWhenClientSecretIsDeclared(t *testing.T) {
	fake := newFakeCommandCA(t)
	// An OAuth CA: client_secret is only sent next to the OAuth settings it belongs with (see clearAuthVariant).
	fake.base["TokenURL"], fake.base["ClientId"] = "https://idp.example.com/token", "client"
	h := newCAProtocol(t, fake)
	prior := h.imported("7")
	cfg := minimalCAConfig(0)
	cfg.TokenURL, cfg.ClientID = types.String{Value: "https://idp.example.com/token"}, types.String{Value: "client"}
	cfg.ClientSecret = types.String{Value: "s3cr3t"}

	planned, applied, diags := h.update(prior, h.config(cfg))

	require.False(t, planned.Equal(prior), "a declared client_secret plans an update")
	pa, ra := h.attrs(planned), h.attrs(prior)
	assert.Equal(t, "s3cr3t", asString(t, pa["client_secret"]))
	assert.True(t, ra["client_secret"].IsNull())
	for _, attr := range []string{"explicit_password", "auth_certificate", "auth_certificate_password"} {
		assert.True(t, pa[attr].IsNull() && ra[attr].IsNull(), "%s is not declared and stays null", attr)
	}
	requireNoErrors(t, diags)
	requireAppliedMatchesPlan(t, h, planned, applied)
	puts := fake.putBodies()
	require.Len(t, puts, 1)
	require.Contains(t, string(puts[0].body["ClientSecret"]), "s3cr3t", "the declared secret is sent")
	assert.Equal(t, "s3cr3t", asString(t, h.attrs(applied)["client_secret"]), "and kept in state")
}

// A state written by an earlier version holds "" for the four. One apply stores the plan's null; the plan
// after it is empty. (No state upgrade is needed.)
func TestUnitCAStateImportedByAnEarlierVersionConvergesAfterOneApply(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	m := h.model(h.imported("7"))
	m.ExplicitPassword, m.AuthCertificate = types.String{Value: ""}, types.String{Value: ""}
	m.AuthCertificatePassword, m.ClientSecret = types.String{Value: ""}, types.String{Value: ""}
	old := h.value(m)
	cfg := h.config(minimalCAConfig(0))

	planned, applied, diags := h.update(old, cfg)

	requireNoErrors(t, diags)
	requireAppliedMatchesPlan(t, h, planned, applied)
	for _, attr := range caWriteOnlySecrets {
		assert.True(t, h.attrs(applied)[attr].IsNull(), "%s is null after the apply", attr)
	}
	assert.True(t, h.plan(applied, cfg).Equal(applied), "and the next plan is empty")
}
