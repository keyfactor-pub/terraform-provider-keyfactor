package keyfactor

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
