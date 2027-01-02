package keyfactor

import (
	"context"
	"net/http"
	"net/http/httptest"

	auth_providers "github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	sdkclient "github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
)

// inProcessTransport is an http.RoundTripper that answers every request by
// calling an http.Handler directly, in the caller's goroutine. Nothing is
// bound to a port and nothing touches the network, so tests built on it run
// where the loopback listener an httptest.Server needs is unavailable (a
// sandbox that blocks binding a local port, for one).
//
// The handler sees the client's request as sent: URL path and query, method,
// headers and body.
type inProcessTransport struct {
	handler http.Handler
}

func (t inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// inProcessAuth implements the auth interface both the legacy api.Client and
// the SDK client take, backed by an inProcessTransport. The host is never
// resolved: the transport short-circuits before any dial.
type inProcessAuth struct {
	httpClient *http.Client
	server     *auth_providers.Server
}

func (a *inProcessAuth) Authenticate() error                     { return nil }
func (a *inProcessAuth) GetHttpClient() (*http.Client, error)    { return a.httpClient, nil }
func (a *inProcessAuth) GetServerConfig() *auth_providers.Server { return a.server }
func (a *inProcessAuth) GetCommandVersion() string               { return "25.5.0.0" }

// newInProcessLegacyClient returns an api.Client (keyfactor-go-client v3) whose
// requests are answered by handler. The legacy client wants a scheme-prefixed
// Host plus an explicit APIPath, so routes are registered under
// /KeyfactorAPI/....
func newInProcessLegacyClient(handler http.Handler) *api.Client {
	ctx := context.Background()
	return api.NewKeyfactorClientWithAuth(&inProcessAuth{
		httpClient: &http.Client{Transport: inProcessTransport{handler: handler}},
		server: &auth_providers.Server{
			Host:    "https://command.invalid",
			APIPath: "KeyfactorAPI",
		},
	}, &ctx)
}

// newInProcessSDKClient returns a keyfactor-go-client-sdk client whose requests
// are answered by handler. The SDK client wants a bare host (it adds the scheme
// itself), and also routes under /KeyfactorAPI/....
func newInProcessSDKClient(handler http.Handler) *sdkclient.APIClient {
	return sdkclient.NewAPIClientWithAuth(&inProcessAuth{
		httpClient: &http.Client{Transport: inProcessTransport{handler: handler}},
		server: &auth_providers.Server{
			Host:    "command.invalid",
			APIPath: "KeyfactorAPI",
		},
	})
}
