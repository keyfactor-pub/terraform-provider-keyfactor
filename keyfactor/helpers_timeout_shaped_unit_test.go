package keyfactor

// Unit tests for isTimeoutShapedError's handling of a 502, 503 or 504 answered by a proxy in front of Command.
//
// Background: an enrollment that Command takes longer to issue than the proxy's own timeout gets a 504 HTML page
// from the proxy, and Command finishes issuing the certificate anyway. The go client used to lose that status
// (it replaced it with "http: ContentLength=N with Body length M"), so the error was not recognised as
// timeout-shaped, orphan recovery never ran, and the issued certificate was orphaned.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// fakeStatusError stands in for the go client's *api.HTTPError (which this package matches through the
// httpStatusCoder interface), so the typed path is tested whatever go-client release is pinned.
type fakeStatusError struct {
	status int
	msg    string
}

func (e *fakeStatusError) Error() string       { return e.msg }
func (e *fakeStatusError) HTTPStatusCode() int { return e.status }

func TestUnitIsTimeoutShapedError_TypedHTTPStatus(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{
		{http.StatusBadGateway, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusGatewayTimeout, true},
		{http.StatusBadRequest, false},
		{http.StatusUnauthorized, false},
		{http.StatusForbidden, false},
		{http.StatusNotFound, false},
		{http.StatusConflict, false},
		{http.StatusInternalServerError, false},
		{http.StatusNotImplemented, false},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			// A message with no status text in it: only the type can decide.
			err := &fakeStatusError{status: tc.status, msg: "opaque message"}
			if got := isTimeoutShapedError(err); got != tc.want {
				t.Errorf("isTimeoutShapedError(status %d) = %v, want %v", tc.status, got, tc.want)
			}
			wrapped := fmt.Errorf("enrolling certificate: %w", err)
			if got := isTimeoutShapedError(wrapped); got != tc.want {
				t.Errorf("isTimeoutShapedError(wrapped status %d) = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

func TestUnitIsTimeoutShapedError_MessageFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  string
		want bool
	}{
		// The go client's text for a response whose body is not Command's JSON error document.
		{"504 fallback", "504 - Unknown error connecting to Keyfactor Enrollment/PFX, please check your connection.", true},
		{"502 fallback with body excerpt", "502 - Unknown error connecting to Keyfactor Enrollment/PFX, please check your connection. Response: 502 Bad Gateway nginx/1.25.3", true},
		{"503 fallback", "503 - Unknown error connecting to Keyfactor Enrollment/CSR, please check your connection.", true},
		{"wrapped text only", "enrolling certificate: 504 - Unknown error connecting to Keyfactor Enrollment/PFX, please check your connection.", true},
		{"proxy status line 504", "upstream said: 504 Gateway Time-out", true},
		{"proxy status line 504 no hyphen", "504 Gateway Timeout", true},
		{"proxy status line 502", "502 Bad Gateway", true},
		{"proxy status line 503", "503 Service Unavailable", true},

		// Not gateway statuses.
		{"400 fallback", "400 - Unknown error connecting to Keyfactor Enrollment/PFX, please check your connection.", false},
		{"404 fallback", "404 - Unknown error connecting to Keyfactor CertificateStores/x, please check your connection.", false},
		{"500 fallback", "500 - Unknown error connecting to Keyfactor Enrollment/PFX, please check your connection.", false},
		// Digits of a resource ID inside the endpoint must not read as a status.
		{"502 inside endpoint ID", "500 - Unknown error connecting to Keyfactor Security/Roles/1502, please check your connection.", false},
		{"504 inside endpoint ID", "400 - Unknown error connecting to Keyfactor Certificates/504, please check your connection.", false},
		{"ID before the dash", "Certificate 1504 - Unknown", false},
		{"command rejection", "Template 'x' is not valid", false},
		{"auth failure", "http 401: 401 Unauthorized", false},
		{"empty", "", false},

		// Existing timeout signals keep working.
		{"headers timeout", "net/http: timeout awaiting response headers", true},
		{"client timeout", "Client.Timeout exceeded while awaiting headers", true},
		{"deadline text", "Post \"https://x\": context deadline exceeded", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTimeoutShapedError(errors.New(tc.msg)); got != tc.want {
				t.Errorf("isTimeoutShapedError(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestUnitIsTimeoutShapedError_NilAndContext(t *testing.T) {
	if isTimeoutShapedError(nil) {
		t.Error("isTimeoutShapedError(nil) = true")
	}
	if !isTimeoutShapedError(fmt.Errorf("wrapped: %w", context.DeadlineExceeded)) {
		t.Error("a wrapped context.DeadlineExceeded is not timeout-shaped")
	}
}

func TestUnitTimeoutShapedCreateNote(t *testing.T) {
	gateway := &fakeStatusError{status: http.StatusGatewayTimeout, msg: "504 - Unknown error connecting to Keyfactor Enrollment/CSR"}
	note := timeoutShapedCreateNote(gateway, "the certificate")
	for _, want := range []string{"the certificate may have been created", "terraform import", "502, 503 or 504"} {
		if !strings.Contains(note, want) {
			t.Errorf("note %q does not contain %q", note, want)
		}
	}

	if got := timeoutShapedCreateNote(&fakeStatusError{status: http.StatusBadRequest, msg: "bad"}, "the certificate"); got != "" {
		t.Errorf("a 400 rejection got a timeout note: %q", got)
	}
	if got := timeoutShapedCreateNote(nil, "the certificate"); got != "" {
		t.Errorf("a nil error got a timeout note: %q", got)
	}
}
