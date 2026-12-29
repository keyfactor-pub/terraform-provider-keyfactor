package keyfactor

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"
	"github.com/stretchr/testify/require"
)

// The tests in this file check that, with Kerberos, Configure logs in once and
// shares that login with keyfactor-go-client and SDK v1 and v2: the three
// clients hold the provider's own CommandAuthConfigKerberos, so one Configure
// makes one AS exchange (password or keytab) and one TGS exchange, however many
// requests the clients send afterwards. They also check that request_timeout
// still bounds every client's requests, that a ccache never contacts the KDC,
// that wrong credentials fail after one AS exchange, and that basic auth and
// OAuth still build a separate auth config per client library.
//
// They use the fake KDC and the SPNEGO-verifying fake Command server from
// provider_kerberos_unit_test.go.

// requireSharedKerberosConfig checks that keyfactor-go-client, SDK v1 and SDK
// v2 all hold the same *auth_providers.CommandAuthConfigKerberos, and returns
// it.
func requireSharedKerberosConfig(t *testing.T, p *provider) *auth_providers.CommandAuthConfigKerberos {
	t.Helper()
	require.True(t, p.configured, "provider is not marked configured")
	require.NotNil(t, p.client, "keyfactor-go-client client")
	require.NotNil(t, p.sdkClient, "SDK client")
	shared, ok := p.client.AuthClient.(*auth_providers.CommandAuthConfigKerberos)
	require.Truef(t, ok, "keyfactor-go-client auth config is %T, want *auth_providers.CommandAuthConfigKerberos", p.client.AuthClient)
	require.NotNil(t, shared, "keyfactor-go-client auth config")
	for name, auth := range map[string]interface{}{
		"SDK v1": p.sdkClient.V1.AuthClient,
		"SDK v2": p.sdkClient.V2.AuthClient,
	} {
		k, isKrb := auth.(*auth_providers.CommandAuthConfigKerberos)
		require.Truef(t, isKrb, "%s auth config is %T, want *auth_providers.CommandAuthConfigKerberos", name, auth)
		require.Samef(t, shared, k, "%s does not share keyfactor-go-client's Kerberos config", name)
	}
	return shared
}

// krbTestLoginAttrs returns the provider attributes for a Kerberos login as
// krbTestUser against cmd, with the KDC in krb5Conf. The caller adds
// kerberos_password or kerberos_keytab.
func krbTestLoginAttrs(cmd *krbTestCommand, krb5Conf string) map[string]tftypes.Value {
	return map[string]tftypes.Value{
		"hostname":               krbTestString(cmd.host),
		"api_path":               krbTestString(krbTestAPIPath),
		"command_ca_certificate": krbTestString(cmd.caPath),
		"kerberos_realm":         krbTestString(krbTestRealm),
		"kerberos_username":      krbTestString(krbTestUser),
		"kerberos_config":        krbTestString(krb5Conf),
		// The service keytab only has this SPN. Derived from the host, the SPN
		// would be HTTP/127.0.0.1.
		"kerberos_spn": krbTestString(krbTestSPN),
	}
}

// TestUnitProviderConfigure_Kerberos_OneLoginSharedByAllClients configures the
// provider with Kerberos password and keytab credentials and checks that:
//
//   - keyfactor-go-client, SDK v1 and SDK v2 all hold the provider's own
//     Kerberos config;
//   - one Configure makes exactly one AS exchange and one TGS exchange, and
//     checks the credentials against Command once (Status/Endpoints);
//   - one request through each client afterwards still leaves it at one AS and
//     one TGS exchange: the three clients use the TGT and the service ticket of
//     the provider's login;
//   - every request Command receives carries a Negotiate token that verifies.
func TestUnitProviderConfigure_Kerberos_OneLoginSharedByAllClients(t *testing.T) {
	for _, mode := range []string{"password", "keytab"} {
		t.Run(mode, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestCommand(t, serviceKT)
			krb5Conf := writeKrbTestConf(t, kdc.addr)

			attrs := krbTestLoginAttrs(cmd, krb5Conf)
			want := krbTestWant{
				host:     cmd.host,
				caPath:   cmd.caPath,
				username: krbTestUser,
				realm:    krbTestRealm,
				config:   krb5Conf,
				spn:      krbTestSPN,
			}
			if mode == "keytab" {
				want.keytab = writeKrbTestKeytab(t, krbTestUser, krbTestPassword)
				attrs["kerberos_keytab"] = krbTestString(want.keytab)
			} else {
				want.password = krbTestPassword
				attrs["kerberos_password"] = krbTestString(krbTestPassword)
			}

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
			requireSharedKerberosConfig(t, p)
			requireLibraryKerberosConfigs(t, p, want)

			t.Logf("after Configure: %d AS exchanges, %d TGS exchanges, %d Status/Endpoints requests",
				kdc.asReqCount(), kdc.tgsReqCount(), cmd.countAuthed("/Status/Endpoints"))
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges (KDC logins) for one Configure")
			require.Equal(t, 1, kdc.tgsReqCount(), "TGS exchanges (service tickets) for one Configure")
			require.Equal(t, 1, cmd.countAuthed("/Status/Endpoints"),
				"Configure checked its credentials against Command more than once: a client library authenticated on its own")

			sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
			cmd.requireEveryRequestNegotiated(t)
			t.Logf("after one request through each client: %d AS exchanges, %d TGS exchanges",
				kdc.asReqCount(), kdc.tgsReqCount())
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges after one request through each client")
			require.Equal(t, 1, kdc.tgsReqCount(), "TGS exchanges after one request through each client")
		})
	}
}

// startKrbTestStallingCommand starts a fake Command server like
// startKrbTestCommand, but every SPNEGO-verified request except
// Status/Endpoints (which Configure's credential check uses) waits delay before
// it is answered, or until the client gives up. A request is recorded in
// authed before it waits.
func startKrbTestStallingCommand(t *testing.T, serviceKT *keytab.Keytab, delay time.Duration) *krbTestCommand {
	t.Helper()
	c := &krbTestCommand{}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.authed = append(c.authed, r.URL.Path)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/Status/Endpoints") {
			w.Header().Set("x-keyfactor-product-version", "25.5.0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`["endpoint1"]`))
			return
		}
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		if strings.HasSuffix(r.URL.Path, "/Status/HealthCheck") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	})
	spnegoHandler := spnego.SPNEGOKRB5Authenticate(inner, serviceKT)
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, krbTestRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization")})
		c.mu.Unlock()
		spnegoHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(c.srv.Close)

	c.host = strings.TrimPrefix(c.srv.URL, "https://")
	c.caPath = writeKrbTestServerCA(t, c.srv)
	return c
}

// writeKrbTestServerCA writes srv's self-signed certificate to a PEM file, for
// command_ca_certificate.
func writeKrbTestServerCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "command-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile(p, caPEM, 0o600))
	return p
}

// TestUnitProviderConfigure_Kerberos_RequestTimeoutBoundsEveryClient checks
// that request_timeout still bounds Kerberos requests from keyfactor-go-client,
// SDK v1 and SDK v2 now that they share the provider's Kerberos config (and its
// one SPNEGO transport). Command answers Configure's credential check at once
// and stalls every later request for requestTimeoutServerDelay:
//
//   - request_timeout = requestTimeoutShort: each client's request fails with a
//     timeout within requestTimeoutFailFastBound, and the next client's request
//     still gets through SPNEGO, so a timed-out request does not break the
//     shared transport;
//   - request_timeout = requestTimeoutGenerous (control): each request
//     succeeds after the delay, so the failures above come from the timeout.
//
// Neither case logs in to the KDC again.
func TestUnitProviderConfigure_Kerberos_RequestTimeoutBoundsEveryClient(t *testing.T) {
	cases := []struct {
		name        string
		timeout     int64
		wantTimeout bool
	}{
		{name: "short request_timeout cuts requests off", timeout: requestTimeoutShort, wantTimeout: true},
		{name: "generous request_timeout lets requests finish", timeout: requestTimeoutGenerous, wantTimeout: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestStallingCommand(t, serviceKT, requestTimeoutServerDelay)

			attrs := krbTestLoginAttrs(cmd, writeKrbTestConf(t, kdc.addr))
			attrs["kerberos_password"] = krbTestString(krbTestPassword)
			attrs["request_timeout"] = tftypes.NewValue(tftypes.Number, tc.timeout)

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
			shared := requireSharedKerberosConfig(t, p)
			require.EqualValues(t, tc.timeout, shared.HttpClientTimeout, "HttpClientTimeout of the shared Kerberos config")

			goHTTP, err := p.client.AuthClient.GetHttpClient()
			require.NoError(t, err, "keyfactor-go-client AuthClient.GetHttpClient")

			calls := []struct {
				name, pathSuffix string
				call             func() error
			}{
				{
					// Sent with the http.Client the go-client's AuthClient hands
					// out, the one api.Client.sendRequest uses: sendRequest can't
					// reach an IP:port host (see sendKrbTestRequestsThroughClients).
					name:       "keyfactor-go-client GET /Certificates",
					pathSuffix: "/Certificates",
					call: func() error {
						r, gErr := goHTTP.Get(cmd.srv.URL + "/" + krbTestAPIPath + "/Certificates")
						if gErr != nil {
							return gErr
						}
						_, _ = io.Copy(io.Discard, r.Body)
						return r.Body.Close()
					},
				},
				{
					name:       "SDK v1 GET /Status/HealthCheck",
					pathSuffix: "/Status/HealthCheck",
					call: func() error {
						_, e := p.sdkClient.V1.StatusApi.NewGetStatusHealthCheckRequest(ctx).Execute()
						return e
					},
				},
				{
					name:       "SDK v2 GET /Security/Roles",
					pathSuffix: "/Security/Roles",
					call: func() error {
						_, _, e := p.sdkClient.V2.SecurityRolesApi.NewGetSecurityRolesRequest(ctx).Execute()
						return e
					},
				},
			}
			for _, c := range calls {
				start := time.Now()
				callErr := c.call()
				elapsed := time.Since(start)
				t.Logf("%s: request_timeout=%ds, took %s, err=%v", c.name, tc.timeout, elapsed.Round(time.Millisecond), callErr)
				require.Equalf(t, 1, cmd.countAuthed(c.pathSuffix),
					"%s did not get through SPNEGO before it stalled", c.name)
				if tc.wantTimeout {
					require.Errorf(t, callErr, "%s: request_timeout=%ds did not bound a request the server delayed %s",
						c.name, tc.timeout, requestTimeoutServerDelay)
					require.Truef(t, isTimeoutErr(callErr), "%s: want a timeout error, got %v", c.name, callErr)
					require.Lessf(t, elapsed, requestTimeoutFailFastBound,
						"%s: request took %s with request_timeout=%ds; the timeout was not applied", c.name, elapsed, tc.timeout)
					continue
				}
				require.NoErrorf(t, callErr, "%s: control request with request_timeout=%ds", c.name, tc.timeout)
				require.GreaterOrEqualf(t, elapsed, requestTimeoutServerDelay-100*time.Millisecond,
					"%s: control request returned in %s, before the server delay; the fake server did not stall", c.name, elapsed)
			}
			cmd.requireEveryRequestNegotiated(t)
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges for one Configure and three requests")
		})
	}
}

// TestUnitProviderConfigure_Kerberos_CCacheSharedNoKDC configures the provider
// with only a Kerberos credential cache that holds a service ticket for the SPN
// and checks that the three clients share the provider's Kerberos config, that
// Configure checks the credentials against Command once, that every request
// through each client carries a Negotiate token that verifies, and that the KDC
// is never contacted.
func TestUnitProviderConfigure_Kerberos_CCacheSharedNoKDC(t *testing.T) {
	isolateProviderKerberosEnv(t)
	ctx := context.Background()

	now := time.Now()
	start, end := now.Add(-time.Minute), now.Add(time.Hour)
	clientName := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, krbTestUser)
	serviceKT := newKrbTestServiceKeytab(t)
	krbtgt := "krbtgt/" + krbTestRealm
	kdcKT := keytab.New()
	require.NoError(t, kdcKT.AddEntry(krbtgt, krbTestRealm, "test-only-krbtgt-key", now, 1, etypeID.AES256_CTS_HMAC_SHA1_96))
	tgt, tgtKey := newKrbTestTicket(t, kdcKT, clientName, types.NewPrincipalName(nametype.KRB_NT_SRV_INST, krbtgt), start, end)
	svcTkt, svcKey := newKrbTestTicket(t, serviceKT, clientName, types.NewPrincipalName(nametype.KRB_NT_SRV_INST, krbTestSPN), start, end)
	ccachePath := writeKrbTestCCache(t, clientName, []krbTestCCacheEntry{
		{ticket: tgt, sessionKey: tgtKey, start: start, end: end},
		{ticket: svcTkt, sessionKey: svcKey, start: start, end: end},
	})

	kdcAddr, kdcConns := startKrbTestCountingKDC(t)
	krb5Conf := writeKrbTestConf(t, kdcAddr)
	cmd := startKrbTestCommand(t, serviceKT)

	p, resp := configureKrbTestProvider(t, ctx, map[string]tftypes.Value{
		"hostname":               krbTestString(cmd.host),
		"api_path":               krbTestString(krbTestAPIPath),
		"command_ca_certificate": krbTestString(cmd.caPath),
		"kerberos_ccache":        krbTestString(ccachePath),
		"kerberos_config":        krbTestString(krb5Conf),
		"kerberos_spn":           krbTestString(krbTestSPN),
	})
	require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
	shared := requireSharedKerberosConfig(t, p)
	require.Equal(t, ccachePath, shared.CCachePath, "CCachePath of the shared Kerberos config")
	require.Equal(t, 1, cmd.countAuthed("/Status/Endpoints"),
		"Configure checked its credentials against Command more than once: a client library authenticated on its own")

	sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
	cmd.requireEveryRequestNegotiated(t)
	t.Logf("KDC connections for one Configure and three requests: %d", kdcConns.Load())
	require.Zero(t, kdcConns.Load(), "a ccache with a valid service ticket must not contact the KDC")
}

// TestUnitProviderConfigure_Kerberos_WrongCredentialsFailAfterOneLogin checks
// that a wrong Kerberos password, and a keytab made from a wrong password, fail
// Configure after exactly one AS exchange, without building any client and
// without contacting Command. Repeated failed logins can lock an Active
// Directory account. (A real KDC answers a wrong key with
// KDC_ERR_PREAUTH_FAILED; this fake doesn't ask for pre-authentication, so the
// client fails to decrypt the AS-REP instead.)
func TestUnitProviderConfigure_Kerberos_WrongCredentialsFailAfterOneLogin(t *testing.T) {
	const wrongPassword = "test-only-wrong-password"
	for _, mode := range []string{"password", "keytab"} {
		t.Run(mode, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestCommand(t, serviceKT)

			attrs := krbTestLoginAttrs(cmd, writeKrbTestConf(t, kdc.addr))
			if mode == "keytab" {
				attrs["kerberos_keytab"] = krbTestString(writeKrbTestKeytab(t, krbTestUser, wrongPassword))
			} else {
				attrs["kerberos_password"] = krbTestString(wrongPassword)
			}

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.True(t, resp.Diagnostics.HasError(), "Configure succeeded with wrong Kerberos credentials")
			require.False(t, p.configured, "provider is marked configured after a failed Kerberos login")
			require.Nil(t, p.client, "keyfactor-go-client client was built after a failed Kerberos login")
			require.Nil(t, p.sdkClient, "SDK client was built after a failed Kerberos login")
			t.Logf("wrong %s: %d AS exchanges, %d TGS exchanges", mode, kdc.asReqCount(), kdc.tgsReqCount())
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges for one Configure with wrong credentials")
			require.Zero(t, kdc.tgsReqCount(), "TGS exchanges for one Configure with wrong credentials")
			seen, _ := cmd.snapshot()
			require.Empty(t, seen, "Command was contacted although the Kerberos login failed")
		})
	}
}

// basicOAuthTestCommand is a fake Command server and OAuth token endpoint that
// counts the requests it receives by path suffix.
type basicOAuthTestCommand struct {
	srv *httptest.Server
	mu  sync.Mutex
	// paths holds the path of every request received.
	paths []string
}

func startBasicOAuthTestCommand(t *testing.T) *basicOAuthTestCommand {
	t.Helper()
	c := &basicOAuthTestCommand{}
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.paths = append(c.paths, r.URL.Path)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			_, _ = w.Write([]byte(`{"access_token":"fake-test-token","token_type":"Bearer","expires_in":3600}`))
		case strings.HasSuffix(r.URL.Path, "/Status/Endpoints"):
			w.Header().Set("x-keyfactor-product-version", "25.5.0")
			_, _ = w.Write([]byte(`["endpoint1"]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *basicOAuthTestCommand) count(suffix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range c.paths {
		if strings.HasSuffix(p, suffix) {
			n++
		}
	}
	return n
}

// TestUnitProviderConfigure_BasicAndOAuthBuildSeparateClients checks that basic
// auth and OAuth are not affected by the shared Kerberos login: Configure still
// builds the clients with api.NewKeyfactorClient and keyfactor.NewAPIClient, so
// keyfactor-go-client, SDK v1 and SDK v2 each hold their own auth config of the
// expected type, and each of those constructors checks its credentials against
// Command: one Status/Endpoints request for the provider's own check and one
// each for keyfactor-go-client, SDK v1 and SDK v2.
func TestUnitProviderConfigure_BasicAndOAuthBuildSeparateClients(t *testing.T) {
	const wantStatusEndpoints = 4
	cases := []struct {
		name     string
		attrs    func(srv *httptest.Server) map[string]tftypes.Value
		wantType interface{}
	}{
		{
			name: "basic",
			attrs: func(srv *httptest.Server) map[string]tftypes.Value {
				return map[string]tftypes.Value{
					"username": krbTestString("user"),
					"password": krbTestString("test-only-basic-password"),
					"domain":   krbTestString("domain"),
				}
			},
			wantType: &auth_providers.CommandAuthConfigBasic{},
		},
		{
			name: "oauth",
			attrs: func(srv *httptest.Server) map[string]tftypes.Value {
				return map[string]tftypes.Value{
					"client_id":     krbTestString("client-id"),
					"client_secret": krbTestString("test-only-client-secret"),
					"token_url":     krbTestString(srv.URL + "/token"),
				}
			},
			wantType: &auth_providers.CommandConfigOauth{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			cmd := startBasicOAuthTestCommand(t)

			attrs := tc.attrs(cmd.srv)
			attrs["hostname"] = krbTestString(cmd.srv.URL)
			attrs["api_path"] = krbTestString(krbTestAPIPath)
			attrs["skip_tls_verify"] = krbTestBool(true)

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
			require.True(t, p.configured, "provider is not marked configured")
			require.NotNil(t, p.client, "keyfactor-go-client client")
			require.NotNil(t, p.sdkClient, "SDK client")

			auths := []struct {
				name string
				auth interface{}
			}{
				{"keyfactor-go-client", p.client.AuthClient},
				{"SDK v1", p.sdkClient.V1.AuthClient},
				{"SDK v2", p.sdkClient.V2.AuthClient},
			}
			for i, a := range auths {
				require.IsTypef(t, tc.wantType, a.auth, "%s auth config", a.name)
				for _, other := range auths[:i] {
					require.NotSamef(t, other.auth, a.auth, "%s and %s share an auth config", other.name, a.name)
				}
			}
			t.Logf("%s Configure: %d Status/Endpoints requests, %d token requests",
				tc.name, cmd.count("/Status/Endpoints"), cmd.count("/token"))
			require.Equal(t, wantStatusEndpoints, cmd.count("/Status/Endpoints"),
				"Status/Endpoints requests for one Configure: the provider's check plus one per client library")
		})
	}
}
