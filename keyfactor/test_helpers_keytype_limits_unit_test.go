package keyfactor

// Unit tests for the key type refusal matcher of the certificate integration tests
// (test_helpers_keytype_limits_test.go). No lab.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitKeyTypeBackendRefusal(t *testing.T) {
	// the message the lab gives for the cases the OpenBao role refuses, wrapped across lines as Terraform prints it
	refusal := errors.New("Error: Unable to create Keyfactor Command certificate.\n\n" +
		"        Could not create certificate tf-int-key-ecc-p256.example.com on\n" +
		"        Keyfactor: Unable to enroll for certificate. Step 'Keyfactor-Enroll' failed:\n" +
		"        The certificate request failed with the reason 'An error occurred while\n" +
		"        performing the operation. This may be due to invalid custom extension or\n" +
		"        certificate policy OIDs. Please see CA logs for more information.'.")

	enrolledRSA := &keyTypeBaseline{rsa2048Enrolled: true}
	noBaseline := &keyTypeBaseline{}

	t.Run("a non-RSA key type refused after RSA-2048 enrolled is the backend's limit", func(t *testing.T) {
		for _, kt := range []string{"ECC", "Ed25519", "Ed448", "ecc"} {
			assert.True(t, keyTypeBackendRefusal(refusal, kt, enrolledRSA), kt)
		}
	})
	t.Run("without the RSA-2048 baseline the same text is a failure: a CA that refuses everything is not a key type limit", func(t *testing.T) {
		assert.False(t, keyTypeBackendRefusal(refusal, "ECC", noBaseline))
		assert.False(t, keyTypeBackendRefusal(refusal, "ECC", nil))
	})
	t.Run("an RSA case is never skipped, whatever it says", func(t *testing.T) {
		assert.False(t, keyTypeBackendRefusal(refusal, "RSA", enrolledRSA))
	})
	t.Run("a timeout is not a signature", func(t *testing.T) {
		for _, err := range []error{
			errors.New("net/http: timeout awaiting response headers"),
			context.DeadlineExceeded,
			errors.New("Client.Timeout exceeded while awaiting headers"),
		} {
			assert.False(t, keyTypeBackendRefusal(err, "ECC", enrolledRSA), err.Error())
		}
	})
	t.Run("another error, or none, is not a signature", func(t *testing.T) {
		assert.False(t, keyTypeBackendRefusal(errors.New("Invalid Metadata Name: 'Owner'"), "ECC", enrolledRSA))
		assert.False(t, keyTypeBackendRefusal(errors.New("Wrong number of DNSNAME fields in Subject Alternative Name"), "ECC", enrolledRSA))
		assert.False(t, keyTypeBackendRefusal(nil, "ECC", enrolledRSA))
	})
}

func TestUnitKeyTypeBaselineCheck(t *testing.T) {
	var b keyTypeBaseline
	require.NoError(t, b.check("ECC-P256")(nil))
	assert.False(t, b.rsa2048Enrolled, "only the RSA-2048 case is the baseline")
	require.NoError(t, b.check("RSA-4096")(nil))
	assert.False(t, b.rsa2048Enrolled)
	require.NoError(t, b.check("RSA-2048")(nil))
	assert.True(t, b.rsa2048Enrolled)
}

// skipKeyTypeRefusedByBackend passes everything that is not a refusal to the wrapped ErrorCheck unchanged. The skip
// path itself (t.Skipf) is exercised by the integration tests; here the pass-through.
func TestUnitSkipKeyTypeRefusedByBackendPassesOtherErrorsThrough(t *testing.T) {
	var got []error
	next := func(err error) error { got = append(got, err); return fmt.Errorf("next saw: %w", err) }
	check := skipKeyTypeRefusedByBackend(t, "ECC-P256", "ECC", &keyTypeBaseline{rsa2048Enrolled: true}, next)

	other := errors.New("net/http: timeout awaiting response headers")
	out := check(other)
	assert.ErrorIs(t, out, other)
	assert.Equal(t, []error{other}, got)

	// RSA is never skipped, even with the refusal text and a baseline
	rsa := skipKeyTypeRefusedByBackend(t, "RSA-4096", "RSA", &keyTypeBaseline{rsa2048Enrolled: true}, next)
	refusal := errors.New("invalid custom extension or certificate policy OIDs")
	assert.ErrorIs(t, rsa(refusal), refusal)

	// no error stays no error through the chain (next decides)
	assert.NotPanics(t, func() { _ = check(nil) })
}
