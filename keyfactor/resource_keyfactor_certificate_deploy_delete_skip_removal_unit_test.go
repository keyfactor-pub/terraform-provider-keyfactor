package keyfactor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression: skip_removal = true means a destroy leaves the certificate in the store and only drops the
// deployment from state, so it has no reason to read anything from Command. Delete used to run the alias lookup
// of an alias-less deployment (the store inventory, then the certificate) before it looked at skip_removal.
// Since that lookup keeps state with an error when the certificate read fails without Command confirming the
// certificate is gone, such a failure failed a destroy that never needed the certificate. skip_removal = true
// must now return before any store, inventory or certificate lookup.

// skipRemovalAnswers says which reads the fake Command fails with a 500.
type skipRemovalAnswers struct {
	failCertificate bool // GET Certificates/{id}
	failStore       bool // GET CertificateStores/{id}
	failInventory   bool // GET CertificateStores/{id}/Inventory
}

// skipRemovalCommand stands in for Command for a skip_removal destroy: the reads named in fail answer with a
// 500, the others answer as a healthy Command would (the inventory does not list the certificate). Every
// request is logged.
func skipRemovalCommand(t *testing.T, fail skipRemovalAnswers, log *deployRequestLog) *httptest.Server {
	t.Helper()
	serverError := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"Message":"An unexpected error occurred."}`))
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			if fail.failInventory {
				serverError(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			if fail.failCertificate {
				serverError(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":7,"Thumbprint":"0123456789ABCDEF0123456789ABCDEF01234567"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			if fail.failStore {
				serverError(w)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"store-1","ClientMachine":"` + fakeStoreMachine + `","StorePath":"` + fakeStorePath + `"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, nil)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// skipRemovalRequests returns every request the fake Command saw.
func skipRemovalRequests(l *deployRequestLog) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.reqs...)
}

// skipRemovalDeleteState is deleteState() for certificate 7 under alias, with skip_removal = true.
func skipRemovalDeleteState(alias string) CommandCertificateDeployment {
	st := deleteState()
	st.CertificateId = types.Int64{Value: 7}
	st.CertificateAlias = types.String{Value: alias}
	st.SkipRemoval = types.Bool{Value: true}
	return st
}

// With skip_removal = true a failing certificate lookup, store read or inventory read cannot fail the destroy:
// the deployment leaves state with no error and no warning, no removal is sent, and Command is not contacted
// at all. Before the fix the alias-less cases read the inventory and the certificate first, and the failing
// certificate lookup failed the destroy with "Certificate removal error." and kept state.
func TestUnitDeploymentDelete_SkipRemovalSkipsAllLookups(t *testing.T) {
	failures := map[string]skipRemovalAnswers{
		"certificate lookup fails": {failCertificate: true},
		"store read fails":         {failStore: true},
		"inventory read fails":     {failInventory: true},
		"every read fails":         {failCertificate: true, failStore: true, failInventory: true},
	}
	aliases := map[string]string{
		"alias-less": "",
		"with alias": "alias",
	}
	for failName, fail := range failures {
		for aliasName, alias := range aliases {
			t.Run(aliasName+"/"+failName, func(t *testing.T) {
				var log deployRequestLog
				srv := skipRemovalCommand(t, fail, &log)

				resp, _ := deleteDeploymentWith(t, newTestDeploymentResource(srv), skipRemovalDeleteState(alias))

				require.False(t, resp.Diagnostics.HasError(), "skip_removal = true must not fail the destroy: %v", resp.Diagnostics)
				assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
				assert.True(t, resp.State.Raw.IsNull(), "skip_removal = true drops the deployment from state")
				for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
					assert.Zero(t, log.count(method, ""), "no removal may be sent with skip_removal = true (%s)", method)
				}
				assert.Empty(t, skipRemovalRequests(&log), "skip_removal = true must not contact Command")
			})
		}
	}
}

// The order matters only for skip_removal = true: with it unset, the same failing certificate lookup of an
// alias-less deployment still keeps state with "Certificate removal error." and sends no removal.
func TestUnitDeploymentDelete_SkipRemovalUnsetStillLooksUpTheCertificate(t *testing.T) {
	for name, skip := range map[string]types.Bool{"null": {Null: true}, "false": {Value: false}} {
		t.Run(name, func(t *testing.T) {
			var log deployRequestLog
			srv := skipRemovalCommand(t, skipRemovalAnswers{failCertificate: true}, &log)
			st := skipRemovalDeleteState("")
			st.SkipRemoval = skip

			resp, before := deleteDeploymentWith(t, newTestDeploymentResource(srv), st)

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Certificate removal error.", e.Summary())
			assert.Positive(t, log.count(http.MethodGet, "/Certificates/7"), "the alias lookup must have been made")
			assert.Zero(t, log.count(http.MethodPost, ""), "no removal may be submitted without the certificate's entry")
		})
	}
}
