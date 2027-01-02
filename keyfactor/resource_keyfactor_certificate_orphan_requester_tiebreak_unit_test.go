package keyfactor

// Tests for the requester name in orphan recovery. How it is used depends on whether the provider can know the
// name Command records as the requester of its requests (orphanRecoveryIdentity.recordedNameUnknown).
//
// Known (basic authentication, and Kerberos with a username and a known realm): a candidate recorded under a
// name the provider doesn't recognize is excluded, a sole candidate included, and a candidate with no requester
// name is not. When that leaves nothing, the no-match error names the requester names it excluded.
//
// Unknown (OAuth client credentials or an access token, and Kerberos without a username or a known realm): every
// other discriminator (CN, subject, SANs, template, CA, the issued-after time and, for a CSR, the public key)
// builds the set of candidates. A sole candidate is adopted whatever its RequesterName: with OAuth client
// credentials Command can record the identity provider's service account for the client instead of the client
// ID. With several candidates, the one recorded under the provider's own identity is adopted when it is the only
// one; no such candidate, several, or an unknown identity fail closed, and the error lists the candidates' IDs,
// serials and issue times.

import (
	"context"
	"crypto/rand"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	auth_providers "github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orphanOtherRequester is a requester name the provider does not know as its own: the kind of name Command can
// record for an OAuth client credentials request (the identity provider's service account for the client).
const orphanOtherRequester = "idp-service-account-for-client"

// orphanTieBreakSummary is the summary of the note that the requester name chose the adopted certificate.
const orphanTieBreakSummary = "Chose the recovered certificate by its requester name"

// orphanAdoptedSummary is the summary of the warning every adoption reports.
const orphanAdoptedSummary = "Adopted a possibly-orphaned certificate after an enrollment timeout"

// orphanTieBreakIdentity is a provider identity and requester names Command may record for it.
type orphanTieBreakIdentity struct {
	name   string
	server *auth_providers.Server
	// own are requester names Command may record for this identity.
	own []string
}

// orphanTieBreakIdentities are identities for which the provider can't know the name Command records, so the
// requester name is only a tie-breaker.
func orphanTieBreakIdentities() []orphanTieBreakIdentity {
	return []orphanTieBreakIdentity{
		{
			name:   "oauth",
			server: &auth_providers.Server{AuthType: "oauth", ClientID: "my-client", ClientSecret: "test-only-secret"},
			own:    []string{"my-client", "MY-CLIENT"},
		},
		{
			name:   "kerberos ccache, username without a realm",
			server: &auth_providers.Server{AuthType: "kerberos", Username: "alice", KerberosCCache: "/tmp/krb5cc_1000"},
			own:    []string{"alice", "ALICE"},
		},
	}
}

// orphanRequesterFilterIdentities are identities for which the provider knows the names Command records, so a
// candidate recorded under another name is excluded.
func orphanRequesterFilterIdentities() []orphanTieBreakIdentity {
	return []orphanTieBreakIdentity{
		{
			name: "basic",
			server: &auth_providers.Server{
				AuthType: "basic", Username: "alice", Password: "test-only-password", Domain: "CORP",
			},
			own: []string{"alice", `CORP\alice`},
		},
		{
			name: "kerberos password",
			server: &auth_providers.Server{
				AuthType: "kerberos", Username: "alice", Password: "test-only-password", KerberosRealm: orphanKrbTestRealm,
			},
			own: []string{"alice@CORP.EXAMPLE.COM", `CORP\alice`},
		},
		{
			name: "kerberos ccache with username and realm",
			server: &auth_providers.Server{
				AuthType: "kerberos", Username: "alice", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
			},
			own: []string{"alice", `CORP.EXAMPLE.COM\alice`},
		},
	}
}

// orphanTieBreakCert is a certificate that satisfies every discriminator of orphanRetryCriteria, with a serial
// number and a requester name.
func orphanTieBreakCert(id int, issuedAt time.Time, requester string) api.GetCertificateResponse {
	c := orphanRetryMatch(id, issuedAt)
	c.SerialNumber = fmt.Sprintf("0A%02X", id)
	c.RequesterName = requester
	return c
}

// requireOrphanAmbiguity checks that err is the fail-closed ambiguity refusal, and that it lists each of certs
// by ID, serial and issue time.
func requireOrphanAmbiguity(t *testing.T, err error, certs ...api.GetCertificateResponse) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, errOrphanAmbiguous)
	assert.NotErrorIs(t, err, errOrphanNoMatch, "an ambiguity is not the retryable no-match outcome")
	assert.Contains(t, err.Error(), fmt.Sprintf("%d certificates matching the enrollment request", len(certs)))
	assert.Contains(t, err.Error(), "cannot safely determine which one")
	for _, c := range certs {
		issued, parseErr := parseCommandTimestamp(c.ImportDate)
		require.NoError(t, parseErr)
		assert.Contains(t, err.Error(), fmt.Sprintf(
			"certificate %d (serial %s, issued %s)", c.Id, c.SerialNumber, issued.UTC().Format(time.RFC3339),
		))
	}
}

// ---- one candidate ----

// A sole candidate is adopted whatever its RequesterName, for every auth type: the requester name is not
// compared. Before, a name Command recorded differently (as on a lab with OAuth client credentials) made the
// certificate Command did issue unadoptable.
func TestUnitOrphanRequesterTieBreak_SoleCandidateIsAdoptedWhateverItsRequesterName(t *testing.T) {
	for _, id := range orphanTieBreakIdentities() {
		t.Run(id.name, func(t *testing.T) {
			identity := orphanIdentityForServer(t, id.server)
			require.NotEmpty(t, identity.candidates, "the identity is known")
			require.True(t, identity.recordedNameUnknown, "the recorded name is unknown for this auth mode")
			for _, requester := range append([]string{orphanOtherRequester, "someone-else@example.com", ""}, id.own...) {
				clock := newFakeOrphanClock()
				criteria := orphanRetryCriteria(clock.Now())
				criteria.Identity = identity
				cert := orphanTieBreakCert(1, clock.Now(), requester)

				match, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{cert}, criteria)
				require.NoErrorf(t, err, "requester %q", requester)
				assert.Equal(t, 1, match.Id)

				search := &scriptedSearch{results: [][]api.GetCertificateResponse{{cert}}}
				located, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))
				require.NoErrorf(t, err, "requester %q", requester)
				assert.Equal(t, 1, located.Id)
				assert.Equal(t, 1, stats.Attempts, "adopted on the first search")
			}
		})
	}
}

// The Kerberos credential cache without a username (identity permanently unknown) keeps its tightened freshness
// window, and a sole fresh candidate is adopted there too.
func TestUnitOrphanRequesterTieBreak_SoleCandidateIsAdoptedWithAKerberosCCacheIdentity(t *testing.T) {
	identity := orphanIdentityForServer(t, &auth_providers.Server{
		AuthType: "kerberos", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
	})
	require.True(t, identity.permanentlyUnavailable)
	now := time.Now().UTC()
	criteria := orphanRetryCriteria(now)
	criteria.Identity = identity

	match, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{orphanTieBreakCert(1, now, orphanOtherRequester)}, criteria)
	require.NoError(t, err)
	assert.Equal(t, 1, match.Id)

	_, err = findOrphanedCertificateMatch(
		[]api.GetCertificateResponse{orphanTieBreakCert(2, now.Add(-90*time.Second), orphanOtherRequester)}, criteria,
	)
	require.Error(t, err, "90s before the request is outside the tightened 30s window")
	assert.ErrorIs(t, err, errOrphanNoMatch)
}

// ---- several candidates ----

// Two candidates, one recorded under the provider's own identity: that one is adopted, in either order, also
// beside a candidate without a requester name.
func TestUnitOrphanRequesterTieBreak_TwoCandidates_TheOneRecordedUnderTheProvidersIdentityIsAdopted(t *testing.T) {
	for _, id := range orphanTieBreakIdentities() {
		t.Run(id.name, func(t *testing.T) {
			identity := orphanIdentityForServer(t, id.server)
			for _, own := range id.own {
				now := time.Now().UTC()
				criteria := orphanRetryCriteria(now)
				criteria.Identity = identity
				other := orphanTieBreakCert(1, now, orphanOtherRequester)
				mine := orphanTieBreakCert(2, now, own)
				unnamed := orphanTieBreakCert(3, now, "")

				for _, certs := range [][]api.GetCertificateResponse{{other, mine}, {mine, other}, {unnamed, other, mine}} {
					match, err := findOrphanedCertificateMatch(certs, criteria)
					require.NoErrorf(t, err, "own requester %q", own)
					assert.Equalf(t, 2, match.Id, "own requester %q", own)
				}
			}
		})
	}
}

// Two candidates, neither recorded under the provider's own identity (one has another name, one none): not
// adopted, and the refusal is final, not retried.
func TestUnitOrphanRequesterTieBreak_TwoCandidates_NoneRecordedUnderTheProvidersIdentity_FailsClosed(t *testing.T) {
	for _, id := range orphanTieBreakIdentities() {
		t.Run(id.name, func(t *testing.T) {
			clock := newFakeOrphanClock()
			criteria := orphanRetryCriteria(clock.Now())
			criteria.Identity = orphanIdentityForServer(t, id.server)
			a := orphanTieBreakCert(1, clock.Now(), orphanOtherRequester)
			b := orphanTieBreakCert(2, clock.Now().Add(5*time.Second), "")

			_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{a, b}, criteria)
			requireOrphanAmbiguity(t, err, a, b)
			assert.Contains(t, err.Error(), "none of them has a requester name the provider recognizes")

			search := &scriptedSearch{results: [][]api.GetCertificateResponse{{a, b}, {a}}}
			match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))
			assert.Nil(t, match)
			requireOrphanAmbiguity(t, err, a, b)
			assert.Equal(t, 1, stats.Attempts, "an ambiguity ends the search")
			assert.Empty(t, clock.sleeps)
		})
	}
}

// Two candidates when the provider's identity is unknown (no username or client ID, an access token, or a
// Kerberos credential cache without a username): the requester name cannot choose, so nothing is adopted, even
// when a candidate carries a plausible-looking name.
func TestUnitOrphanRequesterTieBreak_TwoCandidates_UnknownIdentity_FailsClosed(t *testing.T) {
	identities := map[string]orphanRecoveryIdentity{
		"zero value":               {},
		"basic without a username": orphanIdentityForServer(t, &auth_providers.Server{AuthType: "basic"}),
		"oauth access token":       orphanIdentityForServer(t, &auth_providers.Server{AuthType: "oauth", AccessToken: "test-only-token"}),
		"kerberos ccache without a username": orphanIdentityForServer(t, &auth_providers.Server{
			AuthType: "kerberos", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
		}),
	}
	for name, identity := range identities {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, identity.candidates)
			now := time.Now().UTC()
			criteria := orphanRetryCriteria(now)
			criteria.Identity = identity
			a := orphanTieBreakCert(1, now, "my-client")
			b := orphanTieBreakCert(2, now, orphanOtherRequester)

			_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{a, b}, criteria)
			requireOrphanAmbiguity(t, err, a, b)
			assert.Contains(t, err.Error(), "does not know the requester name Command records for its own identity")
		})
	}
}

// Two candidates both recorded under the provider's own identity (the same name, or two of its name forms):
// the requester name cannot choose, so nothing is adopted.
func TestUnitOrphanRequesterTieBreak_TwoCandidatesBothRecordedUnderTheProvidersIdentity_FailsClosed(t *testing.T) {
	for _, id := range orphanTieBreakIdentities() {
		t.Run(id.name, func(t *testing.T) {
			now := time.Now().UTC()
			criteria := orphanRetryCriteria(now)
			criteria.Identity = orphanIdentityForServer(t, id.server)
			for _, pair := range [][2]string{{id.own[0], id.own[0]}, {id.own[0], id.own[1]}} {
				a := orphanTieBreakCert(1, now, pair[0])
				b := orphanTieBreakCert(2, now, pair[1])
				third := orphanTieBreakCert(3, now, orphanOtherRequester)

				_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{a, b}, criteria)
				requireOrphanAmbiguity(t, err, a, b)
				assert.Contains(t, err.Error(), "2 of them have a requester name the provider recognizes")

				_, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{a, third, b}, criteria)
				requireOrphanAmbiguity(t, err, a, third, b)
			}
		})
	}
}

// The ambiguity error lists at most 10 certificates, then how many more there are; a missing serial says so.
func TestUnitOrphanRequesterTieBreak_AmbiguityListIsCapped(t *testing.T) {
	now := time.Now().UTC()
	criteria := orphanRetryCriteria(now)
	var certs []api.GetCertificateResponse
	for id := 1; id <= 12; id++ {
		certs = append(certs, orphanTieBreakCert(id, now, orphanOtherRequester))
	}
	certs[0].SerialNumber = ""

	_, err := findOrphanedCertificateMatch(certs, criteria)
	require.Error(t, err)
	assert.ErrorIs(t, err, errOrphanAmbiguous)
	assert.Contains(t, err.Error(), "12 certificates matching the enrollment request")
	assert.Contains(t, err.Error(), "certificate 1 (serial unknown, issued ")
	assert.Contains(t, err.Error(), "certificate 10 (serial 0A0A, issued ")
	assert.NotContains(t, err.Error(), "certificate 11 (")
	assert.Contains(t, err.Error(), "and 2 more")
}

// ---- zero candidates and the other discriminators ----

// Zero candidates is unchanged: a certificate recorded under the provider's own identity that fails another
// discriminator is not a candidate, and nothing matching is the retryable no-match outcome.
func TestUnitOrphanRequesterTieBreak_ZeroCandidatesUnchanged(t *testing.T) {
	for _, id := range append(orphanTieBreakIdentities(), orphanRequesterFilterIdentities()...) {
		t.Run(id.name, func(t *testing.T) {
			clock := newFakeOrphanClock()
			criteria := orphanRetryCriteria(clock.Now())
			criteria.Identity = orphanIdentityForServer(t, id.server)

			wrongTemplate := orphanTieBreakCert(1, clock.Now(), id.own[0])
			wrongTemplate.TemplateId = 99
			wrongCA := orphanTieBreakCert(2, clock.Now(), id.own[0])
			wrongCA.CertificateAuthorityName = `ca-host.example.com\OtherCA`
			noImportDate := orphanTieBreakCert(3, clock.Now(), id.own[0])
			noImportDate.ImportDate = "not a timestamp"
			stale := orphanTieBreakCert(4, clock.Now().Add(-time.Hour), id.own[0])
			otherCN := orphanTieBreakCert(5, clock.Now(), id.own[0])
			otherCN.IssuedCN = "other." + orphanRetryCN

			for _, certs := range [][]api.GetCertificateResponse{
				{}, {wrongTemplate}, {wrongCA}, {noImportDate}, {stale}, {otherCN},
				{wrongTemplate, wrongCA, noImportDate, stale, otherCN},
			} {
				_, err := findOrphanedCertificateMatch(certs, criteria)
				require.Error(t, err)
				assert.ErrorIs(t, err, errOrphanNoMatch)
				assert.Contains(t, err.Error(), "no certificate matching the enrollment request")
			}

			search := &scriptedSearch{results: [][]api.GetCertificateResponse{{wrongTemplate, stale}}}
			match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))
			assert.Nil(t, match)
			require.Error(t, err)
			assert.ErrorIs(t, err, errOrphanNoMatch)
			assert.Equal(t, 8, stats.Attempts, "no match is searched again until the bound, as before")
			assert.Contains(t, err.Error(), "searched for 5m0s in 8 attempts")
		})
	}
}

// For a CSR the public key is still required: a candidate recorded under the provider's own identity but for
// another key is never a candidate, so the requester name never chooses it, and a sole candidate with the
// CSR's key is adopted whatever its requester name.
func TestUnitOrphanRequesterTieBreak_CSRStillRequiresThePublicKeyMatch(t *testing.T) {
	now := time.Now().UTC()
	criteria := orphanRetryCriteria(now)
	criteria.Identity = orphanIdentityForServer(t, orphanTieBreakIdentities()[0].server)
	const wrongKeyID = 1
	var checked []int
	criteria.PublicKeyCheck = func(c api.GetCertificateResponse) (bool, error) {
		checked = append(checked, c.Id)
		return c.Id != wrongKeyID, nil
	}
	mineWrongKey := orphanTieBreakCert(wrongKeyID, now, "my-client")
	otherRightKey := orphanTieBreakCert(2, now, orphanOtherRequester)
	mineRightKey := orphanTieBreakCert(3, now, "my-client")

	_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{mineWrongKey}, criteria)
	require.Error(t, err, "the requester name does not stand in for the key")
	assert.ErrorIs(t, err, errOrphanNoMatch)

	match, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{otherRightKey}, criteria)
	require.NoError(t, err)
	assert.Equal(t, 2, match.Id, "a sole candidate with the CSR's key is adopted whatever its requester name")

	checked = nil
	match, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{mineWrongKey, otherRightKey}, criteria)
	require.NoError(t, err)
	assert.Equal(t, 2, match.Id, "the wrong-key certificate is not a candidate, so the right-key one is the only one")
	assert.Equal(t, []int{1, 2}, checked, "the key is compared for every candidate, whatever its requester name")

	match, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{otherRightKey, mineWrongKey, mineRightKey}, criteria)
	require.NoError(t, err)
	assert.Equal(t, 3, match.Id, "between the two with the CSR's key, the requester name chooses")

	criteria.PublicKeyCheck = func(api.GetCertificateResponse) (bool, error) {
		return false, errors.New("403 - the download was refused")
	}
	_, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{otherRightKey}, criteria)
	require.Error(t, err, "a key that cannot be compared still fails closed")
	assert.ErrorIs(t, err, errOrphanSearchFailed)
}

// ---- through enrollPFXV2 and enrollCSR ----

// newTimeoutMockClientAs is newTimeoutMockClient with the legacy client's auth config reporting identity's
// auth type, username, domain, realm and client ID, which is where orphan recovery reads the provider's
// identity from.
func newTimeoutMockClientAs(
	t *testing.T, srv *httptest.Server, timeoutPathSubstr string, callCount *int, identity *auth_providers.Server,
) (*api.Client, *keyfactor.APIClient) {
	t.Helper()
	client, sdkClient := newTimeoutMockClient(t, srv, timeoutPathSubstr, callCount)
	legacy, ok := client.AuthClient.(*mockLeafAuth)
	require.True(t, ok)
	server := *legacy.server
	server.AuthType = identity.AuthType
	server.Username = identity.Username
	server.Domain = identity.Domain
	server.KerberosRealm = identity.KerberosRealm
	server.ClientID = identity.ClientID
	legacy.server = &server
	return client, sdkClient
}

// pfxTieBreakServer serves the certificate search (certs) and Certificates/Recover, counting Recover calls.
func pfxTieBreakServer(
	t *testing.T, certs []api.GetCertificateResponse, pfxB64 string, recovers *int32,
) *httptest.Server {
	t.Helper()
	inner := certSearchAndRecoverHandler(t, certs, pfxB64)
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "Certificates/Recover") {
			atomic.AddInt32(recovers, 1)
		}
		inner(w, r)
	}))
}

func testPFXBlob(t *testing.T, commonName, password string) string {
	t.Helper()
	leaf, leafKey := buildSelfSignedLeaf(t, commonName)
	pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, nil, password)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(pfxDER)
}

func warningDetail(diags diag.Diagnostics, summary string) string {
	for _, d := range diags.Warnings() {
		if d.Summary() == summary {
			return d.Detail()
		}
	}
	return ""
}

// The evidence case: OAuth client credentials, and Command recorded the identity provider's service account,
// not the client ID, as the requester of the only certificate that matches. It is adopted, with the usual
// adoption warning and no tie-breaker note.
func TestUnitEnrollPFX_TimeoutRecovery_OAuthSoleMatchUnderAnotherRequesterNameIsAdopted(t *testing.T) {
	const (
		commonName = "tf-unit-orphan-oauth-requester.example.com"
		password   = "TestPassword123!"
	)
	orphan := realisticOrphanCert(1143, commonName, "SomeTemplate", time.Now().UTC())
	orphan.RequesterName = orphanOtherRequester
	var recovers int32
	srv := pfxTieBreakServer(t, []api.GetCertificateResponse{orphan}, testPFXBlob(t, commonName, password), &recovers)
	defer srv.Close()

	var enrollAttempts int
	client, sdkClient := newTimeoutMockClientAs(t, srv, "Enrollment/PFX", &enrollAttempts, orphanTieBreakIdentities()[0].server)
	require.Equal(t, []string{"my-client"}, orphanRecoveryIdentityForClient(client).candidates)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

	require.False(t, diags.HasError(), "%v", diags)
	require.NotNil(t, result)
	assert.EqualValues(t, 1143, result.CertificateId.Value)
	assert.Equal(t, 1, enrollAttempts, "recovery never enrolls again")
	assert.Equal(t, int32(1), atomic.LoadInt32(&recovers))
	assert.Contains(t, warningDetail(diags, orphanAdoptedSummary), "1143")
	assert.Empty(t, warningDetail(diags, orphanTieBreakSummary), "a sole match needs no tie-breaker")
}

// Two PFX matches, one recorded under the provider's client ID: that one is adopted, and a warning says the
// requester name chose it.
func TestUnitEnrollPFX_TimeoutRecovery_RequesterNameChoosesBetweenTwoMatches(t *testing.T) {
	const (
		commonName = "tf-unit-orphan-pfx-tiebreak.example.com"
		password   = "TestPassword123!"
	)
	now := time.Now().UTC()
	other := realisticOrphanCert(111, commonName, "SomeTemplate", now)
	other.RequesterName = orphanOtherRequester
	mine := realisticOrphanCert(222, commonName, "SomeTemplate", now)
	mine.RequesterName = "My-Client"
	var recovers int32
	srv := pfxTieBreakServer(t, []api.GetCertificateResponse{other, mine}, testPFXBlob(t, commonName, password), &recovers)
	defer srv.Close()

	var enrollAttempts int
	client, sdkClient := newTimeoutMockClientAs(t, srv, "Enrollment/PFX", &enrollAttempts, orphanTieBreakIdentities()[0].server)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

	require.False(t, diags.HasError(), "%v", diags)
	require.NotNil(t, result)
	assert.EqualValues(t, 222, result.CertificateId.Value)
	assert.Equal(t, int32(1), atomic.LoadInt32(&recovers), "only the chosen certificate's key is recovered")
	note := warningDetail(diags, orphanTieBreakSummary)
	require.NotEmpty(t, note, "the tie-breaker is reported: %v", diags)
	assert.Contains(t, note, "2 certificates")
	assert.Contains(t, note, "Certificate 222")
	assert.Contains(t, warningDetail(diags, orphanAdoptedSummary), "222")
}

// Two PFX matches, neither recorded under the provider's identity: nothing is adopted, no key material is
// recovered, and the error lists both certificates.
func TestUnitEnrollPFX_TimeoutRecovery_TwoMatchesNoneUnderTheProvidersIdentity_FailsClosed(t *testing.T) {
	const (
		commonName = "tf-unit-orphan-pfx-ambiguous.example.com"
		password   = "TestPassword123!"
	)
	now := time.Now().UTC()
	a := realisticOrphanCert(111, commonName, "SomeTemplate", now)
	a.RequesterName, a.SerialNumber = orphanOtherRequester, "0A0111"
	b := realisticOrphanCert(222, commonName, "SomeTemplate", now)
	b.RequesterName, b.SerialNumber = "someone-else@example.com", "0A0222"
	pfxB64 := testPFXBlob(t, commonName, password)
	var recovers int32
	srv := pfxTieBreakServer(t, []api.GetCertificateResponse{a, b}, pfxB64, &recovers)
	defer srv.Close()

	var enrollAttempts int
	client, sdkClient := newTimeoutMockClientAs(t, srv, "Enrollment/PFX", &enrollAttempts, orphanTieBreakIdentities()[0].server)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Equal(t, int32(0), atomic.LoadInt32(&recovers), "no key material is recovered for an ambiguous result")
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	require.NotEmpty(t, detail, "got: %v", diags)
	assert.Contains(t, detail, "2 certificates matching the enrollment request")
	assert.Contains(t, detail, "certificate 111 (serial 0A0111, issued ")
	assert.Contains(t, detail, "certificate 222 (serial 0A0222, issued ")
	assert.Contains(t, detail, "none of them has a requester name the provider recognizes")
	for _, d := range diags {
		assert.NotContains(t, d.Detail(), pfxB64[:32], "no key material in any diagnostic")
	}
	assert.Empty(t, warningDetail(diags, orphanAdoptedSummary))
}

// enrollCSRAs is enrollCSRVia with the provider authenticated as identity.
func enrollCSRAs(
	t *testing.T, srv *httptest.Server, plan *CommandCertificate, identity *auth_providers.Server,
) (*CommandCertificate, diag.Diagnostics, int) {
	t.Helper()
	var enrollAttempts int
	client, sdkClient := newTimeoutMockClientAs(t, srv, "Enrollment/CSR", &enrollAttempts, identity)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}
	result, diags := r.enrollCSR(context.Background(), plan.CSR.Value, plan)
	return result, diags, enrollAttempts
}

// A CSR's sole match (the CSR's key) recorded under another requester name is adopted.
func TestUnitEnrollCSR_TimeoutRecovery_SoleMatchUnderAnotherRequesterNameIsAdopted(t *testing.T) {
	for _, id := range orphanTieBreakIdentities() {
		t.Run(id.name, func(t *testing.T) {
			f := newTimedOutCSRFixture(t)
			row := csrOrphanRow(777, f.issued, time.Now().UTC())
			row.RequesterName = orphanOtherRequester
			f.command.rows = []api.GetCertificateResponse{row}
			srv := httptest.NewTLSServer(f.command.handler())
			defer srv.Close()

			result, diags, enrollAttempts := enrollCSRAs(t, srv, newMinimalCSRPlan(f.csrPEM), id.server)

			require.False(t, diags.HasError(), "%v", diags)
			require.NotNil(t, result)
			assert.Equal(t, "777", result.ID.Value)
			assert.Equal(t, 1, enrollAttempts)
			assert.True(t, hasWarning(diags, orphanAdoptedSummary), "got: %v", diags)
			assert.False(t, hasWarning(diags, orphanTieBreakSummary), "a sole match needs no tie-breaker")
		})
	}
}

// Two certificates for the CSR's key, one recorded under the provider's identity: that one is adopted and the
// tie-breaker is reported. A third certificate under the provider's identity but for another key is not a
// candidate.
func TestUnitEnrollCSR_TimeoutRecovery_RequesterNameChoosesBetweenTwoCertificatesForTheKey(t *testing.T) {
	f := newTimedOutCSRFixture(t)
	_, otherKey := newTestCSR(t, pkix.Name{CommonName: csrOrphanCN}, []string{csrOrphanSAN}, nil, nil)
	f.command.issued[778] = f.issued
	f.command.issued[779] = issueCertFor(t, csrOrphanCN, []string{csrOrphanSAN}, &otherKey.PublicKey, 0x0A0B0E)
	other := csrOrphanRow(777, f.issued, time.Now().UTC())
	other.RequesterName = orphanOtherRequester
	mine := csrOrphanRow(778, f.issued, time.Now().UTC())
	mine.RequesterName = "my-client"
	mineOtherKey := csrOrphanRow(779, f.command.issued[779], time.Now().UTC())
	mineOtherKey.RequesterName = "my-client"
	f.command.rows = []api.GetCertificateResponse{other, mineOtherKey, mine}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRAs(t, srv, newMinimalCSRPlan(f.csrPEM), orphanTieBreakIdentities()[0].server)

	require.False(t, diags.HasError(), "%v", diags)
	require.NotNil(t, result)
	assert.Equal(t, "778", result.ID.Value)
	note := warningDetail(diags, orphanTieBreakSummary)
	require.NotEmpty(t, note, "the tie-breaker is reported: %v", diags)
	assert.Contains(t, note, "2 certificates", "the other-key certificate was not a candidate")
	assert.Contains(t, note, "Certificate 778")
	assert.True(t, hasWarning(diags, orphanAdoptedSummary), "got: %v", diags)
}

// Two certificates for the CSR's key and the provider's identity unknown: nothing is adopted.
func TestUnitEnrollCSR_TimeoutRecovery_TwoCertificatesForTheKeyUnknownIdentity_FailsClosed(t *testing.T) {
	f := newTimedOutCSRFixture(t)
	f.command.issued[778] = f.issued
	a := csrOrphanRow(777, f.issued, time.Now().UTC())
	a.RequesterName = orphanOtherRequester
	b := csrOrphanRow(778, f.issued, time.Now().UTC())
	b.RequesterName = "my-client"
	f.command.rows = []api.GetCertificateResponse{a, b}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRAs(t, srv, newMinimalCSRPlan(f.csrPEM), &auth_providers.Server{AuthType: "oauth"})

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	assert.Contains(t, detail, "2 certificates matching the enrollment request")
	assert.Contains(t, detail, "certificate 777 (serial 0A0B0C, issued ")
	assert.Contains(t, detail, "certificate 778 (serial 0A0B0C, issued ")
	assert.Contains(t, detail, "does not know the requester name Command records for its own identity")
}

// ---- where the provider knows the names Command records ----

// The auth modes in which the provider can derive the name Command records, and those in which it can't.
func TestUnitOrphanRecoveryIdentityForClient_RecordedNameUnknownPerAuthMode(t *testing.T) {
	cases := map[string]struct {
		server *auth_providers.Server
		want   bool
	}{
		"basic": {&auth_providers.Server{AuthType: "basic", Username: "alice", Password: "test-only-password"}, false},
		"basic, auth type inferred": {
			&auth_providers.Server{Username: "alice", Password: "test-only-password"}, false,
		},
		"kerberos password with realm": {&auth_providers.Server{
			AuthType: "kerberos", Username: "alice", Password: "test-only-password", KerberosRealm: orphanKrbTestRealm,
		}, false},
		"kerberos user@REALM username": {&auth_providers.Server{
			AuthType: "kerberos", Username: "alice@corp.example.com", Password: "test-only-password",
		}, false},
		"kerberos keytab with realm": {&auth_providers.Server{
			AuthType: "kerberos", Username: "alice", KerberosKeytab: "/etc/keyfactor/alice.keytab", KerberosRealm: orphanKrbTestRealm,
		}, false},
		"kerberos ccache with username and realm": {&auth_providers.Server{
			AuthType: "kerberos", Username: "alice", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
		}, false},
		"kerberos keytab, username without a realm": {&auth_providers.Server{
			AuthType: "kerberos", Username: "alice", KerberosKeytab: "/etc/keyfactor/alice.keytab",
		}, true},
		"kerberos ccache without a username": {&auth_providers.Server{
			AuthType: "kerberos", KerberosCCache: "/tmp/krb5cc_1000", KerberosRealm: orphanKrbTestRealm,
		}, true},
		"oauth client credentials": {&auth_providers.Server{
			AuthType: "oauth", ClientID: "my-client", ClientSecret: "test-only-secret",
		}, true},
		"oauth client credentials, auth type inferred": {&auth_providers.Server{
			ClientID: "my-client", ClientSecret: "test-only-secret",
		}, true},
		"oauth access token": {&auth_providers.Server{AuthType: "oauth", AccessToken: "test-only-token"}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, orphanIdentityForServer(t, tc.server).recordedNameUnknown)
		})
	}
}

// A sole candidate recorded under a name the provider doesn't recognize is not adopted where the recorded names
// are known. The no-match error names the recorded requester and the names the provider recognizes, and the
// search is repeated as for any other no-match.
func TestUnitOrphanRequesterFilter_SoleCandidateUnderAnotherRequesterIsNotAdopted(t *testing.T) {
	for _, id := range orphanRequesterFilterIdentities() {
		t.Run(id.name, func(t *testing.T) {
			clock := newFakeOrphanClock()
			criteria := orphanRetryCriteria(clock.Now())
			criteria.Identity = orphanIdentityForServer(t, id.server)
			require.False(t, criteria.Identity.recordedNameUnknown)

			for _, requester := range []string{orphanOtherRequester, `CORP\bob`, "alice@OTHER.EXAMPLE.COM"} {
				cert := orphanTieBreakCert(1143, clock.Now(), requester)
				_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{cert}, criteria)
				require.Errorf(t, err, "requester %q", requester)
				assert.ErrorIs(t, err, errOrphanNoMatch)
				assert.Contains(t, err.Error(), "no certificate matching the enrollment request")
				assert.Contains(t, err.Error(), "1 certificate matches every other rule but is recorded under a requester "+
					"name the provider does not recognize as its own identity: certificate 1143 (requester '"+requester+"')")
				assert.Contains(t, err.Error(), "The provider recognizes: 'alice'")
			}

			search := &scriptedSearch{results: [][]api.GetCertificateResponse{{orphanTieBreakCert(1143, clock.Now(), `CORP\bob`)}}}
			match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))
			assert.Nil(t, match)
			require.Error(t, err)
			assert.ErrorIs(t, err, errOrphanNoMatch)
			assert.Equal(t, 8, stats.Attempts, "searched again until the bound, as for any no-match")
			assert.Contains(t, err.Error(), `certificate 1143 (requester 'CORP\bob')`)
		})
	}
}

// Where the recorded names are known, a sole candidate with no requester name, or recorded under the provider's
// own identity, is adopted, and of two candidates the one recorded under another name is excluded, so the other
// is adopted as the only match, not by the tie-breaker.
func TestUnitOrphanRequesterFilter_OwnOrNoRequesterNameIsAdopted(t *testing.T) {
	for _, id := range orphanRequesterFilterIdentities() {
		t.Run(id.name, func(t *testing.T) {
			clock := newFakeOrphanClock()
			criteria := orphanRetryCriteria(clock.Now())
			criteria.Identity = orphanIdentityForServer(t, id.server)

			for _, requester := range append([]string{""}, id.own...) {
				match, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{orphanTieBreakCert(1, clock.Now(), requester)}, criteria)
				require.NoErrorf(t, err, "requester %q", requester)
				assert.Equal(t, 1, match.Id)
			}

			other := orphanTieBreakCert(1, clock.Now(), orphanOtherRequester)
			mine := orphanTieBreakCert(2, clock.Now(), id.own[1])
			search := &scriptedSearch{results: [][]api.GetCertificateResponse{{other, mine}}}
			match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))
			require.NoError(t, err)
			assert.Equal(t, 2, match.Id)
			assert.Equal(t, 0, stats.ChosenByRequesterFrom, "the other certificate was excluded, not out-voted")
		})
	}
}

// Where the recorded names are known, several candidates that all pass the requester check (recorded under the
// provider's own identity, or with no requester name) fail closed.
func TestUnitOrphanRequesterFilter_SeveralMatchingCandidatesFailClosed(t *testing.T) {
	for _, id := range orphanRequesterFilterIdentities() {
		t.Run(id.name, func(t *testing.T) {
			now := time.Now().UTC()
			criteria := orphanRetryCriteria(now)
			criteria.Identity = orphanIdentityForServer(t, id.server)
			mine := orphanTieBreakCert(1, now, id.own[0])
			unnamed := orphanTieBreakCert(2, now, "")
			mineToo := orphanTieBreakCert(3, now, id.own[1])

			_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{mine, unnamed}, criteria)
			requireOrphanAmbiguity(t, err, mine, unnamed)
			assert.Contains(t, err.Error(), "recorded under the provider's own identity: 1; with no requester name: 1")

			_, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{mine, mineToo}, criteria)
			requireOrphanAmbiguity(t, err, mine, mineToo)
			assert.Contains(t, err.Error(), "recorded under the provider's own identity: 2; with no requester name: 0")
		})
	}
}

// A requester name with control characters is shown with them escaped.
func TestUnitOrphanRequesterFilter_ExclusionShowsControlCharactersEscaped(t *testing.T) {
	now := time.Now().UTC()
	criteria := orphanRetryCriteria(now)
	criteria.Identity = orphanIdentityForServer(t, orphanRequesterFilterIdentities()[0].server)

	_, err := findOrphanedCertificateMatch([]api.GetCertificateResponse{orphanTieBreakCert(7, now, "bob\nsecond line")}, criteria)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "\n")
	assert.Contains(t, err.Error(), `certificate 7 (requester 'bob\u000asecond line')`)
}

// Through enrollPFXV2: with basic or Kerberos authentication, the only matching certificate recorded under
// another requester name is not adopted, its key is not recovered, and the error names the recorded requester.
func TestUnitEnrollPFX_TimeoutRecovery_SoleMatchUnderAnotherKnownRequesterIsNotAdopted(t *testing.T) {
	for _, id := range orphanRequesterFilterIdentities() {
		t.Run(id.name, func(t *testing.T) {
			const (
				commonName = "tf-unit-orphan-pfx-requester-filter.example.com"
				password   = "TestPassword123!"
			)
			orphan := realisticOrphanCert(1143, commonName, "SomeTemplate", time.Now().UTC())
			orphan.RequesterName = `CORP\bob`
			var recovers int32
			srv := pfxTieBreakServer(t, []api.GetCertificateResponse{orphan}, testPFXBlob(t, commonName, password), &recovers)
			defer srv.Close()

			var enrollAttempts int
			client, sdkClient := newTimeoutMockClientAs(t, srv, "Enrollment/PFX", &enrollAttempts, id.server)
			r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

			result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

			require.True(t, diags.HasError())
			assert.Nil(t, result)
			assert.Equal(t, 1, enrollAttempts)
			assert.Equal(t, int32(0), atomic.LoadInt32(&recovers), "no key material is recovered")
			detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
			require.NotEmpty(t, detail, "got: %v", diags)
			assert.Contains(t, detail, `certificate 1143 (requester 'CORP\bob')`)
			assert.Empty(t, warningDetail(diags, orphanAdoptedSummary))
		})
	}
}

// Through enrollCSR: with Kerberos and a known realm, a certificate for the CSR's key recorded under another
// user's name is not adopted, and the error names the recorded requester.
func TestUnitEnrollCSR_TimeoutRecovery_SoleMatchUnderAnotherKnownRequesterIsNotAdopted(t *testing.T) {
	f := newTimedOutCSRFixture(t)
	row := csrOrphanRow(777, f.issued, time.Now().UTC())
	row.RequesterName = `CORP\bob`
	f.command.rows = []api.GetCertificateResponse{row}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRAs(t, srv, newMinimalCSRPlan(f.csrPEM), orphanRequesterFilterIdentities()[1].server)

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Equal(t, 0, f.command.downloadsOf(777), "a certificate excluded by its requester name is not downloaded")
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	assert.Contains(t, detail, `certificate 777 (requester 'CORP\bob')`)
	assert.Contains(t, detail, `'corp\alice'`, "the names the provider recognizes are shown")
}
