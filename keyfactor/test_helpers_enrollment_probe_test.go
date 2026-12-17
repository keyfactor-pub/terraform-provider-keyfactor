package keyfactor

// Probe-based enrollment pattern discovery for the integration tests.
//
// discoverEnrollmentPattern used to take the first TemplateDefault pattern in list order. Nothing in a pattern's
// metadata says whether the CA behind it accepts an enrollment: on kfclab's remote Command 25.5.1 that first
// pattern is "Lab - AnyCA (Alt DV SSL UCC)" (the certinext gateway tenant), whose CA rejects every enrollment with
//
//	The certificate request failed with the reason 'An error occurred while performing the operation. This may be
//	due to invalid custom extension or certificate policy OIDs. Please see CA logs for more information.'
//
// so without KEYFACTOR_ENROLLMENT_PATTERN pinned every deploy test and most certificate tests failed there.
//
// The discovery now asks the lab: it enrolls a throwaway CSR through each candidate pattern, in preference order,
// and takes the first one the CA accepts (revoking the probe certificate at once). Every rejected candidate is
// logged with the reason the lab gave, so the choice can be reviewed; when no candidate is accepted the test is
// skipped with that list. The result is cached for the test process, so a whole run probes once.
//
// The selection (ordering, first-success-wins, rejection bookkeeping, error classification, the cache) is plain
// functions over a probe function, tested without a lab (test_helpers_enrollment_probe_unit_test.go).

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
)

// errEnrollmentPatternsUnavailable is returned (wrapped) when the lab cannot list enrollment patterns: Command
// before v25 has none, and the tests then enroll through a template and CA.
var errEnrollmentPatternsUnavailable = errors.New("enrollment patterns are unavailable")

// enrollmentProbeRejected is the error a probe returns when the lab refused the test enrollment through the
// candidate: the candidate is skipped and the next one is probed. Any other error from a probe means the lab did
// not answer (auth failure, timeout, gateway error): the selection stops, it does not read that as a rejection.
type enrollmentProbeRejected struct{ reason string }

func (e *enrollmentProbeRejected) Error() string { return e.reason }

// enrollmentPatternRejection is a candidate the probe refused, and why.
type enrollmentPatternRejection struct {
	Name   string
	ID     int
	Tenant string
	Reason string
}

func (r enrollmentPatternRejection) String() string {
	return fmt.Sprintf("%q (ID %d, tenant %q): %s", r.Name, r.ID, r.Tenant, r.Reason)
}

// enrollmentPatternChoice is the outcome of the probe.
type enrollmentPatternChoice struct {
	// Pattern and ID are the accepted candidate; Pattern is "" when the lab has no pattern or none was accepted.
	Pattern string
	ID      int
	// Candidates is how many patterns the lab reported.
	Candidates int
	// Rejected lists the candidates probed before Pattern, or every candidate when none was accepted.
	Rejected []enrollmentPatternRejection
	// ProbeCertID is the certificate the accepted probe enrolled (revoked right after), 0 when none.
	ProbeCertID int
}

// enrollmentPatternTenant is the configuration tenant of a pattern's template: the backend (EJBCA, OpenBao, an
// AnyCA gateway) that signs for it.
func enrollmentPatternTenant(p api.EnrollmentPatternResponse) string {
	if p.Template == nil {
		return ""
	}
	return strings.ToLower(p.Template.ConfigurationTenant)
}

// enrollmentPatternRank is the preference of a pattern for the tests, lowest first. It is the order
// discoverEnrollmentPattern has always used:
//
//	0  the "Default Pattern" / "Default" pattern
//	1  a TemplateDefault pattern that is not backed by a short-lived "lab-role" issuer
//	2  a TemplateDefault pattern that is (on kfclab, "Lab - AnyCA (lab-role)" is an OpenBao role with a TTL short
//	   enough that certificates enrolled through it can read as expired within the minutes a test takes)
//	3  any other pattern
func enrollmentPatternRank(p api.EnrollmentPatternResponse) int {
	if strings.EqualFold(p.Name, "Default Pattern") || strings.EqualFold(p.Name, "Default") {
		return 0
	}
	if p.TemplateDefault {
		lower := strings.ToLower(p.Name)
		if strings.Contains(lower, "root") || !strings.Contains(lower, "lab-role") {
			return 1
		}
		return 2
	}
	return 3
}

// orderEnrollmentPatternCandidates returns the patterns in the order the probe tries them.
//
// The preference order is enrollmentPatternRank, then the order the lab lists them in. That alone would try
// every pattern of a rejecting backend before the first pattern of the next one, and on kfclab's remote Command
// 25.5.1 the first 22 patterns are all of the certinext gateway tenant: a CA that rejects one enrollment through
// it rejects the next, each rejection costing a full gateway round trip. So the preference-ordered list is then
// interleaved by configuration tenant: the first (most preferred) pattern of every tenant, then the second of
// every tenant, and so on, tenants in the order their first pattern appears. The first candidate is therefore
// always what discoverEnrollmentPattern chose before the probe existed; only the order after it is spread over
// the backends, so a rejecting backend costs one probe, not one per pattern.
func orderEnrollmentPatternCandidates(patterns []api.EnrollmentPatternResponse) []api.EnrollmentPatternResponse {
	ranked := make([]api.EnrollmentPatternResponse, 0, len(patterns))
	for rank := 0; rank <= 3; rank++ {
		for _, p := range patterns {
			if enrollmentPatternRank(p) == rank {
				ranked = append(ranked, p)
			}
		}
	}

	var tenants []string
	byTenant := map[string][]api.EnrollmentPatternResponse{}
	for _, p := range ranked {
		tenant := enrollmentPatternTenant(p)
		if _, seen := byTenant[tenant]; !seen {
			tenants = append(tenants, tenant)
		}
		byTenant[tenant] = append(byTenant[tenant], p)
	}
	out := make([]api.EnrollmentPatternResponse, 0, len(ranked))
	for i := 0; len(out) < len(ranked); i++ {
		for _, tenant := range tenants {
			if i < len(byTenant[tenant]) {
				out = append(out, byTenant[tenant][i])
			}
		}
	}
	return out
}

// selectEnrollmentPattern probes the candidates in order and returns the first one the probe accepts. A probe
// returns a nil error to accept (with the ID of the probe certificate it enrolled, kept in the choice's
// ProbeCertID), an *enrollmentProbeRejected to reject the candidate (recorded, next one probed), or any other
// error to say the lab did not answer: the selection then stops with that error, and what it had rejected so far
// is returned with it. When no candidate is accepted the returned choice has an empty Pattern and every
// candidate in Rejected.
func selectEnrollmentPattern(
	logf func(format string, args ...any),
	candidates []api.EnrollmentPatternResponse,
	probe func(p api.EnrollmentPatternResponse) (certID int, err error),
) (enrollmentPatternChoice, error) {
	choice := enrollmentPatternChoice{Candidates: len(candidates)}
	for _, p := range candidates {
		certID, err := probe(p)
		if err == nil {
			choice.Pattern, choice.ID, choice.ProbeCertID = p.Name, p.ID, certID
			return choice, nil
		}
		var rejected *enrollmentProbeRejected
		if !errors.As(err, &rejected) {
			return choice, fmt.Errorf("probing enrollment pattern %q (ID %d): %w", p.Name, p.ID, err)
		}
		r := enrollmentPatternRejection{Name: p.Name, ID: p.ID, Tenant: enrollmentPatternTenant(p), Reason: rejected.reason}
		choice.Rejected = append(choice.Rejected, r)
		logf("Enrollment pattern probe: rejected %s", r)
	}
	return choice, nil
}

// classifyEnrollmentProbeError turns the error of a test enrollment into the probe's answer: an
// *enrollmentProbeRejected when the lab refused this enrollment (an HTTP status that is a verdict on the request:
// 400, 403, 404, 409, 422, and a 500 with Command's own error text, which is how a CA failure reaches the API),
// otherwise the error unchanged, which stops the selection. Not a verdict: a timeout, a connection error, a
// proxy's 502/503/504 or non-Command error page, a 401 (the token is wrong: every candidate would "fail") and a 429.
func classifyEnrollmentProbeError(err error) error {
	if err == nil {
		return nil
	}
	if isTimeoutShapedError(err) {
		return err
	}
	var statusErr httpStatusCoder
	if !errors.As(err, &statusErr) {
		return err
	}
	switch status := statusErr.HTTPStatusCode(); {
	case status == 401 || status == 408 || status == 429:
		return err
	case status >= 500 && strings.Contains(err.Error(), "Unknown error connecting to Keyfactor"):
		// Not Command's JSON error document: a proxy or load balancer page.
		return err
	case status >= 400:
		return &enrollmentProbeRejected{reason: tidyProbeReason(err.Error())}
	}
	return err
}

// tidyProbeReason collapses the whitespace of an error text to single spaces and caps it, so a rejection is one
// readable log line.
func tidyProbeReason(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const maxRunes = 400
	if utf8.RuneCountInString(s) > maxRunes {
		s = string([]rune(s)[:maxRunes]) + "..."
	}
	return s
}

// enrollmentPatternCache holds the outcome of the probe for the process. Only a definitive outcome is kept (a
// pattern, or "no candidate is accepted"); an error (the lab did not answer, or could not list patterns) is not,
// so the next test asks again.
type enrollmentPatternCache struct {
	mu     sync.Mutex
	done   bool
	choice enrollmentPatternChoice
}

// resolve returns the cached choice, or runs the probe and caches its outcome when it ends without an error.
// The probe runs with the lock held: tests that call concurrently wait for it instead of probing again.
func (c *enrollmentPatternCache) resolve(run func() (enrollmentPatternChoice, error)) (enrollmentPatternChoice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return c.choice, nil
	}
	choice, err := run()
	if err != nil {
		return choice, err
	}
	c.choice, c.done = choice, true
	return choice, nil
}

// enrollmentPatternProbeCache is the process-wide cache behind discoverEnrollmentPattern. A test process talks to
// one lab (KEYFACTOR_HOSTNAME), so it needs no key.
var enrollmentPatternProbeCache enrollmentPatternCache

// discoverEnrollmentPatternByProbe is discoverEnrollmentPattern without the env override: the cached probe of the
// lab, logging every rejected candidate in the log of the calling test. It returns "" when the lab has no
// enrollment patterns (pre-v25), skips the test when it has some and none is accepted, and fails it when the lab
// did not answer the probe (an auth failure or timeout says nothing about the patterns, so it is not a skip).
func discoverEnrollmentPatternByProbe(t *testing.T, client *api.Client) string {
	t.Helper()

	cached := true
	choice, err := enrollmentPatternProbeCache.resolve(func() (enrollmentPatternChoice, error) {
		cached = false
		return probeLabEnrollmentPatterns(t, client)
	})
	if errors.Is(err, errEnrollmentPatternsUnavailable) {
		t.Logf("Warning: Failed to list enrollment patterns (may require Command v25+): %s", err)
		return ""
	}
	if err != nil {
		t.Fatalf("Enrollment pattern probe could not finish (the lab did not answer; this is not a pattern rejection): %s", err)
	}
	if choice.Candidates == 0 {
		t.Logf("Warning: No enrollment patterns available in the lab")
		return ""
	}

	if cached {
		// The probe ran in an earlier test (its log has the details); repeat what it found so every test log says
		// which pattern it ran with and which candidates were passed over.
		for _, r := range choice.Rejected {
			t.Logf("Enrollment pattern probe (cached from an earlier test): rejected %s", r)
		}
	}
	if choice.Pattern == "" {
		t.Skip(enrollmentPatternSkipMessage(choice))
	}
	t.Logf(
		"Discovered enrollment pattern (accepted by a test enrollment, probe certificate ID %d; %d candidate(s) rejected first): %s (ID: %d)",
		choice.ProbeCertID, len(choice.Rejected), choice.Pattern, choice.ID,
	)
	return choice.Pattern
}

// enrollmentPatternSkipMessage is the skip reason of a test when the lab has enrollment patterns but the probe
// accepted none: every candidate with the reason the lab gave.
func enrollmentPatternSkipMessage(choice enrollmentPatternChoice) string {
	reasons := make([]string, 0, len(choice.Rejected))
	for _, r := range choice.Rejected {
		reasons = append(reasons, r.String())
	}
	msg := fmt.Sprintf(
		"no enrollment pattern of the lab accepted a test enrollment (%d probed; set KEYFACTOR_ENROLLMENT_PATTERN to pin one): %s",
		len(choice.Rejected), strings.Join(reasons, "; "),
	)
	if len(choice.Rejected) > 1 {
		same := true
		for _, r := range choice.Rejected[1:] {
			same = same && r.Reason == choice.Rejected[0].Reason
		}
		if same {
			// A CA that refuses everything says the same thing every time, but so does a probe request that is wrong.
			msg += " [every candidate was refused with the same reason: if it is not a CA rejection, the probe request itself may be wrong]"
		}
	}
	return msg
}

// probeLabEnrollmentPatterns lists the lab's patterns and probes them by enrolling a throwaway CSR through each
// (probeEnrollmentThroughPattern). Used through enrollmentPatternProbeCache.
func probeLabEnrollmentPatterns(t *testing.T, client *api.Client) (enrollmentPatternChoice, error) {
	t.Helper()

	patterns, err := client.GetEnrollmentPatterns()
	if err != nil {
		// Enrollment patterns are only available in Command v25+
		return enrollmentPatternChoice{}, fmt.Errorf("%w: %s", errEnrollmentPatternsUnavailable, err)
	}
	if len(patterns) == 0 {
		return enrollmentPatternChoice{}, nil
	}

	candidates := orderEnrollmentPatternCandidates(patterns)
	t.Logf("Probing %d enrollment pattern(s) by test enrollment, in preference order, until the CA accepts one", len(candidates))

	defaultCA := discoverCA(t, client)
	return selectEnrollmentPattern(t.Logf, candidates, func(p api.EnrollmentPatternResponse) (int, error) {
		return probeEnrollmentThroughPattern(t, client, defaultCA, p)
	})
}

// probeEnrollmentThroughPattern enrolls a CSR (CN only, RSA-2048, throwaway CN) through the pattern, with the CA
// of the pattern's configuration tenant that the CA-setting tests would send (discoverCAForEnrollmentPattern), and
// revokes the certificate at once. It returns the certificate's ID. See selectEnrollmentPattern for the errors.
func probeEnrollmentThroughPattern(
	t *testing.T, client *api.Client, defaultCA string, p api.EnrollmentPatternResponse,
) (int, error) {
	t.Helper()

	ca := discoverCAForEnrollmentPattern(t, client, defaultCA, p.Name)
	cn := randomTestCN("tf-int-probe")
	resp, err := client.EnrollCSR(&api.EnrollCSRFctArgs{
		CSR:                  generateSimpleCSR(t, cn),
		CertificateAuthority: ca,
		EnrollmentPatternId:  p.ID,
		IncludeChain:         true,
		CertFormat:           DEFAULT_CERTIFICATE_CSR_ENROLLMENT_FORMAT, // what the provider asks for on a CSR (STORE is refused)
	})
	if err != nil {
		return 0, classifyEnrollmentProbeError(err)
	}

	info := resp.CertificateInformation
	if strings.EqualFold(info.RequestDisposition, "PENDING") || info.KeyfactorID == 0 {
		// Held for approval, or not issued: a test that enrolls through it would wait for ever or fail.
		return 0, &enrollmentProbeRejected{reason: tidyProbeReason(fmt.Sprintf(
			"enrollment returned no issued certificate (disposition %q, message %q)", info.RequestDisposition, info.DispositionMessage,
		))}
	}

	t.Logf("Enrollment pattern probe: %q (ID %d) enrolled probe certificate ID %d (CN %s, CA %s)", p.Name, p.ID, info.KeyfactorID, cn, ca)
	revokeErr := client.RevokeCert(&api.RevokeCertArgs{
		CertificateIds: []int{info.KeyfactorID},
		Reason:         5, // Cessation of Operation, as the provider revokes on destroy
		Comment:        "tf-int enrollment pattern probe",
	})
	switch {
	case revokeErr == nil:
		t.Logf("Enrollment pattern probe: revoked probe certificate ID %d", info.KeyfactorID)
	case strings.Contains(revokeErr.Error(), "has previously been revoked"):
		t.Logf("Enrollment pattern probe: probe certificate ID %d was already revoked", info.KeyfactorID)
	default:
		// The pattern works; only the cleanup failed. Say which certificate is left over.
		t.Logf("WARNING: could not revoke enrollment pattern probe certificate ID %d (CN %s): %s: revoke it by hand", info.KeyfactorID, cn, revokeErr)
	}
	return info.KeyfactorID, nil
}
