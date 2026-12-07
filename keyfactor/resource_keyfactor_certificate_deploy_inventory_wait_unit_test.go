package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover how Create combines two independently developed behaviours:
//   - the inventory pre-check and include_private_key refusals that run BEFORE any deployment job is
//     submitted (an unreadable inventory, or an existing entry, must not lead to a job), and
//   - max_inventory_wait / waitForInventory, which decides AFTER the job is submitted whether and how
//     long to wait for the inventory to confirm it.

// fakeWaitCommand stands in for Command. Certificate 7 is deployed to store "store-1" under "alias".
type fakeWaitCommand struct {
	mu             sync.Mutex
	schedule       bool // the store has an inventory schedule
	present        bool // certificate 7 is already in the store under "alias"
	neverConfirms  bool // the orchestrator never runs the job: the inventory never shows the certificate
	adds           int  // deployment jobs submitted
	inventoryReads int  // GET .../Inventory
	storeReads     int  // GET CertificateStores/{id} (inventory schedule lookups)
}

func (f *fakeWaitCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			f.inventoryReads++
			if f.present && r.URL.Query().Get("query.pageReturned") == "1" {
				_ = json.NewEncoder(w).Encode([]api.CertStoreInventory{
					{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 7}}},
				})
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			id, _ := strconv.Atoi(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: id, Thumbprint: "THUMB"})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			f.storeReads++
			resp := api.GetCertificateStoreResponse{Id: "store-1"}
			if f.schedule {
				resp.InventorySchedule = api.InventorySchedule{Interval: &api.InventoryInterval{Minutes: 60}}
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/CertificateStores/Certificates/Add"):
			f.adds++
			if f.schedule && !f.neverConfirms {
				f.present = true // the orchestrator ran the job and inventory
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// create runs Create for certificate 7 -> store-1 / alias with the given plan adjustments.
func (f *fakeWaitCommand) create(t *testing.T, adjust func(*CommandCertificateDeployment)) *tfsdk.CreateResourceResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	planVal := deploymentPlanFor()
	if adjust != nil {
		adjust(&planVal)
	}
	plan := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, planVal).Raw}
	res := resourceCommandCertificateDeployment{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	require.NotPanics(t, func() { res.Create(ctx, tfsdk.CreateResourceRequest{Plan: plan}, resp) })
	return resp
}

// max_inventory_wait = 0 skips the confirmation wait (even for a store that has an inventory
// schedule) but not the pre-check: the inventory is read once before the job is submitted.
func TestUnitDeploymentCreate_MaxInventoryWaitZeroSkipsOnlyTheWait(t *testing.T) {
	f := &fakeWaitCommand{schedule: true}

	resp := f.create(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Value: 0} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment verification skipped.", resp.Diagnostics.Warnings()[0].Summary())
	assert.Equal(t, 1, f.adds, "the deployment job is submitted")
	assert.Equal(t, 1, f.inventoryReads, "only the pre-check reads the inventory; nothing is polled")
	assert.Zero(t, f.storeReads, "the inventory schedule is not even looked up when verification is skipped")
}

// Without an inventory schedule the confirmation can never arrive, so Create warns instead of waiting.
// Create and Update share the wording (waitForInventory uses updateWithoutInventoryScheduleWarning).
func TestUnitDeploymentCreate_NoInventoryScheduleWarnsInsteadOfWaiting(t *testing.T) {
	f := &fakeWaitCommand{schedule: false}

	resp := f.create(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Null: true} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment submitted without inventory schedule.", resp.Diagnostics.Warnings()[0].Summary())
	assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), "store-1")
	assert.Equal(t, 1, f.adds)
	assert.Equal(t, 1, f.inventoryReads, "only the pre-check reads the inventory")
}

// With an inventory schedule and no max_inventory_wait, Create waits for the inventory to show the
// certificate, then succeeds without warnings.
func TestUnitDeploymentCreate_DefaultWaitConfirmsThroughTheInventory(t *testing.T) {
	f := &fakeWaitCommand{schedule: true}

	resp := f.create(t, func(p *CommandCertificateDeployment) { p.MaxInventoryWait = types.Int64{Null: true} })

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
	assert.Equal(t, 1, f.adds)
	assert.GreaterOrEqual(t, f.inventoryReads, 2, "the pre-check plus at least one confirmation poll")
}

// include_private_key = false refuses an existing entry BEFORE any job is submitted, whatever
// max_inventory_wait says: skipping the wait must not skip the refusal.
func TestUnitDeploymentCreate_IncludePrivateKeyFalseRefusalIgnoresMaxInventoryWait(t *testing.T) {
	for name, wait := range map[string]types.Int64{
		"verification skipped": {Value: 0},
		"bounded wait":         {Value: 30},
		"default wait":         {Null: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeWaitCommand{schedule: true, present: true}

			resp := f.create(t, func(p *CommandCertificateDeployment) {
				p.IncludePrivateKey = types.Bool{Value: false}
				p.MaxInventoryWait = wait
			})

			require.True(t, resp.Diagnostics.HasError(), "an existing entry must be refused: %v", resp.Diagnostics)
			wantSummary, _ := existingEntryPrivateKeyDiagnostic(int64(7), "store-1", "alias")
			assert.Equal(t, wantSummary, resp.Diagnostics.Errors()[0].Summary())
			assert.Zero(t, f.adds, "no deployment job may be submitted")
			assert.Zero(t, f.storeReads, "the refusal happens before the wait logic looks at the store")
		})
	}
}
