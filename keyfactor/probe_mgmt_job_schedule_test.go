package keyfactor

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// TestProbe_MgmtJobSchedule is an investigation probe, not a test: it records how a Command version treats the
// inventory schedule of a store around management jobs, so two Command versions can be compared like for like. It runs
// only with PROBE_MGMT_JOB_SCHEDULE=1 (make api-probe-mgmt-job-schedule KEYFACTOR_ENV_FILE=<env file>), creates a
// throwaway certificate and a throwaway store (tf-int-test-deploy-probe-*) through the provider, and removes both.
//
// What it records, as "PROBE key=value" lines at the end of the run:
//
//  1. a store that has just been created with no inventory schedule: does it have a schedule or scheduled jobs?
//  2. POST /CertificateStores/Certificates/Add with an Immediate schedule (the provider's request): did Command
//     assign the store a schedule, and did an inventory job run right after the management job?
//  3. the store's schedule is cleared (inventory_schedule = ""), then POST .../Certificates/Remove WITHOUT a Schedule
//     field: the exact HTTP status and body, and (when it is accepted) the same schedule and inventory questions;
//  4. POST .../Certificates/Remove WITH an Immediate Schedule: status, body, schedule and inventory questions.
//
// Each step is bracketed by a snapshot of the store's schedule, its scheduled jobs and its newest job history rows.
func TestProbe_MgmtJobSchedule(t *testing.T) {
	if os.Getenv("PROBE_MGMT_JOB_SCHEDULE") != "1" {
		t.Skip("investigation probe: run it with make api-probe-mgmt-job-schedule KEYFACTOR_ENV_FILE=<env file>")
	}
	lab := newDeployIntLab(t, "probe")
	noSchedule := lab.certConfig + "\n" + lab.storeConfig("")
	clearSchedule := lab.certConfig + "\n" + testAccCertStoreConfigWithSchedule(lab.storeType, lab.clientMachine, lab.agentID, lab.storePath, "")

	p := &mgmtProbe{t: t, lab: lab, results: map[string]string{}}
	defer p.report()

	var certID int
	var storeID string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: noSchedule,
				Check: func(s *terraform.State) error {
					var err error
					if certID, storeID, err = probeIDs(s); err != nil {
						return err
					}
					p.certID, p.storeID = certID, storeID
					p.probeAdd()
					return nil
				},
			},
			{
				// The store's schedule is taken off with the provider's own inventory_schedule = "".
				Config: clearSchedule,
				Check: func(*terraform.State) error {
					p.snapshot("clear: after inventory_schedule = \"\"")
					return nil
				},
			},
			{
				PreConfig: func() { p.probeRemove() },
				// The removal requests give the store a schedule again; the apply clears it (and only then does the
				// post-apply plan have nothing to do).
				Config: clearSchedule,
			},
		},
	})
}

func probeIDs(s *terraform.State) (int, string, error) {
	cert, ok1 := s.RootModule().Resources[deployIntCert]
	store, ok2 := s.RootModule().Resources[deployIntStore]
	if !ok1 || !ok2 || cert.Primary == nil || store.Primary == nil {
		return 0, "", fmt.Errorf("certificate or store is not in the state")
	}
	var id int
	if _, err := fmt.Sscanf(cert.Primary.Attributes["identifier"], "%d", &id); err != nil {
		return 0, "", fmt.Errorf("certificate identifier %q: %w", cert.Primary.Attributes["identifier"], err)
	}
	return id, store.Primary.ID, nil
}

type mgmtProbe struct {
	t       *testing.T
	lab     *deployIntLab
	certID  int
	storeID string
	results map[string]string
	order   []string
}

func (p *mgmtProbe) set(key, value string) {
	if _, ok := p.results[key]; !ok {
		p.order = append(p.order, key)
	}
	p.results[key] = value
}

func (p *mgmtProbe) report() {
	for _, k := range p.order {
		p.t.Logf("PROBE %s=%s", k, p.results[k])
	}
}

// mgmtSnap is what Command shows for the store at one moment.
type mgmtSnap struct {
	Schedule        string
	ScheduleSet     bool
	ScheduledJobs   []string
	Rows            []string
	NewestInventory int64 // newest inventory job history row of the store, whatever its result (0: none)
	NewestMgmt      int64
	InventoryJobID  string // JobId of that inventory row
	StoreJobID      string // CertStoreInventoryJobId of the store
}

func (p *mgmtProbe) snapshot(label string) mgmtSnap {
	t, c := p.t, p.lab.client
	t.Helper()
	var s mgmtSnap
	set, what, err := deployIntScheduleSet(c, p.storeID)
	s.ScheduleSet, s.Schedule = set, what
	if err != nil {
		s.Schedule = "read error: " + err.Error()
	}
	if st, err := c.GetCertificateStoreByID(p.storeID); err == nil {
		s.StoreJobID = st.CertStoreInventoryJobId
	}
	store, err := getStoreIdentity(c, p.storeID)
	if err != nil {
		t.Logf("[%s] cannot read the store: %v", label, err)
		return s
	}
	if jobs, err := listScheduledJobs(c, func(j api.ScheduledJob) bool { return strings.EqualFold(j.Target, store.target()) }, false); err == nil {
		for _, j := range jobs {
			s.ScheduledJobs = append(s.ScheduledJobs, fmt.Sprintf("%s %s requested %s", j.Id, j.JobType, j.Requested))
		}
	}
	if rows, err := c.GetJobHistory(&api.JobListArgs{SortField: "OperationEnd", SortDescending: true, ReturnLimit: 100}); err == nil {
		sort.Slice(rows, func(i, j int) bool { return rows[i].JobHistoryId > rows[j].JobHistoryId })
		for _, r := range rows {
			if !store.matchesRow(r) {
				continue
			}
			kind := strings.ToLower(r.JobType)
			if strings.Contains(kind, "inventory") && s.NewestInventory == 0 {
				s.NewestInventory, s.InventoryJobID = r.JobHistoryId, r.JobId
			}
			if strings.Contains(kind, "management") && s.NewestMgmt == 0 {
				s.NewestMgmt = r.JobHistoryId
			}
			if len(s.Rows) < 6 {
				s.Rows = append(s.Rows, fmt.Sprintf("%d %s job=%s status=%d result=%d end=%s", r.JobHistoryId, r.JobType, r.JobId, r.Status, r.Result, r.OperationEnd))
			}
		}
	}
	t.Logf("[%s] schedule on the store: %v (%s); store inventory job id %q; scheduled jobs: %d %v", label, s.ScheduleSet, s.Schedule, s.StoreJobID, len(s.ScheduledJobs), s.ScheduledJobs)
	for _, r := range s.Rows {
		t.Logf("[%s]   row %s", label, r)
	}
	return s
}

// send posts the request and records what Command answered: the exact status and body.
func (p *mgmtProbe) send(key, endpoint string, payload interface{}) (int, string) {
	t := p.t
	t.Helper()
	body, status, err := commandHTTPDo(p.lab.client, "POST", endpoint, payload)
	text := strings.TrimSpace(string(body))
	if len(text) > 600 {
		text = text[:600] + "..."
	}
	if err != nil {
		text = "transport error: " + err.Error()
	}
	raw, _ := json.Marshal(payload)
	t.Logf("%s: POST %s %s -> HTTP %d %s", key, endpoint, raw, status, text)
	p.set(key+".status", fmt.Sprint(status))
	p.set(key+".body", text)
	return status, text
}

// jobIDs reads the job ids of an accepted Add or Remove answer.
func jobIDs(status int, body string) []string {
	if status < 200 || status > 299 {
		return nil
	}
	var ids []string
	if json.Unmarshal([]byte(body), &ids) != nil {
		return nil
	}
	return ids
}

// follow waits for the management job to complete, then watches for an inventory job that follows it, and snapshots.
func (p *mgmtProbe) follow(key string, ids []string, before mgmtSnap) mgmtSnap {
	t, c := p.t, p.lab.client
	t.Helper()
	var mgmtRow int64
	for _, id := range ids {
		var row *api.JobHistoryEntry
		deployIntWait(10*time.Minute, 10*time.Second, func() (bool, string) {
			r, err := deployIntJobRow(c, id)
			if err != nil || r == nil {
				return false, "no history row yet"
			}
			row = r
			return r.Status == api.JobStatusCompleted, fmt.Sprintf("status %d result %d", r.Status, r.Result)
		})
		if row == nil {
			p.set(key+".job", "no history row within 10 minutes")
			continue
		}
		p.set(key+".job", fmt.Sprintf("row %d status %d result %d %s", row.JobHistoryId, row.Status, row.Result, strings.TrimSpace(row.Message)))
		if row.JobHistoryId > mgmtRow {
			mgmtRow = row.JobHistoryId
		}
	}
	// An inventory job that follows the management job right away (a few minutes is plenty for the orchestrator).
	deployIntWait(3*time.Minute, 10*time.Second, func() (bool, string) {
		now := p.peekInventory()
		return now > mgmtRow && now > before.NewestInventory, fmt.Sprintf("newest inventory row %d, management row %d", now, mgmtRow)
	})
	after := p.snapshot(key + ": after")
	implicit := after.NewestInventory > before.NewestInventory && after.NewestInventory > mgmtRow
	p.set(key+".schedule_before", fmt.Sprintf("%v (%s)", before.ScheduleSet, before.Schedule))
	p.set(key+".schedule_after", fmt.Sprintf("%v (%s)", after.ScheduleSet, after.Schedule))
	p.set(key+".schedule_assigned", fmt.Sprint(!before.ScheduleSet && after.ScheduleSet))
	p.set(key+".scheduled_jobs_before", fmt.Sprint(len(before.ScheduledJobs)))
	p.set(key+".scheduled_jobs_after", fmt.Sprint(len(after.ScheduledJobs)))
	p.set(key+".implicit_inventory", fmt.Sprintf("%v (inventory row %d after management row %d; job %s; the store's own inventory job %q)",
		implicit, after.NewestInventory, mgmtRow, after.InventoryJobID, after.StoreJobID))
	return after
}

func (p *mgmtProbe) peekInventory() int64 {
	store, err := getStoreIdentity(p.lab.client, p.storeID)
	if err != nil {
		return 0
	}
	rows, err := p.lab.client.GetJobHistory(&api.JobListArgs{SortField: "OperationEnd", SortDescending: true, ReturnLimit: 100})
	if err != nil {
		return 0
	}
	var newest int64
	for _, r := range rows {
		if store.matchesRow(r) && strings.Contains(strings.ToLower(r.JobType), "inventory") && r.Status == api.JobStatusCompleted && r.JobHistoryId > newest {
			newest = r.JobHistoryId
		}
	}
	return newest
}

func (p *mgmtProbe) addRequest() *api.AddCertificateToStore {
	// The provider's add request (addCertificateToStore): the entry, the private key, an Immediate schedule.
	return &api.AddCertificateToStore{
		CertificateId:     p.certID,
		CertificateStores: &[]api.CertificateStore{{CertificateStoreId: p.storeID, IncludePrivateKey: true}},
		InventorySchedule: &api.InventorySchedule{Immediate: boolToPointer(true)},
	}
}

// add adds the certificate to the store and follows the job.
func (p *mgmtProbe) add(key string) mgmtSnap {
	before := p.snapshot(key + ": before")
	status, body := p.send(key, "CertificateStores/Certificates/Add", p.addRequest())
	return p.follow(key, jobIDs(status, body), before)
}

func (p *mgmtProbe) probeAdd() {
	p.set("lab.store_type", p.lab.storeType)
	first := p.snapshot("created: store with no inventory schedule")
	p.set("created.schedule", fmt.Sprintf("%v (%s)", first.ScheduleSet, first.Schedule))
	p.set("created.scheduled_jobs", fmt.Sprint(len(first.ScheduledJobs)))
	p.set("created.store_inventory_job_id", fmt.Sprintf("%q", first.StoreJobID))
	p.add("add")
}

func (p *mgmtProbe) removeRequest(withSchedule bool) *api.RemoveCertificateFromStore {
	_, alias, _ := deployIntListed(p.lab.client, p.certID, p.storeID)
	req := &api.RemoveCertificateFromStore{
		CertificateStores: &[]api.CertificateStore{{CertificateStoreId: p.storeID, Alias: alias}},
	}
	if withSchedule {
		req.InventorySchedule = &api.InventorySchedule{Immediate: boolToPointer(true)}
	}
	return req
}

func (p *mgmtProbe) probeRemove() {
	t := p.t
	t.Helper()
	// 3. Remove without a Schedule field, on the store whose schedule has just been cleared.
	before := p.snapshot("remove without Schedule: before")
	status, body := p.send("remove_without_schedule", "CertificateStores/Certificates/Remove", p.removeRequest(false))
	if ids := jobIDs(status, body); len(ids) > 0 {
		p.follow("remove_without_schedule", ids, before)
		// It removed the certificate: put it back (the provider's add request) before the next probe.
		p.add("re-add after remove_without_schedule")
	} else {
		p.set("remove_without_schedule.accepted", "false")
	}

	// 4. Remove with an Immediate Schedule (the provider's request).
	before = p.snapshot("remove with Schedule: before")
	status, body = p.send("remove_with_schedule", "CertificateStores/Certificates/Remove", p.removeRequest(true))
	p.follow("remove_with_schedule", jobIDs(status, body), before)

	// The certificate must not stay in the store: remove it once more if it is still listed.
	if listed, _, err := deployIntListed(p.lab.client, p.certID, p.storeID); err != nil || listed {
		t.Logf("cleanup: the certificate is still listed (%v, %v): removing it", listed, err)
		st, bd := p.send("cleanup_remove", "CertificateStores/Certificates/Remove", p.removeRequest(true))
		p.follow("cleanup_remove", jobIDs(st, bd), p.snapshot("cleanup: before"))
	}
	listed, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
	p.set("cleanup.certificate_still_listed", fmt.Sprintf("%v (read error: %v)", listed, err))
}
