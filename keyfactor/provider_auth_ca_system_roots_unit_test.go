package keyfactor

import (
	"context"
	"encoding/pem"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression tests for the v2.10.0 upgrade break: auth_ca_certificate / KEYFACTOR_AUTH_CA_CERT had no effect
// before v2.10.0; once it was applied as the auth library's one CA, a configuration with only that CA set made
// the Keyfactor Command API connection trust only it (keyfactor-auth-client-go v1.7.0 starts from an empty pool),
// so a Command certificate trusted by the system roots failed with "x509: certificate signed by unknown authority".
//
// The system roots are simulated with SSL_CERT_FILE, which systemRootCAPEM honors on every platform.

func warningText(diags diag.Diagnostics) string {
	var sb strings.Builder
	for _, d := range diags.Warnings() {
		sb.WriteString(d.Summary() + " " + d.Detail() + "\n")
	}
	return sb.String()
}

func allDiagText(diags diag.Diagnostics) string {
	var sb strings.Builder
	for _, d := range diags {
		sb.WriteString(d.Summary() + " " + d.Detail() + "\n")
	}
	return sb.String()
}

func pemBlockCount(s string) int {
	n := 0
	for rest := []byte(s); ; n++ {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return n
		}
	}
}

func TestUnitGetServerConfig_AuthCAOnlyKeepsSystemRoots(t *testing.T) {
	publicCA := newTestCA(t, "stand-in system root") // issues the Command certificate
	idpCA := newTestCA(t, "idp ca")
	idpCAFile := writeFile(t, "idp-ca.pem", idpCA.pem)
	systemRoots := writeFile(t, "system-roots.pem", publicCA.pem)

	t.Run("only auth CA set: Command is still trusted through the system roots", func(t *testing.T) {
		// Red at 05a9f7d: the bundle held only the auth CA, so the Command connection failed.
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, systemRoots)
		cfg := env.config(t)
		cfg.AuthCACertificate = types.String{Value: idpCAFile}

		srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.EqualValues(t, 1, env.idpHits.Load(), "the token must come from the identity provider (auth CA applied)")
		assert.NotZero(t, env.commandHits.Load(), "Command must have been reached")
		assert.Contains(t, srvCfg.CACertPath, strings.TrimSpace(string(publicCA.pem)), "the system roots must be in the bundle")
		assert.Contains(t, srvCfg.CACertPath, strings.TrimSpace(string(idpCA.pem)), "the auth CA must be in the bundle")
		assert.NotContains(t, warningText(diags), "not applied")
	})

	t.Run("the same via KEYFACTOR_AUTH_CA_CERT", func(t *testing.T) {
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, systemRoots)
		t.Setenv(auth_providers.EnvAuthCACert, idpCAFile)
		cfg := env.config(t)
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), allDiagText(diags))
	})

	t.Run("no readable system root bundle: the auth CA is not applied and a warning says so", func(t *testing.T) {
		// Red at 05a9f7d: no warning was raised (the auth CA was applied alone).
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, filepath.Join(t.TempDir(), "no-such-bundle.pem"))
		t.Setenv("SSL_CERT_DIR", t.TempDir())
		cfg := env.config(t)
		cfg.AuthCACertificate = types.String{Value: idpCAFile}

		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		w := warningText(diags)
		assert.Contains(t, w, "auth_ca_certificate was not applied")
		assert.Contains(t, w, "command_ca_certificate")
		// The identity provider's private CA is then not trusted, so the token request fails closed.
		require.True(t, diags.HasError(), "the identity provider must not be trusted without its CA")
		assert.Zero(t, env.commandHits.Load())
	})

	t.Run("an unloadable auth CA is still an error when the fallback applies", func(t *testing.T) {
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, filepath.Join(t.TempDir(), "no-such-bundle.pem"))
		cfg := env.config(t)
		cfg.AuthCACertificate = types.String{Value: filepath.Join(t.TempDir(), "missing-auth-ca.pem")}
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.True(t, diags.HasError())
		assert.Contains(t, allDiagText(diags), "auth_ca_certificate")
		assert.Zero(t, env.idpHits.Load())
	})

	t.Run("command CA set: still a pin, the system roots are not added", func(t *testing.T) {
		commandCA := newTestCA(t, "command ca")
		env := newFakeOAuthEnv(t, commandCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, systemRoots)
		cfg := env.config(t)
		cfg.CommandCACertificate = types.String{Value: writeFile(t, "command-ca.pem", commandCA.pem)}
		cfg.AuthCACertificate = types.String{Value: idpCAFile}

		srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.Equal(t, 2, pemBlockCount(srvCfg.CACertPath))
		assert.NotContains(t, srvCfg.CACertPath, strings.TrimSpace(string(publicCA.pem)))
	})

	t.Run("skip_verify: no system roots needed and no fallback warning", func(t *testing.T) {
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, filepath.Join(t.TempDir(), "no-such-bundle.pem"))
		cfg := env.config(t)
		cfg.SkipTLSVerify = types.Bool{Value: true}
		cfg.AuthCACertificate = types.String{Value: idpCAFile}
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.NotContains(t, warningText(diags), "not applied")
	})

	t.Run("a static access token makes auth_ca_certificate a user-visible no-op warning", func(t *testing.T) {
		// Red at 05a9f7d: only a tflog line, no diagnostic.
		env := newFakeOAuthEnv(t, publicCA, idpCA)
		isolateProviderAuthEnv(t)
		t.Setenv(envSSLCertFile, systemRoots)
		cfg := env.config(t)
		cfg.ClientID, cfg.ClientSecret, cfg.TokenURL = types.String{}, types.String{}, types.String{}
		cfg.AccessToken = types.String{Value: fakeIdPToken}
		cfg.CommandCACertificate = types.String{Value: writeFile(t, "public.pem", publicCA.pem)}
		cfg.AuthCACertificate = types.String{Value: idpCAFile}
		_, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.Contains(t, warningText(diags), "auth_ca_certificate has no effect")
	})
}
