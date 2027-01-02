package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// This file tracks the Command orchestrator job behind a keyfactor_certificate_deployment, so the
// resource can tell "the job has not run yet", "the job failed" and "the certificate is in the store"
// apart. The design rules it implements (see CHANGELOG v2.10.0):
//
//   - Only evidence of store contents (the certificate's Locations, or a store inventory that ran after
//     the deployment) confirms or refutes a deployment. A job result alone never confirms one: some
//     orchestrators report Success for an entry that never appears in the inventory.
//   - Job status says WHEN to look and supplies diagnostics. A final failure is Status = Completed with
//     Result = Failure; CompletedWillRetry is still pending, because Command runs it again.
//   - Read is side-effect free: it only reads, and never triggers an inventory or submits a job.
//   - Nothing here depends on the store type: every decision is made from API data.

// Values of the computed deployment_status attribute.
const (
	// deploymentStatusPending: the deployment job was submitted but its effect is not confirmed yet (the
	// job is queued or retrying, the wait ended first, or the job succeeded but the entry is not listed).
	deploymentStatusPending = "pending"
	// deploymentStatusConfirmed: the certificate was seen in the store (Locations or inventory).
	deploymentStatusConfirmed = "confirmed"
	// deploymentStatusFailed: Command reports the management job as finally failed.
	deploymentStatusFailed = "failed"
)

const (
	// managementJobExistsErrorCode is Command's ErrorCode for a management job that is already pending
	// (or retrying) for the same store, certificate and alias.
	managementJobExistsErrorCode = "0xA011000D"

	// scheduledJobsPageSize / scheduledJobsMaxPages bound the ScheduledJobs scan. The bound is a safety
	// stop against a server that ignores the page parameter; a store this busy is not expected.
	scheduledJobsPageSize = 1000
	scheduledJobsMaxPages = 20
	// jobHistoryPageSize / jobHistoryMaxPages bound the scan for a store's latest inventory row. JobHistory
	// has no store filter, so the newest inventory rows of every store are scanned, newest first, until one
	// of this store's rows is found. Hitting the bound means "no evidence", and every caller then keeps
	// the deployment rather than reporting it removed.
	jobHistoryPageSize = 100
	jobHistoryMaxPages = 10

	// consecutiveFreshInventoryPolls is how many consecutive polls must see a store inventory that ran
	// after the job, and still lacks the certificate, before the wait stops early. One poll could still
	// precede Command ingesting the inventory the job produced.
	consecutiveFreshInventoryPolls = 2
)

// jobIDPattern is the characters a Command job id (a GUID) is made of. Anything else (a quote, a space...)
// is never put into a query string.
var jobIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// deploymentTracking is the job-tracking part of a deployment's state: the three computed attributes.
// The zero value of each field means "not recorded" (null in state).
type deploymentTracking struct {
	Status string
	// JobID is the last management job submitted (or adopted after 0xA011000D) for the deployment.
	JobID string
	// HistoryID is the JobHistory row id Read measures inventory freshness against: the add job's own
	// row once the job has COMPLETED (succeeded or finally failed; zero while it is queued, running or being
	// retried, see storeJobWait.tracking), or, for a deployment created before job tracking or one that adopted
	// a certificate that was already in the store, the newest successful inventory row at the first refresh.
	HistoryID int64
}

func trackingFromModel(m CommandCertificateDeployment) deploymentTracking {
	t := deploymentTracking{}
	if !m.DeploymentStatus.Null && !m.DeploymentStatus.Unknown {
		t.Status = m.DeploymentStatus.Value
	}
	if !m.LastJobID.Null && !m.LastJobID.Unknown {
		t.JobID = m.LastJobID.Value
	}
	if !m.LastJobHistoryID.Null && !m.LastJobHistoryID.Unknown {
		t.HistoryID = m.LastJobHistoryID.Value
	}
	return t
}

// apply writes the tracking fields into m, with "not recorded" as null so they are always known values.
func (t deploymentTracking) apply(m *CommandCertificateDeployment) {
	m.DeploymentStatus = types.String{Null: t.Status == "", Value: t.Status}
	m.LastJobID = types.String{Null: t.JobID == "", Value: t.JobID}
	m.LastJobHistoryID = types.Int64{Null: t.HistoryID == 0, Value: t.HistoryID}
}

// isLegacy reports whether the state predates job tracking: nothing was recorded.
func (t deploymentTracking) isLegacy() bool { return t.JobID == "" && t.HistoryID == 0 }

// storeIdentity is how Command names a store in job rows, which carry no store id: ScheduledJobs rows
// have Target = "<ClientMachine> - <Storepath>" and JobHistory rows have ClientMachine and StorePath.
type storeIdentity struct {
	ClientMachine string
	StorePath     string
}

func (s storeIdentity) target() string { return s.ClientMachine + " - " + s.StorePath }

func (s storeIdentity) matchesRow(r api.JobHistoryEntry) bool {
	return strings.EqualFold(r.ClientMachine, s.ClientMachine) && strings.EqualFold(r.StorePath, s.StorePath)
}

// getStoreIdentity reads the store. A store that does not exist is returned as an error wrapping
// errCertificateStoreNotFound, so callers can tell a store deleted out of band from a transient failure.
func getStoreIdentity(conn *api.Client, storeId string) (storeIdentity, error) {
	store, err := readStoreIdentity(conn, storeId)
	if err != nil {
		if isStoreNotFoundError(err) {
			return storeIdentity{}, fmt.Errorf("%w: %s", errCertificateStoreNotFound, err.Error())
		}
		return storeIdentity{}, err
	}
	return store, nil
}

// readStoreIdentity reads the store and returns the go client's error unchanged, so a caller can classify it
// with a stricter test than getStoreIdentity's (Delete only takes isStoreConfirmedNotFoundError as a gone
// store, and needs the typed status for it, which getStoreIdentity's wrapping does not keep).
func readStoreIdentity(conn *api.Client, storeId string) (storeIdentity, error) {
	storeResp, err := conn.GetCertificateStoreByID(storeId)
	if err != nil {
		return storeIdentity{}, err
	}
	return storeIdentity{ClientMachine: storeResp.ClientMachine, StorePath: storeResp.StorePath}, nil
}

// storeGoneOrInventoryError classifies a failed read of the store's inventory. Command answers
// GET CertificateStores/{id}/Inventory for a deleted store with the same 404 "Unable to locate a
// certificate store ..." as GET CertificateStores/{id}, so an inventory error that looks like a
// not-found is confirmed with the store read itself (the only classifier of errCertificateStoreNotFound):
// when that read also says the store is gone, its error (wrapping errCertificateStoreNotFound) is
// returned. Any other case returns invErr unchanged, so a transient failure stays a generic read error.
func storeGoneOrInventoryError(conn *api.Client, storeId string, invErr error) error {
	if !isStoreNotFoundError(invErr) {
		return invErr
	}
	if _, storeErr := getStoreIdentity(conn, storeId); errors.Is(storeErr, errCertificateStoreNotFound) {
		return storeErr
	}
	return invErr
}

// ---- Command reads ----

// isManagementJobExists reports whether err is Command's "a management job already exists for this
// store, certificate and alias" (0xA011000D). The go client keeps the error code of a JSON error body in
// *api.CommandError; the text check is a fallback for a client that only kept the message.
func isManagementJobExists(err error) bool {
	if err == nil {
		return false
	}
	var ce *api.CommandError
	if errors.As(err, &ce) && ce.HasErrorCode(managementJobExistsErrorCode) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), strings.ToLower(managementJobExistsErrorCode))
}

// listScheduledJobs returns the scheduled jobs for which keep is true, scanning ScheduledJobs page by
// page (bounded by scheduledJobsMaxPages). With first set it stops at the first match.
func listScheduledJobs(conn *api.Client, keep func(api.ScheduledJob) bool, first bool) ([]api.ScheduledJob, error) {
	var out []api.ScheduledJob
	prevFirstID := ""
	for page := 1; page <= scheduledJobsMaxPages; page++ {
		rows, err := conn.GetScheduledJobs(&api.JobListArgs{ReturnLimit: scheduledJobsPageSize, PageReturned: page})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if keep(r) {
				out = append(out, r)
				if first {
					return out, nil
				}
			}
		}
		if len(rows) < scheduledJobsPageSize || rows[0].Id == prevFirstID {
			// A short page is the last one; an identical first row means the server ignored the page number.
			break
		}
		prevFirstID = rows[0].Id
	}
	return out, nil
}

// findScheduledManagementJobs returns the pending management jobs of the store (matched on Target, since
// ScheduledJobs cannot be filtered by store). Row JobTypes are "<store type>Management", so the generic
// kind is matched by suffix.
func findScheduledManagementJobs(conn *api.Client, store storeIdentity) ([]api.ScheduledJob, error) {
	return listScheduledJobs(conn, func(j api.ScheduledJob) bool {
		return strings.EqualFold(j.Target, store.target()) && strings.HasSuffix(strings.ToLower(j.JobType), "management")
	}, false)
}

// jobPhase is where a management job is, as far as Command's job lists say.
//
// Command keeps listing a job in ScheduledJobs long after its JobHistory row says Completed (hours to days,
// on Command 25.5.1 and 26.2.2). A listed job is therefore final when its newest row is Completed AND that
// row ended after the listing was requested (see listingIsLeftoverOf); a job whose listing cannot be shown to
// be a leftover (a timestamp is missing or unparseable, or it was requested again after the row ended, as a
// retried job is) is still queued, as it always was.
type jobPhase int

const (
	// jobPhaseQueued: no history row yet (listed or not), or a row that is not final (in process, or a status
	// this code does not know) while Command still lists the job, or a Completed row of an earlier attempt
	// while Command lists the job from a later request, or a Completed row that the listing cannot be shown
	// to be a leftover of.
	jobPhaseQueued jobPhase = iota
	// jobPhaseRunning: a history row exists and the job is in process (or in a state this code does not
	// know, which is treated as not final), and Command no longer lists it.
	jobPhaseRunning
	// jobPhaseRetrying: the last attempt failed but Command will run the job again (CompletedWillRetry).
	jobPhaseRetrying
	// jobPhaseSucceeded: the newest row is Completed with Success or Warning, and the job is not listed or
	// the listing is a leftover of that row.
	jobPhaseSucceeded
	// jobPhaseFailed: the newest row is Completed with Failure, which Command does not retry, and the job is
	// not listed or the listing is a leftover of that row. The only final failure.
	jobPhaseFailed
)

// final reports whether the job has finished, as opposed to queued, running or being retried.
func (p jobPhase) final() bool { return p == jobPhaseSucceeded || p == jobPhaseFailed }

type jobObservation struct {
	Phase jobPhase
	// Row is the newest JobHistory row of the job, nil when it has none yet.
	Row *api.JobHistoryEntry
}

// parseJobTimestamp parses a timestamp of a ScheduledJobs or JobHistory row. Command writes RFC 3339 with
// a zone (for example "2026-12-14T20:22:02.1230000Z" for Requested and "2026-12-14T20:26:00Z" for
// OperationEnd). A value that is empty, is not RFC 3339, or has no zone (so no instant can be told) is not
// parsed: callers then keep the behavior they had before timestamps were compared.
func parseJobTimestamp(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// listingIsLeftoverOf reports whether a ScheduledJobs entry is what is left of the attempt that the Completed
// history row records: the entry was requested strictly before that row ended. An entry requested later (the
// job was queued again, as a retried or rescheduled job is) is a live request, and when either timestamp is
// missing or unparseable the entry cannot be shown to be a leftover.
func listingIsLeftoverOf(listing *api.ScheduledJob, row *api.JobHistoryEntry) bool {
	requested, ok := parseJobTimestamp(listing.Requested)
	if !ok {
		return false
	}
	ended, ok := parseJobTimestamp(row.OperationEnd)
	if !ok {
		return false
	}
	return requested.Before(ended)
}

// jobPhaseOf is where a job is, from its newest JobHistory row (nil when it has none) and its ScheduledJobs
// entry (nil when Command does not list it). CompletedWillRetry is retrying and a job without a row is queued,
// listed or not. A Completed row is final (Success or Warning succeeded, Failure failed) when the job is not
// listed, or when its listing is a leftover of that row (listingIsLeftoverOf). A listed job whose listing is
// not shown to be a leftover is queued while the row is Completed (it was queued again, or the timestamps
// cannot tell), and listing also separates "queued" from "running" for a row that is not final.
func jobPhaseOf(row *api.JobHistoryEntry, listing *api.ScheduledJob) jobPhase {
	listed := listing != nil
	switch {
	case row == nil:
		return jobPhaseQueued
	case row.Status == api.JobStatusCompletedWillRetry:
		return jobPhaseRetrying
	case row.Status == api.JobStatusCompleted && row.Result == api.JobResultFailure && (!listed || listingIsLeftoverOf(listing, row)):
		return jobPhaseFailed
	case row.Status == api.JobStatusCompleted && (row.Result == api.JobResultSuccess || row.Result == api.JobResultWarning) &&
		(!listed || listingIsLeftoverOf(listing, row)):
		return jobPhaseSucceeded
	case listed:
		return jobPhaseQueued
	default:
		return jobPhaseRunning
	}
}

// newestJobRow returns the newest JobHistory row of the job (nil when it has none). A job has one row per
// attempt, and JobHistoryId increases with every attempt of the job (all its rows belong to one store), so the
// highest id is the newest attempt whatever order the rows come back in.
func newestJobRow(conn *api.Client, jobID string) (*api.JobHistoryEntry, error) {
	if !jobIDPattern.MatchString(jobID) {
		return nil, fmt.Errorf("job id %q is not a valid job id", jobID)
	}
	rows, err := conn.GetJobHistory(&api.JobListArgs{QueryString: fmt.Sprintf(`JobId -eq "%s"`, jobID), ReturnLimit: 25})
	if err != nil {
		return nil, fmt.Errorf("reading the job history of job '%s': %w", jobID, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].JobHistoryId > rows[j].JobHistoryId })
	return &rows[0], nil
}

// observeJob reads where the job is: its newest JobHistory row and its ScheduledJobs entry, which together
// say whether it is final (see jobPhaseOf).
func observeJob(conn *api.Client, jobID string) (jobObservation, error) {
	var obs jobObservation
	row, err := newestJobRow(conn, jobID)
	if err != nil {
		return obs, err
	}
	sched, err := listScheduledJobs(conn, func(j api.ScheduledJob) bool { return strings.EqualFold(j.Id, jobID) }, true)
	if err != nil {
		return obs, fmt.Errorf("reading the scheduled jobs: %w", err)
	}
	var listing *api.ScheduledJob
	if len(sched) > 0 {
		listing = &sched[0]
	}
	obs.Row = row
	obs.Phase = jobPhaseOf(row, listing)
	return obs, nil
}

// finishedListedJob is a job that Command still lists in ScheduledJobs although its JobHistory says it is final
// (its newest row is Completed and the listing was requested before that row ended).
type finishedListedJob struct {
	Job   api.ScheduledJob
	Row   *api.JobHistoryEntry
	Phase jobPhase
}

// pendingManagementJobs returns the management jobs of the store that are still pending, and, separately, the
// ones Command lists although their newest JobHistory row says they are final, by the same rule as jobPhaseOf
// (they are not pending and are never waited on or blocked by). A job whose history cannot be read, whose
// listing is not shown to be a leftover (a timestamp is missing or unparseable, or it was requested again after
// its row ended), or that has no Completed row is kept as pending: without evidence that it finished, Command's
// list is all there is.
func pendingManagementJobs(ctx context.Context, conn *api.Client, store storeIdentity) (pending []api.ScheduledJob, finished []finishedListedJob, err error) {
	jobs, err := findScheduledManagementJobs(conn, store)
	if err != nil {
		return nil, nil, err
	}
	for _, j := range jobs {
		row, rowErr := newestJobRow(conn, j.Id)
		if rowErr != nil {
			tflog.Debug(ctx, "Cannot read the job history of a listed management job; treating it as pending: "+rowErr.Error())
			pending = append(pending, j)
			continue
		}
		listing := j
		if phase := jobPhaseOf(row, &listing); phase.final() {
			finished = append(finished, finishedListedJob{Job: j, Row: row, Phase: phase})
			continue
		}
		pending = append(pending, j)
	}
	return pending, finished, nil
}

// jobResultName is the name of a JobHistory Result for a diagnostic.
func jobResultName(result int) string {
	switch result {
	case api.JobResultSuccess:
		return "Success"
	case api.JobResultWarning:
		return "Warning"
	case api.JobResultFailure:
		return "Failure"
	default:
		return "Unknown"
	}
}

// latestSuccessfulInventoryRow returns the newest successful Inventory row of the store, or nil when none
// was found within the scan bound. JobHistory has no store filter and its JobType filter accepts only the
// generic kinds (rows themselves carry store-type specific names), so the server filters on
// JobType = Inventory, sorts newest first, and the store and the result are matched here.
func latestSuccessfulInventoryRow(conn *api.Client, store storeIdentity) (*api.JobHistoryEntry, error) {
	for page := 1; page <= jobHistoryMaxPages; page++ {
		rows, err := conn.GetJobHistory(&api.JobListArgs{
			QueryString:    `JobType -eq "Inventory"`,
			SortField:      "OperationEnd",
			SortDescending: true,
			ReturnLimit:    jobHistoryPageSize,
			PageReturned:   page,
		})
		if err != nil {
			return nil, fmt.Errorf("reading the inventory job history: %w", err)
		}
		var best *api.JobHistoryEntry
		for i := range rows {
			r := rows[i]
			if store.matchesRow(r) && r.Status == api.JobStatusCompleted && r.Result == api.JobResultSuccess {
				// Ids are ordered within one store, so the highest id is the newest row.
				if best == nil || r.JobHistoryId > best.JobHistoryId {
					best = &rows[i]
				}
			}
		}
		if best != nil {
			return best, nil
		}
		if len(rows) < jobHistoryPageSize {
			break
		}
	}
	return nil, nil
}

// ---- the wait for a store job ----

type storeJobOutcome int

const (
	// storeJobPending: the wait has not finished.
	storeJobPending storeJobOutcome = iota
	// storeJobEffective: the store shows the wanted state (certificate present for an add, absent for a
	// removal). The only outcome that confirms.
	storeJobEffective
	// storeJobFailed: Command reports the job as finally failed and the store does not show the wanted state.
	storeJobFailed
	// storeJobNoEffect: the job succeeded and a store inventory that ran after it does not show the
	// wanted state, so waiting longer cannot help.
	storeJobNoEffect
)

// preSubmitSnapshot is what the store showed just before a job was submitted. It is what lets a poll tell a
// store state that the job produced from one that was already there: the store showing the wanted state is
// evidence of the job only when it did not show it before.
type preSubmitSnapshot struct {
	// HeldBefore: the store already showed the wanted state when the job was submitted (for an add, the
	// certificate was already at the alias; for a removal, the store had never listed the certificate there).
	// Showing it again then proves nothing about the job, so it is accepted only together with a settled job
	// or an inventory that ran after the submission (see storeJobWait.poll).
	HeldBefore bool
	// InventoryBaseline is the id of the newest successful Inventory row of the store at that moment; an
	// inventory row with a higher id ran after the submission. It is only read (and BaselineKnown only set)
	// when HeldBefore, the one case that needs it.
	InventoryBaseline int64
	BaselineKnown     bool
}

// snapshotBeforeSubmit records the pre-submit state a poll needs. heldBefore is whether the store already
// showed the wanted state; the inventory baseline is read only in that case, and only when the store is
// identified (storeKnown), since JobHistory is matched to a store by its identity. A baseline that cannot be
// read leaves BaselineKnown false: the wait then accepts the held state only once the job has settled.
func snapshotBeforeSubmit(ctx context.Context, conn *api.Client, store storeIdentity, storeKnown, heldBefore bool) preSubmitSnapshot {
	snap := preSubmitSnapshot{HeldBefore: heldBefore}
	if !heldBefore || !storeKnown {
		return snap
	}
	row, err := latestSuccessfulInventoryRow(conn, store)
	if err != nil {
		tflog.Warn(ctx, "Cannot read the inventory job history before submitting the job: "+err.Error())
		return snap
	}
	snap.BaselineKnown = true
	if row != nil {
		snap.InventoryBaseline = row.JobHistoryId
	}
	return snap
}

// storeJobWait is the poll of a deployment (add) or removal job. effective reports whether the store
// already shows the wanted state; it is evidence from the store, and the job's own result never replaces it.
type storeJobWait struct {
	conn  *api.Client
	jobID string
	store storeIdentity
	// effective is evidence from the store, never the job's own result.
	effective func(ctx context.Context) (bool, error)
	// before is what the store showed before the job was submitted. The zero value (the wanted state did
	// not hold) means the store showing it is evidence of the job on its own.
	before preSubmitSnapshot

	// Observations, kept for the diagnostics and the state the caller writes.
	Outcome     storeJobOutcome
	Phase       jobPhase
	Row         *api.JobHistoryEntry
	trackingErr error
	freshRounds int
}

// poll is the check function of waitUntil. The store is read first, every time; the job is only a fallback
// for what the store cannot settle:
//
//  1. The store shows the wanted state: effective (confirmed), whatever the job's listing or phase says
//     (Command keeps finished jobs listed for hours or days, and JobHistory's end time is minute-granular, so
//     a job can look unfinished long after the store shows its result). The exception is a state that was
//     already held before the job was submitted (before.HeldBefore): that is not evidence of the job, so it
//     counts only once the job has succeeded, or an inventory that ran after the submission shows it. A job
//     that failed (or is still queued, running or retried) with no such inventory leaves it to the job.
//  2. The job finally failed: failed.
//  3. The job succeeded and consecutiveFreshInventoryPolls inventories that ran after it still do not show
//     the wanted state: no effect.
//  4. Otherwise keep polling; the wait's timeout is the last fallback.
//
// When the job cannot be followed (no job id, or its lists cannot be read, for example without the
// permission), the store contents alone decide, held before or not.
func (w *storeJobWait) poll(ctx context.Context) (bool, error) {
	shown, err := w.effective(ctx)
	if err != nil {
		return false, err
	}
	followJob := w.jobID != "" && w.trackingErr == nil
	if shown && (!w.before.HeldBefore || !followJob) {
		w.Outcome = storeJobEffective
		return true, nil
	}
	if !followJob {
		return false, nil
	}

	obs, err := observeJob(w.conn, w.jobID)
	if err != nil {
		// Job tracking is a refinement: when Command's job lists cannot be read (for example the
		// API user lacks the permission), fall back to waiting on the store contents alone.
		tflog.Warn(ctx, "Cannot read the orchestrator job lists; waiting on the store contents only: "+err.Error())
		w.trackingErr = err
		if shown {
			w.Outcome = storeJobEffective
			return true, nil
		}
		return false, nil
	}
	w.Phase, w.Row = obs.Phase, obs.Row

	if shown {
		// The state was already held before the job was submitted (see above): the store alone is no evidence.
		if obs.Phase == jobPhaseSucceeded || w.inventoryRanAfterSubmit(ctx) {
			w.Outcome = storeJobEffective
			return true, nil
		}
	}
	if obs.Phase == jobPhaseFailed {
		w.Outcome = storeJobFailed
		return true, nil
	}
	if obs.Phase == jobPhaseSucceeded && obs.Row != nil {
		fresh, err := latestSuccessfulInventoryRow(w.conn, w.store)
		switch {
		case err != nil:
			tflog.Warn(ctx, "Cannot read the inventory job history: "+err.Error())
			w.freshRounds = 0
		case fresh != nil && fresh.JobHistoryId > obs.Row.JobHistoryId:
			w.freshRounds++
		default:
			w.freshRounds = 0
		}
		if w.freshRounds >= consecutiveFreshInventoryPolls {
			w.Outcome = storeJobNoEffect
			return true, nil
		}
	}
	return false, nil
}

// inventoryRanAfterSubmit reports whether a successful inventory of the store ran after the job was
// submitted: its row is newer than the baseline taken before the submission. False when the baseline is
// unknown or the inventory history cannot be read (no evidence).
func (w *storeJobWait) inventoryRanAfterSubmit(ctx context.Context) bool {
	if !w.before.BaselineKnown {
		return false
	}
	row, err := latestSuccessfulInventoryRow(w.conn, w.store)
	if err != nil {
		tflog.Warn(ctx, "Cannot read the inventory job history: "+err.Error())
		return false
	}
	return row != nil && row.JobHistoryId > w.before.InventoryBaseline
}

// observeAfterConfirm reads the job once more after the store has confirmed the deployment, best effort, so
// that its history row can be recorded when the job has already completed (see tracking). The store decides
// the outcome, so a job that cannot be read or has not completed changes nothing: the row is then recorded by
// a later refresh (evaluateDeploymentOnRead records it while the certificate is present).
func (w *storeJobWait) observeAfterConfirm(ctx context.Context) {
	if w.jobID == "" || w.trackingErr != nil || (w.Phase.final() && w.Row != nil) {
		return
	}
	obs, err := observeJob(w.conn, w.jobID)
	if err != nil {
		tflog.Debug(ctx, "Cannot read the job after the store confirmed the deployment: "+err.Error())
		return
	}
	w.Phase, w.Row = obs.Phase, obs.Row
	if obs.Phase == jobPhaseFailed {
		tflog.Info(ctx, "The store shows the certificate although deployment job '"+w.jobID+"' is recorded as failed; the deployment is confirmed from the store")
	}
}

// run waits, for at most timeout, for the job. It returns an error wrapping errDeploymentWaitTimedOut or
// errDeploymentWaitCancelled when the wait expired (see isDeploymentWaitExpired) and any read error of
// the store contents unchanged; the observations are in w either way.
func (w *storeJobWait) run(ctx context.Context, timeout time.Duration, policy waitPolicy, what string) error {
	return waitUntil(ctx, timeout, policy, what, w.poll)
}

// tracking is the job-tracking state to record after the wait.
//
// The history row is recorded only once the job has completed (it succeeded or finally failed): that row is the
// freshness baseline of Read, and a recorded row also tells Read that the job has been dealt with. A wait that ends
// while the job is queued, running or being retried (a bounded wait that expired, or Ctrl-C) records no row, so the
// next refresh looks at the job again (evaluateDeploymentOnRead does that while no row is recorded) and records its
// outcome: a later final failure becomes deployment_status "failed", and a later success is confirmed through the
// store contents as usual. Recording the row of a job that is still running would hide that outcome for good.
func (w *storeJobWait) tracking(status string) deploymentTracking {
	t := deploymentTracking{Status: status, JobID: w.jobID}
	if w.Row != nil && (w.Phase == jobPhaseSucceeded || w.Phase == jobPhaseFailed) {
		t.HistoryID = w.Row.JobHistoryId
	}
	return t
}

// describe says where the job stands, for a diagnostic.
func (w *storeJobWait) describe() string {
	if w.jobID == "" {
		return "No job id was returned for the request, so the job itself could not be followed."
	}
	if w.trackingErr != nil {
		return fmt.Sprintf("Job '%s' could not be followed (%s), so only the store contents were checked.", w.jobID, w.trackingErr.Error())
	}
	return describeJob(w.jobID, w.Phase, w.Row)
}

func describeJob(jobID string, phase jobPhase, row *api.JobHistoryEntry) string {
	msg := ""
	if row != nil && strings.TrimSpace(row.Message) != "" {
		msg = ": " + strings.TrimSpace(row.Message)
	}
	switch phase {
	case jobPhaseQueued:
		return fmt.Sprintf("Job '%s' has not completed yet (it is queued until the orchestrator picks it up).", jobID)
	case jobPhaseRunning:
		return fmt.Sprintf("Job '%s' is running.", jobID)
	case jobPhaseRetrying:
		return fmt.Sprintf("Job '%s' failed an attempt and Command will retry it%s.", jobID, msg)
	case jobPhaseSucceeded:
		return fmt.Sprintf("Job '%s' completed successfully.", jobID)
	default:
		return fmt.Sprintf("Job '%s' failed in Command%s.", jobID, msg)
	}
}

// ---- diagnostics ----

// deploymentJobFailedMessage is the detail shared by the Create/Update warning and error for a job that
// Command reports as finally failed.
func deploymentJobFailedMessage(certificateId int64, storeId, alias, jobID string, row *api.JobHistoryEntry) string {
	msg := "(Command gave no message)"
	if row != nil && strings.TrimSpace(row.Message) != "" {
		msg = strings.TrimSpace(row.Message)
	}
	return fmt.Sprintf(
		"The deployment job '%s' for certificate '%d'%s to store '%s' failed in Command and will not be retried: %s.",
		jobID, certificateId, aliasParenthetical(alias), storeId, msg,
	)
}

// deploymentJobFailedWarning is the Create/Update WARNING for a failed job (the default, without
// fail_on_job_failure): the deployment is recorded with deployment_status = "failed".
func deploymentJobFailedWarning(certificateId int64, storeId, alias, jobID string, row *api.JobHistoryEntry) (summary, detail string) {
	return "Deployment job failed.",
		deploymentJobFailedMessage(certificateId, storeId, alias, jobID, row) +
			" The deployment has been recorded in Terraform state with deployment_status = \"failed\". A Command admin may retry the job " +
			"(Orchestrator Jobs in the Command portal), or fix the cause and run `terraform apply -replace` on this resource. " +
			"Set `fail_on_job_failure = true` to make a failed job an error instead."
}

// deploymentJobFailedError is the Create/Update ERROR for a failed job with fail_on_job_failure = true.
func deploymentJobFailedError(certificateId int64, storeId, alias, jobID string, row *api.JobHistoryEntry, creating bool) (summary, detail string) {
	kept := "The deployment was not recorded in Terraform state; the next apply checks the store first and adopts the certificate if it landed, or submits the job again."
	if !creating {
		kept = "The previous state has been kept."
	}
	return "Deployment job failed.",
		deploymentJobFailedMessage(certificateId, storeId, alias, jobID, row) + " " + kept +
			" A Command admin may retry the job in Command."
}

// deploymentNoEffectWarning is the Create/Update WARNING for a job that succeeded although the certificate
// is not listed by an inventory that ran after it.
func deploymentNoEffectWarning(certificateId int64, storeId, alias, jobID string) (summary, detail string) {
	return "Deployment job succeeded but the certificate is not in the store inventory.",
		fmt.Sprintf(
			"Job '%s' reported success for certificate '%d'%s in store '%s', but a store inventory that ran after it does not list the "+
				"certificate. Job success alone does not confirm a deployment, so it is recorded with deployment_status = \"pending\". "+
				"Some orchestrators report success for an entry they do not keep; check the entry in the store and the `certificate_alias` "+
				"(it must match the alias exactly as the store inventory reports it). Because inventory has never listed the certificate for this deployment (inventory_confirmed is false), "+
				"later refreshes keep it with a warning and never redeploy it automatically; a refresh confirms it as soon as the certificate is listed, "+
				"or run `terraform apply -replace=<address of this deployment>` to submit the job again.",
			jobID, certificateId, aliasParenthetical(alias), storeId,
		)
}

// deploymentPendingWarning is the Create/Update WARNING for a wait that expired (timeout or interrupt).
func deploymentPendingWarning(
	source string, certificateId int64, storeId, alias string, timeout time.Duration, waitErr error, w *storeJobWait,
) (summary, detail string) {
	summary, detail = deploymentNotConfirmedWarningFrom(source, certificateId, storeId, alias, timeout, waitErr)
	return summary, detail + " Deployment status: pending. " + w.describe()
}

// deploymentRemovalFailedError is the Delete ERROR for a removal job that failed. State is always kept.
func deploymentRemovalFailedError(certificateId int64, storeId, alias, jobID string, row *api.JobHistoryEntry) (summary, detail string) {
	msg := "(Command gave no message)"
	if row != nil && strings.TrimSpace(row.Message) != "" {
		msg = strings.TrimSpace(row.Message)
	}
	return "Removal job failed.",
		fmt.Sprintf(
			"The removal job '%s' for certificate '%d'%s in store '%s' failed in Command and will not be retried: %s. The deployment has been "+
				"kept in Terraform state so the certificate is not left in the store untracked (this does not depend on `fail_on_job_failure`). "+
				"A Command admin may retry the job; then run `terraform destroy` again.",
			jobID, certificateId, aliasParenthetical(alias), storeId, msg,
		)
}

// deploymentRemovalNoEffectError is the Delete ERROR for a removal job that succeeded although the
// certificate is still listed by an inventory that ran after it.
func deploymentRemovalNoEffectError(certificateId int64, storeId, alias, jobID string) (summary, detail string) {
	return "Removal job succeeded but the certificate is still in the store inventory.",
		fmt.Sprintf(
			"Job '%s' reported success removing certificate '%d'%s from store '%s', but a store inventory that ran after it still lists "+
				"the certificate. The deployment has been kept in Terraform state. Check the entry in the store, and the `certificate_alias` "+
				"(it must match the alias exactly as the store inventory reports it), then run `terraform destroy` again.",
			jobID, certificateId, aliasParenthetical(alias), storeId,
		)
}

// deploymentBlockedByPendingJobError is the Delete ERROR when Command refuses the removal because the
// deployment's own add job is still pending. Unscheduling it is not done yet (it is the seam for a later
// release); the user can cancel it in Command.
func deploymentBlockedByPendingJobError(certificateId int64, storeId, alias, jobID string) (summary, detail string) {
	return "The deployment job is still pending in Command.",
		fmt.Sprintf(
			"Certificate '%d'%s cannot be removed from store '%s' while its deployment job '%s' is still pending or being retried. The "+
				"deployment has been kept in Terraform state. Cancel the job in Command (Orchestrator Jobs), or wait for it to complete, then "+
				"run `terraform destroy` again.",
			certificateId, aliasParenthetical(alias), storeId, jobID,
		)
}

// deploymentRemovalRefusedByFinishedJobError is the Delete ERROR when Command refuses the removal (and refuses
// it again when it is submitted a second time) and the only job it could mean is the deployment's own add job,
// which JobHistory shows as completed although Command still lists it in ScheduledJobs. The job is not pending,
// so this does not say it is; the provider cannot make Command drop the entry.
func deploymentRemovalRefusedByFinishedJobError(
	certificateId int64, storeId, alias string, job finishedListedJob,
) (summary, detail string) {
	return "Command refused the removal because of a completed deployment job.",
		fmt.Sprintf(
			"Command refused to remove certificate '%d'%s from store '%s' because a management job for the entry already exists, and "+
				"refused again when the removal was submitted a second time. The only job it could be is the deployment job '%s', which is "+
				"not pending: its job history shows it completed (%s, history record %d), although Command still lists it in the scheduled "+
				"jobs. The deployment has been kept in Terraform state. Unschedule the completed job in Command (Orchestrator Jobs), then "+
				"run `terraform destroy` again.",
			certificateId, aliasParenthetical(alias), storeId, job.Job.Id, jobResultName(job.Row.Result), job.Row.JobHistoryId,
		)
}

// ---- Read ----

// readVerdict is Read's conclusion about a deployment.
type readVerdict struct {
	// Present: the certificate is listed for the store (its Locations or the store inventory). Read records
	// it as inventory_confirmed.
	Present bool
	// Removed: the certificate is gone from the store (positive evidence); Read drops the deployment.
	Removed bool
	// Tracking is the job-tracking state to write back.
	Tracking deploymentTracking
	// Warning, when not empty, explains why the deployment is kept although the store does not show it.
	Warning string
}

// evaluateDeploymentOnRead decides what Read does with a deployment whose certificate exists in Command.
//
// Evidence, in order:
//
//  1. The certificate's Locations (already fetched by Read) list the store and alias: confirmed.
//  2. The store inventory lists it (Locations can lag the inventory): confirmed.
//  3. Otherwise the certificate is absent. It is reported removed only when BOTH hold:
//     a. inventory has confirmed the deployment (confirmed, the state attribute inventory_confirmed): the
//     certificate has been listed for the store at least once for this deployment. Without that, its
//     absence may only mean that the job never ran, failed, or did not keep the entry, and redeploying
//     would loop; and
//     b. a successful Inventory job of THIS store, newer than the recorded baseline (the add job's own
//     history row), also lacks it: then an inventory ran after the deployment and the certificate is not
//     in it (inventory freshness). JobHistory ids are ordered within a store but not across stores, so
//     only this store's rows are compared.
//  4. In every other case the state is kept with a warning: the job may not have run, may be retrying, may
//     have failed, the store may simply not have been inventoried since, or the deployment was never
//     confirmed.
//
// Read never starts an inventory or submits a job. Any failure to read the evidence is returned (the
// caller keeps the prior state), except that an unreadable job list only means "no evidence of removal".
func evaluateDeploymentOnRead(
	ctx context.Context,
	conn *api.Client,
	storeId, certAlias string,
	certObj *api.GetCertificateResponse,
	cur deploymentTracking,
	confirmed bool,
) (readVerdict, error) {
	v := readVerdict{Tracking: cur}

	present := certificateLocatedInStore(certObj, storeId, certAlias)
	if !present {
		var err error
		present, err = deploymentPresentInInventory(ctx, conn, storeId, certAlias, certObj)
		if err != nil {
			return v, storeGoneOrInventoryError(conn, storeId, err)
		}
	}
	if present {
		v.Present = true
		v.Tracking.Status = deploymentStatusConfirmed
		if cur.HistoryID == 0 {
			v.Tracking.HistoryID = recordBaselineWhilePresent(ctx, conn, storeId, cur)
		}
		return v, nil
	}

	store, err := getStoreIdentity(conn, storeId)
	if err != nil {
		return v, err
	}

	baseline := cur.HistoryID
	if baseline == 0 {
		if cur.isLegacy() {
			return legacyDeploymentVerdict(ctx, conn, store, certObj.Id, cur, confirmed), nil
		}
		// A job was submitted but its history row was not known yet: look for it now.
		obs, obsErr := observeJob(conn, cur.JobID)
		switch {
		case obsErr != nil:
			tflog.Warn(ctx, "Cannot read the orchestrator job lists: "+obsErr.Error())
			v.Warning = fmt.Sprintf(
				"Certificate '%d' is not listed for store '%s' and the status of its deployment job '%s' could not be read (%s), so the "+
					"deployment is kept.", certObj.Id, storeId, cur.JobID, obsErr.Error())
			return v, nil
		case obs.Row == nil && cur.Status == deploymentStatusConfirmed:
			// Confirmed earlier, but the job's row is gone (purged): no baseline can be recovered from it.
			return legacyDeploymentVerdict(ctx, conn, store, certObj.Id, cur, confirmed), nil
		case obs.Row == nil:
			v.Tracking.Status = deploymentStatusPending
			v.Warning = fmt.Sprintf(
				"Certificate '%d' is not listed for store '%s' yet. %s The deployment is kept; a later refresh confirms it once the "+
					"orchestrator has run the job and the store inventory.", certObj.Id, storeId, describeJob(cur.JobID, obs.Phase, nil))
			return v, nil
		}
		switch obs.Phase {
		case jobPhaseFailed:
			v.Tracking.Status = deploymentStatusFailed
			v.Tracking.HistoryID = obs.Row.JobHistoryId
			v.Warning = fmt.Sprintf("Certificate '%d' is not in store '%s': %s", certObj.Id, storeId,
				deploymentJobFailedMessage(int64(certObj.Id), storeId, certAlias, cur.JobID, obs.Row))
			return v, nil
		case jobPhaseSucceeded:
			v.Tracking.HistoryID = obs.Row.JobHistoryId
			baseline = obs.Row.JobHistoryId
		default:
			if v.Tracking.Status != deploymentStatusConfirmed {
				v.Tracking.Status = deploymentStatusPending
			}
			v.Warning = fmt.Sprintf(
				"Certificate '%d' is not listed for store '%s' yet. %s The deployment is kept.", certObj.Id, storeId,
				describeJob(cur.JobID, obs.Phase, obs.Row))
			return v, nil
		}
	}

	fresh, freshErr := latestSuccessfulInventoryRow(conn, store)
	if freshErr != nil {
		tflog.Warn(ctx, "Cannot read the inventory job history: "+freshErr.Error())
		v.Warning = fmt.Sprintf(
			"Certificate '%d' is not listed for store '%s' and the store's inventory history could not be read (%s), so the deployment is kept.",
			certObj.Id, storeId, freshErr.Error())
		return v, nil
	}
	if fresh != nil && fresh.JobHistoryId > baseline {
		if !confirmed {
			v.Warning = unconfirmedDeploymentWarning(certObj.Id, fmt.Sprintf("store '%s'", storeId))
			return v, nil
		}
		v.Removed = true
		return v, nil
	}
	v.Warning = fmt.Sprintf(
		"Certificate '%d' is not listed for store '%s', but the store has not been inventoried since the deployment (no newer successful "+
			"inventory job was found), so the deployment is kept. If the store is never inventoried, replace the deployment with "+
			"`terraform apply -replace=<address>`.", certObj.Id, storeId)
	return v, nil
}

// recordBaselineWhilePresent finds the history id to record for a deployment that is present in the store
// and has none yet. Best effort: any failure just leaves it unrecorded, to be retried at the next refresh.
func recordBaselineWhilePresent(ctx context.Context, conn *api.Client, storeId string, cur deploymentTracking) int64 {
	if cur.JobID != "" {
		obs, err := observeJob(conn, cur.JobID)
		if err != nil {
			tflog.Debug(ctx, "Cannot read the job to record its history row: "+err.Error())
			return 0
		}
		if obs.Row != nil && (obs.Phase == jobPhaseSucceeded || obs.Phase == jobPhaseFailed) {
			return obs.Row.JobHistoryId
		}
		return 0
	}
	// Legacy state (see legacyDeploymentVerdict): the newest successful inventory row is the baseline.
	store, err := getStoreIdentity(conn, storeId)
	if err != nil {
		tflog.Debug(ctx, "Cannot read the store to record a baseline: "+err.Error())
		return 0
	}
	row, err := latestSuccessfulInventoryRow(conn, store)
	if err != nil || row == nil {
		return 0
	}
	return row.JobHistoryId
}

// legacyDeploymentVerdict decides a deployment whose certificate is absent from the store and whose state
// predates job tracking (it records no job and no history row), so there is no add job to measure
// freshness against. It is the single place that holds this fallback, so it is easy to change.
//
// Rationale: such a deployment was created by a provider version whose Create waited, without a bound,
// for the store inventory to list the certificate. So it WAS in an inventory once, with one exception: a
// store with no inventory schedule was never waited on (the old no-schedule path), and in that case the
// certificate may never have been inventoried. The rule is therefore the old one, made safe for the
// never-inventoried store: report the deployment removed only if the store has been inventoried at least
// once successfully (a successful Inventory row exists for it) and the certificate, which the caller
// found absent, is not in that inventory; otherwise keep the state and warn. The baseline of a legacy
// deployment that is still present is recorded by recordBaselineWhilePresent (the newest successful
// inventory row), so from that refresh on the normal rule applies: only a NEWER successful inventory that
// lacks the certificate reports it removed.
//
// Confirmation gates all of it: a legacy state has no inventory_confirmed value (or has one only if it was
// written by a build that had the attribute but no job tracking), and a deployment that inventory never
// confirmed is never reported removed, whatever the inventory history says. So an upgraded deployment whose
// certificate is already missing at the first refresh is kept with a warning until the certificate has
// been listed once; the cost is one deployment that must be replaced by hand, the benefit is that no
// deployment that never reached its store is redeployed in a loop.
func legacyDeploymentVerdict(
	ctx context.Context,
	conn *api.Client,
	store storeIdentity,
	certificateId int,
	cur deploymentTracking,
	confirmed bool,
) readVerdict {
	v := readVerdict{Tracking: cur}
	row, err := latestSuccessfulInventoryRow(conn, store)
	if err != nil {
		tflog.Warn(ctx, "Cannot read the inventory job history: "+err.Error())
		v.Warning = fmt.Sprintf(
			"Certificate '%d' is not listed for its store and the store's inventory history could not be read (%s), so the deployment is kept.",
			certificateId, err.Error())
		return v
	}
	if row == nil {
		v.Warning = fmt.Sprintf(
			"Certificate '%d' is not listed for its store, and no successful inventory job of the store was found, so it cannot be told "+
				"whether the certificate was removed or the store has not been inventoried yet. The deployment is kept.", certificateId)
		return v
	}
	if !confirmed {
		v.Warning = unconfirmedDeploymentWarning(certificateId, fmt.Sprintf("store '%s'", store.target()))
		return v
	}
	v.Removed = true
	return v
}

// unconfirmedDeploymentWarning is Read's WARNING for a deployment whose certificate is not listed for its
// store but that inventory never confirmed (inventory_confirmed is not true), so it is kept instead of being
// reported removed and redeployed. where names the store.
func unconfirmedDeploymentWarning(certificateId int, where string) string {
	return fmt.Sprintf(
		"Certificate '%d' is not listed for %s, and the deployment has not been confirmed by the inventory yet "+
			"(inventory_confirmed is not true: its wait was skipped or timed out, its job failed or reported success without the entry appearing, "+
			"or it was created by an earlier provider version), so it is not reported as removed. It is confirmed as soon as the "+
			"certificate is listed for the store. To deploy it again, run `terraform apply -replace=<address of this deployment>`.",
		certificateId, where)
}

// ---- state helpers ----

// failOnJobFailure resolves the optional fail_on_job_failure attribute (null means false).
func failOnJobFailure(v types.Bool) bool { return !v.Null && !v.Unknown && v.Value }

// deploymentInventoryConfirmed reports whether inventory has shown this deployment's certificate in its
// store at least once (state attribute inventory_confirmed). Null or unknown (a state written by a provider
// version without the attribute) is not confirmed.
func deploymentInventoryConfirmed(state CommandCertificateDeployment) bool {
	v := state.InventoryConfirmed
	return !v.Null && !v.Unknown && v.Value
}
