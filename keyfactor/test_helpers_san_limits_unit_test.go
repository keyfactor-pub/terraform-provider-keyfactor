package keyfactor

// Unit tests for the SAN backend signatures of TestIntKeyfactorCertificateResource_SANs (test_helpers_san_limits_test.go).
// No lab.

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestUnitOpaqueURISANRefusal(t *testing.T) {
	// remote Command 25.5.1 for the same refusal the OpenBao role words explicitly on v26
	generic := errors.New("Could not create certificate tf-int-sans-1.example.com on Keyfactor: Unable to enroll for certificate.\n" +
		"        Step 'Keyfactor-Enroll' failed: The certificate request failed with the reason 'An error occurred while\n" +
		"        performing the operation. This may be due to invalid custom extension or\n" +
		"        certificate policy OIDs. Please see CA logs for more information.'.")

	t.Run("the generic refusal counts only once the zero-URI-SAN step passed", func(t *testing.T) {
		g := &sanURIStepGate{}
		assert.False(t, opaqueURISANRefusal(generic, g), "no step passed yet: a CA that refuses everything says the same")

		require.NoError(t, g.armAfterURIFreeStep()(nil))
		assert.True(t, opaqueURISANRefusal(generic, g), "the same enrollment without URI SANs was accepted: the URI SAN is what it refuses")
	})
	t.Run("once a URI SAN step passed a later refusal is not this one", func(t *testing.T) {
		g := &sanURIStepGate{}
		require.NoError(t, g.armAfterURIFreeStep()(nil))
		require.NoError(t, g.disarmOnURIStepPassed()(nil))
		assert.False(t, opaqueURISANRefusal(generic, g), "step 9 or later failing with the generic text is a failure")
	})
	t.Run("only the CA's generic text, never another error", func(t *testing.T) {
		g := &sanURIStepGate{uriFreeStepPassed: true}
		for _, err := range []error{
			errors.New("net/http: timeout awaiting response headers"),
			errors.New("Client.Timeout exceeded while awaiting headers"),
			errors.New("Invalid Metadata Name: 'Owner'"),
			errors.New("After applying this test step, the plan was not empty."),
			nil,
		} {
			assert.False(t, opaqueURISANRefusal(err, g), "%v", err)
		}
		assert.False(t, opaqueURISANRefusal(generic, nil), "no gate, no skip")
	})
	t.Run("everything else goes to the wrapped ErrorCheck", func(t *testing.T) {
		g := &sanURIStepGate{} // not armed
		var seen error
		check := skipOpaqueURISANRefusal(t, g, func(err error) error { seen = err; return err })
		assert.Equal(t, generic, check(generic), "not armed: the generic text fails the test")
		assert.Equal(t, generic, seen)
	})
}
