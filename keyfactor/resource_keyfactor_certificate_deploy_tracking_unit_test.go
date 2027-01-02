package keyfactor

import (
	"context"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a wait records as last_job_history_id. The row is the freshness baseline of Read and also what tells Read that
// the job has been dealt with, so it is recorded only once the job has completed. A job that is still queued,
// running or being retried when the wait ends records none: recording its row made Read stop looking at the job,
// and a job that failed for good afterwards stayed "pending" for ever.
func TestUnitStoreJobWait_TrackingRecordsTheHistoryRowOnlyOnceTheJobCompleted(t *testing.T) {
	row := managementRow(100, "job-add", api.JobStatusInProcess, api.JobResultUnknown, "")
	tests := []struct {
		name  string
		phase jobPhase
		row   *api.JobHistoryEntry
		want  int64
	}{
		{"queued, no row yet", jobPhaseQueued, nil, 0},
		{"queued with a row of an earlier attempt", jobPhaseQueued, &row, 0},
		{"running", jobPhaseRunning, &row, 0},
		{"being retried", jobPhaseRetrying, &row, 0},
		{"succeeded", jobPhaseSucceeded, &row, 100},
		{"finally failed", jobPhaseFailed, &row, 100},
		{"job lists unreadable (no observation at all)", jobPhaseQueued, nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &storeJobWait{jobID: "job-add", Phase: tc.phase, Row: tc.row}
			got := w.tracking(deploymentStatusPending)
			assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: tc.want}, got)
		})
	}
}

// A wait that ends while the job is running (or being retried) records the deployment pending with NO history row.
// A later refresh looks at the job again: when it has failed for good the deployment becomes "failed" with a warning
// naming the job and its message, never an error, and the deployment is kept (it was never confirmed, so nothing is
// redeployed). This holds whatever fail_on_job_failure says.
func TestUnitDeploymentCreate_WaitEndsWhileJobIsRunningThenLaterFinalFailureIsRecordedFailed(t *testing.T) {
	tests := []struct {
		name string
		row  api.JobHistoryEntry // what the job has when the wait ends
	}{
		{"running", managementRow(90, "job-add", api.JobStatusInProcess, api.JobResultUnknown, "")},
		{"being retried", managementRow(90, "job-add", api.JobStatusCompletedWillRetry, api.JobResultFailure, "temporary trouble")},
	}
	for _, failOn := range []bool{false, true} {
		for _, tc := range tests {
			name := tc.name
			if failOn {
				name += ", fail_on_job_failure"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				f := &jobFake{}
				row := tc.row
				f.onSubmit = func(f *jobFake, kind, id string) { f.history = append(f.history, row) }
				srv := f.server(t)

				plan := planWith("150ms")
				if failOn {
					plan = withFailOnJobFailure(plan)
				}
				created := createWith(t, ctx, srv, plan)

				require.False(t, created.Diagnostics.HasError(), "%v", created.Diagnostics)
				assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, created.State),
					"a job that has not completed records no history row")

				// The job then fails for good (a newer row of the same job).
				f.mu.Lock()
				f.finish("job-add", managementRow(91, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
				f.mu.Unlock()
				read, _ := readWith(t, ctx, srv, stateModel(t, created.State))

				require.False(t, read.Diagnostics.HasError(), "a failed job is never an error on refresh: %v", read.Diagnostics)
				require.False(t, read.State.Raw.IsNull(), "the deployment is kept")
				assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 91}, trackingOf(t, read.State))
				assert.False(t, deploymentInventoryConfirmed(stateModel(t, read.State)))
				w := allWarnings(t, read)
				assert.Contains(t, w, "job-add")
				assert.Contains(t, w, "cannot update the secret")

				// And it stays reported as failed (not pending, not removed) on the refreshes after that.
				again, _ := readWith(t, ctx, srv, stateModel(t, read.State))
				require.False(t, again.Diagnostics.HasError(), "%v", again.Diagnostics)
				assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 91}, trackingOf(t, again.State))
			})
		}
	}
}

// The same wait, but the job later SUCCEEDS and the store lists the certificate: the next refresh confirms through
// the store contents as usual, and records the job's row as the freshness baseline.
func TestUnitDeploymentCreate_WaitEndsWhileJobIsRunningThenLaterSuccessIsConfirmed(t *testing.T) {
	ctx := context.Background()
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.history = append(f.history, managementRow(90, id, api.JobStatusInProcess, api.JobResultUnknown, ""))
	}
	srv := f.server(t)

	created := createWith(t, ctx, srv, planWith("150ms"))
	require.False(t, created.Diagnostics.HasError(), "%v", created.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, created.State))

	f.mu.Lock()
	f.finish("job-add", managementRow(91, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
	f.listCertificate()
	f.mu.Unlock()
	read, _ := readWith(t, ctx, srv, stateModel(t, created.State))

	require.False(t, read.Diagnostics.HasError(), "%v", read.Diagnostics)
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 91}, trackingOf(t, read.State))
	assert.True(t, deploymentInventoryConfirmed(stateModel(t, read.State)), "listed in the store: inventory_confirmed")
	assert.Empty(t, read.Diagnostics.Warnings(), allWarnings(t, read))
}

// The job later succeeds but the store does not list the certificate yet. The row it completed with is recorded as the
// baseline (so the freshness rule works from the job's own row), the deployment is kept pending with a warning, and a
// newer inventory that still lacks the certificate does not report it removed: it was never confirmed.
func TestUnitDeploymentCreate_WaitEndsWhileJobIsRunningThenLaterSuccessNotListedKeepsBaseline(t *testing.T) {
	ctx := context.Background()
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.history = append(f.history, managementRow(90, id, api.JobStatusInProcess, api.JobResultUnknown, ""))
	}
	srv := f.server(t)

	created := createWith(t, ctx, srv, planWith("150ms"))
	require.False(t, created.Diagnostics.HasError(), "%v", created.Diagnostics)

	f.mu.Lock()
	f.finish("job-add", managementRow(91, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
	f.mu.Unlock()
	first, _ := readWith(t, ctx, srv, stateModel(t, created.State))

	require.False(t, first.Diagnostics.HasError(), "%v", first.Diagnostics)
	require.False(t, first.State.Raw.IsNull())
	assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 91}, trackingOf(t, first.State))
	assert.Contains(t, allWarnings(t, first), "not been inventoried since")

	f.mu.Lock()
	f.history = append(f.history, inventoryRow(92)) // an inventory after the job that still lacks the certificate
	f.mu.Unlock()
	second, _ := readWith(t, ctx, srv, stateModel(t, first.State))

	require.False(t, second.Diagnostics.HasError(), "%v", second.Diagnostics)
	require.False(t, second.State.Raw.IsNull(), "never confirmed, so never reported removed")
	assert.Equal(t, deploymentStatusPending, trackingOf(t, second.State).Status)
	assert.Contains(t, allWarnings(t, second), "inventory_confirmed")
}

// The cases that already recorded the right thing keep doing so: a wait that ends before the job has a row, and a
// wait that is skipped, record no row; a job that completed during the wait records its own row.
func TestUnitDeploymentCreate_HistoryRowIsRecordedOnlyForACompletedJob(t *testing.T) {
	t.Run("expired while the job is still queued with no row", func(t *testing.T) {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
		resp := createWith(t, context.Background(), f.server(t), planWith("120ms"))
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
	})
	t.Run("completed during the wait and confirmed", func(t *testing.T) {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
		f.completeOnPoll(2, "job-add", 100, true)
		resp := createWith(t, context.Background(), f.server(t), planWith("1m"))
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
	t.Run("completed with success but not listed", func(t *testing.T) {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
		f.completeOnPoll(1, "job-add", 100, false)
		resp := createWith(t, context.Background(), f.server(t), planWith("150ms"))
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
	t.Run("finally failed during the wait", func(t *testing.T) {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 2 {
				f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "x"))
			}
		}
		resp := createWith(t, context.Background(), f.server(t), planWith("1m"))
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
}
