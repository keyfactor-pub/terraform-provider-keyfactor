package keyfactor

// Unit tests for the metadata field discovery of the certificate integration tests
// (test_helpers_metadata_discovery_test.go), over the shapes kfclab's two Commands report. No lab.

import (
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func labMetadataFields() map[string][]api.MetadataField {
	emailContact := api.MetadataField{Id: 1, Name: "Email-Contact", DataType: 7}
	return map[string][]api.MetadataField{
		// both of kfclab's Commands: one field, an email
		"kfclab": {emailContact},
		"owner and email": {
			emailContact,
			{Id: 2, Name: "Owner", DataType: 1},
		},
		"no usable field": {
			{Id: 3, Name: "Expiry", DataType: 3},
			{Id: 4, Name: "Approved", DataType: 4},
			{Id: 5, Name: "Tier", DataType: 5, Options: "gold,silver"},
			{Id: 6, Name: "Cost-Center", DataType: 1, Validation: `^\d{4}$`},
			{Id: 7, Name: "Hidden", DataType: 1, Enrollment: 2},
		},
	}
}

func TestUnitChooseMetadataFields(t *testing.T) {
	labs := labMetadataFields()

	t.Run("kfclab has Email-Contact alone: it is the primary and there is no secondary", func(t *testing.T) {
		primary, secondary, err := chooseMetadataFields(labs["kfclab"], "")
		require.NoError(t, err)
		require.NotNil(t, primary)
		assert.Equal(t, "Email-Contact", primary.Name)
		assert.Nil(t, secondary)
	})
	t.Run("a lab with Owner and Email-Contact gets the tests' original pair", func(t *testing.T) {
		primary, secondary, err := chooseMetadataFields(labs["owner and email"], "")
		require.NoError(t, err)
		require.NotNil(t, primary)
		require.NotNil(t, secondary)
		assert.Equal(t, "Owner", primary.Name)
		assert.Equal(t, "Email-Contact", secondary.Name)
	})
	t.Run("a plain string beats big text beats email; Owner beats other strings", func(t *testing.T) {
		primary, secondary, err := chooseMetadataFields([]api.MetadataField{
			{Name: "Zeta-Email", DataType: 7},
			{Name: "Notes", DataType: 6},
			{Name: "Team", DataType: 1},
			{Name: "Owner", DataType: 1},
		}, "")
		require.NoError(t, err)
		assert.Equal(t, "Owner", primary.Name)
		assert.Equal(t, "Team", secondary.Name)
	})
	t.Run("no usable field: types, options, validation and hidden fields are all passed over", func(t *testing.T) {
		primary, secondary, err := chooseMetadataFields(labs["no usable field"], "")
		require.NoError(t, err)
		assert.Nil(t, primary)
		assert.Nil(t, secondary)
	})
	t.Run("the env override names the primary and the secondary is another usable field", func(t *testing.T) {
		primary, secondary, err := chooseMetadataFields(labs["owner and email"], "Email-Contact")
		require.NoError(t, err)
		assert.Equal(t, "Email-Contact", primary.Name)
		assert.Equal(t, "Owner", secondary.Name)
	})
	t.Run("an override that is not a usable field of the lab is an error, not a skip", func(t *testing.T) {
		_, _, err := chooseMetadataFields(labs["kfclab"], "Owner")
		assert.ErrorContains(t, err, "KEYFACTOR_CERTIFICATE_METADATA_FIELD")
		_, _, err = chooseMetadataFields(labs["no usable field"], "Expiry")
		assert.ErrorContains(t, err, "KEYFACTOR_CERTIFICATE_METADATA_FIELD")
	})
}

func TestUnitBuildCertMetadataSteps(t *testing.T) {
	owner := api.MetadataField{Name: "Owner", DataType: 1}
	email := api.MetadataField{Name: "Email-Contact", DataType: 7}

	t.Run("two fields keep the shape of the original test", func(t *testing.T) {
		s := buildCertMetadataSteps(&owner, &email, "tf-meta-owner", "test@example.com")
		assert.Equal(t, map[string]string{"Owner": "tf-meta-owner", "Email-Contact": "test@example.com"}, s.Create)
		assert.Equal(t, map[string]string{"Owner": "tf-meta-owner-updated"}, s.Update)
		assert.Empty(t, s.Remove)
		assert.Equal(t, "Owner", s.Primary)
		assert.Equal(t, "Email-Contact", s.Secondary)
	})
	t.Run("one email field: the value is an address and the update changes it", func(t *testing.T) {
		s := buildCertMetadataSteps(&email, nil, "tf-meta-owner", "test@example.com")
		assert.Equal(t, map[string]string{"Email-Contact": "tf-meta-owner@example.com"}, s.Create)
		assert.Equal(t, map[string]string{"Email-Contact": "tf-meta-owner-updated@example.com"}, s.Update)
		assert.Empty(t, s.Remove)
		assert.Empty(t, s.Secondary)
	})
	t.Run("an email primary with a string secondary", func(t *testing.T) {
		s := buildCertMetadataSteps(&email, &owner, "tf-csr-meta-owner", "csr-test@example.com")
		assert.Equal(t, map[string]string{"Email-Contact": "tf-csr-meta-owner@example.com", "Owner": "csr-test@example.com"}, s.Create)
	})
}

func TestUnitMetadataFieldList(t *testing.T) {
	assert.Equal(t, "none", metadataFieldList(nil))
	assert.Equal(t, "Expiry (Date), Tier (MultipleChoice)", metadataFieldList([]api.MetadataField{
		{Name: "Expiry", DataType: 3}, {Name: "Tier", DataType: 5},
	}))
}
