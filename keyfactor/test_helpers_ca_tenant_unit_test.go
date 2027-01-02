package keyfactor

// Unit tests for the tenant-aware CA discovery of the certificate integration tests.
//
// discoverCA takes the first CA of the lab. On a lab with several backends (kfclab: EJBCA, OpenBao and AnyCA
// gateway CAs) that is not the backend of the enrollment pattern discoverEnrollmentPattern picks, and Command
// refuses the enrollment of every test that sets certificate_authority next to the pattern (or its template):
//
//	The configuration tenant is mismatched between the template, '7', and the CA, 'ejbca'
//
// discoverCAForEnrollmentPattern returns a CA of the pattern's template's ConfigurationTenant instead. The
// selection is plain functions over the patterns and the CAs the lab reported (pickCAForTenant,
// chooseCAForEnrollmentPattern), tested directly.

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitPickCAForTenant(t *testing.T) {
	lab := []caTenant{
		{LogicalName: "Lab-EJBCA-Int-CA", ConfigurationTenant: "ejbca"},
		{LogicalName: "OpenBao PKI", ConfigurationTenant: "openbao"},
		{LogicalName: "OpenBao Root CA", ConfigurationTenant: "openbao"},
		{LogicalName: "certinext-caplugin", ConfigurationTenant: "certinext-caplugin"},
	}

	t.Run("the first CA of the tenant, not the first CA of the lab (the reported failure)", func(t *testing.T) {
		name, ok := pickCAForTenant(lab, "openbao", "Lab-EJBCA-Int-CA", "")
		assert.True(t, ok)
		assert.Equal(t, "OpenBao PKI", name)
	})
	t.Run("a default that already fits is kept", func(t *testing.T) {
		name, ok := pickCAForTenant(lab, "openbao", "OpenBao Root CA", "")
		assert.True(t, ok)
		assert.Equal(t, "OpenBao Root CA", name)
	})
	t.Run("the default of another tenant is not kept", func(t *testing.T) {
		name, ok := pickCAForTenant(lab, "ejbca", "OpenBao PKI", "")
		assert.True(t, ok)
		assert.Equal(t, "Lab-EJBCA-Int-CA", name)
	})
	t.Run("tenant match ignores case", func(t *testing.T) {
		name, ok := pickCAForTenant(lab, "OpenBao", "", "")
		assert.True(t, ok)
		assert.Equal(t, "OpenBao PKI", name)
	})
	t.Run("no CA of the tenant", func(t *testing.T) {
		_, ok := pickCAForTenant(lab, "does-not-exist", "Lab-EJBCA-Int-CA", "")
		assert.False(t, ok)
	})
	t.Run("an empty tenant matches nothing, even a CA without a tenant", func(t *testing.T) {
		_, ok := pickCAForTenant([]caTenant{{LogicalName: "plain-ca"}}, "", "plain-ca", "")
		assert.False(t, ok, "nothing to match: the caller keeps the default CA")
	})
	t.Run("a CA without a name is never picked", func(t *testing.T) {
		_, ok := pickCAForTenant([]caTenant{{LogicalName: "", ConfigurationTenant: "openbao"}}, "openbao", "", "")
		assert.False(t, ok)
	})
	t.Run("the CA whose name matches the template wins over the first of the tenant (CA 'OpenBao PKI' has no mapping for lab-root-role)", func(t *testing.T) {
		name, ok := pickCAForTenant(lab, "openbao", "Lab-EJBCA-Int-CA", "Lab - AnyCA (lab-root-role) AnyCA (lab-root-role) AnyCA_lab-root-role")
		assert.True(t, ok)
		assert.Equal(t, "OpenBao Root CA", name)
	})
	t.Run("no name matches: the default if it is one of the tenant's, else the first", func(t *testing.T) {
		hint := "Lab - AnyCA (lab-role) AnyCA (lab-role) AnyCA_lab-role"
		name, _ := pickCAForTenant(lab, "openbao", "OpenBao Root CA", hint)
		assert.Equal(t, "OpenBao Root CA", name)
		name, _ = pickCAForTenant(lab, "openbao", "Lab-EJBCA-Int-CA", hint)
		assert.Equal(t, "OpenBao PKI", name)
	})
	t.Run("a better name match beats the preferred default", func(t *testing.T) {
		name, _ := pickCAForTenant(lab, "openbao", "OpenBao PKI", "AnyCA (lab-root-role)")
		assert.Equal(t, "OpenBao Root CA", name)
	})
	t.Run("short words and case do not count", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"root": true, "openbao": true}, caNameTokens("OpenBao ROOT CA #1"))
	})
	t.Run("no CAs", func(t *testing.T) {
		_, ok := pickCAForTenant(nil, "openbao", "", "")
		assert.False(t, ok)
	})
}

func TestUnitChooseCAForEnrollmentPattern(t *testing.T) {
	const patternsJSON = `[
	  {"Id":10,"Name":"Lab - AnyCA (lab-root-role)","TemplateDefault":true,
	   "Template":{"Id":7,"TemplateName":"AnyCA (lab-root-role)","ConfigurationTenant":"openbao"}},
	  {"Id":11,"Name":"Lab - Lab (ENDUSER)","TemplateDefault":true,
	   "Template":{"Id":8,"TemplateName":"Lab (ENDUSER)","ConfigurationTenant":"ejbca"}},
	  {"Id":12,"Name":"Restricted","TemplateDefault":true,"RestrictCAs":true,
	   "Template":{"Id":9,"TemplateName":"AnyCA (restricted)","ConfigurationTenant":"openbao"},
	   "CertificateAuthorities":[{"Id":3,"LogicalName":"OpenBao Root CA","ConfigurationTenant":"openbao"}]},
	  {"Id":13,"Name":"No tenant","TemplateDefault":true,
	   "Template":{"Id":10,"TemplateName":"plain"}}
	]`
	var patterns []api.EnrollmentPatternResponse
	require.NoError(t, json.Unmarshal([]byte(patternsJSON), &patterns))

	lab := []caTenant{
		{LogicalName: "Lab-EJBCA-Int-CA", ConfigurationTenant: "ejbca"},
		{LogicalName: "OpenBao PKI", ConfigurationTenant: "openbao"},
		{LogicalName: "OpenBao Root CA", ConfigurationTenant: "openbao"},
	}
	listLab := func() ([]caTenant, error) { return lab, nil }
	noLogs := func(string, ...any) {}

	// discoverCA's choice on the lab: the first CA, whatever its tenant.
	const labDefault = "Lab-EJBCA-Int-CA"

	t.Run("a pattern of another tenant than the default CA gets a CA of its own tenant (the reported failure)", func(t *testing.T) {
		assert.Equal(t, "OpenBao Root CA",
			chooseCAForEnrollmentPattern(noLogs, patterns, "Lab - AnyCA (lab-root-role)", labDefault, listLab))
	})
	t.Run("a pattern of the default CA's tenant keeps the default", func(t *testing.T) {
		assert.Equal(t, labDefault,
			chooseCAForEnrollmentPattern(noLogs, patterns, "Lab - Lab (ENDUSER)", labDefault, listLab))
	})
	t.Run("a pattern that restricts its CAs gets one of them, without listing the lab's CAs", func(t *testing.T) {
		listed := false
		got := chooseCAForEnrollmentPattern(noLogs, patterns, "Restricted", labDefault,
			func() ([]caTenant, error) { listed = true; return lab, nil })
		assert.Equal(t, "OpenBao Root CA", got)
		assert.False(t, listed)
	})
	t.Run("a template without a tenant (single-backend lab) keeps the default", func(t *testing.T) {
		assert.Equal(t, labDefault, chooseCAForEnrollmentPattern(noLogs, patterns, "No tenant", labDefault, listLab))
	})
	t.Run("an unknown pattern keeps the default", func(t *testing.T) {
		assert.Equal(t, labDefault, chooseCAForEnrollmentPattern(noLogs, patterns, "No such pattern", labDefault, listLab))
	})
	t.Run("a failing CA listing keeps the default and says so", func(t *testing.T) {
		var logged string
		logf := func(format string, args ...any) { logged = format }
		got := chooseCAForEnrollmentPattern(logf, patterns, "Lab - AnyCA (lab-root-role)", labDefault,
			func() ([]caTenant, error) { return nil, errors.New("boom") })
		assert.Equal(t, labDefault, got)
		assert.Contains(t, logged, "Warning")
	})
	t.Run("no CA of the pattern's tenant keeps the default and says so", func(t *testing.T) {
		var logged string
		logf := func(format string, args ...any) { logged = format }
		got := chooseCAForEnrollmentPattern(logf, patterns, "Lab - AnyCA (lab-root-role)", labDefault,
			func() ([]caTenant, error) { return lab[:1], nil })
		assert.Equal(t, labDefault, got)
		assert.Contains(t, logged, "no CA has the configuration tenant")
	})
}
