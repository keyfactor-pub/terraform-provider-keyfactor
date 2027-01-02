package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestDeploymentResource builds the resource against a fake Command with the fast poll policy, so a
// wait takes a few polls of a millisecond instead of the production 2s-30s backoff.
func newTestDeploymentResource(srv *httptest.Server) resourceCommandCertificateDeployment {
	p := fastPolicy
	return resourceCommandCertificateDeployment{
		p:      provider{configured: true, client: newTemplateTestClient(srv)},
		policy: &p,
	}
}

// Store identity every fake reports (ScheduledJobs Target = "<ClientMachine> - <Storepath>").
const (
	fakeStoreMachine = "cm"
	fakeStorePath    = "/path"
	fakeStoreTarget  = fakeStoreMachine + " - " + fakeStorePath
)

var jobIDQuery = regexp.MustCompile(`JobId -eq "([^"]+)"`)

// inventoryRow is a successful inventory JobHistory row of the fake store.
func inventoryRow(id int64) api.JobHistoryEntry {
	return api.JobHistoryEntry{
		JobHistoryId: id, JobId: "inv-job", JobType: "K8SSecretInventory",
		ClientMachine: fakeStoreMachine, StorePath: fakeStorePath,
		Status: api.JobStatusCompleted, Result: api.JobResultSuccess,
	}
}

// otherStoreInventoryRow is a successful inventory row of a DIFFERENT store, with the given id (ids are
// not ordered across stores).
func otherStoreInventoryRow(id int64) api.JobHistoryEntry {
	r := inventoryRow(id)
	r.ClientMachine, r.StorePath = "other-machine", "/other"
	return r
}

// managementRow is a Management JobHistory row of the fake store.
func managementRow(id int64, jobID string, status, result int, msg string) api.JobHistoryEntry {
	return api.JobHistoryEntry{
		JobHistoryId: id, JobId: jobID, JobType: "K8SSecretManagement",
		ClientMachine: fakeStoreMachine, StorePath: fakeStorePath,
		Status: status, Result: result, Message: msg,
	}
}

// serveOrchestratorJobs answers GET /OrchestratorJobs/ScheduledJobs and /JobHistory from the given rows,
// the way Command does for the calls the provider makes: paging by PageReturned/ReturnLimit, the JobId
// filter, and the generic JobType = Inventory filter (rows carry store-type specific names, so the filter
// matches by suffix), newest row first. history is in chronological order.
func serveOrchestratorJobs(w http.ResponseWriter, r *http.Request, scheduled []api.ScheduledJob, history []api.JobHistoryEntry) {
	w.Header().Set("Content-Type", "application/json")
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("PageReturned"))
	if page < 1 {
		page = 1
	}
	limit, err := strconv.Atoi(q.Get("ReturnLimit"))
	if err != nil || limit < 1 {
		limit = 1 << 30
	}
	paged := func(n int) (int, int) {
		lo := (page - 1) * limit
		if lo > n {
			lo = n
		}
		hi := lo + limit
		if hi > n || hi < 0 {
			hi = n
		}
		return lo, hi
	}
	if strings.HasSuffix(r.URL.Path, "/ScheduledJobs") {
		lo, hi := paged(len(scheduled))
		out := append([]api.ScheduledJob{}, scheduled[lo:hi]...)
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	qs := q.Get("QueryString")
	var rows []api.JobHistoryEntry
	if m := jobIDQuery.FindStringSubmatch(qs); m != nil {
		for _, h := range history {
			if h.JobId == m[1] {
				rows = append(rows, h)
			}
		}
	} else {
		for i := len(history) - 1; i >= 0; i-- {
			h := history[i]
			if strings.Contains(qs, `JobType -eq "Inventory"`) && !strings.HasSuffix(h.JobType, "Inventory") {
				continue
			}
			rows = append(rows, h)
		}
	}
	lo, hi := paged(len(rows))
	out := make([]map[string]interface{}, 0, hi-lo)
	for _, h := range rows[lo:hi] {
		out = append(out, historyRowWire(h))
	}
	_ = json.NewEncoder(w).Encode(out)
}

// historyRowWire is a JobHistory row the way Command's v1 endpoint serializes it: Status and Result as the
// enum NAMES ("Completed", "Success"), not as numbers (verified against Command 25.5.1 on kfclab). The fake
// used to marshal api.JobHistoryEntry directly (numbers), which hid that the client could not decode the real
// response.
func historyRowWire(h api.JobHistoryEntry) map[string]interface{} {
	statusNames := map[int]string{
		api.JobStatusInProcess: "InProcess", api.JobStatusCompleted: "Completed", api.JobStatusCompletedWillRetry: "CompletedWillRetry",
	}
	resultNames := map[int]string{
		api.JobResultSuccess: "Success", api.JobResultWarning: "Warning", api.JobResultFailure: "Failure",
	}
	name := func(names map[int]string, v int) string {
		if n, ok := names[v]; ok {
			return n
		}
		return "Unknown"
	}
	return map[string]interface{}{
		"JobHistoryId": h.JobHistoryId, "JobId": h.JobId, "JobType": h.JobType, "AgentMachine": h.AgentMachine,
		"ClientMachine": h.ClientMachine, "StorePath": h.StorePath, "OperationStart": h.OperationStart,
		"OperationEnd": h.OperationEnd, "Message": h.Message,
		"Status": name(statusNames, h.Status), "Result": name(resultNames, h.Result),
	}
}

// stateModel reads the deployment out of a state.
func stateModel(t *testing.T, st tfsdk.State) CommandCertificateDeployment {
	t.Helper()
	var m CommandCertificateDeployment
	require.False(t, st.Get(context.Background(), &m).HasError(), "state must be readable")
	return m
}

// assertSameExceptTracking asserts that Read changed nothing but the computed job-tracking attributes.
func assertSameExceptTracking(t *testing.T, before, after tfsdk.State) {
	t.Helper()
	require.False(t, after.Raw.IsNull(), "state must be kept")
	b, a := stateModel(t, before), stateModel(t, after)
	deploymentTracking{}.apply(&b)
	deploymentTracking{}.apply(&a)
	assert.Equal(t, b, a, "only deployment_status, last_job_id and last_job_history_id may change on Read")
}

// newJobsTLSServer is a minimal Command that only serves the order lists, for unit tests of the
// job lookups.
func newJobsTLSServer(t *testing.T, scheduled []api.ScheduledJob, history []api.JobHistoryEntry) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveOrchestratorJobs(w, r, scheduled, history)
	}))
	t.Cleanup(srv.Close)
	return srv
}
