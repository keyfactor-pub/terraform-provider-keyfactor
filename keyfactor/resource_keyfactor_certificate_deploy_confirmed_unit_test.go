package keyfactor

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inventory_confirmed gates Read's removed-from-store detection: a deployment is only reported as removed
// (and so redeployed on the next apply) once inventory has shown its certificate in the store at least
// once. Create returns BEFORE that when max_inventory_wait is 0 or its bounded wait times out, and a Read
// in that window used to report the not-yet-inventoried deployment as removed.
//
// Import: keyfactor_certificate_deployment has no ImportState (see
// TestUnitDeploymentImportStateIsNotSupported), so there is no import path to confirm. The equivalent
// situation, a state with no inventory_confirmed value (written by an earlier provider version), is
// "not confirmed" and is covered below.

// deploymentStateOf is a state for the deployment (certificate 7, store-1, alias) with the given
// inventory_confirmed value.
func deploymentStateOf(t *testing.T, confirmed types.Bool) tfsdk.State {
	t.Helper()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(context.Background())
	require.False(t, d.HasError())
	v := deploymentPlanFor()
	v.InventoryConfirmed = confirmed
	return stateWith(t, schema, v)
}

func readDeploymentFrom(t *testing.T, srv *httptest.Server, st tfsdk.State) *tfsdk.ReadResourceResponse {
	t.Helper()
	res := resourceCommandCertificateDeployment{p: provider{configured: true, client: newTemplateTestClient(srv)}}
	resp := &tfsdk.ReadResourceResponse{State: st}
	require.NotPanics(t, func() { res.Read(context.Background(), tfsdk.ReadResourceRequest{State: st}, resp) })
	return resp
}

func confirmedOf(t *testing.T, st tfsdk.State) types.Bool {
	t.Helper()
	var v types.Bool
	d := st.GetAttribute(context.Background(), path.Root("inventory_confirmed"), &v)
	require.False(t, d.HasError(), "%v", d)
	return v
}

// absentFromScheduledStore is a store with an inventory schedule whose Locations and inventory do not list
// certificate 7 under "alias": the evidence that used to mean "removed out of band".
func absentFromScheduledStore() *fakeDeployCommand {
	return &fakeDeployCommand{
		schedule:  true,
		locations: []api.CertificateLocations{locationOf("other-store", "alias", 0)},
		inventory: []api.CertStoreInventory{{Name: "someone-else", Certificates: []api.InventoriedCertificate{{Id: 99}}}},
	}
}

// ---- Read ----

func TestUnitDeploymentRead_UnconfirmedAndAbsentIsNotDrift(t *testing.T) {
	for name, unconfirmed := range map[string]types.Bool{
		"false (max_inventory_wait = 0 or a wait that timed out)": {Value: false},
		"null (state from a provider without the attribute)":      {Null: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := absentFromScheduledStore()
			before := deploymentStateOf(t, unconfirmed)

			resp := readDeploymentFrom(t, f.server(t), before)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.False(t, resp.State.Raw.IsNull(), "a deployment inventory never confirmed must not be dropped from state")
			assert.Empty(t, resp.Diagnostics.Warnings(), "no 'removed from store' warning: %v", resp.Diagnostics)
			assert.False(t, deploymentInventoryConfirmedState(t, resp.State), "still not confirmed")
			assert.Positive(t, f.log.count("GET", "/Inventory"), "absence is still checked against the inventory (so a later presence is noticed)")
		})
	}
}

func TestUnitDeploymentRead_ConfirmedAndAbsentIsRemoved(t *testing.T) {
	f := absentFromScheduledStore()

	resp := readDeploymentFrom(t, f.server(t), deploymentStateOf(t, types.Bool{Value: true}))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a confirmed deployment that is gone from the store is drift, as before")
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), "redeployed on the next apply")
}

func TestUnitDeploymentRead_UnconfirmedBecomesConfirmedWhenShown(t *testing.T) {
	for name, tc := range map[string]struct {
		fake *fakeDeployCommand
		want string // what Read consulted
	}{
		"locations list it": {
			fake: &fakeDeployCommand{schedule: true, locations: []api.CertificateLocations{locationOf("store-1", "alias", 0)}},
			want: "locations",
		},
		"locations lag, inventory lists it": {
			fake: &fakeDeployCommand{
				schedule:  true,
				inventory: []api.CertStoreInventory{{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 7}}}},
			},
			want: "inventory",
		},
	} {
		for _, unconfirmed := range []types.Bool{{Value: false}, {Null: true}} {
			t.Run(name, func(t *testing.T) {
				resp := readDeploymentFrom(t, tc.fake.server(t), deploymentStateOf(t, unconfirmed))

				require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
				assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
				require.False(t, resp.State.Raw.IsNull())
				assert.True(t, deploymentInventoryConfirmedState(t, resp.State), "shown by %s: confirmed", tc.want)
			})
		}
	}
}

// Once Read has seen the certificate in the store, the deployment is confirmed and a later removal is
// detected exactly as before (the whole life cycle of a max_inventory_wait = 0 deployment).
func TestUnitDeploymentRead_ConfirmationThenRemovalIsDetected(t *testing.T) {
	f := absentFromScheduledStore()
	st := deploymentStateOf(t, types.Bool{Value: false})

	// 1. The orchestrator has not inventoried the job yet.
	resp := readDeploymentFrom(t, f.server(t), st)
	require.False(t, resp.State.Raw.IsNull())
	assert.False(t, deploymentInventoryConfirmedState(t, resp.State))
	st = resp.State

	// 2. The inventory shows the certificate.
	f.inventory = []api.CertStoreInventory{{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 7}}}}
	resp = readDeploymentFrom(t, f.server(t), st)
	require.False(t, resp.State.Raw.IsNull())
	assert.True(t, deploymentInventoryConfirmedState(t, resp.State))
	st = resp.State

	// 3. Someone removes it from the store.
	f.inventory = nil
	resp = readDeploymentFrom(t, f.server(t), st)
	assert.True(t, resp.State.Raw.IsNull(), "confirmed, then gone: drift")
	assert.Len(t, resp.Diagnostics.Warnings(), 1)
}

// A store without an inventory schedule gives no verdict whatever the confirmation says; the deployment
// is kept and nothing is confirmed (only Locations or the inventory can confirm it).
func TestUnitDeploymentRead_UnconfirmedInStoreWithoutScheduleStaysUnconfirmed(t *testing.T) {
	f := &fakeDeployCommand{schedule: false, locations: []api.CertificateLocations{locationOf("other-store", "alias", 0)}}

	resp := readDeploymentFrom(t, f.server(t), deploymentStateOf(t, types.Bool{Value: false}))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, resp.State.Raw.IsNull())
	assert.False(t, deploymentInventoryConfirmedState(t, resp.State))
	assert.Zero(t, f.log.count("GET", "/Inventory"))
}

// A store that no longer exists is still an error for an unconfirmed deployment: the guard only changes
// what an ABSENT certificate means.
func TestUnitDeploymentRead_UnconfirmedStoreDeletedIsStillAnError(t *testing.T) {
	f := &fakeDeployCommand{storeStatus: 404, locations: []api.CertificateLocations{locationOf("other-store", "alias", 0)}}

	resp := readDeploymentFrom(t, f.server(t), deploymentStateOf(t, types.Bool{Value: false}))

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Certificate store not found.", resp.Diagnostics.Errors()[0].Summary())
}

func deploymentInventoryConfirmedState(t *testing.T, st tfsdk.State) bool {
	t.Helper()
	v := confirmedOf(t, st)
	return !v.Null && !v.Unknown && v.Value
}

// ---- Import ----

// The resource cannot be imported, so no import path can leave inventory_confirmed unset. If ImportState is
// ever implemented, it must set inventory_confirmed to whether the certificate is in the store's inventory
// at import time (an imported deployment that is present is confirmed; one that is not is not), and this
// test must change with it.
func TestUnitDeploymentImportStateIsNotSupported(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	resp := &tfsdk.ImportResourceStateResponse{State: emptyState(ctx, schema)}

	resourceCommandCertificateDeployment{}.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "anything"}, resp)

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Certificate deployment imports not implemented.", resp.Diagnostics.Errors()[0].Summary())
}

// ---- Create / Update record the confirmation ----

func TestUnitDeploymentCreate_RecordsInventoryConfirmation(t *testing.T) {
	tests := map[string]struct {
		fake   *fakeWaitCommand
		adjust func(*CommandCertificateDeployment)
		want   bool
	}{
		"max_inventory_wait = 0: nothing was verified": {
			fake:   &fakeWaitCommand{schedule: true},
			adjust: func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 0} },
			want:   false,
		},
		"bounded wait that times out": {
			fake:   &fakeWaitCommand{schedule: true, neverConfirms: true},
			adjust: func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 1} },
			want:   false,
		},
		"store without an inventory schedule": {
			fake: &fakeWaitCommand{schedule: false},
			want: false,
		},
		"wait confirms through the inventory": {
			fake: &fakeWaitCommand{schedule: true},
			want: true,
		},
		"bounded wait that confirms in time": {
			fake:   &fakeWaitCommand{schedule: true},
			adjust: func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 30} },
			want:   true,
		},
		"entry already in the inventory is adopted: the inventory shows it": {
			fake: &fakeWaitCommand{schedule: true, present: true},
			want: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			resp := tc.fake.create(t, tc.adjust)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			got := confirmedOf(t, resp.State)
			assert.False(t, got.Null || got.Unknown, "inventory_confirmed must always be known after apply")
			assert.Equal(t, tc.want, got.Value)
		})
	}
}

// The timed-out path ends with the "verification timed out" warning and an unconfirmed deployment, which a
// later Read must keep, not report as removed.
func TestUnitDeploymentCreate_TimedOutWaitLeavesDeploymentUnconfirmedAndReadKeepsIt(t *testing.T) {
	f := &fakeWaitCommand{schedule: true, neverConfirms: true}

	resp := f.create(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 1} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment verification timed out.", resp.Diagnostics.Warnings()[0].Summary())
	assert.False(t, confirmedOf(t, resp.State).Value)

	read := readDeploymentFrom(t, absentFromScheduledStore().server(t), resp.State)
	require.False(t, read.Diagnostics.HasError(), "%v", read.Diagnostics)
	assert.False(t, read.State.Raw.IsNull(), "the unconfirmed deployment is kept, not removed and redeployed")
	assert.Empty(t, read.Diagnostics.Warnings())
}

func TestUnitDeploymentCreate_MaxInventoryWaitZeroLeavesDeploymentUnconfirmedAndReadKeepsIt(t *testing.T) {
	f := &fakeWaitCommand{schedule: true}

	resp := f.create(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 0} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, confirmedOf(t, resp.State).Value)

	read := readDeploymentFrom(t, absentFromScheduledStore().server(t), resp.State)
	require.False(t, read.Diagnostics.HasError(), "%v", read.Diagnostics)
	assert.False(t, read.State.Raw.IsNull())
	assert.Empty(t, read.Diagnostics.Warnings())
}

func TestUnitDeploymentUpdate_RecordsInventoryConfirmation(t *testing.T) {
	t.Run("new certificate shown by the inventory", func(t *testing.T) {
		f := &fakeOverwriteCommand{holder: 7, schedule: true}
		resp, got := f.inPlaceUpdate(t)
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, got.InventoryConfirmed.Value && !got.InventoryConfirmed.Null)
	})
	t.Run("store without an inventory schedule: submitted, not confirmed", func(t *testing.T) {
		f := &fakeOverwriteCommand{holder: 7, schedule: false}
		resp, got := f.inPlaceUpdate(t)
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, got.InventoryConfirmed.Null || got.InventoryConfirmed.Unknown, "must be known after apply")
		assert.False(t, got.InventoryConfirmed.Value)
	})
}
