package keyfactor

import (
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
)

// TestUnitPickADSecurityIdentity covers the selection logic of discoverSecurityIdentity:
// only Active Directory identities (IdentityType User or Group) may be picked, because
// keyfactor_identity rejects OAuth identities with "This operation only supports Active
// Directory identities". A lab with only OAuth identities must yield no pick, so the
// integration tests skip.
func TestUnitPickADSecurityIdentity(t *testing.T) {
	oauth := api.GetSecurityIdentityResponse{Id: 79, AccountName: "tf-int-race-claim1-123", IdentityType: "OAuthClientId", Valid: true}
	invalidUser := api.GetSecurityIdentityResponse{Id: 2, AccountName: `CORP\stale`, IdentityType: "User", Valid: false}
	validUser := api.GetSecurityIdentityResponse{Id: 3, AccountName: `CORP\alice`, IdentityType: "User", Valid: true}
	validGroup := api.GetSecurityIdentityResponse{Id: 4, AccountName: `CORP\admins`, IdentityType: "Group", Valid: true}
	emptyName := api.GetSecurityIdentityResponse{Id: 5, AccountName: "", IdentityType: "User", Valid: true}

	cases := []struct {
		name   string
		in     []api.GetSecurityIdentityResponse
		wantOK bool
		wantID int
	}{
		{"empty list", nil, false, 0},
		{"oauth only", []api.GetSecurityIdentityResponse{oauth}, false, 0},
		{"unknown type only", []api.GetSecurityIdentityResponse{{Id: 6, AccountName: "x", IdentityType: "OAuthSubject", Valid: true}}, false, 0},
		{"empty account name skipped", []api.GetSecurityIdentityResponse{emptyName}, false, 0},
		{"oauth before valid user", []api.GetSecurityIdentityResponse{oauth, validUser}, true, 3},
		{"group accepted", []api.GetSecurityIdentityResponse{oauth, validGroup}, true, 4},
		{"valid preferred over invalid", []api.GetSecurityIdentityResponse{invalidUser, validUser}, true, 3},
		{"invalid AD used as fallback", []api.GetSecurityIdentityResponse{oauth, invalidUser}, true, 2},
		{"type match is case-insensitive", []api.GetSecurityIdentityResponse{{Id: 7, AccountName: `CORP\bob`, IdentityType: "user", Valid: true}}, true, 7},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := pickADSecurityIdentity(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("ok = %t, want %t (got %+v)", ok, tc.wantOK, got)
			}
			if ok && got.Id != tc.wantID {
				t.Fatalf("picked Id %d, want %d", got.Id, tc.wantID)
			}
		})
	}
}
