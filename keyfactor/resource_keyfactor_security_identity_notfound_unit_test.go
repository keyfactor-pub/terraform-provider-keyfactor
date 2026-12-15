package keyfactor

// Regression tests for keyfactor_identity (deprecated; Active Directory only)
// not-found handling in Read and ImportState:
//
//   - Read wrote the prior state back when no identity matched the account
//     name, so an identity deleted in Command was never noticed: the plan
//     stayed clean and the missing identity was never recreated. Read now
//     removes the resource from state, as the other resources' Read does.
//
//   - Read and ImportState added an error when listing identities failed but
//     did not return. Once Read removes the resource when nothing matches,
//     that missing return would turn a transient list failure into "the
//     identity is gone". ImportState, after the list error, went on to add a
//     second, misleading "Unable to find identity" error on top of the real
//     one.
//
// keyfactor_identity cannot be exercised against a lab here (no Active
// Directory), so these run against an in-process handler (see
// test_helpers_inprocess_test.go), with no listener and no network.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const testIdentityAccountName = `KEYFACTOR\tf-unit-notfound`

// identitiesListHandler answers GET Security/Identities with the given
// identities.
func identitiesListHandler(identities []map[string]interface{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/KeyfactorAPI/Security/Identities", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(identities)
	})
	return mux
}

// identitiesListFailsHandler answers GET Security/Identities with a client
// error, which the Go client reports as an error without retrying.
func identitiesListFailsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/KeyfactorAPI/Security/Identities", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"Message":"listing identities is not allowed"}`))
	})
	return mux
}

// otherIdentity is a listed identity that does not match testIdentityAccountName.
func otherIdentity() map[string]interface{} {
	return map[string]interface{}{
		"Id":           7,
		"AccountName":  `KEYFACTOR\someone-else`,
		"IdentityType": "User",
		"Valid":        true,
		"Roles":        []map[string]interface{}{},
	}
}

// matchingIdentity is the listed identity for testIdentityAccountName, with no
// roles, so Read needs no role lookups.
func matchingIdentity() map[string]interface{} {
	return map[string]interface{}{
		"Id":           42,
		"AccountName":  testIdentityAccountName,
		"IdentityType": "User",
		"Valid":        true,
		"Roles":        []map[string]interface{}{},
	}
}

// identityPriorState builds the state Read is called with, as it would be
// stored after an apply.
func identityPriorState(t *testing.T, ctx context.Context) tfsdk.State {
	t.Helper()
	schema, d := resourceSecurityIdentityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	st := tfsdk.State{Schema: schema}
	prior := SecurityIdentity{
		ID:           types.Int64{Value: 42},
		AccountName:  types.String{Value: testIdentityAccountName},
		IdentityType: types.String{Value: "User"},
		Valid:        types.Bool{Value: true},
		Roles:        types.List{ElemType: types.StringType, Elems: []attr.Value{}},
	}
	if d := st.Set(ctx, &prior); d.HasError() {
		t.Fatalf("test setup: state.Set returned diagnostics: %+v", d)
	}
	return st
}

func readIdentityResource(t *testing.T, handler http.Handler) *tfsdk.ReadResourceResponse {
	t.Helper()
	ctx := context.Background()
	st := identityPriorState(t, ctx)
	r := resourceSecurityIdentity{p: provider{configured: true, client: newInProcessLegacyClient(handler)}}
	// The framework starts the response state as a copy of the request state.
	resp := &tfsdk.ReadResourceResponse{State: st}
	r.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp)
	return resp
}

// An identity deleted in Command must drop out of state, so the next plan
// recreates it. Before the fix Read wrote the prior state back.
func TestUnitSecurityIdentityRead_NotFoundRemovesFromState(t *testing.T) {
	resp := readIdentityResource(t, identitiesListHandler([]map[string]interface{}{otherIdentity()}))

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read of an identity that is gone must not error, got: %+v", resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Fatalf("Read of an identity that is gone must remove it from state; state is still set: %v", resp.State.Raw)
	}
}

// Same, with an empty identity list.
func TestUnitSecurityIdentityRead_EmptyListRemovesFromState(t *testing.T) {
	resp := readIdentityResource(t, identitiesListHandler([]map[string]interface{}{}))

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read with no identities listed must not error, got: %+v", resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Fatalf("Read with no identities listed must remove the identity from state; state is still set: %v", resp.State.Raw)
	}
}

// A failure to list identities is not evidence that the identity is gone: Read
// must report the error and keep the state. This is the guard for the missing
// `return` after the list error; without it, the not-found removal that runs
// next would drop the identity from state on a transient failure.
func TestUnitSecurityIdentityRead_ListErrorKeepsStateAndErrors(t *testing.T) {
	resp := readIdentityResource(t, identitiesListFailsHandler())

	if !resp.Diagnostics.HasError() {
		t.Fatal("Read must report an error when listing identities fails")
	}
	if got := resp.Diagnostics.ErrorsCount(); got != 1 {
		t.Errorf("Read must report exactly one error for a list failure, got %d: %+v", got, resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("Read must keep the state when listing identities fails; a list failure is not evidence the identity is gone")
	}
}

// A found identity keeps being read into state.
func TestUnitSecurityIdentityRead_FoundStillSetsState(t *testing.T) {
	resp := readIdentityResource(t, identitiesListHandler([]map[string]interface{}{otherIdentity(), matchingIdentity()}))

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read of an existing identity must not error, got: %+v", resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("Read of an existing identity must keep it in state")
	}
	var got SecurityIdentity
	if d := resp.State.Get(context.Background(), &got); d.HasError() {
		t.Fatalf("reading back state: %+v", d)
	}
	if got.ID.Value != 42 || got.AccountName.Value != testIdentityAccountName {
		t.Errorf("state = id %d account %q, want id 42 account %q", got.ID.Value, got.AccountName.Value, testIdentityAccountName)
	}
}

func importIdentityResource(t *testing.T, handler http.Handler, id string) *tfsdk.ImportResourceStateResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceSecurityIdentityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	r := resourceSecurityIdentity{p: provider{configured: true, client: newInProcessLegacyClient(handler)}}
	resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
	r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: id}, resp)
	return resp
}

// When listing identities fails, ImportState must report that error alone.
// Before the fix it carried on and added "Unable to find identity", which is
// not what went wrong.
func TestUnitSecurityIdentityImportState_ListErrorReportsOnlyTheListError(t *testing.T) {
	resp := importIdentityResource(t, identitiesListFailsHandler(), testIdentityAccountName)

	if !resp.Diagnostics.HasError() {
		t.Fatal("ImportState must report an error when listing identities fails")
	}
	if got := resp.Diagnostics.ErrorsCount(); got != 1 {
		t.Errorf("ImportState must report exactly one error for a list failure, got %d: %+v", got, resp.Diagnostics)
	}
	for _, d := range resp.Diagnostics.Errors() {
		if strings.Contains(d.Detail(), "Unable to find identity") || d.Summary() == "Unknown identity error." {
			t.Errorf("ImportState blamed a missing identity for a list failure: %q / %q", d.Summary(), d.Detail())
		}
	}
}

// An identity that really is not there still fails the import with the "not
// found" error.
func TestUnitSecurityIdentityImportState_NotFoundIsAnError(t *testing.T) {
	resp := importIdentityResource(t, identitiesListHandler([]map[string]interface{}{otherIdentity()}), testIdentityAccountName)

	if got := resp.Diagnostics.ErrorsCount(); got != 1 {
		t.Fatalf("ImportState of a missing identity must report exactly one error, got %d: %+v", got, resp.Diagnostics)
	}
	if d := resp.Diagnostics.Errors()[0]; !strings.Contains(d.Detail(), "Unable to find identity") {
		t.Errorf("ImportState error = %q / %q, want the not-found message", d.Summary(), d.Detail())
	}
}

// An existing identity still imports.
func TestUnitSecurityIdentityImportState_FoundSetsState(t *testing.T) {
	resp := importIdentityResource(t, identitiesListHandler([]map[string]interface{}{otherIdentity(), matchingIdentity()}), testIdentityAccountName)

	if resp.Diagnostics.HasError() {
		t.Fatalf("ImportState of an existing identity must not error, got: %+v", resp.Diagnostics)
	}
	var got SecurityIdentity
	if d := resp.State.Get(context.Background(), &got); d.HasError() {
		t.Fatalf("reading back state: %+v", d)
	}
	if got.ID.Value != 42 || got.AccountName.Value != testIdentityAccountName {
		t.Errorf("state = id %d account %q, want id 42 account %q", got.ID.Value, got.AccountName.Value, testIdentityAccountName)
	}
}
