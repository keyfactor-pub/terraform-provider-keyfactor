package keyfactor

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
)

// The tests in this file check which authentication method Configure selects
// when kerberos_username or kerberos_password (or KEYFACTOR_AUTH_KRB_USERNAME
// or KEYFACTOR_AUTH_KRB_PASSWORD) is set:
//
//   - with no complete basic or OAuth credentials, they select Kerberos, and
//     the realm may come from a user@REALM username;
//   - with no realm, no keytab, no ccache and a username without @REALM,
//     Configure fails with an error that names what to set, before it
//     contacts the KDC or Command;
//   - next to complete basic or OAuth credentials, that method is used as
//     before and a warning says the Kerberos settings are ignored;
//   - kerberos_realm, kerberos_keytab and kerberos_ccache still select
//     Kerberos ahead of basic and OAuth credentials;
//   - basic-only and OAuth-only configs are unchanged.
//
// They use the fake KDC and Command servers from
// provider_kerberos_unit_test.go and provider_kerberos_shared_login_unit_test.go.

// krbTestDiagsWithSeverity returns the diagnostics of the given severity.
func krbTestDiagsWithSeverity(diags diag.Diagnostics, severity diag.Severity) diag.Diagnostics {
	var out diag.Diagnostics
	for _, d := range diags {
		if d.Severity() == severity {
			out = append(out, d)
		}
	}
	return out
}

// TestUnitProviderConfigure_Kerberos_UsernameWithRealmSelectsKerberos
// configures the provider with only kerberos_username in user@REALM form and
// kerberos_password (no kerberos_realm, keytab or ccache), as attributes and as
// environment variables, and checks that Configure selects Kerberos, takes the
// realm from the username, logs in to the KDC exactly once, and that every
// request through each client library carries a Negotiate token that verifies.
func TestUnitProviderConfigure_Kerberos_UsernameWithRealmSelectsKerberos(t *testing.T) {
	// Lower case: the auth library upper-cases the realm it takes from the
	// username.
	principal := krbTestUser + "@" + strings.ToLower(krbTestRealm)
	cases := []struct {
		name string
		// usernameEnv and passwordEnv set KEYFACTOR_AUTH_KRB_USERNAME and
		// KEYFACTOR_AUTH_KRB_PASSWORD instead of the attributes.
		usernameEnv, passwordEnv bool
	}{
		{name: "attributes"},
		{name: "env", usernameEnv: true, passwordEnv: true},
		{name: "username attribute/password env", passwordEnv: true},
		{name: "username env/password attribute", usernameEnv: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestCommand(t, serviceKT)
			krb5Conf := writeKrbTestConf(t, kdc.addr)

			attrs := map[string]tftypes.Value{
				"hostname":               krbTestString(cmd.host),
				"api_path":               krbTestString(krbTestAPIPath),
				"command_ca_certificate": krbTestString(cmd.caPath),
				"kerberos_config":        krbTestString(krb5Conf),
				"kerberos_spn":           krbTestString(krbTestSPN),
			}
			if tc.usernameEnv {
				t.Setenv(auth_providers.EnvKeyfactorKrbUsername, principal)
			} else {
				attrs["kerberos_username"] = krbTestString(principal)
			}
			if tc.passwordEnv {
				t.Setenv(auth_providers.EnvKeyfactorKrbPassword, krbTestPassword)
			} else {
				attrs["kerberos_password"] = krbTestString(krbTestPassword)
			}

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
			require.Empty(t, krbTestDiagsWithSeverity(resp.Diagnostics, diag.SeverityWarning), "Configure warnings")
			requireSharedKerberosConfig(t, p)
			requireLibraryKerberosConfigs(t, p, krbTestWant{
				host:     cmd.host,
				caPath:   cmd.caPath,
				username: krbTestUser,
				password: krbTestPassword,
				realm:    krbTestRealm,
				config:   krb5Conf,
				spn:      krbTestSPN,
			})
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges (KDC logins) for one Configure")
			require.Equal(t, 1, cmd.countAuthed("/Status/Endpoints"), "credential checks against Command for one Configure")

			sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
			cmd.requireEveryRequestNegotiated(t)
			require.Equal(t, 1, kdc.asReqCount(), "AS exchanges after one request through each client")
		})
	}
}

// TestUnitProviderConfigure_Kerberos_NoRealmFailsBeforeContact checks that
// when kerberos_username or kerberos_password selects Kerberos but there is no
// realm, no keytab, no ccache and the username has no @REALM part, Configure
// fails with an error that names what to set, does not fall through to the
// generic "unable to authenticate with provided credentials" error, and
// contacts neither the KDC nor Command.
func TestUnitProviderConfigure_Kerberos_NoRealmFailsBeforeContact(t *testing.T) {
	cases := []struct {
		name  string
		attrs map[string]tftypes.Value
		env   map[string]string
	}{
		{
			name: "bare username and password attributes",
			attrs: map[string]tftypes.Value{
				"kerberos_username": krbTestString(krbTestUser),
				"kerberos_password": krbTestString(krbTestPassword),
			},
		},
		{
			name: "bare username and password env",
			env: map[string]string{
				auth_providers.EnvKeyfactorKrbUsername: krbTestUser,
				auth_providers.EnvKeyfactorKrbPassword: krbTestPassword,
			},
		},
		{
			name:  "bare username attribute only",
			attrs: map[string]tftypes.Value{"kerberos_username": krbTestString(krbTestUser)},
		},
		{
			name:  "password attribute only",
			attrs: map[string]tftypes.Value{"kerberos_password": krbTestString(krbTestPassword)},
		},
		{
			name: "password env only",
			env:  map[string]string{auth_providers.EnvKeyfactorKrbPassword: krbTestPassword},
		},
		{
			name: "username with an empty realm part",
			attrs: map[string]tftypes.Value{
				"kerberos_username": krbTestString(krbTestUser + "@"),
				"kerberos_password": krbTestString(krbTestPassword),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			ctx := context.Background()
			kdcAddr, kdcConns := startKrbTestCountingKDC(t)
			cmd := startKrbTestCommand(t, newKrbTestServiceKeytab(t))

			attrs := map[string]tftypes.Value{
				"hostname":               krbTestString(cmd.host),
				"api_path":               krbTestString(krbTestAPIPath),
				"command_ca_certificate": krbTestString(cmd.caPath),
				"kerberos_config":        krbTestString(writeKrbTestConf(t, kdcAddr)),
				"kerberos_spn":           krbTestString(krbTestSPN),
			}
			for k, v := range tc.attrs {
				attrs[k] = v
			}

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.True(t, resp.Diagnostics.HasError(), "Configure succeeded without a Kerberos realm")
			require.False(t, p.configured, "provider is marked configured after a failed Configure")
			errs := krbTestDiagsWithSeverity(resp.Diagnostics, diag.SeverityError)
			require.Len(t, errs, 1, "error diagnostics")
			msg := errs[0].Summary() + ": " + errs[0].Detail()
			require.NotContains(t, msg, "unable to authenticate with provided credentials",
				"fell through to the generic error instead of saying what Kerberos needs")
			for _, want := range []string{"Kerberos", "kerberos_realm", "user@REALM", "kerberos_ccache"} {
				require.Containsf(t, msg, want, "error diagnostic does not name %q", want)
			}
			require.Zero(t, kdcConns.Load(), "the KDC was contacted")
			seen, _ := cmd.snapshot()
			require.Empty(t, seen, "Command was contacted")
		})
	}
}

// TestUnitProviderConfigure_KerberosCredentialsNextToBasicOrOAuth checks that
// kerberos_username and kerberos_password (as attributes or environment
// variables) set next to complete basic or OAuth credentials do not switch the
// provider to Kerberos: Configure authenticates with basic or OAuth as before,
// each client library holds its own auth config of that type, the KDC is not
// contacted, and a warning says the Kerberos settings are ignored.
func TestUnitProviderConfigure_KerberosCredentialsNextToBasicOrOAuth(t *testing.T) {
	principal := krbTestUser + "@" + krbTestRealm
	methods := []struct {
		name       string
		attrs      func(srv *httptest.Server) map[string]tftypes.Value
		wantType   interface{}
		wantInWarn string
		wantEndpts int
	}{
		{
			name: "basic",
			attrs: func(*httptest.Server) map[string]tftypes.Value {
				return map[string]tftypes.Value{
					"username": krbTestString("user"),
					"password": krbTestString("test-only-basic-password"),
					"domain":   krbTestString("domain"),
				}
			},
			wantType:   &auth_providers.CommandAuthConfigBasic{},
			wantInWarn: "basic",
			wantEndpts: 4,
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
			wantType:   &auth_providers.CommandConfigOauth{},
			wantInWarn: "OAuth",
			wantEndpts: 4,
		},
	}
	for _, m := range methods {
		for _, krbFrom := range []string{"attributes", "env"} {
			t.Run(m.name+"/kerberos "+krbFrom, func(t *testing.T) {
				isolateProviderKerberosEnv(t)
				ctx := context.Background()
				cmd := startBasicOAuthTestCommand(t)
				kdcAddr, kdcConns := startKrbTestCountingKDC(t)

				attrs := m.attrs(cmd.srv)
				attrs["hostname"] = krbTestString(cmd.srv.URL)
				attrs["api_path"] = krbTestString(krbTestAPIPath)
				attrs["skip_tls_verify"] = krbTestBool(true)
				attrs["kerberos_config"] = krbTestString(writeKrbTestConf(t, kdcAddr))
				if krbFrom == "env" {
					t.Setenv(auth_providers.EnvKeyfactorKrbUsername, principal)
					t.Setenv(auth_providers.EnvKeyfactorKrbPassword, krbTestPassword)
				} else {
					attrs["kerberos_username"] = krbTestString(principal)
					attrs["kerberos_password"] = krbTestString(krbTestPassword)
				}

				p, resp := configureKrbTestProvider(t, ctx, attrs)
				require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
				require.True(t, p.configured, "provider is not marked configured")
				for name, auth := range map[string]interface{}{
					"keyfactor-go-client": p.client.AuthClient,
					"SDK v1":              p.sdkClient.V1.AuthClient,
					"SDK v2":              p.sdkClient.V2.AuthClient,
				} {
					require.IsTypef(t, m.wantType, auth, "%s auth config", name)
				}
				require.Equal(t, m.wantEndpts, cmd.count("/Status/Endpoints"),
					"Status/Endpoints requests for one Configure: the provider's check plus one per client library")
				require.Zero(t, kdcConns.Load(), "the KDC was contacted although basic or OAuth credentials are used")

				warns := krbTestDiagsWithSeverity(resp.Diagnostics, diag.SeverityWarning)
				require.Len(t, warns, 1, "warning diagnostics")
				msg := warns[0].Summary() + ": " + warns[0].Detail()
				for _, want := range []string{"kerberos_username", "kerberos_password", "ignored", m.wantInWarn, "kerberos_realm"} {
					require.Containsf(t, msg, want, "warning does not mention %q", want)
				}
			})
		}
	}
}

// TestUnitProviderConfigure_KerberosRealmStillTakesPrecedence checks the
// precedence of configs that selected Kerberos before kerberos_username and
// kerberos_password could: with kerberos_realm set, Kerberos is used even
// when complete basic credentials are also configured, as before, and no
// warning about ignored Kerberos settings is given.
func TestUnitProviderConfigure_KerberosRealmStillTakesPrecedence(t *testing.T) {
	isolateProviderKerberosEnv(t)
	ctx := context.Background()
	serviceKT := newKrbTestServiceKeytab(t)
	kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
	cmd := startKrbTestCommand(t, serviceKT)

	attrs := krbTestLoginAttrs(cmd, writeKrbTestConf(t, kdc.addr))
	attrs["kerberos_password"] = krbTestString(krbTestPassword)
	attrs["username"] = krbTestString("user")
	attrs["password"] = krbTestString("test-only-basic-password")

	p, resp := configureKrbTestProvider(t, ctx, attrs)
	require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
	require.Empty(t, krbTestDiagsWithSeverity(resp.Diagnostics, diag.SeverityWarning), "Configure warnings")
	requireSharedKerberosConfig(t, p)
	require.Equal(t, 1, kdc.asReqCount(), "AS exchanges (KDC logins) for one Configure")
	sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
	cmd.requireEveryRequestNegotiated(t)
}

// TestUnitProviderConfigure_BasicOAuthAndNoCredentialsUnchanged checks that
// configs without kerberos_username or kerberos_password behave as before:
// basic-only and OAuth-only configs authenticate with that method without any
// diagnostic, and a config whose only Kerberos attributes are ones that never
// selected Kerberos (kerberos_config, kerberos_spn, kerberos_disable_pafxfast)
// still fails with the generic error, without contacting the KDC.
func TestUnitProviderConfigure_BasicOAuthAndNoCredentialsUnchanged(t *testing.T) {
	t.Run("basic and oauth", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			attrs    func(srv *httptest.Server) map[string]tftypes.Value
			wantType interface{}
		}{
			{
				name: "basic",
				attrs: func(*httptest.Server) map[string]tftypes.Value {
					return map[string]tftypes.Value{
						"username": krbTestString("user"),
						"password": krbTestString("test-only-basic-password"),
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
		} {
			t.Run(tc.name, func(t *testing.T) {
				isolateProviderKerberosEnv(t)
				ctx := context.Background()
				cmd := startBasicOAuthTestCommand(t)
				attrs := tc.attrs(cmd.srv)
				attrs["hostname"] = krbTestString(cmd.srv.URL)
				attrs["api_path"] = krbTestString(krbTestAPIPath)
				attrs["skip_tls_verify"] = krbTestBool(true)

				p, resp := configureKrbTestProvider(t, ctx, attrs)
				require.Empty(t, resp.Diagnostics, "Configure diagnostics")
				require.True(t, p.configured, "provider is not marked configured")
				require.IsType(t, tc.wantType, p.client.AuthClient, "keyfactor-go-client auth config")
				require.IsType(t, tc.wantType, p.sdkClient.V1.AuthClient, "SDK v1 auth config")
				require.IsType(t, tc.wantType, p.sdkClient.V2.AuthClient, "SDK v2 auth config")
			})
		}
	})

	t.Run("no credentials", func(t *testing.T) {
		isolateProviderKerberosEnv(t)
		ctx := context.Background()
		kdcAddr, kdcConns := startKrbTestCountingKDC(t)
		cmd := startKrbTestCommand(t, newKrbTestServiceKeytab(t))

		p, resp := configureKrbTestProvider(t, ctx, map[string]tftypes.Value{
			"hostname":                  krbTestString(cmd.host),
			"api_path":                  krbTestString(krbTestAPIPath),
			"command_ca_certificate":    krbTestString(cmd.caPath),
			"kerberos_config":           krbTestString(writeKrbTestConf(t, kdcAddr)),
			"kerberos_spn":              krbTestString(krbTestSPN),
			"kerberos_disable_pafxfast": krbTestBool(true),
		})
		require.False(t, p.configured, "provider is marked configured without credentials")
		errs := krbTestDiagsWithSeverity(resp.Diagnostics, diag.SeverityError)
		require.Len(t, errs, 1, "error diagnostics")
		require.Equal(t, "client configuration error", errs[0].Summary())
		require.Equal(t, "unable to authenticate with provided credentials", errs[0].Detail())
		require.Zero(t, kdcConns.Load(), "the KDC was contacted")
		seen, _ := cmd.snapshot()
		require.Empty(t, seen, "Command was contacted")
	})
}
