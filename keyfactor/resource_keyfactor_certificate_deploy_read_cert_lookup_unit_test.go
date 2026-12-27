package keyfactor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Bug class: a failed lookup taken as "the object is gone" (see resource_keyfactor_certificate_deploy_store_lookup_unit_test.go).
// Here: Read's GET Certificates/{id}. Read dropped the deployment from state on any isNotFoundError, which
// matches "not found" / "does not exist" / "unable to find" text on any status, a transport error whose URL
// holds certificate id 404, and an OAuth token endpoint's 404 (which fails every read, so a refresh would drop
// every deployment at once). Only Command's own "certificate not found" may drop it. The fake is
// certLookupCommand (resource_keyfactor_certificate_deploy_delete_cert_lookup_unit_test.go).

// readDeploymentWith runs Read on res for state and returns the response and the state it started from.
func readDeploymentWith(t *testing.T, res resourceCommandCertificateDeployment, state CommandCertificateDeployment) (*tfsdk.ReadResourceResponse, tfsdk.State) {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, state)
	resp := &tfsdk.ReadResourceResponse{State: st}
	require.NotPanics(t, func() { res.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp) })
	return resp, st
}

// readState is a tracked, confirmed deployment of certificate id to store-1 under "alias".
func readState(id int64) CommandCertificateDeployment {
	st := tracked(deploymentStatusConfirmed, "job-add", 100)
	st.CertificateId = types.Int64{Value: id}
	return st
}

// The certificate read fails in a way that does not show the certificate is gone: Read keeps the state and
// reports an error. Before the fix the first two cases removed the deployment from state with a
// warning (the next apply would then deploy it again, or fail on a certificate that still exists).
func TestUnitDeploymentRead_CertificateLookupNotConfirmedGoneKeepsStateWithError(t *testing.T) {
	cases := map[string]struct {
		answer     certAnswer
		wantDetail string
	}{
		"not-found wording on a 500": {
			answer:     certAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: `{"Message":"The certificate could not be read: object not found in cache."}`},
			wantDetail: "object not found in cache",
		},
		"does-not-exist wording on a 400": {
			answer:     certAnswer{status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"The requested collection does not exist."}`},
			wantDetail: "does not exist",
		},
		// The last two were errors before the fix too; they guard the strict check.
		"agent-shaped not-found on a 404": {
			answer:     certAnswer{status: http.StatusNotFound, contentType: "application/json", body: `{"Message":"Agent with id of '00000000-0000-0000-0000-000000000000' does not exist"}`},
			wantDetail: "Agent with id of",
		},
		"IIS 404 page (wrong API path)": {
			answer:     certAnswer{status: http.StatusNotFound, contentType: "text/html", body: iisNotFoundPage},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var log deployRequestLog
			srv := certLookupCommand(t, tc.answer, &log)

			resp, before := readDeploymentWith(t, newTestDeploymentResource(srv), readState(7))

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Deployment read error.", e.Summary())
			assert.Contains(t, e.Detail(), "certificate '7'")
			assert.Contains(t, e.Detail(), tc.wantDetail)
			assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
			assert.Zero(t, log.count(http.MethodGet, "/Inventory"), "nothing is decided without the certificate")
		})
	}
}

// An OAuth token endpoint that answers 404 fails the read with "... cannot fetch token: 404 Not Found". Before
// the fix a refresh removed every deployment from state.
func TestUnitDeploymentRead_CertificateLookupOAuthToken404KeepsStateWithError(t *testing.T) {
	var log deployRequestLog
	srv := certLookupCommand(t, certAnswer{status: http.StatusOK, contentType: "application/json", body: `{"Id":7}`}, &log)
	res := deploymentResourceWithHTTPClient(srv.URL, oauthToken404HTTPClient(t))

	resp, before := readDeploymentWith(t, res, readState(7))

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Deployment read error.", e.Summary())
	assert.Contains(t, e.Detail(), "cannot fetch token: 404 Not Found")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
	assert.Zero(t, log.count(http.MethodGet, ""), "no request may reach Command without a token")
}

// Transport failures: certificate 404 behind a Command that refuses connections (the error's URL ends in
// "/Certificates/404", which isNotFoundError's standalone-404 match takes for a status code), and a forward
// proxy that refuses the CONNECT with 404 (Go reports "Not Found"). Before the fix both dropped the state.
func TestUnitDeploymentRead_CertificateLookupTransportErrorKeepsStateWithError(t *testing.T) {
	t.Run("connection refused, certificate 404", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.NotFoundHandler())
		srv.Close() // nothing listens any more: every request fails with "connection refused"

		resp, before := readDeploymentWith(t, newTestDeploymentResource(srv), readState(404))

		e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
		assert.Equal(t, "Deployment read error.", e.Summary())
		assert.Contains(t, e.Detail(), "/Certificates/404")
	})
	t.Run("proxy refuses CONNECT with 404", func(t *testing.T) {
		res := deploymentResourceWithHTTPClient(commandHostBehindFailingAuth, proxyConnect404HTTPClient(t))

		resp, before := readDeploymentWith(t, res, readState(7))

		e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
		assert.Equal(t, "Deployment read error.", e.Summary())
		assert.Contains(t, e.Detail(), "Not Found")
	})
}

// Command's own answer for a missing certificate (a JSON 404 "Unable to find 'Certificate' with Id ...") still
// removes the deployment from state with a warning.
func TestUnitDeploymentRead_CertificateLookupCommandNotFoundStillRemovesState(t *testing.T) {
	var log deployRequestLog
	srv := certLookupCommand(t, certAnswer{status: http.StatusNotFound, contentType: "application/json", body: commandCertificateNotFoundBody}, &log)

	resp, _ := readDeploymentWith(t, newTestDeploymentResource(srv), readState(7))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a certificate Command reports missing takes the deployment out of state")
	assert.Equal(t, []string{"Certificate deployment not found."}, warningSummaries(resp.Diagnostics))
	assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), "Unable to find 'Certificate' with Id '7'")
	assert.Zero(t, log.count(http.MethodGet, "/Inventory"))
}
