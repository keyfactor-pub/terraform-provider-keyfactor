package keyfactor

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unsetEnvForTest removes the given environment variables for the duration of
// a test and restores their original values (set or unset) afterwards, so the
// precedence tests are not at the mercy of the ambient shell environment.
func unsetEnvForTest(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		orig, had := os.LookupEnv(name)
		require.NoError(t, os.Unsetenv(name))
		name := name
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(name, orig)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
}

// isolateProviderAuthEnv clears every environment variable that
// getServerConfig consults for connection and TLS settings.
func isolateProviderAuthEnv(t *testing.T) {
	t.Helper()
	clearTimeoutEnv(t)
	unsetEnvForTest(t,
		auth_providers.EnvKeyfactorSkipVerify,
		auth_providers.EnvKeyfactorCACert,
		auth_providers.EnvAuthCACert,
		auth_providers.EnvKeyfactorHostName,
		auth_providers.EnvKeyfactorAPIPath,
		auth_providers.EnvKeyfactorUsername,
		auth_providers.EnvKeyfactorPassword,
		auth_providers.EnvKeyfactorDomain,
		auth_providers.EnvKeyfactorClientID,
		auth_providers.EnvKeyfactorClientSecret,
		auth_providers.EnvKeyfactorAuthTokenURL,
		auth_providers.EnvKeyfactorAccessToken,
		auth_providers.EnvKeyfactorAuthScopes,
		auth_providers.EnvKeyfactorAuthAudience,
	)
}

func TestUnitResolveSkipTLSVerify(t *testing.T) {
	tr := types.Bool{Value: true}
	fa := types.Bool{Value: false}
	null := types.Bool{Null: true}
	unknown := types.Bool{Unknown: true}

	cases := []struct {
		name   string
		cfg    types.Bool
		env    string
		envSet bool
		want   bool
	}{
		{"explicit false beats env true", fa, "true", true, false},
		{"explicit false beats env 1", fa, "1", true, false},
		{"explicit true beats env false", tr, "false", true, true},
		{"explicit true with no env", tr, "", false, true},
		{"explicit false with no env", fa, "", false, false},
		{"null config uses env true", null, "true", true, true},
		{"null config uses env yes", null, "yes", true, true},
		{"null config uses env T", null, "T", true, true},
		{"null config uses env 1", null, "1", true, true},
		{"null config uses env false", null, "false", true, false},
		{"null config ignores unrecognised env", null, "maybe", true, false},
		{"null config with empty env is false", null, "", true, false},
		{"null config with no env is false", null, "", false, false},
		{"unknown config is treated as unset", unknown, "true", true, true},
		{"zero value config is an explicit false", types.Bool{}, "true", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, msg := resolveSkipTLSVerify(tc.cfg, tc.env, tc.envSet)
			assert.Equal(t, tc.want, got)
			assert.NotEmpty(t, msg)
		})
	}
}

func TestUnitSyncSkipVerifyEnv(t *testing.T) {
	unsetEnvForTest(t, auth_providers.EnvKeyfactorSkipVerify)

	// Not set: left alone, whatever the decision.
	require.NoError(t, syncSkipVerifyEnv(true, false))
	_, set := os.LookupEnv(auth_providers.EnvKeyfactorSkipVerify)
	assert.False(t, set, "an unset KEYFACTOR_SKIP_VERIFY must stay unset")

	// Set: normalised to the decision, in both directions.
	t.Setenv(auth_providers.EnvKeyfactorSkipVerify, "true")
	require.NoError(t, syncSkipVerifyEnv(false, true))
	assert.Equal(t, "false", os.Getenv(auth_providers.EnvKeyfactorSkipVerify))

	t.Setenv(auth_providers.EnvKeyfactorSkipVerify, "yes")
	require.NoError(t, syncSkipVerifyEnv(true, true))
	assert.Equal(t, "true", os.Getenv(auth_providers.EnvKeyfactorSkipVerify),
		"the auth library only recognises \"true\" and \"1\", so \"yes\" must be normalised")
}

// skipVerifyConfig builds a provider configuration for the fake (self-signed,
// therefore untrusted) Command server.
func skipVerifyConfig(t *testing.T, serverURL string, skip types.Bool) *providerData {
	t.Helper()
	u, err := url.Parse(serverURL)
	require.NoError(t, err)
	return &providerData{
		Hostname:      types.String{Value: u.Host},
		Username:      types.String{Value: "user"},
		Password:      types.String{Value: "pass"},
		Domain:        types.String{Value: "domain"},
		ApiPath:       types.String{Value: "api"},
		SkipTLSVerify: skip,
	}
}

// TestUnitGetServerConfig_SkipTLSVerifyPrecedence checks the precedence of
// `skip_tls_verify` over KEYFACTOR_SKIP_VERIFY, including that an explicit
// `skip_tls_verify = false` wins over KEYFACTOR_SKIP_VERIFY=true.
// The fake Command server presents a self-signed certificate, so authentication
// only succeeds when TLS verification is really off.
//
// The explicit-false cases cover both the provider's own precedence and the
// environment value the provider normalises for the process, which
// keyfactor-auth-client-go reads again for every API client.
func TestUnitGetServerConfig_SkipTLSVerifyPrecedence(t *testing.T) {
	cases := []struct {
		name   string
		cfg    types.Bool
		env    string // "" means KEYFACTOR_SKIP_VERIFY is not set
		envSet bool
		// wantSkip is the expected effective decision; with an untrusted server
		// it equals "authentication succeeds".
		wantSkip bool
	}{
		{"explicit false overrides env true", types.Bool{Value: false}, "true", true, false},
		{"explicit false overrides env 1", types.Bool{Value: false}, "1", true, false},
		{"explicit true overrides env false", types.Bool{Value: true}, "false", true, true},
		{"explicit true with env unset", types.Bool{Value: true}, "", false, true},
		{"unset config falls back to env true", types.Bool{Null: true}, "true", true, true},
		{"unset config accepts env yes", types.Bool{Null: true}, "yes", true, true},
		{"unknown config falls back to env true", types.Bool{Unknown: true}, "true", true, true},
		{"unset config and env verifies TLS", types.Bool{Null: true}, "", false, false},
		{"unset config with env false verifies TLS", types.Bool{Null: true}, "false", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderAuthEnv(t)
			if tc.envSet {
				t.Setenv(auth_providers.EnvKeyfactorSkipVerify, tc.env)
			}
			server := newFakeCommandServer(t)
			p := &provider{}
			cfg := skipVerifyConfig(t, server.URL, tc.cfg)

			srvCfg, diags := p.getServerConfig(cfg, context.Background())

			if !tc.wantSkip {
				require.True(t, diags.HasError(), "TLS verification must be on, so the self-signed server must be rejected")
				all := diags[0].Summary() + " " + diags[0].Detail()
				assert.Contains(t, strings.ToLower(all), "certificate", "expected a certificate verification failure, got: %s", all)
				assert.Nil(t, srvCfg)
				return
			}

			require.False(t, diags.HasError(), "unexpected diagnostics: %v", diags)
			require.NotNil(t, srvCfg)
			assert.True(t, srvCfg.SkipTLSVerify, "the Server config handed to the API clients must carry the decision")

			// The API clients rebuild their auth from the Server config and the
			// auth library re-reads KEYFACTOR_SKIP_VERIFY while doing so: they
			// must reach the same decision as the provider did.
			ctx := context.Background()
			_, cErr := api.NewKeyfactorClient(srvCfg, &ctx)
			assert.NoError(t, cErr, "API client must agree with the provider about skipping TLS verification")
		})
	}
}

// TestUnitGetServerConfig_ExplicitFalseKeepsAPIClientVerifying checks the
// API-client side on its own: with the environment variable set to
// true and `skip_tls_verify = false`, even a client built from a Server config
// (the API clients' entry point) must still refuse the untrusted server.
func TestUnitGetServerConfig_ExplicitFalseKeepsAPIClientVerifying(t *testing.T) {
	isolateProviderAuthEnv(t)
	t.Setenv(auth_providers.EnvKeyfactorSkipVerify, "true")
	server := newFakeCommandServer(t)
	cfg := skipVerifyConfig(t, server.URL, types.Bool{Value: false})
	p := &provider{}

	_, diags := p.getServerConfig(cfg, context.Background())
	require.True(t, diags.HasError())

	// getServerConfig has normalised the environment variable to the decision,
	// so a client built from a hand-made Server config also verifies.
	assert.Equal(t, "false", os.Getenv(auth_providers.EnvKeyfactorSkipVerify))
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	ctx := context.Background()
	_, cErr := api.NewKeyfactorClient(&auth_providers.Server{
		Host:          u.Host,
		APIPath:       "api",
		Username:      "user",
		Password:      "pass",
		Domain:        "domain",
		SkipTLSVerify: false,
	}, &ctx)
	require.Error(t, cErr)
	assert.Contains(t, strings.ToLower(cErr.Error()), "certificate")
}
