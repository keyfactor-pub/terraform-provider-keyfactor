package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jobFake is a fake Command with a store, a certificate (id 7), a store inventory, the pending-job list
// and the job history. The tests script it: a hook runs on every poll of the deployment job's history, so
// "the job completes on the Nth poll" is deterministic and involves no timer.
type jobFake struct {
	mu sync.Mutex

	// What the store shows.
	locations []api.CertificateLocations
	inventory []api.CertStoreInventory
	// What Command's job lists show.
	scheduled []api.ScheduledJob
	history   []api.JobHistoryEntry

	// Failure injection.
	jobsStatus  int // when non-zero the OrchestratorJobs endpoints answer with this error status
	storeStatus int

	// Submit behaviour. A nil function answers 200 ["job-add"] / ["job-remove"].
	addResp    func(f *jobFake) (status int, body string)
	removeResp func(f *jobFake) (status int, body string)
	// onSubmit runs (under the lock) after a submit has been accepted, with "Add" or "Remove" and the job id.
	onSubmit func(f *jobFake, kind, jobID string)
	// onPoll runs (under the lock) on every query of one job's history (n counts from 1).
	onPoll func(f *jobFake, n int)

	polls int
	log   deployRequestLog
	posts []string
}

func (f *jobFake) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.log.add(r)
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, msg string) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"Message":"` + msg + `"}`))
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/OrchestratorJobs/"):
			if f.jobsStatus != 0 {
				fail(f.jobsStatus, "orchestrator jobs unavailable")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/JobHistory") && jobIDQuery.MatchString(r.URL.Query().Get("QueryString")) {
				f.polls++
				if f.onPoll != nil {
					f.onPoll(f, f.polls)
				}
			}
			serveOrchestratorJobs(w, r, f.scheduled, f.history)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Inventory"):
			if r.URL.Query().Get("query.pageReturned") == "1" {
				_ = json.NewEncoder(w).Encode(f.inventory)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			_ = json.NewEncoder(w).Encode(api.GetCertificateResponse{Id: 7, Thumbprint: "AABBCC", Locations: f.locations})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/CertificateStores/"):
			if f.storeStatus != 0 {
				fail(f.storeStatus, "store read failed")
				return
			}
			_ = json.NewEncoder(w).Encode(api.GetCertificateStoreResponse{Id: "store-1", ClientMachine: fakeStoreMachine, StorePath: fakeStorePath})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Certificates/Add"):
			f.submit(w, "Add", "job-add", f.addResp)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Certificates/Remove"):
			f.submit(w, "Remove", "job-remove", f.removeResp)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *jobFake) submit(w http.ResponseWriter, kind, jobID string, resp func(*jobFake) (int, string)) {
	f.posts = append(f.posts, kind)
	if resp != nil {
		if status, body := resp(f); status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
	}
	if f.onSubmit != nil {
		f.onSubmit(f, kind, jobID)
	}
	_, _ = w.Write([]byte(`["` + jobID + `"]`))
}

func (f *jobFake) postCount(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.posts {
		if k == kind {
			n++
		}
	}
	return n
}

// queue lists the job as pending, as the orchestrator has not picked it up yet.
func (f *jobFake) queue(jobID string) {
	f.scheduled = append(f.scheduled, api.ScheduledJob{Id: jobID, Target: fakeStoreTarget, JobType: "K8SSecretManagement"})
}

// finish removes the job from the pending list and records its history row.
func (f *jobFake) finish(jobID string, row api.JobHistoryEntry) {
	kept := f.scheduled[:0]
	for _, j := range f.scheduled {
		if j.Id != jobID {
			kept = append(kept, j)
		}
	}
	f.scheduled = kept
	f.history = append(f.history, row)
}

// listCertificate makes the store show certificate 7 under "alias" (Locations and inventory).
func (f *jobFake) listCertificate() {
	f.locations = []api.CertificateLocations{locationOf("store-1", "alias", 0)}
	f.inventory = []api.CertStoreInventory{{Name: "alias", Certificates: []api.InventoriedCertificate{{Id: 7}}}}
}

// unlistCertificate makes the store stop showing the certificate.
func (f *jobFake) unlistCertificate() {
	f.locations = nil
	f.inventory = nil
}

// completeOnPoll completes the job (successfully, with the given history row id) on the nth poll; with
// list set the store shows the certificate from then on.
func (f *jobFake) completeOnPoll(n int, jobID string, rowID int64, list bool) {
	f.onPoll = func(f *jobFake, i int) {
		if i == n {
			f.finish(jobID, managementRow(rowID, jobID, api.JobStatusCompleted, api.JobResultSuccess, ""))
			if list {
				f.listCertificate()
			}
		}
	}
}

// ---- helpers ----

func readWith(t *testing.T, ctx context.Context, srv *httptest.Server, state CommandCertificateDeployment) (*tfsdk.ReadResourceResponse, tfsdk.State) {
	t.Helper()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	st := stateWith(t, schema, state)
	resp := &tfsdk.ReadResourceResponse{State: st}
	require.NotPanics(t, func() { newTestDeploymentResource(srv).Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp) })
	return resp, st
}

// tracked returns a deployment state as Create leaves it: the given status and job rows.
func tracked(status, jobID string, historyID int64) CommandCertificateDeployment {
	d := deploymentPlanFor()
	d.ID = types.String{Value: "id"}
	deploymentTracking{Status: status, JobID: jobID, HistoryID: historyID}.apply(&d)
	return d
}

func trackingOf(t *testing.T, st tfsdk.State) deploymentTracking {
	t.Helper()
	return trackingFromModel(stateModel(t, st))
}

func allWarnings(t *testing.T, resp interface{}) string {
	t.Helper()
	var b strings.Builder
	switch r := resp.(type) {
	case *tfsdk.CreateResourceResponse:
		for _, w := range r.Diagnostics.Warnings() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.UpdateResourceResponse:
		for _, w := range r.Diagnostics.Warnings() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.ReadResourceResponse:
		for _, w := range r.Diagnostics.Warnings() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.DeleteResourceResponse:
		for _, w := range r.Diagnostics.Warnings() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	}
	return b.String()
}

func allErrors(t *testing.T, resp interface{}) string {
	t.Helper()
	var b strings.Builder
	switch r := resp.(type) {
	case *tfsdk.CreateResourceResponse:
		for _, w := range r.Diagnostics.Errors() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.UpdateResourceResponse:
		for _, w := range r.Diagnostics.Errors() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.DeleteResourceResponse:
		for _, w := range r.Diagnostics.Errors() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	case *tfsdk.ReadResourceResponse:
		for _, w := range r.Diagnostics.Errors() {
			b.WriteString(w.Summary() + " | " + w.Detail() + "\n")
		}
	}
	return b.String()
}

// planWith returns a Create/Update plan with the given deployment_timeout.
func planWith(timeout string) CommandCertificateDeployment { return deploymentPlanWithTimeout(timeout) }

func withFailOnJobFailure(d CommandCertificateDeployment) CommandCertificateDeployment {
	d.FailOnJobFailure = types.Bool{Value: true}
	return d
}

const alreadyPendingBody = `{"ErrorCode":"0xA0110010","Message":"The operation failed.","FailedOperations":[` +
	`{"Identifier":"store-1","Reason":"A management job is already pending for this entry","ErrorCode":"0xA011000D"}]}`

// ---- Create: every outcome ----

// The job is queued for two polls, then completes with a successful history row and the certificate
// appears: confirmed, with the job and its history row recorded and no warning.
func TestUnitDeploymentCreate_JobCompletesAndCertAppearsIsConfirmed(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.completeOnPoll(3, "job-add", 100, true)

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Equal(t, 1, f.postCount("Add"))
	assert.GreaterOrEqual(t, f.polls, 3, "the job was followed until it completed")
}

// Job success alone never confirms: the job succeeded, but no store inventory ran after it and the
// certificate is not listed, so the wait runs to its bound and the deployment is pending.
func TestUnitDeploymentCreate_JobSuccessAloneDoesNotConfirm(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.completeOnPoll(1, "job-add", 100, false)

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	w := allWarnings(t, resp)
	assert.Contains(t, w, "not yet confirmed")
	assert.Contains(t, w, "job-add")
}

// The job succeeded and a store inventory that ran after it (newer row id, same store) still lacks the
// certificate on consecutive polls: waiting longer cannot help, so the wait stops early (it has a long
// bound) with a pending status and a warning that says job success does not confirm.
func TestUnitDeploymentCreate_SuccessButAbsentAfterFreshInventoryStopsEarlyAsPending(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 1 {
			f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.history = append(f.history, inventoryRow(101)) // the inventory after the job: certificate absent
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	resp := createWith(t, ctx, f.server(t), planWith("1h"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.NoError(t, ctx.Err(), "the wait must end by itself, not by the safety context")
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "succeeded but the certificate is not in the store inventory")
}

// Another store's newer inventory row must not count as "an inventory ran after the job".
func TestUnitDeploymentCreate_OtherStoresInventoryRowDoesNotEndTheWait(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 1 {
			f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.history = append(f.history, otherStoreInventoryRow(5000))
		}
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("200ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	w := allWarnings(t, resp)
	assert.Contains(t, w, "deployment_timeout", "the wait must have run to its bound: %s", w)
	assert.NotContains(t, w, "succeeded but the certificate is not in the store inventory")
}

// CompletedWillRetry is still pending (Command runs the job again), not a failure.
func TestUnitDeploymentCreate_CompletedWillRetryIsPending(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.queue(id)
		f.history = append(f.history, managementRow(90, id, api.JobStatusCompletedWillRetry, api.JobResultFailure, "temporary trouble"))
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	tr := trackingOf(t, resp.State)
	assert.Equal(t, deploymentStatusPending, tr.Status, "a job Command will retry is not failed")
	assert.Equal(t, "job-add", tr.JobID)
	assert.Contains(t, allWarnings(t, resp), "will retry it: temporary trouble")
}

// Even without being queued any more, a CompletedWillRetry row is pending.
func TestUnitDeploymentCreate_CompletedWillRetryNotQueuedIsStillPending(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.history = append(f.history, managementRow(90, id, api.JobStatusCompletedWillRetry, api.JobResultFailure, "retry me"))
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status)
}

// A definite failure (Completed + Failure): by default the deployment is recorded as failed with a
// warning that names the job and its message and says an admin may retry.
func TestUnitDeploymentCreate_DefiniteFailureIsRecordedAsFailedWithWarning(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	w := allWarnings(t, resp)
	assert.Contains(t, w, "job-add")
	assert.Contains(t, w, "cannot update the secret")
	assert.Contains(t, w, "A Command admin may retry")
}

// With fail_on_job_failure the same failure is an ERROR and Create writes NO state.
func TestUnitDeploymentCreate_FailOnJobFailureIsAnErrorAndWritesNoState(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}
	}

	resp := createWith(t, context.Background(), f.server(t), withFailOnJobFailure(planWith("1m")))

	require.True(t, resp.Diagnostics.HasError())
	e := allErrors(t, resp)
	assert.Contains(t, e, "job-add")
	assert.Contains(t, e, "cannot update the secret")
	assert.True(t, resp.State.Raw.IsNull(), "no state may be written; the next apply adopts the certificate if it landed")
}

// fail_on_job_failure applies to a FINAL failure only: a job that will be retried is not one.
func TestUnitDeploymentCreate_FailOnJobFailureDoesNotApplyToRetry(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.queue(id)
		f.history = append(f.history, managementRow(90, id, api.JobStatusCompletedWillRetry, api.JobResultFailure, "retry me"))
	}

	resp := createWith(t, context.Background(), f.server(t), withFailOnJobFailure(planWith("150ms")))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status)
}

// While the job is still queued when the wait ends, the deployment is pending and the warning names the job.
func TestUnitDeploymentCreate_TimeoutWhileQueuedIsPendingNamingTheJob(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }

	resp := createWith(t, context.Background(), f.server(t), planWith("120ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	w := allWarnings(t, resp)
	assert.Contains(t, w, "job-add")
	assert.Contains(t, w, "queued")
}

// Cancelling while the job is queued is pending too, with the state written.
func TestUnitDeploymentCreate_CancelWhileQueuedIsPending(t *testing.T) {
	f := &jobFake{}
	ctx, cancel := context.WithCancel(context.Background())
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			cancel()
		}
	}

	resp := createWith(t, ctx, f.server(t), planWith("1h"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "interrupted")
}

// The certificate is already in the store: adopted as confirmed with no job.
func TestUnitDeploymentCreate_AlreadyDeployedIsAdoptedAsConfirmedWithoutAJob(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed}, trackingOf(t, resp.State))
	assert.Zero(t, f.postCount("Add"))
}

// When Command's job lists cannot be read the wait falls back to the store contents alone.
func TestUnitDeploymentCreate_UnreadableJobListsFallBackToStoreContents(t *testing.T) {
	f := &jobFake{jobsStatus: http.StatusForbidden}
	f.onSubmit = func(f *jobFake, kind, id string) { f.listCertificate() }

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
}

// The store cannot be read: no job is submitted.
func TestUnitDeploymentCreate_StoreReadErrorSubmitsNothing(t *testing.T) {
	f := &jobFake{storeStatus: http.StatusInternalServerError}

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Zero(t, f.postCount("Add"))
	assert.True(t, resp.State.Raw.IsNull())
}

// ---- 0xA011000D: a management job for the entry is already pending ----

func TestUnitDeploymentCreate_JobAlreadyPendingIsAdoptedNotResubmitted(t *testing.T) {
	f := &jobFake{}
	f.queue("job-existing")
	f.addResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	f.completeOnPoll(2, "job-existing", 100, true)

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-existing", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Equal(t, 1, f.postCount("Add"), "the rejected submit is not repeated")
	assert.Contains(t, allWarnings(t, resp), "already pending")
}

// The code can also be the top-level error code of the response.
func TestUnitDeploymentCreate_JobAlreadyPendingTopLevelErrorCode(t *testing.T) {
	f := &jobFake{}
	f.queue("job-existing")
	f.addResp = func(f *jobFake) (int, string) {
		return http.StatusBadRequest, `{"ErrorCode":"0xA011000D","Message":"A management job already exists."}`
	}
	f.completeOnPoll(1, "job-existing", 100, true)

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, "job-existing", trackingOf(t, resp.State).JobID)
}

// Only jobs for this store are candidates: another store's pending job is not adopted, and several
// candidates cannot be told apart, so the wait relies on the store contents.
func TestUnitDeploymentCreate_JobAlreadyPendingAmbiguousFallsBackToStoreContents(t *testing.T) {
	f := &jobFake{}
	f.queue("job-a")
	f.queue("job-b")
	f.scheduled = append(f.scheduled, api.ScheduledJob{Id: "job-other-store", Target: "x - /y", JobType: "K8SSecretManagement"})
	f.addResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	f.onPoll = func(f *jobFake, n int) { f.listCertificate() } // never reached: no job id to poll
	f.onSubmit = nil

	resp := createWith(t, context.Background(), f.server(t), planWith("100ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	tr := trackingOf(t, resp.State)
	assert.Empty(t, tr.JobID, "no job can be identified")
	assert.Equal(t, deploymentStatusPending, tr.Status)
	w := allWarnings(t, resp)
	assert.Contains(t, w, "job-a")
	assert.Contains(t, w, "job-b")
	assert.NotContains(t, w, "job-other-store")
	assert.Equal(t, 1, f.postCount("Add"))
}

// No pending job can be found although Command says one exists: an error, and nothing is written.
func TestUnitDeploymentCreate_JobAlreadyPendingButNotFoundIsAnError(t *testing.T) {
	f := &jobFake{}
	f.addResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "run the apply again")
	assert.True(t, resp.State.Raw.IsNull())
	assert.Equal(t, 1, f.postCount("Add"))
}

// A different synchronous rejection is not the pending-job case.
func TestUnitDeploymentCreate_OtherSubmitRejectionIsAnError(t *testing.T) {
	f := &jobFake{}
	f.queue("job-existing")
	f.addResp = func(f *jobFake) (int, string) {
		return http.StatusBadRequest, `{"ErrorCode":"0xA0110010","Message":"Failed","FailedOperations":[{"Reason":"Overwrite must be true","ErrorCode":"0xA011000F"}]}`
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("1m"))

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "Overwrite must be true")
	assert.True(t, resp.State.Raw.IsNull())
}

// ---- Update ----

func updatePlan(timeout string) (prior, plan CommandCertificateDeployment) {
	prior = tracked(deploymentStatusPending, "job-old", 0)
	prior.DeploymentTimeout = types.String{Value: timeout}
	plan = withJobParameters(prior, "k", "v")
	return prior, plan
}

// A store-affecting change while the previous job is still pending reaches 0xA011000D: the pending job is
// waited on, not duplicated.
func TestUnitDeploymentUpdate_ChangeWhilePendingAdoptsThePendingJob(t *testing.T) {
	f := &jobFake{}
	f.queue("job-old")
	f.addResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	f.completeOnPoll(2, "job-old", 100, true)
	prior, plan := updatePlan("1m")

	resp := updateWith(t, context.Background(), f.server(t), prior, plan)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-old", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Equal(t, 1, f.postCount("Add"))
	assert.Contains(t, allWarnings(t, resp), "apply only to a job submitted after it completes")
}

func TestUnitDeploymentUpdate_DefiniteFailureDefaultRecordsFailed(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "refused"))
	}
	prior, plan := updatePlan("1m")

	resp := updateWith(t, context.Background(), f.server(t), prior, plan)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "refused")
}

// With fail_on_job_failure an Update is an ERROR and the PRIOR state is kept untouched.
func TestUnitDeploymentUpdate_FailOnJobFailureIsAnErrorAndKeepsPriorState(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "refused"))
	}
	prior, plan := updatePlan("1m")
	plan = withFailOnJobFailure(plan)

	resp := updateWith(t, context.Background(), f.server(t), prior, plan)

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "The previous state has been kept")
	assert.Equal(t, prior, stateModel(t, resp.State), "the prior state must be left untouched")
}

// A change that is not sent to Command (fail_on_job_failure) submits no job and carries the tracking over.
func TestUnitDeploymentUpdate_ClientSideChangeCarriesTrackingOver(t *testing.T) {
	f := &jobFake{}
	prior := tracked(deploymentStatusPending, "job-old", 77)
	plan := withFailOnJobFailure(prior)

	resp := updateWith(t, context.Background(), f.server(t), prior, plan)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-old", HistoryID: 77}, trackingOf(t, resp.State))
	assert.Zero(t, f.postCount("Add"))
}

// ---- Delete ----

func deleteState() CommandCertificateDeployment {
	d := tracked(deploymentStatusConfirmed, "job-add", 100)
	d.DeploymentTimeout = types.String{Value: "1m"}
	return d
}

func TestUnitDeploymentDelete_RemoveJobCompletesAndCertGoneRemovesState(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.unlistCertificate()
		}
	}

	resp := deleteWith(t, context.Background(), f.server(t), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "the deployment is removed from state")
	assert.Equal(t, 1, f.postCount("Remove"))
}

// A definite failure of the removal ALWAYS errors and keeps state, whatever fail_on_job_failure says.
func TestUnitDeploymentDelete_DefiniteFailureAlwaysErrorsAndKeepsState(t *testing.T) {
	for _, failOn := range []types.Bool{{Null: true}, {Value: false}, {Value: true}} {
		f := &jobFake{}
		f.listCertificate()
		f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
		f.onPoll = func(f *jobFake, n int) {
			f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultFailure, "cannot delete"))
		}
		st := deleteState()
		st.FailOnJobFailure = failOn

		resp := deleteWith(t, context.Background(), f.server(t), st)

		require.True(t, resp.Diagnostics.HasError(), "fail_on_job_failure=%v", failOn)
		e := allErrors(t, resp)
		assert.Contains(t, e, "job-remove")
		assert.Contains(t, e, "cannot delete")
		assert.False(t, resp.State.Raw.IsNull(), "the deployment must be kept in state")
	}
}

func TestUnitDeploymentDelete_TimeoutWhileQueuedErrorsNamingTheJobAndKeepsState(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	st := deleteState()
	st.DeploymentTimeout = types.String{Value: "120ms"}

	resp := deleteWith(t, context.Background(), f.server(t), st)

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "job-remove")
	assert.False(t, resp.State.Raw.IsNull())
}

// The removal job succeeded and a later inventory still lists the certificate: an error (state kept), and
// the wait does not run to its bound.
func TestUnitDeploymentDelete_SuccessButStillListedAfterFreshInventoryErrorsEarly(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 1 {
			f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.history = append(f.history, inventoryRow(201))
		}
	}
	st := deleteState()
	st.DeploymentTimeout = types.String{Value: "1h"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	resp := deleteWith(t, ctx, f.server(t), st)

	require.True(t, resp.Diagnostics.HasError())
	assert.NoError(t, ctx.Err())
	assert.Contains(t, allErrors(t, resp), "still in the store inventory")
	assert.False(t, resp.State.Raw.IsNull())
}

// The deployment's own add job is still pending: Command refuses the removal. Error, state kept, and the
// message names the job (unscheduling it is a later release).
func TestUnitDeploymentDelete_BlockedByOwnPendingAddJobErrors(t *testing.T) {
	f := &jobFake{}
	f.queue("job-add")
	f.removeResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	st := tracked(deploymentStatusPending, "job-add", 0)
	st.DeploymentTimeout = types.String{Value: "1m"}

	resp := deleteWith(t, context.Background(), f.server(t), st)

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "job-add")
	assert.Contains(t, allErrors(t, resp), "still pending")
	assert.False(t, resp.State.Raw.IsNull())
	assert.Equal(t, 1, f.postCount("Remove"))
}

// An earlier removal that is still pending is waited on instead of being submitted again.
func TestUnitDeploymentDelete_EarlierPendingRemovalIsWaitedOn(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.queue("job-earlier-remove")
	f.removeResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.finish("job-earlier-remove", managementRow(200, "job-earlier-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.unlistCertificate()
		}
	}

	resp := deleteWith(t, context.Background(), f.server(t), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull())
	assert.Equal(t, 1, f.postCount("Remove"))
}

// ---- Read: status transitions and the freshness rule ----

func TestUnitDeploymentRead_PresentMovesPendingToConfirmedAndRecordsTheJobRow(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.history = []api.JobHistoryEntry{managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, "")}

	resp, before := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assertSameExceptTracking(t, before, resp.State)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Empty(t, resp.Diagnostics.Warnings())
}

func TestUnitDeploymentRead_FailedMovesToConfirmedWhenTheCertificateAppears(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.history = []api.JobHistoryEntry{managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "x")}

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusFailed, "job-add", 100))

	assert.Equal(t, deploymentStatusConfirmed, trackingOf(t, resp.State).Status)
}

// A present, tracked deployment needs no extra calls (the Locations are already part of the certificate read).
func TestUnitDeploymentRead_PresentTrackedDeploymentMakesNoExtraCalls(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	require.False(t, resp.Diagnostics.HasError())
	assert.Zero(t, f.log.count(http.MethodGet, "/OrchestratorJobs/"))
	assert.Zero(t, f.log.count(http.MethodGet, "/CertificateStores/"))
}

// Removed only on evidence: a successful inventory row of THIS store newer than the recorded add row, and
// the certificate absent.
func TestUnitDeploymentRead_NewerInventoryWithoutTheCertificateReportsRemoved(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{
		managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""),
		inventoryRow(101),
	}

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "removed from state")
	assert.Contains(t, allWarnings(t, resp), "no longer in store")
}

// The store has not been inventoried since the add job: keep the state and warn (no false removal).
func TestUnitDeploymentRead_NoNewerInventoryKeepsState(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{
		inventoryRow(90), // before the deployment
		managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""),
	}

	resp, before := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assertSameExceptTracking(t, before, resp.State)
	assert.Contains(t, allWarnings(t, resp), "not been inventoried since")
	assert.Equal(t, deploymentStatusConfirmed, trackingOf(t, resp.State).Status)
}

// Ids are ordered within a store but NOT across stores: a higher id of ANOTHER store's inventory must not
// count as "this store was inventoried after the deployment", and a failed inventory does not count either.
func TestUnitDeploymentRead_OtherStoresHigherIdAndFailedInventoryDoNotCount(t *testing.T) {
	f := &jobFake{}
	failed := inventoryRow(300)
	failed.Result = api.JobResultFailure
	f.history = []api.JobHistoryEntry{
		managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""),
		otherStoreInventoryRow(9000),
		failed,
	}

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, resp.State.Raw.IsNull(), "no evidence from this store: the deployment must be kept")
	assert.Contains(t, allWarnings(t, resp), "not been inventoried since")
}

// Interleaved ids: this store's own newer row is found even behind other stores' rows.
func TestUnitDeploymentRead_InterleavedStoresStillFindsOwnNewerRow(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{
		managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""),
		inventoryRow(101),
		otherStoreInventoryRow(5),
		otherStoreInventoryRow(9000),
	}

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	assert.True(t, resp.State.Raw.IsNull())
}

// A pending job that has not produced a history row yet: kept as pending, never reported removed, even
// though the store was inventoried in the meantime (that inventory predates the job).
func TestUnitDeploymentRead_JobStillQueuedKeepsPendingEvenWithOtherInventories(t *testing.T) {
	f := &jobFake{}
	f.queue("job-add")
	f.history = []api.JobHistoryEntry{inventoryRow(500)}

	resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, resp.State.Raw.IsNull())
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "queued")
}

// The job's row appears later: success records the baseline, failure moves the status to failed.
func TestUnitDeploymentRead_JobOutcomeIsRecordedWhenItsRowAppears(t *testing.T) {
	succeeded := &jobFake{}
	succeeded.history = []api.JobHistoryEntry{managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, "")}
	resp, _ := readWith(t, context.Background(), succeeded.server(t), tracked(deploymentStatusPending, "job-add", 0))
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State),
		"success without the certificate in the store stays pending, with the baseline recorded")
	assert.False(t, resp.State.Raw.IsNull())

	failed := &jobFake{}
	failed.history = []api.JobHistoryEntry{managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "boom")}
	resp, _ = readWith(t, context.Background(), failed.server(t), tracked(deploymentStatusPending, "job-add", 0))
	assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "boom")

	retrying := &jobFake{}
	retrying.queue("job-add")
	retrying.history = []api.JobHistoryEntry{managementRow(90, "job-add", api.JobStatusCompletedWillRetry, api.JobResultFailure, "again")}
	resp, _ = readWith(t, context.Background(), retrying.server(t), tracked(deploymentStatusPending, "job-add", 0))
	assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status, "a job that will be retried stays pending")
}

// The job lists are unreadable: nothing can be concluded, so the deployment is kept (never removed).
func TestUnitDeploymentRead_UnreadableJobListsKeepTheDeployment(t *testing.T) {
	f := &jobFake{jobsStatus: http.StatusInternalServerError}

	resp, before := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusConfirmed, "job-add", 100))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assertSameExceptTracking(t, before, resp.State)
	assert.Contains(t, allWarnings(t, resp), "could not be read")
}

// Read never submits anything.
func TestUnitDeploymentRead_NeverSubmitsAJob(t *testing.T) {
	for name, st := range map[string]CommandCertificateDeployment{
		"legacy":    deploymentPlanFor(),
		"pending":   tracked(deploymentStatusPending, "job-add", 0),
		"confirmed": tracked(deploymentStatusConfirmed, "job-add", 100),
	} {
		f := &jobFake{}
		f.history = []api.JobHistoryEntry{inventoryRow(500)}
		_, _ = readWith(t, context.Background(), f.server(t), st)
		assert.Zero(t, f.log.count(http.MethodPost, ""), name)
		assert.Zero(t, f.postCount("Add")+f.postCount("Remove"), name)
	}
}

// ---- Read: legacy state (created before job tracking) ----

// Absent, and the store has a successful inventory on record: reported removed (the old rule, made safe).
func TestUnitDeploymentRead_LegacyAbsentWithInventoryOnRecordReportsRemoved(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{inventoryRow(10)}

	resp, _ := readWith(t, context.Background(), f.server(t), deploymentPlanFor())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull())
}

// Absent, but another store's inventory is all that exists: kept.
func TestUnitDeploymentRead_LegacyAbsentWithOnlyOtherStoresInventoryIsKept(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{otherStoreInventoryRow(10)}

	resp, _ := readWith(t, context.Background(), f.server(t), deploymentPlanFor())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.False(t, resp.State.Raw.IsNull())
	assert.Contains(t, allWarnings(t, resp), "no successful inventory job of the store was found")
}

// Present: the newest successful inventory row is recorded as the baseline, and the status becomes confirmed.
func TestUnitDeploymentRead_LegacyPresentRecordsTheLatestInventoryRowAsBaseline(t *testing.T) {
	f := &jobFake{}
	f.listCertificate()
	f.history = []api.JobHistoryEntry{inventoryRow(10), inventoryRow(40), otherStoreInventoryRow(90)}

	resp, before := readWith(t, context.Background(), f.server(t), deploymentPlanFor())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assertSameExceptTracking(t, before, resp.State)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, HistoryID: 40}, trackingOf(t, resp.State))
}

// After the baseline is recorded the normal rule applies: an inventory that is not newer than the
// baseline keeps the deployment, a newer one that lacks the certificate removes it.
func TestUnitDeploymentRead_LegacyBaselineThenNormalRule(t *testing.T) {
	f := &jobFake{}
	f.history = []api.JobHistoryEntry{inventoryRow(40)}
	st := tracked(deploymentStatusConfirmed, "", 40)

	resp, _ := readWith(t, context.Background(), f.server(t), st)
	assert.False(t, resp.State.Raw.IsNull(), "no inventory newer than the baseline yet")

	f.history = append(f.history, inventoryRow(41))
	resp, _ = readWith(t, context.Background(), f.server(t), st)
	assert.True(t, resp.State.Raw.IsNull(), "a newer inventory lacks the certificate")
}

// Existing state (attributes null) must produce no plan diff: the new attributes are computed, not
// configurable, and carry no plan modifier that could mark them unknown without a config change.
func TestUnitDeploymentSchema_JobTrackingAttributesAreComputedOnly(t *testing.T) {
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(context.Background())
	require.False(t, d.HasError())
	for _, name := range []string{"deployment_status", "last_job_id", "last_job_history_id"} {
		a, ok := schema.Attributes[name]
		require.True(t, ok, name)
		assert.True(t, a.Computed, name)
		assert.False(t, a.Optional || a.Required, "%s must not be configurable, so null in existing state is not a diff", name)
		assert.Empty(t, a.PlanModifiers, name)
	}
	f, ok := schema.Attributes["fail_on_job_failure"]
	require.True(t, ok)
	assert.True(t, f.Optional)
	assert.False(t, f.Computed, "an unset fail_on_job_failure must stay null (no diff against existing state)")
	assert.Contains(t, schema.Attributes["deployment_timeout"].Description, "fail_on_job_failure")
}

// State written by an earlier provider version has none of the new attributes. The framework's state
// upgrade must read it as null for them (not fail), and a Read of it must not touch anything else.
func TestUnitDeploymentState_WrittenBeforeJobTrackingReadsAsNullAttributes(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	old := `{"id":"abc","certificate_id":7,"certificate_store_id":"store-1","certificate_alias":"alias","key_password":null,` +
		`"job_parameters":null,"overwrite":null,"redeploy":null,"include_private_key":null,"skip_removal":null,"deployment_timeout":"90m"}`

	v, err := (&tfprotov6.RawState{JSON: []byte(old)}).Unmarshal(schema.TerraformType(ctx))
	require.NoError(t, err, "state without the new attributes must still load")

	st := tfsdk.State{Schema: schema, Raw: v}
	m := stateModel(t, st)
	assert.True(t, m.DeploymentStatus.Null && m.LastJobID.Null && m.LastJobHistoryID.Null && m.FailOnJobFailure.Null)
	assert.Equal(t, "90m", m.DeploymentTimeout.Value)
	assert.True(t, trackingFromModel(m).isLegacy())
}

// ---- job lookups ----

func TestUnitObserveJob_Phases(t *testing.T) {
	cases := map[string]struct {
		scheduled []api.ScheduledJob
		history   []api.JobHistoryEntry
		want      jobPhase
	}{
		"queued, no row":        {scheduled: []api.ScheduledJob{{Id: "job-1"}}, want: jobPhaseQueued},
		"left the list, no row": {want: jobPhaseQueued},
		"retrying":              {scheduled: []api.ScheduledJob{{Id: "job-1"}}, history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusCompletedWillRetry, api.JobResultFailure, "")}, want: jobPhaseRetrying},
		"in process":            {history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusInProcess, api.JobResultUnknown, "")}, want: jobPhaseRunning},
		"succeeded":             {history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusCompleted, api.JobResultSuccess, "")}, want: jobPhaseSucceeded},
		"warning is success":    {history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusCompleted, api.JobResultWarning, "")}, want: jobPhaseSucceeded},
		"failed":                {history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusCompleted, api.JobResultFailure, "")}, want: jobPhaseFailed},
		"failure while still queued is not final": {scheduled: []api.ScheduledJob{{Id: "job-1"}}, history: []api.JobHistoryEntry{managementRow(1, "job-1", api.JobStatusCompleted, api.JobResultFailure, "")}, want: jobPhaseQueued},
		"newest attempt wins": {history: []api.JobHistoryEntry{
			managementRow(1, "job-1", api.JobStatusCompletedWillRetry, api.JobResultFailure, ""),
			managementRow(2, "job-1", api.JobStatusCompleted, api.JobResultSuccess, ""),
		}, want: jobPhaseSucceeded},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := newJobsTLSServer(t, tc.scheduled, tc.history)
			obs, err := observeJob(newTemplateTestClient(srv), "job-1")
			require.NoError(t, err)
			assert.Equal(t, tc.want, obs.Phase)
		})
	}
}

func TestUnitObserveJob_RejectsNonGuidJobIds(t *testing.T) {
	srv := newJobsTLSServer(t, nil, nil)
	_, err := observeJob(newTemplateTestClient(srv), `x" OR JobId -ne "`)
	require.Error(t, err, "a job id is never put into a query unless it is a GUID")
}

func TestUnitScheduledJobsScanStopsWhenTheServerIgnoresThePageNumber(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		// Always the same full page, whatever PageReturned says.
		rows := make([]api.ScheduledJob, scheduledJobsPageSize)
		for i := range rows {
			rows[i] = api.ScheduledJob{Id: "same"}
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	t.Cleanup(srv.Close)

	_, err := listScheduledJobs(newTemplateTestClient(srv), func(api.ScheduledJob) bool { return false }, false)

	require.NoError(t, err)
	assert.LessOrEqual(t, calls, 2, "an identical page must end the scan")
}

func TestUnitLatestSuccessfulInventoryRow_PagesPastOtherStoresAndStopsAtTheBound(t *testing.T) {
	// 150 newer rows of other stores, then this store's row: found on page 2.
	var history []api.JobHistoryEntry
	history = append(history, inventoryRow(7))
	for i := 0; i < 150; i++ {
		history = append(history, otherStoreInventoryRow(int64(1000+i)))
	}
	srv := newJobsTLSServer(t, nil, history)
	row, err := latestSuccessfulInventoryRow(newTemplateTestClient(srv), storeIdentity{ClientMachine: fakeStoreMachine, StorePath: fakeStorePath})
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.EqualValues(t, 7, row.JobHistoryId)

	// None of this store's rows: nil after the scan.
	srv = newJobsTLSServer(t, nil, history[1:])
	row, err = latestSuccessfulInventoryRow(newTemplateTestClient(srv), storeIdentity{ClientMachine: fakeStoreMachine, StorePath: fakeStorePath})
	require.NoError(t, err)
	assert.Nil(t, row)
}

func TestUnitTrackingModelRoundTrip(t *testing.T) {
	var m CommandCertificateDeployment
	deploymentTracking{}.apply(&m)
	assert.True(t, m.DeploymentStatus.Null && m.LastJobID.Null && m.LastJobHistoryID.Null, "nothing recorded is null, never unknown")
	assert.True(t, trackingFromModel(m).isLegacy())

	deploymentTracking{Status: "pending", JobID: "j", HistoryID: 5}.apply(&m)
	assert.Equal(t, deploymentTracking{Status: "pending", JobID: "j", HistoryID: 5}, trackingFromModel(m))
	assert.False(t, trackingFromModel(m).isLegacy())

	// An unknown (plan) value reads as not recorded.
	m.LastJobID = types.String{Unknown: true}
	assert.Empty(t, trackingFromModel(m).JobID)
}

func TestUnitIsManagementJobExists(t *testing.T) {
	assert.True(t, isManagementJobExists(&api.CommandError{Message: "x", FailedOperationCodes: []string{"0xA011000D"}}))
	assert.True(t, isManagementJobExists(&api.CommandError{Message: "x", ErrorCode: "0xa011000d"}))
	assert.True(t, isManagementJobExists(assertError("plain text mentioning 0xA011000D")))
	assert.False(t, isManagementJobExists(&api.CommandError{Message: "x", FailedOperationCodes: []string{"0xA011000F"}}))
	assert.False(t, isManagementJobExists(nil))
}

type assertError string

func (e assertError) Error() string { return string(e) }
