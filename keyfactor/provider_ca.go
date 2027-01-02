package keyfactor

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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

// envSSLCertFile and envSSLCertDir are the variables Go's crypto/x509 (and OpenSSL) read for the system root
// certificates on Unix: a bundle file, and a list of directories of certificate files (colon-separated).
const (
	envSSLCertFile = "SSL_CERT_FILE"
	envSSLCertDir  = "SSL_CERT_DIR"
)

// authCAGOOS is the platform authCATrustBundle decides for. It is runtime.GOOS; a variable so that tests can
// exercise each platform's branch on any platform.
var authCAGOOS = runtime.GOOS

// rootCALocations are the system root certificate locations of one platform: files, of which the first readable
// one is used, and directories, every file of which is read.
type rootCALocations struct {
	files []string
	dirs  []string
}

var (
	linuxRootCAFiles = []string{
		"/etc/ssl/certs/ca-certificates.crt",                // Debian/Ubuntu/Gentoo etc.
		"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora/RHEL 6
		"/etc/ssl/ca-bundle.pem",                            // OpenSUSE
		"/etc/pki/tls/cacert.pem",                           // OpenELEC
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // CentOS/RHEL 7
		"/etc/ssl/cert.pem",                                 // Alpine Linux
	}
	linuxRootCADirs = []string{
		"/etc/ssl/certs",     // SLES10/SLES11
		"/etc/pki/tls/certs", // Fedora/RHEL
	}
	bsdRootCALocations = rootCALocations{
		files: []string{
			"/usr/local/etc/ssl/cert.pem",            // FreeBSD
			"/etc/ssl/cert.pem",                      // OpenBSD
			"/usr/local/share/certs/ca-root-nss.crt", // DragonFly
			"/etc/openssl/certs/ca-certificates.crt", // NetBSD
		},
		dirs: []string{
			"/etc/ssl/certs",         // FreeBSD 12.2+
			"/usr/local/share/certs", // FreeBSD
			"/etc/openssl/certs",     // NetBSD
		},
	}
	solarisRootCALocations = rootCALocations{
		files: []string{
			"/etc/certs/ca-certificates.crt",     // Solaris 11.2+
			"/etc/ssl/certs/ca-certificates.crt", // Joyent SmartOS
			"/etc/ssl/cacert.pem",                // OmniOS
		},
		dirs: []string{"/etc/certs/CA"},
	}
)

// unixRootCALocations are the system root certificate locations Go's crypto/x509 reads on each Unix platform
// (crypto/x509 root_linux.go, root_bsd.go, root_solaris.go and root_aix.go, unchanged from Go 1.25 to 1.27). On
// these platforms Go's system pool is exactly what it reads from them, so a bundle built the same way is the
// complete system trust.
var unixRootCALocations = map[string]rootCALocations{
	"linux": {files: linuxRootCAFiles, dirs: linuxRootCADirs},
	"android": {
		files: linuxRootCAFiles,
		dirs:  append(append([]string{}, linuxRootCADirs...), "/system/etc/security/cacerts", "/data/misc/keychain/certs-added"),
	},
	"dragonfly": bsdRootCALocations,
	"freebsd":   bsdRootCALocations,
	"netbsd":    bsdRootCALocations,
	"openbsd":   bsdRootCALocations,
	"solaris":   solarisRootCALocations,
	"illumos":   solarisRootCALocations,
	"aix":       {files: []string{"/var/ssl/certs/ca-bundle.crt"}, dirs: []string{"/var/ssl/certs"}},
}

// onDiskRootCAPEM returns, as PEM, the certificates Go's crypto/x509 puts in the system pool on a Unix platform
// whose locations are loc (loadOnDiskRoots): certFile (SSL_CERT_FILE), when set, replaces loc.files, of which the
// first readable one is read; certDir (SSL_CERT_DIR, a colon-separated list), when set, replaces loc.dirs, every
// file of which is read, except a symlink to a name in the same directory. A certificate is kept as
// x509.CertPool.AppendCertsFromPEM keeps it (a CERTIFICATE block without headers that parses), once. The result is
// empty when no certificate could be read.
func onDiskRootCAPEM(loc rootCALocations, certFile, certDir string) []byte {
	var out bytes.Buffer
	seen := map[[sha256.Size]byte]bool{}
	appendCerts := func(data []byte) {
		for len(data) > 0 {
			var block *pem.Block
			block, data = pem.Decode(data)
			if block == nil {
				return
			}
			if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
				continue
			}
			if _, err := x509.ParseCertificate(block.Bytes); err != nil {
				continue
			}
			sum := sha256.Sum256(block.Bytes)
			if seen[sum] {
				continue
			}
			seen[sum] = true
			_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})
		}
	}

	files := loc.files
	if certFile != "" {
		files = []string{certFile}
	}
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil {
			appendCerts(data)
			break
		}
	}

	dirs := loc.dirs
	if certDir != "" {
		dirs = filepath.SplitList(certDir)
	}
	for _, dir := range dirs {
		entries, err := readUniqueDirectoryEntries(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
				appendCerts(data)
			}
		}
	}
	return out.Bytes()
}

// readUniqueDirectoryEntries is crypto/x509's: os.ReadDir without the symlinks that point within the directory.
func readUniqueDirectoryEntries(dir string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	uniq := entries[:0]
	for _, e := range entries {
		if !isSameDirSymlink(e, dir) {
			uniq = append(uniq, e)
		}
	}
	return uniq, nil
}

// isSameDirSymlink is crypto/x509's: whether e in dir is a symlink with a target that contains no slash.
func isSameDirSymlink(e fs.DirEntry, dir string) bool {
	if e.Type()&fs.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(filepath.Join(dir, e.Name()))
	return err == nil && !strings.ContainsRune(target, filepath.Separator)
}

// systemRootCABundleFiles are the candidate system root bundle files systemRootCAPEM reads when SSL_CERT_FILE is
// not set. The first one that holds certificates is used.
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

// systemRootCAPEM returns the root certificates of a PEM bundle file, and the file they were read from, for the
// platforms whose system trust is not a set of files (Windows, and macOS with SSL_CERT_FILE set): SSL_CERT_FILE
// when it is set (then only that file), else the first of systemRootCABundleFiles that holds certificates. ok is
// false when no such file exists, which is always the case on Windows unless SSL_CERT_FILE is set.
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
// keyfactor-auth-client-go v1.7.0 builds its transport from an empty certificate pool whenever a CA is configured
// (BuildTransport) and takes the CA only as a file path or PEM string, so the system roots are kept trusted only if
// they are in the bundle too.
//
//   - `command_ca_certificate` set: the Command CA and the auth CA, nothing else. The Command CA remains a pin, as
//     it was without `auth_ca_certificate`.
//   - skip_verify: the auth CA as before (certificates are not verified, so trust does not matter).
//   - only `auth_ca_certificate` set, on Linux and the other Unix platforms: the complete system trust, read the way
//     Go's crypto/x509 reads it (onDiskRootCAPEM, from SSL_CERT_FILE/SSL_CERT_DIR or the platform's files and
//     directories), and the auth CA. Without the system roots the auth CA would replace the system trust of the
//     Command API connection, which breaks a configuration in which Command has a publicly trusted certificate (the
//     auth CA had no effect before v2.10.0).
//   - only `auth_ca_certificate` set on macOS without SSL_CERT_FILE: the auth CA is not applied, so both connections
//     keep the system trust as before v2.10.0, and a warning says how to apply it. The macOS trust store includes
//     the certificates added to a keychain, which are in no file, so a bundle could not hold them.
//   - only `auth_ca_certificate` set on Windows, or on macOS with SSL_CERT_FILE: the roots of SSL_CERT_FILE
//     (systemRootCAPEM) and the auth CA.
//   - no system root certificate could be read (Windows without SSL_CERT_FILE, for one): the auth CA is not
//     applied, and a warning says how to apply it (set `command_ca_certificate`, which then also has to trust
//     Command).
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

	var roots []byte
	loc, unix := unixRootCALocations[authCAGOOS]
	switch {
	case unix:
		roots = onDiskRootCAPEM(loc, os.Getenv(envSSLCertFile), os.Getenv(envSSLCertDir))
	case (authCAGOOS == "darwin" || authCAGOOS == "ios") && os.Getenv(envSSLCertFile) == "":
		diags.AddWarning(
			"auth_ca_certificate was not applied",
			"auth_ca_certificate (or "+auth_providers.EnvAuthCACert+") is set without command_ca_certificate (or "+
				auth_providers.EnvKeyfactorCACert+"). The provider uses one trust store for the Keyfactor Command API "+
				"and the identity provider. On macOS the system trust store includes certificates added to a keychain, "+
				"which the provider cannot read, so applying auth_ca_certificate would make the Command API connection "+
				"stop trusting them. It is not applied, and both connections use the system trust store. To apply it, "+
				"also set command_ca_certificate to the CA that issued the Keyfactor Command certificate, or set "+
				envSSLCertFile+" to a PEM bundle of the root certificates to trust.",
		)
		return "", false, diags
	default:
		roots, _, _ = systemRootCAPEM()
	}
	if len(roots) == 0 {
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
