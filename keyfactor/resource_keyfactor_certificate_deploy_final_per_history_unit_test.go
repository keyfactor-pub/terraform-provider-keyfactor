package keyfactor

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Command makes a management job final in JobHistory (Status Completed, Result Success, Warning or Failure)
// but can keep listing it in ScheduledJobs for hours or days (seen on Command 25.5.1 and 26.2.2). A listed job
// counts as final when its newest JobHistory row is Completed AND that row ended after the listing was
// requested (the listing's Requested is strictly before the row's OperationEnd): then the listing is a leftover
// of the attempt the row records. When either timestamp is missing or unparseable, or the request is not older
// than the row (a retried job), a listed job is still queued.
// These tests pin that rule everywhere the provider decides a job is pending: observeJob, the Create wait,
// Read, and Delete (a removal refused because of a job that history shows as completed).

// Timestamps as Command formats them (RFC 3339, UTC; Requested has fractional seconds, history is minute-granular),
// taken from the kind-lab case that exposed this: deploy job 8cef3ee8 was requested at 20:22:02Z and its
// Completed/Success history row ends at 20:26Z, while ScheduledJobs still listed it 2.5 hours later.
const (
	jobRequestedAt = "2026-12-14T20:22:02.1230000Z"
	jobEndedAt     = "2026-12-14T20:26:00Z"
)

// queueListed lists the job in ScheduledJobs the way Command does, with a Requested timestamp.
func (f *jobFake) queueListed(jobID string) {
	f.scheduled = append(f.scheduled, api.ScheduledJob{
		Id: jobID, Target: fakeStoreTarget, JobType: "K8SSecretManagement", Requested: jobRequestedAt,
	})
}

// recordResultKeepingJobListed gives the job a JobHistory row that ended after the job was requested, as Command
// does when it completes, and leaves it in ScheduledJobs, as Command also does.
func (f *jobFake) recordResultKeepingJobListed(row api.JobHistoryEntry) {
	if row.OperationEnd == "" {
		row.OperationEnd = jobEndedAt
	}
	f.history = append(f.history, row)
}

// withDeadline returns a context that fails a test that waits for a bound far in the future (a regression
// to "listed means pending") instead of letting it run into that bound.
func withDeadline(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// ---- observeJob: the phase of a job from its newest history row, listed or not ----

func TestUnitObserveJob_FinalPerHistoryWhetherOrNotListed(t *testing.T) {
	listed := []api.ScheduledJob{{Id: "job-1", Requested: jobRequestedAt}}
	row := func(id int64, status, result int) api.JobHistoryEntry {
		r := managementRow(id, "job-1", status, result, "")
		r.OperationEnd = jobEndedAt
		return r
	}
	cases := []struct {
		name      string
		scheduled []api.ScheduledJob
		history   []api.JobHistoryEntry
		want      jobPhase
		wantRowID int64
	}{
		{"success, still listed", listed, []api.JobHistoryEntry{row(7, api.JobStatusCompleted, api.JobResultSuccess)}, jobPhaseSucceeded, 7},
		{"warning, still listed", listed, []api.JobHistoryEntry{row(7, api.JobStatusCompleted, api.JobResultWarning)}, jobPhaseSucceeded, 7},
		{"failure, still listed", listed, []api.JobHistoryEntry{row(7, api.JobStatusCompleted, api.JobResultFailure)}, jobPhaseFailed, 7},
		{"success, not listed", nil, []api.JobHistoryEntry{row(7, api.JobStatusCompleted, api.JobResultSuccess)}, jobPhaseSucceeded, 7},
		{"failure, not listed", nil, []api.JobHistoryEntry{row(7, api.JobStatusCompleted, api.JobResultFailure)}, jobPhaseFailed, 7},
		{"will retry, listed", listed, []api.JobHistoryEntry{row(7, api.JobStatusCompletedWillRetry, api.JobResultFailure)}, jobPhaseRetrying, 7},
		{"will retry, not listed", nil, []api.JobHistoryEntry{row(7, api.JobStatusCompletedWillRetry, api.JobResultFailure)}, jobPhaseRetrying, 7},
		{"no history, listed", listed, nil, jobPhaseQueued, 0},
		{"no history, not listed", nil, nil, jobPhaseQueued, 0},
		{"in process, listed", listed, []api.JobHistoryEntry{row(7, api.JobStatusInProcess, api.JobResultUnknown)}, jobPhaseQueued, 7},
		{"in process, not listed", nil, []api.JobHistoryEntry{row(7, api.JobStatusInProcess, api.JobResultUnknown)}, jobPhaseRunning, 7},
		{"newest row wins: retry then success, listed", listed, []api.JobHistoryEntry{
			row(6, api.JobStatusCompletedWillRetry, api.JobResultFailure),
			row(7, api.JobStatusCompleted, api.JobResultSuccess),
		}, jobPhaseSucceeded, 7},
		{"newest row wins whatever order the rows come in", listed, []api.JobHistoryEntry{
			row(7, api.JobStatusCompleted, api.JobResultSuccess),
			row(6, api.JobStatusCompletedWillRetry, api.JobResultFailure),
		}, jobPhaseSucceeded, 7},
		{"newest row wins: a final failure that was retried again, listed", listed, []api.JobHistoryEntry{
			row(6, api.JobStatusCompleted, api.JobResultFailure),
			row(7, api.JobStatusCompletedWillRetry, api.JobResultFailure),
		}, jobPhaseRetrying, 7},
		{"newest row wins: a newer attempt is running, listed", listed, []api.JobHistoryEntry{
			row(6, api.JobStatusCompleted, api.JobResultFailure),
			row(7, api.JobStatusInProcess, api.JobResultUnknown),
		}, jobPhaseQueued, 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newJobsTLSServer(t, tc.scheduled, tc.history)
			obs, err := observeJob(newTemplateTestClient(srv), "job-1")
			require.NoError(t, err)
			assert.Equal(t, tc.want, obs.Phase)
			if tc.wantRowID == 0 {
				assert.Nil(t, obs.Row)
			} else if assert.NotNil(t, obs.Row) {
				assert.Equal(t, tc.wantRowID, obs.Row.JobHistoryId)
			}
		})
	}
}

// ---- Create: the wait ----

// (a) The job completes with Success and Command keeps listing it. That is final: the wait ends as soon as
// the store shows the certificate (it does not run into deployment_timeout), and the job's history row is
// recorded.
func TestUnitDeploymentCreate_CompletedSuccessButStillListedIsFinalAndEndsTheWait(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.listCertificate()
		}
	}
	ctx := withDeadline(t, 30*time.Second)

	resp := createWith(t, ctx, f.server(t), planWith("5s"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State),
		"the completed job is final, so its history row is recorded")
	require.Len(t, f.scheduled, 1, "the fake must still list the job: that is the condition under test")
	assert.Equal(t, "job-add", f.scheduled[0].Id)
}

// (a) Same, when the certificate never shows: a store inventory that ran after the job (twice) ends the wait
// early with the "succeeded but not in the inventory" outcome, instead of waiting for a job that already
// completed to leave ScheduledJobs.
func TestUnitDeploymentCreate_CompletedSuccessStillListedAndAbsentEndsEarlyAsPending(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.history = append(f.history, inventoryRow(101))
		}
	}
	ctx := withDeadline(t, 30*time.Second)

	resp := createWith(t, ctx, f.server(t), planWith("1h"))

	require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "not in the store inventory")
}

// (b) The job completes with Failure and Command keeps listing it. That is a final failure, recorded as
// failed with the row and a warning that names the job and its message.
func TestUnitDeploymentCreate_CompletedFailureButStillListedIsAFinalFailure(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}
	}
	ctx := withDeadline(t, 30*time.Second)

	resp := createWith(t, ctx, f.server(t), planWith("5s"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	w := allWarnings(t, resp)
	assert.Contains(t, w, "job-add")
	assert.Contains(t, w, "cannot update the secret")
	assert.Contains(t, w, "A Command admin may retry")
	require.Len(t, f.scheduled, 1, "the fake must still list the job")
}

// (b) With fail_on_job_failure the same final failure is an ERROR and Create writes no state.
func TestUnitDeploymentCreate_CompletedFailureButStillListedHonoursFailOnJobFailure(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
	f.onPoll = func(f *jobFake, n int) {
		if n == 2 {
			f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}
	}
	ctx := withDeadline(t, 30*time.Second)

	resp := createWith(t, ctx, f.server(t), withFailOnJobFailure(planWith("5s")))

	require.True(t, resp.Diagnostics.HasError())
	e := allErrors(t, resp)
	assert.Contains(t, e, "job-add")
	assert.Contains(t, e, "cannot update the secret")
	assert.True(t, resp.State.Raw.IsNull(), "no state may be written; the next apply adopts the certificate if it landed")
}

// (c) CompletedWillRetry while listed is not final: no history row is recorded, the status stays pending and
// fail_on_job_failure does not apply.
func TestUnitDeploymentCreate_CompletedWillRetryWhileListedIsNotFinal(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.queueListed(id)
		f.recordResultKeepingJobListed(managementRow(90, id, api.JobStatusCompletedWillRetry, api.JobResultFailure, "retry me"))
	}

	resp := createWith(t, context.Background(), f.server(t), withFailOnJobFailure(planWith("150ms")))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State),
		"a job that will be retried records no history row")
	assert.Contains(t, allWarnings(t, resp), "will retry it: retry me")
}

// (d) No history row and listed: still queued, pending, no history row recorded.
func TestUnitDeploymentCreate_ListedWithoutHistoryStaysQueued(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	assert.Contains(t, allWarnings(t, resp), "queued")
}

// ---- Read ----

// Read records the history row of a job that completed but is still listed, and moves a failed one to failed.
func TestUnitDeploymentRead_CompletedJobStillListedIsFinal(t *testing.T) {
	t.Run("success is recorded as the baseline, status stays pending until the store shows the certificate", func(t *testing.T) {
		f := &jobFake{}
		f.queueListed("job-add")
		f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
		f.history = append(f.history, inventoryRow(90)) // an older inventory does not count

		resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.False(t, resp.State.Raw.IsNull())
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
	t.Run("success while the certificate is in the store confirms and records the row", func(t *testing.T) {
		f := &jobFake{}
		f.listCertificate()
		f.queueListed("job-add")
		f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))

		resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
	t.Run("failure moves the status to failed", func(t *testing.T) {
		f := &jobFake{}
		f.queueListed("job-add")
		f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "boom"))

		resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "boom")
	})
	t.Run("will retry stays pending with no row recorded", func(t *testing.T) {
		f := &jobFake{}
		f.queueListed("job-add")
		f.recordResultKeepingJobListed(managementRow(90, "job-add", api.JobStatusCompletedWillRetry, api.JobResultFailure, "again"))

		resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	})
	t.Run("no history row and listed stays queued", func(t *testing.T) {
		f := &jobFake{}
		f.queueListed("job-add")

		resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "queued")
	})
}

// ---- Delete ----

// staleAddJobFake is a store whose deployment job completed (history row 100, Success) and is still listed.
func staleAddJobFake() *jobFake {
	f := &jobFake{}
	f.listCertificate()
	f.queueListed("job-add")
	f.recordResultKeepingJobListed(managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
	return f
}

// removalAcceptedFromTheSecondRequest refuses the first removal with 0xA011000D and accepts later ones; the
// accepted removal job completes on its first poll and takes the certificate out of the store.
func removalAcceptedFromTheSecondRequest(f *jobFake) {
	f.removeResp = func(f *jobFake) (int, string) {
		if len(f.posts) == 1 { // the request being answered is already counted
			return http.StatusBadRequest, alreadyPendingBody
		}
		return 0, ""
	}
	f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
	done := false
	f.onPoll = func(f *jobFake, n int) {
		if len(f.posts) >= 2 && !done {
			done = true
			f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.unlistCertificate()
		}
	}
}

// (e) Command refuses the removal, and the only job it could mean is the deployment job that history shows as
// completed although Command still lists it. That job is not pending, so it does not block the removal: the
// removal is submitted again and followed to completion.
func TestUnitDeploymentDelete_CompletedAddJobStillListedDoesNotBlockRemoval(t *testing.T) {
	f := staleAddJobFake()
	removalAcceptedFromTheSecondRequest(f)
	ctx := withDeadline(t, 30*time.Second)

	resp := deleteWith(t, ctx, f.server(t), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.NotContains(t, allErrors(t, resp), "still pending")
	assert.True(t, resp.State.Raw.IsNull(), "the removal completed, so the deployment leaves state")
	assert.Equal(t, 2, f.postCount("Remove"), "refused once, then submitted again")
}

// (e) Other listed jobs of the store that history shows as completed do not count as pending either, so they
// neither get waited on nor make the pending job ambiguous.
func TestUnitDeploymentDelete_OtherCompletedListedJobsAreNotCandidates(t *testing.T) {
	f := staleAddJobFake()
	f.queueListed("job-unrelated")
	f.recordResultKeepingJobListed(managementRow(60, "job-unrelated", api.JobStatusCompleted, api.JobResultFailure, ""))
	removalAcceptedFromTheSecondRequest(f)
	ctx := withDeadline(t, 30*time.Second)

	resp := deleteWith(t, ctx, f.server(t), deleteState())

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull())
	assert.Equal(t, 2, f.postCount("Remove"))
}

// (e) Command keeps refusing: the deployment is kept and the error says what is true, that the deployment job
// completed per its history and that Command still lists it. It does not claim the job is pending, and the
// removal is submitted once more only.
func TestUnitDeploymentDelete_RefusedAgainWhileCompletedAddJobIsListedExplainsIt(t *testing.T) {
	f := staleAddJobFake()
	f.removeResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }

	resp := deleteWith(t, withDeadline(t, 30*time.Second), f.server(t), deleteState())

	require.True(t, resp.Diagnostics.HasError())
	e := allErrors(t, resp)
	assert.Contains(t, e, "job-add")
	assert.Contains(t, e, "completed")
	assert.False(t, strings.Contains(e, "still pending"), "the job is not pending: %s", e)
	assert.False(t, resp.State.Raw.IsNull(), "the deployment must be kept")
	assert.Equal(t, 2, f.postCount("Remove"), "one retry, no loop")
}

// A job that failed an attempt and will be retried is pending: it still blocks the removal.
func TestUnitDeploymentDelete_RetryingAddJobStillBlocksRemoval(t *testing.T) {
	f := &jobFake{}
	f.queueListed("job-add")
	f.recordResultKeepingJobListed(managementRow(90, "job-add", api.JobStatusCompletedWillRetry, api.JobResultFailure, "again"))
	f.removeResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }
	st := tracked(deploymentStatusPending, "job-add", 0)
	st.DeploymentTimeout = deleteState().DeploymentTimeout

	resp := deleteWith(t, context.Background(), f.server(t), st)

	require.True(t, resp.Diagnostics.HasError())
	assert.Contains(t, allErrors(t, resp), "still pending")
	assert.False(t, resp.State.Raw.IsNull())
	assert.Equal(t, 1, f.postCount("Remove"), "a pending job is waited on or reported, never retried around")
}

// ---- the narrowing: a listed job is final only when it was requested before its Completed row ended ----

// managementRowEndedAt is a management history row with the given OperationEnd.
func managementRowEndedAt(id int64, jobID string, status, result int, end string) api.JobHistoryEntry {
	r := managementRow(id, jobID, status, result, "")
	r.OperationEnd = end
	return r
}

func TestUnitObserveJob_ListedCompletedJobIsFinalOnlyWhenRequestedBeforeItsRowEnded(t *testing.T) {
	const (
		success = api.JobResultSuccess
		failure = api.JobResultFailure
	)
	cases := []struct {
		name      string
		listed    bool
		requested string
		ended     string
		status    int
		result    int
		want      jobPhase
	}{
		{"kind lab 8cef3ee8: requested 20:22:02Z, ended 20:26Z, success", true, jobRequestedAt, jobEndedAt, api.JobStatusCompleted, success, jobPhaseSucceeded},
		{"requested before the end, warning", true, jobRequestedAt, jobEndedAt, api.JobStatusCompleted, api.JobResultWarning, jobPhaseSucceeded},
		{"requested before the end, failure", true, jobRequestedAt, jobEndedAt, api.JobStatusCompleted, failure, jobPhaseFailed},
		{"offsets are honoured: 12:22:02-08:00 is 20:22:02Z", true, "2026-12-14T12:22:02-08:00", jobEndedAt, api.JobStatusCompleted, success, jobPhaseSucceeded},
		{"requested after the end: the job was queued again (retried), success row", true, "2026-12-14T20:30:00Z", jobEndedAt, api.JobStatusCompleted, success, jobPhaseQueued},
		{"requested after the end: the job was queued again (retried), failure row", true, "2026-12-14T20:30:00Z", jobEndedAt, api.JobStatusCompleted, failure, jobPhaseQueued},
		{"offsets are honoured: 12:30:00-08:00 is 20:30:00Z, after the end", true, "2026-12-14T12:30:00-08:00", jobEndedAt, api.JobStatusCompleted, success, jobPhaseQueued},
		{"requested at the very instant of the end is not strictly before", true, jobEndedAt, jobEndedAt, api.JobStatusCompleted, success, jobPhaseQueued},
		{"Requested missing on the listing", true, "", jobEndedAt, api.JobStatusCompleted, success, jobPhaseQueued},
		{"OperationEnd missing on the row", true, jobRequestedAt, "", api.JobStatusCompleted, success, jobPhaseQueued},
		{"Requested unparseable", true, "yesterday", jobEndedAt, api.JobStatusCompleted, success, jobPhaseQueued},
		{"OperationEnd unparseable", true, jobRequestedAt, "soon", api.JobStatusCompleted, failure, jobPhaseQueued},
		{"timestamps without a zone are not trusted", true, "2026-12-14T20:22:02", "2026-12-14T20:26:00", api.JobStatusCompleted, success, jobPhaseQueued},
		{"not listed: no timestamps needed (success)", false, "", "", api.JobStatusCompleted, success, jobPhaseSucceeded},
		{"not listed: no timestamps needed (failure)", false, "", "", api.JobStatusCompleted, failure, jobPhaseFailed},
		{"will retry is retrying whatever the timestamps say", true, jobRequestedAt, jobEndedAt, api.JobStatusCompletedWillRetry, failure, jobPhaseRetrying},
		{"will retry is retrying when requested after the end too", true, "2026-12-14T20:30:00Z", jobEndedAt, api.JobStatusCompletedWillRetry, failure, jobPhaseRetrying},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var scheduled []api.ScheduledJob
			if tc.listed {
				scheduled = []api.ScheduledJob{{Id: "job-1", Requested: tc.requested}}
			}
			history := []api.JobHistoryEntry{managementRowEndedAt(7, "job-1", tc.status, tc.result, tc.ended)}

			obs, err := observeJob(newTemplateTestClient(newJobsTLSServer(t, scheduled, history)), "job-1")

			require.NoError(t, err)
			assert.Equal(t, tc.want, obs.Phase)
			if assert.NotNil(t, obs.Row) {
				assert.Equal(t, int64(7), obs.Row.JobHistoryId)
			}
		})
	}
}

// Create: the listing was requested after the Completed row ended, so the job was queued again. Not final: the
// wait runs to its bound, no history row is recorded, and the status stays pending.
func TestUnitDeploymentCreate_ListedJobRequestedAfterItsCompletedRowEndedStaysQueued(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.scheduled = append(f.scheduled, api.ScheduledJob{Id: id, Target: fakeStoreTarget, JobType: "K8SSecretManagement", Requested: "2026-12-14T20:30:00Z"})
		f.history = append(f.history, managementRowEndedAt(100, id, api.JobStatusCompleted, api.JobResultSuccess, jobEndedAt))
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State),
		"a job that was queued again is not final, so no history row is recorded")
	assert.Contains(t, allWarnings(t, resp), "queued")
}

// Create: the listing carries no Requested, so the listing cannot be shown to be a leftover: old behavior, queued.
func TestUnitDeploymentCreate_ListedJobWithoutRequestedStaysQueued(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.scheduled = append(f.scheduled, api.ScheduledJob{Id: id, Target: fakeStoreTarget, JobType: "K8SSecretManagement"})
		f.history = append(f.history, managementRowEndedAt(100, id, api.JobStatusCompleted, api.JobResultFailure, jobEndedAt))
	}

	resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
}

// Read: same rule for a refresh.
func TestUnitDeploymentRead_ListedCompletedRowNeedsRequestedBeforeItsEnd(t *testing.T) {
	for name, requested := range map[string]string{
		"requested after the end": "2026-12-14T20:30:00Z",
		"Requested missing":       "",
	} {
		t.Run(name, func(t *testing.T) {
			f := &jobFake{}
			f.scheduled = []api.ScheduledJob{{Id: "job-add", Target: fakeStoreTarget, JobType: "K8SSecretManagement", Requested: requested}}
			f.history = []api.JobHistoryEntry{managementRowEndedAt(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, jobEndedAt)}

			resp, _ := readWith(t, context.Background(), f.server(t), tracked(deploymentStatusPending, "job-add", 0))

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
			assert.Contains(t, allWarnings(t, resp), "queued")
		})
	}
}

// Delete: an add job that was queued again after its Completed row (retried) or whose Requested is missing is still
// pending, so it still blocks the removal and nothing is submitted a second time.
func TestUnitDeploymentDelete_ListedAddJobNotShownToBeFinishedStillBlocksRemoval(t *testing.T) {
	for name, requested := range map[string]string{
		"requested after the end": "2026-12-14T20:30:00Z",
		"Requested missing":       "",
	} {
		t.Run(name, func(t *testing.T) {
			f := &jobFake{}
			f.scheduled = []api.ScheduledJob{{Id: "job-add", Target: fakeStoreTarget, JobType: "K8SSecretManagement", Requested: requested}}
			f.history = []api.JobHistoryEntry{managementRowEndedAt(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, jobEndedAt)}
			f.removeResp = func(f *jobFake) (int, string) { return http.StatusBadRequest, alreadyPendingBody }

			resp := deleteWith(t, context.Background(), f.server(t), deleteState())

			require.True(t, resp.Diagnostics.HasError())
			assert.Contains(t, allErrors(t, resp), "still pending")
			assert.False(t, resp.State.Raw.IsNull())
			assert.Equal(t, 1, f.postCount("Remove"))
		})
	}
}
