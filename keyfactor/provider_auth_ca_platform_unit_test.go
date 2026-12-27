package keyfactor

import (
	"context"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression tests: the system part of the auth_ca_certificate trust bundle, per platform.
//
// With only auth_ca_certificate set, the provider's one trust bundle (system roots plus the auth CA) replaces the
// system pool of the Command API connection and the token fetch, so the system part must be the complete system
// trust:
//   - Linux and the other Unix platforms: read the way Go's crypto/x509 reads it, files AND directories. Before,
//     only the first PEM bundle file was read, so a root that is only in a certificate directory (SSL_CERT_DIR,
//     /etc/ssl/certs, /etc/pki/tls/certs) stopped being trusted.
//   - macOS without SSL_CERT_FILE: the keychain cannot be read, so the auth CA is not applied and a warning says how
//     to apply it. Before, the bundle was built from /etc/ssl/cert.pem, which drops every root added to a keychain.
//   - Windows: unchanged.

// asPlatform makes authCATrustBundle decide for goos for the rest of the test.
func asPlatform(t *testing.T, goos string) {
	t.Helper()
	orig := authCAGOOS
	authCAGOOS = goos
	t.Cleanup(func() { authCAGOOS = orig })
}

// withUnixRootLocations makes goos's default system root locations loc for the rest of the test.
func withUnixRootLocations(t *testing.T, goos string, loc rootCALocations) {
	t.Helper()
	orig, had := unixRootCALocations[goos]
	unixRootCALocations[goos] = loc
	t.Cleanup(func() {
		if had {
			unixRootCALocations[goos] = orig
		} else {
			delete(unixRootCALocations, goos)
		}
	})
}

// withSystemRootFiles makes systemRootCAPEM (Windows, macOS with SSL_CERT_FILE) look only at files.
func withSystemRootFiles(t *testing.T, files ...string) {
	t.Helper()
	orig := systemRootCABundleFiles
	systemRootCABundleFiles = files
	t.Cleanup(func() { systemRootCABundleFiles = orig })
}

// isolateCertEnv unsets SSL_CERT_FILE and SSL_CERT_DIR for the rest of the test.
func isolateCertEnv(t *testing.T) {
	t.Helper()
	unsetEnvForTest(t, envSSLCertFile, envSSLCertDir)
}

// certDirWith creates a directory holding files (name -> content) and returns its path.
func certDirWith(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
	}
	return dir
}

func missingPath(t *testing.T, name string) string { return filepath.Join(t.TempDir(), name) }

func requireCertIn(t *testing.T, bundle string, ca *testCA, what string) {
	t.Helper()
	require.Contains(t, bundle, strings.TrimSpace(string(ca.pem)), "%s must be in the bundle", what)
}

func requireCertNotIn(t *testing.T, bundle string, ca *testCA, what string) {
	t.Helper()
	require.NotContains(t, bundle, strings.TrimSpace(string(ca.pem)), "%s must not be in the bundle", what)
}

// ---------------------------------------------------------------------------------------------------------------
// macOS
// ---------------------------------------------------------------------------------------------------------------

func TestUnitAuthCATrustBundle_MacOSWithoutSSLCertFileIsNotApplied(t *testing.T) {
	asPlatform(t, "darwin")
	isolateCertEnv(t)
	// A readable system root file, as macOS has at /etc/ssl/cert.pem: before the fix it was used, and the bundle
	// built from it replaced the keychain trust.
	withSystemRootFiles(t, writeFile(t, "cert.pem", newTestCA(t, "apple-shipped root").pem))
	authCA := writeFile(t, "idp-ca.pem", newTestCA(t, "idp ca").pem)

	check := func(t *testing.T) {
		bundle, applied, diags := authCATrustBundle("", authCA, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.False(t, applied, "the auth CA must not be applied on macOS without SSL_CERT_FILE")
		assert.Empty(t, bundle)
		w := warningText(diags)
		assert.Contains(t, w, "auth_ca_certificate was not applied")
		assert.Contains(t, w, "macOS")
		assert.Contains(t, w, "command_ca_certificate")
		assert.Contains(t, w, envSSLCertFile)
	}
	t.Run("no SSL variables", check)
	t.Run("SSL_CERT_DIR alone does not apply it", func(t *testing.T) {
		t.Setenv(envSSLCertDir, certDirWith(t, map[string][]byte{"root.pem": newTestCA(t, "dir root").pem}))
		check(t)
	})
}

func TestUnitAuthCATrustBundle_MacOSWithSSLCertFileIsApplied(t *testing.T) {
	asPlatform(t, "darwin")
	isolateCertEnv(t)
	roots := newTestCA(t, "roots named by SSL_CERT_FILE")
	idp := newTestCA(t, "idp ca")
	t.Setenv(envSSLCertFile, writeFile(t, "roots.pem", roots.pem))

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", idp.pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	assert.True(t, applied)
	requireCertIn(t, bundle, roots, "the SSL_CERT_FILE root")
	requireCertIn(t, bundle, idp, "the auth CA")
	assert.NotContains(t, warningText(diags), "not applied")
}

// Only the auth-CA-alone case changes on macOS: a Command CA pin and skip_verify apply the auth CA as before.
func TestUnitAuthCATrustBundle_MacOSCommandCAOrSkipVerifyStillApplied(t *testing.T) {
	asPlatform(t, "darwin")
	isolateCertEnv(t)
	commandCA := newTestCA(t, "command ca")
	idp := newTestCA(t, "idp ca")
	idpFile := writeFile(t, "idp-ca.pem", idp.pem)

	t.Run("command_ca_certificate set", func(t *testing.T) {
		bundle, applied, diags := authCATrustBundle(writeFile(t, "command-ca.pem", commandCA.pem), idpFile, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.True(t, applied)
		assert.Equal(t, 2, pemBlockCount(bundle))
		assert.Empty(t, warningText(diags))
	})

	t.Run("skip_verify", func(t *testing.T) {
		bundle, applied, diags := authCATrustBundle("", idpFile, true)
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.True(t, applied)
		requireCertIn(t, bundle, idp, "the auth CA")
		assert.Empty(t, warningText(diags))
	})
}

func TestUnitAuthCATrustBundle_MacOSUnloadableAuthCAIsStillAnError(t *testing.T) {
	asPlatform(t, "darwin")
	isolateCertEnv(t)

	_, applied, diags := authCATrustBundle("", missingPath(t, "missing-auth-ca.pem"), false)

	require.True(t, diags.HasError())
	assert.False(t, applied)
	assert.Contains(t, allDiagText(diags), "auth_ca_certificate")
}

// Through getServerConfig: the warning reaches the user, and the identity provider on a private CA is then not
// trusted, so the token request fails closed and Command is never contacted.
func TestUnitGetServerConfig_MacOSAuthCAOnlyWarnsAndKeepsSystemTrust(t *testing.T) {
	publicCA := newTestCA(t, "stand-in system root")
	idpCA := newTestCA(t, "idp ca")
	env := newFakeOAuthEnv(t, publicCA, idpCA)
	isolateProviderAuthEnv(t)
	asPlatform(t, "darwin")
	isolateCertEnv(t)
	withSystemRootFiles(t, writeFile(t, "cert.pem", publicCA.pem))
	cfg := env.config(t)
	cfg.AuthCACertificate = types.String{Value: writeFile(t, "idp-ca.pem", idpCA.pem)}

	_, diags := (&provider{}).getServerConfig(cfg, context.Background())

	w := warningText(diags)
	assert.Contains(t, w, "auth_ca_certificate was not applied")
	assert.Contains(t, w, "macOS")
	require.True(t, diags.HasError(), "the identity provider must not be trusted without its CA")
	assert.Zero(t, env.commandHits.Load())
}

// ---------------------------------------------------------------------------------------------------------------
// Linux and the other Unix platforms: files and directories, as Go's crypto/x509 reads them
// ---------------------------------------------------------------------------------------------------------------

// SSL_CERT_DIR (colon-separated) replaces the default directories, and every certificate file in each of its
// directories is read. Files that hold no certificate, other PEM blocks and subdirectories are skipped.
func TestUnitAuthCATrustBundle_LinuxSSLCertDirLoadsEveryFile(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	ca1, ca2, ca3 := newTestCA(t, "dir a one"), newTestCA(t, "dir a two"), newTestCA(t, "dir b")
	defaultFile, defaultDir := newTestCA(t, "default file"), newTestCA(t, "default dir")
	hidden := newTestCA(t, "in a subdirectory")
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{writeFile(t, "ca-certificates.crt", defaultFile.pem)},
		dirs:  []string{certDirWith(t, map[string][]byte{"default.pem": defaultDir.pem})},
	})
	dirA := certDirWith(t, map[string][]byte{
		"ca1.pem":   ca1.pem,
		"ca2.crt":   ca2.pem,
		"notes.txt": []byte("not a certificate"),
		"key.pem":   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a key")}),
	})
	require.NoError(t, os.Mkdir(filepath.Join(dirA, "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "sub", "hidden.pem"), hidden.pem, 0o600))
	dirB := certDirWith(t, map[string][]byte{"ca3.pem": ca3.pem})
	t.Setenv(envSSLCertDir, dirA+string(filepath.ListSeparator)+missingPath(t, "no-such-dir")+string(filepath.ListSeparator)+dirB)
	idp := newTestCA(t, "idp ca")

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", idp.pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	require.True(t, applied)
	requireCertIn(t, bundle, ca1, "a certificate of the first SSL_CERT_DIR directory")
	requireCertIn(t, bundle, ca2, "a .crt certificate of the first SSL_CERT_DIR directory")
	requireCertIn(t, bundle, ca3, "a certificate of the last SSL_CERT_DIR directory")
	requireCertIn(t, bundle, defaultFile, "the default bundle file (SSL_CERT_FILE is not set)")
	requireCertIn(t, bundle, idp, "the auth CA")
	requireCertNotIn(t, bundle, defaultDir, "a certificate of a default directory SSL_CERT_DIR replaces")
	requireCertNotIn(t, bundle, hidden, "a certificate of a subdirectory")
	assert.Equal(t, 5, pemBlockCount(bundle))
	assert.Empty(t, warningText(diags))
}

// Without SSL_CERT_FILE and SSL_CERT_DIR: the first readable default file, and every default directory.
func TestUnitAuthCATrustBundle_LinuxDefaultLocationsReadFirstFileAndEveryDirectory(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	first, second := newTestCA(t, "first readable file"), newTestCA(t, "second readable file")
	d1a, d1b, d3 := newTestCA(t, "dir 1 a"), newTestCA(t, "dir 1 b"), newTestCA(t, "dir 3")
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{
			missingPath(t, "ca-certificates.crt"),
			writeFile(t, "ca-bundle.crt", first.pem),
			writeFile(t, "cert.pem", second.pem),
		},
		dirs: []string{
			certDirWith(t, map[string][]byte{"both.pem": append(append([]byte{}, d1a.pem...), d1b.pem...)}),
			missingPath(t, "no-such-dir"),
			certDirWith(t, map[string][]byte{"d3.pem": d3.pem}),
		},
	})
	idp := newTestCA(t, "idp ca")

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", idp.pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	require.True(t, applied)
	requireCertIn(t, bundle, first, "the first readable default file")
	requireCertNotIn(t, bundle, second, "a default file after the first readable one")
	requireCertIn(t, bundle, d1a, "the first certificate of a multi-certificate file in a default directory")
	requireCertIn(t, bundle, d1b, "the second certificate of a multi-certificate file in a default directory")
	requireCertIn(t, bundle, d3, "a certificate of a later default directory")
	requireCertIn(t, bundle, idp, "the auth CA")
	assert.Equal(t, 5, pemBlockCount(bundle))
}

// A file and directories together: SSL_CERT_FILE replaces only the default files and SSL_CERT_DIR only the default
// directories, as in Go.
func TestUnitAuthCATrustBundle_LinuxSSLCertFileAndDirectoriesTogether(t *testing.T) {
	asPlatform(t, "linux")
	fileCA, envDirCA := newTestCA(t, "SSL_CERT_FILE"), newTestCA(t, "SSL_CERT_DIR")
	defaultFile, defaultDir := newTestCA(t, "default file"), newTestCA(t, "default dir")
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{writeFile(t, "ca-certificates.crt", defaultFile.pem)},
		dirs:  []string{certDirWith(t, map[string][]byte{"default.pem": defaultDir.pem})},
	})
	certFile := writeFile(t, "custom.pem", fileCA.pem)
	envDir := certDirWith(t, map[string][]byte{"env.pem": envDirCA.pem})
	idp := newTestCA(t, "idp ca")
	idpFile := writeFile(t, "idp-ca.pem", idp.pem)

	t.Run("SSL_CERT_FILE with the default directories", func(t *testing.T) {
		isolateCertEnv(t)
		t.Setenv(envSSLCertFile, certFile)
		bundle, applied, diags := authCATrustBundle("", idpFile, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		require.True(t, applied)
		requireCertIn(t, bundle, fileCA, "the SSL_CERT_FILE certificate")
		requireCertIn(t, bundle, defaultDir, "a default directory's certificate")
		requireCertNotIn(t, bundle, defaultFile, "the default file SSL_CERT_FILE replaces")
		requireCertIn(t, bundle, idp, "the auth CA")
	})

	t.Run("SSL_CERT_FILE and SSL_CERT_DIR", func(t *testing.T) {
		isolateCertEnv(t)
		t.Setenv(envSSLCertFile, certFile)
		t.Setenv(envSSLCertDir, envDir)
		bundle, applied, diags := authCATrustBundle("", idpFile, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		require.True(t, applied)
		requireCertIn(t, bundle, fileCA, "the SSL_CERT_FILE certificate")
		requireCertIn(t, bundle, envDirCA, "the SSL_CERT_DIR certificate")
		requireCertNotIn(t, bundle, defaultFile, "the default file SSL_CERT_FILE replaces")
		requireCertNotIn(t, bundle, defaultDir, "the default directory SSL_CERT_DIR replaces")
		assert.Equal(t, 3, pemBlockCount(bundle))
	})
}

// The Debian layout: the bundle file sits in /etc/ssl/certs next to symlinks to the individual certificates
// elsewhere. Every certificate is in the bundle once, and a symlink to a file outside the directory is read.
func TestUnitAuthCATrustBundle_LinuxDeduplicatesAndFollowsSymlinksOutOfTheDirectory(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	ca1, ca2, onlyLinked := newTestCA(t, "one"), newTestCA(t, "two"), newTestCA(t, "only through a symlink")
	bundleData := append(append([]byte{}, ca1.pem...), ca2.pem...)
	dir := certDirWith(t, map[string][]byte{"ca-certificates.crt": bundleData, "one.pem": ca1.pem})
	require.NoError(t, os.Symlink(writeFile(t, "linked.crt", onlyLinked.pem), filepath.Join(dir, "linked.pem")))
	require.NoError(t, os.Symlink("one.pem", filepath.Join(dir, "1a2b3c4d.0")))
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{filepath.Join(dir, "ca-certificates.crt")},
		dirs:  []string{dir},
	})
	idp := newTestCA(t, "idp ca")

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", idp.pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	require.True(t, applied)
	requireCertIn(t, bundle, ca1, "a bundled certificate")
	requireCertIn(t, bundle, ca2, "a bundled certificate")
	requireCertIn(t, bundle, onlyLinked, "a certificate reached through a symlink out of the directory")
	assert.Equal(t, 1, strings.Count(bundle, strings.TrimSpace(string(ca1.pem))), "a certificate found three times is in the bundle once")
	assert.Equal(t, 4, pemBlockCount(bundle))
}

// A block is kept as x509.CertPool.AppendCertsFromPEM keeps it: a CERTIFICATE block without headers that parses.
func TestUnitAuthCATrustBundle_LinuxKeepsOnlyCertificatesGoTrusts(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	good, withHeaders, trusted := newTestCA(t, "good"), newTestCA(t, "with headers"), newTestCA(t, "trusted certificate")
	der := func(ca *testCA) []byte {
		b, _ := pem.Decode(ca.pem)
		require.NotNil(t, b)
		return b.Bytes
	}
	var mixed []byte
	mixed = append(mixed, pem.EncodeToMemory(&pem.Block{Type: "TRUSTED CERTIFICATE", Bytes: der(trusted)})...)
	mixed = append(mixed, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: map[string]string{"X": "y"}, Bytes: der(withHeaders)})...)
	mixed = append(mixed, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")})...)
	mixed = append(mixed, good.pem...)
	withUnixRootLocations(t, "linux", rootCALocations{dirs: []string{certDirWith(t, map[string][]byte{"mixed.pem": mixed})}})
	idp := newTestCA(t, "idp ca")

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", idp.pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	require.True(t, applied)
	requireCertIn(t, bundle, good, "a plain CERTIFICATE block")
	assert.NotContains(t, bundle, "TRUSTED CERTIFICATE")
	assert.NotContains(t, bundle, "X: y")
	assert.Equal(t, 2, pemBlockCount(bundle), "the good certificate and the auth CA")
}

func TestUnitAuthCATrustBundle_LinuxNoRootsWarnsAndIsNotApplied(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{missingPath(t, "ca-certificates.crt")},
		dirs:  []string{missingPath(t, "certs"), certDirWith(t, map[string][]byte{"readme": []byte("no certificates here")})},
	})

	bundle, applied, diags := authCATrustBundle("", writeFile(t, "idp-ca.pem", newTestCA(t, "idp ca").pem), false)

	require.False(t, diags.HasError(), allDiagText(diags))
	assert.False(t, applied)
	assert.Empty(t, bundle)
	assert.Contains(t, warningText(diags), "auth_ca_certificate was not applied")
	assert.Contains(t, warningText(diags), "command_ca_certificate")
}

func TestUnitAuthCATrustBundle_LinuxUnloadableAuthCAIsStillAnError(t *testing.T) {
	asPlatform(t, "linux")
	isolateCertEnv(t)
	withUnixRootLocations(t, "linux", rootCALocations{dirs: []string{certDirWith(t, map[string][]byte{"r.pem": newTestCA(t, "root").pem})}})

	_, applied, diags := authCATrustBundle("", missingPath(t, "missing-auth-ca.pem"), false)

	require.True(t, diags.HasError())
	assert.False(t, applied)
	assert.Contains(t, allDiagText(diags), "auth_ca_certificate")
}

// Through getServerConfig: Command's certificate chains to a root that is only in a certificate directory, the
// identity provider's to the auth CA. Both connections must work.
func TestUnitGetServerConfig_LinuxAuthCAOnlyKeepsDirectoryRoots(t *testing.T) {
	dirRoot := newTestCA(t, "root only in a certificate directory")
	idpCA := newTestCA(t, "idp ca")
	env := newFakeOAuthEnv(t, dirRoot, idpCA)
	isolateProviderAuthEnv(t)
	asPlatform(t, "linux")
	isolateCertEnv(t)
	withUnixRootLocations(t, "linux", rootCALocations{
		files: []string{missingPath(t, "ca-certificates.crt")},
		dirs:  []string{certDirWith(t, map[string][]byte{"dir-root.pem": dirRoot.pem})},
	})
	cfg := env.config(t)
	cfg.AuthCACertificate = types.String{Value: writeFile(t, "idp-ca.pem", idpCA.pem)}

	srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())

	require.False(t, diags.HasError(), allDiagText(diags))
	assert.EqualValues(t, 1, env.idpHits.Load(), "the token must come from the identity provider (auth CA applied)")
	assert.NotZero(t, env.commandHits.Load(), "Command must have been reached through the directory root")
	requireCertIn(t, srvCfg.CACertPath, dirRoot, "the directory root")
	requireCertIn(t, srvCfg.CACertPath, idpCA, "the auth CA")
	assert.NotContains(t, warningText(diags), "not applied")
}

// The Unix branch is chosen by platform, with Go's per-platform locations; macOS and Windows are not in it.
func TestUnitAuthCATrustBundle_UnixPlatformsUseGoLocations(t *testing.T) {
	for _, goos := range []string{"linux", "android", "dragonfly", "freebsd", "netbsd", "openbsd", "solaris", "illumos", "aix"} {
		loc, ok := unixRootCALocations[goos]
		require.True(t, ok, "%s must read its roots from files and directories", goos)
		assert.NotEmpty(t, loc.files, goos)
		assert.NotEmpty(t, loc.dirs, goos)
	}
	for _, goos := range []string{"darwin", "ios", "windows"} {
		_, ok := unixRootCALocations[goos]
		assert.False(t, ok, "%s must not use the Unix file and directory branch", goos)
	}
	assert.Equal(t, []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}, unixRootCALocations["linux"].dirs)
	assert.Contains(t, unixRootCALocations["linux"].files, "/etc/ssl/certs/ca-certificates.crt")
}

// ---------------------------------------------------------------------------------------------------------------
// Windows: unchanged
// ---------------------------------------------------------------------------------------------------------------

func TestUnitAuthCATrustBundle_WindowsUnchanged(t *testing.T) {
	asPlatform(t, "windows")
	isolateCertEnv(t)
	withSystemRootFiles(t, missingPath(t, "ca-certificates.crt"))
	idp := newTestCA(t, "idp ca")
	idpFile := writeFile(t, "idp-ca.pem", idp.pem)

	t.Run("without SSL_CERT_FILE the auth CA is not applied, even with SSL_CERT_DIR", func(t *testing.T) {
		t.Setenv(envSSLCertDir, certDirWith(t, map[string][]byte{"r.pem": newTestCA(t, "dir root").pem}))
		_, applied, diags := authCATrustBundle("", idpFile, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.False(t, applied)
		assert.Contains(t, warningText(diags), "auth_ca_certificate was not applied")
	})

	t.Run("with SSL_CERT_FILE its roots and the auth CA", func(t *testing.T) {
		roots := newTestCA(t, "roots")
		t.Setenv(envSSLCertFile, writeFile(t, "roots.pem", roots.pem))
		bundle, applied, diags := authCATrustBundle("", idpFile, false)
		require.False(t, diags.HasError(), allDiagText(diags))
		assert.True(t, applied)
		requireCertIn(t, bundle, roots, "the SSL_CERT_FILE root")
		requireCertIn(t, bundle, idp, "the auth CA")
	})
}
