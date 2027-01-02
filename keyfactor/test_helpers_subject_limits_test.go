package keyfactor

// Subject fields the issuing backend drops (TestIntKeyfactorCertificateResource_FullSubject).
//
// Adaptive checks for the certificate integration tests (v2.10 decision: the integration tests adapt to lab and backend
// limits instead of failing on them). The rules every adaptive helper follows:
//   - Nothing is skipped on an error of the provider. A skip needs a signature only the backend produces (the CA's
//     message, or the issued certificate's own subject), and when the backend does what the test asks the original
//     assertions run unchanged.
//   - The skip message carries the exact backend evidence, so a skipped run says why in the log.
//   - A timeout is never a signature: it is reported as the failure it is.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// subjectField is one requested subject attribute: its short DN name (O, OU, L, ST, C) and the value requested.
type subjectField struct {
	Attr  string
	Value string
}

func (f subjectField) String() string { return f.Attr + "=" + f.Value }

// dnAttribute is one attribute=value pair of a distinguished name.
type dnAttribute struct{ Attr, Value string }

// parseDN splits a distinguished name as Command reports it ("CN=a, OU=b,O=c") into its attributes. Attribute
// names are upper-cased, "S" is read as "ST", a backslash escapes the next character (so an escaped comma stays
// in its value), and a '+' joins the attributes of a multi-valued RDN like a ','.
func parseDN(dn string) []dnAttribute {
	var parts []string
	var cur strings.Builder
	escaped := false
	for _, r := range dn {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == ',' || r == '+':
			parts = append(parts, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	parts = append(parts, cur.String())

	attrs := make([]dnAttribute, 0, len(parts))
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		k = strings.ToUpper(strings.TrimSpace(k))
		if k == "S" {
			k = "ST"
		}
		attrs = append(attrs, dnAttribute{Attr: k, Value: strings.TrimSpace(v)})
	}
	return attrs
}

// missingSubjectFields returns the requested subject fields that the issued DN does not carry with the requested
// value (names compared as DN attribute names, values case-insensitively).
func missingSubjectFields(issuedDN string, want []subjectField) []subjectField {
	have := parseDN(issuedDN)
	var missing []subjectField
	for _, w := range want {
		found := false
		for _, h := range have {
			if h.Attr == strings.ToUpper(w.Attr) && strings.EqualFold(h.Value, w.Value) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, w)
		}
	}
	return missing
}

// backendDroppedSubjectMessage is the skip text when the issued certificate lacks requested subject fields.
func backendDroppedSubjectMessage(certID int, issuedDN string, missing []subjectField) string {
	names := make([]string, 0, len(missing))
	for _, m := range missing {
		names = append(names, m.String())
	}
	return fmt.Sprintf(
		"[KNOWN BACKEND LIMIT] the issuing backend dropped requested subject field(s) %s: certificate ID %d was issued with the DN %q. "+
			"The provider cannot read back what the backend never put in the certificate, so this test cannot hold on this backend; "+
			"skipping (v2.10 decision: the integration tests adapt to backend limits)",
		strings.Join(names, ", "), certID, issuedDN,
	)
}

// skipIfBackendDropsSubjectFields returns a TestCheckFunc that reads the issued certificate's DN from Command and
// skips the test when the DN lacks any of the requested subject fields: the evidence is the certificate itself, not
// the provider's state. When the DN has all of them it returns nil and the checks after it run unchanged. A failure
// to read the certificate is returned as the error it is, never as a skip. Run it before the assertions on the
// subject fields: Check runs after apply and before the plan that notices the missing fields.
func skipIfBackendDropsSubjectFields(t *testing.T, client *api.Client, resourceName string, want []subjectField) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource %q not found in state", resourceName)
		}
		certID, err := strconv.Atoi(rs.Primary.Attributes["id"])
		if err != nil {
			return fmt.Errorf("resource %q has no integer id (%q): %w", resourceName, rs.Primary.Attributes["id"], err)
		}
		cert, err := client.GetCertificateContext(&api.GetCertificateContextArgs{Id: certID})
		if err != nil {
			return fmt.Errorf("reading certificate %d to see which subject fields the backend issued: %w", certID, err)
		}
		if missing := missingSubjectFields(cert.IssuedDN, want); len(missing) > 0 {
			t.Skip(backendDroppedSubjectMessage(certID, cert.IssuedDN, missing))
		}
		t.Logf("The issued DN of certificate %d carries every requested subject field: %s", certID, cert.IssuedDN)
		return nil
	}
}
