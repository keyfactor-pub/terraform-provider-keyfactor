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

// Bug class: a failed lookup taken as "the object is gone" (see resource_keyfactor_certificate_deploy_store_lookup_unit_test.go).
// Here: Delete of an alias-less deployment whose store inventory does not list the certificate (or cannot be
// read) looks the certificate up to remove it by thumbprint. ANY failure of that lookup used to drop the
// deployment from state with a warning and no removal job. Only Command's own "certificate not found" may.

// commandCertificateNotFoundBody is Command's 404 body for GET Certificates/{id} of a certificate that does
// not exist (the Message is the one isNotFoundError documents for Certificates/999999999 on Command 25.5).
const commandCertificateNotFoundBody = `{"ErrorCode":"0xA0110002","Message":"Unable to find 'Certificate' with Id '7'"}`

// certAnswer is how certLookupCommand answers GET Certificates/{id}.
type certAnswer struct {
	status      int
	contentType string
	body        string
}

// certLookupCommand stands in for Command (or what sits in front of it) for an alias-less deployment's Delete:
// the store reads fine, its inventory does not list the certificate, and GET Certificates/{id} answers with
// cert. Every request is logged.
func certLookupCommand(t *testing.T, cert certAnswer, log *deployRequestLog) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, nil)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			w.Header().Set("Content-Type", cert.contentType)
			w.WriteHeader(cert.status)
			_, _ = w.Write([]byte(cert.body))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"store-1","ClientMachine":"` + fakeStoreMachine + `","StorePath":"` + fakeStorePath + `"}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// aliasLessDeleteState is deleteState() for an alias-less deployment of certificate id.
func aliasLessDeleteState(id int64) CommandCertificateDeployment {
	st := deleteState()
	st.CertificateAlias = types.String{Value: ""}
	st.CertificateId = types.Int64{Value: id}
	return st
}

// The certificate lookup fails in a way that says nothing about the certificate: Delete keeps the deployment,
// with an error, and submits no removal. Before the fix each of these dropped it from state with a warning.
func TestUnitDeploymentDelete_AliasLookupNotConfirmedGoneKeepsStateWithError(t *testing.T) {
	cases := map[string]struct {
		answer     certAnswer
		wantDetail string
	}{
		"IIS 404 page (wrong API path)": {
			answer:     certAnswer{status: http.StatusNotFound, contentType: "text/html", body: iisNotFoundPage},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
		"server error": {
			answer:     certAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: `{"Message":"An unexpected error occurred."}`},
			wantDetail: "An unexpected error occurred.",
		},
		"not-found wording on a non-404 status": {
			answer:     certAnswer{status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"Certificate not found in the requested collection."}`},
			wantDetail: "Certificate not found in the requested collection.",
		},
		"gateway timeout page": {
			answer:     certAnswer{status: http.StatusGatewayTimeout, contentType: "text/html", body: `<html><body><h1>504 Gateway Time-out</h1></body></html>`},
			wantDetail: "504 - Unknown error connecting to Keyfactor",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var log deployRequestLog
			srv := certLookupCommand(t, tc.answer, &log)

			resp, before := deleteDeploymentWith(t, newTestDeploymentResource(srv), aliasLessDeleteState(7))

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Certificate removal error.", e.Summary())
			assert.Contains(t, e.Detail(), "certificate '7'")
			assert.Contains(t, e.Detail(), "store 'store-1'")
			assert.Contains(t, e.Detail(), "kept in state")
			assert.Contains(t, e.Detail(), tc.wantDetail)
			assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
			assert.Positive(t, log.count(http.MethodGet, "/Certificates/7"), "the alias lookup must have been made")
			assert.Zero(t, log.count(http.MethodPost, ""), "no removal may be submitted without the certificate's entry")
		})
	}
}

// An OAuth token endpoint that answers 404 fails the inventory read and then the certificate lookup with
// "... cannot fetch token: 404 Not Found": nothing reached Command.
func TestUnitDeploymentDelete_AliasLookupOAuthToken404KeepsStateWithError(t *testing.T) {
	var log deployRequestLog
	srv := certLookupCommand(t, certAnswer{status: http.StatusOK, contentType: "application/json", body: `{"Id":7}`}, &log)
	res := deploymentResourceWithHTTPClient(srv.URL, oauthToken404HTTPClient(t))

	resp, before := deleteDeploymentWith(t, res, aliasLessDeleteState(7))

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Certificate removal error.", e.Summary())
	assert.Contains(t, e.Detail(), "cannot fetch token: 404 Not Found")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
	assert.Zero(t, log.count(http.MethodGet, ""), "no request may reach Command without a token")
}

// Transport failures: certificate 404 behind a Command that refuses connections (the error text holds
// ".../Certificates/404", which isNotFoundError's standalone-404 match takes for a status code), and a
// forward proxy that refuses the CONNECT with 404 (Go reports "Not Found").
func TestUnitDeploymentDelete_AliasLookupTransportErrorKeepsStateWithError(t *testing.T) {
	t.Run("connection refused, certificate 404", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.NotFoundHandler())
		srv.Close() // nothing listens any more: every request fails with "connection refused"

		resp, before := deleteDeploymentWith(t, newTestDeploymentResource(srv), aliasLessDeleteState(404))

		e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
		assert.Equal(t, "Certificate removal error.", e.Summary())
		assert.Contains(t, e.Detail(), "/Certificates/404")
		assert.Contains(t, e.Detail(), "kept in state")
	})
	t.Run("proxy refuses CONNECT with 404", func(t *testing.T) {
		res := deploymentResourceWithHTTPClient(commandHostBehindFailingAuth, proxyConnect404HTTPClient(t))

		resp, before := deleteDeploymentWith(t, res, aliasLessDeleteState(7))

		e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
		assert.Equal(t, "Certificate removal error.", e.Summary())
		assert.Contains(t, e.Detail(), "Not Found")
		assert.Contains(t, e.Detail(), "kept in state")
	})
}

// Command's own answer for a missing certificate (a JSON 404 "Unable to find 'Certificate' with Id ...") still
// takes the deployment out of state with a warning and no removal job: there is no entry to name.
func TestUnitDeploymentDelete_AliasLookupCommandNotFoundStillRemovesState(t *testing.T) {
	var log deployRequestLog
	srv := certLookupCommand(t, certAnswer{status: http.StatusNotFound, contentType: "application/json", body: commandCertificateNotFoundBody}, &log)

	resp, _ := deleteDeploymentWith(t, newTestDeploymentResource(srv), aliasLessDeleteState(7))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a certificate Command reports missing takes the deployment out of state")
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	w := resp.Diagnostics.Warnings()[0]
	assert.Contains(t, w.Detail(), "no longer exists in Keyfactor Command")
	assert.Contains(t, w.Detail(), "removed from state")
	assert.Contains(t, w.Detail(), "Unable to find 'Certificate' with Id '7'")
	assert.Zero(t, log.count(http.MethodPost, ""))
}
