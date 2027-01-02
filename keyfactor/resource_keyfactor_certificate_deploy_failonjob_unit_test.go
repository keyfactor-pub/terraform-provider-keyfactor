package keyfactor

import (
	"context"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resolveDeploymentWait is the one place that combines deployment_timeout and max_inventory_wait. Create, Update and
// Delete all read the wait from it, so this table is the contract of the two attributes.
func TestUnitResolveDeploymentWait(t *testing.T) {
	str := func(s string) types.String { return types.String{Value: s} }
	secs := func(n int64) types.Int64 { return types.Int64{Value: n} }
	nullStr, nullInt := types.String{Null: true}, types.Int64{Null: true}

	tests := []struct {
		name    string
		timeout types.String
		max     types.Int64
		want    deploymentWait
		wantErr string
	}{
		{
			name: "neither set: the 60m default", timeout: nullStr, max: nullInt,
			want: deploymentWait{Timeout: 60 * time.Minute, Source: waitSourceDeploymentTimeout},
		},
		{
			name: "deployment_timeout alone bounds the wait", timeout: str("90m"), max: nullInt,
			want: deploymentWait{Timeout: 90 * time.Minute, Source: waitSourceDeploymentTimeout},
		},
		{
			name: "max_inventory_wait > 0 replaces a LONGER deployment_timeout", timeout: str("10m"), max: secs(1),
			want: deploymentWait{Timeout: time.Second, Lenient: true, Source: waitSourceMaxInventoryWait},
		},
		{
			name: "max_inventory_wait > 0 replaces a SHORTER deployment_timeout", timeout: str("1s"), max: secs(1200),
			want: deploymentWait{Timeout: 1200 * time.Second, Lenient: true, Source: waitSourceMaxInventoryWait},
		},
		{
			name: "max_inventory_wait > 0 without deployment_timeout", timeout: nullStr, max: secs(30),
			want: deploymentWait{Timeout: 30 * time.Second, Lenient: true, Source: waitSourceMaxInventoryWait},
		},
		{
			name: "max_inventory_wait = 0 does not wait, whatever deployment_timeout is", timeout: str("10m"), max: secs(0),
			want: deploymentWait{Skip: true, Lenient: true, Source: waitSourceMaxInventoryWait},
		},
		{
			name: "max_inventory_wait = 0 without deployment_timeout", timeout: nullStr, max: secs(0),
			want: deploymentWait{Skip: true, Lenient: true, Source: waitSourceMaxInventoryWait},
		},
		{
			name: "an unknown max_inventory_wait is not a value: deployment_timeout applies", timeout: str("5m"), max: types.Int64{Unknown: true},
			want: deploymentWait{Timeout: 5 * time.Minute, Source: waitSourceDeploymentTimeout},
		},
		{name: "negative max_inventory_wait is refused", timeout: nullStr, max: secs(-1), wantErr: "max_inventory_wait must be at least 0"},
		{name: "deployment_timeout that is not a duration is refused", timeout: str("soon"), max: nullInt, wantErr: "soon"},
		{name: "deployment_timeout of zero is refused", timeout: str("0s"), max: nullInt, wantErr: "greater than zero"},
		{name: "negative deployment_timeout is refused", timeout: str("-5m"), max: nullInt, wantErr: "greater than zero"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDeploymentWait(tc.timeout, tc.max)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// fail_on_job_failure applies only while Create is following the job. When the wait is skipped
// (max_inventory_wait = 0) or ends before the job has failed (a bounded max_inventory_wait), Create records the
// deployment pending and NEVER fails on the job, whatever fail_on_job_failure says; a later refresh then records the
// final failure as deployment_status = "failed" with a warning, and it is never an error either. (The case that
// fail_on_job_failure does govern, a failure seen during the wait, is
// TestUnitDeploymentCreate_FailOnJobFailureIsAnErrorAndWritesNoState.)
func TestUnitDeploymentCreate_FailOnJobFailureWithSkippedOrExpiredWaitDoesNotError(t *testing.T) {
	tests := []struct {
		name       string
		maxWait    int64
		followed   bool   // the wait polls the job's history
		wantInWarn string // part of Create's warning
	}{
		{name: "max_inventory_wait = 0 submits and follows nothing", maxWait: 0, followed: false, wantInWarn: "verification was skipped"},
		{name: "a bounded max_inventory_wait ends while the job is still queued", maxWait: 1, followed: true, wantInWarn: "not yet confirmed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := &jobFake{}
			f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) } // the job is queued when the wait ends
			srv := f.server(t)

			plan := withFailOnJobFailure(deploymentPlanFor())
			plan.MaxInventoryWait = types.Int64{Value: tc.maxWait}
			plan.DeploymentTimeout = types.String{Value: "30m"} // replaced by max_inventory_wait, never reached
			resp := createWith(t, ctx, srv, plan)

			// Create: no error, nothing to fail on yet; the job is recorded pending and unconfirmed.
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			require.False(t, resp.State.Raw.IsNull(), "the deployment is recorded so the job is not orphaned")
			got := stateModel(t, resp.State)
			assert.Equal(t, deploymentStatusPending, got.DeploymentStatus.Value)
			assert.Equal(t, "job-add", got.LastJobID.Value)
			assert.False(t, deploymentInventoryConfirmed(got))
			assert.True(t, got.FailOnJobFailure.Value, "the setting is kept in state")
			assert.Contains(t, allWarnings(t, resp), tc.wantInWarn)
			if tc.followed {
				assert.NotZero(t, f.polls, "the job was followed until the wait ended")
			} else {
				assert.Zero(t, f.polls, "max_inventory_wait = 0 does not follow the job")
				assert.Equal(t, int64(0), got.LastJobHistoryID.Value, "nothing was followed, so no history row is recorded")
				assert.True(t, got.LastJobHistoryID.Null)
			}

			// The job then fails for good. The next refresh records that as a warning, not an error.
			f.mu.Lock()
			f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
			f.mu.Unlock()
			read, _ := readWith(t, ctx, srv, got)

			require.False(t, read.Diagnostics.HasError(), "a failed job is a warning on refresh whatever fail_on_job_failure says: %v", read.Diagnostics)
			require.False(t, read.State.Raw.IsNull(), "the deployment is kept: it was never confirmed, so nothing is redeployed")
			assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, read.State))
			w := allWarnings(t, read)
			assert.Contains(t, w, "job-add")
			assert.Contains(t, w, "cannot update the secret")
		})
	}
}

// "A removal job that fails always makes destroy fail" holds only for a removal job that destroy FOLLOWS. With
// max_inventory_wait = 0 destroy submits the job and follows nothing, and a bounded max_inventory_wait that expires
// before the job has failed drops the deployment with a warning: in both a removal job that fails afterwards is not
// reported, and the deployment leaves state. (The followed case is
// TestUnitDeploymentDelete_DefiniteFailureAlwaysErrorsAndKeepsState.)
func TestUnitDeploymentDelete_RemovalJobThatDestroyDoesNotFollowIsNotReported(t *testing.T) {
	tests := []struct {
		name     string
		maxWait  int64
		followed bool
		warning  string
	}{
		{"max_inventory_wait = 0 follows nothing", 0, false, "verification was skipped"},
		{"a bounded max_inventory_wait that expires first", 1, true, "was not confirmed within 1 seconds"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &jobFake{}
			f.listCertificate()                                            // the certificate is still in the store when the wait ends
			f.onSubmit = func(f *jobFake, kind, id string) { f.queue(id) } // the removal job has not run yet
			st := deleteState()
			st.MaxInventoryWait = types.Int64{Value: tc.maxWait}
			st.DeploymentTimeout = types.String{Value: "30m"} // replaced by max_inventory_wait, never reached

			resp := deleteWith(t, context.Background(), f.server(t), st)

			require.False(t, resp.Diagnostics.HasError(), "destroy must not fail on a removal job it does not follow: %v", resp.Diagnostics)
			assert.True(t, resp.State.Raw.IsNull(), "the deployment leaves state although the removal is not confirmed")
			assert.Contains(t, allWarnings(t, resp), tc.warning)
			assert.Equal(t, 1, f.postCount("Remove"))
			if tc.followed {
				assert.NotZero(t, f.polls, "the bounded wait followed the job until it expired")
			} else {
				assert.Zero(t, f.polls, "max_inventory_wait = 0 does not follow the removal job")
			}
		})
	}
}
