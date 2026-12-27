package keyfactor

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testCA is a throwaway certificate authority that can issue a server
// certificate for 127.0.0.1.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, cn string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// serverCert issues a leaf certificate for 127.0.0.1 signed by the CA.
func (ca *testCA) serverCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// writeFile writes data to a new file in a per-test temporary directory.
func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, data, 0o600))
	return p
}

func startTLSServerWithCA(t *testing.T, ca *testCA, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.serverCert(t)}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

const fakeIdPToken = "fake-idp-access-token"

// fakeOAuthEnv is a fake identity provider (token endpoint) and a fake Keyfactor
// Command API, each served over TLS with a certificate from its own CA.
type fakeOAuthEnv struct {
	commandCA, idpCA *testCA
	command, idp     *httptest.Server
	idpHits          atomic.Int64
	commandHits      atomic.Int64
}

func newFakeOAuthEnv(t *testing.T, commandCA, idpCA *testCA) *fakeOAuthEnv {
	t.Helper()
	env := &fakeOAuthEnv{commandCA: commandCA, idpCA: idpCA}
	env.idp = startTLSServerWithCA(t, idpCA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.idpHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"` + fakeIdPToken + `","token_type":"Bearer","expires_in":3600}`))
	}))
	env.command = startTLSServerWithCA(t, commandCA, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.commandHits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+fakeIdPToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`["endpoint1"]`))
	}))
	return env
}

// config returns an OAuth client-credentials provider configuration for the
// fake environment. TLS verification is explicitly on.
func (e *fakeOAuthEnv) config(t *testing.T) *providerData {
	t.Helper()
	cu, err := url.Parse(e.command.URL)
	require.NoError(t, err)
	return &providerData{
		Hostname:      types.String{Value: cu.Host},
		ApiPath:       types.String{Value: "api"},
		ClientID:      types.String{Value: "client-id"},
		ClientSecret:  types.String{Value: "client-secret"},
		TokenURL:      types.String{Value: e.idp.URL + "/token"},
		SkipTLSVerify: types.Bool{Value: false},
	}
}

// TestUnitGetServerConfig_AuthCACertificate is the regression test for
// `auth_ca_certificate` being accepted but never used: with the Command API and
// the identity provider on different private CAs, authentication only works when
// both CAs are trusted, and a wrong or missing CA must fail closed.
func TestUnitGetServerConfig_AuthCACertificate(t *testing.T) {
	commandCA := newTestCA(t, "command ca")
	idpCA := newTestCA(t, "idp ca")
	otherCA := newTestCA(t, "some other ca")

	commandCAFile := writeFile(t, "command-ca.pem", commandCA.pem)
	idpCAFile := writeFile(t, "idp-ca.pem", idpCA.pem)
	otherCAFile := writeFile(t, "other-ca.pem", otherCA.pem)

	run := func(t *testing.T, env *fakeOAuthEnv, mutate func(*providerData)) (*auth_providers.Server, string, bool) {
		t.Helper()
		isolateProviderAuthEnv(t)
		cfg := env.config(t)
		mutate(cfg)
		srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())
		var sb strings.Builder
		for _, d := range diags {
			sb.WriteString(d.Summary() + " " + d.Detail() + "\n")
		}
		return srvCfg, sb.String(), diags.HasError()
	}

	t.Run("both CAs configured: authentication succeeds and both are trusted", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		srvCfg, text, failed := run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: commandCAFile}
			c.AuthCACertificate = types.String{Value: idpCAFile}
		})
		require.False(t, failed, text)
		assert.EqualValues(t, 1, env.idpHits.Load(), "the token must have been fetched from the identity provider")

		// The Server config handed to the API clients must carry both CAs, so
		// the clients they build (which re-authenticate) trust the IdP as well.
		pool := x509.NewCertPool()
		require.True(t, pool.AppendCertsFromPEM([]byte(srvCfg.CACertPath)), "Server.CACertPath must hold a PEM bundle")
		var blocks int
		for rest := []byte(srvCfg.CACertPath); ; blocks++ {
			var b *pem.Block
			b, rest = pem.Decode(rest)
			if b == nil {
				break
			}
		}
		assert.Equal(t, 2, blocks, "both the command and the auth CA must be in the bundle")
		assert.Contains(t, srvCfg.CACertPath, strings.TrimSpace(string(commandCA.pem)))
		assert.Contains(t, srvCfg.CACertPath, strings.TrimSpace(string(idpCA.pem)))

		// Configure builds the real API clients from this Server config; both
		// authenticate again, so both must be able to verify the identity provider.
		ctx := context.Background()
		_, cErr := api.NewKeyfactorClient(srvCfg, &ctx)
		require.NoError(t, cErr, "the go-client must trust the identity provider using the Server config")
		_, sErr := keyfactor.NewAPIClient(srvCfg)
		require.NoError(t, sErr, "the SDK client must trust the identity provider using the Server config")
	})

	t.Run("auth_ca_certificate is required when the identity provider uses a different CA", func(t *testing.T) {
		// Before the attribute was wired this was the outcome even with it set.
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed := run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: commandCAFile}
		})
		require.True(t, failed, "the identity provider's certificate must not be trusted without its CA")
		assert.Contains(t, strings.ToLower(text), "certificate")
	})

	t.Run("a wrong auth CA fails closed", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed := run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: commandCAFile}
			c.AuthCACertificate = types.String{Value: otherCAFile}
		})
		require.True(t, failed, "an identity provider certificate not issued by the configured CA must be rejected")
		assert.Contains(t, strings.ToLower(text), "certificate")
		assert.Zero(t, env.commandHits.Load(), "no request may reach Command when the token could not be fetched")
	})

	t.Run("only auth CA set: the Command certificate must chain to it too", func(t *testing.T) {
		asPlatform(t, "linux")
		// Both servers issued by the IdP CA: works with auth_ca_certificate alone.
		same := newFakeOAuthEnv(t, idpCA, idpCA)
		srvCfg, text, failed := run(t, same, func(c *providerData) {
			c.AuthCACertificate = types.String{Value: idpCAFile}
		})
		require.False(t, failed, text)
		assert.Contains(t, srvCfg.CACertPath, "BEGIN CERTIFICATE")

		// Different issuers: the one shared trust store cannot verify Command.
		split := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed = run(t, split, func(c *providerData) {
			c.AuthCACertificate = types.String{Value: idpCAFile}
		})
		require.True(t, failed, "the system roots are not used once a CA is configured, so the Command certificate is untrusted")
		assert.Contains(t, strings.ToLower(text), "certificate")
	})

	t.Run("configuration takes precedence over the environment variable", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(auth_providers.EnvAuthCACert, otherCAFile) // wrong CA in the environment
		cfg := env.config(t)
		cfg.CommandCACertificate = types.String{Value: commandCAFile}
		cfg.AuthCACertificate = types.String{Value: idpCAFile} // right CA in the configuration
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), "%v", diags)
	})

	t.Run("environment variable is used when the attribute is not set", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(auth_providers.EnvAuthCACert, idpCAFile)
		cfg := env.config(t)
		cfg.CommandCACertificate = types.String{Value: commandCAFile}
		cfg.AuthCACertificate = types.String{Null: true}
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), "%v", diags)
		assert.EqualValues(t, 1, env.idpHits.Load())
	})

	t.Run("the command CA environment variable is not mistaken for the auth CA", func(t *testing.T) {
		// KEYFACTOR_CA_CERT is documented for command_ca_certificate only.
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(auth_providers.EnvKeyfactorCACert, commandCAFile)
		cfg := env.config(t)
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.True(t, diags.HasError(), "KEYFACTOR_CA_CERT must not stand in for the identity provider CA")
	})

	t.Run("inline PEM is accepted", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed := run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: string(commandCA.pem)}
			c.AuthCACertificate = types.String{Value: string(idpCA.pem)}
		})
		require.False(t, failed, text)
	})

	t.Run("an unloadable auth CA is an error and nothing is contacted", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed := run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: commandCAFile}
			c.AuthCACertificate = types.String{Value: filepath.Join(t.TempDir(), "does-not-exist.pem")}
		})
		require.True(t, failed)
		assert.Contains(t, text, "auth_ca_certificate")
		assert.Zero(t, env.idpHits.Load())
		assert.Zero(t, env.commandHits.Load())

		notPEM := writeFile(t, "garbage.pem", []byte("this is not a certificate"))
		_, text, failed = run(t, env, func(c *providerData) {
			c.CommandCACertificate = types.String{Value: commandCAFile}
			c.AuthCACertificate = types.String{Value: notPEM}
		})
		require.True(t, failed)
		assert.Contains(t, text, "auth_ca_certificate")
	})

	t.Run("a static access token never contacts the identity provider", func(t *testing.T) {
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		_, text, failed := run(t, env, func(c *providerData) {
			c.ClientID, c.ClientSecret, c.TokenURL = types.String{}, types.String{}, types.String{}
			c.AccessToken = types.String{Value: fakeIdPToken}
			c.CommandCACertificate = types.String{Value: commandCAFile}
			c.AuthCACertificate = types.String{Value: otherCAFile}
		})
		require.False(t, failed, text)
		assert.Zero(t, env.idpHits.Load())
	})
}

func TestUnitCombineCACertificates(t *testing.T) {
	a := newTestCA(t, "ca a")
	b := newTestCA(t, "ca b")
	aFile := writeFile(t, "a.pem", a.pem)

	bundle, err := combineCACertificates("", "")
	require.NoError(t, err)
	assert.Empty(t, bundle)

	bundle, err = combineCACertificates(aFile, "")
	require.NoError(t, err)
	assert.Equal(t, string(a.pem), bundle)

	// PEM without a trailing newline still yields a well-formed bundle.
	noNewline := strings.TrimRight(string(b.pem), "\n")
	bundle, err = combineCACertificates(aFile, noNewline)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM([]byte(bundle)))
	assert.Equal(t, 2, strings.Count(bundle, "BEGIN CERTIFICATE"))
	assert.True(t, strings.HasSuffix(bundle, "\n"))
	assert.Contains(t, bundle, "-----END CERTIFICATE-----\n-----BEGIN CERTIFICATE-----")

	_, err = combineCACertificates(aFile, "/no/such/file.pem")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth_ca_certificate")

	_, err = combineCACertificates("not a certificate", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "command_ca_certificate")

	// A long invalid value is not echoed in full.
	_, err = combineCACertificates("", strings.Repeat("x", 5000))
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 400)
}
