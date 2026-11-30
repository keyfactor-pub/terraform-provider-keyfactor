package keyfactor

import (
	"testing"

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
