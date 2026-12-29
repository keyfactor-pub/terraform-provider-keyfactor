package keyfactor

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var stderr = os.Stderr

func New() tfsdk.Provider {
	return &provider{}
}

type provider struct {
	configured bool
	client     *api.Client
	sdkClient  *keyfactor.APIClient
	// testHook is called after Configure to allow tests to inject a custom
	// transport (e.g. a VCR recorder). It is nil in production.
	testHook func(*provider)
	// testAuth, if non-nil, bypasses Configure's auth/network logic entirely.
	// The pre-built AuthConfig (e.g. a VCR-backed stub) is used for both clients.
	// Used in unit tests with VCR cassettes.
	testAuth api.AuthConfig
}

const (
	EnvVarUsage              = "This can also be set via the `%s` environment variable."
	DefaultValMsg            = "Default value is `%v`."
	InvalidProviderConfigErr = "invalid provider configuration"

	// MaxClientTimeoutSeconds is a hard ceiling on the resolved HTTP client
	// timeout (`request_timeout` / KEYFACTOR_CLIENT_TIMEOUT), in seconds. It
	// exists so an absurdly large or typo'd value (e.g. a value intended to be
	// minutes/milliseconds but interpreted as seconds) doesn't produce an
	// effectively-unbounded HTTP client timeout -- resolveClientTimeout is the
	// last layer that bounds this before it becomes c.HttpClient.Timeout in
	// keyfactor-auth-client-go. One hour is comfortably above the slowest
	// documented legitimate operation (RSA-8192 PFX enrollment, observed up to
	// ~10 minutes against a lab EJBCA CA) while still bounding worst case.
	MaxClientTimeoutSeconds = 3600
)

var (
	PFXPasswordLength       int
	PFXPasswordUpperCases   int
	PFXPasswordSpecialChars int
	PFXPasswordDigits       int
	Version                 = "2.10.0"
)

// GetSchema - Defines provider schema
func (p *provider) GetSchema(ctx context.Context) (tfsdk.Schema, diag.Diagnostics) {
	tflog.Info(ctx, fmt.Sprintf("Starting Keyfactor terraform provider version %s", Version))
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"pfx_password_length": {
				Type:     types.NumberType,
				Optional: true,
				Description: fmt.Sprintf(
					"The length of password to use when generating a PFX. "+
						DefaultValMsg, DEFAULT_PFX_PASSWORD_LEN,
				),
			},
			"pfx_password_max_special_chars": {
				Type:     types.NumberType,
				Optional: true,
				Description: fmt.Sprintf(
					"The maximum number of special characters to use when generating a PFX password. "+
						DefaultValMsg, DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT,
				),
			},
			"pfx_password_min_digits": {
				Type:     types.NumberType,
				Optional: true,
				Description: fmt.Sprintf(
					"The minimum number of digits to use when generating a PFX password. "+
						DefaultValMsg, DEFAULT_PFX_PASSWORD_NUMBER_COUNT,
				),
			},
			"pfx_password_min_uppercases": {
				Type:     types.NumberType,
				Optional: true,
				Description: fmt.Sprintf(
					"The minimum number of uppercase letters to use when generating a PFX password. "+
						DefaultValMsg, DEFAULT_PFX_PASSWORD_UPPER_COUNT,
				),
			},
			"hostname": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Hostname of Keyfactor Command instance. Ex: keyfactor.examplecompany.com. "+
						EnvVarUsage, auth_providers.EnvKeyfactorHostName,
				),
			},
			"command_ca_certificate": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to CA certificate to use when connecting to the Keyfactor Command API in PEM"+
						" format. When it is set, the system CA certificates are not used: the provider trusts only this "+
						"certificate and, with OAuth client credentials authentication, `auth_ca_certificate`, if set. "+EnvVarUsage, auth_providers.EnvKeyfactorCACert,
				),
			},
			"auth_ca_certificate": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to a CA certificate, in PEM format, to trust when connecting to the OAuth identity provider's "+
						"token endpoint. Only used with OAuth client credentials authentication (it has no effect with "+
						"`access_token`, basic or Kerberos authentication). The provider uses one trust store for the "+
						"Keyfactor Command API and the identity provider, so this certificate is trusted for both "+
						"connections. With `command_ca_certificate` set, the two connections trust only those two "+
						"certificates. Without `command_ca_certificate`, they trust this certificate and the system root "+
						"certificates. On Linux and other Unix systems the provider reads those the way Go does: the first "+
						"system bundle file found (or `SSL_CERT_FILE`) and every certificate file in the system certificate "+
						"directories (or in the colon-separated `SSL_CERT_DIR`). On macOS and Windows the system trust store "+
						"cannot be read in full (on macOS it includes certificates added to a keychain), so without "+
						"`SSL_CERT_FILE` this certificate is not applied, a warning says so, and both connections use the "+
						"system trust store; with `SSL_CERT_FILE`, the certificates in that file are trusted with it. The same "+
						"warning is raised if no system root certificate can be read. To apply this certificate in those "+
						"cases, set `command_ca_certificate`, or set `SSL_CERT_FILE` to a PEM bundle of the root certificates "+
						"to trust. "+EnvVarUsage,
					auth_providers.EnvAuthCACert,
				),
			},
			"api_path": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to Keyfactor Command API. "+DefaultValMsg+" "+EnvVarUsage,
					auth_providers.DefaultCommandAPIPath, auth_providers.EnvKeyfactorAPIPath,
				),
			},
			"username": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Username of Keyfactor Command service account. "+
						EnvVarUsage, auth_providers.EnvKeyfactorUsername,
				),
			},
			"password": {
				Type:      types.StringType,
				Optional:  true,
				Sensitive: true,
				Description: fmt.Sprintf(
					"Password of Keyfactor Command service account. "+
						EnvVarUsage, auth_providers.EnvKeyfactorPassword,
				),
			},
			"appkey": {
				Type:      types.StringType,
				Optional:  true,
				Sensitive: true,
				Description: "Deprecated: this attribute has no effect and is not used for authentication. " +
					"The provider has never implemented API key authentication, and Keyfactor Command does not " +
					"provide it. The `KEYFACTOR_APPKEY` environment variable is not read either. " +
					"Authenticate with `username` and `password`, OAuth credentials or Kerberos instead.",
				DeprecationMessage: "`appkey` has no effect and will be removed in a future major version: the provider does not " +
					"implement API key authentication and Keyfactor Command does not provide it. Remove it from the provider " +
					"configuration and authenticate with `username` and `password`, OAuth credentials or Kerberos.",
			},
			"domain": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Domain that Keyfactor Command instance is hosted on. "+
						EnvVarUsage, auth_providers.EnvKeyfactorDomain,
				),
			},
			"token_url": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"OAuth token URL for Keyfactor Command instance. "+
						EnvVarUsage, auth_providers.EnvKeyfactorAuthTokenURL,
				),
			},
			"client_id": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Client ID for OAuth authentication. "+EnvVarUsage, auth_providers.EnvKeyfactorClientID,
				),
			},
			"client_secret": {
				Type:      types.StringType,
				Optional:  true,
				Sensitive: true,
				Description: fmt.Sprintf(
					"Client secret for OAuth authentication. "+EnvVarUsage, auth_providers.EnvKeyfactorClientSecret,
				),
			},
			"access_token": {
				Type:      types.StringType,
				Optional:  true,
				Sensitive: true,
				Description: fmt.Sprintf(
					"Access token for OAuth authentication. "+EnvVarUsage, auth_providers.EnvKeyfactorAccessToken,
				),
			},
			"scopes": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"A list of comma separated OAuth scopes to request when authenticating. "+
						EnvVarUsage, auth_providers.EnvKeyfactorAuthScopes,
				),
			},
			"audience": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"OAuth audience to request when authenticating. "+
						EnvVarUsage, auth_providers.EnvKeyfactorAuthAudience,
				),
			},
			"request_timeout": {
				Type:     types.Int64Type,
				Optional: true,
				Description: fmt.Sprintf(
					"Global timeout, in seconds, for HTTP requests to Keyfactor Command instance. "+
						"This value is enforced as the HTTP client timeout on every API request the provider "+
						"makes, not just a subset. A value that is too small can cause otherwise-valid, "+
						"long-running operations (e.g. PFX enrollment) to fail with a timeout error. "+
						"Values above %d are clamped to %d. "+EnvVarUsage+" "+DefaultValMsg,
					MaxClientTimeoutSeconds, MaxClientTimeoutSeconds,
					auth_providers.EnvKeyfactorClientTimeout, auth_providers.DefaultClientTimeout,
				),
			},
			"skip_tls_verify": {
				Type:     types.BoolType,
				Optional: true,
				Description: fmt.Sprintf(
					"Skip TLS verification when connecting to Keyfactor Command API and identity provider. "+
						"A value set here, `true` or `false`, always takes precedence over the environment variable. "+
						DefaultValMsg+" "+EnvVarUsage, false, auth_providers.EnvKeyfactorSkipVerify,
				),
			},
			"kerberos_realm": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Kerberos realm for Kerberos/SPNEGO authentication (e.g. EXAMPLE.COM). "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbRealm,
				),
			},
			"kerberos_keytab": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to the Kerberos keytab file for keytab-based authentication. "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbKeytab,
				),
			},
			"kerberos_config": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to the krb5.conf Kerberos configuration file. "+
						fmt.Sprintf("Defaults to %s. ", auth_providers.DefaultKrbConfigPath)+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbConfig,
				),
			},
			"kerberos_ccache": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Path to the Kerberos credential cache file for ccache-based authentication. "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbCCache,
				),
			},
			"kerberos_spn": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Service Principal Name for Kerberos authentication. Auto-generated from hostname if omitted. "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbSPN,
				),
			},
			"kerberos_username": {
				Type:     types.StringType,
				Optional: true,
				Description: fmt.Sprintf(
					"Kerberos principal username for password or keytab-based authentication. Accepts user@REALM format, "+
						"which sets the realm when `kerberos_realm` is not set. Unless `kerberos_realm` or `kerberos_ccache` "+
						"is set, the username must be in user@REALM format. Setting this attribute or `kerberos_password` "+
						"selects Kerberos authentication when no complete basic (`username` and `password`) or OAuth "+
						"credentials are configured. When they are, they are used instead and a warning says that the "+
						"Kerberos settings are ignored; `kerberos_realm`, `kerberos_keytab` and `kerberos_ccache` select "+
						"Kerberos ahead of them. "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbUsername,
				),
			},
			"kerberos_password": {
				Type:      types.StringType,
				Optional:  true,
				Sensitive: true,
				Description: fmt.Sprintf(
					"Password for password-based Kerberos authentication. Like `kerberos_username`, setting it selects "+
						"Kerberos authentication when no complete basic or OAuth credentials are configured. "+
						EnvVarUsage, auth_providers.EnvKeyfactorKrbPassword,
				),
			},
			"kerberos_disable_pafxfast": {
				Type:     types.BoolType,
				Optional: true,
				Description: fmt.Sprintf(
					"Disable PA-FX-FAST for Active Directory Kerberos compatibility. "+
						DefaultValMsg+" "+EnvVarUsage+" "+
						"PA-FX-FAST is disabled when this attribute is `true` or when `%s` is set to `true` or `1`, "+
						"so setting this attribute to `false` does not override the environment variable.",
					false, auth_providers.EnvKeyfactorKrbDisablePAFXFast, auth_providers.EnvKeyfactorKrbDisablePAFXFast,
				),
			},
		},
		MarkdownDescription: `
## Overview

The Terraform provider for Keyfactor Command enables management of Keyfactor Command resources with HashiCorp Terraform.
Below are currently supported resources:

| Command Resource  | Keyfactor Command Doc                                                                                                              | Terraform Resource                                                                                                                               |
|-------------------|------------------------------------------------------------------------------------------------------------------------------------|--------------------------------------------------------------------------------------------------------------------------------------------------|
| Certificate       | [Certificate](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/Certificates.htm)                     | [keyfactor_certificate](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate)                       |
| Certificate Store | [Certificate Store](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/CertificateStores.htm)          | [keyfactor_certificate_store](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate_store)           |
| Orchestration Job | [Certificate Store Certificates Add/Remove](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/CertificateStores.htm) | [keyfactor_certificate_deployment](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/certificate_deployment) |
| OAuth Security Role | [OAuth Security Role](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityRolesandIdentities.htm) | [keyfactor_oauth_security_role](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_role) 	|
| OAuth Security Claim | [OAuth Security Claims](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityClaims.htm) 	 | [keyfactor_oauth_security_claim](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_claim) 			|
| OAuth Security Role Claim Association | [OAuth Security Claim Roles](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityClaimsGETRoles.htm) | [keyfactor_oauth_security_role_claim_association](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/oauth_security_role_claim_association) |
| Certificate Template Role Binding | [Certificate Templates](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/TemplatesPut.htm) | [keyfactor_template_role_binding](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/template_role_binding) |
| Security Identity (deprecated) | [Security Identity](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/Security.htm) 	| [keyfactor_identity](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/identity) 									|
| Security Roles (deprecated) | [Security Roles](https://software.keyfactor.com/Core-OnPrem/Current/Content/WebAPI/KeyfactorAPI/SecurityRolesandIdentities.htm) | [keyfactor_role](https://registry.terraform.io/providers/keyfactor-pub/keyfactor/latest/docs/resources/role) 								|

## Support

In the [Keyfactor Community](https://www.keyfactor.com/community/), we welcome contributions. Keyfactor Community
software is open-source and community-supported, meaning that **no SLA** is applicable. 
This means customers can report Bugs, Feature Requests, 
Documentation amendment or questions as well as requests for customer
information required for setup that needs Keyfactor access to obtain. Such requests do not follow normal SLA commitments
for response or resolution. If you have a support issue, please open a support ticket via the Keyfactor Support Portal
at https://support.keyfactor.com/ and Keyfactor will address issues as resources become available.

## Compatibility

| Keyfactor Command Version | Terraform Provider Version |
|---------------------------|----------------------------|
| 26.x                      | 2.10.x                     |
| 25.x                      | 2.10.x                     |
| 25.x                      | 2.9.x                      |
| 24.x                      | 2.5.x                      |
| 12.x                      | 2.2.x                      |
| 11.x                      | 2.2.x                      |
| 10.x                      | 2.0.x                      |
| 9.x                       | 1.0.x                      |
`,
		Description: "The Keyfactor Command provider allows you to authenticate to Keyfactor Command using a username" +
			" and password, OAuth credentials, or Kerberos/SPNEGO.",
	}, nil
}

// Provider schema struct
type providerData struct {
	Username             types.String `tfsdk:"username"`
	Hostname             types.String `tfsdk:"hostname"`
	CommandCACertificate types.String `tfsdk:"command_ca_certificate"`
	AuthCACertificate    types.String `tfsdk:"auth_ca_certificate"`
	Password             types.String `tfsdk:"password"`
	ApiKey               types.String `tfsdk:"appkey"`
	ApiPath              types.String `tfsdk:"api_path"`
	Domain               types.String `tfsdk:"domain"`
	TokenURL             types.String `tfsdk:"token_url"`
	ClientID             types.String `tfsdk:"client_id"`
	ClientSecret         types.String `tfsdk:"client_secret"`
	AccessToken          types.String `tfsdk:"access_token"`
	Scopes               types.String `tfsdk:"scopes"`
	Audience             types.String `tfsdk:"audience"`
	RequestTimeout       types.Int64  `tfsdk:"request_timeout"`
	SkipTLSVerify        types.Bool   `tfsdk:"skip_tls_verify"`
	PFXPasswordLength    types.Number `tfsdk:"pfx_password_length"`
	PFXPasswordUppers    types.Number `tfsdk:"pfx_password_min_uppercases"`
	PFXPasswordNumbers   types.Number `tfsdk:"pfx_password_min_digits"`
	PFXPasswordSpecials  types.Number `tfsdk:"pfx_password_max_special_chars"`
	// Kerberos auth fields
	KerberosRealm           types.String `tfsdk:"kerberos_realm"`
	KerberosKeytab          types.String `tfsdk:"kerberos_keytab"`
	KerberosConfig          types.String `tfsdk:"kerberos_config"`
	KerberosCCache          types.String `tfsdk:"kerberos_ccache"`
	KerberosSPN             types.String `tfsdk:"kerberos_spn"`
	KerberosUsername        types.String `tfsdk:"kerberos_username"`
	KerberosPassword        types.String `tfsdk:"kerberos_password"`
	KerberosDisablePAFXFast types.Bool   `tfsdk:"kerberos_disable_pafxfast"`
}

// resolveClientTimeout implements the documented precedence for the client
// timeout: provider config (`request_timeout`) > environment variable
// (auth_providers.EnvKeyfactorClientTimeout) > auth_providers.DefaultClientTimeout.
// It returns the resolved timeout, a message describing how it was resolved
// (for logging), and whether that message should be logged as a warning
// (invalid/unparseable env var, or a value clamped to MaxClientTimeoutSeconds)
// rather than at debug level.
//
// The resolved value is clamped to MaxClientTimeoutSeconds regardless of
// source (provider config or environment variable) -- without a ceiling, an
// absurdly large or typo'd value flows unbounded into
// keyfactor-auth-client-go's c.HttpClient.Timeout, with no other layer
// bounding it.
//
// This is a standalone, directly-testable function specifically because a
// previous inline version of this logic had a dead-code branch: the
// condition `!envVarSet || (configValue > 0)` is true whenever the env var is
// unset regardless of configValue, so the "nothing configured" branch (which
// applied the default) was unreachable, and an unset/zero configValue with an
// unset env var silently produced a timeout of 0 instead of the documented
// default. (In practice, keyfactor-auth-client-go's ValidateAuthConfig()
// happens to re-apply the default whenever HttpClientTimeout <= 0, which
// masked the bug from being externally observable -- but the dead code and a
// separate bug logging the raw, unparsed env var string instead of the
// effective timeout were real and are covered by TestUnitResolveClientTimeout.)
func resolveClientTimeout(configValue int64, envVarStr string, envVarSet bool) (timeout int64, logMsg string, isWarning bool) {
	if configValue > 0 {
		if configValue > MaxClientTimeoutSeconds {
			return MaxClientTimeoutSeconds, fmt.Sprintf(
				"configured `request_timeout` of %d exceeds the maximum allowed value of %d seconds; clamping to %d",
				configValue, MaxClientTimeoutSeconds, MaxClientTimeoutSeconds,
			), true
		}
		return configValue, "Using client timeout from provider configuration", false
	}
	if envVarSet {
		parsedTimeout, pErr := strconv.ParseInt(envVarStr, 10, 64)
		if pErr != nil || parsedTimeout <= 0 {
			return auth_providers.DefaultClientTimeout, fmt.Sprintf(
				"invalid value %q for `%s`, using default of %d",
				envVarStr, auth_providers.EnvKeyfactorClientTimeout, auth_providers.DefaultClientTimeout,
			), true
		}
		if parsedTimeout > MaxClientTimeoutSeconds {
			return MaxClientTimeoutSeconds, fmt.Sprintf(
				"value %d for `%s` exceeds the maximum allowed value of %d seconds; clamping to %d",
				parsedTimeout, auth_providers.EnvKeyfactorClientTimeout, MaxClientTimeoutSeconds, MaxClientTimeoutSeconds,
			), true
		}
		return parsedTimeout, "Using client timeout from environment variables", false
	}
	return auth_providers.DefaultClientTimeout, fmt.Sprintf(
		"No client timeout configured via `request_timeout` or `%s`, using default of %d",
		auth_providers.EnvKeyfactorClientTimeout, auth_providers.DefaultClientTimeout,
	), false
}

// splitKerberosPrincipal splits a Kerberos username of the form user@REALM into its user and realm, the way
// keyfactor-auth-client-go's CommandAuthConfigKerberos takes the realm from the username: exactly one "@". ok is
// false unless both parts are non-empty. The realm is returned as given; the auth library upper-cases it.
func splitKerberosPrincipal(username string) (user, realm string, ok bool) {
	parts := strings.Split(username, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// getServerConfig resolves the provider configuration, checks the credentials against Command and returns the
// resulting Server config. See resolveServerConfig.
func (p *provider) getServerConfig(c *providerData, ctx context.Context) (*auth_providers.Server, diag.Diagnostics) {
	serverConfig, _, d := p.resolveServerConfig(c, ctx)
	return serverConfig, d
}

// resolveServerConfig resolves the provider configuration from its attributes and the environment, checks the
// credentials against Command (one login) and returns the resulting Server config.
//
// For Kerberos it also returns the CommandAuthConfigKerberos that logged in, so Configure can share it with
// keyfactor-go-client and the SDK instead of letting each of them log in to the KDC again. It is nil for basic
// auth and OAuth, and whenever an error is returned.
func (p *provider) resolveServerConfig(
	c *providerData,
	ctx context.Context,
) (*auth_providers.Server, *auth_providers.CommandAuthConfigKerberos, diag.Diagnostics) {

	LogFunctionEntry(ctx, "getServerConfig")
	oAuthNoParamsConfig := &auth_providers.CommandConfigOauth{}
	basicAuthNoParamsConfig := &auth_providers.CommandAuthConfigBasic{}
	d := diag.Diagnostics{}

	// Core provider config
	tflog.Debug(ctx, "Resolving command hostname from environment variables")
	hostname, hOk := os.LookupEnv(auth_providers.EnvKeyfactorHostName)
	if !hOk || c.Hostname.Value != "" {
		tflog.Debug(ctx, "Using hostname from provider configuration")
		hostname = c.Hostname.Value
		hOk = true
	}
	ctx = tflog.SetField(ctx, "hostname", hostname)

	tflog.Debug(ctx, "Resolving API path from environment variables")
	apiPath, aOk := os.LookupEnv(auth_providers.EnvKeyfactorAPIPath)
	if !aOk || c.ApiPath.Value != "" {
		tflog.Debug(ctx, "Using API path from provider configuration")
		apiPath = c.ApiPath.Value
	}
	ctx = tflog.SetField(ctx, "api_path", apiPath)

	// Precedence: provider configuration (true or false) > environment variable > false.
	tflog.Debug(ctx, "Resolving TLS skip verify from provider configuration and environment variables")
	skipVerifyEnv, svOk := os.LookupEnv(auth_providers.EnvKeyfactorSkipVerify)
	skipVerifyBool, skipVerifyLog := resolveSkipTLSVerify(c.SkipTLSVerify, skipVerifyEnv, svOk)
	tflog.Debug(ctx, skipVerifyLog)
	if skipVerifyBool {
		tflog.Warn(ctx, "TLS certificate verification is disabled for connections to Keyfactor Command and its identity provider")
	}
	// keyfactor-auth-client-go re-reads KEYFACTOR_SKIP_VERIFY on every authentication and lets it override what
	// is configured here; make it agree with the decision above (see syncSkipVerifyEnv).
	if svErr := syncSkipVerifyEnv(skipVerifyBool, svOk); svErr != nil {
		errMsg := fmt.Sprintf("unable to apply `skip_tls_verify` to the %s environment variable: %s", auth_providers.EnvKeyfactorSkipVerify, svErr)
		tflog.Error(ctx, errMsg)
		d.AddError("TLS configuration error", errMsg)
		return nil, nil, d
	}
	ctx = tflog.SetField(ctx, "skip_verify", skipVerifyBool)

	tflog.Debug(ctx, "Resolving command client timeout from environment variables")
	clientTimeoutStr, tOk := os.LookupEnv(auth_providers.EnvKeyfactorClientTimeout)
	clientTimeout, timeoutLog, timeoutIsWarning := resolveClientTimeout(c.RequestTimeout.Value, clientTimeoutStr, tOk)
	if timeoutIsWarning {
		tflog.Warn(ctx, timeoutLog)
	} else {
		tflog.Debug(ctx, timeoutLog)
	}
	// Log the effective timeout actually used, not the raw (possibly unset/invalid) env var string.
	ctx = tflog.SetField(ctx, "client_timeout", clientTimeout)

	tflog.Debug(ctx, "Resolving CA cert path from environment variables")
	caCert, caOk := os.LookupEnv(auth_providers.EnvKeyfactorCACert)
	if !caOk || c.CommandCACertificate.Value != "" {
		tflog.Debug(ctx, "Using CA cert from provider configuration")
		caCert = c.CommandCACertificate.Value
	}
	ctx = tflog.SetField(ctx, "command_ca_certificate", caCert)

	// Precedence: provider configuration > environment variable. Unlike command_ca_certificate this one is
	// only used for OAuth, where the identity provider's token endpoint is contacted.
	tflog.Debug(ctx, "Resolving identity provider CA cert path from environment variables")
	authCACert, authCAOk := os.LookupEnv(auth_providers.EnvAuthCACert)
	if !authCAOk || c.AuthCACertificate.Value != "" {
		tflog.Debug(ctx, "Using identity provider CA cert from provider configuration")
		authCACert = c.AuthCACertificate.Value
	}
	ctx = tflog.SetField(ctx, "auth_ca_certificate", authCACert)

	// Basic auth provider config
	tflog.Debug(ctx, "Resolving username from environment variables")
	username, uOk := os.LookupEnv(auth_providers.EnvKeyfactorUsername)
	if !uOk || c.Username.Value != "" {
		tflog.Debug(ctx, "Using username from provider configuration")
		username = c.Username.Value
		if username != "" {
			uOk = true
		}
	}
	ctx = tflog.SetField(ctx, "username", username)

	tflog.Debug(ctx, "Resolving password from environment variables")
	password, pOk := os.LookupEnv(auth_providers.EnvKeyfactorPassword)
	if !pOk || c.Password.Value != "" {
		tflog.Debug(ctx, "Using password from provider configuration")
		password = c.Password.Value

	}
	ctx = tflog.SetField(ctx, "password", password)
	if password != "" {
		ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "password", password)
		pOk = true
	}

	tflog.Debug(ctx, "Resolving domain path from environment variables")
	domain, dOk := os.LookupEnv(auth_providers.EnvKeyfactorDomain)
	if !dOk || c.Domain.Value != "" {
		tflog.Debug(ctx, "Using domain from provider configuration")
		domain = c.Domain.Value
		if domain != "" {
			dOk = true
		}
	}
	ctx = tflog.SetField(ctx, "domain", domain)

	//oAuth auth provider config
	tflog.Debug(ctx, "Resolving oauth clientID from environment variables")
	clientId, cOk := os.LookupEnv(auth_providers.EnvKeyfactorClientID)
	if !cOk || c.ClientID.Value != "" {
		tflog.Debug(ctx, "Using clientID from provider configuration")
		clientId = c.ClientID.Value
		if clientId != "" {
			cOk = true
		}
	}
	ctx = tflog.SetField(ctx, "client_id", clientId)

	tflog.Debug(ctx, "Resolving oauth clientSecret from environment variables")
	clientSecret, csOk := os.LookupEnv(auth_providers.EnvKeyfactorClientSecret)
	if !csOk || c.ClientSecret.Value != "" {
		tflog.Debug(ctx, "Using clientSecret from provider configuration")
		clientSecret = c.ClientSecret.Value
	}
	ctx = tflog.SetField(ctx, "client_secret", clientSecret)
	if clientSecret != "" {
		ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "client_secret", clientSecret)
		csOk = true
	}

	tflog.Debug(ctx, "Resolving oauth tokenURL from environment variables")
	tokenUrl, tOk := os.LookupEnv(auth_providers.EnvKeyfactorAuthTokenURL)
	if !tOk || c.TokenURL.Value != "" {
		tflog.Debug(ctx, "Using tokenURL from provider configuration")
		tokenUrl = c.TokenURL.Value
		if tokenUrl != "" {
			tOk = true
		}
	}
	ctx = tflog.SetField(ctx, "token_url", tokenUrl)

	tflog.Debug(ctx, "Resolving oauth bearer token from environment variables")
	accessToken, atOk := os.LookupEnv(auth_providers.EnvKeyfactorAccessToken)
	if !atOk || c.AccessToken.Value != "" {
		tflog.Debug(ctx, "Using access token from provider configuration")
		accessToken = c.AccessToken.Value
	}
	ctx = tflog.SetField(ctx, "access_token", accessToken)
	if accessToken != "" {
		ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "access_token", accessToken)
		atOk = true
	}

	tflog.Debug(ctx, "Resolving oauth scopes from environment variables")
	scopesCsvStr, scOk := os.LookupEnv(auth_providers.EnvKeyfactorAuthScopes)
	if !scOk || c.Scopes.Value != "" {
		tflog.Debug(ctx, "Using scopes from provider configuration")
		scopesCsvStr = c.Scopes.Value
	}
	scopesList := strings.Split(scopesCsvStr, ",")
	//check if slice is list of empty ""
	if len(scopesList) == 1 && scopesList[0] == "" {
		scopesList = []string{}
	}

	audience, audOk := os.LookupEnv(auth_providers.EnvKeyfactorAuthAudience)
	if !audOk || c.Audience.Value != "" {
		tflog.Debug(ctx, "Using audience from provider configuration")
		audience = c.Audience.Value
	}

	// Kerberos auth provider config
	tflog.Debug(ctx, "Resolving Kerberos realm from environment variables")
	krbRealm, krOk := os.LookupEnv(auth_providers.EnvKeyfactorKrbRealm)
	if !krOk || c.KerberosRealm.Value != "" {
		krbRealm = c.KerberosRealm.Value
		if krbRealm != "" {
			krOk = true
		}
	}

	tflog.Debug(ctx, "Resolving Kerberos keytab from environment variables")
	krbKeytab, ktOk := os.LookupEnv(auth_providers.EnvKeyfactorKrbKeytab)
	if !ktOk || c.KerberosKeytab.Value != "" {
		krbKeytab = c.KerberosKeytab.Value
		if krbKeytab != "" {
			ktOk = true
		}
	}

	tflog.Debug(ctx, "Resolving Kerberos ccache from environment variables")
	krbCCache, kccOk := os.LookupEnv(auth_providers.EnvKeyfactorKrbCCache)
	if !kccOk || c.KerberosCCache.Value != "" {
		krbCCache = c.KerberosCCache.Value
		if krbCCache != "" {
			kccOk = true
		}
	}

	tflog.Debug(ctx, "Resolving Kerberos config path from environment variables")
	krbConfig, _ := os.LookupEnv(auth_providers.EnvKeyfactorKrbConfig)
	if c.KerberosConfig.Value != "" {
		krbConfig = c.KerberosConfig.Value
	}

	tflog.Debug(ctx, "Resolving Kerberos SPN from environment variables")
	krbSPN, _ := os.LookupEnv(auth_providers.EnvKeyfactorKrbSPN)
	if c.KerberosSPN.Value != "" {
		krbSPN = c.KerberosSPN.Value
	}

	tflog.Debug(ctx, "Resolving Kerberos username from environment variables")
	krbUsername, _ := os.LookupEnv(auth_providers.EnvKeyfactorKrbUsername)
	if c.KerberosUsername.Value != "" {
		krbUsername = c.KerberosUsername.Value
	}

	tflog.Debug(ctx, "Resolving Kerberos password from environment variables")
	krbPassword, _ := os.LookupEnv(auth_providers.EnvKeyfactorKrbPassword)
	if c.KerberosPassword.Value != "" {
		krbPassword = c.KerberosPassword.Value
	}
	if krbPassword != "" {
		ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "kerberos_password", krbPassword)
	}

	krbDisablePAFXFast := c.KerberosDisablePAFXFast.Value
	if disableStr, ok := os.LookupEnv(auth_providers.EnvKeyfactorKrbDisablePAFXFast); ok && !krbDisablePAFXFast {
		krbDisablePAFXFast = disableStr == "true" || disableStr == "1"
	}

	isBasicAuth := uOk && pOk
	ctx = tflog.SetField(ctx, "is_basic_auth", isBasicAuth)
	isOAuth := (cOk && csOk && tOk) || atOk
	ctx = tflog.SetField(ctx, "is_oauth", isOAuth)
	// kerberos_realm, kerberos_keytab or kerberos_ccache select Kerberos ahead of basic and OAuth credentials.
	// kerberos_username or kerberos_password select it only when no complete basic or OAuth credentials are
	// configured: a config that sets them next to such credentials authenticated with those before, and still does.
	krbSelectedExplicitly := krOk || ktOk || kccOk
	krbCredentialsSet := krbUsername != "" || krbPassword != ""
	isKerberos := krbSelectedExplicitly || (krbCredentialsSet && !isBasicAuth && !isOAuth)
	ctx = tflog.SetField(ctx, "is_kerberos", isKerberos)

	if krbCredentialsSet && !isKerberos {
		method := "OAuth (`client_id`, `client_secret` and `token_url`, or `access_token`)"
		if isBasicAuth {
			// Basic is tried before OAuth below.
			method = "basic (`username` and `password`)"
		}
		msg := fmt.Sprintf(
			"kerberos_username and kerberos_password (or %s and %s) are ignored: %s credentials, set as attributes "+
				"or environment variables, are configured and are used instead. To authenticate with Kerberos, remove "+
				"those credentials, or set kerberos_realm (or %s), which selects Kerberos ahead of them.",
			auth_providers.EnvKeyfactorKrbUsername, auth_providers.EnvKeyfactorKrbPassword, method,
			auth_providers.EnvKeyfactorKrbRealm,
		)
		tflog.Warn(ctx, msg)
		d.AddWarning("Kerberos settings ignored", msg)
	}

	// Kerberos selected only by kerberos_username or kerberos_password has no realm, keytab or ccache, so the realm
	// must come from a user@REALM username. Fail here, before the KDC or Command is contacted, instead of letting the
	// auth library report a missing realm.
	if isKerberos && !krbSelectedExplicitly {
		if _, _, hasRealm := splitKerberosPrincipal(krbUsername); !hasRealm {
			usernameState := "has no @REALM part"
			if krbUsername == "" {
				usernameState = "is not set"
			}
			errMsg := fmt.Sprintf(
				"Kerberos authentication is selected because kerberos_username or kerberos_password (or %s or %s) is "+
					"set and no complete basic or OAuth credentials are configured, but the Kerberos realm is unknown: "+
					"kerberos_realm is not set and kerberos_username %s. Set kerberos_realm (or %s), or set "+
					"kerberos_username (or %s) in the form user@REALM. To authenticate with a Kerberos credential cache "+
					"instead, set kerberos_ccache (or %s).",
				auth_providers.EnvKeyfactorKrbUsername, auth_providers.EnvKeyfactorKrbPassword, usernameState,
				auth_providers.EnvKeyfactorKrbRealm, auth_providers.EnvKeyfactorKrbUsername,
				auth_providers.EnvKeyfactorKrbCCache,
			)
			tflog.Error(ctx, errMsg)
			d.AddError("Kerberos realm not configured", errMsg)
			return nil, nil, d
		}
	}

	if authCACert != "" && (isKerberos || isBasicAuth || !isOAuth) {
		// The branches below are tried in this order: Kerberos, basic, then OAuth.
		msg := "auth_ca_certificate is only used with OAuth authentication and has no effect with the configured authentication method"
		tflog.Warn(ctx, msg)
		d.AddWarning("auth_ca_certificate has no effect", msg)
	}

	tflog.Debug(ctx, "Beginning authentication")
	if isKerberos {
		LogFunctionCall(ctx, "krbAuthConfig.Authenticate()")
		krbAuthConfig := &auth_providers.CommandAuthConfigKerberos{}
		_ = krbAuthConfig.CommandAuthConfig.
			WithCommandHostName(hostname).
			WithCommandAPIPath(apiPath).
			WithSkipVerify(skipVerifyBool).
			WithCommandCACert(caCert).
			WithClientTimeout(int(clientTimeout))
		kErr := krbAuthConfig.
			WithUsername(krbUsername).
			WithPassword(krbPassword).
			WithRealm(krbRealm).
			WithKeytabPath(krbKeytab).
			WithConfigPath(krbConfig).
			WithCCachePath(krbCCache).
			WithSPN(krbSPN).
			WithDisablePAFXFast(krbDisablePAFXFast).
			Authenticate()
		LogFunctionReturned(ctx, "krbAuthConfig.Authenticate()")
		if kErr != nil {
			errMsg := fmt.Errorf("unable to authenticate with Kerberos credentials: %w", kErr)
			tflog.Error(ctx, errMsg.Error())
			d.AddError("kerberos authentication error", errMsg.Error())
			return nil, nil, d
		}
		LogFunctionExit(ctx, "getServerConfig()")
		return krbAuthConfig.GetServerConfig(), krbAuthConfig, d
	} else if isBasicAuth {
		LogFunctionCall(ctx, "basicAuthNoParamsConfig.Authenticate")
		basicAuthNoParamsConfig.WithCommandHostName(hostname).
			WithCommandAPIPath(apiPath).
			WithSkipVerify(skipVerifyBool).
			WithCommandCACert(caCert).
			WithClientTimeout(int(clientTimeout))
		bErr := basicAuthNoParamsConfig.
			WithUsername(username).
			WithPassword(password).
			WithDomain(domain).
			Authenticate()
		LogFunctionReturned(ctx, "basicAuthNoParamsConfig.Authenticate")

		if bErr != nil {
			errMsg := fmt.Errorf("unable to authenticate with provided basic auth credentials: %w", bErr)
			tflog.Error(ctx, errMsg.Error())
			d.AddError("basic auth authentication error", errMsg.Error())
			return nil, nil, d
		}
		LogFunctionExit(ctx, "getServerConfigFromEnv()")
		return basicAuthNoParamsConfig.GetServerConfig(), nil, d
	} else if isOAuth {
		// The identity provider's CA must be trusted by the connection that fetches the token. The auth library
		// has a single trust store shared by the Command API and the token endpoint, so the CA is added to it
		// (see authCATrustBundle: with no command_ca_certificate the system roots are kept in it too, so that the
		// auth CA does not replace the system trust of the Command API connection). With a static access_token
		// the identity provider is never contacted.
		oauthCACert := caCert
		if authCACert != "" {
			if accessToken != "" {
				msg := "auth_ca_certificate has no effect when an access token is used: the identity provider is not contacted"
				tflog.Warn(ctx, msg)
				d.AddWarning("auth_ca_certificate has no effect", msg)
			} else {
				bundle, applied, caDiags := authCATrustBundle(caCert, authCACert, skipVerifyBool)
				d.Append(caDiags...)
				if caDiags.HasError() {
					tflog.Error(ctx, "unable to load the configured CA certificates")
					return nil, nil, d
				}
				if applied {
					oauthCACert = bundle
				} else {
					tflog.Warn(ctx, "auth_ca_certificate not applied: command_ca_certificate is not set and the system trust store cannot be kept next to it (macOS without SSL_CERT_FILE, or no system root certificate could be read)")
				}
			}
		}

		LogFunctionCall(ctx, "oAuthNoParamsConfig.Authenticate()")
		_ = oAuthNoParamsConfig.CommandAuthConfig.
			WithCommandHostName(hostname).
			WithCommandAPIPath(apiPath).
			WithSkipVerify(skipVerifyBool).
			WithCommandCACert(oauthCACert).
			WithClientTimeout(int(clientTimeout))
		oErr := oAuthNoParamsConfig.
			WithClientId(clientId).
			WithClientSecret(clientSecret).
			WithScopes(scopesList).
			WithAudience(audience).
			WithTokenUrl(tokenUrl).
			WithAccessToken(accessToken).
			Authenticate()
		LogFunctionReturned(ctx, "oAuthNoParamsConfig.Authenticate()")
		if oErr != nil {
			oErrMsg := fmt.Sprintf("unable to authenticate with provided OAuth auth credentials: %s", oErr.Error())
			tflog.Error(ctx, oErrMsg)
			d.AddError("oauth authentication error: "+oErr.Error(), oErrMsg)
			return nil, nil, d
		}

		LogFunctionExit(ctx, "getServerConfigFromEnv()")
		oAuthNoParamsConfig.GetHttpClient()
		return oAuthNoParamsConfig.GetServerConfig(), nil, d
	}

	cErrMsg := "unable to authenticate with provided credentials"
	tflog.Error(ctx, cErrMsg)
	d.AddError("client configuration error", cErrMsg)
	LogFunctionExit(ctx, "getServerConfigFromEnv()")
	return nil, nil, d

}

func parsePasswordFormatField(field types.Number, defaultValue int) int {
	digitStr := field.String()
	count, err := strconv.Atoi(digitStr)
	if err != nil {
		return defaultValue
	}
	return count
}

func (p *provider) Configure(
	ctx context.Context,
	req tfsdk.ConfigureProviderRequest,
	resp *tfsdk.ConfigureProviderResponse,
) {
	// Test mode: bypass all auth/network logic and use the pre-built VCR auth client.
	if p.testAuth != nil {
		PFXPasswordLength = DEFAULT_PFX_PASSWORD_LEN
		PFXPasswordDigits = DEFAULT_PFX_PASSWORD_NUMBER_COUNT
		PFXPasswordSpecialChars = DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT
		PFXPasswordUpperCases = DEFAULT_PFX_PASSWORD_UPPER_COUNT
		p.client = api.NewKeyfactorClientWithAuth(p.testAuth, &ctx)
		p.sdkClient = keyfactor.NewAPIClientWithAuth(p.testAuth)
		p.configured = true
		if p.testHook != nil {
			p.testHook(p)
		}
		return
	}

	// Retrieve provider data from configuration
	var config providerData

	diags := req.Config.Get(ctx, &config)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "validating provider auth configuration")
	serverConfig, krbAuthConfig, confDiags := p.resolveServerConfig(&config, ctx)
	resp.Diagnostics.Append(confDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Info(ctx, "provider configuration is valid")

	PFXPasswordLength = parsePasswordFormatField(config.PFXPasswordLength, DEFAULT_PFX_PASSWORD_LEN)
	PFXPasswordDigits = parsePasswordFormatField(config.PFXPasswordNumbers, DEFAULT_PFX_PASSWORD_NUMBER_COUNT)
	PFXPasswordSpecialChars = parsePasswordFormatField(
		config.PFXPasswordSpecials,
		DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT,
	)
	PFXPasswordUpperCases = parsePasswordFormatField(config.PFXPasswordUppers, DEFAULT_PFX_PASSWORD_UPPER_COUNT)

	// Kerberos: keyfactor-go-client, SDK v1 and SDK v2 all use the config that resolveServerConfig already logged
	// in with. api.NewKeyfactorClient and keyfactor.NewAPIClient would each build their own Kerberos config from
	// serverConfig and log in to the KDC again (three more AS exchanges with password or keytab credentials). The
	// config caches one Kerberos client and SPNEGO transport and its GetHttpClient is safe for concurrent use;
	// neither library changes its fields. These constructors make no network call and can't fail, so the
	// connection retries below are not needed.
	if krbAuthConfig != nil {
		tflog.Debug(ctx, "sharing the provider's Kerberos login with keyfactor-go-client and the SDK")
		p.client = api.NewKeyfactorClientWithAuth(krbAuthConfig, &ctx)
		p.sdkClient = keyfactor.NewAPIClientWithAuth(krbAuthConfig)
		p.configured = true
		if p.testHook != nil {
			p.testHook(p)
		}
		return
	}

	// User must provide a user to the provider
	connected := false
	connectionRetries := 0
	for !connected && connectionRetries < 5 {
		c, err := api.NewKeyfactorClient(serverConfig, &ctx)

		if err != nil {
			if connectionRetries == 4 {
				resp.Diagnostics.AddError(
					"Client error.",
					"Unable to create client connection to Keyfactor Command:\n\n"+err.Error(),
				)
				return
			}
			connectionRetries++
			// Sleep for 5 seconds before retrying
			time.Sleep(5 * time.Second)
			continue
		}
		connected = true
		p.client = c
		continue
	}

	connected = false
	connectionRetries = 0
	for !connected && connectionRetries < 5 {
		c, err := keyfactor.NewAPIClient(serverConfig)

		if err != nil {
			if connectionRetries == 4 {
				resp.Diagnostics.AddError(
					"Client error.",
					"Unable to create client connection to Keyfactor Command (SDK client):\n\n"+err.Error(),
				)
				return
			}
			connectionRetries++
			// Sleep for 5 seconds before retrying
			time.Sleep(5 * time.Second)
			continue
		}
		connected = true
		p.sdkClient = c
		p.configured = true
		continue
	}

	// Allow tests to inject a custom transport (e.g. VCR recorder).
	if p.testHook != nil {
		p.testHook(p)
	}
}

// GetResources - Defines provider resources
func (p *provider) GetResources(_ context.Context) (map[string]tfsdk.ResourceType, diag.Diagnostics) {
	return map[string]tfsdk.ResourceType{
		"keyfactor_identity":                              resourceSecurityIdentityType{},
		"keyfactor_certificate":                           resourceCommandCertificateType{},
		"keyfactor_certificate_store":                     resourceCertificateStoreType{},
		"keyfactor_certificate_deployment":                resourceCommandCertificateDeploymentType{},
		"keyfactor_oauth_security_role_claim_association": resourceOAuthSecurityRoleClaimAssociationType{},
		"keyfactor_oauth_security_claim":                  resourceOAuthSecurityClaimType{},
		"keyfactor_oauth_security_role":                   resourceOAuthSecurityRoleType{},
		"keyfactor_role":                                  resourceSecurityRoleType{},
		"keyfactor_template_role_binding":                 resourceCertificateTemplateRoleBindingType{},
		"keyfactor_application":                           resourceApplicationType{},
		"keyfactor_pam_provider_type":                     resourcePAMProviderTypeType{},
		"keyfactor_pam_provider":                          resourcePAMProviderResourceType{},
		"keyfactor_certificate_authority":                 resourceCertificateAuthorityType{},
		"keyfactor_certificate_template":                  resourceCertificateTemplateType{},
		"keyfactor_certificate_store_type":                resourceCertStoreTypeDefType{},
		"keyfactor_certificate_collection":                resourceCertificateCollectionType{},
		"keyfactor_enrollment_pattern":                    resourceEnrollmentPatternType{},
		"keyfactor_enrollment_pattern_role_binding":       resourceEnrollmentPatternRoleBindingType{},
	}, nil
}

// GetDataSources - Defines provider data sources
func (p *provider) GetDataSources(_ context.Context) (map[string]tfsdk.DataSourceType, diag.Diagnostics) {
	return map[string]tfsdk.DataSourceType{
		"keyfactor_agent":                   dataSourceAgentType{},
		"keyfactor_agents":                  dataSourceAgentsType{},
		"keyfactor_certificate":             dataSourceCertificateType{},
		"keyfactor_certificate_collection":  dataSourceCertificateCollectionType{},
		"keyfactor_certificate_store":       dataSourceCertificateStoreType{},
		"keyfactor_certificate_template":    dataSourceCertificateTemplateType{},
		"keyfactor_enrollment_pattern":      dataSourceEnrollmentPatternType{},
		"keyfactor_oauth_security_claim":    dataSourceOAuthSecurityClaimType{},
		"keyfactor_oauth_security_role":     dataSourceOAuthSecurityRoleType{},
		"keyfactor_permission_set":          dataSourcePermissionSetType{},
		"keyfactor_role":                    dataSourceSecurityRoleType{},
		"keyfactor_identity":                dataSourceSecurityIdentityType{},
		"keyfactor_application":             dataSourceApplicationType{},
		"keyfactor_pam_provider_type":       dataSourcePAMProviderTypeType{},
		"keyfactor_pam_provider":            dataSourcePAMProviderType{},
		"keyfactor_certificate_authority":   dataSourceCertificateAuthorityType{},
		"keyfactor_certificate_store_type":  dataSourceCertStoreTypeDefType{},
		"keyfactor_certificate_store_types": dataSourceCertStoreTypesType{},
	}, nil
}

// // Utility functions
func boolToPointer(b bool) *bool {
	return &b
}

func intToPointer(i int) *int {
	if i == 0 {
		return nil
	}
	return &i
}

func stringToPointer(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
