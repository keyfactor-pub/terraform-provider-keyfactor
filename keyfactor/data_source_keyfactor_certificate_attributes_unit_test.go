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

// revokedCommandResponse is what Command returns for a revoked certificate.
func revokedCommandResponse() *api.GetCertificateResponse {
	return &api.GetCertificateResponse{
		Id:                7,
		Thumbprint:        "AABBCC",
		RevocationEffDate: "2026-01-02T03:04:05Z",
		RevocationReason:  1,
	}
}

// checkCertDiags returned as soon as it found the certificate revoked, before it looked at the validity
// period, so a revoked certificate always reported expired = false, whatever its dates. Revocation and expiry
// are independent: a certificate can be both.
func TestUnitCheckCertDiags_RevokedCertificateStillReportsExpiry(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name             string
		notBefore        time.Time
		notAfter         time.Time
		wantExpiring     bool
		wantExpired      bool
		wantWarnSummarys []string
	}{
		{
			name:             "revoked and expired",
			notBefore:        time.Now().Add(-48 * time.Hour),
			notAfter:         time.Now().Add(-time.Hour),
			wantExpired:      true,
			wantWarnSummarys: []string{"Certificate Revoked"},
		},
		{
			name:             "revoked and expiring inside the warning window",
			notBefore:        time.Now().Add(-time.Hour),
			notAfter:         time.Now().Add(10 * 24 * time.Hour),
			wantExpiring:     true,
			wantWarnSummarys: []string{"Certificate Revoked"},
		},
		{
			name:             "revoked and valid for a long time",
			notBefore:        time.Now().Add(-time.Hour),
			notAfter:         time.Now().Add(365 * 24 * time.Hour),
			wantWarnSummarys: []string{"Certificate Revoked"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCertLookupCommandValidity(t, tc.notBefore, tc.notAfter)
			revoked, expiring, expired, diags := checkCertDiags(ctx, revokedCommandResponse(), DEFAULT_EXPIRY_WARNING_DAYS, f.cert)

			assert.True(t, revoked, "the certificate is revoked")
			assert.Equal(t, tc.wantExpired, expired, "expired")
			assert.Equal(t, tc.wantExpiring, expiring, "expiring")
			require.False(t, diags.HasError())

			// The revoked certificate keeps exactly the diagnostics it had: revocation already says it has to be
			// renewed, so the expiry warnings are not repeated on top of it.
			var summaries []string
			for _, d := range diags {
				summaries = append(summaries, d.Summary())
			}
			assert.Equal(t, tc.wantWarnSummarys, summaries)
		})
	}

	// A certificate that is not revoked keeps its expiry diagnostics.
	t.Run("not revoked and expired keeps the expiry warning", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		revoked, _, expired, diags := checkCertDiags(ctx, &api.GetCertificateResponse{Id: 7, Thumbprint: "AABBCC"}, DEFAULT_EXPIRY_WARNING_DAYS, f.cert)
		assert.False(t, revoked)
		assert.True(t, expired)
		require.Len(t, diags, 1)
		assert.Equal(t, "Certificate Expired", diags[0].Summary())
	})
}

// is_expired and is_revoked on the data source are independent: a revoked certificate used to report
// is_expired = false even when its validity period had ended.
func TestUnitDataSourceCertificate_RevokedCertificateReportsExpiry(t *testing.T) {
	revoke := func(r *api.GetCertificateResponse) {
		r.RevocationEffDate = "2026-01-02T03:04:05Z"
		r.RevocationReason = 1
	}

	t.Run("revoked and expired", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		f.adjustGet = revoke
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.IsRevoked.Value, "is_revoked")
		assert.True(t, out.IsExpired.Value, "a revoked certificate whose validity has ended is expired too")
	})

	t.Run("revoked and still valid", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(365*24*time.Hour))
		f.adjustGet = revoke
		resp, out := f.lookup(t, "", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.IsRevoked.Value, "is_revoked")
		assert.False(t, out.IsExpired.Value, "a revoked certificate that is still inside its validity period is not expired")
	})
}
