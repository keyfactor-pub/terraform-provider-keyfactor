package keyfactor

// Regression tests for the keyfactor_identity data source's not-found
// handling: when no identity matched the account name, Read wrote a state
// holding only the configured account name, with null id, identity_type, valid
// and roles, and no diagnostic at all. A typo in account_name, or an identity
// that does not exist, looked like a successful lookup. Every other lookup data
// source (certificate template, certificate authority, PAM provider, ...) errors
// instead.
//
// keyfactor_identity cannot be exercised against a lab here (no Active
// Directory), so these run against an in-process handler (see
// test_helpers_inprocess_test.go), with no listener and no network.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func readIdentityDataSource(t *testing.T, handler http.Handler) *tfsdk.ReadDataSourceResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceSecurityIdentityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}

	config := SecurityIdentity{
		ID:           types.Int64{Null: true},
		AccountName:  types.String{Value: testIdentityAccountName},
		IdentityType: types.String{Null: true},
		Valid:        types.Bool{Null: true},
		Roles:        types.List{Null: true, ElemType: types.StringType},
	}
	scratch := tfsdk.Plan{Schema: schema}
	if d := scratch.Set(ctx, &config); d.HasError() {
		t.Fatalf("test setup: config.Set returned diagnostics: %+v", d)
	}

	ds := dataSourceSecurityIdentity{p: provider{configured: true, client: newInProcessLegacyClient(handler)}}
	req := tfsdk.ReadDataSourceRequest{Config: tfsdk.Config{Schema: schema, Raw: scratch.Raw}}
	resp := &tfsdk.ReadDataSourceResponse{State: tfsdk.State{Schema: schema}}
	ds.Read(ctx, req, resp)
	return resp
}

// No identity matches the account name: an error naming the account, and no
// state written. Before the fix there was no diagnostic and a state with null
// computed values was written.
func TestUnitSecurityIdentityDataSource_NotFoundIsAnError(t *testing.T) {
	resp := readIdentityDataSource(t, identitiesListHandler([]map[string]interface{}{otherIdentity()}))

	if !resp.Diagnostics.HasError() {
		t.Fatal("reading an identity that does not exist must be an error, got no diagnostics")
	}
	if !hasAttributeError(resp.Diagnostics, "Security identity not found.") {
		t.Errorf("diagnostics = %+v, want the %q error", resp.Diagnostics, "Security identity not found.")
	}
	// The account name is quoted the way the other lookup data sources quote
	// their identifier, which also renders its backslash as it is written in
	// HCL (DOMAIN\\user).
	wantName := fmt.Sprintf("%q", testIdentityAccountName)
	for _, d := range resp.Diagnostics.Errors() {
		if d.Summary() == "Security identity not found." && !strings.Contains(d.Detail(), wantName) {
			t.Errorf("not-found detail %q must name the account name %s", d.Detail(), wantName)
		}
	}
	if !resp.State.Raw.IsNull() {
		t.Errorf("state must not be written for an identity that was not found, got: %v", resp.State.Raw)
	}
}

// An empty identity list is the same not-found case.
func TestUnitSecurityIdentityDataSource_EmptyListIsAnError(t *testing.T) {
	resp := readIdentityDataSource(t, identitiesListHandler([]map[string]interface{}{}))

	if !hasAttributeError(resp.Diagnostics, "Security identity not found.") {
		t.Errorf("diagnostics = %+v, want the %q error", resp.Diagnostics, "Security identity not found.")
	}
}

// A failure to list identities stays a single, distinct error: it is not
// reported as "not found".
func TestUnitSecurityIdentityDataSource_ListErrorIsNotReportedAsNotFound(t *testing.T) {
	resp := readIdentityDataSource(t, identitiesListFailsHandler())

	if got := resp.Diagnostics.ErrorsCount(); got != 1 {
		t.Fatalf("a list failure must report exactly one error, got %d: %+v", got, resp.Diagnostics)
	}
	if hasAttributeError(resp.Diagnostics, "Security identity not found.") {
		t.Errorf("a list failure must not be reported as not found: %+v", resp.Diagnostics)
	}
}

// A found identity is still read into state.
func TestUnitSecurityIdentityDataSource_FoundSetsState(t *testing.T) {
	resp := readIdentityDataSource(t, identitiesListHandler([]map[string]interface{}{otherIdentity(), matchingIdentity()}))

	if resp.Diagnostics.HasError() {
		t.Fatalf("reading an existing identity must not error, got: %+v", resp.Diagnostics)
	}
	var got SecurityIdentity
	if d := resp.State.Get(context.Background(), &got); d.HasError() {
		t.Fatalf("reading back state: %+v", d)
	}
	if got.ID.Value != 42 || got.AccountName.Value != testIdentityAccountName || got.IdentityType.Value != "User" || !got.Valid.Value {
		t.Errorf("state = %+v, want id 42, account %q, identity_type User, valid true", got, testIdentityAccountName)
	}
}
