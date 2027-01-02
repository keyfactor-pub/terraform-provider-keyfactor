package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	fwpath "github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
)

// ---- Plan modifier: certificate_id change is in place only for an overwrite ----

// overwriteDeployment is a deployment of certificate `certID` with the settings that decide whether
// a certificate_id change is applied in place.
func overwriteDeployment(certID types.Int64, overwrite types.Bool, alias types.String, includeKey types.Bool) CommandCertificateDeployment {
	d := deploymentForModifyPlan(includeKey, types.Bool{Null: true})
	d.CertificateId = certID
	d.Overwrite = overwrite
	d.CertificateAlias = alias
	return d
}

// modifyCertificateID runs the certificate_id plan modifier for a state -> plan transition.
func modifyCertificateID(t *testing.T, state, plan CommandCertificateDeployment) *tfsdk.ModifyAttributePlanResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, state)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}
	resp := &tfsdk.ModifyAttributePlanResponse{}
	deploymentOverwriteOnCertIDChange{}.Modify(ctx, tfsdk.ModifyAttributePlanRequest{
		AttributePath: fwpath.Root("certificate_id"),
		State:         st,
		Plan:          pl,
	}, resp)
	return resp
}

// TestUnitDeploymentCertificateIDHasOverwriteModifier is the regression test for the modifier being
// defined but never attached: certificate_id used a plain RequiresReplace, so `overwrite = true` could
// never keep a certificate_id change in place.
func TestUnitDeploymentCertificateIDHasOverwriteModifier(t *testing.T) {
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(context.Background())
	require.False(t, d.HasError())
	mods := schema.Attributes["certificate_id"].PlanModifiers
	require.Len(t, mods, 1)
	_, ok := mods[0].(deploymentOverwriteOnCertIDChange)
	assert.True(t, ok, "certificate_id must use deploymentOverwriteOnCertIDChange, got %T", mods[0])
}

func TestUnitDeploymentCertificateIDChange_ReplaceDecision(t *testing.T) {
	tr, fa, nul, unk := types.Bool{Value: true}, types.Bool{Value: false}, types.Bool{Null: true}, types.Bool{Unknown: true}
	alias, noAlias, emptyAlias := types.String{Value: "alias"}, types.String{Null: true}, types.String{Value: ""}
	one, two := types.Int64{Value: 1}, types.Int64{Value: 2}

	cases := []struct {
		name        string
		newID       types.Int64
		overwrite   types.Bool
		alias       types.String
		includeKey  types.Bool
		wantReplace bool
	}{
		{"overwrite with alias is in place", two, tr, alias, nul, false},
		{"overwrite with alias and explicit key is in place", two, tr, alias, tr, false},
		{"no overwrite replaces", two, nul, alias, nul, true},
		{"overwrite false replaces", two, fa, alias, nul, true},
		{"unknown overwrite replaces", two, unk, alias, nul, true},
		{"overwrite without alias replaces: nothing to overwrite", two, tr, noAlias, nul, true},
		{"overwrite with empty alias replaces", two, tr, emptyAlias, nul, true},
		{"overwrite without private key replaces: cannot strip the key in place", two, tr, alias, fa, true},
		{"overwrite with unknown include_private_key replaces", two, tr, alias, unk, true},
		{"unchanged certificate_id never replaces", one, nul, alias, nul, false},
		{"unchanged certificate_id with overwrite never replaces", one, tr, alias, nul, false},
		{"unknown new certificate_id replaces without overwrite", types.Int64{Unknown: true}, nul, alias, nul, true},
		{"unknown new certificate_id with overwrite is in place", types.Int64{Unknown: true}, tr, alias, nul, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := overwriteDeployment(one, tc.overwrite, tc.alias, tc.includeKey)
			plan := overwriteDeployment(tc.newID, tc.overwrite, tc.alias, tc.includeKey)
			resp := modifyCertificateID(t, state, plan)
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, tc.wantReplace, resp.RequiresReplace)
		})
	}
}

// Create and destroy never replace.
func TestUnitDeploymentCertificateIDChange_CreateAndDestroyDoNotReplace(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	filled := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, overwriteDeployment(types.Int64{Value: 2}, types.Bool{Null: true}, types.String{Value: "a"}, types.Bool{Null: true})).Raw}

	resp := &tfsdk.ModifyAttributePlanResponse{}
	deploymentOverwriteOnCertIDChange{}.Modify(ctx, tfsdk.ModifyAttributePlanRequest{
		AttributePath: fwpath.Root("certificate_id"),
		State:         emptyState(ctx, schema),
		Plan:          filled,
	}, resp)
	assert.False(t, resp.RequiresReplace, "creating a resource is never a replacement")

	resp = &tfsdk.ModifyAttributePlanResponse{}
	deploymentOverwriteOnCertIDChange{}.Modify(ctx, tfsdk.ModifyAttributePlanRequest{
		AttributePath: fwpath.Root("certificate_id"),
		State:         stateWith(t, schema, overwriteDeployment(types.Int64{Value: 1}, types.Bool{Null: true}, types.String{Value: "a"}, types.Bool{Null: true})),
		Plan:          tfsdk.Plan{Schema: schema, Raw: emptyState(ctx, schema).Raw},
	}, resp)
	assert.False(t, resp.RequiresReplace, "destroying a resource is never a replacement")
}

// The decision reaches the resource-level checks: a certificate_id change that is applied in place is not
// a replacement, so the skip_removal guard does not reject it; a replacing one still is.
func TestUnitDeploymentModifyPlan_InPlaceCertificateIDChangeIsNotAReplacement(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())

	replaced := func(state, plan CommandCertificateDeployment) bool {
		st := stateWith(t, schema, state)
		planRaw := stateWith(t, schema, plan).Raw
		got, diags := deploymentSchemaRequiresReplace(ctx, tfsdk.ModifyResourcePlanRequest{
			Config: tfsdk.Config{Schema: schema, Raw: planRaw},
			State:  st,
			Plan:   tfsdk.Plan{Schema: schema, Raw: planRaw},
		})
		require.False(t, diags.HasError(), "%v", diags)
		return got
	}
	tr, nul := types.Bool{Value: true}, types.Bool{Null: true}
	alias := types.String{Value: "alias"}

	assert.False(t, replaced(
		overwriteDeployment(types.Int64{Value: 1}, tr, alias, nul),
		overwriteDeployment(types.Int64{Value: 2}, tr, alias, nul),
	), "overwrite = true with an alias updates in place")
	assert.True(t, replaced(
		overwriteDeployment(types.Int64{Value: 1}, nul, alias, nul),
		overwriteDeployment(types.Int64{Value: 2}, nul, alias, nul),
	), "without overwrite the deployment is replaced")
	assert.True(t, replaced(
		overwriteDeployment(types.Int64{Value: 1}, tr, alias, nul),
		overwriteDeployment(types.Int64{Value: 1}, tr, types.String{Value: "other"}, nul),
	), "an alias change still replaces")

	// skip_removal = true in state with include_private_key = false rejects any replacement; an in-place
	// overwrite is not one, but the overwrite is only allowed with the key kept, so this stays a replace
	// and is rejected as before.
	withSkip := func(d CommandCertificateDeployment) CommandCertificateDeployment {
		d.SkipRemoval = tr
		return d
	}
	resp := runDeploymentModifyPlanWithConfig(t,
		withSkip(overwriteDeployment(types.Int64{Value: 1}, tr, alias, types.Bool{Value: false})),
		withSkip(overwriteDeployment(types.Int64{Value: 2}, tr, alias, types.Bool{Value: false})),
	)
	assert.True(t, resp.Diagnostics.HasError(), "include_private_key = false forces the replacement, which skip_removal makes unsafe")
	resp = runDeploymentModifyPlanWithConfig(t,
		withSkip(overwriteDeployment(types.Int64{Value: 1}, tr, alias, nul)),
		withSkip(overwriteDeployment(types.Int64{Value: 2}, tr, alias, nul)),
	)
	assert.False(t, resp.Diagnostics.HasError(), "an in-place update with the key kept is fine with skip_removal: %v", resp.Diagnostics)
}

// ---- Update: the new certificate is deployed over the existing entry ----

// fakeOverwriteCommand stands in for Command while a deployment is updated in place. The store holds
// one entry, "alias", which holds certificate `holder`; the add job replaces it with the added
// certificate (as Command's overwrite does).
type fakeOverwriteCommand struct {
	mu          sync.Mutex
	holder      int
	inventories bool // the orchestrator runs the job and then the store inventory, so the store shows the new certificate
	addBodies   []api.AddCertificateToStore
	log         deployRequestLog
}

func (f *fakeOverwriteCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.log.add(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			if r.URL.Query().Get("query.pageReturned") == "1" {
				_ = json.NewEncoder(w).Encode([]api.CertStoreInventory{
					{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: f.holder}}},
				})
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			id, _ := strconv.Atoi(path.Base(r.URL.Path))
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: id, Thumbprint: "THUMB" + strconv.Itoa(id)})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			_ = json.NewEncoder(w).Encode(api.GetCertificateStoreResponse{Id: "store-1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/CertificateStores/Certificates/Add"):
			var body api.AddCertificateToStore
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.addBodies = append(f.addBodies, body)
			if f.inventories {
				// The orchestrator ran the job and inventory: the entry now holds the new certificate.
				f.holder = body.CertificateId
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// inPlaceUpdate runs Update for certificate 7 -> 8 in place (overwrite = true, alias set) against the
// fake and returns the response. It fails the test if Update does not return promptly.
func (f *fakeOverwriteCommand) inPlaceUpdate(t *testing.T, adjust ...func(*CommandCertificateDeployment)) (*tfsdk.UpdateResourceResponse, CommandCertificateDeployment) {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())

	prior := deploymentPlanFor() // certificate 7, alias "alias", store "store-1"
	prior.ID = types.String{Value: "prior-id"}
	prior.Overwrite = types.Bool{Value: true}
	next := prior
	next.ID = types.String{Unknown: true}
	next.CertificateId = types.Int64{Value: 8}
	for _, a := range adjust {
		a(&next)
	}

	st := stateWith(t, schema, prior)
	plan := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, next).Raw}
	res := resourceCommandCertificateDeployment{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	resp := &tfsdk.UpdateResourceResponse{State: st}

	done := make(chan struct{})
	go func() {
		defer close(done)
		res.Update(ctx, tfsdk.UpdateResourceRequest{Plan: plan, State: st}, resp)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Update did not return: it is waiting for an inventory change that cannot be confirmed")
	}

	var got CommandCertificateDeployment
	if !resp.State.Raw.IsNull() && !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &got).HasError())
	}
	return resp, got
}

// TestUnitDeploymentUpdate_CertificateIDChangeOverwritesInPlace: with overwrite = true a certificate_id
// change deploys the new certificate to the same alias with overwrite and removes nothing: the existing
// entry is replaced by Command, not deleted and re-added.
func TestUnitDeploymentUpdate_CertificateIDChangeOverwritesInPlace(t *testing.T) {
	f := &fakeOverwriteCommand{holder: 7, inventories: true}

	resp, got := f.inPlaceUpdate(t)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 8, got.CertificateId.Value, "state must track the new certificate")
	assert.Equal(t, "alias", got.CertificateAlias.Value)
	assert.True(t, got.Overwrite.Value)
	assert.NotEqual(t, "prior-id", got.ID.Value, "the id is derived from the certificate and changes with it")

	require.Len(t, f.addBodies, 1, "exactly one deployment job")
	body := f.addBodies[0]
	assert.Equal(t, 8, body.CertificateId, "the new certificate is deployed")
	require.NotNil(t, body.CertificateStores)
	require.Len(t, *body.CertificateStores, 1)
	store := (*body.CertificateStores)[0]
	assert.Equal(t, "store-1", store.CertificateStoreId)
	assert.Equal(t, "alias", store.Alias, "to the same alias")
	assert.True(t, store.Overwrite, "with overwrite, so Command replaces the existing entry")
	assert.True(t, store.IncludePrivateKey)

	assert.Zero(t, f.log.count(http.MethodDelete, ""), "nothing is removed")
	assert.Zero(t, f.log.count(http.MethodPost, "Remove"), "the existing certificate is not removed first")
	assert.Equal(t, 1, f.log.count(http.MethodPost, ""), "the add job is the only write")
}

// A store that never shows the new certificate (the orchestrator never runs the job) ends a bounded wait
// with the "not yet confirmed" warning, exactly like Create: the in-place deployment is recorded as pending
// and not inventory-confirmed, instead of polling until the default timeout.
func TestUnitDeploymentUpdate_CertificateIDChangeNeverConfirmedBoundedWaitWarns(t *testing.T) {
	f := &fakeOverwriteCommand{holder: 7, inventories: false}

	resp, got := f.inPlaceUpdate(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 1} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment not yet confirmed in store inventory.", resp.Diagnostics.Warnings()[0].Summary())
	assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), "store 'store-1'")
	assert.EqualValues(t, 8, got.CertificateId.Value)
	assert.Equal(t, deploymentStatusPending, got.DeploymentStatus.Value)
	require.Len(t, f.addBodies, 1)
	assert.True(t, (*f.addBodies[0].CertificateStores)[0].Overwrite)
}
