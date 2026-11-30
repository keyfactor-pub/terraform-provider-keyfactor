package keyfactor

import (
	"os"
	"strconv"
	"strings"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// envBoolIsTrue reports whether an environment variable value means "true".
// The provider has always accepted true/1/yes/y/t (any case) for
// KEYFACTOR_SKIP_VERIFY; anything else, including an unrecognised value, means
// false (TLS verification stays on).
func envBoolIsTrue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "y", "t":
		return true
	}
	return false
}

// resolveSkipTLSVerify implements the documented precedence for skipping TLS
// verification: an explicit `skip_tls_verify` in the provider configuration
// (true OR false) > the KEYFACTOR_SKIP_VERIFY environment variable > false.
//
// An explicit `skip_tls_verify = false` must win over KEYFACTOR_SKIP_VERIFY=true:
// the previous implementation only looked at the config value when it was true,
// so an explicit false was indistinguishable from "unset" and an environment
// variable could silently turn verification off against what the configuration
// said. A null or unknown config value counts as unset.
//
// It returns the resolved value and a message describing where it came from
// (for debug logging).
func resolveSkipTLSVerify(cfg types.Bool, envVal string, envSet bool) (skip bool, logMsg string) {
	if !cfg.Null && !cfg.Unknown {
		return cfg.Value, "Using TLS skip verify from provider configuration"
	}
	if envSet {
		return envBoolIsTrue(envVal), "Using TLS skip verify from environment variables"
	}
	return false, "No TLS skip verify configured, TLS certificates will be verified"
}

// syncSkipVerifyEnv makes the KEYFACTOR_SKIP_VERIFY environment variable agree
// with the decision resolveSkipTLSVerify made, when that variable is set.
//
// This is needed because keyfactor-auth-client-go re-reads KEYFACTOR_SKIP_VERIFY
// in CommandAuthConfig.ValidateAuthConfig() -- which runs again every time a
// client authenticates or builds its HTTP client, including in
// keyfactor-go-client and keyfactor-go-client-sdk, which rebuild their own auth
// configuration from the auth_providers.Server this provider returns -- and
// overwrites the configured SkipVerify with the environment value whenever it
// is set (and only recognises "true"/"1"). Without this, an explicit
// `skip_tls_verify = false` would be honoured by the provider's own
// authentication but undone for every API client, and
// `skip_tls_verify = true` with KEYFACTOR_SKIP_VERIFY=false (or "yes") would be
// undone the other way.
//
// The variable is only touched when it is already set; it is normalised to
// "true" or "false". This changes the plugin process's own environment only
// (never the shell that started Terraform).
func syncSkipVerifyEnv(skip, envSet bool) error {
	if !envSet {
		return nil
	}
	return os.Setenv(auth_providers.EnvKeyfactorSkipVerify, strconv.FormatBool(skip))
}
