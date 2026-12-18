package keyfactor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Regression tests: Command 26.2.2 answers the second of two concurrent writes
// to the same security role with HTTP 409 Conflict,
//
//	{"ErrorCode":"0xA0060000","Message":"Unable to modify 'Security Role' with Id N. The lock could not be acquired"}
//
// The role is not changed by that request, so the write is safe to repeat. The
// four PUT call sites that rewrite a role's contents under reconcileWithRetry
//
//   - keyfactor_oauth_security_role_claim_association Create and Delete (PUT /Security/Roles)
//   - keyfactor_enrollment_pattern_role_binding      Create and Delete (PUT /EnrollmentPatterns/{id},
//     which rewrites the pattern's associated security roles)
//
// retried only a 429 and treated every other status as fatal, so a 409 failed
// the apply or destroy even though a second attempt a moment later succeeds.
// The tests drive each real Create/Delete against a mock Command server.
// ---------------------------------------------------------------------------

const (
	lockConflictMessage   = "Unable to modify 'Security Role' with Id 42. The lock could not be acquired"
	lockConflictErrorCode = "0xA0060000"
	lockConflictBody      = `{"ErrorCode":"` + lockConflictErrorCode + `","Message":"` + lockConflictMessage + `"}`

	// What Command 26.2.2 answers when two enrollment pattern PUTs race: the second one's insert into
	// EnrollmentPatterns policies hits a duplicate primary key (PK_EnrollmentPatternPolicies), the
	// transaction rolls back and Command turns the SqlException into its generic 500.
	serverErrorMessage = "Keyfactor encountered an error processing the request.  Please view the server log for more detail."
	serverErrorCode    = "0x80131904"
	serverErrorBody    = `{"ErrorCode":"` + serverErrorCode + `","Message":"` + serverErrorMessage + `"}`

	conflictTestPatternId   = 5
	conflictTestPatternName = "tf-unit-pattern"
	conflictTestRoleName    = "tf-unit-role"
	conflictTestBootstrap   = "tf-unit-bootstrap-role"
)

// putConflictMock is a mock Command server for one contended object (a security
// role, or an enrollment pattern). A GET of getPath answers `before` until a PUT
// to putPath has been accepted and `after` afterwards, so the
// GET-modify-PUT-verify loop sees its change stick. The first failFirst PUTs are
// answered with failStatus/failBody and change nothing (a negative failFirst
// fails every PUT).
type putConflictMock struct {
	t          *testing.T
	getPath    string
	putPath    string
	static     map[string]string // other GET paths -> 200 body
	before     string
	after      string
	failFirst  int
	failStatus int
	failBody   string

	mu      sync.Mutex
	puts    int
	landed  bool
	getHits int
}

func (m *putConflictMock) start() *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Method == http.MethodPut && r.URL.Path == m.putPath:
			m.puts++
			if m.failFirst < 0 || m.puts <= m.failFirst {
				w.WriteHeader(m.failStatus)
				_, _ = w.Write([]byte(m.failBody))
				return
			}
			m.landed = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(m.after))
		case r.Method == http.MethodGet && r.URL.Path == m.getPath:
			m.getHits++
			w.WriteHeader(http.StatusOK)
			if m.landed {
				_, _ = w.Write([]byte(m.after))
			} else {
				_, _ = w.Write([]byte(m.before))
			}
		case r.Method == http.MethodGet && m.static[r.URL.Path] != "":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(m.static[r.URL.Path]))
		default:
			m.t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func (m *putConflictMock) putCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.puts
}

// useInstantReconcileBackoff makes reconcileWithRetry's race backoff 1ms so a
// retry loop that runs to its attempt limit does not take ~15s of real time.
// It replaces a package variable, so tests that call it must not run in parallel.
func useInstantReconcileBackoff(t *testing.T) {
	t.Helper()
	orig := reconcileBackoffFunc
	reconcileBackoffFunc = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { reconcileBackoffFunc = orig })
}

// conflictScenario is one way the contended PUT can answer.
type conflictScenario struct {
	name       string
	failFirst  int
	failStatus int
	failBody   string
	// wantPuts is the number of PUTs the mock must have received.
	wantPuts int
	// wantSuccess: the operation must complete without an error diagnostic.
	wantSuccess bool
}

func conflictScenarios() []conflictScenario {
	return []conflictScenario{
		{name: "409 then 200 succeeds", failFirst: 1, failStatus: http.StatusConflict, failBody: lockConflictBody, wantPuts: 2, wantSuccess: true},
		{name: "two 409s then 200 succeeds", failFirst: 2, failStatus: http.StatusConflict, failBody: lockConflictBody, wantPuts: 3, wantSuccess: true},
		{name: "409 forever is bounded and surfaces Command's message", failFirst: -1, failStatus: http.StatusConflict, failBody: lockConflictBody, wantPuts: reconcileMaxAttempts, wantSuccess: false},
		// A 4xx other than 409/429 is a definitive answer about the request and must still fail at once.
		{name: "400 is not retried", failFirst: -1, failStatus: http.StatusBadRequest, failBody: `{"ErrorCode":"0xA0110001","Message":"bad request"}`, wantPuts: 1, wantSuccess: false},
	}
}

// serverErrorScenarios are the extra cases for the enrollment pattern PUT, where Command 26.2.2 answers a
// concurrent write with a 500 that rolled back and changed nothing (see serverErrorBody).
func serverErrorScenarios() []conflictScenario {
	return []conflictScenario{
		{name: "500 then 200 succeeds", failFirst: 1, failStatus: http.StatusInternalServerError, failBody: serverErrorBody, wantPuts: 2, wantSuccess: true},
		{name: "500 forever is bounded and surfaces Command's message", failFirst: -1, failStatus: http.StatusInternalServerError, failBody: serverErrorBody, wantPuts: reconcileMaxAttempts, wantSuccess: false},
	}
}

// assertCommandConflictDiagnostics checks the error diagnostics against the
// scenario: none on success; for a 409 that never clears, one error that names
// the attempt bound, says the writes collided, and carries Command's own message
// and error code; for a 400, one error that carries Command's message and does
// not call it contention.
func assertCommandConflictDiagnostics(t *testing.T, sc conflictScenario, errs []diag.Diagnostic, wantSummaryContains string) {
	t.Helper()
	if sc.wantSuccess {
		assert.Empty(t, errs, "no error diagnostic expected")
		return
	}
	require.Len(t, errs, 1, "exactly one error diagnostic expected, got %v", errs)
	summary, detail := errs[0].Summary(), errs[0].Detail()
	switch sc.failStatus {
	case http.StatusConflict:
		assert.Contains(t, summary, "(concurrent write contention)")
		assert.Contains(t, detail, fmt.Sprintf("(%d attempts)", reconcileMaxAttempts))
		assert.Contains(t, detail, "409", "the status must be named")
		assert.Contains(t, detail, lockConflictMessage, "Command's own message must be surfaced")
		assert.Contains(t, detail, lockConflictErrorCode, "Command's error code must be surfaced")
		assert.Contains(t, summary, wantSummaryContains)
	case http.StatusInternalServerError:
		assert.Contains(t, summary, wantSummaryContains)
		assert.Contains(t, detail, fmt.Sprintf("(%d attempts)", reconcileMaxAttempts))
		assert.Contains(t, detail, "500", "the status must be named")
		assert.Contains(t, detail, serverErrorMessage, "Command's own message must be surfaced")
		assert.Contains(t, detail, serverErrorCode, "Command's error code must be surfaced")
	default:
		assert.Contains(t, detail, "bad request", "Command's own message must be surfaced")
		assert.NotContains(t, summary+detail, "contention", "a 400 is not write contention")
	}
}

// -- keyfactor_oauth_security_role_claim_association ---------------------------------

func newOAuthConflictMock(t *testing.T, sc conflictScenario, deleting bool) *putConflictMock {
	t.Helper()
	completeClaim := assocNilClaimBody(`"d"`, `"OAuthSubject"`, `"test-subject"`, assocNilProviderSystem)
	without, with := assocNilRoleBody(""), assocNilRoleBody(assocNilAddedClaim)
	before, after := without, with
	if deleting {
		before, after = with, without
	}
	return &putConflictMock{
		t:          t,
		getPath:    fmt.Sprintf("/KeyfactorAPI/Security/Roles/%d", assocNilTestRoleId),
		putPath:    "/KeyfactorAPI/Security/Roles",
		static:     map[string]string{fmt.Sprintf("/KeyfactorAPI/Security/Claims/%d", assocNilTestClaimId): completeClaim},
		before:     before,
		after:      after,
		failFirst:  sc.failFirst,
		failStatus: sc.failStatus,
		failBody:   sc.failBody,
	}
}

func TestUnitOAuthSecurityRoleClaimAssociation_CreateRetriesLockConflict(t *testing.T) {
	useInstantReconcileBackoff(t)
	for _, sc := range conflictScenarios() {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			m := newOAuthConflictMock(t, sc, false)
			server := m.start()
			defer server.Close()
			schema, r := assocNilSchemaAndResource(t, server)

			plan := OAuthSecurityRoleClaimAssociation{
				ID:      types.String{Unknown: true},
				RoleID:  types.Int64{Value: int64(assocNilTestRoleId)},
				ClaimID: types.Int64{Value: int64(assocNilTestClaimId)},
			}
			planObj := tfsdk.Plan{Schema: schema}
			require.False(t, planObj.Set(context.Background(), &plan).HasError(), "test setup: plan.Set failed")
			resp := &tfsdk.CreateResourceResponse{State: tfsdk.State{Schema: schema}}
			r.Create(context.Background(), tfsdk.CreateResourceRequest{Plan: planObj}, resp)

			assert.Equal(t, sc.wantPuts, m.putCount(), "PUT count")
			assertCommandConflictDiagnostics(t, sc, resp.Diagnostics.Errors(), "creating security role claim association")
			if sc.wantSuccess {
				assert.False(t, resp.State.Raw.IsNull(), "state must be saved on success")
			} else {
				assert.True(t, resp.State.Raw.IsNull(), "no state may be saved on failure")
			}
		})
	}
}

func TestUnitOAuthSecurityRoleClaimAssociation_DeleteRetriesLockConflict(t *testing.T) {
	useInstantReconcileBackoff(t)
	for _, sc := range conflictScenarios() {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			m := newOAuthConflictMock(t, sc, true)
			server := m.start()
			defer server.Close()
			schema, r := assocNilSchemaAndResource(t, server)
			stateObj := assocNilState(t, schema)

			resp := &tfsdk.DeleteResourceResponse{State: stateObj}
			r.Delete(context.Background(), tfsdk.DeleteResourceRequest{State: stateObj}, resp)

			assert.Equal(t, sc.wantPuts, m.putCount(), "PUT count")
			assertCommandConflictDiagnostics(t, sc, resp.Diagnostics.Errors(), "deleting security role claim association")
			if sc.wantSuccess {
				assert.True(t, resp.State.Raw.IsNull(), "the resource must be removed from state on success")
			} else {
				assert.False(t, resp.State.Raw.IsNull(), "the association must stay in state when the delete failed")
			}
		})
	}
}

// -- keyfactor_enrollment_pattern_role_binding ---------------------------------

func conflictPatternBody(roles ...string) string {
	items := make([]string, 0, len(roles))
	for i, r := range roles {
		items = append(items, fmt.Sprintf(`{"Id": %d, "Name": %q}`, i+1, r))
	}
	return fmt.Sprintf(`{"Id": %d, "Name": %q, "AssociatedRoles": [%s]}`, conflictTestPatternId, conflictTestPatternName, strings.Join(items, ","))
}

func newPatternConflictMock(t *testing.T, sc conflictScenario, deleting bool) *putConflictMock {
	t.Helper()
	without := conflictPatternBody(conflictTestBootstrap)
	with := conflictPatternBody(conflictTestBootstrap, conflictTestRoleName)
	before, after := without, with
	if deleting {
		before, after = with, without
	}
	byId := fmt.Sprintf("/KeyfactorAPI/EnrollmentPatterns/%d", conflictTestPatternId)
	return &putConflictMock{
		t:          t,
		getPath:    byId,
		putPath:    byId,
		static:     map[string]string{"/KeyfactorAPI/EnrollmentPatterns": "[" + before + "]"},
		before:     before,
		after:      after,
		failFirst:  sc.failFirst,
		failStatus: sc.failStatus,
		failBody:   sc.failBody,
	}
}

func patternBindingResource(t *testing.T, server *httptest.Server) (tfsdk.Schema, resourceEnrollmentPatternRoleBinding) {
	t.Helper()
	schema, sDiags := resourceEnrollmentPatternRoleBindingType{}.GetSchema(context.Background())
	require.False(t, sDiags.HasError(), "GetSchema returned diagnostics: %+v", sDiags)
	return schema, resourceEnrollmentPatternRoleBinding{p: provider{configured: true, sdkClient: newOAuthRoleClaimAssocMockClient(server)}}
}

func patternBindingModel(id types.String) EnrollmentPatternRoleBinding {
	return EnrollmentPatternRoleBinding{
		ID:                    id,
		EnrollmentPatternName: types.String{Value: conflictTestPatternName},
		RoleName:              types.String{Value: conflictTestRoleName},
	}
}

func TestUnitEnrollmentPatternRoleBinding_CreateRetriesLockConflict(t *testing.T) {
	useInstantReconcileBackoff(t)
	for _, sc := range append(conflictScenarios(), serverErrorScenarios()...) {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			m := newPatternConflictMock(t, sc, false)
			server := m.start()
			defer server.Close()
			schema, r := patternBindingResource(t, server)

			plan := patternBindingModel(types.String{Unknown: true})
			planObj := tfsdk.Plan{Schema: schema}
			require.False(t, planObj.Set(context.Background(), &plan).HasError(), "test setup: plan.Set failed")
			resp := &tfsdk.CreateResourceResponse{State: tfsdk.State{Schema: schema}}
			r.Create(context.Background(), tfsdk.CreateResourceRequest{Plan: planObj}, resp)

			assert.Equal(t, sc.wantPuts, m.putCount(), "PUT count")
			assertCommandConflictDiagnostics(t, sc, resp.Diagnostics.Errors(), "creating enrollment pattern role binding")
			if sc.wantSuccess {
				assert.False(t, resp.State.Raw.IsNull(), "state must be saved on success")
			} else {
				assert.True(t, resp.State.Raw.IsNull(), "no state may be saved on failure")
			}
		})
	}
}

func TestUnitEnrollmentPatternRoleBinding_DeleteRetriesLockConflict(t *testing.T) {
	useInstantReconcileBackoff(t)
	for _, sc := range append(conflictScenarios(), serverErrorScenarios()...) {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			m := newPatternConflictMock(t, sc, true)
			server := m.start()
			defer server.Close()
			schema, r := patternBindingResource(t, server)

			model := patternBindingModel(types.String{Value: conflictTestPatternName + "//" + conflictTestRoleName})
			stateObj := tfsdk.State{Schema: schema}
			require.False(t, stateObj.Set(context.Background(), &model).HasError(), "test setup: state.Set failed")

			resp := &tfsdk.DeleteResourceResponse{State: stateObj}
			r.Delete(context.Background(), tfsdk.DeleteResourceRequest{State: stateObj}, resp)

			assert.Equal(t, sc.wantPuts, m.putCount(), "PUT count")
			// This Delete does not call State.RemoveResource itself: the framework drops the resource from state
			// when Delete returns without an error diagnostic and keeps it when it returns one, so the
			// diagnostics are the whole outcome here.
			assertCommandConflictDiagnostics(t, sc, resp.Diagnostics.Errors(), "deleting enrollment pattern role binding")
		})
	}
}
