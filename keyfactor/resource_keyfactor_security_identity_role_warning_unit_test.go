package keyfactor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnitSecurityIdentityResource_NumericRoleWarningDescribesTheIDFirstLookup is the regression test for the
// numeric role warning claiming the role "was not found by name": the ID is looked up first and the name is
// never tried, so the message must say what actually happened (an ID lookup, which role it found) and that a
// role literally named like the number is shadowed.
func TestUnitSecurityIdentityResource_NumericRoleWarningDescribesTheIDFirstLookup(t *testing.T) {
	var nameLookups int
	mux := http.NewServeMux()
	mux.HandleFunc("/KeyfactorAPI/Security/Roles/7", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"Id": 7, "Name": "RoleSeven"})
	})
	mux.HandleFunc("/KeyfactorAPI/Security/Roles", func(w http.ResponseWriter, r *http.Request) {
		nameLookups++
		_ = json.NewEncoder(w).Encode([]map[string]interface{}{})
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	var diags diag.Diagnostics
	role, err := resolveDeclaredSecurityRole(newCertUpdateMockClient(server), "7", &diags)

	require.NoError(t, err)
	require.NotNil(t, role)
	assert.Zero(t, nameLookups, "the name is not looked up when the ID resolves")
	require.Len(t, diags.Warnings(), 1)
	w := diags.Warnings()[0]

	assert.NotContains(t, w.Detail(), "not found by name", "the name was never searched for")
	assert.Contains(t, w.Detail(), "looked up as a Keyfactor role ID first")
	assert.Contains(t, w.Detail(), "'7'", "the declared value")
	assert.Contains(t, w.Detail(), "RoleSeven", "the role the ID resolved to")
	assert.Contains(t, w.Detail(), "literally named '7' is not used", "a role named like the number is shadowed")
}
