package keyfactor

// Regression tests for keyfactor_identity matching account names without regard
// to case in Read and ImportState.
//
// Active Directory account names are case-insensitive, and the rest of this
// resource already treats them so (setIdentityRole and removeIdentityFromRole
// compare them case-insensitively). Read and ImportState compared them exactly.
// Once Read began removing the resource from state when no identity matched, an
// identity that Command lists with different casing than the configured
// account_name (DOMAIN\User against domain\user) would have read as gone and
// been planned for recreation on every refresh.
//
// Read now matches with strings.EqualFold, and when the match differs from the
// state only in case it keeps the account_name already in state instead of
// rewriting it to Command's casing: account_name is Required and replaces the
// resource when it changes, so rewriting it would plan a replacement against
// the configuration. ImportState does the same with the ID it was given.
//
// The tests run against an in-process handler (see
// test_helpers_inprocess_test.go): no listener, no network.

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// identityNamed is a listed identity (id 42, no roles) with the given account
// name, as Command spells it.
func identityNamed(accountName string) map[string]interface{} {
	return map[string]interface{}{
		"Id":           42,
		"AccountName":  accountName,
		"IdentityType": "User",
		"Valid":        true,
		"Roles":        []map[string]interface{}{},
	}
}

// caseVariants are the spellings Command might list testIdentityAccountName
// under, which is the spelling the configuration and state use.
func caseVariants() map[string]string {
	return map[string]string{
		"upper": strings.ToUpper(testIdentityAccountName),
		"lower": strings.ToLower(testIdentityAccountName),
	}
}

// identityPriorStateWithRoles is identityPriorState with the given roles.
func identityPriorStateWithRoles(t *testing.T, ctx context.Context, roles []string) tfsdk.State {
	t.Helper()
	schema, d := resourceSecurityIdentityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	elems := make([]attr.Value, 0, len(roles))
	for _, r := range roles {
		elems = append(elems, types.String{Value: r})
	}
	st := tfsdk.State{Schema: schema}
	prior := SecurityIdentity{
		ID:           types.Int64{Value: 42},
		AccountName:  types.String{Value: testIdentityAccountName},
		IdentityType: types.String{Value: "User"},
		Valid:        types.Bool{Value: true},
		Roles:        types.List{ElemType: types.StringType, Elems: elems},
	}
	if d := st.Set(ctx, &prior); d.HasError() {
		t.Fatalf("test setup: state.Set returned diagnostics: %+v", d)
	}
	return st
}

// An identity that Command lists with different casing is still found: it stays
// in state, and account_name keeps the casing already in state. Before the fix
// the exact comparison missed it and Read removed it from state.
func TestUnitSecurityIdentityRead_DifferentCaseStaysInStateWithItsAccountName(t *testing.T) {
	for name, listed := range caseVariants() {
		t.Run("listed "+name, func(t *testing.T) {
			resp := readIdentityResource(t, identitiesListHandler([]map[string]interface{}{identityNamed(listed)}))

			if resp.Diagnostics.HasError() {
				t.Fatalf("Read must not error, got: %+v", resp.Diagnostics)
			}
			if resp.State.Raw.IsNull() {
				t.Fatalf("Read removed an identity that Command lists as %q from state; account names match without regard to case", listed)
			}
			var got SecurityIdentity
			if d := resp.State.Get(context.Background(), &got); d.HasError() {
				t.Fatalf("reading back state: %+v", d)
			}
			if got.AccountName.Value != testIdentityAccountName {
				t.Errorf("account_name = %q, want %q: Read must keep the casing already in state, not rewrite it to Command's %q",
					got.AccountName.Value, testIdentityAccountName, listed)
			}
			if got.ID.Value != 42 {
				t.Errorf("id = %d, want 42", got.ID.Value)
			}
		})
	}
}

// A case-different match is read like any other, not merely kept: drift in the
// identity's roles is still reported.
func TestUnitSecurityIdentityRead_DifferentCaseMatchStillDetectsRoleDrift(t *testing.T) {
	ctx := context.Background()
	listed := identityNamed(strings.ToUpper(testIdentityAccountName))
	listed["Roles"] = []map[string]interface{}{{"Id": 2, "Name": "RoleB"}}

	st := identityPriorStateWithRoles(t, ctx, []string{"RoleA"})
	r := resourceSecurityIdentity{p: provider{configured: true, client: newInProcessLegacyClient(identitiesListHandler([]map[string]interface{}{listed}))}}
	resp := &tfsdk.ReadResourceResponse{State: st}
	r.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read must not error, got: %+v", resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("Read removed a case-different identity from state")
	}
	var got SecurityIdentity
	if d := resp.State.Get(ctx, &got); d.HasError() {
		t.Fatalf("reading back state: %+v", d)
	}
	var roles []string
	for _, e := range got.Roles.Elems {
		roles = append(roles, e.(types.String).Value)
	}
	if len(roles) != 1 || roles[0] != "RoleB" {
		t.Errorf("roles = %v, want [RoleB] (the roles Command lists)", roles)
	}
	if got.AccountName.Value != testIdentityAccountName {
		t.Errorf("account_name = %q, want %q", got.AccountName.Value, testIdentityAccountName)
	}
}

// An identity under a genuinely different name is still not found, so the
// case-insensitive match does not stop Read removing a missing identity.
func TestUnitSecurityIdentityRead_DifferentNameIsStillNotFoundWithCaseInsensitiveMatching(t *testing.T) {
	resp := readIdentityResource(t, identitiesListHandler([]map[string]interface{}{
		identityNamed(strings.ToUpper(testIdentityAccountName) + "-2"),
	}))

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read must not error, got: %+v", resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Fatal("Read must remove from state an identity whose account name differs by more than case")
	}
}

// ImportState finds an identity that Command lists with different casing than
// the ID it was given, and keeps the ID's casing as account_name, so the first
// plan after the import does not replace the resource against a configuration
// that spells the account the way the import command did.
func TestUnitSecurityIdentityImportState_DifferentCaseFindsIdentityAndKeepsIDCasing(t *testing.T) {
	for name, listed := range caseVariants() {
		t.Run("listed "+name, func(t *testing.T) {
			resp := importIdentityResource(t, identitiesListHandler([]map[string]interface{}{identityNamed(listed)}), testIdentityAccountName)

			if resp.Diagnostics.HasError() {
				t.Fatalf("ImportState of an identity Command lists as %q must not error, got: %+v", listed, resp.Diagnostics)
			}
			var got SecurityIdentity
			if d := resp.State.Get(context.Background(), &got); d.HasError() {
				t.Fatalf("reading back state: %+v", d)
			}
			if got.ID.Value != 42 {
				t.Errorf("id = %d, want 42", got.ID.Value)
			}
			if got.AccountName.Value != testIdentityAccountName {
				t.Errorf("account_name = %q, want %q (the import ID as given, not Command's %q)", got.AccountName.Value, testIdentityAccountName, listed)
			}
		})
	}
}

// Importing an identity that does not exist is still an error.
func TestUnitSecurityIdentityImportState_DifferentNameIsStillNotFoundWithCaseInsensitiveMatching(t *testing.T) {
	resp := importIdentityResource(t, identitiesListHandler([]map[string]interface{}{
		identityNamed(strings.ToUpper(testIdentityAccountName) + "-2"),
	}), testIdentityAccountName)

	if got := resp.Diagnostics.ErrorsCount(); got != 1 {
		t.Fatalf("ImportState of a missing identity must report exactly one error, got %d: %+v", got, resp.Diagnostics)
	}
}
