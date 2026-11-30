package keyfactor

import (
	"context"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// certificate_template is "the short name of the certificate template the certificate was issued from". It
// used to be null whenever the certificate had an enrollment pattern, and because the pattern value is the
// ID formatted as a string (`0` when there is none) that was every certificate.
func TestUnitDataSourceCertificate_CertificateTemplateIsPopulated(t *testing.T) {
	t.Run("template name returned by Command", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		f.adjustGet = func(r *api.GetCertificateResponse) { r.TemplateName = "WebServer" }
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, out.CertificateTemplate.Null, "certificate_template must not be null when Command returns a template name")
		assert.Equal(t, "WebServer", out.CertificateTemplate.Value)
	})

	t.Run("template name and enrollment pattern both returned", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		f.adjustGet = func(r *api.GetCertificateResponse) {
			r.TemplateName = "WebServer"
			r.EnrollmentPatternId = 5
		}
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, "WebServer", out.CertificateTemplate.Value, "the template is reported alongside the enrollment pattern")
		assert.False(t, out.CertificateTemplate.Null)
		assert.True(t, isSet(out.EnrollmentPattern), "the enrollment pattern is still reported")
	})

	t.Run("no template name returned by Command", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.CertificateTemplate.Null, "certificate_template is null when Command returns no template name")
	})
}

// command_request_id is the ID of the Command request the certificate was issued through. The data source
// never set it, so it was always the zero value (a known 0).
func TestUnitDataSourceCertificate_CommandRequestIDIsPopulated(t *testing.T) {
	t.Run("request ID returned by Command", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		f.adjustGet = func(r *api.GetCertificateResponse) { r.CertRequestId = 99 }
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, out.RequestId.Null, "command_request_id must not be null when Command returns a request ID")
		assert.Equal(t, int64(99), out.RequestId.Value)
	})

	// Same convention as the resource's import: a zero (absent) request ID is null, not a known 0.
	t.Run("no request ID returned by Command", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.RequestId.Null, "a zero request ID is reported as null")
	})
}

// is_expired must report whether the certificate is expired. checkCertDiags returns (revoked, expiring,
// expired), and the data source bound the second result, "expiring", to is_expired: a certificate inside
// the warning window reported is_expired = true, and a certificate that had really expired reported false.
func TestUnitDataSourceCertificate_IsExpiredReportsExpiry(t *testing.T) {
	t.Run("valid for a long time", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(365*24*time.Hour))
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, out.IsExpired.Value)
	})

	t.Run("expiring inside the warning window is not expired", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(10*24*time.Hour))
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, out.IsExpired.Value, "a certificate that is only about to expire is not expired")
	})

	t.Run("expired", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.IsExpired.Value, "an expired certificate must report is_expired = true")
	})
}

// checkCertDiags tolerates a nil Command response (it warns that revocation cannot be checked) but then
// dereferenced it for the thumbprint in the expired and expiring warnings.
func TestUnitCheckCertDiags_NilCommandResponseDoesNotPanic(t *testing.T) {
	ctx := context.Background()

	t.Run("expired", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		require.NotPanics(t, func() {
			revoked, expiring, expired, diags := checkCertDiags(ctx, nil, DEFAULT_EXPIRY_WARNING_DAYS, f.cert)
			assert.False(t, revoked)
			assert.False(t, expiring)
			assert.True(t, expired)
			assert.False(t, diags.HasError())
		})
	})

	t.Run("expiring", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(10*24*time.Hour))
		require.NotPanics(t, func() {
			revoked, expiring, expired, diags := checkCertDiags(ctx, nil, DEFAULT_EXPIRY_WARNING_DAYS, f.cert)
			assert.False(t, revoked)
			assert.True(t, expiring)
			assert.False(t, expired)
			assert.False(t, diags.HasError())
		})
	})
}
