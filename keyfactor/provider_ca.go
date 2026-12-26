package keyfactor

import (
	"bytes"
	"crypto/x509"
	"fmt"
	"os"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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
// user supplied. When only the auth CA is set, authCATrustBundle adds the
// system roots to the bundle so that it does not replace the system trust of
// the Command API connection.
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

// envSSLCertFile is the variable Go's crypto/x509 (and OpenSSL) read for the system root bundle on Unix. The
// provider honors it on every platform when it loads the system roots as PEM (see systemRootCAPEM).
const envSSLCertFile = "SSL_CERT_FILE"

// systemRootCABundleFiles are the system root bundle files Go's crypto/x509 reads on Linux and the BSDs, plus
// /etc/ssl/cert.pem, which macOS also ships. The first one that holds certificates is used.
var systemRootCABundleFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian/Ubuntu/Gentoo etc.
	"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora/RHEL 6
	"/etc/ssl/ca-bundle.pem",                            // OpenSUSE
	"/etc/pki/tls/cacert.pem",                           // OpenELEC
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // CentOS/RHEL 7
	"/etc/ssl/cert.pem",                                 // Alpine Linux, macOS, OpenBSD
	"/usr/local/etc/ssl/cert.pem",                       // FreeBSD
	"/usr/local/share/certs/ca-root-nss.crt",            // DragonFly
	"/etc/openssl/certs/ca-certificates.crt",            // NetBSD
}

// systemRootCAPEM returns the system root certificates as PEM, and the file they were read from, so that they can
// be put in the trust bundle handed to keyfactor-auth-client-go next to `auth_ca_certificate`.
//
// keyfactor-auth-client-go v1.7.0 builds its transport from an empty certificate pool whenever a CA is
// configured (BuildTransport), and takes the CA only as a file path or PEM string, so the only way to keep the
// system roots trusted is to pass them as PEM too. Go does not expose the system pool's certificates, so they are
// read from the bundle file: SSL_CERT_FILE when it is set (then only that file, as in Go), else the first of
// systemRootCABundleFiles that holds certificates. ok is false when no such file exists, which is always the case
// on Windows unless SSL_CERT_FILE is set. On macOS the file holds the roots Apple ships, not certificates added
// to a keychain.
func systemRootCAPEM() (pemData []byte, source string, ok bool) {
	candidates := systemRootCABundleFiles
	if f := os.Getenv(envSSLCertFile); f != "" {
		candidates = []string{f}
	}
	for _, f := range candidates {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if x509.NewCertPool().AppendCertsFromPEM(data) {
			return data, f, true
		}
	}
	return nil, "", false
}

// authCATrustBundle returns the PEM bundle to hand to keyfactor-auth-client-go as its one CA (it is shared by the
// Keyfactor Command API connection and the OAuth token endpoint) when `auth_ca_certificate` is set for OAuth client
// credentials authentication, and whether the auth CA was applied.
//
//   - `command_ca_certificate` set: the Command CA and the auth CA, nothing else. The Command CA remains a pin, as
//     it was without `auth_ca_certificate`.
//   - skip_verify: the auth CA as before (certificates are not verified, so trust does not matter).
//   - only `auth_ca_certificate` set: the system roots (systemRootCAPEM) and the auth CA. Without the system roots
//     the auth CA would replace the system trust of the Command API connection, which breaks a configuration in
//     which Command has a publicly trusted certificate (the auth CA had no effect before v2.10.0).
//   - only `auth_ca_certificate` set and the system roots cannot be read as PEM (Windows without SSL_CERT_FILE):
//     the auth CA is not applied, so both connections keep the system trust as before v2.10.0, and a warning says
//     how to apply it (set `command_ca_certificate`, which then also has to trust Command).
func authCATrustBundle(commandCA, authCA string, skipVerify bool) (bundle string, applied bool, diags diag.Diagnostics) {
	if commandCA != "" || skipVerify {
		b, err := combineCACertificates(commandCA, authCA)
		if err != nil {
			diags.AddError("CA certificate error", fmt.Sprintf("unable to load the configured CA certificates: %s", err))
			return "", false, diags
		}
		return b, true, diags
	}
	// Validate the auth CA even when it ends up not applied: a CA the provider cannot load is an error.
	authPEM, err := combineCACertificates("", authCA)
	if err != nil {
		diags.AddError("CA certificate error", fmt.Sprintf("unable to load the configured CA certificates: %s", err))
		return "", false, diags
	}
	roots, _, ok := systemRootCAPEM()
	if !ok {
		diags.AddWarning(
			"auth_ca_certificate was not applied",
			"auth_ca_certificate (or "+auth_providers.EnvAuthCACert+") is set without command_ca_certificate (or "+
				auth_providers.EnvKeyfactorCACert+"). The provider uses one trust store for the Keyfactor Command API "+
				"and the identity provider, and it could not read the system root certificates as a PEM file to keep "+
				"them in that store (on Windows, set "+envSSLCertFile+" to a PEM bundle of the roots to trust). Applying "+
				"auth_ca_certificate alone would make the Command API connection trust only that CA, so it is not "+
				"applied and both connections use the system trust store. To apply it, also set "+
				"command_ca_certificate to the CA that issued the Keyfactor Command certificate.",
		)
		return "", false, diags
	}
	var b bytes.Buffer
	b.Write(roots)
	if !bytes.HasSuffix(roots, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.WriteString(authPEM)
	return b.String(), true, diags
}
