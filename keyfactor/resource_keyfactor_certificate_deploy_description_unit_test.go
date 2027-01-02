package keyfactor

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The user-facing descriptions (the docs are generated from them) say that fail_on_job_failure applies only while
// create or update follows the job: with max_inventory_wait = 0, or when a bounded wait ends before the job has
// failed, the deployment is recorded pending, a job that fails afterwards is never an error, and the next refresh that
// finds the job finally failed records deployment_status = "failed" with a warning. This is the behavior that
// TestUnitDeploymentCreate_FailOnJobFailureWithSkippedOrExpiredWaitDoesNotError and
// TestUnitDeploymentCreate_WaitEndsWhileJobIsRunningThenLaterFinalFailureIsRecordedFailed pin down.
func TestUnitDeploymentDescription_FailOnJobFailureAppliesOnlyToAFollowedJob(t *testing.T) {
	schema, d := resourceCommandCertificateDeploymentType{}.GetSchema(context.Background())
	require.False(t, d.HasError())

	for _, name := range []string{"fail_on_job_failure", "max_inventory_wait"} {
		desc := schema.Attributes[name].Description
		assert.Contains(t, desc, "never an error", "%s must say that an unfollowed job is never an error", name)
		assert.Contains(t, desc, "next refresh that finds the job finally failed", "%s must say that the next refresh records the failure", name)
		assert.Contains(t, desc, `deployment_status = "failed"`, "%s must name the status the failure is recorded as", name)
		assert.NotContains(t, desc, "whatever this value is", "%s must not claim that the failure is reported regardless", name)
	}
	// What fail_on_job_failure does govern is still said.
	assert.Contains(t, schema.Attributes["fail_on_job_failure"].Description, "makes create or update fail with an error")

	// last_job_history_id is recorded once the job has completed, and the description says so. A deployment with no job
	// (created by an earlier provider version, or one that adopted a certificate already in the store) gets it from the
	// first refresh.
	hist := schema.Attributes["last_job_history_id"].Description
	assert.Contains(t, hist, "set once the job has completed")
	assert.Contains(t, hist, "not set while the job is queued, running or being retried")
	assert.Contains(t, hist, "adopted a certificate that was already in the store")
	assert.Contains(t, hist, "newest successful inventory job of the store")

	// fail_on_job_failure does not claim that a failed removal job always fails destroy: destroy fails on the removal job
	// only when it follows it. With max_inventory_wait = 0 it does not, and a bounded wait that expires drops the
	// deployment with a warning (see Delete).
	fail := schema.Attributes["fail_on_job_failure"].Description
	assert.Contains(t, fail, "A removal job that destroy follows and that fails always makes destroy fail")
	assert.Contains(t, fail, "destroy does not follow the removal job with `max_inventory_wait = 0`")
	assert.Contains(t, fail, "drops the deployment from state with a warning")
	assert.NotContains(t, fail, "a removal job that fails always makes destroy fail and keeps the deployment in state.")

	// The resource description repeats the rule where it mentions the error.
	md := schema.MarkdownDescription
	assert.Contains(t, md, "a job that fails after the wait was skipped or ended is never an error")
	// A sentence starts with a capital letter ("... (default `60m`). If the wait expires ...").
	assert.NotContains(t, md, "`). if ")
	assert.True(t, strings.Contains(md, "`). If the wait expires on create or update"), "the warning must say what happens when the wait expires")
}
