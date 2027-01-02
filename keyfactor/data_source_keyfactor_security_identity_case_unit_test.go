package keyfactor

// Regression test for the keyfactor_identity data source matching account names
// without regard to case. See resource_keyfactor_security_identity_case_unit_test.go
// for why: account names are case-insensitive, the resource's role helpers
// already treat them so, and the data source (which now fails when no identity
// matches) compared them exactly.
//
// account_name is a Required input of the data source, so the result keeps the
// value the configuration gave instead of echoing Command's casing back: a
// configured value is not rewritten by a read.

import (
	"context"
	"strings"
	"testing"
)

// The data source finds an identity that Command lists with different casing,
// and reports account_name as configured.
func TestUnitSecurityIdentityDataSource_DifferentCaseFindsIdentityAndKeepsConfiguredAccountName(t *testing.T) {
	for name, listed := range caseVariants() {
		t.Run("listed "+name, func(t *testing.T) {
			resp := readIdentityDataSource(t, identitiesListHandler([]map[string]interface{}{identityNamed(listed)}))

			if resp.Diagnostics.HasError() {
				t.Fatalf("reading an identity Command lists as %q must not error, got: %+v", listed, resp.Diagnostics)
			}
			var got SecurityIdentity
			if d := resp.State.Get(context.Background(), &got); d.HasError() {
				t.Fatalf("reading back state: %+v", d)
			}
			if got.ID.Value != 42 || got.IdentityType.Value != "User" || !got.Valid.Value {
				t.Errorf("state = %+v, want id 42, identity_type User, valid true", got)
			}
			if got.AccountName.Value != testIdentityAccountName {
				t.Errorf("account_name = %q, want %q as configured, not Command's %q", got.AccountName.Value, testIdentityAccountName, listed)
			}
		})
	}
}

// A name that differs by more than case is still not found.
func TestUnitSecurityIdentityDataSource_DifferentNameIsStillNotFoundWithCaseInsensitiveMatching(t *testing.T) {
	resp := readIdentityDataSource(t, identitiesListHandler([]map[string]interface{}{
		identityNamed(strings.ToUpper(testIdentityAccountName) + "-2"),
	}))

	if !hasAttributeError(resp.Diagnostics, "Security identity not found.") {
		t.Errorf("diagnostics = %+v, want the %q error", resp.Diagnostics, "Security identity not found.")
	}
}
