package keyfactor

// Regression tests for an enrollment response that carries no certificate ID.
//
// Command answers some enrollments with CertificateInformation.KeyfactorID 0: a request that was denied, failed or
// awaits approval or external validation, or (seen on Command 25.5.1 through an AnyCA gateway with a template that
// does not store certificates in Command) an ISSUED request whose certificate Command did not keep. Create only
// handled a PENDING disposition, so for every other one it reported success and stored id 0. Every later plan and
// destroy then failed with "Could not retrieve certificate '0': no certificate found" until `terraform state rm`.
//
// Create must fail instead, with an error naming the CN and the disposition, and store nothing.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noIDEnrollCases are the dispositions the tests send with KeyfactorID 0. PENDING is left out: it takes the
// pending-approval path, which polls Command for the request.
var noIDEnrollCases = []struct {
	name        string
	disposition string
	message     string
	requestID   int
}{
	{"issued but not kept by Command", "ISSUED", "", 4321},
	{"failed with a message", "FAILED", "The CA rejected the request: policy violation", 4322},
	{"denied", "DENIED", "Denied by CA manager", 0},
	{"external validation", "EXTERNALVALIDATION", "Awaiting domain validation", 4323},
	{"no disposition at all", "", "", 0},
}

// noIDEnrollServer is a fake Command whose enrollment endpoints answer with info, and whose template and
// enrollment pattern listings are empty. Any other request is a 404.
func noIDEnrollServer(t *testing.T, info api.CertificateInformation) *httptest.Server {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{"CertificateInformation": info})
	require.NoError(t, err)
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost &&
			(strings.HasSuffix(r.URL.Path, "Enrollment/PFX") || strings.HasSuffix(r.URL.Path, "Enrollment/CSR")):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		case strings.HasSuffix(r.URL.Path, "EnrollmentPatterns"), strings.HasSuffix(r.URL.Path, "Templates"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
}

func assertNoIDCreateError(t *testing.T, detail, method, commonName, disposition, message string, requestID int) {
	t.Helper()
	require.NotEmpty(t, detail, "Create must fail with %q", ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE)
	assert.Contains(t, detail, method+" enrollment")
	assert.Contains(t, detail, "CN '"+commonName+"'")
	assert.Contains(t, detail, "KeyfactorID 0")
	assert.Contains(t, detail, "nothing was saved to state")
	if disposition != "" {
		assert.Contains(t, detail, "Request disposition: "+disposition+".")
	} else {
		assert.Contains(t, detail, "Request disposition: (none).")
	}
	if message != "" {
		assert.Contains(t, detail, "Disposition message: "+message+".")
	} else {
		assert.Contains(t, detail, "Disposition message: (none).")
	}
	if requestID != 0 {
		assert.Contains(t, detail, "Command request ID: "+strconv.Itoa(requestID)+".")
	} else {
		assert.Contains(t, detail, "Command request ID: (none).")
	}
}

func TestUnitEnrollPFX_NoCertificateID_FailsCreate(t *testing.T) {
	const (
		commonName = "tf-unit-no-id.example.com"
		password   = "NoIdTestPassword123!"
	)
	for _, tc := range noIDEnrollCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := noIDEnrollServer(t, api.CertificateInformation{
				KeyfactorID:        0,
				KeyfactorRequestID: tc.requestID,
				RequestDisposition: tc.disposition,
				DispositionMessage: tc.message,
			})
			defer srv.Close()
			client, sdkClient := newTimeoutMockClient(t, srv, "no-path-is-intercepted", nil)
			r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

			result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

			require.True(t, diags.HasError(), "an enrollment without a certificate ID must fail Create, got %v", diags)
			assert.Nil(t, result, "nothing may go into state")
			detail := diagDetail(diags, ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE)
			assertNoIDCreateError(t, detail, "PFX", commonName, tc.disposition, tc.message, tc.requestID)
			for _, d := range diags {
				assert.NotContains(t, d.Detail(), password, "the key password must never be reported")
			}
		})
	}
}

func TestUnitEnrollCSR_NoCertificateID_FailsCreate(t *testing.T) {
	const commonName = "tf-unit-no-id-csr.example.com"
	csrPEM := generateSimpleCSR(t, commonName)
	for _, tc := range noIDEnrollCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := noIDEnrollServer(t, api.CertificateInformation{
				KeyfactorID:        0,
				KeyfactorRequestID: tc.requestID,
				RequestDisposition: tc.disposition,
				DispositionMessage: tc.message,
			})
			defer srv.Close()

			result, diags, _ := enrollCSRVia(t, context.Background(), srv, "no-path-is-intercepted", newMinimalCSRPlan(csrPEM))

			require.True(t, diags.HasError(), "an enrollment without a certificate ID must fail Create, got %v", diags)
			assert.Nil(t, result, "nothing may go into state")
			detail := diagDetail(diags, ERR_SUMMARY_CERTIFICATE_RESOURCE_CREATE)
			assertNoIDCreateError(t, detail, "CSR", commonName, tc.disposition, tc.message, tc.requestID)
		})
	}
}

func TestUnitEnrollmentWithoutCertificateIDDetail(t *testing.T) {
	detail := enrollmentWithoutCertificateIDDetail("PFX", "", api.CertificateInformation{
		PKCS12Blob:   "c2VjcmV0LWJsb2I=",
		Certificates: []string{"-----BEGIN CERTIFICATE-----"},
	})
	assert.Contains(t, detail, "CN '(none)'")
	assert.NotContains(t, detail, "c2VjcmV0LWJsb2I=", "the PKCS12 blob must never be reported")
	assert.NotContains(t, detail, "BEGIN CERTIFICATE")
}
