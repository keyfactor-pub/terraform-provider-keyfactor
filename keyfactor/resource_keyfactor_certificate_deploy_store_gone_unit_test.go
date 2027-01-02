package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commandStoreNotFoundBody is Command's 404 body for GET CertificateStores/{id} AND
// GET CertificateStores/{id}/Inventory of a deleted or nonexistent store (observed on Command 25.5.1
// and 26.2.2).
const commandStoreNotFoundBody = `{"ErrorCode":"0xA0130000","Message":"Unable to locate a certificate store with the given Id or store path and client machine."}`

// storeGoneCommand stands in for Command after the deployment's store was deleted out of band. The
// certificate still exists. The store and inventory routes behave as Command does for a deleted store
// when storeStatus is 404 (both answer 404 with commandStoreNotFoundBody); inventoryStatus/storeStatus
// can be set separately to tell the two reads apart. A removal POST is refused the way Command refuses
// one for a store it cannot locate (the status code of that refusal is a stand-in: the classification
// under test is on the store read, not on the removal's answer).
type storeGoneCommand struct {
	storeStatus     int // GET CertificateStores/{id}; 0 means 200, 404 answers commandStoreNotFoundBody
	inventoryStatus int // GET CertificateStores/{id}/Inventory; 0 means "same as storeStatus"

	log deployRequestLog
}

func (f *storeGoneCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	answer := func(w http.ResponseWriter, status int) {
		w.WriteHeader(status)
		if status == http.StatusNotFound {
			_, _ = w.Write([]byte(commandStoreNotFoundBody))
			return
		}
		_, _ = w.Write([]byte(`{"Message":"store read failed"}`))
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.log.add(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, nil)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			status := f.inventoryStatus
			if status == 0 {
				status = f.storeStatus
			}
			if status != 0 && status != http.StatusOK {
				answer(w, status)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			// The store is gone, so the certificate is no longer located in it.
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: 7, Thumbprint: "AABBCC"})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			if f.storeStatus != 0 && f.storeStatus != http.StatusOK {
				answer(w, f.storeStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(api.GetCertificateStoreResponse{Id: "store-1", ClientMachine: fakeStoreMachine, StorePath: fakeStorePath})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Certificates/Remove"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(commandStoreNotFoundBody))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// ---- Read ----

// Bug class: a store/object "not found" surfaced as a generic read error. Read consulted the store
// inventory before the store itself, and the inventory's 404 for a deleted store was returned as is, so
// the "Certificate store not found." diagnostic (with its recovery advice) was never reached.
func TestUnitDeploymentRead_StoreGoneInventory404IsStoreNotFoundError(t *testing.T) {
	f := &storeGoneCommand{storeStatus: http.StatusNotFound}

	resp, before := runDeploymentRead(t, f.server(t))

	require.Len(t, resp.Diagnostics.Errors(), 1, "%v", resp.Diagnostics)
	e := resp.Diagnostics.Errors()[0]
	assert.Equal(t, "Certificate store not found.", e.Summary())
	assert.Contains(t, e.Detail(), "'store-1'")
	assert.Contains(t, e.Detail(), "-refresh=false")
	assert.Contains(t, e.Detail(), "Unable to locate a certificate store")
	assert.True(t, before.Raw.Equal(resp.State.Raw), "the prior state must be kept")
	assert.Positive(t, f.log.count(http.MethodGet, "/Inventory"))
}

// The inventory answers like a deleted store but the store itself reads fine: not confirmed gone, so the
// inventory error stays the generic read error.
func TestUnitDeploymentRead_Inventory404WithReadableStoreKeepsGenericError(t *testing.T) {
	f := &storeGoneCommand{inventoryStatus: http.StatusNotFound}

	resp, before := runDeploymentRead(t, f.server(t))

	require.Len(t, resp.Diagnostics.Errors(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment read error.", resp.Diagnostics.Errors()[0].Summary())
	assert.True(t, before.Raw.Equal(resp.State.Raw))
}

// The inventory answers like a deleted store but the store read fails for another reason (5xx): not
// confirmed gone, generic read error.
func TestUnitDeploymentRead_Inventory404WithStoreReadFailureKeepsGenericError(t *testing.T) {
	f := &storeGoneCommand{inventoryStatus: http.StatusNotFound, storeStatus: http.StatusInternalServerError}

	resp, before := runDeploymentRead(t, f.server(t))

	require.Len(t, resp.Diagnostics.Errors(), 1, "%v", resp.Diagnostics)
	assert.Equal(t, "Deployment read error.", resp.Diagnostics.Errors()[0].Summary())
	assert.True(t, before.Raw.Equal(resp.State.Raw))
}

// ---- Delete ----

// The store-not-found diagnostic tells users to run `terraform destroy -refresh=false`. That destroy must
// then work: Delete finds the store gone, submits no removal (Command would refuse it) and removes the
// deployment from state with a warning.
func TestUnitDeploymentDelete_StoreGoneSkipsRemovalAndRemovesState(t *testing.T) {
	for name, alias := range map[string]string{"with alias": "alias", "alias-less": ""} {
		t.Run(name, func(t *testing.T) {
			f := &storeGoneCommand{storeStatus: http.StatusNotFound}
			st := deleteState()
			st.CertificateAlias = types.String{Value: alias}

			resp := deleteWith(t, context.Background(), f.server(t), st)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.True(t, resp.State.Raw.IsNull(), "the deployment is removed from state")
			assert.Zero(t, f.log.count(http.MethodPost, "/Certificates/Remove"), "no removal may be submitted to a store that is gone")
			require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
			w := resp.Diagnostics.Warnings()[0]
			assert.Equal(t, "Certificate store not found.", w.Summary())
			assert.Contains(t, w.Detail(), "'store-1'")
			assert.Contains(t, w.Detail(), "certificate '7'")
			assert.Contains(t, w.Detail(), "removed from state")
			if alias == "" {
				assert.NotContains(t, w.Detail(), "with alias", "an alias-less deployment shows no alias (nor the thumbprint fallback)")
			} else {
				assert.Contains(t, w.Detail(), "with alias 'alias'")
			}
		})
	}
}

// A store read that fails for any other reason is not a confirmed-gone store: Delete still submits the
// removal, and the removal's failure is an error that keeps the deployment in state.
func TestUnitDeploymentDelete_OtherStoreReadErrorStillSubmitsRemovalAndErrors(t *testing.T) {
	f := &storeGoneCommand{storeStatus: http.StatusInternalServerError, inventoryStatus: http.StatusOK}

	resp := deleteWith(t, context.Background(), f.server(t), deleteState())

	require.True(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, resp.State.Raw.IsNull(), "the deployment stays in state")
	assert.Equal(t, 1, f.log.count(http.MethodPost, "/Certificates/Remove"))
	for _, d := range resp.Diagnostics {
		assert.NotEqual(t, "Certificate store not found.", d.Summary(), "an unexplained store read failure is not a gone store")
	}
}

// The Read diagnostic's recovery advice matches what Delete now does.
func TestUnitStoreNotFoundDiagnostic_DestroyAdviceMatchesDelete(t *testing.T) {
	_, detail := storeNotFoundDiagnostic(7, "store-1", "alias")
	assert.Contains(t, detail, "-refresh=false")
	assert.Contains(t, detail, "submits no removal job")
}
