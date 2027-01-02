package keyfactor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identityRoleSyncServer is a mock Command for setIdentityRole: GET Security/Identities answers identitiesJSON, GET
// Security/Roles/{id} answers a role with no identities, and PUT Security/Roles is accepted. Every request is
// recorded as "METHOD path".
type identityRoleSyncServer struct {
	identitiesJSON string

	mu       sync.Mutex
	requests []string
}

func (s *identityRoleSyncServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/KeyfactorAPI/Security/Identities":
			_, _ = w.Write([]byte(s.identitiesJSON))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/KeyfactorAPI/Security/Roles/"):
			id := strings.TrimPrefix(r.URL.Path, "/KeyfactorAPI/Security/Roles/")
			_, _ = fmt.Fprintf(w, `{"Id": %s, "Name": "role-%s", "Description": "d", "Identities": [], "Permissions": []}`, id, id)
		case r.Method == http.MethodPut && r.URL.Path == "/KeyfactorAPI/Security/Roles":
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *identityRoleSyncServer) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

const identityRoleSyncList = `[
	{"Id": 1, "AccountName": "DOMAIN\\first", "IdentityType": "User", "Roles": [{"Id": 9, "Name": "role-9"}]},
	{"Id": 2, "AccountName": "DOMAIN\\second", "IdentityType": "User", "Roles": [{"Id": 7, "Name": "role-7"}]}
]`

func TestUnitSetIdentityRole_LookupMiss(t *testing.T) {
	t.Run("no roles requested", func(t *testing.T) {
		s := &identityRoleSyncServer{identitiesJSON: identityRoleSyncList}
		client := newCertUpdateMockClient(s.start(t))

		err := setIdentityRole(context.Background(), client, `DOMAIN\absent`, []interface{}{})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "was not found in the security identity list")
		assert.Contains(t, err.Error(), `DOMAIN\\absent`)
		assert.Equal(t, []string{"GET /KeyfactorAPI/Security/Identities"}, s.recorded())
	})

	t.Run("roles requested", func(t *testing.T) {
		s := &identityRoleSyncServer{identitiesJSON: identityRoleSyncList}
		client := newCertUpdateMockClient(s.start(t))

		err := setIdentityRole(context.Background(), client, `DOMAIN\absent`, []interface{}{5})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "was not found in the security identity list")
		assert.Equal(t, []string{
			"GET /KeyfactorAPI/Security/Roles/5",
			"PUT /KeyfactorAPI/Security/Roles",
			"GET /KeyfactorAPI/Security/Identities",
		}, s.recorded())
	})
}

func TestUnitSetIdentityRole_LookupHitUsesTheMatchedAccount(t *testing.T) {
	cases := []struct {
		name     string
		account  string
		wantRole string
	}{
		{name: "first entry", account: `DOMAIN\first`, wantRole: "9"},
		{name: "last entry", account: `DOMAIN\second`, wantRole: "7"},
		{name: "case-insensitive", account: `domain\FIRST`, wantRole: "9"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			s := &identityRoleSyncServer{identitiesJSON: identityRoleSyncList}
			client := newCertUpdateMockClient(s.start(t))

			err := setIdentityRole(context.Background(), client, tc.account, []interface{}{})

			require.NoError(t, err)
			assert.Equal(t, []string{
				"GET /KeyfactorAPI/Security/Identities",
				"GET /KeyfactorAPI/Security/Roles/" + tc.wantRole,
				"PUT /KeyfactorAPI/Security/Roles",
			}, s.recorded())
		})
	}
}
