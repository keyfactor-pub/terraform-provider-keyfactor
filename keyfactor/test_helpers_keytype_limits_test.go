package keyfactor

// Key types the issuing backend refuses (TestIntKeyfactorCertificateResource_PFX_KeyTypes / CSR_KeyTypes).
//
// Adaptive checks for the certificate integration tests (v2.10 decision: the integration tests adapt to lab and backend
// limits instead of failing on them). The rules every adaptive helper follows:
//   - Nothing is skipped on an error of the provider. A skip needs a signature only the backend produces (the CA's
//     message, or the issued certificate's own subject), and when the backend does what the test asks the original
//     assertions run unchanged.
//   - The skip message carries the exact backend evidence, so a skipped run says why in the log.
//   - A timeout is never a signature: it is reported as the failure it is.

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// caPolicyOIDRefusal is the message Command gives when the CA behind an AnyCA gateway refuses a request. On
// kfclab's OpenBao backend it is what the ECC and Ed25519/Ed448 key type cases get. It is also what any other
// refusal of that CA looks like, which is why keyTypeBackendRefusal below needs more than the text.
const caPolicyOIDRefusal = "invalid custom extension or certificate policy OIDs"

// isCAPolicyOIDRefusal reports whether err carries the CA's policy refusal (Terraform wraps long messages across
// lines, so whitespace is collapsed first).
func isCAPolicyOIDRefusal(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.Join(strings.Fields(err.Error()), " "), caPolicyOIDRefusal)
}

// keyTypeBaseline records whether a key type test has enrolled its RSA-2048 case: evidence that the pattern, the CA
// and the role accept an enrollment at all, so a refusal of another key type is about the key type.
type keyTypeBaseline struct{ rsa2048Enrolled bool }

// check is added to the checks of a case: it records the baseline when the RSA-2048 case enrolled.
func (b *keyTypeBaseline) check(caseName string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if caseName == "RSA-2048" {
			b.rsa2048Enrolled = true
		}
		return nil
	}
}

// keyTypeBackendRefusal reports whether err is the backend refusing a key type it does not issue: the CA's policy
// refusal for a non-RSA key type (ECC, Ed25519, Ed448) after the RSA-2048 case of the same test enrolled through
// the same pattern and CA. The refusal text alone is not enough: the same text is the answer of a CA that refuses
// everything (an RSA-2048 case that fails with it is a failure, not a limit), and an RSA size the role refuses is
// not a key type the lab cannot issue. A timeout is no signature: "timeout awaiting response headers" does not
// contain the refusal text.
func keyTypeBackendRefusal(err error, keyType string, baseline *keyTypeBaseline) bool {
	return isCAPolicyOIDRefusal(err) && !strings.EqualFold(keyType, "RSA") && baseline != nil && baseline.rsa2048Enrolled
}

// skipKeyTypeRefusedByBackend wraps an ErrorCheck: a key type refusal (keyTypeBackendRefusal) skips the case with the
// backend's message; every other error goes to next unchanged.
func skipKeyTypeRefusedByBackend(t *testing.T, caseName, keyType string, baseline *keyTypeBaseline, next func(error) error) func(error) error {
	t.Helper()
	return func(err error) error {
		if keyTypeBackendRefusal(err, keyType, baseline) {
			t.Skipf(
				"[KNOWN BACKEND LIMIT] the issuing backend refuses %s (%s) with the CA's policy message although it enrolled RSA-2048 "+
					"through the same pattern and CA in this test (v2.10 decision: the integration tests adapt to backend limits): %v",
				caseName, keyType, err,
			)
			return nil
		}
		return next(err)
	}
}
