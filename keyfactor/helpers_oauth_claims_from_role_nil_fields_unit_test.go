package keyfactor

// Tests for the nil handling of every optional field of a role's claims in mapOAuthSecurityClaimsFromRole.
//
// The function rebuilds the claims of a security role from the role Command just returned, for the full-replace
// PUT of keyfactor_oauth_security_role and of keyfactor_oauth_security_role_claim_association. The claim's
// Provider was already guarded (78c33ff); Id, ClaimType, ClaimValue and Description are optional in the
// response too (Description in particular is optional in Command), and each was dereferenced without a check,
// so a claim without a description crashed the provider in the middle of an apply.
//
// Handling per field:
//   - Id: only used to skip a claim that is being removed and in log lines; a claim without an Id is kept.
//   - Description: becomes "" in the request, which has a plain string for it and is how a claim without a
//     description is sent anyway; nothing is lost, so there is no warning.
//   - ClaimType and ClaimValue identify the claim, and the request has no way to say "none". Sending a blank for
//     one in a full-replace PUT would rewrite the claim as something else, and dropping the claim would remove
//     it from the role, so the function reports which claim is incomplete and builds nothing.

import (
	"context"
	"strings"
	"testing"

	kfv1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	kfv2 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v2"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleClaim builds a claim of the role response with a System provider; mutate edits it.
func roleClaim(id int32, mutate func(*kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse)) kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse {
	claimType, claimValue, description, scheme := "OAuthSubject", "subject-"+string(rune('a'+id)), "description", "System"
	c := kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse{
		Id:          ptr(id),
		Description: *kfv2.NewNullableString(&description),
		ClaimType:   *kfv2.NewNullableString(&claimType),
		ClaimValue:  *kfv2.NewNullableString(&claimValue),
		Provider: &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{
			AuthenticationScheme: *kfv2.NewNullableString(&scheme),
		},
	}
	if mutate != nil {
		mutate(&c)
	}
	return c
}

// mapClaims runs mapOAuthSecurityClaimsFromRole over the claims, failing the test if it panics.
func mapClaims(
	t *testing.T, deleted *int32, claims ...kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse,
) (*[]kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionRequest, bool, diag.Diagnostics) {
	t.Helper()
	remote := &kfv2.SecuritySecurityRolesSecurityRoleResponse{Id: ptr(int32(99)), Claims: claims}
	var diagnostics diag.Diagnostics
	var (
		result *[]kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionRequest
		ok     bool
	)
	require.NotPanics(t, func() {
		result, ok = mapOAuthSecurityClaimsFromRole(context.Background(), &diagnostics, remote, deleted)
	}, "a claim with an optional field missing must not crash the provider")
	return result, ok, diagnostics
}

func TestUnitMapOAuthSecurityClaimsFromRole_NilDescriptionIsSentAsEmpty(t *testing.T) {
	result, ok, diagnostics := mapClaims(t, nil,
		roleClaim(1, nil),
		roleClaim(2, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Description = kfv2.NullableString{}
		}),
		roleClaim(3, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Description = *kfv2.NewNullableString(nil) // an explicit JSON null
		}),
	)

	require.True(t, ok, "%v", diagnostics)
	require.Len(t, *result, 3, "every claim is kept, in order")
	assert.Equal(t, "description", (*result)[0].Description)
	assert.Equal(t, "", (*result)[1].Description, "an absent description")
	assert.Equal(t, "", (*result)[2].Description, "a null description")
	assert.Empty(t, diagnostics, "a missing description loses nothing, so it is not reported")
	for i, c := range *result {
		assert.Equal(t, kfv2.CSSCMSCOREENUMSCLAIMTYPE_OAuthSubject, c.ClaimType, "claim %d", i)
		assert.Equal(t, "System", c.ProviderAuthenticationScheme, "claim %d keeps its provider", i)
	}
}

func TestUnitMapOAuthSecurityClaimsFromRole_NilIdIsKeptAndNeverMatchesTheDeletedClaim(t *testing.T) {
	deleted := int32(2)
	result, ok, diagnostics := mapClaims(t, &deleted,
		roleClaim(1, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) { c.Id = nil }),
		roleClaim(2, nil), // the claim being removed
		roleClaim(3, nil),
	)

	require.True(t, ok, "%v", diagnostics)
	require.Len(t, *result, 2)
	assert.Equal(t, "subject-b", (*result)[0].ClaimValue, "the claim without an Id is kept (it is not the deleted one)")
	assert.Equal(t, "subject-d", (*result)[1].ClaimValue)
	assert.Empty(t, diagnostics)
}

// The provider warning names the claim; without an Id it must not panic doing so either.
func TestUnitMapOAuthSecurityClaimsFromRole_NilIdAndNilProviderStillWarns(t *testing.T) {
	result, ok, diagnostics := mapClaims(t, nil,
		roleClaim(1, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Id = nil
			c.Provider = nil
			c.Description = kfv2.NullableString{}
		}),
	)

	// The behaviour changed in v2.10.0 to fail closed: an error naming the claim (as -1) instead of the warning.
	assert.False(t, ok, "%v", diagnostics)
	assert.Nil(t, result)
	assertMissingSchemeError(t, diagnostics, -1, "OAuthSubject", "subject-b", oauthClaimNoProvider)
	assert.Empty(t, diagnostics.Warnings())
}

// A provider that is present but reports no scheme is an error (the mapping fails closed), not an empty scheme.
func TestUnitMapOAuthSecurityClaimsFromRole_NilSchemeOnPresentProviderDoesNotPanic(t *testing.T) {
	result, ok, diagnostics := mapClaims(t, nil,
		roleClaim(1, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.Provider = &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{}
		}),
	)

	assert.False(t, ok, "%v", diagnostics)
	assert.Nil(t, result)
	assertMissingSchemeError(t, diagnostics, 1, "OAuthSubject", "subject-b", oauthClaimNoScheme)
}

func TestUnitMapOAuthSecurityClaimsFromRole_NilClaimTypeOrValueIsReportedNotRewritten(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse)
		field  string
	}{
		"claim type absent": {func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.ClaimType = kfv2.NullableString{}
		}, "claim type"},
		"claim type null": {func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.ClaimType = *kfv2.NewNullableString(nil)
		}, "claim type"},
		"claim value absent": {func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.ClaimValue = kfv2.NullableString{}
		}, "claim value"},
		"claim value null": {func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.ClaimValue = *kfv2.NewNullableString(nil)
		}, "claim value"},
	} {
		t.Run(name, func(t *testing.T) {
			result, ok, diagnostics := mapClaims(t, nil, roleClaim(1, nil), roleClaim(2, tc.mutate), roleClaim(3, nil))

			assert.False(t, ok, "the claims are not rebuilt from an incomplete claim")
			assert.Nil(t, result, "nothing is returned that a full-replace PUT could send")
			require.Len(t, diagnostics.Errors(), 1)
			detail := diagnostics.Errors()[0].Detail()
			assert.Contains(t, detail, "claim ID 2", "the error names the claim")
			assert.Contains(t, detail, tc.field)
			assert.True(t, strings.Contains(detail, "no ") || strings.Contains(detail, "without"), "%q says what is missing", detail)
		})
	}
}

// The claim being removed is never inspected, so an incomplete record of it does not block its own removal.
func TestUnitMapOAuthSecurityClaimsFromRole_DeletedClaimMayBeIncomplete(t *testing.T) {
	deleted := int32(2)
	result, ok, diagnostics := mapClaims(t, &deleted,
		roleClaim(1, nil),
		roleClaim(2, func(c *kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse) {
			c.ClaimType = kfv2.NullableString{}
			c.ClaimValue = kfv2.NullableString{}
			c.Description = kfv2.NullableString{}
		}),
	)

	require.True(t, ok, "%v", diagnostics)
	require.Len(t, *result, 1)
	assert.Equal(t, "subject-b", (*result)[0].ClaimValue)
}

// mapOAuthSecurityClaim (the state mapping of a single claim, same file) lower-cased the remote claim value
// of an Active Directory claim without a check: a response without a ClaimValue panicked.
func TestUnitMapOAuthSecurityClaim_ActiveDirectoryWithNilRemoteClaimValueDoesNotPanic(t *testing.T) {
	scheme, claimType := "Active Directory", "OAuthSubject"
	remote := &kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse{
		Id:        ptr(int32(5)),
		ClaimType: *kfv1.NewNullableString(&claimType),
		Provider:  &kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{AuthenticationScheme: *kfv1.NewNullableString(&scheme)},
		// ClaimValue absent
	}
	local := &OAuthSecurityClaim{
		ClaimValue:                   types.String{Value: `DOMAIN\someone`},
		ProviderAuthenticationScheme: types.String{Value: scheme},
	}

	var got OAuthSecurityClaim
	require.NotPanics(t, func() { got = mapOAuthSecurityClaim(context.Background(), remote, local) })

	assert.Equal(t, int64(5), got.ID.Value)
	assert.True(t, got.ClaimValue.Null, "the server reported no value, and none is invented")
}
