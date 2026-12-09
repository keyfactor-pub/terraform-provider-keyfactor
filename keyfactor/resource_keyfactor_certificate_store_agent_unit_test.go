package keyfactor

// Regression tests for the "Agent Not Found." diagnostic of keyfactor_certificate_store Create and Update.
//
// Both formatted agentErr.Error() in the branch that runs when the agent lookup returned NO agent and NO
// error, which is exactly the case where agentErr is nil: the nil interface's Error() panicked, crashing the
// provider instead of reporting the missing agent. The go client reports an empty list as an error today, so
// the branch is latent rather than hit; nothing in GetAgent's signature promises that, though.
//
// The Create and Update tests run the real Create/Update against a fake Command (only the store type lookup
// that precedes the agent lookup is served) with the agent lookup replaced through the resource's
// lookupAgents seam, so they can return (nil, nil).

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storeTypeOnlyServer serves the store type lookup that Create and Update make before they look the agent up,
// and fails any other request so a test notices if the code under test goes further than expected.
func storeTypeOnlyServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStoreTypes/Name/") {
			_, _ = w.Write([]byte(`[{"Name":"Test Store Type","ShortName":"TestStore"}]`))
			return
		}
		t.Errorf("unexpected request %s %s: the agent lookup should have stopped Create/Update", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"Message":"unexpected request"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// agentTestStore is a store configuration with no container and no inventory schedule, so Create and Update
// reach the agent lookup without any other Command call.
func agentTestStore() CertificateStore {
	return CertificateStore{
		ID:                    types.String{Null: true},
		ContainerID:           types.Int64{Null: true},
		ContainerName:         types.String{Null: true},
		ApplicationName:       types.String{Null: true},
		AgentId:               types.String{Null: true},
		AgentIdentifier:       types.String{Value: "orchestrator-7"},
		AgentAssigned:         types.Bool{Null: true},
		ClientMachine:         types.String{Value: "cm"},
		DisplayName:           types.String{Null: true},
		StorePath:             types.String{Value: "/path"},
		StoreType:             types.String{Value: "TestStore"},
		Approved:              types.Bool{Null: true},
		CreateIfMissing:       types.Bool{Null: true},
		Properties:            types.Map{ElemType: types.StringType, Null: true},
		SetNewPasswordAllowed: types.Bool{Null: true},
		ServerUsername:        types.String{Null: true},
		ServerPassword:        types.String{Null: true},
		ServerUseSsl:          types.Bool{Null: true},
		StorePassword:         types.String{Null: true},
		InventorySchedule:     types.String{Value: "immediate"},
	}
}

func agentTestResource(srv *httptest.Server, lookup func(string) ([]api.Agent, error)) resourceCertificateStore {
	return resourceCertificateStore{
		p:            provider{configured: true, client: newTemplateTestClient(srv)},
		lookupAgents: lookup,
	}
}

func hasErrorDiag(diags diag.Diagnostics, summary string) (diag.Diagnostic, bool) {
	for _, d := range diags {
		if d.Severity() == diag.SeverityError && d.Summary() == summary {
			return d, true
		}
	}
	return nil, false
}

func runStoreCreate(t *testing.T, r resourceCertificateStore, plan CertificateStore) *tfsdk.CreateResourceResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "schema: %v", d)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	require.NotPanics(t, func() { r.Create(ctx, tfsdk.CreateResourceRequest{Plan: pl}, resp) },
		"Create must report a missing agent, not panic")
	return resp
}

func runStoreUpdate(t *testing.T, r resourceCertificateStore, prior, plan CertificateStore) *tfsdk.UpdateResourceResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "schema: %v", d)
	st := stateWith(t, schema, prior)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}
	resp := &tfsdk.UpdateResourceResponse{State: st}
	require.NotPanics(t, func() { r.Update(ctx, tfsdk.UpdateResourceRequest{Plan: pl, State: st}, resp) },
		"Update must report a missing agent, not panic")
	return resp
}

// TestUnitCertificateStoreCreate_NoAgentAndNoError_ReportsNotFoundWithoutPanicking is the Create regression:
// the lookup returns no agent and a nil error. Before the fix Create panicked formatting the nil error.
func TestUnitCertificateStoreCreate_NoAgentAndNoError_ReportsNotFoundWithoutPanicking(t *testing.T) {
	srv := storeTypeOnlyServer(t)
	r := agentTestResource(srv, func(string) ([]api.Agent, error) { return nil, nil })

	resp := runStoreCreate(t, r, agentTestStore())

	d, ok := hasErrorDiag(resp.Diagnostics, "Agent Not Found.")
	require.True(t, ok, "want an 'Agent Not Found.' error, got: %v", resp.Diagnostics)
	assert.Contains(t, d.Detail(), "orchestrator-7")
	assert.Contains(t, d.Detail(), "no orchestrator agent matched 'orchestrator-7'")
	assert.True(t, resp.State.Raw.IsNull(), "a failed Create must not write state")
}

// TestUnitCertificateStoreUpdate_NoAgentAndNoError_ReportsNotFoundWithoutPanicking is the Update regression.
func TestUnitCertificateStoreUpdate_NoAgentAndNoError_ReportsNotFoundWithoutPanicking(t *testing.T) {
	srv := storeTypeOnlyServer(t)
	r := agentTestResource(srv, func(string) ([]api.Agent, error) { return []api.Agent{}, nil })

	prior := agentTestStore()
	prior.ID = types.String{Value: "store-1"}
	resp := runStoreUpdate(t, r, prior, agentTestStore())

	d, ok := hasErrorDiag(resp.Diagnostics, "Agent Not Found.")
	require.True(t, ok, "want an 'Agent Not Found.' error, got: %v", resp.Diagnostics)
	assert.Contains(t, d.Detail(), "no orchestrator agent matched 'orchestrator-7'")
}

// TestUnitCertificateStoreCreateUpdate_AgentLookupError_StillReportsTheError guards the other branch: a lookup
// that fails keeps its summary and carries the client's text.
func TestUnitCertificateStoreCreateUpdate_AgentLookupError_StillReportsTheError(t *testing.T) {
	srv := storeTypeOnlyServer(t)
	r := agentTestResource(srv, func(string) ([]api.Agent, error) { return nil, errors.New("agent orchestrator-7 not found") })

	createResp := runStoreCreate(t, r, agentTestStore())
	d, ok := hasErrorDiag(createResp.Diagnostics, "Invalid agent identifier.")
	require.True(t, ok, "Create: got %v", createResp.Diagnostics)
	assert.Contains(t, d.Detail(), "agent orchestrator-7 not found")

	prior := agentTestStore()
	prior.ID = types.String{Value: "store-1"}
	updateResp := runStoreUpdate(t, r, prior, agentTestStore())
	d, ok = hasErrorDiag(updateResp.Diagnostics, "Invalid agent identifier.")
	require.True(t, ok, "Update: got %v", updateResp.Diagnostics)
	assert.Contains(t, d.Detail(), "agent orchestrator-7 not found")
}

func TestUnitSelectApprovedAgentID(t *testing.T) {
	approved := api.Agent{AgentId: "approved-1", Status: 2}
	pending := api.Agent{AgentId: "pending-1", Status: 1}

	t.Run("one approved agent", func(t *testing.T) {
		id, diags := selectApprovedAgentID("x", []api.Agent{approved}, nil)
		assert.Equal(t, "approved-1", id)
		assert.Empty(t, diags)
	})
	t.Run("first approved of several, with a warning", func(t *testing.T) {
		id, diags := selectApprovedAgentID("x", []api.Agent{pending, approved, {AgentId: "approved-2", Status: 2}}, nil)
		assert.Equal(t, "approved-1", id)
		assert.False(t, diags.HasError())
		require.Len(t, diags, 1)
		assert.Equal(t, diag.SeverityWarning, diags[0].Severity())
	})
	t.Run("lookup error", func(t *testing.T) {
		id, diags := selectApprovedAgentID("x", nil, errors.New("boom"))
		assert.Empty(t, id)
		d, ok := hasErrorDiag(diags, "Invalid agent identifier.")
		require.True(t, ok)
		assert.Contains(t, d.Detail(), "boom")
	})
	t.Run("no agent and no error does not panic", func(t *testing.T) {
		require.NotPanics(t, func() {
			id, diags := selectApprovedAgentID("x", nil, nil)
			assert.Empty(t, id)
			d, ok := hasErrorDiag(diags, "Agent Not Found.")
			require.True(t, ok)
			assert.Contains(t, d.Detail(), "no orchestrator agent matched 'x'")
		})
	})
	t.Run("no approved agent", func(t *testing.T) {
		id, diags := selectApprovedAgentID("x", []api.Agent{pending}, nil)
		assert.Empty(t, id)
		_, ok := hasErrorDiag(diags, "Approved Agent Not Found.")
		assert.True(t, ok)
	})
	t.Run("approved agent without an ID is not usable", func(t *testing.T) {
		id, diags := selectApprovedAgentID("x", []api.Agent{{AgentId: "", Status: 2}, approved}, nil)
		assert.Empty(t, id)
		_, ok := hasErrorDiag(diags, "Approved Agent Not Found.")
		assert.True(t, ok)
	})
}

func TestUnitErrTextOr(t *testing.T) {
	assert.Equal(t, "fallback", errTextOr(nil, "fallback"))
	assert.Equal(t, "boom", errTextOr(errors.New("boom"), "fallback"))
}
