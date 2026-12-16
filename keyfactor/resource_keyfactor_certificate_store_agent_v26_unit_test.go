package keyfactor

// Command 26 routes certificate stores through Orchestrator Pools. Its /CertificateStores responses carry
//
//	"AgentId": null, "AgentAssigned": false, "OrchestratorPool": {"Id": "...", "Name": "...", "Version": 0}
//
// for every store (all of them work), where Command 25 returns the agent GUID and "AgentAssigned": true. The
// provider copies AgentId / AgentAssigned straight into agent_id / agent_assigned (empty / false on Command 26,
// which is what Command says, so nothing is invented), and keeps the practitioner's agent_identifier.
//
// These tests drive keyfactor_certificate_store Create, Read, Update and ImportState, and the
// keyfactor_certificate_store data source, against a fake Command that answers in the Command 26 and the
// Command 25 shape, and pin:
//
//   - Create / Read / Update keep agent_identifier as configured on both shapes (a Command that does not return
//     the agent must not turn the configured value into a diff) and report agent_id / agent_assigned as Command
//     does, as known values (agent_id "" , not null or unknown, so the next plan sees no difference);
//   - ImportState on Command 25 learns agent_identifier from the agent GUID; on Command 26 it can not, and
//     leaves agent_identifier null (not the empty string) instead of recording "" as if it were a value.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	v26AgentTestStoreID   = "11111111-2222-3333-4444-555555555555"
	v26AgentTestAgentGUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	// v26AgentTestIdentifier is what the practitioner configures: a ClientMachine name, which is not the agent
	// GUID Command 25 returns, so a test notices if agent_identifier is ever replaced by the response's AgentId.
	v26AgentTestIdentifier = "orchestrator-7"
)

// commandAgentShape is how one Command version reports the agent of a store.
type commandAgentShape struct {
	name string
	// fields is the JSON fragment of the response that carries the agent (and, on Command 26, the pool).
	fields string
	// wantAgentID / wantAssigned are the agent_id / agent_assigned a faithful provider records.
	wantAgentID  string
	wantAssigned bool
	// importIdentifier is the agent_identifier an import records (the agent GUID, or null when none is returned).
	importIdentifier types.String
}

var (
	// command26AgentShape is the response of Command 26.2.2 for every store of the lab, verbatim apart from the
	// GUIDs and the pool name.
	command26AgentShape = commandAgentShape{
		name:             "command26",
		fields:           `"AgentId":null,"AgentAssigned":false,"OrchestratorPool":{"Id":"257c007f-84f1-4ecf-8add-3ccee46f762b","Name":"Pool","Version":0}`,
		wantAgentID:      "",
		wantAssigned:     false,
		importIdentifier: types.String{Null: true},
	}
	// command25AgentShape is the response of Command 25.5.1.
	command25AgentShape = commandAgentShape{
		name:             "command25",
		fields:           fmt.Sprintf(`"AgentId":%q,"AgentAssigned":true`, v26AgentTestAgentGUID),
		wantAgentID:      v26AgentTestAgentGUID,
		wantAssigned:     true,
		importIdentifier: types.String{Value: v26AgentTestAgentGUID},
	}
)

// agentShapeStoreJSON is the store the fake Command returns from POST, PUT and GET.
func agentShapeStoreJSON(shape commandAgentShape) string {
	return fmt.Sprintf(
		`{"Id":%q,"ContainerId":0,"ClientMachine":"cm","Storepath":"/path","CertStoreType":5,`+
			`"Approved":true,"CreateIfMissing":false,"Properties":"{}",%s,`+
			`"SetNewPasswordAllowed":false,"InventorySchedule":{"Immediate":true}}`,
		v26AgentTestStoreID, shape.fields,
	)
}

// newAgentShapeServer is a fake Command that serves the store type lookups and the store endpoints, and fails any
// other request.
func newAgentShapeServer(t *testing.T, shape commandAgentShape) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/KeyfactorAPI")
		switch {
		case r.Method == http.MethodGet && path == "/CertificateStoreTypes/Name/TestStore":
			_, _ = w.Write([]byte(`[{"Name":"Test Store Type","ShortName":"TestStore","StoreType":5}]`))
		case r.Method == http.MethodGet && path == "/CertificateStoreTypes/5":
			_, _ = w.Write([]byte(`{"Name":"Test Store Type","ShortName":"TestStore","StoreType":5}`))
		case (r.Method == http.MethodPost || r.Method == http.MethodPut) && path == "/CertificateStores":
			_, _ = w.Write([]byte(agentShapeStoreJSON(shape)))
		case r.Method == http.MethodGet && path == "/CertificateStores/"+v26AgentTestStoreID:
			_, _ = w.Write([]byte(agentShapeStoreJSON(shape)))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"Message":"unexpected request"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// agentShapeResource is a store resource wired to the fake Command, with the agent lookup answered by one
// approved orchestrator (the lookup is a separate Command call this test does not exercise).
func agentShapeResource(srv *httptest.Server) resourceCertificateStore {
	return agentTestResource(srv, func(string) ([]api.Agent, error) {
		return []api.Agent{{AgentId: v26AgentTestAgentGUID, ClientMachine: v26AgentTestIdentifier, Status: 2}}, nil
	})
}

// agentShapePlan is the plan of a first apply: what the practitioner configured, with every computed attribute
// unknown, as Terraform hands it to Create.
func agentShapePlan() CertificateStore {
	plan := agentTestStore()
	plan.ID = types.String{Unknown: true}
	plan.ContainerID = types.Int64{Unknown: true}
	plan.DisplayName = types.String{Unknown: true}
	plan.AgentId = types.String{Unknown: true}
	plan.AgentIdentifier = types.String{Value: v26AgentTestIdentifier}
	plan.AgentAssigned = types.Bool{Unknown: true}
	plan.Approved = types.Bool{Unknown: true}
	plan.CreateIfMissing = types.Bool{Unknown: true}
	plan.SetNewPasswordAllowed = types.Bool{Unknown: true}
	return plan
}

func agentShapeCreate(t *testing.T, r resourceCertificateStore) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "schema: %v", d)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, agentShapePlan()).Raw}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	r.Create(ctx, tfsdk.CreateResourceRequest{Plan: pl}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Create: %v", resp.Diagnostics)
	return resp.State
}

func agentShapeRead(t *testing.T, r resourceCertificateStore, prior tfsdk.State) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	resp := &tfsdk.ReadResourceResponse{State: prior}
	r.Read(ctx, tfsdk.ReadResourceRequest{State: prior}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Read: %v", resp.Diagnostics)
	return resp.State
}

// agentShapeUpdate runs Update with the plan Terraform would build for a prior state and a configuration that
// changed nothing about the agent: the computed attributes carry the prior state (UseStateForUnknown), and the
// configured agent_identifier is `identifier`.
func agentShapeUpdate(t *testing.T, r resourceCertificateStore, prior tfsdk.State, identifier string) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	var planned CertificateStore
	require.False(t, prior.Get(ctx, &planned).HasError())
	planned.AgentIdentifier = types.String{Value: identifier}
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "schema: %v", d)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, planned).Raw}
	resp := &tfsdk.UpdateResourceResponse{State: prior}
	r.Update(ctx, tfsdk.UpdateResourceRequest{Plan: pl, State: prior}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Update: %v", resp.Diagnostics)
	return resp.State
}

func agentShapeStore(t *testing.T, st tfsdk.State) CertificateStore {
	t.Helper()
	var s CertificateStore
	require.False(t, st.Get(context.Background(), &s).HasError())
	return s
}

// assertAgentAttributes checks the three agent attributes of a state: agent_identifier is the configured value,
// agent_id / agent_assigned are what Command returned, and each is a known non-null value.
func assertAgentAttributes(t *testing.T, step string, s CertificateStore, shape commandAgentShape) {
	t.Helper()
	assert.False(t, s.AgentIdentifier.Null || s.AgentIdentifier.Unknown, "%s: agent_identifier must be known and non-null", step)
	assert.Equal(t, v26AgentTestIdentifier, s.AgentIdentifier.Value,
		"%s: agent_identifier must stay as configured, not become the AgentId Command returned (%q)", step, shape.wantAgentID)
	assert.False(t, s.AgentId.Null || s.AgentId.Unknown,
		"%s: agent_id must be known and non-null (\"\" on Command 26) so the next plan has nothing to change", step)
	assert.Equal(t, shape.wantAgentID, s.AgentId.Value, "%s: agent_id must mirror Command, not be invented", step)
	assert.False(t, s.AgentAssigned.Null || s.AgentAssigned.Unknown, "%s: agent_assigned must be known and non-null", step)
	assert.Equal(t, shape.wantAssigned, s.AgentAssigned.Value, "%s: agent_assigned must mirror Command, not be invented", step)
}

// TestUnitCertificateStoreAgentAttributes_CreateReadUpdate runs Create, then Read, then Update, then Read again
// against each Command shape. On Command 26 AgentId is null: agent_identifier must survive every step as
// configured, with agent_id "" and agent_assigned false, and a Read straight after must not change a thing.
func TestUnitCertificateStoreAgentAttributes_CreateReadUpdate(t *testing.T) {
	for _, shape := range []commandAgentShape{command26AgentShape, command25AgentShape} {
		shape := shape
		t.Run(shape.name, func(t *testing.T) {
			srv := newAgentShapeServer(t, shape)
			r := agentShapeResource(srv)

			created := agentShapeCreate(t, r)
			assertAgentAttributes(t, "Create", agentShapeStore(t, created), shape)

			read := agentShapeRead(t, r, created)
			assertAgentAttributes(t, "Read after Create", agentShapeStore(t, read), shape)
			assert.True(t, created.Raw.Equal(read.Raw),
				"Read after Create must not change the state (a change would be a diff on the next plan)")

			updated := agentShapeUpdate(t, r, read, v26AgentTestIdentifier)
			assertAgentAttributes(t, "Update", agentShapeStore(t, updated), shape)

			reread := agentShapeRead(t, r, updated)
			assertAgentAttributes(t, "Read after Update", agentShapeStore(t, reread), shape)
			assert.True(t, updated.Raw.Equal(reread.Raw), "Read after Update must not change the state")
		})
	}
}

// TestUnitCertificateStoreAgentIdentifierFromImport pins the import value on its own.
func TestUnitCertificateStoreAgentIdentifierFromImport(t *testing.T) {
	assert.Equal(t, types.String{Null: true}, agentIdentifierFromImport(""),
		"no AgentId (Command 26): agent_identifier is unknown to the provider, so null, not \"\"")
	assert.Equal(t, types.String{Value: v26AgentTestAgentGUID}, agentIdentifierFromImport(v26AgentTestAgentGUID),
		"AgentId returned (Command 25): the GUID is a valid agent_identifier")
}

// TestUnitCertificateStoreImportState_AgentIdentifier drives ImportState and the Read that follows it.
func TestUnitCertificateStoreImportState_AgentIdentifier(t *testing.T) {
	for _, shape := range []commandAgentShape{command26AgentShape, command25AgentShape} {
		shape := shape
		t.Run(shape.name, func(t *testing.T) {
			ctx := context.Background()
			srv := newAgentShapeServer(t, shape)
			r := agentShapeResource(srv)
			schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "schema: %v", d)

			resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
			r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: v26AgentTestStoreID}, resp)
			require.False(t, resp.Diagnostics.HasError(), "ImportState: %v", resp.Diagnostics)

			imported := agentShapeStore(t, resp.State)
			assert.Equal(t, shape.importIdentifier, imported.AgentIdentifier, "agent_identifier after import")
			assert.Equal(t, shape.wantAgentID, imported.AgentId.Value, "agent_id after import mirrors Command")
			assert.Equal(t, shape.wantAssigned, imported.AgentAssigned.Value, "agent_assigned after import mirrors Command")

			// terraform import refreshes the imported state; that refresh must not invent an agent_identifier.
			read := agentShapeRead(t, r, resp.State)
			assert.Equal(t, shape.importIdentifier, agentShapeStore(t, read).AgentIdentifier,
				"Read after import must keep what import recorded")

			// The apply that follows a post-import plan sets agent_identifier to the configured value.
			updated := agentShapeUpdate(t, r, read, v26AgentTestIdentifier)
			assertAgentAttributes(t, "Update after import", agentShapeStore(t, updated), shape)
		})
	}
}

// TestUnitCertificateStoreDataSource_AgentAttributes reads a store by ID through the data source on each shape:
// agent_id / agent_identifier / agent_assigned report what Command returned ("" and false on Command 26).
func TestUnitCertificateStoreDataSource_AgentAttributes(t *testing.T) {
	for _, shape := range []commandAgentShape{command26AgentShape, command25AgentShape} {
		shape := shape
		t.Run(shape.name, func(t *testing.T) {
			ctx := context.Background()
			srv := newAgentShapeServer(t, shape)
			ds := dataSourceCertificateStore{p: provider{configured: true, client: newTemplateTestClient(srv)}}
			schema, d := dataSourceCertificateStoreType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "schema: %v", d)

			cfg := CertificateStore{
				ID:                    types.String{Value: v26AgentTestStoreID},
				ContainerID:           types.Int64{Null: true},
				ContainerName:         types.String{Null: true},
				ApplicationName:       types.String{Null: true},
				AgentId:               types.String{Null: true},
				AgentIdentifier:       types.String{Null: true},
				AgentAssigned:         types.Bool{Null: true},
				ClientMachine:         types.String{Null: true},
				DisplayName:           types.String{Null: true},
				StorePath:             types.String{Null: true},
				StoreType:             types.String{Null: true},
				Approved:              types.Bool{Null: true},
				CreateIfMissing:       types.Bool{Null: true},
				Properties:            types.Map{ElemType: types.StringType, Null: true},
				SetNewPasswordAllowed: types.Bool{Null: true},
				ServerUsername:        types.String{Null: true},
				ServerPassword:        types.String{Null: true},
				ServerUseSsl:          types.Bool{Null: true},
				StorePassword:         types.String{Null: true},
				InventorySchedule:     types.String{Null: true},
			}
			resp := &tfsdk.ReadDataSourceResponse{State: emptyState(ctx, schema)}
			ds.Read(ctx, tfsdk.ReadDataSourceRequest{Config: tfsdk.Config{Schema: schema, Raw: stateWith(t, schema, cfg).Raw}}, resp)
			require.False(t, resp.Diagnostics.HasError(), "data source Read: %v", resp.Diagnostics)

			got := agentShapeStore(t, resp.State)
			assert.Equal(t, shape.wantAgentID, got.AgentId.Value, "agent_id")
			assert.Equal(t, shape.wantAgentID, got.AgentIdentifier.Value, "agent_identifier is the same value as agent_id")
			assert.Equal(t, shape.wantAssigned, got.AgentAssigned.Value, "agent_assigned")
		})
	}
}
