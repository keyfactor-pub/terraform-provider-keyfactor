package keyfactor

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/require"
)

// requestTimeoutServerDelay is how long the fake Command server stalls before
// sending response headers on every API endpoint except the ones used during
// authentication. It must be comfortably larger than the short timeout under
// test, so a request that is not bounded by request_timeout is obvious.
const requestTimeoutServerDelay = 4 * time.Second

// requestTimeoutShort is the request_timeout (seconds) that must cut requests
// off; requestTimeoutGenerous is the control value that must let them finish.
const (
	requestTimeoutShort    = 1
	requestTimeoutGenerous = 15
)

// requestTimeoutFailFastBound is the longest a request may take with
// requestTimeoutShort before the test concludes the timeout was not applied.
// It sits between the short timeout and the server delay.
const requestTimeoutFailFastBound = 3 * time.Second

// newSlowCommandServer starts a TLS server that plays both the identity
// provider (POST /token) and Keyfactor Command. Authentication endpoints
// (/token and /Status/Endpoints, which the auth library calls while
// authenticating) answer at once; every other path waits
// requestTimeoutServerDelay before answering, or until the client gives up.
func newSlowCommandServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			_, _ = w.Write([]byte(`{"access_token":"fake-timeout-token","token_type":"Bearer","expires_in":3600}`))
			return
		case strings.HasSuffix(r.URL.Path, "/Status/Endpoints"):
			_, _ = w.Write([]byte(`["endpoint1"]`))
			return
		}
		select {
		case <-time.After(requestTimeoutServerDelay):
		case <-r.Context().Done():
			return
		}
		if strings.HasSuffix(r.URL.Path, "/Status/HealthCheck") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// isTimeoutErr reports whether err is an HTTP client timeout. The SDK and the
// go-client wrap transport errors differently, so both the typed check and the
// message are accepted.
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded")
}

// TestUnitProviderRequestTimeout_BoundsSDKAndGoClientRequests proves that the
// provider's `request_timeout` setting actually bounds HTTP requests, not only
// that the number is copied into a config struct (the existing
// TestUnitGetServerConfig_RequestTimeout* tests cover the copying).
//
// For both auth modes the provider supports offline (OAuth client credentials
// and basic auth), it resolves the server config through the real
// getServerConfig(), builds the two API clients the same way Configure()
// does (api.NewKeyfactorClient and keyfactor.NewAPIClient, which each
// re-authenticate and build their own HTTP client from the Server config),
// then makes one request with each client against an endpoint that stalls
// for requestTimeoutServerDelay:
//
//   - request_timeout = requestTimeoutShort: each request must fail with a
//     timeout well before the server would have answered.
//   - request_timeout = requestTimeoutGenerous (control): each request must
//     succeed, so the failures above are caused by the timeout and not by the
//     fake server.
//
// The SDK path depends on keyfactor-go-client-sdk carrying
// Server.ClientTimeout into the auth config it rebuilds (HttpClientTimeout in
// buildHttpClientV2); without it the SDK client falls back to the 60s default
// and the short-timeout SDK request runs the full server delay.
func TestUnitProviderRequestTimeout_BoundsSDKAndGoClientRequests(t *testing.T) {
	srv := newSlowCommandServer(t)
	// The auth library strips the scheme, so the clients see "127.0.0.1:PORT".
	hostname := srv.URL

	authModes := []struct {
		name string
		cfg  func(timeout int64) *providerData
	}{
		{
			name: "oauth",
			cfg: func(timeout int64) *providerData {
				return &providerData{
					Hostname:       types.String{Value: hostname},
					ApiPath:        types.String{Value: "api"},
					ClientID:       types.String{Value: "client-id"},
					ClientSecret:   types.String{Value: "client-secret"},
					TokenURL:       types.String{Value: srv.URL + "/token"},
					SkipTLSVerify:  types.Bool{Value: true},
					RequestTimeout: types.Int64{Value: timeout},
				}
			},
		},
		{
			name: "basic",
			cfg: func(timeout int64) *providerData {
				return &providerData{
					Hostname:       types.String{Value: hostname},
					ApiPath:        types.String{Value: "api"},
					Username:       types.String{Value: "user"},
					Password:       types.String{Value: "pass"},
					Domain:         types.String{Value: "domain"},
					SkipTLSVerify:  types.Bool{Value: true},
					RequestTimeout: types.Int64{Value: timeout},
				}
			},
		},
	}

	cases := []struct {
		name        string
		timeout     int64
		wantTimeout bool
	}{
		{name: "short request_timeout cuts requests off", timeout: requestTimeoutShort, wantTimeout: true},
		{name: "generous request_timeout lets requests finish", timeout: requestTimeoutGenerous, wantTimeout: false},
	}

	for _, mode := range authModes {
		for _, tc := range cases {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				isolateProviderAuthEnv(t)
				ctx := context.Background()

				srvCfg, diags := (&provider{}).getServerConfig(mode.cfg(tc.timeout), ctx)
				require.False(t, diags.HasError(), "getServerConfig() diagnostics: %v", diags)
				require.EqualValues(t, tc.timeout, srvCfg.ClientTimeout)

				goClient, gErr := api.NewKeyfactorClient(srvCfg, &ctx)
				require.NoError(t, gErr, "api.NewKeyfactorClient")
				sdkClient, sErr := keyfactor.NewAPIClient(srvCfg)
				require.NoError(t, sErr, "keyfactor.NewAPIClient")

				check := func(t *testing.T, path string, call func() error) {
					t.Helper()
					start := time.Now()
					callErr := call()
					elapsed := time.Since(start)
					if tc.wantTimeout {
						require.Error(t, callErr, "%s: request_timeout=%ds did not bound a request the server delayed %s", path, tc.timeout, requestTimeoutServerDelay)
						require.Truef(t, isTimeoutErr(callErr), "%s: want a timeout error, got %v", path, callErr)
						require.Lessf(t, elapsed, requestTimeoutFailFastBound,
							"%s: request took %s with request_timeout=%ds; the timeout was not applied", path, elapsed, tc.timeout)
						return
					}
					require.NoError(t, callErr, "%s: control request with request_timeout=%ds", path, tc.timeout)
					require.GreaterOrEqualf(t, elapsed, requestTimeoutServerDelay-100*time.Millisecond,
						"%s: control request returned in %s, before the server delay; the fake server did not stall", path, elapsed)
				}

				// The go-client request is sent with the client's own
				// *http.Client, the one api.Client.sendRequest uses
				// (Client.getHttpClient caches AuthClient.GetHttpClient()),
				// rather than through a go-client API method:
				// sendRequest url.Parse()s the bare "host:port" hostname,
				// which fails for an IP:port ("first path segment in URL
				// cannot contain colon") before any request is sent, so no
				// go-client method can reach an httptest server.
				goHTTP, hErr := goClient.AuthClient.GetHttpClient()
				require.NoError(t, hErr, "go-client AuthClient.GetHttpClient")
				check(t, "go-client HTTP client GET /api/Agents", func() error {
					req, rErr := http.NewRequest(http.MethodGet, srv.URL+"/api/Agents", nil)
					if rErr != nil {
						return rErr
					}
					resp, dErr := goHTTP.Do(req)
					if dErr != nil {
						return dErr
					}
					_ = resp.Body.Close()
					return nil
				})
				check(t, "SDK v1 GetStatusHealthCheck", func() error {
					_, e := sdkClient.V1.StatusApi.NewGetStatusHealthCheckRequest(ctx).Execute()
					return e
				})
			})
		}
	}
}
