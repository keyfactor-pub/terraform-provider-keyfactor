package keyfactor

// End-to-end regression tests for a certificate enrollment that a proxy in front of Command answers with an
// HTML 502/503/504 page while Command goes on to issue the certificate.
//
// Seen against Command v26 on a kind cluster: a slow rsa_8192 enrollment got a 504 from the ingress at 180s,
// Command finished issuing it, and the certificate was left orphaned because the go client had replaced the
// status with "http: ContentLength=190 with Body length 126" (the HTML page arrived in two reads), so the error
// was not timeout-shaped and orphan recovery never ran.
//
// These tests drive the real go client against a mock server, so they need a go-client release that returns a
// typed error for a non-JSON error body (keyfactor-go-client v3, fix/non-json-error-status). With an earlier
// release they skip, via requireTypedGatewayErrors, rather than fail: against that release the status is lost
// before this provider sees it, which is the go-client bug, not something this package can fix. Once go.mod
// pins a release with the fix they run, and the skip never fires.

import (
	"context"
	"crypto/rand"
	"crypto/tls"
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
	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
)

// writeProxyErrorPage answers like a reverse proxy that gave up on the upstream: an HTML page whose
// Content-Length covers the whole page, delivered in two writes. The first 64 bytes reach the go client before
// the rest, the case that used to make it lose the status.
func writeProxyErrorPage(w http.ResponseWriter, status int) {
	text := http.StatusText(status)
	if status == http.StatusGatewayTimeout {
		text = "Gateway Time-out"
	}
	page := fmt.Sprintf(
		"<html>\r\n<head><title>%d %s</title></head>\r\n<body>\r\n<center><h1>%d %s</h1></center>\r\n"+
			"<hr><center>nginx/1.25.3</center>\r\n</body>\r\n</html>\r\n",
		status, text, status, text,
	)
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Content-Length", fmt.Sprint(len(page)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(page[:64]))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	time.Sleep(50 * time.Millisecond)
	_, _ = w.Write([]byte(page[64:]))
}

// requireTypedGatewayErrors skips the calling test unless the linked go client reports a proxy's HTML error
// page as an error that carries its HTTP status (an httpStatusCoder).
func requireTypedGatewayErrors(t *testing.T) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeProxyErrorPage(w, http.StatusGatewayTimeout)
	}))
	defer srv.Close()

	tlsClient := srv.Client()
	tlsClient.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
	ctx := context.Background()
	client := api.NewKeyfactorClientWithAuth(&mockLeafAuth{
		client: tlsClient,
		server: &auth_providers.Server{Host: srv.URL, APIPath: "KeyfactorAPI", SkipTLSVerify: true},
	}, &ctx)

	_, err := client.GetSecurityIdentities()
	var statusErr httpStatusCoder
	if !errors.As(err, &statusErr) || statusErr.HTTPStatusCode() != http.StatusGatewayTimeout {
		t.Skipf(
			"the linked keyfactor-go-client loses the HTTP status of a non-JSON error body (got %v); "+
				"this test runs once go.mod pins a release with typed HTTP errors", err,
		)
	}
}

// gatewayEnrollHandler answers Enrollment/PFX with enrollStatus (as a proxy error page, or a JSON rejection when
// enrollStatus is 400) and serves the certificate search and recovery endpoints from inner. enrollCalls counts
// the enrollment POSTs the server received.
func gatewayEnrollHandler(inner http.HandlerFunc, enrollStatus int, enrollCalls *int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "Enrollment/PFX") {
			atomic.AddInt32(enrollCalls, 1)
			writeProxyErrorPage(w, enrollStatus)
			return
		}
		inner(w, r)
	}
}

// TestUnitEnrollPFX_GatewayTimeout504_AdoptsIssuedCertificate: the proxy answers the enrollment with a 504 page
// but Command issued the certificate. Create must adopt it rather than fail, which would make the next apply
// enroll a duplicate.
func TestUnitEnrollPFX_GatewayTimeout504_AdoptsIssuedCertificate(t *testing.T) {
	requireTypedGatewayErrors(t)

	const (
		commonName = "tf-unit-gateway-timeout.example.com"
		password   = "TestPassword123!"
	)
	leaf, leafKey := buildSelfSignedLeaf(t, commonName)
	pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, nil, password)
	if err != nil {
		t.Fatalf("pkcs12.Encode: %v", err)
	}
	orphan := realisticOrphanCert(186, commonName, "SomeTemplate", time.Now().UTC())
	orphan.Thumbprint = "AABBCCDDEEFF00112233445566778899AABBCCDD"
	orphan.SerialNumber = "01"
	orphan.IssuerDN = "CN=Test Root CA"
	orphan.CertRequestId = 999

	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var enrollCalls int32
			inner := certSearchAndRecoverHandler(
				t, []api.GetCertificateResponse{orphan}, base64.StdEncoding.EncodeToString(pfxDER),
			)
			srv := httptest.NewTLSServer(gatewayEnrollHandler(inner, status, &enrollCalls))
			defer srv.Close()

			client, sdkClient := newTimeoutMockClient(t, srv, "no-path-is-intercepted", nil)
			r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

			result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(commonName, password))

			if diags.HasError() {
				t.Fatalf("expected orphan recovery after a %d, got: %v", status, diags)
			}
			if result == nil || result.CertificateId.Value != 186 {
				t.Fatalf("expected to adopt certificate 186, got %+v", result)
			}
			if got := atomic.LoadInt32(&enrollCalls); got != 1 {
				t.Errorf("the enrollment POST was sent %d times, want 1 (no blind retry)", got)
			}
			var warned bool
			for _, d := range diags.Warnings() {
				if strings.Contains(d.Summary(), "possibly-orphaned certificate") {
					warned = true
				}
			}
			if !warned {
				t.Error("expected a warning that a possibly-orphaned certificate was adopted")
			}
		})
	}
}

// TestUnitEnrollPFX_GatewayTimeout504_NoMatch_SurfacesStatus: the proxy answers with a 504 and Command has no
// matching certificate. The error must carry the status and the import guidance, and must not call it a
// client-side timeout.
func TestUnitEnrollPFX_GatewayTimeout504_NoMatch_SurfacesStatus(t *testing.T) {
	requireTypedGatewayErrors(t)

	var enrollCalls int32
	inner := certSearchAndRecoverHandler(t, nil, "")
	srv := httptest.NewTLSServer(gatewayEnrollHandler(inner, http.StatusGatewayTimeout, &enrollCalls))
	defer srv.Close()

	client, sdkClient := newTimeoutMockClient(t, srv, "no-path-is-intercepted", nil)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan("tf-unit-gateway-nomatch.example.com", "TestPassword123!"))

	if !diags.HasError() || result != nil {
		t.Fatalf("expected an error and no result, got result=%+v diags=%v", result, diags)
	}
	var detail string
	for _, d := range diags.Errors() {
		detail += d.Detail()
	}
	for _, want := range []string{"504", "502, 503 or 504", "terraform import"} {
		if !strings.Contains(detail, want) {
			t.Errorf("error detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "ContentLength") {
		t.Errorf("error detail exposes the go client's body-dump failure instead of the status: %q", detail)
	}
	if got := atomic.LoadInt32(&enrollCalls); got != 1 {
		t.Errorf("the enrollment POST was sent %d times, want 1", got)
	}
}

// TestUnitEnrollPFX_NonGatewayHTMLError_NotRecovered: a proxy's HTML 403 is a rejection, not a timeout, so no
// orphan search is attempted. Guards against widening the 5xx rule into "any non-JSON error body".
func TestUnitEnrollPFX_NonGatewayHTMLError_NotRecovered(t *testing.T) {
	requireTypedGatewayErrors(t)

	var enrollCalls int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "Enrollment/PFX") {
			atomic.AddInt32(&enrollCalls, 1)
			writeProxyErrorPage(w, http.StatusForbidden)
			return
		}
		if strings.Contains(r.URL.Path, "Certificates") {
			t.Errorf("a certificate search was attempted after a 403: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client, sdkClient := newTimeoutMockClient(t, srv, "no-path-is-intercepted", nil)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan("tf-unit-forbidden.example.com", "TestPassword123!"))

	if !diags.HasError() || result != nil {
		t.Fatalf("expected an error and no result, got result=%+v diags=%v", result, diags)
	}
	var detail string
	for _, d := range diags.Errors() {
		detail += d.Detail()
	}
	if !strings.Contains(detail, "403") {
		t.Errorf("error detail %q does not carry the 403 status", detail)
	}
	if strings.Contains(detail, "terraform import") {
		t.Errorf("a 403 was described as a possible timeout: %q", detail)
	}
}
