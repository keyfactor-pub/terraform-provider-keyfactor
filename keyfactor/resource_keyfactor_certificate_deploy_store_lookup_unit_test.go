package keyfactor

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Bug class: a failed lookup taken as "the object is gone", which drops the deployment from state without a
// removal job and leaves the certificate (and its key) in the store, untracked. Only Command's own answer for a
// missing object may do that. These tests feed the provider failures that LOOK like a not-found but are not
// Command's: a proxy's or IIS's 404 page, a JSON 404 from something that is not Command, an OAuth token
// endpoint that answers 404 (every request fails alike, so every deployment would go at once), and a transport
// error whose text says "Not Found" (a forward proxy refusing CONNECT). The helpers below are shared by the
// deployment's Delete and Read tests of this class.

// ---- seams ----

// deploymentResourceWithHTTPClient builds the resource against host with the given HTTP client, so a test
// can put the production OAuth transport, or a forward proxy, between the provider and the fake Command.
func deploymentResourceWithHTTPClient(host string, hc *http.Client) resourceCommandCertificateDeployment {
	ctx := context.Background()
	auth := &mockTemplateAuthConfig{
		serverConfig: &auth_providers.Server{Host: host, APIPath: "/KeyfactorAPI", SkipTLSVerify: true},
		httpClient:   hc,
	}
	p := fastPolicy
	return resourceCommandCertificateDeployment{
		p:      provider{configured: true, client: api.NewKeyfactorClientWithAuth(auth, &ctx)},
		policy: &p,
	}
}

// oauthToken404HTTPClient is the HTTP client the provider uses for OAuth (keyfactor-auth-client-go's
// CommandConfigOauth), configured with a token URL that answers 404, as a mistyped token URL or an identity
// provider path that moved does. Every request then fails before it reaches Command, with
// "... failed to retrieve OAuth token: oauth2: cannot fetch token: 404 Not Found ...", which carries no HTTP
// status the provider can read but does contain "not found". The settings that would otherwise come from the
// environment are pinned so a developer's KEYFACTOR_* variables cannot change the client.
func oauthToken404HTTPClient(t *testing.T) *http.Client {
	t.Helper()
	tokenSrv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(tokenSrv.Close)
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
		TokenURL:     tokenSrv.URL + "/oauth2/token",
		Scopes:       []string{"openid"},
	}
	hc, err := cfg.GetHttpClient()
	require.NoError(t, err)
	return hc
}

// proxyConnect404HTTPClient sends every request through a forward proxy that refuses the CONNECT with
// 404. Go's transport reports that as the error "Not Found" (only the status text), wrapped in the request's
// *url.Error: a transport failure whose text is a not-found, with no HTTP status from Command.
func proxyConnect404HTTPClient(t *testing.T) *http.Client {
	t.Helper()
	proxy := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(proxy.Close)
	u, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(u),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test-only fake endpoint
	}}
}

// commandHostBehindFailingAuth is the host given to the provider when the request never gets past the HTTP
// client (OAuth or proxy failure): nothing may be listening there.
const commandHostBehindFailingAuth = "https://command.invalid"

// storeReadAnswer is how lookupCommand answers GET CertificateStores/{id}.
type storeReadAnswer struct {
	status      int
	contentType string
	body        string
}

// lookupCommand stands in for Command (or for what sits in front of it) with a configurable answer to the
// store read. Everything else answers the way the store-gone fake does, so a request the provider should not
// make shows up in log rather than failing the test for an unrelated reason.
func lookupCommand(t *testing.T, store storeReadAnswer, log *deployRequestLog) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, nil)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			w.Header().Set("Content-Type", store.contentType)
			w.WriteHeader(store.status)
			_, _ = w.Write([]byte(store.body))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: 7, Thumbprint: "AABBCC"})
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// deleteDeploymentWith runs Delete on res for state and returns the response and the state it started from.
func deleteDeploymentWith(t *testing.T, res resourceCommandCertificateDeployment, state CommandCertificateDeployment) (*tfsdk.DeleteResourceResponse, tfsdk.State) {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, state)
	resp := &tfsdk.DeleteResourceResponse{State: st}
	require.NotPanics(t, func() { res.Delete(ctx, tfsdk.DeleteResourceRequest{State: st}, resp) })
	return resp, st
}

// requireKeptWithOneError asserts the operation kept the prior state and failed with exactly one error, which
// it returns.
func requireKeptWithOneError(t *testing.T, diags diag.Diagnostics, before, after tfsdk.State) diag.Diagnostic {
	t.Helper()
	require.Len(t, diags.Errors(), 1, "%v", diags)
	require.False(t, after.Raw.IsNull(), "the deployment must stay in state: %v", diags)
	assert.True(t, before.Raw.Equal(after.Raw), "the prior state must be kept unchanged")
	return diags.Errors()[0]
}

// ---- Delete: the store read ----

// iisNotFoundPage is IIS's static 404 page, what a wrong API path (or a site without the Keyfactor API
// application) answers with.
const iisNotFoundPage = `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-strict.dtd">
<html xmlns="http://www.w3.org/1999/xhtml"><head><title>404 - File or directory not found.</title></head>
<body><div id="header"><h1>Server Error</h1></div><div id="content"><div class="content-container"><fieldset>
<h2>404 - File or directory not found.</h2>
<h3>The resource you are looking for might have been removed, had its name changed, or is temporarily unavailable.</h3>
</fieldset></div></div></body></html>`

// A store read whose 404 (or not-found wording) is not Command's own answer for a missing store says nothing
// about the store: Delete keeps the deployment, with an error, and submits no removal. Before the fix every
// one of these took the "store is gone" path (a warning, the deployment dropped from state, no removal job).
func TestUnitDeploymentDelete_StoreLookupNotConfirmedGoneKeepsStateWithError(t *testing.T) {
	cases := map[string]struct {
		answer     storeReadAnswer
		wantDetail string
	}{
		"IIS 404 page (wrong API path)": {
			answer:     storeReadAnswer{status: http.StatusNotFound, contentType: "text/html", body: iisNotFoundPage},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
		"reverse proxy 404 page": {
			answer: storeReadAnswer{
				status: http.StatusNotFound, contentType: "text/html",
				body: `<html><head><title>404 Not Found</title></head><body><center><h1>404 Not Found</h1></center><hr><center>nginx</center></body></html>`,
			},
			wantDetail: "404 - Unknown error connecting to Keyfactor",
		},
		"JSON 404 that is not Command's store answer": {
			answer:     storeReadAnswer{status: http.StatusNotFound, contentType: "application/json", body: `{"Message":"The requested resource was not found."}`},
			wantDetail: "The requested resource was not found.",
		},
		"Command's store wording on a non-404 status": {
			answer:     storeReadAnswer{status: http.StatusInternalServerError, contentType: "application/json", body: commandStoreNotFoundBody},
			wantDetail: "Unable to locate a certificate store",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var log deployRequestLog
			srv := lookupCommand(t, tc.answer, &log)

			resp, before := deleteDeploymentWith(t, newTestDeploymentResource(srv), deleteState())

			e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
			assert.Equal(t, "Certificate store lookup error.", e.Summary())
			assert.Contains(t, e.Detail(), "'store-1'")
			assert.Contains(t, e.Detail(), "certificate '7' with alias 'alias'")
			assert.Contains(t, e.Detail(), "No removal job was submitted")
			assert.Contains(t, e.Detail(), "terraform state rm")
			assert.Contains(t, e.Detail(), tc.wantDetail)
			assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
			assert.Equal(t, 1, log.count(http.MethodGet, "/CertificateStores/store-1"))
			assert.Zero(t, log.count(http.MethodPost, ""), "no removal may be submitted on an unconfirmed store lookup")
		})
	}
}

// An OAuth token endpoint that answers 404 fails the store read with "... cannot fetch token: 404 Not Found":
// nothing reached Command, so the store is not known to be gone. Before the fix, destroy dropped every
// deployment from state with "Certificate store not found." and removed nothing.
func TestUnitDeploymentDelete_StoreLookupOAuthToken404KeepsStateWithError(t *testing.T) {
	var log deployRequestLog
	srv := lookupCommand(t, storeReadAnswer{status: http.StatusOK, contentType: "application/json", body: `{}`}, &log)
	res := deploymentResourceWithHTTPClient(srv.URL, oauthToken404HTTPClient(t))

	resp, before := deleteDeploymentWith(t, res, deleteState())

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Certificate store lookup error.", e.Summary())
	assert.Contains(t, e.Detail(), "cannot fetch token: 404 Not Found", "the OAuth failure must be shown as it is")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
	assert.Zero(t, log.count(http.MethodGet, ""), "no request may reach Command without a token")
	assert.Zero(t, log.count(http.MethodPost, ""))
}

// A transport failure whose text is a not-found (a forward proxy refusing the CONNECT with 404: Go reports
// "Not Found") is not a missing store either.
func TestUnitDeploymentDelete_StoreLookupTransportNotFoundKeepsStateWithError(t *testing.T) {
	res := deploymentResourceWithHTTPClient(commandHostBehindFailingAuth, proxyConnect404HTTPClient(t))

	resp, before := deleteDeploymentWith(t, res, deleteState())

	e := requireKeptWithOneError(t, resp.Diagnostics, before, resp.State)
	assert.Equal(t, "Certificate store lookup error.", e.Summary())
	assert.Contains(t, e.Detail(), "Not Found")
	assert.Empty(t, resp.Diagnostics.Warnings(), "%v", resp.Diagnostics)
}

// Command's own answer for a missing store (a JSON 404 with "Unable to locate a certificate store ...") is
// still a gone store: a warning, the deployment leaves state, and no removal job is submitted.
func TestUnitDeploymentDelete_StoreLookupCommandNotFoundStillRemovesState(t *testing.T) {
	var log deployRequestLog
	srv := lookupCommand(t, storeReadAnswer{status: http.StatusNotFound, contentType: "application/json", body: commandStoreNotFoundBody}, &log)

	resp, _ := deleteDeploymentWith(t, newTestDeploymentResource(srv), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a store Command reports missing takes the deployment out of state")
	require.Len(t, resp.Diagnostics.Warnings(), 1, "%v", resp.Diagnostics)
	w := resp.Diagnostics.Warnings()[0]
	assert.Equal(t, "Certificate store not found.", w.Summary())
	assert.Contains(t, w.Detail(), "Command responded: Unable to locate a certificate store")
	assert.Zero(t, log.count(http.MethodPost, ""), "no removal may be submitted to a store that is gone")
}
