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

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Regression tests: keyfactor_enrollment_pattern_role_binding Read and Delete
// treated an HTTP 404 as proof that the enrollment pattern was gone.
//
// The by-name lookup hits the LIST endpoint (GET /EnrollmentPatterns?QueryString=),
// which answers a missing name with 200 and an empty list. A 404 from it therefore
// never comes from Command saying the pattern is gone (a proxy or a wrong API path
// answers that way), yet its error text ("404 Not Found") satisfied isNotFoundError,
// so Read dropped the binding from state and Delete reported success without
// removing the role. Delete also finished on a 404 from the by-ID GET, PUT and
// verify GET, whose Command not-found body has never been recorded.
//
// Now only an empty list (or a list without the name) means "gone"; every other
// failure, every by-ID 404 included, is an error diagnostic with state kept.
//
// The 404 bodies below are explicit test fakes (a proxy-style HTML page and a
// generic JSON body), not recorded Command responses.
// ---------------------------------------------------------------------------

const (
	stubProxy404Body = `<html><body><h1>404 - File or directory not found.</h1></body></html>`
	stubJSON404Body  = `{"Message":"The requested resource was not found."}`
)

type stubAnswer struct {
	status int
	body   string
}

// patternBindingStub is a mock Command server for one enrollment pattern. The list
// endpoint always gives listAnswer; by-ID GETs consume getAnswers in order (the last
// one repeats); PUTs give putAnswer.
type patternBindingStub struct {
	t          *testing.T
	listAnswer stubAnswer
	getAnswers []stubAnswer
	putAnswer  stubAnswer

	mu   sync.Mutex
	gets int
	puts int
}

func (s *patternBindingStub) start() *httptest.Server {
	byId := fmt.Sprintf("/KeyfactorAPI/EnrollmentPatterns/%d", conflictTestPatternId)
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var a stubAnswer
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/KeyfactorAPI/EnrollmentPatterns":
			a = s.listAnswer
		case r.Method == http.MethodGet && r.URL.Path == byId:
			if len(s.getAnswers) == 0 {
				s.t.Errorf("unexpected by-ID GET %s", r.URL.RequestURI())
				w.WriteHeader(http.StatusTeapot)
				return
			}
			i := s.gets
			if i >= len(s.getAnswers) {
				i = len(s.getAnswers) - 1
			}
			s.gets++
			a = s.getAnswers[i]
		case r.Method == http.MethodPut && r.URL.Path == byId:
			s.puts++
			a = s.putAnswer
		default:
			s.t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if strings.HasPrefix(a.body, "<") {
			w.Header().Set("Content-Type", "text/html")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
}

func (s *patternBindingStub) counts() (gets, puts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets, s.puts
}

func patternListBody(patterns ...string) string {
	return "[" + strings.Join(patterns, ",") + "]"
}

func patternNamedBody(name string) string {
	return fmt.Sprintf(`{"Id": 99, "Name": %q, "AssociatedRoles": [{"Id": 1, "Name": %q}]}`, name, conflictTestRoleName)
}

func patternBindingState(t *testing.T, schema tfsdk.Schema) tfsdk.State {
	t.Helper()
	model := patternBindingModel(types.String{Value: conflictTestPatternName + "//" + conflictTestRoleName})
	stateObj := tfsdk.State{Schema: schema}
	require.False(t, stateObj.Set(context.Background(), &model).HasError(), "test setup: state.Set failed")
	return stateObj
}

func TestUnitEnrollmentPatternRoleBinding_ReadOnlyListMissDropsState(t *testing.T) {
	withRole := conflictPatternBody(conflictTestBootstrap, conflictTestRoleName)
	cases := []struct {
		name        string
		list        stubAnswer
		wantRemoved bool
		wantError   string // substring of the error summary; "" = no error
	}{
		{name: "empty list drops the binding", list: stubAnswer{200, "[]"}, wantRemoved: true},
		{name: "list without the name drops the binding", list: stubAnswer{200, patternListBody(patternNamedBody("some-other-pattern"))}, wantRemoved: true},
		{name: "proxy 404 from the list keeps state", list: stubAnswer{404, stubProxy404Body}, wantError: "Error reading enrollment pattern."},
		{name: "JSON 404 from the list keeps state", list: stubAnswer{404, stubJSON404Body}, wantError: "Error reading enrollment pattern."},
		{name: "500 from the list keeps state", list: stubAnswer{500, `{"Message":"boom"}`}, wantError: "Error reading enrollment pattern."},
		{name: "ambiguous name keeps state", list: stubAnswer{200, patternListBody(withRole, withRole)}, wantError: "Error reading enrollment pattern."},
		{name: "pattern with the role keeps state", list: stubAnswer{200, patternListBody(withRole)}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			stub := &patternBindingStub{t: t, listAnswer: tc.list}
			server := stub.start()
			defer server.Close()
			schema, r := patternBindingResource(t, server)
			stateObj := patternBindingState(t, schema)

			resp := &tfsdk.ReadResourceResponse{State: stateObj}
			r.Read(context.Background(), tfsdk.ReadResourceRequest{State: stateObj}, resp)

			assert.Equal(t, tc.wantRemoved, resp.State.Raw.IsNull(), "binding removed from state")
			if tc.wantError == "" {
				assert.False(t, resp.Diagnostics.HasError(), "unexpected diagnostics: %+v", resp.Diagnostics)
				return
			}
			require.True(t, resp.Diagnostics.HasError(), "want an error diagnostic")
			assert.Equal(t, tc.wantError, resp.Diagnostics.Errors()[0].Summary())
		})
	}
}

func TestUnitEnrollmentPatternRoleBinding_DeleteOnlyListMissFinishes(t *testing.T) {
	useInstantReconcileBackoff(t)
	withRole := conflictPatternBody(conflictTestBootstrap, conflictTestRoleName)
	without := conflictPatternBody(conflictTestBootstrap)
	const by404 = "Enrollment pattern answered 404 during role removal."
	cases := []struct {
		name      string
		list      stubAnswer
		gets      []stubAnswer
		put       stubAnswer
		wantGets  int
		wantPuts  int
		wantError string // error summary; "" = no error
	}{
		{name: "empty list finishes without a write", list: stubAnswer{200, "[]"}},
		{name: "list without the name finishes without a write", list: stubAnswer{200, patternListBody(patternNamedBody("some-other-pattern"))}},
		{name: "proxy 404 from the list fails", list: stubAnswer{404, stubProxy404Body}, wantError: "Error resolving enrollment pattern during delete."},
		{name: "JSON 404 from the list fails", list: stubAnswer{404, stubJSON404Body}, wantError: "Error resolving enrollment pattern during delete."},
		{
			name: "404 from the by-ID GET fails without a write", list: stubAnswer{200, patternListBody(withRole)},
			gets: []stubAnswer{{404, stubJSON404Body}}, wantGets: 1, wantError: by404,
		},
		{
			name: "404 from the PUT fails", list: stubAnswer{200, patternListBody(withRole)},
			gets: []stubAnswer{{200, withRole}}, put: stubAnswer{404, stubProxy404Body}, wantGets: 1, wantPuts: 1, wantError: by404,
		},
		{
			name: "404 from the verify GET fails", list: stubAnswer{200, patternListBody(withRole)},
			gets: []stubAnswer{{200, withRole}, {404, stubJSON404Body}}, put: stubAnswer{200, without}, wantGets: 2, wantPuts: 1, wantError: by404,
		},
		{
			name: "role removed and verified", list: stubAnswer{200, patternListBody(withRole)},
			gets: []stubAnswer{{200, withRole}, {200, without}}, put: stubAnswer{200, without}, wantGets: 2, wantPuts: 1,
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			stub := &patternBindingStub{t: t, listAnswer: tc.list, getAnswers: tc.gets, putAnswer: tc.put}
			server := stub.start()
			defer server.Close()
			schema, r := patternBindingResource(t, server)
			stateObj := patternBindingState(t, schema)

			resp := &tfsdk.DeleteResourceResponse{State: stateObj}
			r.Delete(context.Background(), tfsdk.DeleteResourceRequest{State: stateObj}, resp)

			gets, puts := stub.counts()
			assert.Equal(t, tc.wantGets, gets, "by-ID GET count")
			assert.Equal(t, tc.wantPuts, puts, "PUT count")
			// Delete never calls RemoveResource itself: the framework keeps the resource in
			// state exactly when Delete returns an error diagnostic.
			if tc.wantError == "" {
				assert.False(t, resp.Diagnostics.HasError(), "unexpected diagnostics: %+v", resp.Diagnostics)
				return
			}
			require.True(t, resp.Diagnostics.HasError(), "want an error diagnostic (state kept)")
			errs := resp.Diagnostics.Errors()
			require.Len(t, errs, 1, "want exactly one error diagnostic: %+v", errs)
			assert.Equal(t, tc.wantError, errs[0].Summary())
			if tc.wantError == by404 {
				assert.Contains(t, errs[0].Detail(), "kept in the state")
				assert.Contains(t, errs[0].Detail(), conflictTestRoleName)
			}
		})
	}
}

func TestUnitLookupEnrollmentPatternForBinding_NotListedSentinel(t *testing.T) {
	withRole := conflictPatternBody(conflictTestBootstrap, conflictTestRoleName)
	cases := []struct {
		name         string
		list         stubAnswer
		wantSentinel bool
		wantFound    bool
	}{
		{name: "empty list", list: stubAnswer{200, "[]"}, wantSentinel: true},
		{name: "other names only", list: stubAnswer{200, patternListBody(patternNamedBody("x-" + conflictTestPatternName))}, wantSentinel: true},
		{name: "case-insensitive hit is found", list: stubAnswer{200, patternListBody(patternNamedBody(strings.ToUpper(conflictTestPatternName)))}, wantFound: true},
		{name: "exact hit is found", list: stubAnswer{200, patternListBody(withRole)}, wantFound: true},
		{name: "proxy 404 is not the sentinel", list: stubAnswer{404, stubProxy404Body}},
		{name: "JSON 404 is not the sentinel", list: stubAnswer{404, stubJSON404Body}},
		{name: "ambiguous name is not the sentinel", list: stubAnswer{200, patternListBody(withRole, withRole)}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			stub := &patternBindingStub{t: t, listAnswer: tc.list}
			server := stub.start()
			defer server.Close()

			got, err := lookupEnrollmentPatternForBinding(context.Background(), newOAuthRoleClaimAssocMockClient(server), conflictTestPatternName)
			if tc.wantFound {
				require.NoError(t, err)
				require.NotNil(t, got)
				return
			}
			require.Error(t, err)
			assert.Nil(t, got)
			assert.Equal(t, tc.wantSentinel, errors.Is(err, errEnrollmentPatternNotListed), "errors.Is(%q, errEnrollmentPatternNotListed)", err)
		})
	}
}
