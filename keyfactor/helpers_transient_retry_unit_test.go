package keyfactor

// Tests for the bounded retry of a Command DELETE that fails with a server error (a 500, or a SQL deadlock).
//
// Evidence: `terraform destroy` of 7 keyfactor_application resources against Command 25.5.1 failed on one of
// them every time (a different one each run) with
//
//	Could not delete application 1055 from Keyfactor Command: Keyfactor encountered an error processing the
//	request.  Please view the server log for more detail.
//
// and Command's log said "Transaction (Process ID 103) was deadlocked on lock resources with another process
// and has been chosen as the deadlock victim. Rerun the transaction." The tests below drive the real go client
// against a mock server that answers the way Command does, and the resources' Delete methods end to end.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Command's generic 500 body. The text, including the double space, is what the lab returned.
const commandGenericServerError = "Keyfactor encountered an error processing the request.  " +
	"Please view the server log for more detail."

// Command's SQL Server deadlock message, as it appeared in the server log.
const commandDeadlockMessage = "Transaction (Process ID 103) was deadlocked on lock resources with another " +
	"process and has been chosen as the deadlock victim. Rerun the transaction."

// fakeStatusError (helpers_timeout_shaped_unit_test.go) stands in for the go client's typed HTTPError.

// instantBackoff makes every wait 1ms, and records the retry numbers it was asked for.
func instantBackoff(retries *[]int) func(int) time.Duration {
	return func(retry int) time.Duration {
		if retries != nil {
			*retries = append(*retries, retry)
		}
		return time.Millisecond
	}
}

// useInstantTransientBackoff replaces the package backoff for the test, so a resource's Delete does not sleep.
func useInstantTransientBackoff(t *testing.T) {
	t.Helper()
	orig := transientRetryBackoff
	transientRetryBackoff = instantBackoff(nil)
	t.Cleanup(func() { transientRetryBackoff = orig })
}

// ---------------------------------------------------------------------------
// Classification
// ---------------------------------------------------------------------------

func TestUnitIsTransientServerError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"command generic 500 text", errors.New(commandGenericServerError), true},
		{"generic text, different case", errors.New("KEYFACTOR ENCOUNTERED AN ERROR PROCESSING THE REQUEST"), true},
		{"deadlock victim text", errors.New(commandDeadlockMessage), true},
		{"deadlock named in a longer message", errors.New("The operation failed: deadlock detected, rerun"), true},
		{
			"go client text for a 500 with a non-JSON body",
			errors.New("500 - Unknown error connecting to Keyfactor KeyfactorAPI/Applications/1055, please check your connection."),
			true,
		},
		{
			"go client text for a 502 with a non-JSON body",
			errors.New("502 - Unknown error connecting to Keyfactor KeyfactorAPI/Applications/1055, please check your connection."),
			true,
		},
		{"proxy status line", errors.New("<html><h1>503 Service Unavailable</h1></html>"), true},
		{
			"go client text for a 400 with a non-JSON body",
			errors.New("400 - Unknown error connecting to Keyfactor KeyfactorAPI/Applications/1500, please check your connection."),
			false,
		},
		{
			"5xx digits only inside the endpoint",
			errors.New("404 - Unknown error connecting to Keyfactor KeyfactorAPI/Applications/1500, please check your connection."),
			false,
		},
		{"validation message", errors.New("Application name is required."), false},
		{"permission message", errors.New("The caller does not have permission to delete the application."), false},
		{"context cancelled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"typed 500", &fakeStatusError{500, "boom"}, true},
		{"typed 503", &fakeStatusError{503, "unavailable"}, true},
		{"typed 400", &fakeStatusError{400, "bad request"}, false},
		{"typed 404", &fakeStatusError{404, "not found"}, false},
		{"typed 429", &fakeStatusError{429, "slow down"}, false},
		{"typed 4xx wins over deadlock text", &fakeStatusError{409, commandDeadlockMessage}, false},
		{"typed 500 wrapped", fmt.Errorf("delete failed: %w", &fakeStatusError{500, "boom"}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isTransientServerError(tc.err))
		})
	}
}

func TestUnitIsDeleteTargetGone(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"typed 404", &fakeStatusError{404, "whatever the body said"}, true},
		{"typed 500 that mentions not found", &fakeStatusError{500, "not found"}, false},
		{"typed 400", &fakeStatusError{400, "bad request"}, false},
		{"command wording for a missing object", errors.New("Unable to find 'Application' with Id '1055'"), true},
		{"does not exist wording", errors.New("Application with id '1055' does not exist"), true},
		{"generic 500 text", errors.New(commandGenericServerError), false},
		{
			"go client fallback is never a confirmed not-found",
			errors.New("404 - Unknown error connecting to Keyfactor KeyfactorAPI/Applications/1055, please check your connection."),
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isDeleteTargetGone(tc.err))
		})
	}
}

// The default backoff doubles from 2s, caps at 16s, keeps half of the delay fixed, and so waits at most 30s over
// the four retries of the default five attempts.
func TestUnitDefaultTransientRetryBackoffIsBoundedAndJittered(t *testing.T) {
	require.Equal(t, 5, transientRetryMaxAttempts)

	var worstCase time.Duration
	for retry := 1; retry <= transientRetryMaxAttempts-1; retry++ {
		full := transientRetryBaseDelay << uint(retry-1)
		if full > transientRetryMaxDelay {
			full = transientRetryMaxDelay
		}
		worstCase += full
		seen := map[time.Duration]bool{}
		for i := 0; i < 50; i++ {
			d := defaultTransientRetryBackoff(retry)
			assert.GreaterOrEqual(t, d, full/2, "retry %d keeps half of the delay fixed", retry)
			assert.LessOrEqual(t, d, full, "retry %d never waits more than the delay", retry)
			seen[d] = true
		}
		assert.Greater(t, len(seen), 1, "retry %d must be jittered", retry)
	}
	assert.Equal(t, 30*time.Second, worstCase, "the four retries wait 30s at most")

	// Past the cap, and for a nonsense retry number, the delay stays inside the cap.
	assert.LessOrEqual(t, defaultTransientRetryBackoff(20), transientRetryMaxDelay)
	assert.GreaterOrEqual(t, defaultTransientRetryBackoff(0), transientRetryBaseDelay/2)
	assert.LessOrEqual(t, defaultTransientRetryBackoff(0), transientRetryBaseDelay)
}

// ---------------------------------------------------------------------------
// The retry loop, with a fake delete
// ---------------------------------------------------------------------------

// scriptedDelete returns a delete function that answers with errs in order (nil is success) and repeats the last
// entry once they run out, and a counter of how many times it was called.
func scriptedDelete(errs ...error) (func() error, *int) {
	calls := 0
	return func() error {
		i := calls
		calls++
		if i >= len(errs) {
			i = len(errs) - 1
		}
		return errs[i]
	}, &calls
}

func TestUnitRetryTransient_SucceedsAfterGenericServerError(t *testing.T) {
	del, calls := scriptedDelete(errors.New(commandGenericServerError), nil)
	var retries []int
	err := retryOnTransientServerErrorOpts(context.Background(), "application 1", 5, instantBackoff(&retries), del)
	require.NoError(t, err)
	assert.Equal(t, 2, *calls)
	assert.Equal(t, []int{1}, retries, "one wait, before the first retry")
}

func TestUnitRetryTransient_SucceedsAfterDeadlock(t *testing.T) {
	del, calls := scriptedDelete(errors.New(commandDeadlockMessage), errors.New(commandDeadlockMessage), nil)
	var retries []int
	err := retryOnTransientServerErrorOpts(context.Background(), "application 1", 5, instantBackoff(&retries), del)
	require.NoError(t, err)
	assert.Equal(t, 3, *calls)
	assert.Equal(t, []int{1, 2}, retries, "the retry number grows so the wait does")
}

func TestUnitRetryTransient_NoRetryOnSuccess(t *testing.T) {
	del, calls := scriptedDelete(nil)
	require.NoError(t, retryOnTransientServerErrorOpts(context.Background(), "x", 5, instantBackoff(nil), del))
	assert.Equal(t, 1, *calls)
}

func TestUnitRetryTransient_PersistentErrorStopsAtTheBoundAndNamesTheAttempts(t *testing.T) {
	del, calls := scriptedDelete(errors.New(commandGenericServerError))
	err := retryOnTransientServerErrorOpts(context.Background(), "application 1", 5, instantBackoff(nil), del)
	require.Error(t, err)
	assert.Equal(t, 5, *calls, "exactly the bound, no more")
	assert.ErrorIs(t, err, errTransientRetriesExhausted)
	assert.Contains(t, err.Error(), "gave up after 5 attempts")
	assert.Contains(t, err.Error(), "Keyfactor encountered an error processing the request", "the last server error is kept")
}

func TestUnitRetryTransient_ClientErrorIsNotRetried(t *testing.T) {
	for _, e := range []error{
		errors.New("Application name is required."),
		&fakeStatusError{400, "bad request"},
		&fakeStatusError{403, "forbidden"},
		&fakeStatusError{409, "in use"},
	} {
		del, calls := scriptedDelete(e)
		err := retryOnTransientServerErrorOpts(context.Background(), "application 1", 5, instantBackoff(nil), del)
		require.Error(t, err, "%v", e)
		assert.Equal(t, 1, *calls, "%v must not be retried", e)
		assert.Same(t, e, err, "the error comes back unchanged")
		assert.NotErrorIs(t, err, errTransientRetriesExhausted)
	}
}

func TestUnitRetryTransient_NotFoundOnARetryIsSuccess(t *testing.T) {
	for _, gone := range []error{
		&fakeStatusError{404, "Application 1055 not found"},
		errors.New("Unable to find 'Application' with Id '1055'"),
	} {
		del, calls := scriptedDelete(errors.New(commandGenericServerError), gone)
		err := retryOnTransientServerErrorOpts(context.Background(), "application 1055", 5, instantBackoff(nil), del)
		require.NoError(t, err, "%v", gone)
		assert.Equal(t, 2, *calls)
	}
}

func TestUnitRetryTransient_NotFoundOnTheFirstAttemptStaysAnError(t *testing.T) {
	gone := &fakeStatusError{404, "Application 1055 not found"}
	del, calls := scriptedDelete(gone)
	err := retryOnTransientServerErrorOpts(context.Background(), "application 1055", 5, instantBackoff(nil), del)
	require.Error(t, err)
	assert.Same(t, gone, err)
	assert.Equal(t, 1, *calls)
}

func TestUnitRetryTransient_ClientErrorOnARetryIsReturned(t *testing.T) {
	denied := &fakeStatusError{403, "forbidden"}
	del, calls := scriptedDelete(errors.New(commandGenericServerError), denied)
	err := retryOnTransientServerErrorOpts(context.Background(), "application 1", 5, instantBackoff(nil), del)
	require.Error(t, err)
	assert.Same(t, denied, err)
	assert.Equal(t, 2, *calls)
}

func TestUnitRetryTransient_ContextCancelledWhileWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	del, calls := scriptedDelete(errors.New(commandGenericServerError))
	start := time.Now()
	err := retryOnTransientServerErrorOpts(ctx, "application 1", 5, func(int) time.Duration {
		cancel() // the caller gives up while the retry is waiting
		return time.Hour
	}, del)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "must not sit out the hour")
	assert.Equal(t, 1, *calls, "no attempt after the cancellation")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "Keyfactor encountered an error processing the request", "the last server error is kept")
	assert.NotErrorIs(t, err, errTransientRetriesExhausted)
}

func TestUnitRetryTransient_MaxAttemptsOfOneNeverRetries(t *testing.T) {
	del, calls := scriptedDelete(errors.New(commandGenericServerError))
	err := retryOnTransientServerErrorOpts(context.Background(), "x", 1, instantBackoff(nil), del)
	require.Error(t, err)
	assert.Equal(t, 1, *calls)
	assert.Contains(t, err.Error(), "gave up after 1 attempts")
}

// ---------------------------------------------------------------------------
// End to end: the real go client against a mock Command, through the resources' Delete
// ---------------------------------------------------------------------------

// scriptedReply is one answer of the mock server. A zero body means no body (a 204).
type scriptedReply struct {
	status int
	body   string
}

func jsonMessage(msg string) string { return fmt.Sprintf(`{"Message":%q}`, msg) }

// newScriptedDeleteServer answers each DELETE with the next scripted reply and repeats the last one when they run
// out. calls counts the DELETEs received; any other method fails the test.
func newScriptedDeleteServer(t *testing.T, script []scriptedReply, calls *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("unexpected %s %s: a delete must make no other request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		i := int(atomic.AddInt32(calls, 1)) - 1
		if i >= len(script) {
			i = len(script) - 1
		}
		reply := script[i]
		if reply.body != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(reply.status)
		if reply.body != "" {
			_, _ = w.Write([]byte(reply.body))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// stateWithOnlyID builds a state for schema in which every attribute is null except id. A Delete reads nothing
// else, and this works for any resource's schema and model.
func stateWithOnlyID(t *testing.T, schema tfsdk.Schema, id interface{}) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	objType, ok := schema.TerraformType(ctx).(tftypes.Object)
	require.True(t, ok)
	vals := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	vals["id"] = tftypes.NewValue(objType.AttributeTypes["id"], id)
	return tfsdk.State{Schema: schema, Raw: tftypes.NewValue(objType, vals)}
}

func deleteApplicationAgainst(t *testing.T, srv *httptest.Server) *tfsdk.DeleteResourceResponse {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceApplicationType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)
	state := stateWithOnlyID(t, schema, "1055")
	resp := &tfsdk.DeleteResourceResponse{State: state}
	res := resourceApplication{p: provider{configured: true, client: newTemplateTestClient(srv)}}
	res.Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)
	return resp
}

// Command answers 500 with its generic text, then 204: the delete succeeds on the retry.
func TestUnitApplicationDelete_GenericServerErrorThenSuccess(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusInternalServerError, jsonMessage(commandGenericServerError)},
		{http.StatusNoContent, ""},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls), "one failed delete and one retry")
}

// The body names the deadlock (a Command build that includes the SQL message in the response): retried too.
func TestUnitApplicationDelete_DeadlockThenSuccess(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusInternalServerError, jsonMessage(commandDeadlockMessage)},
		{http.StatusInternalServerError, jsonMessage(commandDeadlockMessage)},
		{http.StatusNoContent, ""},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 3, atomic.LoadInt32(&calls))
}

// A 5xx whose body is not Command's JSON document (an HTML page from a proxy) is retried as well. go-client
// v3.6.0 and earlier replace that status with "http: ContentLength=N with Body length 0", so there is nothing to
// match on and the test skips until go.mod pins a release with typed HTTP errors (see requireTypedGatewayErrors).
func TestUnitApplicationDelete_NonJSONServerErrorThenSuccess(t *testing.T) {
	requireTypedGatewayErrors(t)
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusServiceUnavailable, "upstream unavailable"},
		{http.StatusNoContent, ""},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
}

// A server error that never clears: five attempts, then a diagnostic that names the attempts and keeps Command's
// message.
func TestUnitApplicationDelete_PersistentServerErrorFailsAfterTheBound(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusInternalServerError, jsonMessage(commandGenericServerError)},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.True(t, resp.Diagnostics.HasError())
	assert.EqualValues(t, 5, atomic.LoadInt32(&calls), "the first call and four retries")

	errs := resp.Diagnostics.Errors()
	require.Len(t, errs, 1)
	assert.Equal(t, "Error deleting application.", errs[0].Summary())
	detail := errs[0].Detail()
	assert.Contains(t, detail, "Could not delete application 1055 from Keyfactor Command")
	assert.Contains(t, detail, "gave up after 5 attempts")
	assert.Contains(t, detail, "Keyfactor encountered an error processing the request")
}

// A 400 is a rejection of the request: no retry.
func TestUnitApplicationDelete_ClientErrorIsNotRetried(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusBadRequest, jsonMessage("The application is still referenced by certificate stores.")},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.True(t, resp.Diagnostics.HasError())
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls), "a 400 must not be retried")
	detail := resp.Diagnostics.Errors()[0].Detail()
	assert.Contains(t, detail, "still referenced by certificate stores")
	assert.NotContains(t, detail, "gave up")
}

// A 500 whose retry finds the application already gone (404): the first attempt did delete it.
func TestUnitApplicationDelete_NotFoundOnRetryIsSuccess(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusInternalServerError, jsonMessage(commandGenericServerError)},
		// The wording Command uses for a missing object; see isNotFoundError.
		{http.StatusNotFound, jsonMessage("Unable to find 'Application' with Id '1055'")},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
}

// A 404 on the very first attempt is still reported, as before this change.
func TestUnitApplicationDelete_NotFoundOnFirstAttemptIsStillAnError(t *testing.T) {
	useInstantTransientBackoff(t)
	var calls int32
	srv := newScriptedDeleteServer(t, []scriptedReply{
		{http.StatusNotFound, jsonMessage("Unable to find 'Application' with Id '1055'")},
	}, &calls)

	resp := deleteApplicationAgainst(t, srv)
	require.True(t, resp.Diagnostics.HasError())
	assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
}

// The other single-call go-client deletes share the helper: each one survives a generic 500 and still reports a
// rejection at once.
func TestUnitOtherDeletes_RetryGenericServerErrorAndNotClientErrors(t *testing.T) {
	ctx := context.Background()
	type deleter func(srv *httptest.Server, state tfsdk.State, resp *tfsdk.DeleteResourceResponse)

	cases := []struct {
		name   string
		schema func() (tfsdk.Schema, bool)
		id     interface{}
		del    deleter
	}{
		{
			name: "certificate store",
			schema: func() (tfsdk.Schema, bool) {
				s, d := resourceCertificateStoreType{}.GetSchema(ctx)
				return s, !d.HasError()
			},
			id: "b9a7a1c0-1111-4222-8333-444455556666",
			del: func(srv *httptest.Server, state tfsdk.State, resp *tfsdk.DeleteResourceResponse) {
				resourceCertificateStore{p: provider{configured: true, client: newTemplateTestClient(srv)}}.
					Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)
			},
		},
		{
			name: "certificate store type",
			schema: func() (tfsdk.Schema, bool) {
				s, d := resourceCertStoreTypeDefType{}.GetSchema(ctx)
				return s, !d.HasError()
			},
			id: "42",
			del: func(srv *httptest.Server, state tfsdk.State, resp *tfsdk.DeleteResourceResponse) {
				resourceCertStoreTypeDef{p: provider{configured: true, client: newTemplateTestClient(srv)}}.
					Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)
			},
		},
		{
			name: "security identity",
			schema: func() (tfsdk.Schema, bool) {
				s, d := resourceSecurityIdentityType{}.GetSchema(ctx)
				return s, !d.HasError()
			},
			id: 17,
			del: func(srv *httptest.Server, state tfsdk.State, resp *tfsdk.DeleteResourceResponse) {
				resourceSecurityIdentity{p: provider{configured: true, client: newTemplateTestClient(srv)}}.
					Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)
			},
		},
		{
			name: "security role",
			schema: func() (tfsdk.Schema, bool) {
				s, d := resourceSecurityRoleType{}.GetSchema(ctx)
				return s, !d.HasError()
			},
			id: 23,
			del: func(srv *httptest.Server, state tfsdk.State, resp *tfsdk.DeleteResourceResponse) {
				resourceSecurityRole{p: provider{configured: true, client: newTemplateTestClient(srv)}}.
					Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/500 then success", func(t *testing.T) {
			useInstantTransientBackoff(t)
			schema, ok := tc.schema()
			require.True(t, ok)
			var calls int32
			srv := newScriptedDeleteServer(t, []scriptedReply{
				{http.StatusInternalServerError, jsonMessage(commandGenericServerError)},
				{http.StatusNoContent, ""},
			}, &calls)
			state := stateWithOnlyID(t, schema, tc.id)
			resp := &tfsdk.DeleteResourceResponse{State: state}
			tc.del(srv, state, resp)
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.EqualValues(t, 2, atomic.LoadInt32(&calls))
		})
		t.Run(tc.name+"/400 is not retried", func(t *testing.T) {
			useInstantTransientBackoff(t)
			schema, ok := tc.schema()
			require.True(t, ok)
			var calls int32
			srv := newScriptedDeleteServer(t, []scriptedReply{
				{http.StatusBadRequest, jsonMessage("Rejected by Command.")},
			}, &calls)
			state := stateWithOnlyID(t, schema, tc.id)
			resp := &tfsdk.DeleteResourceResponse{State: state}
			tc.del(srv, state, resp)
			require.True(t, resp.Diagnostics.HasError())
			assert.EqualValues(t, 1, atomic.LoadInt32(&calls))
			assert.True(t, strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Rejected by Command."))
		})
	}
}
