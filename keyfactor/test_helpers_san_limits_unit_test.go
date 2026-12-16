package keyfactor

// Unit tests for the SAN backend signatures of TestIntKeyfactorCertificateResource_SANs (test_helpers_san_limits_test.go).
// No lab.

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnitSANLabConstraintPatterns(t *testing.T) {
	// as Terraform prints the failure of step 8, wrapped across lines
	uriRefusal := errors.New("Error: Unable to create Keyfactor Command certificate.\n\n" +
		"        Could not create certificate tf-int-sans-1.example.com on Keyfactor:\n" +
		"        Unable to enroll for certificate. Step 'Keyfactor-Enroll' failed: The\n" +
		"        certificate request failed with the reason 'URI Subject Alternative\n" +
		"        Names are not allowed in this role'.")
	dnsRefusal := errors.New("Unable to enroll: Wrong number of DNSNAME fields in Subject\n            Alternative Name")

	t.Run("the OpenBao role's URI SAN refusal is a known constraint, wrapped or not", func(t *testing.T) {
		assert.True(t, knownLabConstraintMatches(uriRefusal, sanLabConstraintPatterns...))
		assert.True(t, knownLabConstraintMatches(errors.New("URI Subject Alternative Names are not allowed in this role"), sanLabConstraintPatterns...))
	})
	t.Run("the EJBCA DNS SAN refusal stays a known constraint", func(t *testing.T) {
		assert.True(t, knownLabConstraintMatches(dnsRefusal, sanLabConstraintPatterns...))
	})
	t.Run("anything else still fails the test", func(t *testing.T) {
		for _, err := range []error{
			errors.New("The certificate request failed with the reason 'An error occurred while performing the operation. This may be due to invalid custom extension or certificate policy OIDs.'"),
			errors.New("Invalid Metadata Name: 'Owner'"),
			errors.New("URI Subject Alternative Names are allowed"),
			errors.New("net/http: timeout awaiting response headers"),
			errors.New("After applying this test step, the plan was not empty."),
			nil,
		} {
			assert.False(t, knownLabConstraintMatches(err, sanLabConstraintPatterns...), "%v", err)
		}
	})
	t.Run("no patterns match nothing", func(t *testing.T) {
		assert.False(t, knownLabConstraintMatches(uriRefusal))
	})
}
