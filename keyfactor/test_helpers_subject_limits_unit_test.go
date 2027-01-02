package keyfactor

// Unit tests for the subject-drop check of the certificate integration tests (test_helpers_subject_limits_test.go).
// No lab.

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnitParseDN(t *testing.T) {
	t.Run("an OpenBao CN-only DN", func(t *testing.T) {
		assert.Equal(t, []dnAttribute{{"CN", "tf-int-fullsub-1.example.com"}}, parseDN("CN=tf-int-fullsub-1.example.com"))
	})
	t.Run("a full DN with spaces after the commas", func(t *testing.T) {
		assert.Equal(t, []dnAttribute{
			{"CN", "a.example.com"}, {"OU", "TestOU"}, {"O", "TestOrg"}, {"L", "TestCity"}, {"ST", "TestState"}, {"C", "US"},
		}, parseDN("CN=a.example.com, OU=TestOU, O=TestOrg, L=TestCity, ST=TestState, C=US"))
	})
	t.Run("lower-case names, the S alias of ST, and an escaped comma", func(t *testing.T) {
		assert.Equal(t, []dnAttribute{{"O", "Acme, Inc."}, {"ST", "TestState"}}, parseDN(`o=Acme\, Inc.,S=TestState`))
	})
	t.Run("a multi-valued RDN and junk without an equals sign", func(t *testing.T) {
		assert.Equal(t, []dnAttribute{{"CN", "a"}, {"OU", "b"}}, parseDN("CN=a+OU=b,garbage"))
	})
	t.Run("empty", func(t *testing.T) {
		assert.Empty(t, parseDN(""))
	})
}

func TestUnitMissingSubjectFields(t *testing.T) {
	want := []subjectField{{"L", "TestCity"}, {"O", "TestOrg"}, {"ST", "TestState"}, {"C", "US"}, {"OU", "TestOU"}}

	t.Run("a CN-only DN (the OpenBao role) drops every requested field", func(t *testing.T) {
		missing := missingSubjectFields("CN=tf-int-fullsub-1.example.com", want)
		assert.Equal(t, want, missing)
	})
	t.Run("a DN that honors them all misses none, whatever its order or case", func(t *testing.T) {
		assert.Empty(t, missingSubjectFields("CN=a.example.com,OU=testou,O=TestOrg,L=TestCity,ST=TestState,C=US", want))
		assert.Empty(t, missingSubjectFields("C=us, ST=TestState, L=TestCity, O=TestOrg, OU=TestOU, CN=a.example.com", want))
	})
	t.Run("a DN that dropped some names exactly those", func(t *testing.T) {
		missing := missingSubjectFields("CN=a.example.com,O=TestOrg,C=US", want)
		assert.Equal(t, []subjectField{{"L", "TestCity"}, {"ST", "TestState"}, {"OU", "TestOU"}}, missing)
	})
	t.Run("the right attribute with another value is a missing field", func(t *testing.T) {
		missing := missingSubjectFields("CN=a,O=Other Org", []subjectField{{"O", "TestOrg"}})
		assert.Equal(t, []subjectField{{"O", "TestOrg"}}, missing)
	})
	t.Run("the value under another attribute does not count", func(t *testing.T) {
		missing := missingSubjectFields("CN=a,OU=TestOrg", []subjectField{{"O", "TestOrg"}})
		assert.Equal(t, []subjectField{{"O", "TestOrg"}}, missing)
	})
	t.Run("nothing requested, nothing missing", func(t *testing.T) {
		assert.Empty(t, missingSubjectFields("CN=a", nil))
	})
}

func TestUnitBackendDroppedSubjectMessage(t *testing.T) {
	msg := backendDroppedSubjectMessage(3300, "CN=a.example.com", []subjectField{{"O", "TestOrg"}, {"C", "US"}})
	assert.Contains(t, msg, "O=TestOrg, C=US", "the dropped fields")
	assert.Contains(t, msg, `"CN=a.example.com"`, "the evidence: the issued DN")
	assert.Contains(t, msg, "3300")
	assert.Contains(t, msg, "KNOWN BACKEND LIMIT")
}
