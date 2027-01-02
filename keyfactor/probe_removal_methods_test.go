package keyfactor

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// TestProbe_RemovalMethods is an investigation probe, not a test: it looks for a way to remove a certificate from a store
// WITHOUT an inventory following, so the "no newer inventory than last_job_history_id" rule can be tested end to end.
// It runs only with PROBE_REMOVAL_METHODS=1 and a PROBE_CASE (make api-probe-removal-methods PROBE_CASE=P1
// KEYFACTOR_ENV_FILE=<env file>), creates a throwaway certificate and store (tf-int-test-deploy-probe-*) through the
// provider, deploys the certificate, and removes everything it created. Cases:
//
//	P1   clear the schedule (inventory_schedule = ""): does it remove the queued inventory job, and does an inventory
//	     run in the next minutes?
//	P2a  POST Remove (Immediate), then at once clear the schedule with a PUT of the store (an empty InventorySchedule)
//	P2b  POST Remove (Immediate), then at once unschedule the inventory job that the request queued
//	     (POST /OrchestratorJobs/Unschedule)
//	P3   POST Remove with an ExactlyOnce schedule a day away: is an inventory queued or run, does the management job
//	     wait? Then whatever it queued is unscheduled.
//	P4   delete the certificate's secret in the cluster, not through Command (kubectl, the lab's KFCLAB_KUBECONFIG and
//	     KFCLAB_KUBE_CONTEXT): no inventory should run and Command should keep listing the certificate; then an
//	     inventory is triggered (POST /CertificateStores/Schedule, Immediate) and Command should stop listing it. Run as
//	     Terraform steps, so the plan after the deletion and after the inventory is checked too.
//
// Each observation is a "PROBE key=value" line at the end of the run.
func TestProbe_RemovalMethods(t *testing.T) {
	if os.Getenv("PROBE_REMOVAL_METHODS") != "1" {
		t.Skip("investigation probe: run it with make api-probe-removal-methods PROBE_CASE=P1 KEYFACTOR_ENV_FILE=<env file>")
	}
	probeCase := os.Getenv("PROBE_CASE")
	switch probeCase {
	case "P1", "P2a", "P2b", "P2c", "P3", "P4":
	default:
		t.Fatalf("PROBE_CASE must be one of P1, P2a, P2b, P2c, P3, P4, got %q", probeCase)
	}
	lab := newDeployIntLab(t, "probe-"+strings.ToLower(probeCase))
	p := &mgmtProbe{t: t, lab: lab, results: map[string]string{}, alias: os.Getenv("PROBE_ALIAS")}
	defer p.report()
	p.set("lab.store_type", lab.storeType)
	p.set("case", probeCase)

	// The deployment's attributes: the wait bound, and the entry alias a store type such as K8SPKCS12 requires.
	attrs := []string{`deployment_timeout = "` + deployIntTimeout + `"`}
	if p.alias != "" {
		attrs = append(attrs, `certificate_alias = "`+p.alias+`"`)
	}
	created := lab.config("", attrs...)
	var first deployIntState
	var baseInventory int64

	steps := []resource.TestStep{
		{
			// The deployment is created and confirmed; Command has given the store a schedule.
			Config: created,
			Check: lab.checkConfirmed(&first, func(*terraform.State) error {
				p.certID, p.storeID = first.CertID, first.StoreID
				s := p.snapshot("deployed")
				baseInventory = s.NewestInventory
				p.set("deployed.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
				p.set("deployed.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
				return nil
			}),
		},
	}

	switch probeCase {
	case "P1":
		steps = append(steps, resource.TestStep{
			Config: lab.config(deployIntClearSchedule, attrs...),
			Check: func(*terraform.State) error {
				s := p.snapshot("P1: right after the clear")
				p.set("P1.after_clear.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
				p.set("P1.after_clear.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
				p.watch("P1.wait", 200*time.Second, baseInventory)
				return nil
			},
		})

	case "P2a", "P2b", "P3":
		// skip_removal: the probe removes the certificate itself, so the destroy has nothing to remove.
		cleared := lab.config(deployIntClearSchedule, append(append([]string{}, attrs...), `skip_removal = true`)...)
		steps = append(steps,
			resource.TestStep{
				Config: cleared,
				Check: func(*terraform.State) error {
					s := p.snapshot("cleared")
					baseInventory = s.NewestInventory
					p.set("cleared.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
					p.set("cleared.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
					return nil
				},
			},
			resource.TestStep{
				PreConfig: func() {
					switch probeCase {
					case "P2a":
						p.probeP2("P2a", baseInventory, p.clearByUpdate)
					case "P2b":
						p.probeP2("P2b", baseInventory, p.clearByUnschedule)
					case "P3":
						p.probeP3(baseInventory)
					}
					p.ensureCertificateRemoved()
				},
				// Only the certificate and the store remain in the configuration: the deployment is destroyed
				// (skip_removal), whatever the refresh made of it.
				Config: lab.certConfig + "\n" + lab.storeConfig(deployIntClearSchedule),
			},
		)

	case "P4":
		cleared := lab.config(deployIntClearSchedule, attrs...)
		steps = append(steps,
			resource.TestStep{
				Config: cleared,
				Check: func(*terraform.State) error {
					s := p.snapshot("cleared")
					baseInventory = s.NewestInventory
					p.set("cleared.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
					p.set("cleared.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
					return nil
				},
			},
			resource.TestStep{
				// The certificate's secret is deleted in the cluster; nothing tells Command. After 3+ minutes no inventory
				// has run and Command still lists the certificate, so the refresh keeps the deployment (empty plan).
				PreConfig: func() { p.probeP4Delete(baseInventory) },
				Config:    cleared,
				PlanOnly:  true,
			},
			resource.TestStep{
				// An inventory is triggered: Command stops listing the certificate, and the refresh reports it removed.
				PreConfig:          func() { p.probeP4Inventory(baseInventory) },
				Config:             cleared,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			resource.TestStep{
				// The apply redeploys. The store's schedule is left unset in the configuration from here: Command gives the
				// store a schedule again when the certificate is added, and inventory_schedule = "" would then be drift.
				Config: created,
				Check:  lab.checkConfirmed(&deployIntState{}),
			},
			resource.TestStep{Config: created, PlanOnly: true},
		)

	case "P2c":
		// The same end-to-end path as P4, with the certificate removed through Command: Remove (Immediate), and at once a
		// PUT of the store that takes the schedule (and with it the queued inventory job) off, with the store's properties
		// as Command returns them, so nothing in the request depends on the store type.
		cleared := lab.config(deployIntClearSchedule, attrs...)
		steps = append(steps,
			resource.TestStep{
				Config: cleared,
				Check: func(*terraform.State) error {
					s := p.snapshot("cleared")
					baseInventory = s.NewestInventory
					p.set("cleared.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
					p.set("cleared.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
					return nil
				},
			},
			resource.TestStep{
				PreConfig: func() { p.probeP2("P2c", baseInventory, p.clearByRoundTrip) },
				Config:    cleared,
				PlanOnly:  true,
			},
			resource.TestStep{
				PreConfig:          func() { p.probeP4Inventory(baseInventory) },
				Config:             cleared,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			resource.TestStep{
				Config: created,
				Check:  lab.checkConfirmed(&deployIntState{}),
			},
			resource.TestStep{Config: created, PlanOnly: true},
		)
	}

	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: testAccProtoV6ProviderFactories, Steps: steps})
}

// watch waits for d and records whether an inventory ran in it (a newest inventory row newer than base) and whether
// Command lists the certificate.
func (p *mgmtProbe) watch(key string, d time.Duration, base int64) {
	time.Sleep(d)
	s := p.snapshot(key + ": after the wait")
	listed, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
	p.set(key+".inventory_ran", fmt.Sprintf("%v (newest inventory row %d, baseline %d)", s.NewestInventory > base, s.NewestInventory, base))
	p.set(key+".schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
	p.set(key+".scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
	p.set(key+".command_lists_certificate", fmt.Sprintf("%v (read error: %v)", listed, err))
}

// probeK8SProps is the property set testAccCertStoreConfig gives a K8S store, for an update of a probe store.
func probeK8SProps(storeType string) (map[string]interface{}, *api.UpdateStorePasswordConfig) {
	props := map[string]interface{}{"KubeSecretType": "tls", "ServerUseSsl": "true", "ServerUsername": "kubeconfig"}
	var password *api.UpdateStorePasswordConfig
	if strings.EqualFold(storeType, "k8spkcs12") {
		props["KubeSecretType"] = "pkcs12"
		props["CertificateDataFieldName"] = "pfx"
		password = createPasswordConfig("Tftest123456")
	}
	return props, password
}

// clearByUpdate takes the schedule off the store with a PUT of the store (an empty InventorySchedule), the way the
// provider's inventory_schedule = "" does.
func (p *mgmtProbe) clearByUpdate() string {
	c := p.lab.client
	src, err := c.GetCertificateStoreByID(p.storeID)
	if err != nil {
		return "cannot read the store: " + err.Error()
	}
	props, password := probeK8SProps(p.lab.storeType)
	f := false
	empty := ""
	_, err = c.UpdateStore(&api.UpdateStoreFctArgs{
		Id:                    p.storeID,
		ClientMachine:         src.ClientMachine,
		StorePath:             src.StorePath,
		CertStoreType:         src.CertStoreType,
		AgentId:               p.lab.agentID,
		Approved:              &f,
		CreateIfMissing:       &f,
		Properties:            props,
		AgentAssigned:         &f,
		ContainerName:         &empty,
		InventorySchedule:     &api.InventorySchedule{},
		SetNewPasswordAllowed: &f,
		Password:              password,
	})
	if err != nil {
		return "PUT failed: " + err.Error()
	}
	return "PUT ok"
}

// clearByRoundTrip takes the schedule off with a PUT of the store whose properties are the ones Command returns for it
// (credential values masked, which Command takes as "unchanged"): nothing in the request depends on the store type.
func (p *mgmtProbe) clearByRoundTrip() string {
	c := p.lab.client
	src, err := c.GetCertificateStoreByID(p.storeID)
	if err != nil {
		return "cannot read the store: " + err.Error()
	}
	_, err = c.UpdateStore(&api.UpdateStoreFctArgs{
		Id:                p.storeID,
		ClientMachine:     src.ClientMachine,
		StorePath:         src.StorePath,
		CertStoreType:     src.CertStoreType,
		AgentId:           p.lab.agentID,
		PropertiesString:  src.PropertiesString,
		InventorySchedule: &api.InventorySchedule{},
	})
	if err != nil {
		return "PUT failed: " + err.Error()
	}
	return "PUT ok"
}

// storeScheduledJobs are the scheduled jobs of the probe store (the management job and the inventory job).
func (p *mgmtProbe) storeScheduledJobs() []api.ScheduledJob {
	store, err := getStoreIdentity(p.lab.client, p.storeID)
	if err != nil {
		return nil
	}
	jobs, _ := listScheduledJobs(p.lab.client, func(j api.ScheduledJob) bool { return strings.EqualFold(j.Target, store.target()) }, false)
	return jobs
}

// unschedule posts the job ids to POST /OrchestratorJobs/Unschedule and records the answer.
func (p *mgmtProbe) unschedule(key string, ids []string) string {
	if len(ids) == 0 {
		return "no job to unschedule"
	}
	status, body := p.send(key, "OrchestratorJobs/Unschedule", map[string]interface{}{"JobIds": ids})
	return fmt.Sprintf("HTTP %d %s", status, body)
}

// clearByUnschedule unschedules the store's inventory job (the one the request queued).
func (p *mgmtProbe) clearByUnschedule() string {
	var ids []string
	for _, j := range p.storeScheduledJobs() {
		if strings.Contains(strings.ToLower(j.JobType), "inventory") {
			ids = append(ids, j.Id)
		}
	}
	return p.unschedule("P2b.unschedule_inventory", ids)
}

// probeP2 sends a Remove (Immediate) and clears the schedule at once.
func (p *mgmtProbe) probeP2(key string, base int64, clear func() string) {
	before := p.snapshot(key + ": before the Remove")
	p.set(key+".schedule_before", fmt.Sprintf("%v (%s)", before.ScheduleSet, before.Schedule))
	start := time.Now()
	status, body := p.send(key+".remove", "CertificateStores/Certificates/Remove", p.removeRequestWith(&api.InventorySchedule{Immediate: boolToPointer(true)}))
	requestTook := time.Since(start)
	cleared := time.Now()
	result := clear()
	p.set(key+".clear_result", result)
	p.set(key+".remove_request_took", requestTook.Round(10*time.Millisecond).String())
	p.set(key+".clear_started_after_request_returned", time.Since(cleared).Round(10*time.Millisecond).String()+" is how long the clear took; it started at once")
	after := p.snapshot(key + ": right after the clear")
	p.set(key+".after_clear.schedule", fmt.Sprintf("%v (%s)", after.ScheduleSet, after.Schedule))
	p.set(key+".after_clear.scheduled_jobs", fmt.Sprintf("%d %v", len(after.ScheduledJobs), after.ScheduledJobs))
	for _, id := range jobIDs(status, body) {
		deployIntWait(10*time.Minute, 10*time.Second, func() (bool, string) {
			r, err := deployIntJobRow(p.lab.client, id)
			if err != nil || r == nil {
				return false, "no row yet"
			}
			p.set(key+".remove_job", fmt.Sprintf("row %d status %d result %d", r.JobHistoryId, r.Status, r.Result))
			return r.Status == api.JobStatusCompleted, "completed?"
		})
	}
	p.watch(key+".wait", 200*time.Second, base)
}

// probeP3 sends a Remove with an ExactlyOnce schedule a day away.
func (p *mgmtProbe) probeP3(base int64) {
	key := "P3"
	before := p.snapshot(key + ": before the Remove")
	p.set(key+".schedule_before", fmt.Sprintf("%v (%s)", before.ScheduleSet, before.Schedule))
	when := time.Now().UTC().Add(24 * time.Hour)
	p.send(key+".remove", "CertificateStores/Certificates/Remove",
		p.removeRequestWith(&api.InventorySchedule{ExactlyOnce: &api.InventoryOnce{Time: when.Format("2006-01-02T15:04:05Z")}}))
	at := p.snapshot(key + ": right after the request")
	p.set(key+".at_request.schedule", fmt.Sprintf("%v (%s)", at.ScheduleSet, at.Schedule))
	p.set(key+".at_request.scheduled_jobs", fmt.Sprintf("%d %v", len(at.ScheduledJobs), at.ScheduledJobs))
	p.watch(key+".wait", 200*time.Second, base)
	// Unscheduling takes the management job ids only: Command refuses an inventory job ("An inventory schedule cannot be
	// unscheduled from here") and with it the whole request, so the inventory job goes with the store's schedule instead.
	var ids []string
	for _, j := range p.storeScheduledJobs() {
		if strings.Contains(strings.ToLower(j.JobType), "management") {
			ids = append(ids, j.Id)
		}
	}
	p.set(key+".cleanup_unschedule_management", p.unschedule(key+".cleanup", ids))
	time.Sleep(10 * time.Second)
	p.set(key+".scheduled_jobs_after_unschedule", fmt.Sprintf("%d %v", len(p.storeScheduledJobs()), p.storeScheduledJobs()))
	p.set(key+".cleanup_clear_schedule", p.clearByUpdate())
	time.Sleep(10 * time.Second)
	left := p.storeScheduledJobs()
	set, what, _ := deployIntScheduleSet(p.lab.client, p.storeID)
	p.set(key+".scheduled_jobs_after_clear", fmt.Sprintf("%d %v; store schedule %v (%s)", len(left), left, set, what))
}

// ensureCertificateRemoved removes the certificate through Command, with an Immediate Remove, if it is still listed.
func (p *mgmtProbe) ensureCertificateRemoved() {
	listed, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
	if err == nil && !listed {
		return
	}
	p.t.Logf("cleanup: Command still lists the certificate (%v, %v): removing it", listed, err)
	status, body := p.send("cleanup_remove", "CertificateStores/Certificates/Remove", p.removeRequestWith(&api.InventorySchedule{Immediate: boolToPointer(true)}))
	for _, id := range jobIDs(status, body) {
		deployIntWait(10*time.Minute, 10*time.Second, func() (bool, string) {
			r, err := deployIntJobRow(p.lab.client, id)
			return err == nil && r != nil && r.Status == api.JobStatusCompleted, "waiting for the removal job"
		})
	}
	deployIntWait(5*time.Minute, 10*time.Second, func() (bool, string) {
		l, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
		return err == nil && !l, "waiting for Command to stop listing the certificate"
	})
}

// deleteProbeSecret deletes the probe's own secret in the cluster of the lab (kubectl, KFCLAB_KUBECONFIG and
// KFCLAB_KUBE_CONTEXT): the store path is "<namespace>/<secret>", and only a secret named tf-int-test-deploy-* is deleted.
func (p *mgmtProbe) deleteProbeSecret() string {
	kubeconfig, kubeContext := os.Getenv("KFCLAB_KUBECONFIG"), os.Getenv("KFCLAB_KUBE_CONTEXT")
	if kubeconfig == "" || kubeContext == "" {
		return "KFCLAB_KUBECONFIG or KFCLAB_KUBE_CONTEXT is not set"
	}
	ns, name, ok := strings.Cut(p.lab.storePath, "/")
	if !ok || ns == "" || !strings.HasPrefix(name, "tf-int-test-deploy-") {
		return fmt.Sprintf("store path %q is not <namespace>/tf-int-test-deploy-*: not touching it", p.lab.storePath)
	}
	run := func(args ...string) string {
		out, err := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig, "--context", kubeContext, "-n", ns}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)) + fmt.Sprintf(" (err: %v)", err)
	}
	before := run("get", "secret", name, "-o", "name")
	deleted := run("delete", "secret", name)
	after := run("get", "secret", name, "-o", "name")
	return fmt.Sprintf("namespace %s: get before: %s; delete: %s; get after: %s", ns, before, deleted, after)
}

// probeP4Delete deletes the secret in the cluster and watches Command for 3+ minutes.
func (p *mgmtProbe) probeP4Delete(base int64) {
	p.set("P4.kubectl", p.deleteProbeSecret())
	p.watch("P4.after_delete", 200*time.Second, base)
}

// probeP4Inventory triggers an inventory of the store and waits for Command to stop listing the certificate.
func (p *mgmtProbe) probeP4Inventory(base int64) {
	status, body := p.send("P4.inventory_now", "CertificateStores/Schedule", map[string]interface{}{
		"StoreIds": []string{p.storeID},
		"Schedule": map[string]interface{}{"Immediate": true},
	})
	_ = status
	_ = body
	deployIntWait(8*time.Minute, 10*time.Second, func() (bool, string) {
		l, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
		return err == nil && !l, "waiting for Command to stop listing the certificate"
	})
	s := p.snapshot("P4: after the inventory")
	listed, _, err := deployIntListed(p.lab.client, p.certID, p.storeID)
	p.set("P4.after_inventory.inventory_ran", fmt.Sprintf("%v (newest inventory row %d, baseline %d)", s.NewestInventory > base, s.NewestInventory, base))
	p.set("P4.after_inventory.schedule", fmt.Sprintf("%v (%s)", s.ScheduleSet, s.Schedule))
	p.set("P4.after_inventory.scheduled_jobs", fmt.Sprintf("%d %v", len(s.ScheduledJobs), s.ScheduledJobs))
	p.set("P4.after_inventory.command_lists_certificate", fmt.Sprintf("%v (read error: %v)", listed, err))
}
