package keyfactor

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	auth_providers "github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/require"
)

// The tests in this file check the requester-identity discriminator of orphan
// recovery (see orphanRecoveryIdentityForClient and findOrphanedCertificateMatch)
// for the name forms under which Command may record a Kerberos requester:
// user, user@REALM, REALM\user and DOMAIN\user (DOMAIN being the realm's first
// label), case-insensitively. They also check that a different user does not
// match, that a Kerberos identity whose realm or user is unknown or not a plain
// name does not match any qualified form, that a ccache identity without a
// username is unchanged, and that basic and OAuth matching is unchanged.
// Where the provider can't know the name Command records (OAuth, and Kerberos
// with an unknown realm), the requester name only chooses between several
// certificates: those cases use orphanTieBreakRequesterAdopted.

const orphanKrbTestRealm = "CORP.EXAMPLE.COM"

// orphanIdentityForServer returns the orphan-recovery identity of a client whose
// auth config reports server.
func orphanIdentityForServer(t *testing.T, server *auth_providers.Server) orphanRecoveryIdentity {
	t.Helper()
	ctx := context.Background()
	client := api.NewKeyfactorClientWithAuth(&mockLeafAuth{client: &http.Client{}, server: server}, &ctx)
	return orphanRecoveryIdentityForClient(client)
}

// orphanRequesterAdopted reports whether findOrphanedCertificateMatch adopts a
// single fresh certificate, matching on every other discriminator, whose
// RequesterName is requester.
func orphanRequesterAdopted(identity orphanRecoveryIdentity, requester string) bool {
	const commonName = "tf-unit-orphan-kerberos-requester.example.com"
	now := time.Now().UTC()
	cert := realisticOrphanCert(1, commonName, "", now)
	cert.RequesterName = requester
	_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{cert}, orphanRecoveryCriteria{
		CommonName:      commonName,
		EnrollStartTime: now,
		Identity:        identity,
	})
	return err == nil
}

// orphanTieBreakRequesterAdopted reports whether findOrphanedCertificateMatch,
// given two fresh certificates that match on every other discriminator, adopts
// the one whose RequesterName is requester. The other one's requester is a name
// no identity in these tests has, so the certificate is adopted only when the
// requester name, as the tie-breaker, recognizes requester as identity's own.
func orphanTieBreakRequesterAdopted(identity orphanRecoveryIdentity, requester string) bool {
	const commonName = "tf-unit-orphan-kerberos-requester.example.com"
	now := time.Now().UTC()
	other := realisticOrphanCert(2, commonName, "", now)
	other.RequesterName = "tf-unit-unrecognized-requester"
	cert := realisticOrphanCert(1, commonName, "", now)
	cert.RequesterName = requester
	match, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{other, cert}, orphanRecoveryCriteria{
		CommonName:      commonName,
		EnrollStartTime: now,
		Identity:        identity,
	})
	return err == nil && match.Id == cert.Id
}

// orphanKrbTestIdentities are the Kerberos server configs whose principal is
// alice@CORP.EXAMPLE.COM.
func orphanKrbTestIdentities() map[string]*auth_providers.Server {
	return map[string]*auth_providers.Server{
		"password": {
			AuthType: "kerberos", Username: "alice", Password: "test-only-password", KerberosRealm: orphanKrbTestRealm,
		},
		"keytab": {
			AuthType: "kerberos", Username: "alice", KerberosKeytab: "/etc/keyfactor/alice.keytab", KerberosRealm: orphanKrbTestRealm,
		},
		// A username the auth library has not split into user and realm.
		"user@REALM username, no realm": {
			AuthType: "kerberos", Username: "alice@corp.example.com", Password: "test-only-password",
		},
		"ccache with username and realm": {
			AuthType: "Kerberos", Username: "alice", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
		},
	}
}

// TestUnitOrphanRecoveryIdentity_KerberosRequesterNameForms checks that, for a
// Kerberos identity, a certificate whose requester is recorded as user,
// user@REALM, REALM\user or DOMAIN\user, in any letter case, is adopted.
func TestUnitOrphanRecoveryIdentity_KerberosRequesterNameForms(t *testing.T) {
	requesters := []string{
		"alice",
		"ALICE",
		"alice@CORP.EXAMPLE.COM",
		"Alice@corp.example.com",
		`CORP.EXAMPLE.COM\alice`,
		`corp.example.com\ALICE`,
		`CORP\alice`,
		`corp\Alice`,
	}
	for name, server := range orphanKrbTestIdentities() {
		t.Run(name, func(t *testing.T) {
			identity := orphanIdentityForServer(t, server)
			for _, requester := range requesters {
				require.Truef(t, orphanRequesterAdopted(identity, requester),
					"requester %q was not adopted for Kerberos principal alice@%s (candidates %v)",
					requester, orphanKrbTestRealm, identity.candidates)
			}
		})
	}
}

// TestUnitOrphanRecoveryIdentity_KerberosRejectsOtherRequesters checks that,
// for a Kerberos identity, a certificate requested by a different user in the
// same domain, by the same user name in another domain, or recorded under a
// name form that isn't one of the accepted ones, is not adopted.
func TestUnitOrphanRecoveryIdentity_KerberosRejectsOtherRequesters(t *testing.T) {
	requesters := []string{
		// A different user in the same domain.
		"bob",
		"bob@CORP.EXAMPLE.COM",
		`CORP.EXAMPLE.COM\bob`,
		`CORP\bob`,
		"alice2",
		`CORP\alice2`,
		"alic",
		// The same user name in another domain.
		"alice@OTHER.EXAMPLE.COM",
		`OTHER.EXAMPLE.COM\alice`,
		`OTHER\alice`,
		`EXAMPLE\alice`,
		// Not one of the accepted forms, or ambiguous.
		"alice@CORP",
		"corp/alice",
		"CORP.EXAMPLE.COM/alice",
		`CORP\alice@CORP.EXAMPLE.COM`,
		"alice@CORP.EXAMPLE.COM@CORP.EXAMPLE.COM",
		`\alice`,
		"alice@",
		" alice",
	}
	for name, server := range orphanKrbTestIdentities() {
		t.Run(name, func(t *testing.T) {
			identity := orphanIdentityForServer(t, server)
			for _, requester := range requesters {
				require.Falsef(t, orphanRequesterAdopted(identity, requester),
					"requester %q was adopted for Kerberos principal alice@%s (candidates %v)",
					requester, orphanKrbTestRealm, identity.candidates)
			}
		})
	}
}

// TestUnitOrphanRecoveryIdentity_KerberosUnknownOrAmbiguousFailsClosed checks
// that the Kerberos name forms are not accepted when the identity can't say
// which realm or user they would have to name: with an unknown realm only the
// username itself matches, as before, and a username that isn't a plain name
// (it has a backslash, or more than one "@") only matches itself, as before.
// It also checks that a ccache identity without a username is unchanged: no
// candidates, and the discriminator marked permanently unavailable.
func TestUnitOrphanRecoveryIdentity_KerberosUnknownOrAmbiguousFailsClosed(t *testing.T) {
	t.Run("unknown realm", func(t *testing.T) {
		identity := orphanIdentityForServer(t, &auth_providers.Server{
			AuthType: "kerberos", Username: "alice", KerberosCCache: "/tmp/krb5cc_1000",
		})
		// With the realm unknown, the name Command records can't be derived, so the requester name only
		// chooses between several certificates, and a sole certificate is adopted whatever its requester.
		require.True(t, identity.recordedNameUnknown, "recordedNameUnknown with the realm unknown")
		require.True(t, orphanTieBreakRequesterAdopted(identity, "alice"), "the username itself")
		for _, requester := range []string{"alice@CORP.EXAMPLE.COM", `CORP.EXAMPLE.COM\alice`, `CORP\alice`, "bob"} {
			require.Falsef(t, orphanTieBreakRequesterAdopted(identity, requester),
				"requester %q was recognized although the identity's realm is unknown (candidates %v)", requester, identity.candidates)
			require.Truef(t, orphanRequesterAdopted(identity, requester),
				"a sole certificate with requester %q was not adopted", requester)
		}
	})

	t.Run("username with a backslash", func(t *testing.T) {
		identity := orphanIdentityForServer(t, &auth_providers.Server{
			AuthType: "kerberos", Username: `CORP\alice`, Password: "test-only-password", KerberosRealm: orphanKrbTestRealm,
		})
		require.True(t, orphanRequesterAdopted(identity, `corp\alice`), "the username itself")
		for _, requester := range []string{"alice", "alice@CORP.EXAMPLE.COM", `CORP.EXAMPLE.COM\alice`, `CORP\alice@CORP.EXAMPLE.COM`} {
			require.Falsef(t, orphanRequesterAdopted(identity, requester),
				"requester %q was adopted for the ambiguous username CORP\\alice (candidates %v)", requester, identity.candidates)
		}
	})

	t.Run("username with two @", func(t *testing.T) {
		identity := orphanIdentityForServer(t, &auth_providers.Server{
			AuthType: "kerberos", Username: "alice@CORP@CORP.EXAMPLE.COM", Password: "test-only-password",
		})
		require.True(t, orphanRequesterAdopted(identity, "alice@corp@corp.example.com"), "the username itself")
		for _, requester := range []string{"alice", "alice@CORP.EXAMPLE.COM", `CORP\alice`, "alice@CORP"} {
			require.Falsef(t, orphanRequesterAdopted(identity, requester),
				"requester %q was adopted for the ambiguous username alice@CORP@CORP.EXAMPLE.COM (candidates %v)",
				requester, identity.candidates)
		}
	})

	t.Run("ccache without username unchanged", func(t *testing.T) {
		identity := orphanIdentityForServer(t, &auth_providers.Server{
			AuthType: "kerberos", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
		})
		require.Empty(t, identity.candidates, "candidates of a ccache identity without a username")
		require.True(t, identity.permanentlyUnavailable, "permanentlyUnavailable of a ccache identity without a username")
	})
}

// TestUnitOrphanRecoveryIdentity_BasicAndOAuthUnchanged checks that the
// Kerberos name forms do not apply to basic or OAuth identities: their
// candidates are exactly what they were, and a requester recorded under a
// Kerberos-style form of the same name is not adopted. A basic server config
// that happens to carry a Kerberos realm does not change that.
func TestUnitOrphanRecoveryIdentity_BasicAndOAuthUnchanged(t *testing.T) {
	cases := []struct {
		name           string
		server         *auth_providers.Server
		wantCandidates []string
		adopted        []string
		notAdopted     []string
		// tieBreakOnly: the provider can't know the name Command records (OAuth), so the requester name only
		// chooses between several certificates, and a sole certificate is adopted whatever its requester.
		tieBreakOnly bool
	}{
		{
			name:           "basic with domain",
			server:         &auth_providers.Server{AuthType: "basic", Username: "alice", Password: "test-only-password", Domain: "CORP"},
			wantCandidates: []string{"alice", `corp\alice`, "corp/alice"},
			adopted:        []string{"alice", "ALICE", `CORP\alice`, "corp/alice"},
			notAdopted:     []string{"alice@CORP.EXAMPLE.COM", `CORP.EXAMPLE.COM\alice`, "alice@corp", "bob"},
		},
		{
			name:           "basic without domain",
			server:         &auth_providers.Server{AuthType: "basic", Username: "alice", Password: "test-only-password"},
			wantCandidates: []string{"alice"},
			adopted:        []string{"alice"},
			notAdopted:     []string{"alice@CORP.EXAMPLE.COM", `CORP\alice`},
		},
		{
			name: "basic with a stray Kerberos realm",
			server: &auth_providers.Server{
				AuthType: "basic", Username: "alice", Password: "test-only-password", KerberosRealm: orphanKrbTestRealm,
			},
			wantCandidates: []string{"alice"},
			adopted:        []string{"alice"},
			notAdopted:     []string{"alice@CORP.EXAMPLE.COM", `CORP\alice`, `CORP.EXAMPLE.COM\alice`},
		},
		{
			name:           "basic with a user@domain username",
			server:         &auth_providers.Server{AuthType: "basic", Username: "alice@corp.example.com", Password: "test-only-password"},
			wantCandidates: []string{"alice@corp.example.com"},
			adopted:        []string{"Alice@CORP.EXAMPLE.COM"},
			notAdopted:     []string{"alice", `CORP\alice`, `CORP.EXAMPLE.COM\alice`},
		},
		{
			name:           "oauth",
			server:         &auth_providers.Server{AuthType: "oauth", ClientID: "my-client", ClientSecret: "test-only-secret"},
			wantCandidates: []string{"my-client"},
			adopted:        []string{"my-client", "MY-CLIENT"},
			notAdopted:     []string{"my-client@CORP.EXAMPLE.COM", `CORP\my-client`, "other-client"},
			tieBreakOnly:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			identity := orphanIdentityForServer(t, tc.server)
			require.Equal(t, tc.wantCandidates, identity.candidates, "candidates")
			require.False(t, identity.permanentlyUnavailable, "permanentlyUnavailable")
			require.Equal(t, tc.tieBreakOnly, identity.recordedNameUnknown, "recordedNameUnknown")
			for _, requester := range tc.adopted {
				require.Truef(t, orphanRequesterAdopted(identity, requester), "requester %q was not adopted", requester)
				if tc.tieBreakOnly {
					require.Truef(t, orphanTieBreakRequesterAdopted(identity, requester), "requester %q was not recognized", requester)
				}
			}
			for _, requester := range tc.notAdopted {
				if tc.tieBreakOnly {
					require.Falsef(t, orphanTieBreakRequesterAdopted(identity, requester), "requester %q was recognized", requester)
					require.Truef(t, orphanRequesterAdopted(identity, requester), "a sole certificate with requester %q was not adopted", requester)
					continue
				}
				require.Falsef(t, orphanRequesterAdopted(identity, requester), "requester %q was adopted", requester)
			}
		})
	}
}

// TestUnitOrphanRecoveryIdentityForClient_KerberosLoginNameForms configures
// the provider for Kerberos through the real Configure (fake KDC and Command
// server, see provider_kerberos_unit_test.go) and checks that the identity
// built from the logged-in keyfactor-go-client accepts the requester name forms
// of its principal and rejects another user in the same realm, with the realm
// set as kerberos_realm and taken from a user@REALM kerberos_username.
func TestUnitOrphanRecoveryIdentityForClient_KerberosLoginNameForms(t *testing.T) {
	for _, mode := range []string{"kerberos_realm", "user@REALM username"} {
		t.Run(mode, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestCommand(t, serviceKT)

			attrs := krbTestLoginAttrs(cmd, writeKrbTestConf(t, kdc.addr))
			attrs["kerberos_password"] = krbTestString(krbTestPassword)
			if mode != "kerberos_realm" {
				delete(attrs, "kerberos_realm")
				attrs["kerberos_username"] = krbTestString(krbTestUser + "@" + strings.ToLower(krbTestRealm))
			}
			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)

			identity := orphanRecoveryIdentityForClient(p.client)
			netbios, _, _ := strings.Cut(krbTestRealm, ".")
			for _, requester := range []string{
				krbTestUser,
				strings.ToUpper(krbTestUser) + "@" + krbTestRealm,
				krbTestRealm + `\` + krbTestUser,
				strings.ToLower(netbios) + `\` + krbTestUser,
			} {
				require.Truef(t, orphanRequesterAdopted(identity, requester),
					"requester %q was not adopted for the logged-in principal (candidates %v)", requester, identity.candidates)
			}
			for _, requester := range []string{"bob", "bob@" + krbTestRealm, netbios + `\bob`} {
				require.Falsef(t, orphanRequesterAdopted(identity, requester),
					"requester %q was adopted for the logged-in principal (candidates %v)", requester, identity.candidates)
			}
		})
	}
}
