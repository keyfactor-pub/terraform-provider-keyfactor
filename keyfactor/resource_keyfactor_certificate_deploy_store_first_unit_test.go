package keyfactor

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// "Store evidence first". An add is confirmed when the store shows the certificate, and a removal is confirmed
// when the store no longer shows it. The job's status and the deployment timeout are only the fallback for what
// the store cannot settle. Command keeps finished jobs listed in ScheduledJobs for hours or days, and JobHistory's
// OperationEnd is minute-granular, so a job requested and finished in the same minute never passes the
// "requested before its row ended" rule: waiting for the job to look final first can run into the whole
// deployment_timeout although the store already shows the result.
//
// A store state that was already there before the job was submitted is no evidence of that job: for an add, a
// certificate that was already at the alias (its Locations listed it although the inventory read did not), and for
// a removal, a certificate that the store never listed. Such a state counts only once the job succeeded or a
// store inventory that ran after the submission shows it.

// sameMinuteEndedAt is OperationEnd of a job that was requested at jobRequestedAt (20:22:02.123Z) and finished in
// the same minute: JobHistory truncates to the minute, so the row "ended" before the job was requested (the kind-lab
// case, deploy job 8cef3ee8).
const sameMinuteEndedAt = "2026-12-14T20:22:00Z"

// unfinishedJobStates are the states of a job that is not (yet) final from the provider's point of view, as Command
// shows them, for the job the fake just accepted.
var unfinishedJobStates = []struct {
	name  string
	setup func(f *jobFake, jobID string)
}{
	{"queued, no history row", func(f *jobFake, id string) { f.queueListed(id) }},
	{"finished in the same minute it was requested, still listed (kind case)", func(f *jobFake, id string) {
		f.queueListed(id)
		f.history = append(f.history, managementRowEndedAt(100, id, api.JobStatusCompleted, api.JobResultSuccess, sameMinuteEndedAt))
	}},
	{"running, not listed", func(f *jobFake, id string) {
		f.history = append(f.history, managementRow(90, id, api.JobStatusInProcess, api.JobResultUnknown, ""))
	}},
	{"being retried, listed", func(f *jobFake, id string) {
		f.queueListed(id)
		f.recordResultKeepingJobListed(managementRow(90, id, api.JobStatusCompletedWillRetry, api.JobResultFailure, "retry me"))
	}},
}

// ---- Create / Update: the store decides first ----

// The store shows the certificate while the job still looks queued, running or retried: the deployment is confirmed
// on the first poll (it does not run into deployment_timeout), no warning is given, and, because the job is not
// final, no history row is recorded (that row is Read's freshness baseline and marks the job as dealt with).
func TestUnitStoreFirst_Create_StoreShowsCertificateWhileJobLooksUnfinishedConfirmsOnFirstPoll(t *testing.T) {
	for _, tc := range unfinishedJobStates {
		t.Run(tc.name, func(t *testing.T) {
			f := &jobFake{}
			f.onSubmit = func(f *jobFake, kind, id string) {
				tc.setup(f, id)
				f.listCertificate() // the certificate lands at once
			}
			ctx := withDeadline(t, 3*time.Second)

			resp := createWith(t, ctx, f.server(t), planWith("1h"))

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
			assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
			assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State),
				"confirmed by the store; the job is not final, so no history row is recorded")
			assert.True(t, deploymentInventoryConfirmed(stateModel(t, resp.State)))
			assert.LessOrEqual(t, f.polls, 1, "the wait did not follow the job; at most one read of it records its row")
			assert.Equal(t, 1, f.postCount("Add"))
		})
	}
}

// The same on Update.
func TestUnitStoreFirst_Update_StoreShowsCertificateWhileJobIsQueuedConfirmsOnFirstPoll(t *testing.T) {
	f := &jobFake{}
	f.onSubmit = func(f *jobFake, kind, id string) {
		f.queueListed(id)
		f.listCertificate()
	}
	prior, plan := updatePlan("1h")
	ctx := withDeadline(t, 3*time.Second)

	resp := updateWith(t, ctx, f.server(t), prior, plan)

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.NoError(t, ctx.Err())
	assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
	assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
}

// What is recorded when the store confirms. A job that is final at that moment records its row (read once after the
// store confirmed); a job that is not records none, and the next refresh records it once the job is final, as it
// always did for a certificate that is present.
func TestUnitStoreFirst_Create_TrackingWhenTheStoreConfirms(t *testing.T) {
	t.Run("the job is already final: its row is recorded", func(t *testing.T) {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(100, id, api.JobStatusCompleted, api.JobResultSuccess, ""))
			f.listCertificate()
		}

		resp := createWith(t, withDeadline(t, 10*time.Second), f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})

	t.Run("the job is not final: no row now, the next refresh records it once the job is final", func(t *testing.T) {
		ctx := withDeadline(t, 10*time.Second)
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.history = append(f.history, managementRow(90, id, api.JobStatusInProcess, api.JobResultUnknown, ""))
			f.listCertificate()
		}
		srv := f.server(t)

		created := createWith(t, ctx, srv, planWith("1h"))
		require.False(t, created.Diagnostics.HasError(), "%v", created.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, created.State),
			"a non-final row must not be recorded")

		f.mu.Lock()
		f.finish("job-add", managementRow(91, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
		f.mu.Unlock()
		read, _ := readWith(t, ctx, srv, stateModel(t, created.State))

		require.False(t, read.Diagnostics.HasError(), "%v", read.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 91}, trackingOf(t, read.State))
	})

	t.Run("the job cannot be read: confirmed from the store, no row", func(t *testing.T) {
		f := &jobFake{jobsStatus: http.StatusForbidden}
		f.onSubmit = func(f *jobFake, kind, id string) { f.listCertificate() }

		resp := createWith(t, withDeadline(t, 10*time.Second), f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
	})
}

// BEHAVIOR CHANGE: a job Command records as finally failed does not override the store. When the certificate is
// in the store (and was not before the job), the deployment is confirmed, with no warning and no error even with
// fail_on_job_failure: the store is the evidence, and the failed row is recorded as the job's row.
func TestUnitStoreFirst_Create_FailedJobButStoreShowsCertificateIsConfirmed(t *testing.T) {
	for _, failOn := range []bool{false, true} {
		name := "default"
		if failOn {
			name = "fail_on_job_failure"
		}
		t.Run(name, func(t *testing.T) {
			f := &jobFake{}
			f.onSubmit = func(f *jobFake, kind, id string) {
				f.queueListed(id)
				f.recordResultKeepingJobListed(managementRow(100, id, api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
				f.listCertificate()
			}
			plan := planWith("1h")
			if failOn {
				plan = withFailOnJobFailure(plan)
			}

			resp := createWith(t, withDeadline(t, 10*time.Second), f.server(t), plan)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
			assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		})
	}
}

// Unchanged: a failed job and a store that does not show the certificate is a failure (a warning and "failed", or an
// error with fail_on_job_failure).
func TestUnitStoreFirst_Create_FailedJobAndStoreLacksCertificateStaysFailed(t *testing.T) {
	setup := func() *jobFake {
		f := &jobFake{}
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(100, id, api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}
		return f
	}

	t.Run("default is a warning and failed", func(t *testing.T) {
		resp := createWith(t, withDeadline(t, 10*time.Second), setup().server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "cannot update the secret")
	})
	t.Run("fail_on_job_failure is an error and no state", func(t *testing.T) {
		resp := createWith(t, withDeadline(t, 10*time.Second), setup().server(t), withFailOnJobFailure(planWith("1h")))

		require.True(t, resp.Diagnostics.HasError())
		assert.Contains(t, allErrors(t, resp), "cannot update the secret")
		assert.True(t, resp.State.Raw.IsNull())
	})
}

// A certificate that Locations already listed at the alias before the job was submitted (the inventory read did not,
// or no job would have been submitted). The store showing it is no evidence of this job.
func TestUnitStoreFirst_Create_CertificateAlreadyAtAliasBeforeSubmit(t *testing.T) {
	// listedByLocationsOnly: Locations show certificate 7 at "alias"; the inventory does not list it. An earlier
	// inventory row (id 50) is the baseline that "an inventory ran after the submission" is measured against.
	listedByLocationsOnly := func() *jobFake {
		f := &jobFake{}
		f.locations = []api.CertificateLocations{locationOf("store-1", "alias", 0)}
		f.history = []api.JobHistoryEntry{inventoryRow(50)}
		return f
	}

	t.Run("job queued and no later inventory: not confirmed yet", func(t *testing.T) {
		f := listedByLocationsOnly()
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }

		resp := createWith(t, context.Background(), f.server(t), planWith("250ms"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusPending, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.Contains(t, allWarnings(t, resp), "not yet confirmed")
		assert.GreaterOrEqual(t, f.polls, 2, "the job was followed")
	})

	t.Run("confirmed once the job has succeeded", func(t *testing.T) {
		f := listedByLocationsOnly()
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.finish("job-add", managementRow(100, "job-add", api.JobStatusCompleted, api.JobResultSuccess, ""))
			}
		}

		resp := createWith(t, withDeadline(t, 10*time.Second), f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before the job succeeded")
	})

	t.Run("confirmed once an inventory ran after the submission, though the job still looks queued", func(t *testing.T) {
		f := listedByLocationsOnly()
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.history = append(f.history, inventoryRow(51))
			}
		}
		ctx := withDeadline(t, 3*time.Second)

		resp := createWith(t, ctx, f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
		assert.Empty(t, resp.Diagnostics.Warnings(), allWarnings(t, resp))
		assert.Equal(t, deploymentTracking{Status: deploymentStatusConfirmed, JobID: "job-add"}, trackingOf(t, resp.State))
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before that inventory ran")
	})

	t.Run("another store's newer inventory is not an inventory after the submission", func(t *testing.T) {
		f := listedByLocationsOnly()
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.history = append(f.history, otherStoreInventoryRow(5000))
		}

		resp := createWith(t, context.Background(), f.server(t), planWith("250ms"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentStatusPending, trackingOf(t, resp.State).Status)
	})

	t.Run("a job that failed is not overridden by a state that was already there", func(t *testing.T) {
		f := listedByLocationsOnly()
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(100, id, api.JobStatusCompleted, api.JobResultFailure, "cannot update the secret"))
		}

		resp := createWith(t, withDeadline(t, 10*time.Second), f.server(t), planWith("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, deploymentTracking{Status: deploymentStatusFailed, JobID: "job-add", HistoryID: 100}, trackingOf(t, resp.State))
	})
}

// ---- Delete: the store decides first ----

// The certificate was listed before the removal and is gone now, while the removal job still looks queued, running
// or retried: the removal is confirmed on the first poll.
func TestUnitStoreFirst_Delete_CertificateGoneAfterBeingListedConfirmsWhileJobLooksUnfinished(t *testing.T) {
	for _, tc := range unfinishedJobStates {
		t.Run(tc.name, func(t *testing.T) {
			f := &jobFake{}
			f.listCertificate()
			f.onSubmit = func(f *jobFake, kind, id string) {
				tc.setup(f, id)
				f.unlistCertificate() // the removal lands at once
			}
			ctx := withDeadline(t, 3*time.Second)

			resp := deleteWith(t, ctx, f.server(t), deleteState())

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
			assert.True(t, resp.State.Raw.IsNull(), "the deployment is removed from state")
			assert.Equal(t, 1, f.postCount("Remove"))
			assert.LessOrEqual(t, f.polls, 0, "the wait did not follow the job")
		})
	}
}

// BEHAVIOR CHANGE: a removal job recorded as failed does not override the store. The certificate was listed and is
// gone, so the removal is confirmed; the deployment leaves state. (A failed job with the certificate still listed
// is unchanged: an error, state kept.)
func TestUnitStoreFirst_Delete_FailedJobButCertificateGoneIsConfirmed(t *testing.T) {
	t.Run("gone: confirmed", func(t *testing.T) {
		f := &jobFake{}
		f.listCertificate()
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(200, id, api.JobStatusCompleted, api.JobResultFailure, "cannot delete"))
			f.unlistCertificate()
		}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), deleteState())

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, resp.State.Raw.IsNull())
	})
	t.Run("still listed: an error and the state is kept (unchanged)", func(t *testing.T) {
		f := &jobFake{}
		f.listCertificate()
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(200, id, api.JobStatusCompleted, api.JobResultFailure, "cannot delete"))
		}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), deleteState())

		require.True(t, resp.Diagnostics.HasError())
		assert.Contains(t, allErrors(t, resp), "cannot delete")
		assert.False(t, resp.State.Raw.IsNull())
	})
}

// A store that never listed the certificate shows its absence whether or not the removal did anything, so absence
// alone is not evidence: the job (or an inventory that ran after the submission) decides.
func TestUnitStoreFirst_Delete_AbsenceOfAnEntryThatWasNeverListedIsNotEvidence(t *testing.T) {
	// neverListed: the store lists nothing; an earlier inventory row (id 50) is the baseline.
	neverListed := func() *jobFake {
		f := &jobFake{}
		f.history = []api.JobHistoryEntry{inventoryRow(50)}
		f.onSubmit = func(f *jobFake, kind, id string) { f.queueListed(id) }
		return f
	}
	st := func(timeout string) CommandCertificateDeployment {
		s := deleteState()
		s.DeploymentTimeout = types.String{Value: timeout}
		return s
	}

	t.Run("job queued and no later inventory: not confirmed, state kept", func(t *testing.T) {
		f := neverListed()

		resp := deleteWith(t, context.Background(), f.server(t), st("250ms"))

		require.True(t, resp.Diagnostics.HasError())
		assert.Contains(t, allErrors(t, resp), "job-remove")
		assert.False(t, resp.State.Raw.IsNull())
		assert.GreaterOrEqual(t, f.polls, 2, "the job was followed")
	})

	t.Run("then the job succeeds: confirmed", func(t *testing.T) {
		f := neverListed()
		f.onPoll = func(f *jobFake, n int) {
			if n == 3 {
				f.finish("job-remove", managementRow(200, "job-remove", api.JobStatusCompleted, api.JobResultSuccess, ""))
			}
		}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), st("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, resp.State.Raw.IsNull())
		assert.GreaterOrEqual(t, f.polls, 3, "not confirmed before the job succeeded")
	})

	t.Run("or an inventory ran after the submission, though the job still looks queued: confirmed", func(t *testing.T) {
		f := neverListed()
		f.onPoll = func(f *jobFake, n int) {
			if n == 2 {
				f.history = append(f.history, inventoryRow(51))
			}
		}
		ctx := withDeadline(t, 3*time.Second)

		resp := deleteWith(t, ctx, f.server(t), st("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NoError(t, ctx.Err(), "the wait must end on its own, not run into the bound")
		assert.True(t, resp.State.Raw.IsNull())
		assert.GreaterOrEqual(t, f.polls, 2, "not confirmed before that inventory ran")
	})

	t.Run("another store's newer inventory does not count", func(t *testing.T) {
		f := neverListed()
		f.onPoll = func(f *jobFake, n int) {
			if n == 2 {
				f.history = append(f.history, otherStoreInventoryRow(5000))
			}
		}

		resp := deleteWith(t, context.Background(), f.server(t), st("250ms"))

		require.True(t, resp.Diagnostics.HasError())
		assert.False(t, resp.State.Raw.IsNull())
	})

	t.Run("the job failed: an error and the state is kept", func(t *testing.T) {
		f := neverListed()
		f.onSubmit = func(f *jobFake, kind, id string) {
			f.queueListed(id)
			f.recordResultKeepingJobListed(managementRow(200, id, api.JobStatusCompleted, api.JobResultFailure, "cannot delete"))
		}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), st("1h"))

		require.True(t, resp.Diagnostics.HasError())
		assert.Contains(t, allErrors(t, resp), "cannot delete")
		assert.False(t, resp.State.Raw.IsNull())
	})

	t.Run("the job lists cannot be read: the store contents alone decide", func(t *testing.T) {
		f := &jobFake{jobsStatus: http.StatusForbidden}

		resp := deleteWith(t, withDeadline(t, 10*time.Second), f.server(t), st("1h"))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, resp.State.Raw.IsNull())
	})
}
