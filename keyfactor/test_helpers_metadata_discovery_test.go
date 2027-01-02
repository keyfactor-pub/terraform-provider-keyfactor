package keyfactor

// Certificate metadata field discovery (TestIntKeyfactorCertificateResource_PFX_Metadata / CSR_Metadata).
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
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
)

// Command's metadata field data types (MetadataFields[].DataType).
const (
	metadataTypeString  = 1
	metadataTypeBigText = 6
	metadataTypeEmail   = 7
)

// metadataFieldHiddenAtEnrollment is MetadataFields[].Enrollment for a field that cannot be set at enrollment.
const metadataFieldHiddenAtEnrollment = 2

func metadataTypeName(dataType int) string {
	switch dataType {
	case 1:
		return "String"
	case 2:
		return "Integer"
	case 3:
		return "Date"
	case 4:
		return "Boolean"
	case 5:
		return "MultipleChoice"
	case metadataTypeBigText:
		return "BigText"
	case metadataTypeEmail:
		return "Email"
	}
	return fmt.Sprintf("type %d", dataType)
}

// usableMetadataField reports whether a test can set any free-text value on the field at enrollment: a string,
// big text or email field, not hidden at enrollment, with no validation pattern and no fixed options.
func usableMetadataField(f api.MetadataField) bool {
	switch f.DataType {
	case metadataTypeString, metadataTypeBigText, metadataTypeEmail:
	default:
		return false
	}
	return f.Enrollment != metadataFieldHiddenAtEnrollment && strings.TrimSpace(f.Validation) == "" && strings.TrimSpace(f.Options) == ""
}

// metadataFieldRank orders the usable fields: plain strings first (a field named Owner before the others, which is
// what the tests always used), then big text, then email.
func metadataFieldRank(f api.MetadataField) int {
	switch f.DataType {
	case metadataTypeString:
		if strings.EqualFold(f.Name, "Owner") {
			return 0
		}
		return 1
	case metadataTypeBigText:
		return 2
	}
	return 3
}

// chooseMetadataFields picks the field the update steps change (primary) and a second field for the step that
// sets two (secondary, nil when the lab has just one usable field). override names the primary field (env
// KEYFACTOR_CERTIFICATE_METADATA_FIELD): it must exist and be usable, else err. Without it the first usable field
// by metadataFieldRank, then name, is the primary.
func chooseMetadataFields(fields []api.MetadataField, override string) (primary, secondary *api.MetadataField, err error) {
	usable := make([]api.MetadataField, 0, len(fields))
	for _, f := range fields {
		if usableMetadataField(f) {
			usable = append(usable, f)
		}
	}
	sort.SliceStable(usable, func(i, j int) bool {
		if ri, rj := metadataFieldRank(usable[i]), metadataFieldRank(usable[j]); ri != rj {
			return ri < rj
		}
		return usable[i].Name < usable[j].Name
	})

	if override != "" {
		for i := range usable {
			if usable[i].Name == override {
				primary = &usable[i]
				break
			}
		}
		if primary == nil {
			return nil, nil, fmt.Errorf(
				"KEYFACTOR_CERTIFICATE_METADATA_FIELD=%q is not a usable metadata field of the lab (it must exist, be String, BigText or Email, "+
					"not hidden at enrollment, with no validation or options)", override)
		}
	} else if len(usable) > 0 {
		primary = &usable[0]
	}
	if primary == nil {
		return nil, nil, nil
	}
	for i := range usable {
		if usable[i].Name != primary.Name {
			secondary = &usable[i]
			break
		}
	}
	return primary, secondary, nil
}

// certMetadataSteps is the metadata of the three steps of a metadata test: create, update, remove.
type certMetadataSteps struct {
	Create, Update, Remove map[string]string
	// Primary is the field the update step changes; Secondary the one only the create step sets ("" when the lab
	// has a single usable field, and the update step then changes the value instead of dropping a second key).
	Primary, Secondary string
}

// metadataValueFor makes a value of the field's type from a free-text base: an email field needs an address.
func metadataValueFor(f api.MetadataField, base string) string {
	if f.DataType == metadataTypeEmail {
		return base + "@example.com"
	}
	return base
}

// buildCertMetadataSteps builds the metadata of the three steps. The tests' original shape is kept whenever the
// lab has two usable fields: create sets primary and secondary, update changes only the primary (dropping the
// secondary), remove sets none. With one usable field create and update set the primary to two values.
// ownerValue is the primary's value on create (updateValue = ownerValue + "-updated"); secondaryValue is the
// secondary's, a plain string every usable type accepts (the tests used an address).
func buildCertMetadataSteps(primary, secondary *api.MetadataField, ownerValue, secondaryValue string) certMetadataSteps {
	steps := certMetadataSteps{
		Create:  map[string]string{primary.Name: metadataValueFor(*primary, ownerValue)},
		Update:  map[string]string{primary.Name: metadataValueFor(*primary, ownerValue+"-updated")},
		Remove:  map[string]string{},
		Primary: primary.Name,
	}
	if secondary != nil {
		steps.Create[secondary.Name] = secondaryValue
		steps.Secondary = secondary.Name
	}
	return steps
}

// metadataFieldList is the lab's metadata fields as "Name (Type)" for a skip message.
func metadataFieldList(fields []api.MetadataField) string {
	if len(fields) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, fmt.Sprintf("%s (%s)", f.Name, metadataTypeName(f.DataType)))
	}
	return strings.Join(parts, ", ")
}

// discoverCertMetadata finds the metadata fields the certificate metadata tests can set, instead of the hardcoded
// "Owner" the tests used (a lab only has the fields its administrators configured: kfclab has Email-Contact alone,
// and enrolling with Owner fails with "Invalid Metadata Name: 'Owner'"). KEYFACTOR_CERTIFICATE_METADATA_FIELD
// names the primary field. The test is skipped when the lab has no usable field.
func discoverCertMetadata(t *testing.T, client *api.Client, ownerValue, secondaryValue string) certMetadataSteps {
	t.Helper()

	fields, err := client.GetAllMetadataFields()
	if err != nil {
		t.Fatalf("Failed to list metadata fields for discovery: %s", err)
	}
	primary, secondary, err := chooseMetadataFields(fields, os.Getenv("KEYFACTOR_CERTIFICATE_METADATA_FIELD"))
	if err != nil {
		t.Fatal(err)
	}
	if primary == nil {
		t.Skipf("[KNOWN LAB LIMIT] the lab has no metadata field a test can set (a String, BigText or Email field, visible at enrollment, "+
			"without validation or options); its fields: %s. Add one, or set KEYFACTOR_CERTIFICATE_METADATA_FIELD", metadataFieldList(fields))
	}
	steps := buildCertMetadataSteps(primary, secondary, ownerValue, secondaryValue)
	t.Logf("Discovered metadata field(s) for the metadata test: primary %q (%s)%s",
		primary.Name, metadataTypeName(primary.DataType), func() string {
			if secondary == nil {
				return "; no second usable field: the update step changes the value instead of dropping a key"
			}
			return fmt.Sprintf(", secondary %q (%s)", secondary.Name, metadataTypeName(secondary.DataType))
		}())
	return steps
}

// metadataAttrChecks asserts the metadata attribute of a certificate resource is exactly meta: its size and each
// key's value (what the tests asserted line by line for the Owner and Email-Contact they hardcoded).
func metadataAttrChecks(res string, meta map[string]string) resource.TestCheckFunc {
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(res, "metadata.%", strconv.Itoa(len(meta))),
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		checks = append(checks, resource.TestCheckResourceAttr(res, "metadata."+k, meta[k]))
	}
	return resource.ComposeAggregateTestCheckFunc(checks...)
}
