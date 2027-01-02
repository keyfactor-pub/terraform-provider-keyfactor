package keyfactor

// Tests for the orphan recovery of a CSR enrollment (helpers_orphan_csr.go).
//
// A CSR enrollment that times out may still have been completed by Command. Create used to fail with a note
// about `terraform import`; it now searches for the certificate, with the PFX recovery's rules plus one: the
// certificate must carry the CSR's public key. The end-to-end tests go through enrollCSR with a fake Command
// (an in-process HTTPS server) and a RoundTripper that turns the Enrollment/CSR request into a synthetic
// timeout, with an injected clock so no test waits.

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const csrOrphanCN = "tf-unit-csr-orphan.example.com"
const csrOrphanSAN = "san.tf-unit-csr-orphan.example.com"

// newTestCSR builds a PEM CSR (ECDSA P-256, so no test pays for RSA key generation) and returns it with its key.
func newTestCSR(t *testing.T, subject pkix.Name, dns []string, ips []net.IP, uris []*url.URL) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.CreateCertificateRequest(
		rand.Reader,
		&x509.CertificateRequest{Subject: subject, DNSNames: dns, IPAddresses: ips, URIs: uris},
		key,
	)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})), key
}

// issuedCSRCert is a certificate a fake CA issued for a public key, with the CA that signed it.
type issuedCSRCert struct {
	leaf, ca       *x509.Certificate
	leafPEM, caPEM string
}

// issueCertFor signs a leaf for pub under a fresh CA.
func issueCertFor(t *testing.T, cn string, dns []string, pub crypto.PublicKey, serial int64) issuedCSRCert {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Issuing CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	ca, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)

	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     dns,
		NotBefore:    time.Now().Add(-10 * time.Minute),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, pub, caKey)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(leafDER)
	require.NoError(t, err)
	enc := func(c *x509.Certificate) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return issuedCSRCert{leaf: leaf, ca: ca, leafPEM: enc(leaf), caPEM: enc(ca)}
}

// csrOrphanRow is the record Command's certificate search returns for an issued certificate.
func csrOrphanRow(id int, issued issuedCSRCert, importDate time.Time) api.GetCertificateResponse {
	row := realisticOrphanCert(id, csrOrphanCN, "SomeTemplate", importDate)
	row.SerialNumber = "0A0B0C"
	row.Thumbprint = "AABBCCDDEEFF00112233445566778899AABBCCDD"
	row.IssuerDN = "CN=Test Issuing CA"
	row.CertRequestId = 4242
	row.SubjectAltNameElements = []api.SubjectAltNameElements{{Id: 1, Value: csrOrphanSAN, Type: sanTypeDNS}}
	return row
}

// fakeCSRCommand is a fake Command for the CSR recovery tests: the certificate search, Certificates/Download
// (P7B of the leaf and its CA, chosen by CertID) and, only when enrollBody is set, a successful Enrollment/CSR.
type fakeCSRCommand struct {
	t    *testing.T
	rows []api.GetCertificateResponse
	// issued maps a certificate ID to what Download returns for it.
	issued map[int]issuedCSRCert
	// enrollBody, when set, is answered to POST Enrollment/CSR (the normal, no-timeout enrollment).
	enrollBody []byte

	mu        sync.Mutex
	downloads map[int]int
}

func (f *fakeCSRCommand) downloadsOf(id int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloads[id]
}

func (f *fakeCSRCommand) handler() http.HandlerFunc {
	search := certsToSDKSearchJSON(f.t, f.rows)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimRight(r.URL.Path, "/")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(path, "Certificates"):
			_, _ = w.Write(search)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "Certificates/Download"):
			var body struct{ CertID int }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			if f.downloads == nil {
				f.downloads = map[int]int{}
			}
			f.downloads[body.CertID]++
			f.mu.Unlock()
			issued, ok := f.issued[body.CertID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"Message":"certificate not found"}`))
				return
			}
			p7b := buildRootFirstP7B(f.t, issued.ca, issued.leaf)
			out, _ := json.Marshal(map[string]string{"Content": p7b})
			_, _ = w.Write(out)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "Enrollment/CSR"):
			if f.enrollBody == nil {
				f.t.Errorf("Enrollment/CSR reached the fake Command -- the timeout RoundTripper should have intercepted it")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(f.enrollBody)
		case strings.HasSuffix(path, "EnrollmentPatterns"), strings.HasSuffix(path, "Templates"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}
}

// newMinimalCSRPlan is a plan with just what enrollCSR reads, modelled on newMinimalPFXPlan.
func newMinimalCSRPlan(csrPEM string) *CommandCertificate {
	nullList := types.List{ElemType: types.StringType, Null: true}
	return &CommandCertificate{
		CommonName:          types.String{Null: true},
		CSR:                 types.String{Value: csrPEM},
		CertificateTemplate: types.String{Value: "SomeTemplate"},
		EnrollmentPattern:   types.String{Null: true},
		CertificateFormat:   types.String{Null: true},
		DNSSANs:             nullList,
		IPSANs:              nullList,
		URISANs:             nullList,
		CollectionId:        types.Int64{Value: 0},
	}
}

// enrollCSRVia runs enrollCSR against srv. A request to a path containing timeoutPath times out.
func enrollCSRVia(
	t *testing.T, ctx context.Context, srv *httptest.Server, timeoutPath string, plan *CommandCertificate,
) (*CommandCertificate, diag.Diagnostics, int) {
	t.Helper()
	var enrollAttempts int
	client, sdkClient := newTimeoutMockClient(t, srv, timeoutPath, &enrollAttempts)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}
	result, diags := r.enrollCSR(ctx, plan.CSR.Value, plan)
	return result, diags, enrollAttempts
}

func diagDetail(diags diag.Diagnostics, summary string) string {
	for _, d := range diags.Errors() {
		if d.Summary() == summary {
			return d.Detail()
		}
	}
	return ""
}

func hasWarning(diags diag.Diagnostics, summary string) bool {
	for _, d := range diags.Warnings() {
		if d.Summary() == summary {
			return true
		}
	}
	return false
}

// ---- parsing the CSR ----

func TestUnitParseCSRForOrphanRecovery(t *testing.T) {
	csrPEM, key := newTestCSR(
		t,
		pkix.Name{
			CommonName: csrOrphanCN, Organization: []string{"Example Org"}, OrganizationalUnit: []string{"Ops", "Web"},
			Locality: []string{"Cleveland"}, Province: []string{"OH"}, Country: []string{"US"},
		},
		[]string{csrOrphanSAN}, []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("2001:db8::1")},
		[]*url.URL{{Scheme: "spiffe", Host: "example.org", Path: "/svc"}},
	)
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)

	got, err := parseCSRForOrphanRecovery(strings.ReplaceAll(csrPEM, "\n", "\r\n")) // a CRLF CSR parses too
	require.NoError(t, err)

	assert.Equal(t, spki, got.PublicKeyInfo)
	assert.Equal(t, csrOrphanCN, got.Subject.SubjectCommonName)
	assert.Equal(t, "Example Org", got.Subject.SubjectOrganization)
	assert.Equal(t, "Cleveland", got.Subject.SubjectLocality)
	assert.Equal(t, "OH", got.Subject.SubjectState)
	assert.Equal(t, "US", got.Subject.SubjectCountry)
	assert.Empty(t, got.Subject.SubjectOrganizationalUnit, "an attribute with two values is not a discriminator")
	require.NotNil(t, got.SANs)
	assert.Equal(t, []string{csrOrphanSAN}, got.SANs.DNS)
	assert.Equal(t, []string{"192.0.2.10", "2001:db8::1"}, got.SANs.IP4, "both families, compared by type")
	assert.Equal(t, []string{"spiffe://example.org/svc"}, got.SANs.URI)
}

func TestUnitParseCSRForOrphanRecovery_NoSANsIsNilAndBadInputFails(t *testing.T) {
	csrPEM, _ := newTestCSR(t, pkix.Name{CommonName: csrOrphanCN}, nil, nil, nil)
	got, err := parseCSRForOrphanRecovery(csrPEM)
	require.NoError(t, err)
	assert.Nil(t, got.SANs)

	for name, in := range map[string]string{
		"empty":       "",
		"not a CSR":   "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
		"garbage PEM": "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----\n",
	} {
		_, err := parseCSRForOrphanRecovery(in)
		assert.Error(t, err, name)
	}
}

func TestUnitMergeOrphanSANs(t *testing.T) {
	assert.Nil(t, mergeOrphanSANs(nil, nil))
	assert.Nil(t, mergeOrphanSANs(&api.SANs{}, &api.SANs{}))

	merged := mergeOrphanSANs(
		&api.SANs{DNS: []string{"A.example.com", "b.example.com"}, IP4: []string{"192.0.2.10"}, IP6: []string{"2001:db8::1"}},
		&api.SANs{
			DNS: []string{"a.EXAMPLE.com", "c.example.com"}, IP4: []string{"192.0.2.10", "2001:0db8:0:0:0:0:0:1"},
			URI: []string{"spiffe://example.org/svc"},
		},
	)
	require.NotNil(t, merged)
	assert.Equal(t, []string{"A.example.com", "b.example.com", "c.example.com"}, merged.DNS, "case-insensitive union")
	assert.Equal(t, []string{"192.0.2.10", "2001:db8::1"}, merged.IP4, "addresses compare canonically")
	assert.Equal(t, []string{"spiffe://example.org/svc"}, merged.URI)
}

// ---- the public key rule in the match and the search ----

func TestUnitFindOrphanedCertificateMatch_PublicKeyCheck_RejectsADifferentKeyAndIsAnAddedRule(t *testing.T) {
	start := time.Now().UTC()
	criteria := orphanRetryCriteria(start)
	sameKey := orphanRetryMatch(1, start)
	otherKey := orphanRetryMatch(2, start)
	wrongTemplate := orphanRetryMatch(3, start)
	wrongTemplate.TemplateId = 99 // right key, but fails a rule that has always applied

	var checked []int
	criteria.PublicKeyCheck = func(c api.GetCertificateResponse) (bool, error) {
		checked = append(checked, c.Id)
		return c.Id != 2, nil // everything but certificate 2 has the CSR's key
	}

	match, err := findOrphanedCertificateMatch(
		[]api.GetCertificateResponse{otherKey, wrongTemplate, sameKey}, criteria,
	)
	require.NoError(t, err)
	assert.Equal(t, 1, match.Id, "the different key and the wrong template are both rejected")
	assert.Equal(t, []int{2, 1}, checked, "the key is compared only for candidates that pass every other rule")

	// Only the different-key certificate: nothing matches, and that is the retryable "not yet" outcome.
	_, err = findOrphanedCertificateMatch([]api.GetCertificateResponse{otherKey}, criteria)
	require.Error(t, err)
	assert.ErrorIs(t, err, errOrphanNoMatch)
}

func TestUnitFindOrphanedCertificateMatch_PublicKeyCheck_TwoCertificatesWithTheKeyAreAmbiguous(t *testing.T) {
	start := time.Now().UTC()
	criteria := orphanRetryCriteria(start)
	criteria.PublicKeyCheck = func(api.GetCertificateResponse) (bool, error) { return true, nil }

	_, err := findOrphanedCertificateMatch(
		[]api.GetCertificateResponse{orphanRetryMatch(1, start), orphanRetryMatch(2, start)}, criteria,
	)
	require.Error(t, err)
	assert.ErrorIs(t, err, errOrphanAmbiguous)
}

func TestUnitLocateOrphanedCertificate_PublicKeyCheckFailure_FailsClosed(t *testing.T) {
	start := newFakeOrphanClock().now
	criteria := orphanRetryCriteria(start)
	criteria.PublicKeyCheck = func(api.GetCertificateResponse) (bool, error) {
		return false, errors.New("403 - the download was refused")
	}
	clock := newFakeOrphanClock()
	search := &scriptedSearch{results: [][]api.GetCertificateResponse{{orphanRetryMatch(1, clock.now)}}}

	match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))

	require.Error(t, err)
	assert.Nil(t, match, "a candidate whose key cannot be read is not adopted")
	assert.ErrorIs(t, err, errOrphanSearchFailed)
	assert.Equal(t, 1, stats.Attempts, "a refusal is not retried")
	assert.Empty(t, clock.sleeps)
	assert.Contains(t, err.Error(), "could not compare the public key of certificate 1")
}

func TestUnitLocateOrphanedCertificate_PublicKeyCheckTimeout_IsRetriedLikeASearchTimeout(t *testing.T) {
	clock := newFakeOrphanClock()
	criteria := orphanRetryCriteria(clock.now)
	var calls int
	criteria.PublicKeyCheck = func(api.GetCertificateResponse) (bool, error) {
		calls++
		if calls == 1 {
			return false, syntheticTimeoutError{}
		}
		return true, nil
	}
	search := &scriptedSearch{results: [][]api.GetCertificateResponse{{orphanRetryMatch(1, clock.now)}}}

	match, stats, err := locateOrphanedCertificate(context.Background(), search.search, criteria, clock.policy(0, 0))

	require.NoError(t, err)
	require.NotNil(t, match)
	assert.Equal(t, 1, match.Id)
	assert.Equal(t, 2, stats.Attempts)
	assert.Equal(t, []time.Duration{15 * time.Second}, clock.sleeps)
}

// ---- through enrollCSR ----

// timedOutCSRFixture is a CSR whose enrollment times out and the certificate Command issued for it, with a few
// look-alikes the tests add or change.
type timedOutCSRFixture struct {
	csrPEM  string
	issued  issuedCSRCert
	command *fakeCSRCommand
	start   time.Time
}

func newTimedOutCSRFixture(t *testing.T) *timedOutCSRFixture {
	t.Helper()
	csrPEM, key := newTestCSR(t, pkix.Name{CommonName: csrOrphanCN}, []string{csrOrphanSAN}, nil, nil)
	issued := issueCertFor(t, csrOrphanCN, []string{csrOrphanSAN}, &key.PublicKey, 0x0A0B0C)
	return &timedOutCSRFixture{
		csrPEM:  csrPEM,
		issued:  issued,
		command: &fakeCSRCommand{t: t, issued: map[int]issuedCSRCert{777: issued}},
		start:   time.Now().UTC(),
	}
}

// useFakeOrphanClock installs the production search schedule on a clock that only moves when it sleeps.
func useFakeOrphanClock(t *testing.T) *fakeOrphanClock {
	t.Helper()
	clock := &fakeOrphanClock{now: time.Now().UTC()}
	policy := defaultOrphanSearchPolicy()
	policy.Now, policy.Sleep, policy.Jitter = clock.Now, clock.Sleep, 0
	useOrphanSearchPolicy(t, policy)
	return clock
}

func TestUnitEnrollCSR_TimeoutRecovery_AdoptsTheCertificateOnALaterAttempt(t *testing.T) {
	clock := useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	f.command.rows = []api.GetCertificateResponse{csrOrphanRow(777, f.issued, time.Now().UTC())}

	var searches int32
	srv := httptest.NewTLSServer(laterSearchHandler(t, 2, &searches, f.command.handler()))
	defer srv.Close()

	result, diags, enrollAttempts := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.False(t, diags.HasError(), "the certificate appeared on the third search: %v", diags)
	require.NotNil(t, result)
	assert.Equal(t, int32(3), atomic.LoadInt32(&searches), "two empty searches, then the one that finds it")
	assert.Equal(t, []time.Duration{15 * time.Second, 30 * time.Second}, clock.sleeps)
	assert.Equal(t, 1, enrollAttempts, "recovery must never enroll again")
	assert.Equal(t, 1, f.command.downloadsOf(777), "the certificate is downloaded once, for the key comparison and the adoption")
	assert.True(t, hasWarning(diags, "Adopted a possibly-orphaned certificate after an enrollment timeout"), "got: %v", diags)

	assert.Equal(t, "777", result.ID.Value)
	assert.EqualValues(t, 777, result.CertificateId.Value)
	assert.Equal(t, normalizeSerialNumber("0A0B0C"), result.SerialNumber.Value)
	assert.Equal(t, normalizeThumbprint("AABBCCDDEEFF00112233445566778899AABBCCDD"), result.Thumbprint.Value)
	assert.Equal(t, "CN=Test Issuing CA", result.IssuerDN.Value)
	assert.Equal(t, normalizePEMLineEndings(f.issued.leafPEM), result.PEM.Value)
	assert.Equal(t, normalizePEMLineEndings(f.issued.caPEM), result.PEMCACert.Value)
	assert.Equal(t, normalizePEMLineEndings(f.issued.leafPEM+f.issued.caPEM), result.PEMChain.Value)
	assert.True(t, result.PrivateKey.Null, "a CSR enrollment has no private key")
}

// The strongest check that the adopted state is a normal enrollment's state: enroll the same CSR twice, once
// with a Command that answers (the normal path) and once with one that times out and then shows the certificate
// (the recovery path), and require every attribute to be identical.
func TestUnitEnrollCSR_TimeoutRecovery_StateEqualsANormalEnrollmentsState(t *testing.T) {
	useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	row := csrOrphanRow(777, f.issued, time.Now().UTC())
	f.command.rows = []api.GetCertificateResponse{row}

	normalBody, err := json.Marshal(map[string]interface{}{
		"CertificateInformation": map[string]interface{}{
			"SerialNumber": row.SerialNumber, "IssuerDN": row.IssuerDN, "Thumbprint": row.Thumbprint,
			"KeyfactorID": row.Id, "KeyfactorRequestId": row.CertRequestId, "RequestDisposition": "ISSUED",
			"Certificates": []string{f.issued.leafPEM, f.issued.caPEM},
		},
	})
	require.NoError(t, err)
	normalCommand := &fakeCSRCommand{t: t, enrollBody: normalBody}
	normalSrv := httptest.NewTLSServer(normalCommand.handler())
	defer normalSrv.Close()
	normal, normalDiags, _ := enrollCSRVia(t, context.Background(), normalSrv, "no-request-times-out", newMinimalCSRPlan(f.csrPEM))
	require.False(t, normalDiags.HasError(), "%v", normalDiags)
	require.NotNil(t, normal)

	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()
	adopted, adoptedDiags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))
	require.False(t, adoptedDiags.HasError(), "%v", adoptedDiags)
	require.NotNil(t, adopted)

	assert.Equal(t, normal, adopted, "an adopted enrollment must produce exactly the state a normal one does")
}

func TestUnitEnrollCSR_TimeoutRecovery_GivesUpAtTheBound_ErrorSaysDurationAndAttempts(t *testing.T) {
	useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	f.command.rows = []api.GetCertificateResponse{} // Command never shows the certificate
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, enrollAttempts := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Equal(t, 1, enrollAttempts)
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	require.NotEmpty(t, detail, "got: %v", diags)
	assert.Contains(t, detail, "searched for 5m0s in 8 attempts")
	assert.Contains(t, detail, "the 5m0s search bound was reached")
	assert.Contains(t, diagDetail(diags, ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE), "may have been created on the server",
		"the original failure and its advice are still reported")
}

func TestUnitEnrollCSR_TimeoutRecovery_AmbiguousResultIsNotAdoptedOrRetried(t *testing.T) {
	clock := useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	// Two certificates for the same key (the CA issued the CSR twice), both after the request started.
	f.command.issued[778] = f.issued
	f.command.rows = []api.GetCertificateResponse{
		csrOrphanRow(777, f.issued, time.Now().UTC()), csrOrphanRow(778, f.issued, time.Now().UTC()),
	}
	var searches int32
	srv := httptest.NewTLSServer(laterSearchHandler(t, 0, &searches, f.command.handler()))
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result, "an ambiguous result is never adopted")
	assert.Equal(t, int32(1), atomic.LoadInt32(&searches), "and never retried")
	assert.Empty(t, clock.sleeps)
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	assert.Contains(t, detail, "2 certificates matching the enrollment request")
	assert.Contains(t, detail, "searched for 0s in 1 attempt")
}

func TestUnitEnrollCSR_TimeoutRecovery_SameSubjectDifferentPublicKeyIsRejected(t *testing.T) {
	useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	// Someone else's certificate: the same CN, SAN, template and CA, issued after the request started, for another key.
	_, otherKey := newTestCSR(t, pkix.Name{CommonName: csrOrphanCN}, []string{csrOrphanSAN}, nil, nil)
	other := issueCertFor(t, csrOrphanCN, []string{csrOrphanSAN}, &otherKey.PublicKey, 0x0A0B0D)
	f.command.issued[778] = other
	f.command.rows = []api.GetCertificateResponse{csrOrphanRow(778, other, time.Now().UTC())}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result, "a certificate for another key is not this CSR's certificate")
	assert.Equal(t, 1, f.command.downloadsOf(778), "its key was compared, once, across all attempts")
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	assert.Contains(t, detail, "no certificate matching the enrollment request")
	assert.Contains(t, detail, "searched for 5m0s in 8 attempts", "a different key is the retryable no-match outcome")
}

func TestUnitEnrollCSR_TimeoutRecovery_IssuedBeforeTheRequestIsRejectedWithoutBeingDownloaded(t *testing.T) {
	useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	// The right key, from an earlier apply of the same CSR: issued an hour before this request.
	f.command.rows = []api.GetCertificateResponse{csrOrphanRow(777, f.issued, time.Now().UTC().Add(-time.Hour))}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result, "a certificate issued before the request started cannot be its result")
	assert.Equal(t, 0, f.command.downloadsOf(777), "the key is compared only for candidates that pass the other rules")
	assert.Contains(t, diagDetail(diags, "Could not safely recover from enrollment timeout"), "issued on or after")
}

func TestUnitEnrollCSR_TimeoutRecovery_ContextCancelStopsTheSearch(t *testing.T) {
	clock := useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	f.command.rows = []api.GetCertificateResponse{}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.onSleep = func(context.Context, time.Duration) error {
		cancel() // the user interrupts while the search waits for the next attempt
		return nil
	}

	result, diags, _ := enrollCSRVia(t, ctx, srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Len(t, clock.sleeps, 1, "the search stops at the first wait")
	detail := diagDetail(diags, "Could not safely recover from enrollment timeout")
	assert.Contains(t, detail, "the operation was cancelled")
	assert.Contains(t, detail, "1 attempt")
}

func TestUnitEnrollCSR_NonTimeoutErrorIsNotRecovered(t *testing.T) {
	f := newTimedOutCSRFixture(t)
	// A candidate that WOULD be adopted if recovery ran: the 400 is a definitive rejection, nothing was created.
	f.command.rows = []api.GetCertificateResponse{csrOrphanRow(777, f.issued, time.Now().UTC())}
	var searches int32
	inner := f.command.handler()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "Certificates") {
			atomic.AddInt32(&searches, 1)
		}
		if r.Method == http.MethodPost && strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "Enrollment/CSR") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"Message":"The CSR was rejected by the template policy."}`))
			return
		}
		inner(w, r)
	}))
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "no-request-times-out", newMinimalCSRPlan(f.csrPEM))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Equal(t, int32(0), atomic.LoadInt32(&searches), "a rejection is not a timeout: nothing is searched for")
	assert.Contains(t, diagDetail(diags, ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE), "rejected by the template policy")
}

func TestUnitEnrollCSR_TimeoutWithACSRWithoutACommonNameIsNotSearchedFor(t *testing.T) {
	f := newTimedOutCSRFixture(t)
	noCN, _ := newTestCSR(t, pkix.Name{}, []string{csrOrphanSAN}, nil, nil)
	var searches int32
	inner := f.command.handler()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "Certificates") {
			atomic.AddInt32(&searches, 1)
		}
		inner(w, r)
	}))
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(noCN))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	assert.Equal(t, int32(0), atomic.LoadInt32(&searches), "the search is keyed on the CN, which this CSR has none of")
	assert.True(t, hasWarning(diags, "Could not look for a certificate issued before the enrollment timed out"), "got: %v", diags)
	assert.Contains(t, diagDetail(diags, ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE), "may have been created on the server")
}
