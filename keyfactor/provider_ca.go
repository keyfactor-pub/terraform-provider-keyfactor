package keyfactor

import (
	"bytes"
	"crypto/x509"
	"fmt"
	"os"
)

// maxCASourceInErrors bounds how much of a user-supplied CA certificate value
// is echoed back in an error message.
const maxCASourceInErrors = 120

// loadCAPEM reads a CA certificate given either as a path to a PEM file or as
// inline PEM data (the same two forms keyfactor-auth-client-go accepts for
// `command_ca_certificate`), and validates that it contains at least one
// certificate. A value that is neither a readable file nor valid PEM is an
// error: a CA pin the provider cannot load must never be silently ignored.
func loadCAPEM(attribute, source string) ([]byte, error) {
	data := []byte(source)
	if fi, err := os.Stat(source); err == nil && !fi.IsDir() {
		fileData, readErr := os.ReadFile(source)
		if readErr != nil {
			return nil, fmt.Errorf("%s: unable to read CA certificate file %q: %w", attribute, source, readErr)
		}
		data = fileData
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		shown := source
		if len(shown) > maxCASourceInErrors {
			shown = shown[:maxCASourceInErrors] + "..."
		}
		return nil, fmt.Errorf(
			"%s: %q is neither a readable file nor valid PEM certificate data, or it contains no certificates",
			attribute, shown,
		)
	}
	return data, nil
}

// combineCACertificates builds the PEM trust bundle the provider hands to
// keyfactor-auth-client-go when an identity provider CA is configured.
//
// keyfactor-auth-client-go v1.6.x has a single trust store per client: the
// Command API connection and the OAuth token endpoint share the same
// transport, built from CommandAuthConfig.CommandCACert (CommandConfigOauth's
// CACertificatePath / KEYFACTOR_AUTH_CA_CERT are declared but never applied to
// any transport). The only way to make a user's identity provider CA take
// effect is therefore to trust it in that shared store, next to the Command CA.
// As with `command_ca_certificate` today, a configured CA replaces the system
// roots rather than adding to them, so the result trusts exactly the CAs the
// user supplied.
//
// Either argument may be empty. The result is inline PEM, which the auth
// library accepts wherever it accepts a CA file path.
func combineCACertificates(commandCA, authCA string) (string, error) {
	var bundle bytes.Buffer
	for _, src := range []struct{ attribute, value string }{
		{"command_ca_certificate", commandCA},
		{"auth_ca_certificate", authCA},
	} {
		if src.value == "" {
			continue
		}
		pemData, err := loadCAPEM(src.attribute, src.value)
		if err != nil {
			return "", err
		}
		bundle.Write(pemData)
		if !bytes.HasSuffix(pemData, []byte("\n")) {
			bundle.WriteByte('\n')
		}
	}
	return bundle.String(), nil
}
