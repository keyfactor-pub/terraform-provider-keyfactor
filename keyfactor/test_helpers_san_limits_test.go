package keyfactor

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// The backend messages for which TestIntKeyfactorCertificateResource_SANs skips (v2.10 decision: the integration
// tests adapt to lab and backend limits instead of failing on them). Each is the text of the backend's own
// refusal of a SAN the test asks for; any other error still fails the test (skipOnKnownLabConstraint), and the
// steps before the refused one have run and passed by the time ErrorCheck sees its error.
var sanLabConstraintPatterns = []string{
	// EJBCA: its template/CA SAN constraint refuses the multi-DNS-SAN step.
	"Wrong number of DNSNAME fields in Subject Alternative Name",
	// OpenBao (kfclab's AnyCA gateway backend): the issuance role does not allow URI SANs, so the first step that
	// has one (step 8) and the ones after it are refused.
	"URI Subject Alternative Names are not allowed in this role",
}

// sanURIStepGate lets the SANs test tell the first URI SAN step from the others: it is armed when the step before it
// (the same enrollment with zero URI SANs) has passed, and disarmed when a URI SAN step has passed.
type sanURIStepGate struct{ uriFreeStepPassed bool }

// armAfterURIFreeStep is the check of the zero-URI-SAN step.
func (g *sanURIStepGate) armAfterURIFreeStep() resource.TestCheckFunc {
	return func(*terraform.State) error { g.uriFreeStepPassed = true; return nil }
}

// disarmOnURIStepPassed is the check of the first URI SAN step: if the CA accepts it, a later refusal is not the
// URI SAN refusal this gate stands for.
func (g *sanURIStepGate) disarmOnURIStepPassed() resource.TestCheckFunc {
	return func(*terraform.State) error { g.uriFreeStepPassed = false; return nil }
}

// opaqueURISANRefusal reports whether err is the CA's generic policy refusal at the first URI SAN step: the text
// alone is also what a CA that refuses everything says, so it counts only while the gate is armed, that is, when the
// same enrollment without URI SANs has just been accepted.
func opaqueURISANRefusal(err error, g *sanURIStepGate) bool {
	return isCAPolicyOIDRefusal(err) && g != nil && g.uriFreeStepPassed
}

// skipOpaqueURISANRefusal wraps an ErrorCheck: the opaque URI SAN refusal (opaqueURISANRefusal) skips the test with
// the backend's message; every other error goes to next unchanged.
func skipOpaqueURISANRefusal(t *testing.T, g *sanURIStepGate, next func(error) error) func(error) error {
	t.Helper()
	return func(err error) error {
		if opaqueURISANRefusal(err, g) {
			t.Skipf(
				"[KNOWN BACKEND LIMIT] the CA refused the first URI SAN step with its generic policy message although the step before it, "+
					"the same enrollment without URI SANs, passed (v2.10 decision: the integration tests adapt to backend limits): %v", err)
			return nil
		}
		return next(err)
	}
}
