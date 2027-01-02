package keyfactor

// Regression tests: keyfactor_certificate_authority and a 2xx response with an empty body.
//
// The SDK's decode() returns (nil, httpResp, nil) for any 2xx response whose body is empty, so an Execute() call
// can succeed with a nil response. Before the fix the CA resource checked only the error: Create, Read, Update and
// ImportState passed the nil response to caResponseToState (a nil dereference); Update passed a nil pre-update read
// to preserveUnmanagedSchedules, which returned early, and the PUT that followed cleared every schedule the
// configuration does not manage; and Delete's task-scheduler fallback cleared the schedules after a nil read and
// dereferenced it when the retried delete was refused.
//
// Every entry point must now return an error diagnostic and stop: no panic, and no PUT after an empty read.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emptyBodyCA wraps fakeCommandCA: a request whose method is switched to empty gets a 200 with no body (logged
// in the fake's event log as "<METHOD>(empty)"), every other request goes to the fake.
type emptyBodyCA struct {
	*fakeCommandCA
	mu    sync.Mutex
	empty map[string]bool
}

func newEmptyBodyCA(t *testing.T) *emptyBodyCA {
	t.Helper()
	e := &emptyBodyCA{fakeCommandCA: newFakeCommandCA(t), empty: map[string]bool{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		blank := e.empty[r.Method]
		e.mu.Unlock()
		if !blank {
			e.fakeCommandCA.handle(w, r)
			return
		}
		e.fakeCommandCA.mu.Lock()
		e.fakeCommandCA.events = append(e.fakeCommandCA.events, r.Method+"(empty)")
		e.fakeCommandCA.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	e.fakeCommandCA.srv = srv
	return e
}

// answerEmpty makes every later request with one of methods get an empty 200.
func (e *emptyBodyCA) answerEmpty(methods ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, m := range methods {
		e.empty[m] = true
	}
}

// requireNoCAPanic runs fn and fails the test, instead of crashing it, if fn panics.
func requireNoCAPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s panicked on an empty-body 200 response: %v", what, r)
		}
	}()
	fn()
}

// requireEmptyBodyError fails unless diags hold the error nilAPIResponseDiagnostics builds.
func requireEmptyBodyError(t *testing.T, diags []*tfprotov6.Diagnostic) {
	t.Helper()
	errs := caDiagText(diags, tfprotov6.DiagnosticSeverityError)
	require.NotEmpty(t, errs, "an empty-body 200 response must be reported as an error")
	assert.Contains(t, errs, "empty body")
}

// countPrefix counts the events that start with prefix.
func countPrefix(events []string, prefix string) int {
	n := 0
	for _, e := range events {
		if strings.HasPrefix(e, prefix) {
			n++
		}
	}
	return n
}

func TestUnitCACreateStopsOnAnEmptyResponse(t *testing.T) {
	fake := newEmptyBodyCA(t)
	h := newCAProtocol(t, fake.fakeCommandCA)
	fake.answerEmpty(http.MethodPost)
	cfg := h.config(minimalCAConfig(5))
	planned := h.plan(h.null(), cfg)

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "Create", func() { _, diags = h.apply(h.null(), planned, cfg) })

	requireEmptyBodyError(t, diags)
	assert.Equal(t, []string{"POST(empty)"}, fake.eventLog())
}

func TestUnitCAReadStopsOnAnEmptyResponse(t *testing.T) {
	fake := newEmptyBodyCA(t)
	h := newCAProtocol(t, fake.fakeCommandCA)
	prior := h.managed("7")
	fake.answerEmpty(http.MethodGet)

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "Read", func() { _, diags = h.read(prior) })

	requireEmptyBodyError(t, diags)
}

func TestUnitCAImportStopsOnAnEmptyResponse(t *testing.T) {
	fake := newEmptyBodyCA(t)
	h := newCAProtocol(t, fake.fakeCommandCA)
	fake.answerEmpty(http.MethodGet)

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "ImportState", func() { _, diags = h.importState("7") })

	requireEmptyBodyError(t, diags)
}

// The pre-update read is what carries a schedule the configuration does not manage into the PUT. An empty read
// must stop the update like a failed one does, not fall through to a PUT that clears that schedule.
func TestUnitCAUpdateSendsNoPutAfterAnEmptyPreUpdateRead(t *testing.T) {
	fake := newEmptyBodyCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get) // Daily: only the live read can carry it into the PUT
	h := newCAProtocol(t, fake.fakeCommandCA)
	prior := h.managed("7")
	cfg := h.config(minimalCAConfig(5))
	planned := h.plan(prior, cfg)
	fake.answerEmpty(http.MethodGet)
	before := len(fake.eventLog())

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "Update", func() { _, diags = h.apply(prior, planned, cfg) })

	requireEmptyBodyError(t, diags)
	assert.Equal(t, []string{"GET(empty)"}, fake.eventLog()[before:], "no PUT may follow an empty pre-update read")
	assert.Empty(t, fake.putBodies())
	requireHeld(t, fake.fakeCommandCA, "FullScan", caScheduleShapes[0].put)
}

func TestUnitCAUpdateStopsOnAnEmptyPutResponse(t *testing.T) {
	fake := newEmptyBodyCA(t)
	h := newCAProtocol(t, fake.fakeCommandCA)
	prior := h.managed("7")
	cfg := h.config(minimalCAConfig(5))
	planned := h.plan(prior, cfg)
	fake.answerEmpty(http.MethodPut)
	before := len(fake.eventLog())

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "Update", func() { _, diags = h.apply(prior, planned, cfg) })

	requireEmptyBodyError(t, diags)
	assert.Equal(t, []string{"GET", "PUT(empty)"}, fake.eventLog()[before:])
}

// Delete's task-scheduler fallback records the schedules before clearing them so that it can restore them if
// the retried delete is refused. An empty record must stop it before the clear, like a failed read does.
func TestUnitCADeleteFallbackStopsOnAnEmptyScheduleRead(t *testing.T) {
	fake := newEmptyBodyCA(t)
	fake.hold("FullScan", caScheduleShapes[0].get)
	h := newCAProtocol(t, fake.fakeCommandCA)
	prior := h.managed("7")
	fake.queueDeletes(
		caDeleteReply{status: 400, body: taskSchedulerRefusal},
		caDeleteReply{status: 400, body: taskSchedulerRefusal},
	)
	fake.answerEmpty(http.MethodGet)
	before := len(fake.eventLog())

	var diags []*tfprotov6.Diagnostic
	requireNoCAPanic(t, "Delete", func() { diags = h.destroy(prior) })

	requireEmptyBodyError(t, diags)
	events := fake.eventLog()[before:]
	assert.Equal(t, []string{"DELETE", "GET(empty)"}, events)
	assert.Zero(t, countPrefix(events, "PUT"), "the schedules must not be cleared when they could not be recorded")
	requireHeld(t, fake.fakeCommandCA, "FullScan", caScheduleShapes[0].put)
}
