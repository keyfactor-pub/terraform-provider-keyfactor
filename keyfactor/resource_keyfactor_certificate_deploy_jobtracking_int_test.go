package keyfactor

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// Integration tests of the job tracking of keyfactor_certificate_deployment: the resource follows the Command
// deployment job (deployment_timeout, deployment_status, last_job_id, last_job_history_id), max_inventory_wait
// overrides deployment_timeout (0 does not wait), fail_on_job_failure is opt-in, and a removal outside Terraform is
// reported only on evidence (inventory_confirmed AND a newer successful inventory job that lacks the certificate).
//
// These are ADDITIONS to TestIntKeyfactorCertificateDeployResource, _WithInventory and _BothPaths, which are left
// unchanged on purpose: they keep proving that the old configurations (none of the new attributes) still work.
//
// Lab selection is the deployment tests' usual one (discoverDeployAgent, discoverDeployStoreTypeForAgent), including its environment
// overrides. On a lab with several agents, pin the one to use:
//
//	KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID, KEYFACTOR_CERTIFICATE_STORE_CLIENT_MACHINE,
//	KEYFACTOR_CERTIFICATE_STORE_TYPE
//
// and, for K8S store types, the credentials (KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD) or
// KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 on a lab whose orchestrators use in-cluster pod identity. Without them the tests skip.
//
// Deadlines: every wait of the provider is bounded by an explicit deployment_timeout in the test's config (the one
// exception is the default-config test, which tests the 60m default itself), every wait of the test is a
// deployIntPoll with a deadline, and none of them can outlive the go test -timeout (INT_TIMEOUT of the Makefile).
//
// The failure path of fail_on_job_failure (a job that Command reports as finally failed) is NOT provoked here: a
// job failure that is deterministic needs a store the orchestrator cannot write to, and building one means knowing
// the store type. It is covered by the unit tests instead:
// TestUnitDeploymentCreate_DefiniteFailureIsRecordedAsFailedWithWarning,
// TestUnitDeploymentCreate_FailOnJobFailureIsAnErrorAndWritesNoState,
// TestUnitDeploymentUpdate_FailOnJobFailureIsAnErrorAndKeepsPriorState and
// TestUnitDeploymentCreate_FailOnJobFailureWithSkippedOrExpiredWaitDoesNotError.
//
// The plan after every apply is checked to be empty: terraform-plugin-sdk v2.27 (no plancheck package yet) does it
// itself after each apply step (a plan, then a refresh and another plan, both must be empty), and each test adds
// an explicit PlanOnly step, which is the same ExpectEmptyPlan check.

const (
	deployIntResource = "keyfactor_certificate_deployment.test"
	deployIntCert     = "keyfactor_certificate.test"
	deployIntStore    = "keyfactor_certificate_store.test"

	// deployIntTimeout is the deployment_timeout of every config except the default-config test.
	deployIntTimeout = "20m"
)

var deployIntGUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ---------------------------------------------------------------------------
// the lab a test runs against
// ---------------------------------------------------------------------------

type deployIntLab struct {
	client        *api.Client
	storeType     string
	agentID       string
	clientMachine string
	storePath     string
	certConfig    string
}

// newDeployIntLab discovers what a deployment test needs. It skips (never fails) when the lab lacks it.
func newDeployIntLab(t *testing.T, tag string) *deployIntLab {
	t.Helper()
	client := testAccIntegrationPreCheck(t)
	agentID, clientMachine := discoverDeployAgent(t, client)
	requireActiveAgent(t, client)
	storeType := discoverDeployStoreTypeForAgent(t, client, agentID)
	if !testAccCertStoreCredentialsAvailable(storeType) {
		t.Skipf("Skipping: store type %s needs credentials for its store that are not configured "+
			"(for K8S store types set KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD, "+
			"or KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 for a lab with in-cluster pod identity)", storeType)
	}

	cn := randomTestCN("tf-int-deploy-" + tag)
	var certConfig string
	if pattern := discoverEnrollmentPattern(t, client); pattern != "" {
		// The CA comes from the pattern (Command v25.5+) and the friendly name is left alone, which AnyCA
		// gateways may reject.
		certConfig = testAccCertPFXConfigEnrollmentPatternNoCA(pattern, cn)
	} else {
		certConfig = testAccCertPFXConfig(discoverTemplate(t, client), discoverCA(t, client), cn)
	}

	return &deployIntLab{
		client:        client,
		storeType:     storeType,
		agentID:       agentID,
		clientMachine: clientMachine,
		storePath:     testAccCertStorePath(storeType, "tf-int-test-deploy-"+tag),
		certConfig:    certConfig,
	}
}

// storeConfig is the store with inventory_schedule = schedule (not written when schedule is empty).
func (l *deployIntLab) storeConfig(schedule string) string {
	switch schedule {
	case "":
		return testAccCertStoreConfig(l.storeType, l.clientMachine, l.agentID, l.storePath)
	case deployIntClearSchedule:
		return testAccCertStoreConfigWithSchedule(l.storeType, l.clientMachine, l.agentID, l.storePath, "")
	}
	return testAccCertStoreConfigWithSchedule(l.storeType, l.clientMachine, l.agentID, l.storePath, schedule)
}

// deployIntClearSchedule, as the schedule of config or storeConfig, writes inventory_schedule = "": the provider's own
// way to take the inventory schedule off a store (an empty schedule is sent on update). Command gives a store a daily
// schedule when it is created through the API (v25) or when the first management request for it arrives (v26 and v25),
// so a store has none only after this.
const deployIntClearSchedule = "<none>"

// config is the whole configuration: the certificate, the store (see storeConfig) and the deployment with the given
// extra attribute lines.
func (l *deployIntLab) config(schedule string, deployAttrs ...string) string {
	extra := ""
	for _, a := range deployAttrs {
		extra += "  " + a + "\n"
	}
	deploy := fmt.Sprintf(`
resource "keyfactor_certificate_deployment" "test" {
  certificate_id       = keyfactor_certificate.test.identifier
  certificate_store_id = keyfactor_certificate_store.test.id
%s}
`, extra)
	return l.certConfig + "\n" + l.storeConfig(schedule) + "\n" + deploy
}

// ---------------------------------------------------------------------------
// state the steps hand to each other
// ---------------------------------------------------------------------------

// deployIntState is what a step's Check read from the deployment in state.
type deployIntState struct {
	ID        string
	CertID    int
	StoreID   string
	Alias     string
	JobID     string
	HistoryID int64
}

func deployIntReadState(s *terraform.State) (deployIntState, error) {
	rs, ok := s.RootModule().Resources[deployIntResource]
	if !ok || rs.Primary == nil {
		return deployIntState{}, fmt.Errorf("%s is not in the state", deployIntResource)
	}
	a := rs.Primary.Attributes
	st := deployIntState{ID: a["id"], StoreID: a["certificate_store_id"], Alias: a["certificate_alias"], JobID: a["last_job_id"]}
	var err error
	if st.CertID, err = strconv.Atoi(a["certificate_id"]); err != nil {
		return st, fmt.Errorf("certificate_id %q is not a number", a["certificate_id"])
	}
	if v := a["last_job_history_id"]; v != "" {
		if st.HistoryID, err = strconv.ParseInt(v, 10, 64); err != nil {
			return st, fmt.Errorf("last_job_history_id %q is not a number", v)
		}
	}
	return st, nil
}

// ---------------------------------------------------------------------------
// reads from Command that do not go through the provider
// ---------------------------------------------------------------------------

// deployIntJobRow is the newest job history row of the job, nil when it has none yet.
func deployIntJobRow(c *api.Client, jobID string) (*api.JobHistoryEntry, error) {
	rows, err := c.GetJobHistory(&api.JobListArgs{QueryString: fmt.Sprintf(`JobId -eq "%s"`, jobID), ReturnLimit: 25})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].JobHistoryId > rows[j].JobHistoryId })
	return &rows[0], nil
}

func deployIntJobSucceeded(r *api.JobHistoryEntry) bool {
	return r.Status == api.JobStatusCompleted && (r.Result == api.JobResultSuccess || r.Result == api.JobResultWarning)
}

// deployIntListed reports whether Command lists the certificate for the store, from the two sources a refresh
// reads: the certificate's locations and the store's inventory. alias is the entry's name in the store inventory
// (empty when only the locations list it).
func deployIntListed(c *api.Client, certID int, storeID string) (listed bool, alias string, err error) {
	inv, err := c.GetCertStoreInventory(storeID)
	if err != nil {
		return false, "", err
	}
	if inv != nil {
		for _, entry := range *inv {
			for _, ic := range entry.Certificates {
				if ic.Id == certID {
					return true, entry.Name, nil
				}
			}
		}
	}
	cert, err := c.GetCertificateContext(&api.GetCertificateContextArgs{IncludeLocations: boolToPointer(true), Id: certID})
	if err != nil {
		return false, "", err
	}
	for _, loc := range cert.Locations {
		if strings.EqualFold(loc.CertStoreId, storeID) {
			return true, loc.Alias, nil
		}
	}
	return false, "", nil
}

// deployIntNewestInventoryRow is the id of the newest successful inventory job row of the store (0 when none).
func deployIntNewestInventoryRow(c *api.Client, storeID string) (int64, error) {
	store, err := getStoreIdentity(c, storeID)
	if err != nil {
		return 0, err
	}
	row, err := latestSuccessfulInventoryRow(c, store)
	if err != nil || row == nil {
		return 0, err
	}
	return row.JobHistoryId, nil
}

// deployIntScheduleSet reports whether the store has an inventory schedule in Command, and describes it. Command
// runs an inventory right after a management job only on a store that has one.
func deployIntScheduleSet(c *api.Client, storeID string) (bool, string, error) {
	st, err := c.GetCertificateStoreByID(storeID)
	if err != nil {
		return false, "", err
	}
	sch := st.InventorySchedule
	switch {
	case sch.Interval != nil:
		return true, fmt.Sprintf("every %d minutes", sch.Interval.Minutes), nil
	case sch.Daily != nil:
		return true, "daily at " + sch.Daily.Time, nil
	case sch.ExactlyOnce != nil:
		return true, "exactly once at " + sch.ExactlyOnce.Time, nil
	case sch.Immediate != nil && *sch.Immediate:
		return true, "immediate", nil
	}
	return false, "none", nil
}

// logSchedule logs what Command has for the store's inventory: the schedule on the store and the scheduled
// (not yet completed) jobs of the store, for the person reading a failed or skipped run.
func (l *deployIntLab) logSchedule(t *testing.T, storeID, when string) {
	t.Helper()
	set, what, err := deployIntScheduleSet(l.client, storeID)
	store, serr := getStoreIdentity(l.client, storeID)
	if serr != nil {
		t.Logf("[%s] inventory schedule on the store: %v (%s, read error: %v); cannot read the store identity: %v", when, set, what, err, serr)
		return
	}
	jobs, jerr := listScheduledJobs(l.client, func(j api.ScheduledJob) bool { return strings.EqualFold(j.Target, store.target()) }, false)
	t.Logf("[%s] inventory schedule on the store: %v (%s, read error: %v); scheduled jobs of the store: %d (read error: %v)",
		when, set, what, err, len(jobs), jerr)
	for _, j := range jobs {
		t.Logf("[%s]   scheduled job %s: %s requested %s", when, j.Id, j.JobType, j.Requested)
	}
}

// logStoreRows logs the newest job rows of the store, for the person reading a failed run.
func (l *deployIntLab) logStoreRows(t *testing.T, storeID, when string) {
	t.Helper()
	store, err := getStoreIdentity(l.client, storeID)
	if err != nil {
		t.Logf("[%s] job rows: cannot read the store: %v", when, err)
		return
	}
	rows, err := l.client.GetJobHistory(&api.JobListArgs{SortField: "OperationEnd", SortDescending: true, ReturnLimit: 100})
	if err != nil {
		t.Logf("[%s] job rows: cannot read the job history: %v", when, err)
		return
	}
	n := 0
	for _, r := range rows {
		if !store.matchesRow(r) {
			continue
		}
		t.Logf("[%s] store job row %d: %s job=%s status=%d result=%d end=%s", when, r.JobHistoryId, r.JobType, r.JobId, r.Status, r.Result, r.OperationEnd)
		if n++; n >= 8 {
			break
		}
	}
	if n == 0 {
		t.Logf("[%s] job rows: none of the newest 100 rows of the job history is for this store", when)
	}
}

// deployIntWait calls cond every interval until it reports done or timeout has passed, and returns whether it
// reported done and its last status. cond reports what it is waiting for in status (an error reading Command is a
// status, not a failure: it is retried).
func deployIntWait(timeout, interval time.Duration, cond func() (done bool, status string)) (bool, string) {
	deadline := time.Now().Add(timeout)
	for {
		done, status := cond()
		if done || time.Now().After(deadline) {
			return done, status
		}
		time.Sleep(interval)
	}
}

// deployIntPoll is deployIntWait that fails the test when the deadline passes.
func deployIntPoll(t *testing.T, what string, timeout, interval time.Duration, cond func() (done bool, status string)) {
	t.Helper()
	done, status := deployIntWait(timeout, interval, cond)
	if !done {
		t.Fatalf("%s: not done within %s (last status: %s)", what, timeout, status)
	}
	t.Logf("%s: done (%s)", what, status)
}

// awaitJobCompleted waits for the job's history row to complete successfully, and returns it. A job that Command
// reports as failed fails the test at once.
func (l *deployIntLab) awaitJobCompleted(t *testing.T, what, jobID string, timeout time.Duration) *api.JobHistoryEntry {
	t.Helper()
	var done *api.JobHistoryEntry
	deployIntPoll(t, what, timeout, 10*time.Second, func() (bool, string) {
		row, err := deployIntJobRow(l.client, jobID)
		if err != nil {
			return false, "cannot read the job history: " + err.Error()
		}
		if row == nil {
			return false, "no history row yet"
		}
		if row.Status == api.JobStatusCompleted && !deployIntJobSucceeded(row) {
			t.Fatalf("%s: job %s completed without success (result %d): %s", what, jobID, row.Result, row.Message)
		}
		if deployIntJobSucceeded(row) {
			done = row
			return true, fmt.Sprintf("row %d completed", row.JobHistoryId)
		}
		return false, fmt.Sprintf("row %d status %d", row.JobHistoryId, row.Status)
	})
	return done
}

// awaitListed waits until Command lists the certificate for the store.
func (l *deployIntLab) awaitListed(t *testing.T, st deployIntState, timeout time.Duration) {
	t.Helper()
	deployIntPoll(t, "Command to list the certificate for the store", timeout, 15*time.Second, func() (bool, string) {
		listed, _, err := deployIntListed(l.client, st.CertID, st.StoreID)
		if err != nil {
			return false, "cannot read the store: " + err.Error()
		}
		return listed, fmt.Sprintf("listed=%v", listed)
	})
}

// removeOutOfBand removes the certificate from the store behind Terraform's back, with the Command call the
// provider's own removal makes (POST /CertificateStores/Certificates/Remove), and returns the removal job's id.
//
// The request needs a Schedule (Command answers "The Schedule field is required." without one), and Immediate is the one
// the provider sends.
func (l *deployIntLab) removeOutOfBand(t *testing.T, st deployIntState) string {
	t.Helper()
	alias := st.Alias
	if alias == "" {
		listed, a, err := deployIntListed(l.client, st.CertID, st.StoreID)
		if err != nil || !listed {
			t.Fatalf("cannot find the certificate's entry in the store before removing it (listed=%v): %v", listed, err)
		}
		alias = a
	}
	ids, err := l.client.RemoveCertificateFromStores(&api.RemoveCertificateFromStore{
		CertificateStores: &[]api.CertificateStore{{CertificateStoreId: st.StoreID, Alias: alias}},
		InventorySchedule: &api.InventorySchedule{Immediate: boolToPointer(true)},
	})
	if err != nil {
		t.Fatalf("out-of-band removal of certificate %d (alias %q) from store %s was refused: %v", st.CertID, alias, st.StoreID, err)
	}
	if len(ids) == 0 {
		t.Fatalf("Command returned no job for the out-of-band removal of certificate %d from store %s", st.CertID, st.StoreID)
	}
	t.Logf("out-of-band removal of certificate %d (alias %q) from store %s: job %s", st.CertID, alias, st.StoreID, ids[0])
	return ids[0]
}

// ---------------------------------------------------------------------------
// checks
// ---------------------------------------------------------------------------

// checkConfirmed asserts what a deployment that was followed and confirmed looks like, and cross-checks it with
// Command: the recorded job is a completed, successful job whose history row is the recorded last_job_history_id, and
// Command lists the certificate for the store. It stores what it read in *out.
func (l *deployIntLab) checkConfirmed(out *deployIntState, more ...resource.TestCheckFunc) resource.TestCheckFunc {
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
		resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "true"),
		resource.TestCheckResourceAttrSet(deployIntResource, "id"),
		resource.TestCheckResourceAttrSet(deployIntResource, "last_job_id"),
		resource.TestCheckResourceAttrSet(deployIntResource, "last_job_history_id"),
		func(s *terraform.State) error {
			st, err := deployIntReadState(s)
			if err != nil {
				return err
			}
			if !deployIntGUID.MatchString(st.JobID) {
				return fmt.Errorf("last_job_id %q is not a job GUID", st.JobID)
			}
			if st.HistoryID <= 0 {
				return fmt.Errorf("last_job_history_id is %d, want a job history row id", st.HistoryID)
			}
			row, err := deployIntJobRow(l.client, st.JobID)
			if err != nil {
				return fmt.Errorf("reading job %s from Command: %w", st.JobID, err)
			}
			switch {
			case row == nil:
				return fmt.Errorf("Command has no history row for the recorded job %s", st.JobID)
			case row.JobHistoryId != st.HistoryID:
				return fmt.Errorf("last_job_history_id is %d, Command's history row of job %s is %d", st.HistoryID, st.JobID, row.JobHistoryId)
			case !deployIntJobSucceeded(row):
				return fmt.Errorf("recorded job %s is not completed successfully: status %d result %d: %s", st.JobID, row.Status, row.Result, row.Message)
			}
			listed, _, err := deployIntListed(l.client, st.CertID, st.StoreID)
			if err != nil {
				return fmt.Errorf("reading the store from Command: %w", err)
			}
			if !listed {
				return fmt.Errorf("deployment_status is confirmed but Command does not list certificate %d for store %s", st.CertID, st.StoreID)
			}
			*out = st
			return nil
		},
	}
	return resource.ComposeAggregateTestCheckFunc(append(checks, more...)...)
}

// checkSameDeployment asserts that the deployment is the one in want: nothing was submitted or recorded anew.
func checkSameDeployment(want *deployIntState) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		got, err := deployIntReadState(s)
		if err != nil {
			return err
		}
		if got != *want {
			return fmt.Errorf("the deployment changed: it was %+v and is now %+v", *want, got)
		}
		return nil
	}
}

// checkPending asserts a deployment that was submitted and not confirmed, and stores what it read in *out.
func checkPending(out *deployIntState, more ...resource.TestCheckFunc) resource.TestCheckFunc {
	checks := []resource.TestCheckFunc{
		resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "pending"),
		resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "false"),
		resource.TestCheckResourceAttrSet(deployIntResource, "last_job_id"),
		func(s *terraform.State) error {
			st, err := deployIntReadState(s)
			if err != nil {
				return err
			}
			if !deployIntGUID.MatchString(st.JobID) {
				return fmt.Errorf("last_job_id %q is not a job GUID", st.JobID)
			}
			*out = st
			return nil
		},
	}
	return resource.ComposeAggregateTestCheckFunc(append(checks, more...)...)
}

// pendingToConfirmedSteps are the steps after a deployment that was recorded pending (a wait that was skipped or
// ended at once, state in *pending): the plan is empty (an unconfirmed deployment that the store does not list yet
// is kept, not redeployed); then, once Command lists the certificate, the next refresh confirms the SAME job (nothing
// is submitted again) and records its history row; finally the setting that cut the wait short is removed (finalCfg,
// a change that submits no job), so that the destroy at the end waits for the removal to be confirmed.
func (l *deployIntLab) pendingToConfirmedSteps(t *testing.T, pendingCfg, finalCfg string, pending *deployIntState) []resource.TestStep {
	var confirmed deployIntState
	return []resource.TestStep{
		{
			// ExpectEmptyPlan.
			Config:   pendingCfg,
			PlanOnly: true,
		},
		{
			PreConfig: func() { l.awaitListed(t, *pending, 15*time.Minute) },
			Config:    pendingCfg,
			Check: l.checkConfirmed(&confirmed, func(*terraform.State) error {
				switch {
				case confirmed.JobID != pending.JobID:
					return fmt.Errorf("a new job was submitted: last_job_id was %s and is now %s", pending.JobID, confirmed.JobID)
				case confirmed.CertID != pending.CertID || confirmed.StoreID != pending.StoreID || confirmed.ID != pending.ID:
					return fmt.Errorf("the deployment changed: it was %+v and is now %+v", *pending, confirmed)
				}
				return nil
			}),
		},
		{
			Config: finalCfg,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckNoResourceAttr(deployIntResource, "max_inventory_wait"),
				resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
				checkSameDeployment(&confirmed),
			),
		},
		{
			// ExpectEmptyPlan.
			Config:   finalCfg,
			PlanOnly: true,
		},
	}
}

// ---------------------------------------------------------------------------
// the tests
// ---------------------------------------------------------------------------

// TestIntKeyfactorCertificateDeployment_DefaultFollowsJob: a deployment configured as before, without any of the
// new attributes, waits for the default 60m, follows the Command job to the end and records it.
func TestIntKeyfactorCertificateDeployment_DefaultFollowsJob(t *testing.T) {
	lab := newDeployIntLab(t, "default")
	oldConfig := lab.config("")
	updated := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`, `fail_on_job_failure = true`)

	var created deployIntState
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: oldConfig,
				Check: lab.checkConfirmed(&created,
					// None of the new settings is set, so none is in state.
					resource.TestCheckNoResourceAttr(deployIntResource, "deployment_timeout"),
					resource.TestCheckNoResourceAttr(deployIntResource, "max_inventory_wait"),
					resource.TestCheckNoResourceAttr(deployIntResource, "fail_on_job_failure"),
				),
			},
			{
				// ExpectEmptyPlan: nothing to do right after the apply, and a refresh keeps the deployment.
				Config:   oldConfig,
				PlanOnly: true,
			},
			{
				// Only client-side settings change: they are recorded, and no job is submitted or followed.
				Config: updated,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(deployIntResource, "deployment_timeout", deployIntTimeout),
					resource.TestCheckResourceAttr(deployIntResource, "fail_on_job_failure", "true"),
					resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
					resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "true"),
					checkSameDeployment(&created),
				),
			},
			{
				Config:   updated,
				PlanOnly: true,
			},
		},
	})
}

// TestIntKeyfactorCertificateDeployment_StoreScheduleChangesDoNotAffectDeployment: what the old "BothPaths"
// lifecycle (a deployment to a store without an inventory schedule, which then gets one) can still mean. A store has no
// schedule only after its schedule is taken off: Command gives a store created through the API a daily schedule (v25), and
// the Add request that deploys the certificate gives one to a store that has none (v25 and v26). So the deployment is
// created, the schedule is taken off, put back, and changed; none of this touches the deployment: nothing is submitted
// again, nothing is recorded again, and the plan is empty each time.
func TestIntKeyfactorCertificateDeployment_StoreScheduleChangesDoNotAffectDeployment(t *testing.T) {
	lab := newDeployIntLab(t, "sched")
	timeout := `deployment_timeout = "` + deployIntTimeout + `"`
	deployed := lab.config("", timeout)
	cleared := lab.config(deployIntClearSchedule, timeout)
	added := lab.config("30m", timeout)
	changed := lab.config("60m", timeout)

	var created deployIntState
	unchanged := func(wantSchedule string) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(deployIntStore, "inventory_schedule", wantSchedule),
			resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
			resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "true"),
			checkSameDeployment(&created),
			func(*terraform.State) error {
				row, err := deployIntJobRow(lab.client, created.JobID)
				if err != nil || row == nil || row.JobHistoryId != created.HistoryID {
					return fmt.Errorf("the deployment job's history row changed: %v (read error %v), want row %d", row, err, created.HistoryID)
				}
				return nil
			},
		)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Command gave the store a schedule when the certificate was added.
				Config: deployed,
				Check:  lab.checkConfirmed(&created),
			},
			{
				// The schedule is taken off.
				Config: cleared,
				Check: resource.ComposeAggregateTestCheckFunc(
					unchanged(""),
					func(*terraform.State) error {
						set, what, err := deployIntScheduleSet(lab.client, created.StoreID)
						if err != nil || set {
							return fmt.Errorf("inventory_schedule = \"\" did not take the schedule off the store: %v (%s, read error %v)", set, what, err)
						}
						return nil
					},
				),
			},
			{Config: cleared, PlanOnly: true}, // ExpectEmptyPlan
			{
				// A schedule is added.
				Config: added,
				Check:  unchanged("30m"),
			},
			{Config: added, PlanOnly: true},
			{
				// And changed.
				Config: changed,
				Check:  unchanged("60m"),
			},
			{Config: changed, PlanOnly: true},
		},
	})
}

// TestIntKeyfactorCertificateDeployment_FailOnJobFailureHappyPath: with fail_on_job_failure = true a deployment
// whose job succeeds is created and confirmed exactly as without it. (The failure path is covered by unit tests,
// see the comment at the top of this file.)
func TestIntKeyfactorCertificateDeployment_FailOnJobFailureHappyPath(t *testing.T) {
	lab := newDeployIntLab(t, "failon")
	cfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`, `fail_on_job_failure = true`)

	var created deployIntState
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: lab.checkConfirmed(&created,
					resource.TestCheckResourceAttr(deployIntResource, "fail_on_job_failure", "true"),
					resource.TestCheckResourceAttr(deployIntResource, "deployment_timeout", deployIntTimeout),
				),
			},
			{
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
}

// TestIntKeyfactorCertificateDeployment_MaxInventoryWaitOverridesTimeout: max_inventory_wait > 0 takes the place of
// deployment_timeout. deployment_timeout is 1s, far too short for an orchestrator job to run, yet the deployment is
// confirmed, because the wait is the 1200s of max_inventory_wait.
func TestIntKeyfactorCertificateDeployment_MaxInventoryWaitOverridesTimeout(t *testing.T) {
	lab := newDeployIntLab(t, "maxwait")
	cfg := lab.config("", `deployment_timeout = "1s"`, `max_inventory_wait = 1200`)

	var created deployIntState
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: lab.checkConfirmed(&created,
					resource.TestCheckResourceAttr(deployIntResource, "deployment_timeout", "1s"),
					resource.TestCheckResourceAttr(deployIntResource, "max_inventory_wait", "1200"),
				),
			},
			{
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
}

// TestIntKeyfactorCertificateDeployment_MaxInventoryWaitBoundsTheWait: the other direction. deployment_timeout is
// generous, max_inventory_wait is 1 second and wins: the wait ends before the job could run, so the deployment is
// recorded pending (with a warning) and not confirmed, and it is not redeployed. A later refresh, once Command lists
// the certificate, confirms the same job.
func TestIntKeyfactorCertificateDeployment_MaxInventoryWaitBoundsTheWait(t *testing.T) {
	lab := newDeployIntLab(t, "boundwait")
	boundedCfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`, `max_inventory_wait = 1`)
	finalCfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`)

	var pending deployIntState
	steps := []resource.TestStep{
		{
			Config: boundedCfg,
			Check: checkPending(&pending,
				resource.TestCheckResourceAttr(deployIntResource, "max_inventory_wait", "1"),
				resource.TestCheckResourceAttr(deployIntResource, "deployment_timeout", deployIntTimeout),
			),
		},
	}
	steps = append(steps, lab.pendingToConfirmedSteps(t, boundedCfg, finalCfg, &pending)...)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: testAccProtoV6ProviderFactories, Steps: steps})
}

// TestIntKeyfactorCertificateDeployment_MaxInventoryWaitZeroDoesNotWait: max_inventory_wait = 0 submits the job and
// follows nothing: the deployment is recorded pending and unconfirmed with the job id but WITHOUT a history row
// (only following the job records one). A later refresh, once Command lists the certificate, confirms the same job.
func TestIntKeyfactorCertificateDeployment_MaxInventoryWaitZeroDoesNotWait(t *testing.T) {
	lab := newDeployIntLab(t, "nowait")
	zeroCfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`, `max_inventory_wait = 0`)
	finalCfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`)

	var pending deployIntState
	steps := []resource.TestStep{
		{
			Config: zeroCfg,
			Check: checkPending(&pending,
				resource.TestCheckResourceAttr(deployIntResource, "max_inventory_wait", "0"),
				resource.TestCheckNoResourceAttr(deployIntResource, "last_job_history_id"),
			),
		},
	}
	steps = append(steps, lab.pendingToConfirmedSteps(t, zeroCfg, finalCfg, &pending)...)
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: testAccProtoV6ProviderFactories, Steps: steps})
}

// TestIntKeyfactorCertificateDeployment_CombinedDriftRedeploys: a certificate removed from its store outside
// Terraform is reported removed when the deployment was inventory_confirmed AND a successful inventory job newer than
// last_job_history_id lacks the certificate. The plan then shows the redeployment, applying it deploys the
// certificate again with a new job, and the plan after it is empty: there is no redeployment loop.
//
// The store is inventoried every minute, so a newer inventory job follows the removal quickly.
func TestIntKeyfactorCertificateDeployment_CombinedDriftRedeploys(t *testing.T) {
	lab := newDeployIntLab(t, "drift")
	cfg := lab.config("1m", `deployment_timeout = "`+deployIntTimeout+`"`)

	var first, redeployed deployIntState
	var certBefore, storeBefore string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: lab.checkConfirmed(&first, func(s *terraform.State) error {
					certBefore = s.RootModule().Resources[deployIntCert].Primary.ID
					storeBefore = s.RootModule().Resources[deployIntStore].Primary.ID
					return nil
				}),
			},
			{
				Config:   cfg,
				PlanOnly: true,
			},
			{
				// The certificate is removed from the store outside Terraform. Once Command stops listing it, after a
				// successful inventory job that ran after the removal, the refresh reports the deployment removed:
				// the plan is not empty (it creates the deployment).
				PreConfig: func() { lab.removeAndAwaitInventory(t, first) },
				Config:    cfg,
				PlanOnly:  true,

				ExpectNonEmptyPlan: true,
			},
			{
				// Applying redeploys: a new job, a new history row, the same certificate and store.
				Config: cfg,
				Check: lab.checkConfirmed(&redeployed, func(s *terraform.State) error {
					if got := s.RootModule().Resources[deployIntCert].Primary.ID; got != certBefore {
						return fmt.Errorf("the certificate was replaced (%s -> %s), only the deployment should be redeployed", certBefore, got)
					}
					if got := s.RootModule().Resources[deployIntStore].Primary.ID; got != storeBefore {
						return fmt.Errorf("the store was replaced (%s -> %s), only the deployment should be redeployed", storeBefore, got)
					}
					return nil
				}, func(s *terraform.State) error {
					got, err := deployIntReadState(s)
					if err != nil {
						return err
					}
					if got.JobID == first.JobID {
						return fmt.Errorf("the deployment was not redeployed: last_job_id is still %s", first.JobID)
					}
					if got.HistoryID <= first.HistoryID {
						return fmt.Errorf("last_job_history_id %d is not newer than the first deployment's %d", got.HistoryID, first.HistoryID)
					}
					if got.CertID != first.CertID || got.StoreID != first.StoreID {
						return fmt.Errorf("the redeployment is of %d to %s, was %d to %s", got.CertID, got.StoreID, first.CertID, first.StoreID)
					}
					return nil
				}),
			},
			{
				// No redeployment loop: after the redeployment AND a newer successful inventory (which lists the
				// certificate), the plan is empty.
				PreConfig: func() { lab.awaitNewerInventory(t, redeployed.StoreID, redeployed.HistoryID) },
				Config:    cfg,
				PlanOnly:  true,
			},
		},
	})
}

// TestIntKeyfactorCertificateDeployment_NoNewerInventoryIsNotDrift: the negative case, end to end. A certificate
// that is gone from its store is NOT reported removed while no inventory has run since: Command lists what the last
// inventory saw, and only an inventory changes that. After an inventory the refresh reports the removal, the apply
// redeploys, and the plan after it is empty (no redeploy loop).
//
// Command inventories a store right after every management request, and gives the store a daily schedule when it has
// none (see logSchedule), so the removal has to be made without that inventory:
//
//  1. a deployment is created and confirmed;
//  2. the store's inventory_schedule is set to "": no schedule, no queued job (checked with Command);
//  3. the certificate is removed through Command (Remove, Immediate) and, at once, the schedule is taken off again with
//     a PUT of the store, which also drops the inventory job the request queued (an inventory job cannot be unscheduled
//     on its own: POST /OrchestratorJobs/Unschedule refuses it). The request is built from the store's own attributes
//     in the state, so it does not depend on the store type. The removal job completes, and for a few minutes no
//     inventory runs; the test skips (saying so) if one does;
//  4. refresh and plan: Command still lists the certificate (it lists what the last inventory saw), so the deployment is
//     kept and the plan is empty;
//  5. an inventory is triggered (POST /CertificateStores/Schedule, Immediate; it does not give the store a schedule);
//     Command stops listing the certificate, and the refresh reports the deployment removed: the plan creates it;
//  6. the apply redeploys (a new job); the next plan is empty.
//
// A refresh that finds the certificate absent from Command and no newer inventory (the "not been inventoried since"
// warning of Read) cannot be reached this way, because Command only stops listing a certificate after an inventory,
// and that inventory is newer than the deployment. That branch is covered by TestUnitDeploymentRead_NoNewerInventoryKeepsState.
func TestIntKeyfactorCertificateDeployment_NoNewerInventoryIsNotDrift(t *testing.T) {
	lab := newDeployIntLab(t, "nodrift")
	timeout := `deployment_timeout = "` + deployIntTimeout + `"`
	deployed := lab.config("", timeout)
	cleared := lab.config(deployIntClearSchedule, timeout)

	var first, redeployed deployIntState
	var store map[string]string
	var baseline int64
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// 1.
				Config: deployed,
				Check: lab.checkConfirmed(&first, func(s *terraform.State) error {
					var err error
					store, err = deployIntStoreAttrs(s)
					return err
				}),
			},
			{
				// 2. No schedule, no queued job.
				Config: cleared,
				Check: func(*terraform.State) error {
					set, what, err := deployIntScheduleSet(lab.client, first.StoreID)
					if err != nil || set {
						return fmt.Errorf("inventory_schedule = \"\" did not take the schedule off the store: %v (%s, read error %v)", set, what, err)
					}
					if jobs := lab.storeScheduledJobs(first.StoreID); len(jobs) != 0 {
						return fmt.Errorf("the store still has %d scheduled job(s) after its schedule was taken off: %v", len(jobs), jobs)
					}
					return nil
				},
			},
			{
				// 3 and 4. The certificate is removed; nothing inventories the store; the deployment is kept.
				PreConfig: func() { baseline = lab.removeWithoutInventory(t, first, store) },
				Config:    cleared,
				PlanOnly:  true,
			},
			{
				// 5. An inventory: Command stops listing the certificate, the refresh reports the removal.
				PreConfig:          func() { lab.triggerInventory(t, first, baseline) },
				Config:             cleared,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// 6. The apply redeploys. The store's schedule is left unset in the configuration from here: Command
				// gives the store a schedule again when the certificate is added, and inventory_schedule = "" would
				// then be drift.
				Config: deployed,
				Check: lab.checkConfirmed(&redeployed, func(*terraform.State) error {
					if redeployed.JobID == first.JobID || redeployed.HistoryID <= first.HistoryID {
						return fmt.Errorf("the deployment was not redeployed: job %s row %d, was job %s row %d", redeployed.JobID, redeployed.HistoryID, first.JobID, first.HistoryID)
					}
					if redeployed.CertID != first.CertID || redeployed.StoreID != first.StoreID {
						return fmt.Errorf("the redeployment is of %d to %s, was %d to %s", redeployed.CertID, redeployed.StoreID, first.CertID, first.StoreID)
					}
					return nil
				}),
			},
			{
				// ExpectEmptyPlan: no redeployment loop.
				Config:   deployed,
				PlanOnly: true,
			},
		},
	})
}

// ---------------------------------------------------------------------------
// the out-of-band removal scenarios
// ---------------------------------------------------------------------------

// removeAndAwaitInventory removes the certificate outside Terraform and waits until the refresh has the evidence
// to report it: the removal job completed, a successful inventory job ran after it, and Command no longer lists the
// certificate for the store.
func (l *deployIntLab) removeAndAwaitInventory(t *testing.T, st deployIntState) {
	t.Helper()
	l.logStoreRows(t, st.StoreID, "before the out-of-band removal")
	job := l.removeOutOfBand(t, st)
	removal := l.awaitJobCompleted(t, "the out-of-band removal job", job, 10*time.Minute)
	deployIntPoll(t, "Command to stop listing the certificate after a successful inventory that ran after the removal",
		12*time.Minute, 15*time.Second, func() (bool, string) {
			listed, _, err := deployIntListed(l.client, st.CertID, st.StoreID)
			if err != nil {
				return false, "cannot read the store: " + err.Error()
			}
			inv, err := deployIntNewestInventoryRow(l.client, st.StoreID)
			if err != nil {
				return false, "cannot read the inventory job history: " + err.Error()
			}
			status := fmt.Sprintf("listed=%v newest successful inventory row=%d (removal row %d, deployment row %d)",
				listed, inv, removal.JobHistoryId, st.HistoryID)
			return !listed && inv > removal.JobHistoryId && inv > st.HistoryID, status
		})
	l.logStoreRows(t, st.StoreID, "after the evidence arrived")
}

// awaitNewerInventory waits for a successful inventory job of the store newer than row.
func (l *deployIntLab) awaitNewerInventory(t *testing.T, storeID string, row int64) {
	t.Helper()
	deployIntPoll(t, "a successful inventory job newer than the redeployment", 12*time.Minute, 15*time.Second, func() (bool, string) {
		inv, err := deployIntNewestInventoryRow(l.client, storeID)
		if err != nil {
			return false, "cannot read the inventory job history: " + err.Error()
		}
		return inv > row, fmt.Sprintf("newest successful inventory row=%d, want newer than %d", inv, row)
	})
}

// deployIntStoreAttrs reads the store resource's attributes from the state.
func deployIntStoreAttrs(s *terraform.State) (map[string]string, error) {
	rs, ok := s.RootModule().Resources[deployIntStore]
	if !ok || rs.Primary == nil {
		return nil, fmt.Errorf("%s is not in the state", deployIntStore)
	}
	out := make(map[string]string, len(rs.Primary.Attributes))
	for k, v := range rs.Primary.Attributes {
		out[k] = v
	}
	return out, nil
}

// storeScheduledJobs are the scheduled (queued) jobs of the store.
func (l *deployIntLab) storeScheduledJobs(storeID string) []string {
	store, err := getStoreIdentity(l.client, storeID)
	if err != nil {
		return []string{"cannot read the store: " + err.Error()}
	}
	jobs, err := listScheduledJobs(l.client, func(j api.ScheduledJob) bool { return strings.EqualFold(j.Target, store.target()) }, false)
	if err != nil {
		return []string{"cannot read the scheduled jobs: " + err.Error()}
	}
	var out []string
	for _, j := range jobs {
		out = append(out, j.JobType+" "+j.Id)
	}
	return out
}

// takeScheduleOff takes the inventory schedule off the store, and the inventory job queued for it, with a PUT of the
// store, the way the provider's inventory_schedule = "" does: an empty schedule. The properties and credentials are the
// ones the store resource has in the state (Command returns credentials masked and refuses them back), so the request does
// not depend on the store type.
func (l *deployIntLab) takeScheduleOff(storeID string, attrs map[string]string) error {
	src, err := l.client.GetCertificateStoreByID(storeID)
	if err != nil {
		return fmt.Errorf("cannot read the store: %w", err)
	}
	props := map[string]interface{}{}
	for k, v := range attrs {
		if strings.HasPrefix(k, "properties.") && k != "properties.%" {
			props[strings.TrimPrefix(k, "properties.")] = v
		}
	}
	for attr, prop := range map[string]string{"server_username": "ServerUsername", "server_password": "ServerPassword", "server_use_ssl": "ServerUseSsl"} {
		if v := attrs[attr]; v != "" {
			props[prop] = v
		}
	}
	var password *api.UpdateStorePasswordConfig
	if v := attrs["store_password"]; v != "" {
		password = createPasswordConfig(v)
	}
	no, empty := false, ""
	_, err = l.client.UpdateStore(&api.UpdateStoreFctArgs{
		Id:                    storeID,
		ClientMachine:         src.ClientMachine,
		StorePath:             src.StorePath,
		CertStoreType:         src.CertStoreType,
		AgentId:               l.agentID,
		Approved:              &no,
		CreateIfMissing:       &no,
		Properties:            props,
		AgentAssigned:         &no,
		ContainerName:         &empty,
		InventorySchedule:     &api.InventorySchedule{},
		SetNewPasswordAllowed: &no,
		Password:              password,
	})
	return err
}

// removeWithoutInventory removes the certificate through Command and keeps Command from inventorying the store: the
// Remove request (Immediate, the provider's own) makes Command queue an inventory job and give the store a schedule, and
// the PUT that follows at once takes both off. It waits for the removal job and then for a few minutes, and returns the
// newest inventory row of the store. It skips, before the removal, when the store still has a schedule or a queued job, and
// afterwards when an inventory ran anyway.
func (l *deployIntLab) removeWithoutInventory(t *testing.T, st deployIntState, store map[string]string) int64 {
	t.Helper()
	baseline, err := deployIntNewestInventoryRow(l.client, st.StoreID)
	if err != nil {
		t.Fatalf("cannot read the inventory job history of store %s: %v", st.StoreID, err)
	}
	if set, what, err := deployIntScheduleSet(l.client, st.StoreID); err != nil || set {
		t.Skipf("Skipping: the store has an inventory schedule (%s, read error %v) although it was taken off", what, err)
	}
	job := l.removeOutOfBand(t, st)
	if err := l.takeScheduleOff(st.StoreID, store); err != nil {
		t.Fatalf("the certificate was removed (job %s) but the schedule could not be taken off at once: %v", job, err)
	}
	removal := l.awaitJobCompleted(t, "the removal job", job, 10*time.Minute)

	// Command only lists what the last inventory saw: with none since, it still lists the certificate.
	time.Sleep(deployIntQuietPeriod)
	after, err := deployIntNewestInventoryRow(l.client, st.StoreID)
	if err != nil {
		t.Fatalf("cannot read the inventory job history of store %s: %v", st.StoreID, err)
	}
	listed, _, lerr := deployIntListed(l.client, st.CertID, st.StoreID)
	t.Logf("removal row %d completed; newest inventory row %d (baseline %d); Command lists the certificate: %v (read error %v); schedule jobs left: %v",
		removal.JobHistoryId, after, baseline, listed, lerr, l.storeScheduledJobs(st.StoreID))
	if after > baseline {
		t.Skipf("Skipping: an inventory (row %d) ran after the removal (baseline row %d) although the schedule was taken off at once", after, baseline)
	}
	if lerr != nil || !listed {
		t.Fatalf("Command no longer lists certificate %d for store %s without an inventory (listed=%v, read error %v)", st.CertID, st.StoreID, listed, lerr)
	}
	return baseline
}

// deployIntQuietPeriod is how long the test waits to see that no inventory runs.
const deployIntQuietPeriod = 3 * time.Minute

// triggerInventory has Command inventory the store now (POST /CertificateStores/Schedule, Immediate, which does not give
// the store a schedule) and waits until an inventory newer than baseline has run and Command no longer lists the
// certificate.
func (l *deployIntLab) triggerInventory(t *testing.T, st deployIntState, baseline int64) {
	t.Helper()
	body, status, err := commandHTTPDo(l.client, "POST", "CertificateStores/Schedule", map[string]interface{}{
		"StoreIds": []string{st.StoreID},
		"Schedule": map[string]interface{}{"Immediate": true},
	})
	if err != nil || status < 200 || status > 299 {
		t.Fatalf("POST CertificateStores/Schedule (Immediate) for store %s: HTTP %d %s (error %v)", st.StoreID, status, strings.TrimSpace(string(body)), err)
	}
	deployIntPoll(t, "an inventory after the removal, and Command to stop listing the certificate", 10*time.Minute, 15*time.Second, func() (bool, string) {
		inv, ierr := deployIntNewestInventoryRow(l.client, st.StoreID)
		listed, _, lerr := deployIntListed(l.client, st.CertID, st.StoreID)
		if ierr != nil || lerr != nil {
			return false, fmt.Sprintf("read errors: %v %v", ierr, lerr)
		}
		return inv > baseline && !listed, fmt.Sprintf("newest inventory row %d (baseline %d), listed=%v", inv, baseline, listed)
	})
}
