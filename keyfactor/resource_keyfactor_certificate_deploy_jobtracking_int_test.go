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
// Lab selection is the usual one (discoverAgent, discoverStoreTypeForAgent), including its environment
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
	agentID, clientMachine := discoverAgent(t, client)
	requireActiveAgent(t, client)
	storeType := discoverStoreTypeForAgent(t, client, agentID)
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

// config is the whole configuration: the certificate, the store (with inventory_schedule = schedule unless it is
// empty) and the deployment with the given extra attribute lines.
func (l *deployIntLab) config(schedule string, deployAttrs ...string) string {
	store := testAccCertStoreConfig(l.storeType, l.clientMachine, l.agentID, l.storePath)
	if schedule != "" {
		store = testAccCertStoreConfigWithSchedule(l.storeType, l.clientMachine, l.agentID, l.storePath, schedule)
	}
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
	return l.certConfig + "\n" + store + "\n" + deploy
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

// TestIntKeyfactorCertificateDeployment_ScheduleAddedLater: a deployment to a store that has no inventory
// schedule of its own (the old "BothPaths" lifecycle, without hard-coding a store type), after which the store gets
// one. Changing the store does not touch the deployment: nothing is submitted again and nothing is lost.
func TestIntKeyfactorCertificateDeployment_ScheduleAddedLater(t *testing.T) {
	lab := newDeployIntLab(t, "sched")
	noSchedule := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`)
	withSchedule := lab.config("30m", `deployment_timeout = "`+deployIntTimeout+`"`)

	var created deployIntState
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: noSchedule,
				Check:  lab.checkConfirmed(&created),
			},
			{
				Config: withSchedule,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(deployIntStore, "inventory_schedule", "30m"),
					resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
					resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "true"),
					checkSameDeployment(&created),
				),
			},
			{
				// ExpectEmptyPlan.
				Config:   withSchedule,
				PlanOnly: true,
			},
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

// TestIntKeyfactorCertificateDeployment_NoNewerInventoryIsNotDrift: the negative case. A certificate removed from
// its store outside Terraform is NOT reported removed while no successful inventory job newer than last_job_history_id
// has run: the deployment (confirmed, in state) is kept, with the same job and history row, and nothing is redeployed.
//
// What the refresh sees depends on the lab: Command may keep listing the certificate until the next inventory (the
// refresh then finds it present), or may already show it absent (the refresh then reaches the freshness rule, finds
// no newer inventory and keeps the deployment with a warning). Both end the same; the test logs which one it got. The
// store has no inventory schedule of its own, and the test skips (before removing anything) when an inventory has
// already run since the deployment, because then "no newer inventory" cannot be set up on this lab.
func TestIntKeyfactorCertificateDeployment_NoNewerInventoryIsNotDrift(t *testing.T) {
	lab := newDeployIntLab(t, "nodrift")
	cfg := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`)
	// skip_removal is turned on together with the removal outside Terraform: the certificate is already out of the
	// store, so the destroy at the end has nothing to remove. The change is client-side only (no job).
	cfgSkip := lab.config("", `deployment_timeout = "`+deployIntTimeout+`"`, `skip_removal = true`)

	var first deployIntState
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check:  lab.checkConfirmed(&first),
			},
			{
				PreConfig: func() { lab.removeWithoutNewerInventory(t, first) },
				Config:    cfgSkip,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(deployIntResource, "skip_removal", "true"),
					// Nothing was reported removed: the deployment is the one that was created, still confirmed.
					resource.TestCheckResourceAttr(deployIntResource, "deployment_status", "confirmed"),
					resource.TestCheckResourceAttr(deployIntResource, "inventory_confirmed", "true"),
					checkSameDeployment(&first),
				),
			},
			{
				// ExpectEmptyPlan.
				Config:   cfgSkip,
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

// removeWithoutNewerInventory removes the certificate outside Terraform in a store where no inventory job newer than
// the deployment has run, waits for the removal job, and logs what Command shows. It skips, before it removes
// anything, if the lab already ran such an inventory.
func (l *deployIntLab) removeWithoutNewerInventory(t *testing.T, st deployIntState) {
	t.Helper()
	l.logStoreRows(t, st.StoreID, "before the out-of-band removal")
	inv, err := deployIntNewestInventoryRow(l.client, st.StoreID)
	if err != nil {
		t.Fatalf("cannot read the inventory job history of store %s: %v", st.StoreID, err)
	}
	if inv > st.HistoryID {
		t.Skipf("Skipping: a successful inventory job (row %d) already ran after the deployment (row %d); on this lab "+
			"\"no newer inventory\" cannot be set up. The same rule is covered by the unit tests.", inv, st.HistoryID)
	}
	job := l.removeOutOfBand(t, st)
	removal := l.awaitJobCompleted(t, "the out-of-band removal job", job, 10*time.Minute)

	// Give Command the chance to show the removal without an inventory (the evidence the provider must not accept
	// by itself). A lab that keeps listing the certificate until its next inventory just ends this wait at its
	// deadline, which is not a failure. Nothing here may fail the test: the certificate is already out of the
	// store, and the apply step that follows is what asserts the deployment was kept.
	_, status := deployIntWait(3*time.Minute, 15*time.Second, func() (bool, string) {
		listed, _, err := deployIntListed(l.client, st.CertID, st.StoreID)
		if err != nil {
			return false, "cannot read the store: " + err.Error()
		}
		return !listed, fmt.Sprintf("Command lists the certificate for the store: %v", listed)
	})
	after, err := deployIntNewestInventoryRow(l.client, st.StoreID)
	t.Logf("negative case: removal row %d completed; %s; newest successful inventory row %d (deployment row %d, read error: %v)",
		removal.JobHistoryId, status, after, st.HistoryID, err)
	l.logStoreRows(t, st.StoreID, "after the out-of-band removal")
}
