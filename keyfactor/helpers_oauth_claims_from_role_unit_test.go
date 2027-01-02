package keyfactor

import (
	"context"
	"testing"

	kfv2 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v2"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/stretchr/testify/assert"
)

// TestUnitMapOAuthSecurityClaimsFromRole_NilProviderDoesNotPanic is the
// red/green regression test for the nil-pointer dereference in
// mapOAuthSecurityClaimsFromRole: `provider := *claim.Provider` dereferenced
// the Provider sub-object unconditionally, even though it is documented as
// nilable (the exact same "API omits the sub-object" scenario already handled
// defensively in mapOAuthSecurityClaim, e.g. Command 25.5.1 + Authentik OIDC).
// A role whose claim omits Provider crashes the provider mid-apply during
// Create()/Delete()/Update() of keyfactor_oauth_security_role and
// keyfactor_oauth_security_role_claim_association, all of which call this
// function to rebuild the claims list before a PUT.
//
// Ported from #201 (8d3a231 + fa557f0).
func TestUnitMapOAuthSecurityClaimsFromRole_NilProviderDoesNotPanic(t *testing.T) {
	ctx := context.Background()

	claimType := "OAuthSubject"
	claimValue := "test-subject"
	description := "a claim with no Provider sub-object"

	remoteState := &kfv2.SecuritySecurityRolesSecurityRoleResponse{
		Id: ptr(int32(99)),
		Claims: []kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse{
			{
				Id:          ptr(int32(1)),
				Description: *kfv2.NewNullableString(&description),
				ClaimType:   *kfv2.NewNullableString(&claimType),
				ClaimValue:  *kfv2.NewNullableString(&claimValue),
				Provider:    nil, // the exact condition this test reproduces
			},
		},
	}

	var diagnostics diag.Diagnostics
	var result *[]kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionRequest
	var ok bool

	func() {
		defer func() {
			if rec := recover(); rec != nil {
				t.Fatalf("mapOAuthSecurityClaimsFromRole panicked (nil-deref regression): %v", rec)
			}
		}()
		result, ok = mapOAuthSecurityClaimsFromRole(ctx, &diagnostics, remoteState, nil)
	}()

	// Since v2.10.0 a claim without a Provider fails closed (an error naming the claim, nothing built, so no PUT)
	// instead of being sent with an empty scheme and a warning.
	assert.False(t, ok, "the claims must not be rebuilt around a claim without a Provider")
	assert.Nil(t, result, "no claim list may be returned for the PUT")
	assertMissingSchemeError(t, diagnostics, 1, claimType, claimValue, oauthClaimNoProvider)
	assert.Empty(t, diagnostics.Warnings())
}

// A claim whose Provider IS present must round-trip its scheme with no
// warning (guards against the new nil-branch warning firing spuriously).
func TestUnitMapOAuthSecurityClaimsFromRole_ProviderPresentNoWarning(t *testing.T) {
	ctx := context.Background()

	claimType := "OAuthSubject"
	claimValue := "test-subject"
	description := "a claim with a provider"
	scheme := "System"

	remoteState := &kfv2.SecuritySecurityRolesSecurityRoleResponse{
		Id: ptr(int32(99)),
		Claims: []kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionResponse{
			{
				Id:          ptr(int32(1)),
				Description: *kfv2.NewNullableString(&description),
				ClaimType:   *kfv2.NewNullableString(&claimType),
				ClaimValue:  *kfv2.NewNullableString(&claimValue),
				Provider: &kfv2.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{
					AuthenticationScheme: *kfv2.NewNullableString(&scheme),
				},
			},
		},
	}

	var diagnostics diag.Diagnostics
	result, ok := mapOAuthSecurityClaimsFromRole(ctx, &diagnostics, remoteState, nil)
	if !ok || result == nil || len(*result) != 1 {
		t.Fatalf("expected one mapped claim, got ok=%v result=%+v diags=%+v", ok, result, diagnostics)
	}
	assert.Equal(t, "System", (*result)[0].ProviderAuthenticationScheme)
	assert.Empty(t, diagnostics.Warnings())
	assert.False(t, diagnostics.HasError())
}
