package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	kfv1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	kfv2 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v2"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testRole(id int32, name string) kfv2.SecuritySecurityRolesSecurityRoleQueryResponse {
	r := kfv2.SecuritySecurityRolesSecurityRoleQueryResponse{Id: &id}
	r.Name.Set(&name)
	return r
}

func testClaim(id int32, value, scheme string) kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionQueryResponse {
	c := kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionQueryResponse{Id: &id}
	c.ClaimValue.Set(&value)
	p := kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionProviderResponse{}
	p.AuthenticationScheme.Set(&scheme)
	c.Provider = &p
	return c
}

// pqlCapturingServer answers every request with body (a JSON list) and records the QueryString the client
// sent, i.e. the query parameter that holds a PQL `-eq` clause.
func pqlCapturingServer(t *testing.T, body string) (*httptest.Server, func() string) {
	t.Helper()
	var mu sync.Mutex
	var query string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		for _, vs := range r.URL.Query() {
			for _, v := range vs {
				if strings.Contains(v, "-eq") {
					query = v
				}
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, func() string {
		mu.Lock()
		defer mu.Unlock()
		return query
	}
}

// escapePQLValue and pqlQuote follow Command's PQL, which treats a backslash as an escape character: probed
// against Command 25.5 (kfclab, 2026-12-06), `\\` and `\"` parse, a backslash before anything else is a 400
// "Invalid escaped character", and a trailing `\"` leaves the literal unclosed.
func TestUnitEscapePQLValue(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"empty":                   {``, ``},
		"plain":                   {`plain value`, `plain value`},
		"backslash in the middle": {`DOMAIN\user`, `DOMAIN\\user`},
		"trailing backslash":      {`ends\`, `ends\\`},
		"only a backslash":        {`\`, `\\`},
		"two backslashes":         {`a\\b`, `a\\\\b`},
		"embedded quote":          {`Lab "quoted" x`, `Lab \"quoted\" x`},
		"backslash then quote":    {`a\"b`, `a\\\"b`},
		"quote then backslash":    {`a"\b`, `a\"\\b`},
		"injection attempt":       {`x") or (Name -ne "`, `x\") or (Name -ne \"`},
		"parentheses and spaces":  {`Lab - AnyCA (Alt DV SSL)`, `Lab - AnyCA (Alt DV SSL)`},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, escapePQLValue(tc.in))
			assert.Equal(t, `"`+tc.want+`"`, pqlQuote(tc.in))
		})
	}
}

// The escaped literal must read back as the original value under PQL's rules (`\\` -> `\`, `\"` -> `"`),
// and must never end in an unescaped quote early: no unescaped double quote inside, no odd trailing run of
// backslashes before the closing quote.
func TestUnitPQLQuoteRoundTrips(t *testing.T) {
	for _, in := range []string{``, `a`, `\`, `\\`, `"`, `""`, `\"`, `"\`, `a\b"c\`, `DOMAIN\user`, `x") or (Name -ne "`} {
		lit := pqlQuote(in)
		require.GreaterOrEqual(t, len(lit), 2)
		require.Equal(t, byte('"'), lit[0])
		require.Equal(t, byte('"'), lit[len(lit)-1])
		body := lit[1 : len(lit)-1]
		var got strings.Builder
		for i := 0; i < len(body); i++ {
			switch body[i] {
			case '\\':
				require.Less(t, i+1, len(body), "%q: a backslash must not escape the closing quote", in)
				require.Contains(t, `\"`, string(body[i+1]), "%q: a backslash is only valid before a backslash or a quote", in)
				got.WriteByte(body[i+1])
				i++
			case '"':
				t.Fatalf("%q: unescaped quote inside the literal %s", in, lit)
			default:
				got.WriteByte(body[i])
			}
		}
		assert.Equal(t, in, got.String(), "literal %s", lit)
	}
}

// A role name, claim value, collection name, pattern name, template short name and common name that hold
// backslashes or quotes are sent escaped, so Command looks them up as themselves.
func TestUnitGetSecurityRoleByName_EscapesQuoteAndBackslash(t *testing.T) {
	srv, query := pqlCapturingServer(t, `[]`)

	_, _, err := getSecurityRoleByName(context.Background(), newTemplateUpdateSDKClient(srv), `x") or (Name -ne "`)

	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "No security role found", "an escaped name is an ordinary lookup that finds nothing, not a rejection")
	}
	assert.Equal(t, `((Name -eq "x\") or (Name -ne \""))`, query())

	_, _, err = getSecurityRoleByName(context.Background(), newTemplateUpdateSDKClient(srv), `DOMAIN\Admins\`)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "No security role found")
	}
	assert.Equal(t, `((Name -eq "DOMAIN\\Admins\\"))`, query())
}

func TestUnitGetSecurityClaimByTypeAndValueAndScheme_EscapesQuoteAndBackslash(t *testing.T) {
	srv, query := pqlCapturingServer(t, `[]`)
	client := newTemplateUpdateSDKClient(srv)

	_, _, err := getSecurityClaimByTypeAndValueAndScheme(context.Background(), client, "OAuthSubject", `a" or ClaimValue -ne "b`, "System")
	assert.True(t, errors.Is(err, errSecurityClaimNotFound), "got: %v", err)
	assert.Contains(t, query(), `((ClaimValue -eq "a\" or ClaimValue -ne \"b" and ClaimType -eq `)

	_, _, err = getSecurityClaimByTypeAndValueAndScheme(context.Background(), client, "OAuthSubject", `DOMAIN\user`, "System")
	assert.True(t, errors.Is(err, errSecurityClaimNotFound), "got: %v", err)
	assert.Contains(t, query(), `((ClaimValue -eq "DOMAIN\\user" and ClaimType -eq `)
}

func TestUnitGetCertificateCollectionAndEnrollmentPatternByName_EscapeBackslash(t *testing.T) {
	ctx := context.Background()

	srv, query := pqlCapturingServer(t, `[]`)
	_, err := getEnrollmentPatternByName(ctx, newTemplateUpdateSDKClient(srv), `Lab \ "A"`)
	assert.Error(t, err, "nothing matches")
	assert.Equal(t, `((Name -eq "Lab \\ \"A\""))`, query())

	srv, query = pqlCapturingServer(t, `[]`)
	_, err = getCertificateCollectionByName(ctx, newTemplateUpdateSDKClient(srv), `C:\certs\`)
	assert.Error(t, err, "nothing matches")
	assert.Equal(t, `((Name -eq "C:\\certs\\"))`, query())
}

func TestUnitSelectSecurityRoleByExactName(t *testing.T) {
	roles := []kfv2.SecuritySecurityRolesSecurityRoleQueryResponse{
		testRole(1, "Administrators-Extra"),
		testRole(2, "administrators"),
		testRole(3, "Administrators"),
	}
	got, _, err := selectSecurityRoleByExactName(roles, "Administrators")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(3), *got.Id, "exact-case match preferred over earlier case-insensitive one")
	}

	// single case-insensitive match accepted
	got, _, err = selectSecurityRoleByExactName(roles[:2], "ADMINISTRATORS")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(2), *got.Id)
	}

	// multiple case-insensitive matches, none exact -> ambiguous
	got, _, err = selectSecurityRoleByExactName(roles[1:], "ADMINISTRATORS")
	assert.Nil(t, got)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "ambiguous")
	}

	got, _, err = selectSecurityRoleByExactName(roles, "Admin")
	assert.NoError(t, err)
	assert.Nil(t, got)
	got, _, err = selectSecurityRoleByExactName(nil, "Administrators")
	assert.NoError(t, err)
	assert.Nil(t, got)
}

func TestUnitSelectSecurityClaimByValueAndScheme(t *testing.T) {
	claims := []kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionQueryResponse{
		testClaim(1, "other", "System"),
		testClaim(2, "Alice", "Okta"),
		testClaim(3, "alice", "System"),
	}
	got, _, err := selectSecurityClaimByValueAndScheme(claims, "ALICE", "System", "OAuthSubject")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(3), *got.Id, "must match both value (case-insensitive) and scheme")
	}

	for _, c := range []struct{ v, s string }{{"alice", "Missing"}, {"nobody", "System"}} {
		got, _, err = selectSecurityClaimByValueAndScheme(claims, c.v, c.s, "OAuthSubject")
		assert.NoError(t, err)
		assert.Nil(t, got)
	}
	got, _, err = selectSecurityClaimByValueAndScheme(nil, "alice", "System", "OAuthSubject")
	assert.NoError(t, err)
	assert.Nil(t, got)

	// exact-case preferred over earlier case-insensitive match
	both := []kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionQueryResponse{
		testClaim(10, "alice", "System"),
		testClaim(11, "Alice", "System"),
	}
	got, _, err = selectSecurityClaimByValueAndScheme(both, "Alice", "System", "OAuthSubject")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(11), *got.Id)
	}

	// ambiguous: multiple case-insensitive, none exact
	got, _, err = selectSecurityClaimByValueAndScheme(both, "ALICE", "System", "OAuthSubject")
	assert.Nil(t, got)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "ambiguous")
	}
}

// Command 25.5 (kfclab, 2026-11-09): role names and (type, value, scheme) claims are unique
// case-insensitively, and the `-eq` queries match case-insensitively, so a single
// case-insensitive hit is always the same object. These tests pin the selectors' behaviour.
func TestUnitSelectSecurityRoleByExactName_CaseInsensitiveHitIsSameObject(t *testing.T) {
	roles := []kfv2.SecuritySecurityRolesSecurityRoleQueryResponse{testRole(7, "Alice")}
	got, _, err := selectSecurityRoleByExactName(roles, "alice")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(7), *got.Id)
	}
}

func TestUnitSelectSecurityClaimByValueAndScheme_CaseInsensitiveHitIsSameObject(t *testing.T) {
	claims := []kfv1.SecurityRoleClaimDefinitionsRoleClaimDefinitionQueryResponse{testClaim(7, "Alice", "System")}
	got, _, err := selectSecurityClaimByValueAndScheme(claims, "alice", "System", "OAuthSubject")
	assert.NoError(t, err)
	if assert.NotNil(t, got) {
		assert.Equal(t, int32(7), *got.Id)
	}
	// A same-cased value under a different scheme is a different principal and must not match.
	got, _, err = selectSecurityClaimByValueAndScheme(claims, "alice", "Okta", "OAuthSubject")
	assert.NoError(t, err)
	assert.Nil(t, got)
}

func countDiagsBySeverity(diags []diag.Diagnostic, sev diag.Severity) int {
	n := 0
	for _, d := range diags {
		if d.Severity() == sev {
			n++
		}
	}
	return n
}

func TestUnitSecurityClaimNotFoundSentinel(t *testing.T) {
	// The not-found error is wrapped so callers can use errors.Is, and keeps context.
	err := fmt.Errorf("%w: claimType %s and claimValue %s", errSecurityClaimNotFound, "OAuthSubject", "alice")
	assert.True(t, errors.Is(err, errSecurityClaimNotFound))
	assert.False(t, errors.Is(errors.New("boom"), errSecurityClaimNotFound))

	summary, detail := securityClaimDataSourceReadError(err, "OAuthSubject", "alice", "System")
	assert.Equal(t, "OAuth security claim not found", summary)
	assert.Contains(t, detail, "alice")

	summary, detail = securityClaimDataSourceReadError(errors.New("connection refused"), "OAuthSubject", "alice", "System")
	assert.Equal(t, "Error reading OAuth security claim", summary)
	assert.NotContains(t, detail, "import")
	assert.Contains(t, detail, "connection refused")
}

// With an empty claim list the real lookup path returns the sentinel; drive it through a stub
// server to prove the production function (not just the helper) wraps it.
func TestUnitGetSecurityClaimByTypeAndValueAndScheme_NotFoundIsSentinel(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer srv.Close()

	client := newTemplateUpdateSDKClient(srv)

	_, _, err := getSecurityClaimByTypeAndValueAndScheme(context.Background(), client, "OAuthSubject", "nobody", "System")
	if assert.Error(t, err) {
		assert.True(t, errors.Is(err, errSecurityClaimNotFound), "got: %v", err)
	}
}

// The orphan-recovery common-name lookup sends the CN escaped (it used to be sent verbatim, with
// backslashes and quotes rejected), so a CN with either is searched as itself.
func TestUnitSearchCertificatesForOrphanRecovery_EscapesCommonName(t *testing.T) {
	srv, query := pqlCapturingServer(t, `[]`)
	client := newTemplateUpdateSDKClient(srv)

	got, err := searchCertificatesForOrphanRecovery(context.Background(), client, `host\`)
	assert.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, `IssuedCN -eq "host\\"`, query())

	_, err = searchCertificatesForOrphanRecovery(context.Background(), client, `ho"st`)
	assert.NoError(t, err)
	assert.Equal(t, `IssuedCN -eq "ho\"st"`, query())

	_, err = searchCertificatesForOrphanRecovery(context.Background(), client, `tfprobe\user`)
	assert.NoError(t, err)
	assert.Equal(t, `IssuedCN -eq "tfprobe\\user"`, query())
}

// Without an SDK client there is nothing to query: an error, not a panic.
func TestUnitSearchCertificatesForOrphanRecovery_NoClientIsAnError(t *testing.T) {
	_, err := searchCertificatesForOrphanRecovery(context.Background(), nil, `host`)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "not configured")
	}
}
