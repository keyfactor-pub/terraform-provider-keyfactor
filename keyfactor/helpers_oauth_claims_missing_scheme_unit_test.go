package keyfactor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	kfv2 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v2"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Regression tests: a role claim without a provider authentication scheme must
// stop the full-replace role PUT instead of being re-sent with "".
//
// keyfactor_oauth_security_role Update and keyfactor_oauth_security_role_claim_association
// Create/Delete rewrite the role's whole claim list. A claim Command returned with no
// Provider sub-object was re-sent with ProviderAuthenticationScheme "" and only a
// warning, and a claim whose Provider had a null AuthenticationScheme was re-sent with
// "" and no warning at all. Either can clear a provider association Command has but
// left out of its response. Both now fail closed like a missing claim type or value:
// an error naming the claim (ID, type, value) and no PUT.
// ---------------------------------------------------------------------------

// missingSchemeVariants are the ways a claim can come back without a usable scheme, as
// mutations of roleClaim and as the raw JSON "Provider" value of a claim body.
var missingSchemeVariants = []struct {
	name         string
	mutate       func(*kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse)
	providerJSON string // "" leaves the Provider field out of the body
	wantWhat     string
}{
	{
		name:         "no Provider sub-object",
		mutate:       func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) { c.Provider = nil },
		providerJSON: "null",
		wantWhat:     oauthClaimNoProvider,
	},
	{
		name: "Provider with a null scheme",
		mutate: func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Provider = &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{}
		},
		providerJSON: `{"Id": "1", "AuthenticationScheme": null, "DisplayName": "x"}`,
		wantWhat:     oauthClaimNoScheme,
	},
	{
		name: "Provider with an empty scheme",
		mutate: func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			empty := ""
			c.Provider = &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{
				AuthenticationScheme: *kfv2.NewNullableString(&empty),
			}
		},
		providerJSON: `{"Id": "1", "AuthenticationScheme": "", "DisplayName": "x"}`,
		wantWhat:     oauthClaimNoScheme,
	},
	{
		name: "Provider without an AuthenticationScheme field",
		mutate: func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Provider = &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{Id: ptr("1")}
		},
		providerJSON: `{"Id": "1", "DisplayName": "x"}`,
		wantWhat:     oauthClaimNoScheme,
	},
}

// assertMissingSchemeError checks for exactly one error, the missing-scheme one, naming the claim.
func assertMissingSchemeError(t *testing.T, diagnostics diag.Diagnostics, claimId int32, claimType, claimValue, what string) {
	t.Helper()
	errs := diagnostics.Errors()
	require.Len(t, errs, 1, "want exactly one error: %+v", diagnostics)
	assert.Equal(t, oauthClaimMissingSchemeSummary, errs[0].Summary())
	detail := errs[0].Detail()
	assert.Contains(t, detail, fmt.Sprintf("claim ID %d", claimId))
	assert.Contains(t, detail, fmt.Sprintf("%q", claimType))
	assert.Contains(t, detail, fmt.Sprintf("%q", claimValue))
	assert.Contains(t, detail, what)
	assert.Contains(t, detail, "Nothing was changed.")
}

func TestUnitMapOAuthSecurityClaimsFromRole_MissingSchemeFailsClosed(t *testing.T) {
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			result, ok, diagnostics := mapClaims(t, nil, roleClaim(1, nil), roleClaim(2, v.mutate), roleClaim(3, nil))

			assert.False(t, ok, "the role's claims are not rebuilt around a claim without a scheme")
			assert.Nil(t, result)
			assertMissingSchemeError(t, diagnostics, 2, "OAuthSubject", "subject-c", v.wantWhat)
			assert.Empty(t, diagnostics.Warnings())
		})
	}
}

// The claim being removed is skipped before it is examined, so it may lack a scheme.
func TestUnitMapOAuthSecurityClaimsFromRole_DeletedClaimMayLackScheme(t *testing.T) {
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			deleted := int32(2)
			result, ok, diagnostics := mapClaims(t, &deleted, roleClaim(1, nil), roleClaim(2, v.mutate))

			require.True(t, ok, "diagnostics: %+v", diagnostics)
			require.Len(t, *result, 1)
			assert.Equal(t, "System", (*result)[0].ProviderAuthenticationScheme)
			assert.False(t, diagnostics.HasError())
		})
	}
}

func TestUnitOAuthClaimRequestFromFields_ClaimToAddWithoutSchemeIsAnError(t *testing.T) {
	claimType, claimValue, empty := "OAuthSubject", "to-add", ""
	cases := []struct {
		name            string
		providerPresent bool
		scheme          *string
		wantWhat        string
	}{
		{"no Provider sub-object", false, nil, oauthClaimNoProvider},
		{"null scheme", true, nil, oauthClaimNoScheme},
		{"empty scheme", true, &empty, oauthClaimNoScheme},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var diagnostics diag.Diagnostics
			req, ok := oauthClaimRequestFromFields(&diagnostics, 7, &claimType, &claimValue, nil,
				tc.providerPresent, tc.scheme, oauthClaimToAddWording)
			assert.False(t, ok)
			assert.Nil(t, req)
			assertMissingSchemeError(t, diagnostics, 7, claimType, claimValue, tc.wantWhat)
			assert.Contains(t, diagnostics.Errors()[0].Detail(), "cannot be added to the role")
		})
	}

	t.Run("a scheme is sent as returned", func(t *testing.T) {
		scheme := "System"
		var diagnostics diag.Diagnostics
		req, ok := oauthClaimRequestFromFields(&diagnostics, 7, &claimType, &claimValue, nil, true, &scheme, oauthClaimToAddWording)
		require.True(t, ok, "diagnostics: %+v", diagnostics)
		assert.Equal(t, "System", req.ProviderAuthenticationScheme)
		assert.Empty(t, diagnostics)
	})
}

// missingSchemeRoleClaimJSON is the raw JSON of a role claim that is not the association's claim.
func missingSchemeRoleClaimJSON(id int, value, providerJSON string) string {
	provider := ""
	if providerJSON != "" {
		provider = fmt.Sprintf(`, "Provider": %s`, providerJSON)
	}
	return fmt.Sprintf(`{"Id": %d, "Description": "d", "ClaimType": "OAuthSubject", "ClaimValue": %q%s}`, id, value, provider)
}

func TestUnitOAuthSecurityRole_UpdateClaimWithoutSchemeSendsNoPut(t *testing.T) {
	const roleId int32 = 42
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			ctx := context.Background()
			roleBody := fmt.Sprintf(`{
				"Id": %d, "Name": "tf-unit-oauth-role", "Description": "Unit test role",
				"EmailAddress": "role@example.com", "Immutable": false,
				"PermissionSetId": "11111111-1111-1111-1111-111111111111",
				"Permissions": ["Certificates:Read"],
				"Claims": [%s, %s]
			}`, roleId,
				missingSchemeRoleClaimJSON(1, "well-formed-subject", `{"Id": "1", "AuthenticationScheme": "System"}`),
				missingSchemeRoleClaimJSON(2, "schemeless-subject", v.providerJSON))

			var mu sync.Mutex
			puts := 0
			mux := http.NewServeMux()
			mux.HandleFunc(fmt.Sprintf("/KeyfactorAPI/Security/Roles/%d", roleId), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(roleBody))
			})
			mux.HandleFunc("/KeyfactorAPI/Security/Roles", func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				mu.Lock()
				puts++
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(roleBody))
			})
			server := httptest.NewTLSServer(mux)
			defer server.Close()

			schema, sDiags := resourceOAuthSecurityRoleType{}.GetSchema(ctx)
			require.False(t, sDiags.HasError(), "GetSchema: %+v", sDiags)
			state := OAuthSecurityRole{
				ID:              types.Int64{Value: int64(roleId)},
				Name:            types.String{Value: "tf-unit-oauth-role"},
				Description:     types.String{Value: "Unit test role"},
				EmailAddress:    types.String{Value: "role@example.com"},
				Immutable:       types.Bool{Value: false},
				PermissionSetId: types.String{Value: "11111111-1111-1111-1111-111111111111"},
				Permissions:     types.Set{ElemType: types.StringType, Elems: []attr.Value{types.String{Value: "Certificates:Read"}}},
			}
			plan := state
			plan.Description = types.String{Value: "Unit test role updated"}
			stateObj := tfsdk.State{Schema: schema}
			require.False(t, stateObj.Set(ctx, &state).HasError())
			planObj := tfsdk.Plan{Schema: schema}
			require.False(t, planObj.Set(ctx, &plan).HasError())

			r := resourceOAuthSecurityRole{p: provider{configured: true, sdkClient: newOAuthRoleClaimAssocMockClient(server)}}
			resp := &tfsdk.UpdateResourceResponse{State: tfsdk.State{Schema: schema}}
			r.Update(ctx, tfsdk.UpdateResourceRequest{Plan: planObj, State: stateObj}, resp)

			assertMissingSchemeError(t, resp.Diagnostics, 2, "OAuthSubject", "schemeless-subject", v.wantWhat)
			mu.Lock()
			defer mu.Unlock()
			assert.Zero(t, puts, "no role PUT may be sent")
		})
	}
}

func TestUnitOAuthSecurityRoleClaimAssociation_CreateWithSchemelessRoleClaimSendsNoPut(t *testing.T) {
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			m := &assocNilMock{
				t:          t,
				claimBody:  assocNilClaimBody(`"d"`, `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem),
				roleBefore: assocNilRoleBody(missingSchemeRoleClaimJSON(3, "schemeless-subject", v.providerJSON)),
				roleAfter:  assocNilRoleBody(assocNilAddedClaim),
			}
			resp := assocNilCreate(t, m)

			assertMissingSchemeError(t, resp.Diagnostics, 3, "OAuthSubject", "schemeless-subject", v.wantWhat)
			assert.Empty(t, m.puts(), "no role PUT may be sent")
			assert.True(t, resp.State.Raw.IsNull(), "no state may be saved")
		})
	}
}

func TestUnitOAuthSecurityRoleClaimAssociation_CreateSchemelessClaimToAddSendsNoPut(t *testing.T) {
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			m := &assocNilMock{
				t:          t,
				claimBody:  assocNilClaimBody(`"d"`, `"OAuthSubject"`, `"test-subject"`, v.providerJSON),
				roleBefore: assocNilRoleBody(""),
				roleAfter:  assocNilRoleBody(assocNilAddedClaim),
			}
			resp := assocNilCreate(t, m)

			assertMissingSchemeError(t, resp.Diagnostics, assocNilTestClaimId, "OAuthSubject", "test-subject", v.wantWhat)
			assert.Empty(t, m.puts(), "no role PUT may be sent")
			assert.True(t, resp.State.Raw.IsNull(), "no state may be saved")
		})
	}
}

func TestUnitOAuthSecurityRoleClaimAssociation_DeleteWithSchemelessRoleClaimSendsNoPut(t *testing.T) {
	for _, v := range missingSchemeVariants {
		v := v
		t.Run(v.name, func(t *testing.T) {
			m := &assocNilMock{
				t:         t,
				claimBody: assocNilClaimBody(`"d"`, `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem),
				roleBefore: assocNilRoleBody(assocNilAddedClaim + "," +
					missingSchemeRoleClaimJSON(3, "schemeless-subject", v.providerJSON)),
				roleAfter: assocNilRoleBody(""),
			}
			resp := assocNilDelete(t, m)

			// An error diagnostic from Delete keeps the association in state.
			assertMissingSchemeError(t, resp.Diagnostics, 3, "OAuthSubject", "schemeless-subject", v.wantWhat)
			assert.Empty(t, m.puts(), "no role PUT may be sent")
		})
	}
}

// A claim without an Id is still named (as -1) and still stops the rewrite.
func TestUnitMapOAuthSecurityClaimsFromRole_MissingSchemeWithoutIdFailsClosed(t *testing.T) {
	result, ok, diagnostics := mapClaims(t, nil,
		roleClaim(1, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Id = nil
			c.Provider = nil
		}),
	)

	assert.False(t, ok)
	assert.Nil(t, result)
	assertMissingSchemeError(t, diagnostics, -1, "OAuthSubject", "subject-b", oauthClaimNoProvider)
}
