package keyfactor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Bug class: a failed lookup taken as "the object is gone" (see resource_keyfactor_certificate_deploy_store_lookup_unit_test.go).
// Here: Delete's removal call (removeCertificateAliasFromStore), which reads the certificate and then submits
// the removal. When either failed with an isNotFoundError ("not found" / "does not exist" / "unable to find"
// text on any status, a transport error whose URL holds certificate id 404, an OAuth token endpoint's 404),
// Delete dropped the deployment from state with a warning and no removal job. Only Command's own not-found
// may do that: deploymentCertificateConfirmedGone for the certificate read, a typed 404 with Command's store or
// certificate wording for the removal request.

// removalErrorCommand stands in for Command for a Delete that reaches the removal call: the store reads fine
// (afterStoreRead, if set, runs once the store read is answered), the inventory lists nothing, GET
// Certificates/{id} answers cert (nil: the certificate) and POST CertificateStores/Certificates/Remove answers
// remove. Every request is logged.
type removalErrorCommand struct {
	cert           *certAnswer
	remove         certAnswer
	afterStoreRead func()

	log deployRequestLog
}

func (f *removalErrorCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	answer := func(w http.ResponseWriter, a certAnswer) {
		w.Header().Set("Content-Type", a.contentType)
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.log.add(r)
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Certificates/Remove"):
			answer(w, f.remove)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, nil)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			if f.cert != nil {
				answer(w, *f.cert)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":7,"Thumbprint":"AABBCC"}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":"store-1","ClientMachine":"` + fakeStoreMachine + `","StorePath":"` + fakeStorePath + `"}`))
			if f.afterStoreRead != nil {
				f.afterStoreRead()
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// refusedRemoval answers the removal request with a status the tests do not exercise, so a test whose removal
// must not be submitted fails on the POST count rather than on what follows a submission.
var refusedRemoval = certAnswer{status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"removal refused"}`}

// oauthHTTPClientForTokenURL is the provider's OAuth HTTP client (keyfactor-auth-client-go's
// CommandConfigOauth) for tokenURL, with the settings that could come from the environment pinned.
func oauthHTTPClientForTokenURL(t *testing.T, tokenURL string) *http.Client {
	t.Helper()
	t.Setenv(auth_providers.EnvKeyfactorAccessToken, "")
	t.Setenv(auth_providers.EnvKeyfactorCACert, "")
	t.Setenv(auth_providers.EnvKeyfactorSkipVerify, "true")
	cfg := &auth_providers.CommandConfigOauth{
		CommandAuthConfig: auth_providers.CommandAuthConfig{
			CommandHostName:   "command.invalid",
			CommandPort:       443,
			CommandAPIPath:    "KeyfactorAPI",
			HttpClientTimeout: 10,
			SkipVerify:        true,
		},
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		TokenURL:     tokenURL,
		Scopes:       []string{"openid"},
	}
	hc, err := cfg.GetHttpClient()
	require.NoError(t, err)
	return hc
}

// tokenEndpointThatBreaks issues tokens until broken is set, then answers 404, as an identity provider whose
// token path goes away during a destroy does. The tokens expire at once (expires_in is below the OAuth
// library's 10s refresh margin), so every request to Command fetches a new one.
func tokenEndpointThatBreaks(t *testing.T) (tokenURL string, broken *atomic.Bool) {
	t.Helper()
	broken = &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"test-token","token_type":"Bearer","expires_in":1}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/oauth2/token", broken
}

// ---- the certificate read of the removal call ----

// The removal call's certificate read fails in a way that does not show the certificate is gone: the deployment
// is kept, with an error, and no removal is submitted. Before the fix the first two cases dropped it from state.
func TestUnitDeploymentDelete_RemovalCertificateReadNotConfirmedGoneKeepsStateWithError(t *testing.T) {
	cases := map[string]struct {
		cert       certAnswer
		wantDetail string
	}{
		"not-found wording on a 500": {
			cert:       certAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: `{"Message":"Certificate not found in cache."}`},
			wantDetail: "Certificate not found in cache.",
		},
		"does-not-exist wording on a 400": {
			cert:       certAnswer{status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"The requested collection does not exist."}`},
			wantDetail: "does not exist",
		},
		// An error before the fix too; it guards the strict check.
		"IIS 404 page (wrong API path)": {
			cert:       certAnswer{status: http.StatusNotFound, contentType: "text/html", body: iisNotFoundPage},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cert := tc.cert
			f := &removalErrorCommand{cert: &cert, remove: refusedRemoval}

			resp, before := deleteDeploymentWith(t, newTestDeploymentResource(f.server(t)), deleteState())

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Certificate deployment error", e.Summary())
			assert.Contains(t, e.Detail(), "certificate '7'")
			assert.Contains(t, e.Detail(), tc.wantDetail)
			assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
			assert.Positive(t, f.log.count(http.MethodGet, "/Certificates/7"))
			assert.Zero(t, f.log.count(http.MethodPost, ""), "no removal may be submitted without the certificate")
		})
	}
}

// The OAuth token endpoint starts answering 404 after the store read: the removal call's certificate read
// fails with "... cannot fetch token: 404 Not Found" and nothing more reaches Command. Before the fix the
// deployment was dropped from state.
func TestUnitDeploymentDelete_RemovalCertificateReadOAuthToken404KeepsStateWithError(t *testing.T) {
	tokenURL, broken := tokenEndpointThatBreaks(t)
	f := &removalErrorCommand{remove: refusedRemoval, afterStoreRead: func() { broken.Store(true) }}
	srv := f.server(t)
	res := deploymentResourceWithHTTPClient(srv.URL, oauthHTTPClientForTokenURL(t, tokenURL))

	resp, before := deleteDeploymentWith(t, res, deleteState())

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Certificate deployment error", e.Summary())
	assert.Contains(t, e.Detail(), "cannot fetch token: 404 Not Found")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
	assert.Equal(t, 1, f.log.count(http.MethodGet, "/CertificateStores/store-1"), "the store read got a token")
	assert.Zero(t, f.log.count(http.MethodGet, "/Certificates/"), "no certificate read may reach Command without a token")
	assert.Zero(t, f.log.count(http.MethodPost, ""))
}

// Command refuses connections: the store read fails (not a not-found, so the removal is still attempted) and
// the removal call's certificate read fails with an error whose URL ends in "/Certificates/404", which
// isNotFoundError's standalone-404 match takes for a status code. Before the fix the deployment was dropped.
func TestUnitDeploymentDelete_RemovalCertificateReadTransportErrorKeepsStateWithError(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	srv.Close() // nothing listens any more: every request fails with "connection refused"
	st := deleteState()
	st.CertificateId = types.Int64{Value: 404}

	resp, before := deleteDeploymentWith(t, newTestDeploymentResource(srv), st)

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Certificate deployment error", e.Summary())
	assert.Contains(t, e.Detail(), "/Certificates/404")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
}

// Command's own 404 for the certificate still takes the deployment out of state with a warning and no removal.
func TestUnitDeploymentDelete_RemovalCertificateReadCommandNotFoundStillRemovesState(t *testing.T) {
	f := &removalErrorCommand{
		cert:   &certAnswer{status: http.StatusNotFound, contentType: "application/json", body: commandCertificateNotFoundBody},
		remove: refusedRemoval,
	}

	resp, _ := deleteDeploymentWith(t, newTestDeploymentResource(f.server(t)), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a certificate Command reports missing takes the deployment out of state")
	assert.Equal(t, []string{"Certificate deployment not found."}, warningSummaries(resp.Diagnostics))
	assert.Zero(t, f.log.count(http.MethodPost, ""))
}

// ---- the removal request ----

// The removal request fails in a way that is not Command's own not-found: the deployment is kept, with an
// error. Before the fix the first two cases dropped it from state.
func TestUnitDeploymentDelete_RemovalRequestNotConfirmedGoneKeepsStateWithError(t *testing.T) {
	cases := map[string]struct {
		remove     certAnswer
		wantDetail string
	}{
		"does-not-exist wording on a 500": {
			remove:     certAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: `{"Message":"Certificate store with id 'store-1' does not exist."}`},
			wantDetail: "does not exist",
		},
		"not-found wording on a 400": {
			remove:     certAnswer{status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"The alias was not found in the certificate store."}`},
			wantDetail: "was not found",
		},
		// The last two were errors before the fix too; they guard the strict check.
		"IIS 404 page (wrong API path)": {
			remove:     certAnswer{status: http.StatusNotFound, contentType: "text/html", body: iisNotFoundPage},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
		"agent-shaped not-found on a 404": {
			remove:     certAnswer{status: http.StatusNotFound, contentType: "application/json", body: `{"Message":"Agent with id of '00000000-0000-0000-0000-000000000000' does not exist"}`},
			wantDetail: "Agent with id of",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &removalErrorCommand{remove: tc.remove}

			resp, before := deleteDeploymentWith(t, newTestDeploymentResource(f.server(t)), deleteState())

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Certificate deployment error", e.Summary())
			assert.Contains(t, e.Detail(), tc.wantDetail)
			assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
			assert.Equal(t, 1, f.log.count(http.MethodPost, "/Certificates/Remove"))
		})
	}
}

// Command's own 404 for the removal, about the certificate or about the store, still takes the deployment out
// of state with a warning. The store wording was an error before the fix (isNotFoundError does not match
// "Unable to locate a certificate store ..."); it now counts as a gone store, as on the store read.
func TestUnitDeploymentDelete_RemovalRequestCommandNotFoundRemovesState(t *testing.T) {
	cases := map[string]string{
		"certificate not found": commandCertificateNotFoundBody,
		"store not found":       commandStoreNotFoundBody,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := &removalErrorCommand{remove: certAnswer{status: http.StatusNotFound, contentType: "application/json", body: body}}

			resp, _ := deleteDeploymentWith(t, newTestDeploymentResource(f.server(t)), deleteState())

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.True(t, resp.State.Raw.IsNull(), "Command's 404 for the removal takes the deployment out of state")
			assert.Equal(t, []string{"Certificate deployment not found."}, warningSummaries(resp.Diagnostics))
			assert.Equal(t, 1, f.log.count(http.MethodPost, "/Certificates/Remove"))
		})
	}
}
