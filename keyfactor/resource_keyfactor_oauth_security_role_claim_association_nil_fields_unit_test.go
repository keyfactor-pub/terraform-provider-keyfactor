package keyfactor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests drive the real Create/Read/Delete/ImportState of
// keyfactor_oauth_security_role_claim_association against a mock Command
// server whose responses leave out optional fields. Command omits optional
// fields of a claim (the Provider sub-object on Command 25.5.1 with some
// identity providers, a claim's Description, ...), and the SDK models them as
// pointers / nullable values, so the resource must not dereference them blindly.
//
// The Create path dereferenced the claim fetched from GET /Security/Claims/{id}
// (Provider, ClaimType, ClaimValue, Provider.AuthenticationScheme, Description)
// unchecked. Read/Delete/Create/ImportState dereferenced the role response
// without checking that Command returned a body at all.

const (
	assocNilTestRoleId  int32 = 42
	assocNilTestClaimId int32 = 7

	assocMissingProviderSummary = "OAuth security claim missing provider association"
)

// assocNilMock is a mock Command server for the association tests. The role
// GET returns roleBefore until the PUT lands and roleAfter afterwards, so the
// GET-modify-PUT-verify loop sees its change stick.
type assocNilMock struct {
	t          *testing.T
	claimBody  string
	roleBefore string
	roleAfter  string
	// emptyRoleGet is the 1-based number of the role GET that answers 200 with
	// no body at all (the SDK then hands the caller a nil response and a nil
	// error); 0 means every role GET answers with a body.
	emptyRoleGet int

	mu        sync.Mutex
	roleGets  int
	claimGets int
	putBodies [][]byte
	putDone   bool
}

func (m *assocNilMock) start() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/KeyfactorAPI/Security/Roles/%d", assocNilTestRoleId), func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.roleGets++
		n, done := m.roleGets, m.putDone
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if n == m.emptyRoleGet {
			return
		}
		if done {
			_, _ = w.Write([]byte(m.roleAfter))
			return
		}
		_, _ = w.Write([]byte(m.roleBefore))
	})
	mux.HandleFunc(fmt.Sprintf("/KeyfactorAPI/Security/Claims/%d", assocNilTestClaimId), func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.claimGets++
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(m.claimBody))
	})
	mux.HandleFunc("/KeyfactorAPI/Security/Roles", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			m.t.Errorf("failed reading PUT body: %v", err)
		}
		m.mu.Lock()
		m.putBodies = append(m.putBodies, body)
		m.putDone = true
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(m.roleAfter))
	})
	return httptest.NewTLSServer(mux)
}

func (m *assocNilMock) puts() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.putBodies...)
}

func (m *assocNilMock) roleGetCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.roleGets
}

// assocNilPutClaim is one claim of a captured PUT /Security/Roles body.
type assocNilPutClaim struct {
	ClaimType                    int    `json:"ClaimType"` // the SDK serializes the claim type enum as a number
	ClaimValue                   string `json:"ClaimValue"`
	ProviderAuthenticationScheme string `json:"ProviderAuthenticationScheme"`
	Description                  string `json:"Description"`
}

func assocNilPutClaims(t *testing.T, body []byte) []assocNilPutClaim {
	t.Helper()
	var req struct {
		Claims []assocNilPutClaim `json:"Claims"`
	}
	require.NoError(t, json.Unmarshal(body, &req), "PUT body: %s", string(body))
	return req.Claims
}

// assocNilRoleBody is a role GET response with the given raw JSON claims.
func assocNilRoleBody(claimsJSON string) string {
	return fmt.Sprintf(`{
		"Id": %d,
		"Name": "tf-unit-oauth-role",
		"Description": "Unit test role",
		"EmailAddress": null,
		"Immutable": false,
		"PermissionSetId": "11111111-1111-1111-1111-111111111111",
		"Permissions": ["Certificates:Read"],
		"Claims": [%s]
	}`, assocNilTestRoleId, claimsJSON)
}

// assocNilClaimBody is a /Security/Claims/{id} response; each argument is the
// raw JSON value of the field (use "null" for a null one) or "" to leave the
// field out of the body entirely.
func assocNilClaimBody(description, claimType, claimValue, provider string) string {
	fields := fmt.Sprintf(`"Id": %d`, assocNilTestClaimId)
	for _, f := range []struct{ name, value string }{
		{"Description", description},
		{"ClaimType", claimType},
		{"ClaimValue", claimValue},
		{"Provider", provider},
	} {
		if f.value != "" {
			fields += fmt.Sprintf(`, %q: %s`, f.name, f.value)
		}
	}
	return "{" + fields + "}"
}

const (
	assocNilProviderSystem = `{"Id": "1", "AuthenticationScheme": "System", "DisplayName": "System"}`
	// The role after the claim was added: only its Id matters to the verify GET.
	assocNilAddedClaim = `{"Id": 7, "Description": "d", "ClaimType": "OAuthSubject", "ClaimValue": "v", "Provider": {"Id": "1", "AuthenticationScheme": "System"}}`
)

func assocNilSchemaAndResource(t *testing.T, server *httptest.Server) (tfsdk.Schema, resourceOAuthSecurityRoleClaimAssociation) {
	t.Helper()
	schema, sDiags := resourceOAuthSecurityRoleClaimAssociationType{}.GetSchema(context.Background())
	require.False(t, sDiags.HasError(), "GetSchema returned diagnostics: %+v", sDiags)
	return schema, resourceOAuthSecurityRoleClaimAssociation{p: provider{configured: true, sdkClient: newOAuthRoleClaimAssocMockClient(server)}}
}

func assocNilState(t *testing.T, schema tfsdk.Schema) tfsdk.State {
	t.Helper()
	state := OAuthSecurityRoleClaimAssociation{
		ID:      types.String{Value: fmt.Sprintf("%d/%d", assocNilTestRoleId, assocNilTestClaimId)},
		RoleID:  types.Int64{Value: int64(assocNilTestRoleId)},
		ClaimID: types.Int64{Value: int64(assocNilTestClaimId)},
	}
	stateObj := tfsdk.State{Schema: schema}
	require.False(t, stateObj.Set(context.Background(), &state).HasError(), "test setup: state.Set failed")
	return stateObj
}

// assocNilCreate runs the real Create and fails the test (rather than
// crashing the test binary) if it panics.
func assocNilCreate(t *testing.T, m *assocNilMock) *tfsdk.CreateResourceResponse {
	t.Helper()
	server := m.start()
	defer server.Close()

	ctx := context.Background()
	schema, r := assocNilSchemaAndResource(t, server)

	plan := OAuthSecurityRoleClaimAssociation{
		ID:      types.String{Unknown: true},
		RoleID:  types.Int64{Value: int64(assocNilTestRoleId)},
		ClaimID: types.Int64{Value: int64(assocNilTestClaimId)},
	}
	planObj := tfsdk.Plan{Schema: schema}
	require.False(t, planObj.Set(ctx, &plan).HasError(), "test setup: plan.Set failed")

	resp := &tfsdk.CreateResourceResponse{State: tfsdk.State{Schema: schema}}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				t.Fatalf("Create panicked: %v", rec)
			}
		}()
		r.Create(ctx, tfsdk.CreateResourceRequest{Plan: planObj}, resp)
	}()
	return resp
}

// Create must carry on when the claim Command returned leaves out an optional
// field, sending the empty value the request has for it.
// The behaviour changed in v2.10.0 to fail closed for the four Provider/scheme cases (they keep their names).
func TestUnitOAuthSecurityRoleClaimAssociation_CreateOptionalClaimFieldsMissing(t *testing.T) {
	cases := []struct {
		name       string
		claimBody  string
		wantScheme string
		wantDesc   string
		// failsClosed is the expected missing-scheme cause (oauthClaimNoProvider or oauthClaimNoScheme): Create must
		// stop with an error naming the claim and send no PUT. "" means Create succeeds.
		failsClosed string
	}{
		{
			name:       "complete claim round-trips unchanged",
			claimBody:  assocNilClaimBody(`"a test claim"`, `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem),
			wantScheme: "System",
			wantDesc:   "a test claim",
		},
		{
			name:        "Provider omitted from the body warns and sends an empty scheme",
			claimBody:   assocNilClaimBody(`"a test claim"`, `"OAuthSubject"`, `"test-subject"`, ""),
			failsClosed: oauthClaimNoProvider,
		},
		{
			name:        "Provider null warns and sends an empty scheme",
			claimBody:   assocNilClaimBody(`"a test claim"`, `"OAuthSubject"`, `"test-subject"`, "null"),
			failsClosed: oauthClaimNoProvider,
		},
		{
			name:        "Provider with a null AuthenticationScheme sends an empty scheme",
			claimBody:   assocNilClaimBody(`"a test claim"`, `"OAuthSubject"`, `"test-subject"`, `{"Id": "1", "AuthenticationScheme": null, "DisplayName": "x"}`),
			failsClosed: oauthClaimNoScheme,
		},
		{
			name:        "Provider without an AuthenticationScheme field sends an empty scheme",
			claimBody:   assocNilClaimBody(`"a test claim"`, `"OAuthSubject"`, `"test-subject"`, `{"Id": "1"}`),
			failsClosed: oauthClaimNoScheme,
		},
		{
			name:       "null Description is sent as an empty string",
			claimBody:  assocNilClaimBody("null", `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem),
			wantScheme: "System",
			wantDesc:   "",
		},
		{
			name:       "Description omitted from the body is sent as an empty string",
			claimBody:  assocNilClaimBody("", `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem),
			wantScheme: "System",
			wantDesc:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &assocNilMock{
				t:          t,
				claimBody:  tc.claimBody,
				roleBefore: assocNilRoleBody(""),
				roleAfter:  assocNilRoleBody(assocNilAddedClaim),
			}
			resp := assocNilCreate(t, m)

			var warnings []string
			for _, w := range resp.Diagnostics.Warnings() {
				warnings = append(warnings, w.Summary())
			}
			if tc.failsClosed != "" {
				assertMissingSchemeError(t, resp.Diagnostics, assocNilTestClaimId, "OAuthSubject", "test-subject", tc.failsClosed)
				assert.NotContains(t, warnings, assocMissingProviderSummary, "the claim is no longer sent with a warning")
				assert.Empty(t, m.puts(), "no PUT may be sent")
				assert.True(t, resp.State.Raw.IsNull(), "no state may be saved")
				return
			}

			require.False(t, resp.Diagnostics.HasError(), "Create returned errors: %+v", resp.Diagnostics)

			puts := m.puts()
			require.Len(t, puts, 1, "exactly one PUT is expected")
			claims := assocNilPutClaims(t, puts[0])
			require.Len(t, claims, 1)
			assert.Equal(t, 5, claims[0].ClaimType, "OAuthSubject")
			assert.Equal(t, "test-subject", claims[0].ClaimValue)
			assert.Equal(t, tc.wantScheme, claims[0].ProviderAuthenticationScheme)
			assert.Equal(t, tc.wantDesc, claims[0].Description)
			assert.Empty(t, warnings, "no warning is expected")
		})
	}
}

// A claim without a claim type or claim value cannot be added: the request
// cannot say "none" for either and a blank would add a different claim. Create
// reports which one is missing and sends nothing to the role.
func TestUnitOAuthSecurityRoleClaimAssociation_CreateClaimWithoutTypeOrValueIsAnErrorAndSendsNothing(t *testing.T) {
	cases := []struct {
		name      string
		claimBody string
		field     string
	}{
		{"ClaimType null", assocNilClaimBody(`"d"`, "null", `"test-subject"`, assocNilProviderSystem), "claim type"},
		{"ClaimType omitted", assocNilClaimBody(`"d"`, "", `"test-subject"`, assocNilProviderSystem), "claim type"},
		{"ClaimValue null", assocNilClaimBody(`"d"`, `"OAuthSubject"`, "null", assocNilProviderSystem), "claim value"},
		{"ClaimValue omitted", assocNilClaimBody(`"d"`, `"OAuthSubject"`, "", assocNilProviderSystem), "claim value"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &assocNilMock{
				t:          t,
				claimBody:  tc.claimBody,
				roleBefore: assocNilRoleBody(""),
				roleAfter:  assocNilRoleBody(assocNilAddedClaim),
			}
			resp := assocNilCreate(t, m)

			require.True(t, resp.Diagnostics.HasError(), "Create must report an error for a claim without a %s", tc.field)
			errs := resp.Diagnostics.Errors()
			require.Len(t, errs, 1, "one error is expected, got %+v", errs)
			assert.Equal(t, "OAuth security role claim is incomplete.", errs[0].Summary())
			assert.Contains(t, errs[0].Detail(), fmt.Sprintf("claim ID %d", assocNilTestClaimId), "the error names the claim")
			assert.Contains(t, errs[0].Detail(), tc.field)

			assert.Empty(t, m.puts(), "nothing may be sent to the role")
			assert.Zero(t, m.roleGetCount(), "the role is not even read")
			assert.True(t, resp.State.Raw.IsNull(), "no state may be saved")
		})
	}
}

// Command answers some requests with a 2xx and no body; the SDK then returns a
// nil response and a nil error. Every place that reads the role must report
// that rather than dereference it.
func TestUnitOAuthSecurityRoleClaimAssociation_EmptyRoleResponseDoesNotPanic(t *testing.T) {
	ctx := context.Background()
	completeClaim := assocNilClaimBody(`"d"`, `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem)

	t.Run("Create, initial role GET", func(t *testing.T) {
		m := &assocNilMock{t: t, claimBody: completeClaim, roleBefore: assocNilRoleBody(""), roleAfter: assocNilRoleBody(assocNilAddedClaim), emptyRoleGet: 1}
		resp := assocNilCreate(t, m)
		require.True(t, resp.Diagnostics.HasError(), "an empty role response must be an error")
		assert.Empty(t, m.puts(), "nothing may be sent to the role")
	})

	t.Run("Create, verify role GET", func(t *testing.T) {
		m := &assocNilMock{t: t, claimBody: completeClaim, roleBefore: assocNilRoleBody(""), roleAfter: assocNilRoleBody(assocNilAddedClaim), emptyRoleGet: 2}
		resp := assocNilCreate(t, m)
		require.True(t, resp.Diagnostics.HasError(), "an unverifiable create must be an error")
	})

	t.Run("Read", func(t *testing.T) {
		m := &assocNilMock{t: t, roleBefore: assocNilRoleBody(assocNilAddedClaim), emptyRoleGet: 1}
		server := m.start()
		defer server.Close()
		schema, r := assocNilSchemaAndResource(t, server)
		stateObj := assocNilState(t, schema)

		resp := &tfsdk.ReadResourceResponse{State: stateObj}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					t.Fatalf("Read panicked: %v", rec)
				}
			}()
			r.Read(ctx, tfsdk.ReadResourceRequest{State: stateObj}, resp)
		}()
		require.True(t, resp.Diagnostics.HasError(), "an empty role response must be an error")
		assert.False(t, resp.State.Raw.IsNull(), "the association must stay in state when Command could not be read")
	})

	t.Run("Delete, initial role GET", func(t *testing.T) {
		m := &assocNilMock{t: t, roleBefore: assocNilRoleBody(assocNilAddedClaim), roleAfter: assocNilRoleBody(""), emptyRoleGet: 1}
		resp := assocNilDelete(t, m)
		require.True(t, resp.Diagnostics.HasError(), "an empty role response must be an error")
		assert.Empty(t, m.puts(), "nothing may be sent to the role")
		assert.False(t, resp.State.Raw.IsNull(), "the association must stay in state when the delete could not be done")
	})

	t.Run("Delete, verify role GET", func(t *testing.T) {
		m := &assocNilMock{t: t, roleBefore: assocNilRoleBody(assocNilAddedClaim), roleAfter: assocNilRoleBody(""), emptyRoleGet: 2}
		resp := assocNilDelete(t, m)
		require.True(t, resp.Diagnostics.HasError(), "an unverifiable delete must be an error")
		assert.False(t, resp.State.Raw.IsNull(), "the association must stay in state when the delete could not be verified")
	})

	t.Run("ImportState", func(t *testing.T) {
		m := &assocNilMock{t: t, roleBefore: assocNilRoleBody(assocNilAddedClaim), emptyRoleGet: 1}
		server := m.start()
		defer server.Close()
		schema, r := assocNilSchemaAndResource(t, server)

		resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					t.Fatalf("ImportState panicked: %v", rec)
				}
			}()
			r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: fmt.Sprintf("%d/%d", assocNilTestRoleId, assocNilTestClaimId)}, resp)
		}()
		require.True(t, resp.Diagnostics.HasError(), "an empty role response must be an error")
	})
}

// assocNilDelete runs the real Delete and fails the test if it panics.
func assocNilDelete(t *testing.T, m *assocNilMock) *tfsdk.DeleteResourceResponse {
	t.Helper()
	server := m.start()
	defer server.Close()

	schema, r := assocNilSchemaAndResource(t, server)
	stateObj := assocNilState(t, schema)

	resp := &tfsdk.DeleteResourceResponse{State: stateObj}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				t.Fatalf("Delete panicked: %v", rec)
			}
		}()
		r.Delete(context.Background(), tfsdk.DeleteResourceRequest{State: stateObj}, resp)
	}()
	return resp
}
