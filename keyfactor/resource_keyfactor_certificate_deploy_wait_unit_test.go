package keyfactor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---- deployment_timeout parsing and validation ----

func TestUnitParseDeploymentTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		in      types.String
		want    time.Duration
		wantErr string
	}{
		"null is the 60m default":    {in: types.String{Null: true}, want: 60 * time.Minute},
		"unknown is the 60m default": {in: types.String{Unknown: true}, want: 60 * time.Minute},
		"minutes":                    {in: types.String{Value: "90m"}, want: 90 * time.Minute},
		"hours":                      {in: types.String{Value: "2h"}, want: 2 * time.Hour},
		"compound":                   {in: types.String{Value: "1h30m"}, want: 90 * time.Minute},
		"seconds":                    {in: types.String{Value: "30s"}, want: 30 * time.Second},
		"not a duration":             {in: types.String{Value: "soon"}, wantErr: "not a valid duration"},
		"empty string":               {in: types.String{Value: ""}, wantErr: "not a valid duration"},
		"days are not a Go unit":     {in: types.String{Value: "1d"}, wantErr: "not a valid duration"},
		"missing unit":               {in: types.String{Value: "60"}, wantErr: "not a valid duration"},
		"zero":                       {in: types.String{Value: "0s"}, wantErr: "greater than zero"},
		"negative":                   {in: types.String{Value: "-5m"}, wantErr: "greater than zero"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseDeploymentTimeout(tc.in)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	assert.Equal(t, DefaultDeploymentTimeout, 60*time.Minute)
}

func TestUnitDeploymentTimeoutValidator(t *testing.T) {
	validate := func(v types.String) *tfsdk.ValidateAttributeResponse {
		resp := &tfsdk.ValidateAttributeResponse{}
		deploymentTimeoutValidator{}.Validate(context.Background(), tfsdk.ValidateAttributeRequest{
			AttributePath:   path.Root("deployment_timeout"),
			AttributeConfig: v,
		}, resp)
		return resp
	}
	assert.False(t, validate(types.String{Value: "45m"}).Diagnostics.HasError())
	assert.False(t, validate(types.String{Null: true}).Diagnostics.HasError(), "null means the default")
	assert.False(t, validate(types.String{Unknown: true}).Diagnostics.HasError(), "unknown is decided at apply")
	for _, bad := range []string{"", "abc", "0", "0m", "-1h"} {
		resp := validate(types.String{Value: bad})
		require.True(t, resp.Diagnostics.HasError(), "%q must be rejected at plan time", bad)
		assert.Equal(t, "Invalid deployment_timeout", resp.Diagnostics.Errors()[0].Summary())
	}
}

func TestUnitDeploymentSchema_DeploymentTimeoutIsOptionalNotComputed(t *testing.T) {
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(context.Background())
	require.False(t, d.HasError())
	a, ok := schema.Attributes["deployment_timeout"]
	require.True(t, ok)
	// Not Computed: an import or a config that omits it must show no diff (null means 60m in code).
	assert.True(t, a.Optional)
	assert.False(t, a.Computed)
	assert.False(t, a.Required)
	assert.Empty(t, a.PlanModifiers, "changing the bound must not replace the deployment")
	assert.NotEmpty(t, a.Validators)
	assert.Contains(t, a.Description, "60m")
	assert.Contains(t, a.Description, "indefinitely")
}

// ---- waitUntil ----

var fastPolicy = waitPolicy{initialDelay: time.Millisecond, maxDelay: 4 * time.Millisecond}

func TestUnitWaitUntil_SucceedsAfterNPolls(t *testing.T) {
	var polls int
	err := waitUntil(context.Background(), 5*time.Second, fastPolicy, "x", func(context.Context) (bool, error) {
		polls++
		return polls == 4, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 4, polls)
}

func TestUnitWaitUntil_FirstPollIsImmediate(t *testing.T) {
	start := time.Now()
	err := waitUntil(context.Background(), 5*time.Second, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) { return true, nil })
	require.NoError(t, err)
	assert.Less(t, time.Since(start), time.Second)
}

func TestUnitWaitUntil_TimesOut(t *testing.T) {
	var polls int
	start := time.Now()
	err := waitUntil(context.Background(), 60*time.Millisecond, fastPolicy, "cert not there", func(context.Context) (bool, error) {
		polls++
		return false, nil
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, errDeploymentWaitTimedOut), "got %v", err)
	assert.False(t, errors.Is(err, errDeploymentWaitCancelled))
	assert.True(t, isDeploymentWaitExpired(err))
	assert.Contains(t, err.Error(), "cert not there")
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, 60*time.Millisecond, "the wait lasts at least the timeout")
	assert.Less(t, elapsed, 2*time.Second)
	// The first poll and the final check at the deadline are always made; how many polls fall in between
	// depends on timer resolution, so it is deliberately not asserted. The backoff cap is covered
	// deterministically by TestUnitNextWaitDelay_DoublesAndCaps.
	assert.GreaterOrEqual(t, polls, 2)
}

func TestUnitNextWaitDelay_DoublesAndCaps(t *testing.T) {
	delay := 2 * time.Second
	var got []time.Duration
	for i := 0; i < 7; i++ {
		got = append(got, delay)
		delay = nextWaitDelay(delay, 30*time.Second)
	}
	assert.Equal(t, []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second,
	}, got)
	assert.Equal(t, 5*time.Millisecond, nextWaitDelay(3*time.Millisecond, 5*time.Millisecond), "capped")
	assert.Equal(t, 30*time.Second, deploymentWaitPolicy().maxDelay, "MAX_WAIT_SECONDS is the cap")
}

// The deadline fires while the wait is asleep; the condition became true during that last sleep. One
// last check at the deadline must find it. The sleep is an hour, so the only polls are the first one
// and the final one at the deadline, whatever the timer resolution.
func TestUnitWaitUntil_FinalCheckAtDeadlineSeesLateSuccess(t *testing.T) {
	var polls int
	err := waitUntil(context.Background(), 50*time.Millisecond, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) {
			polls++
			return polls == 2, nil // false at the first poll, true at the final check
		})
	require.NoError(t, err, "a deployment that landed during the last sleep is a success, not a timeout")
	assert.Equal(t, 2, polls)
}

func TestUnitWaitUntil_FinalCheckAtDeadlineThatIsStillFalseTimesOut(t *testing.T) {
	var polls int
	err := waitUntil(context.Background(), 50*time.Millisecond, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) { polls++; return false, nil })
	assert.True(t, errors.Is(err, errDeploymentWaitTimedOut), "got %v", err)
	assert.Equal(t, 2, polls, "the first poll and exactly one final check")
	assert.Contains(t, err.Error(), "after 2 polls")
}

func TestUnitWaitUntil_FinalCheckReadErrorIsAReadErrorNotATimeout(t *testing.T) {
	boom := errors.New("inventory read failed at the deadline")
	var polls int
	err := waitUntil(context.Background(), 50*time.Millisecond, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) {
			polls++
			if polls == 2 {
				return false, boom
			}
			return false, nil
		})
	require.Error(t, err)
	assert.Same(t, boom, err)
	assert.False(t, isDeploymentWaitExpired(err))
}

func TestUnitWaitUntil_TimeoutEndsALongSleepAtOnce(t *testing.T) {
	start := time.Now()
	err := waitUntil(context.Background(), 50*time.Millisecond, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) { return false, nil })
	assert.True(t, errors.Is(err, errDeploymentWaitTimedOut), "got %v", err)
	assert.Less(t, time.Since(start), 2*time.Second, "the deadline must interrupt the sleep, not wait for it")
}

func TestUnitWaitUntil_ContextCancelEndsTheWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(40*time.Millisecond, cancel)
	start := time.Now()
	err := waitUntil(ctx, time.Hour, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) { return false, nil })
	require.Error(t, err)
	assert.True(t, errors.Is(err, errDeploymentWaitCancelled), "got %v", err)
	assert.False(t, errors.Is(err, errDeploymentWaitTimedOut))
	assert.True(t, errors.Is(err, context.Canceled), "the context error stays in the chain")
	assert.True(t, isDeploymentWaitExpired(err))
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestUnitWaitUntil_AlreadyCancelledContextStillChecksOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var polls int
	err := waitUntil(ctx, time.Hour, fastPolicy, "x", func(context.Context) (bool, error) { polls++; return false, nil })
	assert.True(t, errors.Is(err, errDeploymentWaitCancelled), "got %v", err)
	assert.Equal(t, 1, polls)

	// And if the one check already succeeds, that wins over the cancellation.
	err = waitUntil(ctx, time.Hour, fastPolicy, "x", func(context.Context) (bool, error) { return true, nil })
	assert.NoError(t, err)
}

func TestUnitWaitUntil_ReadErrorIsPropagatedUnchanged(t *testing.T) {
	boom := errors.New("inventory read failed")
	var polls int
	err := waitUntil(context.Background(), time.Hour, fastPolicy, "x", func(context.Context) (bool, error) {
		polls++
		if polls == 3 {
			return false, boom
		}
		return false, nil
	})
	require.Error(t, err)
	assert.Same(t, boom, err)
	assert.False(t, isDeploymentWaitExpired(err), "a real read error is not a timeout")
	assert.Equal(t, 3, polls)
}

func TestUnitDeploymentWaitPolicy_CapsAtMaxWaitSeconds(t *testing.T) {
	p := deploymentWaitPolicy()
	assert.Equal(t, time.Duration(MAX_WAIT_SECONDS)*time.Second, p.maxDelay)
	assert.Equal(t, 2*time.Second, p.initialDelay)
}

// ---- diagnostics ----

func TestUnitDeploymentNotConfirmedWarning_NamesStoreAndAlias(t *testing.T) {
	timedOut := fmtWaitErr(errDeploymentWaitTimedOut)
	summary, detail := deploymentNotConfirmedWarning(7, "store-1", "alias", 45*time.Minute, timedOut)
	assert.Equal(t, "Deployment not yet confirmed in store inventory.", summary)
	for _, want := range []string{"'store-1'", "(alias)", "'7'", "submitted", "not yet confirmed", "terraform plan", "terraform refresh", "45m0s", "state"} {
		assert.Contains(t, detail, want)
	}

	_, detail = deploymentNotConfirmedWarning(7, "store-1", "", time.Minute, fmtWaitErr(errDeploymentWaitCancelled))
	assert.Contains(t, detail, "interrupted")
	assert.NotContains(t, detail, "()", "an alias-less deployment has no empty alias clause")
}

func TestUnitDeploymentRemovalNotConfirmedError_SaysToRerunDestroy(t *testing.T) {
	summary, detail := deploymentRemovalNotConfirmedError(7, "store-1", "alias", time.Minute, fmtWaitErr(errDeploymentWaitTimedOut))
	assert.Equal(t, "Removal not yet confirmed in store inventory.", summary)
	for _, want := range []string{"'store-1'", "(alias)", "may still complete", "kept in Terraform state", "destroy"} {
		assert.Contains(t, detail, want)
	}
	// The wait on destroy uses the timeout recorded in state, so the advice must not be a bare "set a
	// longer deployment_timeout": it has to say when a longer value can take effect.
	assert.NotContains(t, detail, "set a longer")
	for _, want := range []string{"Wait for the orchestrator", "recorded in state", "still in configuration", "removed resource block"} {
		assert.Contains(t, detail, want)
	}
}

func TestUnitWaitExpiryReason_TimeoutVersusInterrupt(t *testing.T) {
	assert.Contains(t, waitExpiryReason(90*time.Minute, fmtWaitErr(errDeploymentWaitTimedOut)), "1h30m0s (deployment_timeout)")
	assert.Contains(t, waitExpiryReason(time.Minute, fmtWaitErr(errDeploymentWaitCancelled)), "interrupted")
	assert.NotContains(t, waitExpiryReason(time.Minute, fmtWaitErr(errDeploymentWaitCancelled)), "deployment_timeout")
}

func fmtWaitErr(sentinel error) error { return errors.Join(sentinel, errors.New("detail")) }

// ---- Create / Update / Delete outcomes against a fake Command ----

// waitFakeCommand is a Command whose store has an inventory schedule (so Create/Update wait) and whose
// inventory either lists certificate 7 under "alias" (listed = true) or is empty. invStatus != 0 makes the
// inventory read fail.
type waitFakeCommand struct {
	mu        sync.Mutex
	listed    atomic.Bool
	invStatus atomic.Int32
	// listOnPost makes the inventory list the certificate from the moment a POST (the add or remove job)
	// has been received, so a test can have the deployment "land" deterministically after the submit.
	listOnPost bool
	history    []api.JobHistoryEntry // guarded by the single-threaded handler
	log        deployRequestLog
}

func (f *waitFakeCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.log.add(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			serveOrchestratorJobs(w, r, nil, f.history)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			if st := int(f.invStatus.Load()); st != 0 {
				w.WriteHeader(st)
				_, _ = w.Write([]byte(`{"Message":"inventory read failed"}`))
				return
			}
			if f.listed.Load() && r.URL.Query().Get("query.pageReturned") == "1" {
				_ = json.NewEncoder(w).Encode([]api.CertStoreInventory{
					{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 7}}},
				})
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: 7, Thumbprint: "AABBCC"})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			_ = json.NewEncoder(w).Encode(api.GetCertificateStoreResponse{
				Id:                "store-1",
				InventorySchedule: api.InventorySchedule{Interval: &api.InventoryInterval{Minutes: 60}},
			})
		case r.Method == http.MethodPost:
			// The job completes at once: its history row exists from the submit on.
			f.history = append(f.history, managementRow(100, "job-1", api.JobStatusCompleted, api.JobResultSuccess, ""))
			if f.listOnPost {
				f.listed.Store(true)
			}
			_, _ = w.Write([]byte(`["job-1"]`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func deploymentPlanWithTimeout(timeout string) CommandCertificateDeployment {
	p := deploymentPlanFor()
	p.DeploymentTimeout = types.String{Value: timeout}
	return p
}

func waitTestResource(srv *httptest.Server) resourceCommandCertificateDeployment {
	return newTestDeploymentResource(srv)
}

func createWith(t *testing.T, ctx context.Context, srv *httptest.Server, plan CommandCertificateDeployment) *tfsdk.CreateResourceResponse {
	t.Helper()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	require.NotPanics(t, func() { waitTestResource(srv).Create(ctx, tfsdk.CreateResourceRequest{Plan: pl}, resp) })
	return resp
}

// updateWith runs Update from prior state to plan.
func updateWith(t *testing.T, ctx context.Context, srv *httptest.Server, prior, plan CommandCertificateDeployment) *tfsdk.UpdateResourceResponse {
	t.Helper()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, prior)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}
	resp := &tfsdk.UpdateResourceResponse{State: st}
	require.NotPanics(t, func() { waitTestResource(srv).Update(ctx, tfsdk.UpdateResourceRequest{Plan: pl, State: st}, resp) })
	return resp
}

func deleteWith(t *testing.T, ctx context.Context, srv *httptest.Server, state CommandCertificateDeployment) *tfsdk.DeleteResourceResponse {
	t.Helper()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, state)
	resp := &tfsdk.DeleteResourceResponse{State: st}
	require.NotPanics(t, func() { waitTestResource(srv).Delete(ctx, tfsdk.DeleteResourceRequest{State: st}, resp) })
	return resp
}

func stateTimeout(t *testing.T, st tfsdk.State) types.String {
	t.Helper()
	var v types.String
	require.False(t, st.Raw.IsNull(), "state must be set")
	require.False(t, st.GetAttribute(context.Background(), path.Root("deployment_timeout"), &v).HasError())
	return v
}

func TestUnitDeploymentCreate_WaitTimeoutWritesStateAndWarns(t *testing.T) {
	f := &waitFakeCommand{} // inventory never lists the certificate
	start := time.Now()
	resp := createWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("300ms"))

	assert.False(t, resp.Diagnostics.HasError(), "a timed-out confirmation is a warning, not an error: %v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1)
	w := resp.Diagnostics.Warnings()[0]
	assert.Equal(t, "Deployment not yet confirmed in store inventory.", w.Summary())
	assert.Contains(t, w.Detail(), "'store-1'")
	assert.Contains(t, w.Detail(), "(alias)")
	assert.Contains(t, w.Detail(), "300ms")
	assert.Equal(t, 1, f.log.count(http.MethodPost, ""), "the job was submitted exactly once")
	assert.Equal(t, types.String{Value: "300ms"}, stateTimeout(t, resp.State), "state is written as if the deployment succeeded")
	assert.Less(t, time.Since(start), 30*time.Second)
}

func TestUnitDeploymentCreate_WaitCancelledWritesStateAndWarns(t *testing.T) {
	f := &waitFakeCommand{}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	resp := createWith(t, ctx, f.server(t), deploymentPlanWithTimeout("1h"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1)
	assert.Contains(t, resp.Diagnostics.Warnings()[0].Detail(), "interrupted")
	assert.False(t, resp.State.Raw.IsNull(), "state must survive a cancelled context")
}

func TestUnitDeploymentCreate_ConfirmedBeforeTimeoutHasNoWarning(t *testing.T) {
	// The pre-check sees an empty inventory; the entry appears as soon as the add job is received, so the
	// first poll of the wait finds it. No timer is involved.
	f := &waitFakeCommand{listOnPost: true}
	resp := createWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("1m"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings())
	assert.False(t, resp.State.Raw.IsNull())
}

func TestUnitDeploymentCreate_InventoryReadErrorDuringWaitStaysAnError(t *testing.T) {
	f := &waitFakeCommand{}
	// The pre-check passes; every read after the job is submitted fails.
	srv := f.server(t)
	var submitted atomic.Bool
	wrapped := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			submitted.Store(true)
		}
		if submitted.Load() && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"Message":"inventory read failed"}`))
			return
		}
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(wrapped.Close)

	resp := createWith(t, context.Background(), wrapped, deploymentPlanWithTimeout("1m"))

	require.True(t, resp.Diagnostics.HasError(), "a real read error is not a timeout: %v", resp.Diagnostics)
	assert.Equal(t, "Deployment validation error.", resp.Diagnostics.Errors()[0].Summary())
	assert.Empty(t, resp.Diagnostics.Warnings())
}

func TestUnitDeploymentCreate_InvalidTimeoutIsRejectedBeforeAnyJobIsSubmitted(t *testing.T) {
	f := &waitFakeCommand{}
	resp := createWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("never"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Invalid deployment_timeout", resp.Diagnostics.Errors()[0].Summary())
	assert.Zero(t, f.log.count(http.MethodPost, ""), "no job may be submitted with an unusable timeout")
	assert.True(t, resp.State.Raw.IsNull())
}

// withJobParameters returns d with job_parameters set to a single key, which is sent in the add job and so
// is a change that affects the store.
func withJobParameters(d CommandCertificateDeployment, k, v string) CommandCertificateDeployment {
	d.JobParameters = types.Map{ElemType: types.StringType, Elems: map[string]attr.Value{k: types.String{Value: v}}}
	return d
}

func TestUnitDeploymentUpdate_WaitTimeoutWritesStateAndWarns(t *testing.T) {
	f := &waitFakeCommand{} // not deployed, and job_parameters changed, so Update submits the job and waits
	prior := deploymentPlanWithTimeout("300ms")
	resp := updateWith(t, context.Background(), f.server(t), prior, withJobParameters(prior, "k", "v"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, resp.Diagnostics.Warnings(), 1)
	assert.Equal(t, "Deployment not yet confirmed in store inventory.", resp.Diagnostics.Warnings()[0].Summary())
	assert.Equal(t, 1, f.log.count(http.MethodPost, ""))
	assert.Equal(t, types.String{Value: "300ms"}, stateTimeout(t, resp.State))
}

func TestUnitDeploymentUpdate_TimeoutOnlyChangeSubmitsNoJob(t *testing.T) {
	f := &waitFakeCommand{}
	f.listed.Store(true) // already deployed: changing only deployment_timeout is a no-op in Command
	resp := updateWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("1h"), deploymentPlanWithTimeout("2h"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings())
	assert.Zero(t, f.log.count(http.MethodPost, ""))
	assert.Equal(t, types.String{Value: "2h"}, stateTimeout(t, resp.State))
}

// A deployment whose Create wait timed out is recorded in state but is not listed in the inventory yet.
// Changing only deployment_timeout (for example to wait longer) must not resubmit the add job: the first
// one may still be pending or retrying in Command.
func TestUnitDeploymentUpdate_TimeoutOnlyChangeSubmitsNoJobWhenNotListed(t *testing.T) {
	f := &waitFakeCommand{} // the inventory does not list the certificate
	// Short timeouts: if the early return regressed, the wait would end quickly and the POST assertion
	// below would fail, instead of the test hanging for the length of the timeout.
	prior := deploymentPlanWithTimeout("100ms")
	resp := updateWith(t, context.Background(), f.server(t), prior, deploymentPlanWithTimeout("400ms"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings(), "nothing was waited on, so there is nothing to warn about")
	assert.Zero(t, f.log.count(http.MethodPost, ""), "no duplicate add job")
	assert.Zero(t, f.log.count(http.MethodGet, "/Inventory"), "no wait and no presence check either")
	assert.Equal(t, types.String{Value: "400ms"}, stateTimeout(t, resp.State))
}

func TestUnitDeploymentUpdateAffectsStore(t *testing.T) {
	base := deploymentPlanWithTimeout("1h")
	mod := func(f func(*CommandCertificateDeployment)) CommandCertificateDeployment {
		d := base
		f(&d)
		return d
	}
	for name, tc := range map[string]struct {
		plan CommandCertificateDeployment
		want bool
	}{
		"no change":                  {plan: base, want: false},
		"deployment_timeout":         {plan: mod(func(d *CommandCertificateDeployment) { d.DeploymentTimeout = types.String{Value: "2h"} }), want: false},
		"deployment_timeout removed": {plan: mod(func(d *CommandCertificateDeployment) { d.DeploymentTimeout = types.String{Null: true} }), want: false},
		"skip_removal":               {plan: mod(func(d *CommandCertificateDeployment) { d.SkipRemoval = types.Bool{Value: true} }), want: false},
		"redeploy":                   {plan: mod(func(d *CommandCertificateDeployment) { d.Redeploy = types.Bool{Value: false} }), want: false},
		"unknown id is not a change": {plan: mod(func(d *CommandCertificateDeployment) { d.ID = types.String{Unknown: true} }), want: false},
		"job_parameters":             {plan: withJobParameters(base, "k", "v"), want: true},
		"overwrite":                  {plan: mod(func(d *CommandCertificateDeployment) { d.Overwrite = types.Bool{Value: true} }), want: true},
		"include_private_key":        {plan: mod(func(d *CommandCertificateDeployment) { d.IncludePrivateKey = types.Bool{Value: false} }), want: true},
		"key_password":               {plan: mod(func(d *CommandCertificateDeployment) { d.KeyPassword = types.String{Value: "x"} }), want: true},
		"certificate_id":             {plan: mod(func(d *CommandCertificateDeployment) { d.CertificateId = types.Int64{Value: 8} }), want: true},
		"certificate_store_id":       {plan: mod(func(d *CommandCertificateDeployment) { d.StoreId = types.String{Value: "store-2"} }), want: true},
		"certificate_alias":          {plan: mod(func(d *CommandCertificateDeployment) { d.CertificateAlias = types.String{Value: "other"} }), want: true},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, deploymentUpdateAffectsStore(tc.plan, base))
		})
	}
}

func TestUnitDeploymentDelete_WaitTimeoutIsAnErrorAndKeepsState(t *testing.T) {
	f := &waitFakeCommand{}
	f.listed.Store(true) // the certificate never leaves the inventory
	resp := deleteWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("300ms"))

	require.True(t, resp.Diagnostics.HasError(), "a warning would let the framework drop state: %v", resp.Diagnostics)
	assert.Equal(t, "Removal not yet confirmed in store inventory.", resp.Diagnostics.Errors()[0].Summary())
	assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), "may still complete")
	assert.Equal(t, 1, f.log.count(http.MethodPost, ""), "the remove job was submitted once")
	assert.False(t, resp.State.Raw.IsNull(), "state must be kept so the certificate is not orphaned")
}

func TestUnitDeploymentDelete_CancelIsAnErrorAndKeepsState(t *testing.T) {
	f := &waitFakeCommand{}
	f.listed.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	resp := deleteWith(t, ctx, f.server(t), deploymentPlanWithTimeout("1h"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Removal not yet confirmed in store inventory.", resp.Diagnostics.Errors()[0].Summary())
	assert.Contains(t, resp.Diagnostics.Errors()[0].Detail(), "interrupted")
	assert.False(t, resp.State.Raw.IsNull())
}

func TestUnitDeploymentDelete_ConfirmedRemovalRemovesState(t *testing.T) {
	f := &waitFakeCommand{} // the inventory no longer lists the certificate
	resp := deleteWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("1m"))

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "a confirmed removal drops the state")
}

func TestUnitDeploymentDelete_NullTimeoutUsesDefaultAndStillRemoves(t *testing.T) {
	f := &waitFakeCommand{}
	resp := deleteWith(t, context.Background(), f.server(t), deploymentPlanFor()) // deployment_timeout null

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull())
}

func TestUnitDeploymentDelete_InventoryReadErrorKeepsStateWithGenericError(t *testing.T) {
	f := &waitFakeCommand{}
	f.invStatus.Store(http.StatusInternalServerError)
	resp := deleteWith(t, context.Background(), f.server(t), deploymentPlanWithTimeout("1m"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Certificate deployment error", resp.Diagnostics.Errors()[0].Summary())
	assert.False(t, resp.State.Raw.IsNull())
}
