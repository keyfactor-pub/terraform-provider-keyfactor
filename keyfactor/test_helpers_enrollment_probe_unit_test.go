package keyfactor

// Unit tests for the probe-based enrollment pattern discovery of the integration tests
// (test_helpers_enrollment_probe_test.go). No lab: the probe is a fake function, the lab's patterns are fixtures
// shaped like what kfclab's two Commands list.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func probeFixturePattern(id int, name, tenant string, templateDefault bool) api.EnrollmentPatternResponse {
	return api.EnrollmentPatternResponse{
		ID:              id,
		Name:            name,
		TemplateDefault: templateDefault,
		Template:        &api.EnrollmentPatternTemplateResponse{Id: id, ConfigurationTenant: tenant},
	}
}

func probeFixtureNames(patterns []api.EnrollmentPatternResponse) []string {
	names := make([]string, 0, len(patterns))
	for _, p := range patterns {
		names = append(names, p.Name)
	}
	return names
}

// remoteLabPatterns is the shape of kfclab's remote Command 25.5.1: the certinext gateway patterns (whose CA
// rejects every enrollment) come first in list order, the OpenBao and EJBCA ones after them.
func remoteLabPatterns() []api.EnrollmentPatternResponse {
	return []api.EnrollmentPatternResponse{
		probeFixturePattern(50, "Lab - AnyCA (Alt DV SSL UCC)", "certinext-caplugin", true),
		probeFixturePattern(51, "Lab - AnyCA (Alt DV SSL Wildcard UCC)", "certinext-caplugin", true),
		probeFixturePattern(49, "Lab - AnyCA (Alt DV SSL Wildcard)", "certinext-caplugin", true),
		probeFixturePattern(5, "Lab - AnyCA (lab-role)", "openbao", true),
		probeFixturePattern(6, "Lab - AnyCA (lab-root-role)", "openbao", true),
		probeFixturePattern(7, "Lab - AnyCA (OV SSL)", "certinext-caplugin", true),
		probeFixturePattern(23, "Lab - EMPTY (ENDUSER)", "ejbca", true),
		probeFixturePattern(24, "Lab - EMPTY (OCSPSIGNER)", "ejbca", true),
	}
}

// legacyFirstEnrollmentPattern is the choice discoverEnrollmentPattern made before the probe existed (copied from
// that version): the first candidate of the probe must stay what it was.
func legacyFirstEnrollmentPattern(patterns []api.EnrollmentPatternResponse) string {
	for _, p := range patterns {
		if strings.EqualFold(p.Name, "Default Pattern") || strings.EqualFold(p.Name, "Default") {
			return p.Name
		}
	}
	var fallbackTemplateDefault string
	for _, p := range patterns {
		if !p.TemplateDefault {
			continue
		}
		lower := strings.ToLower(p.Name)
		if strings.Contains(lower, "root") || !strings.Contains(lower, "lab-role") {
			return p.Name
		}
		if fallbackTemplateDefault == "" {
			fallbackTemplateDefault = p.Name
		}
	}
	if fallbackTemplateDefault != "" {
		return fallbackTemplateDefault
	}
	return patterns[0].Name
}

func TestUnitOrderEnrollmentPatternCandidates(t *testing.T) {
	t.Run("the first candidate is what discovery chose before the probe existed", func(t *testing.T) {
		fixtures := map[string][]api.EnrollmentPatternResponse{
			"remote 25.5.1": remoteLabPatterns(),
			"kind 26.2.2": {
				probeFixturePattern(1, "Lab - AnyCA (lab-role)", "openbao", true),
				probeFixturePattern(2, "Lab - AnyCA (lab-root-role)", "openbao", true),
				probeFixturePattern(3, "Lab - EMPTY (ENDUSER)", "ejbca", true),
			},
			"a Default Pattern wins whatever the list order": {
				probeFixturePattern(1, "Lab - AnyCA (lab-root-role)", "openbao", true),
				probeFixturePattern(2, "Default Pattern", "ejbca", false),
			},
			"only lab-role patterns": {
				probeFixturePattern(1, "Lab - AnyCA (lab-role)", "openbao", true),
				probeFixturePattern(2, "Other (lab-role)", "openbao", true),
			},
			"no TemplateDefault pattern: the first in list order": {
				probeFixturePattern(1, "plain one", "ejbca", false),
				probeFixturePattern(2, "plain two", "ejbca", false),
			},
		}
		for name, patterns := range fixtures {
			got := orderEnrollmentPatternCandidates(patterns)
			require.NotEmpty(t, got, name)
			assert.Equal(t, legacyFirstEnrollmentPattern(patterns), got[0].Name, name)
		}
	})

	t.Run("a rejecting backend costs one probe: the other backends come before its second pattern", func(t *testing.T) {
		got := probeFixtureNames(orderEnrollmentPatternCandidates(remoteLabPatterns()))
		assert.Equal(t, []string{
			// first pattern of each tenant, in preference order (lab-root-role is preferred over lab-role)
			"Lab - AnyCA (Alt DV SSL UCC)",
			"Lab - AnyCA (lab-root-role)",
			"Lab - EMPTY (ENDUSER)",
			// then the second of each tenant
			"Lab - AnyCA (Alt DV SSL Wildcard UCC)",
			"Lab - AnyCA (lab-role)",
			"Lab - EMPTY (OCSPSIGNER)",
			// then what is left
			"Lab - AnyCA (Alt DV SSL Wildcard)",
			"Lab - AnyCA (OV SSL)",
		}, got)
	})

	t.Run("every pattern is a candidate exactly once", func(t *testing.T) {
		in := remoteLabPatterns()
		in = append(in,
			probeFixturePattern(60, "Default", "ejbca", false),
			probeFixturePattern(61, "no template", "", false),
			api.EnrollmentPatternResponse{ID: 62, Name: "nil template"},
		)
		out := orderEnrollmentPatternCandidates(in)
		assert.ElementsMatch(t, probeFixtureNames(in), probeFixtureNames(out))
		assert.Equal(t, "Default", out[0].Name, "the Default pattern is the first candidate")
	})

	t.Run("one backend keeps list order within its preference rank", func(t *testing.T) {
		got := probeFixtureNames(orderEnrollmentPatternCandidates([]api.EnrollmentPatternResponse{
			probeFixturePattern(1, "b", "openbao", true),
			probeFixturePattern(2, "a (lab-role)", "openbao", true),
			probeFixturePattern(3, "c", "openbao", true),
			probeFixturePattern(4, "d", "openbao", false),
		}))
		assert.Equal(t, []string{"b", "c", "a (lab-role)", "d"}, got)
	})

	t.Run("no patterns", func(t *testing.T) {
		assert.Empty(t, orderEnrollmentPatternCandidates(nil))
	})
}

func TestUnitSelectEnrollmentPattern(t *testing.T) {
	candidates := orderEnrollmentPatternCandidates(remoteLabPatterns())
	certinextReason := "Unable to enroll for certificate. Step 'Keyfactor-Enroll' failed: This may be due to invalid custom extension or certificate policy OIDs."

	// fakeLab accepts the patterns whose tenant is in accept and rejects the others like certinext's CA does.
	fakeLab := func(accept ...string) (func(api.EnrollmentPatternResponse) (int, error), *[]string) {
		var probed []string
		return func(p api.EnrollmentPatternResponse) (int, error) {
			probed = append(probed, p.Name)
			for _, tenant := range accept {
				if enrollmentPatternTenant(p) == tenant {
					return 1000 + p.ID, nil
				}
			}
			return 0, &enrollmentProbeRejected{reason: certinextReason}
		}, &probed
	}

	t.Run("the first accepted candidate wins and nothing after it is probed", func(t *testing.T) {
		probe, probed := fakeLab("openbao")
		var logs []string
		choice, err := selectEnrollmentPattern(func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }, candidates, probe)
		require.NoError(t, err)
		assert.Equal(t, "Lab - AnyCA (lab-root-role)", choice.Pattern)
		assert.Equal(t, 6, choice.ID)
		assert.Equal(t, 1006, choice.ProbeCertID)
		assert.Equal(t, len(candidates), choice.Candidates)
		assert.Equal(t, []string{"Lab - AnyCA (Alt DV SSL UCC)", "Lab - AnyCA (lab-root-role)"}, *probed)

		require.Len(t, choice.Rejected, 1)
		assert.Equal(t, "Lab - AnyCA (Alt DV SSL UCC)", choice.Rejected[0].Name)
		assert.Equal(t, 50, choice.Rejected[0].ID)
		assert.Equal(t, "certinext-caplugin", choice.Rejected[0].Tenant)
		assert.Equal(t, certinextReason, choice.Rejected[0].Reason)
		require.Len(t, logs, 1, "every rejected candidate is logged, with the CA's reason")
		assert.Contains(t, logs[0], "Lab - AnyCA (Alt DV SSL UCC)")
		assert.Contains(t, logs[0], "invalid custom extension or certificate policy OIDs")
	})

	t.Run("a lab that accepts the first candidate has nothing rejected", func(t *testing.T) {
		probe, probed := fakeLab("certinext-caplugin")
		choice, err := selectEnrollmentPattern(t.Logf, candidates, probe)
		require.NoError(t, err)
		assert.Equal(t, "Lab - AnyCA (Alt DV SSL UCC)", choice.Pattern)
		assert.Empty(t, choice.Rejected)
		assert.Len(t, *probed, 1)
	})

	t.Run("no candidate accepted: every candidate is rejected with its reason and no pattern is chosen", func(t *testing.T) {
		probe, probed := fakeLab()
		choice, err := selectEnrollmentPattern(t.Logf, candidates, probe)
		require.NoError(t, err)
		assert.Empty(t, choice.Pattern)
		assert.Len(t, *probed, len(candidates))
		require.Len(t, choice.Rejected, len(candidates))
		assert.Equal(t, candidates[0].Name, choice.Rejected[0].Name, "rejections are in the order probed")

		msg := enrollmentPatternSkipMessage(choice)
		for _, c := range candidates {
			assert.Contains(t, msg, c.Name, "the skip message lists every candidate")
		}
		assert.Contains(t, msg, "invalid custom extension or certificate policy OIDs")
		assert.Contains(t, msg, "KEYFACTOR_ENROLLMENT_PATTERN")
		assert.Contains(t, msg, "same reason", "identical reasons everywhere may be a wrong probe request, not a CA: say so")

		choice.Rejected[1].Reason = "a different reason"
		assert.NotContains(t, enrollmentPatternSkipMessage(choice), "same reason")
	})

	t.Run("a lab that does not answer stops the selection: it is no rejection and no skip", func(t *testing.T) {
		boom := errors.New("http 401: token expired")
		calls := 0
		choice, err := selectEnrollmentPattern(t.Logf, candidates, func(p api.EnrollmentPatternResponse) (int, error) {
			calls++
			if calls == 1 {
				return 0, &enrollmentProbeRejected{reason: certinextReason}
			}
			return 0, boom
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, boom)
		assert.Equal(t, 2, calls, "nothing is probed after the lab stops answering")
		assert.Empty(t, choice.Pattern)
		assert.Len(t, choice.Rejected, 1, "the real rejection before it is kept, the failed probe is not one")
	})

	t.Run("no candidates", func(t *testing.T) {
		choice, err := selectEnrollmentPattern(t.Logf, nil, func(api.EnrollmentPatternResponse) (int, error) {
			t.Fatal("nothing to probe")
			return 0, nil
		})
		require.NoError(t, err)
		assert.Empty(t, choice.Pattern)
		assert.Zero(t, choice.Candidates)
	})
}

// statusError is an error that carries an HTTP status, like the go client's *api.HTTPError.
type statusError struct {
	status int
	msg    string
}

func (e *statusError) Error() string       { return e.msg }
func (e *statusError) HTTPStatusCode() int { return e.status }

func TestUnitClassifyEnrollmentProbeError(t *testing.T) {
	rejected := func(t *testing.T, err error) *enrollmentProbeRejected {
		t.Helper()
		var r *enrollmentProbeRejected
		require.True(t, errors.As(classifyEnrollmentProbeError(err), &r), "expected a rejection of the candidate for: %v", err)
		return r
	}
	notAVerdict := func(t *testing.T, err error) {
		t.Helper()
		got := classifyEnrollmentProbeError(err)
		var r *enrollmentProbeRejected
		assert.False(t, errors.As(got, &r), "must not be read as a rejection of the candidate: %v", err)
		assert.Equal(t, err, got, "the error is returned unchanged")
	}

	ca := "Unable to enroll for certificate. Step 'Keyfactor-Enroll' failed: The certificate request failed with the reason 'An error occurred while\n        performing the operation. This may be due to invalid custom extension or\n        certificate policy OIDs. Please see CA logs for more information.'."

	t.Run("the CA's refusal is a rejection, whatever status Command gives it", func(t *testing.T) {
		for _, status := range []int{400, 403, 404, 409, 422, 500} {
			r := rejected(t, &statusError{status: status, msg: ca})
			assert.Contains(t, r.reason, "invalid custom extension or certificate policy OIDs")
			assert.NotContains(t, r.reason, "\n", "the reason is one line")
		}
	})
	t.Run("a wrapped refusal is still a rejection", func(t *testing.T) {
		rejected(t, fmt.Errorf("enroll: %w", &statusError{status: 400, msg: ca}))
	})
	t.Run("a real go client HTTPError is classified from its status", func(t *testing.T) {
		rejected(t, &api.HTTPError{Method: "POST", Endpoint: "Enrollment/CSR", StatusCode: 400, Body: "<html>bad</html>"})
		notAVerdict(t, &api.HTTPError{Method: "POST", Endpoint: "Enrollment/CSR", StatusCode: 504, Body: "<html>timeout</html>"})
		notAVerdict(t, &api.HTTPError{Method: "POST", Endpoint: "Enrollment/CSR", StatusCode: 500, Body: "<html>nginx</html>"})
		notAVerdict(t, &api.HTTPError{Method: "POST", Endpoint: "Enrollment/CSR", StatusCode: 401, Body: ""})
	})
	t.Run("a lab that does not answer is no verdict on the pattern", func(t *testing.T) {
		notAVerdict(t, &statusError{status: 401, msg: "http 401: token expired"})
		notAVerdict(t, &statusError{status: 429, msg: "too many requests"})
		notAVerdict(t, &statusError{status: 408, msg: "request timeout"})
		notAVerdict(t, &statusError{status: 502, msg: "502 - Unknown error connecting to Keyfactor Enrollment/CSR"})
		notAVerdict(t, &statusError{status: 503, msg: "503 Service Unavailable"})
		notAVerdict(t, &statusError{status: 504, msg: "504 Gateway Time-out"})
		notAVerdict(t, &statusError{status: 500, msg: "500 - Unknown error connecting to Keyfactor Enrollment/CSR, please check your connection."})
		notAVerdict(t, context.DeadlineExceeded)
		notAVerdict(t, errors.New("Post \"https://lab/KeyfactorAPI/Enrollment/CSR\": dial tcp: connection refused"))
		notAVerdict(t, errors.New("Client.Timeout exceeded while awaiting headers"))
	})
	t.Run("no error is no rejection", func(t *testing.T) {
		assert.NoError(t, classifyEnrollmentProbeError(nil))
	})
	t.Run("a long reason is capped", func(t *testing.T) {
		r := rejected(t, &statusError{status: 400, msg: strings.Repeat("x", 5000)})
		assert.Less(t, len(r.reason), 500)
		assert.True(t, strings.HasSuffix(r.reason, "..."))
	})
}

func TestUnitEnrollmentPatternCache(t *testing.T) {
	picked := enrollmentPatternChoice{Pattern: "p", ID: 1, Candidates: 3}

	t.Run("the probe runs once for the process", func(t *testing.T) {
		var c enrollmentPatternCache
		var runs atomic.Int32
		run := func() (enrollmentPatternChoice, error) { runs.Add(1); return picked, nil }

		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := c.resolve(run)
				assert.NoError(t, err)
				assert.Equal(t, "p", got.Pattern)
			}()
		}
		wg.Wait()
		assert.EqualValues(t, 1, runs.Load())
	})

	t.Run("an error is not cached: the next test asks the lab again", func(t *testing.T) {
		var c enrollmentPatternCache
		runs := 0
		_, err := c.resolve(func() (enrollmentPatternChoice, error) { runs++; return enrollmentPatternChoice{}, errors.New("401") })
		require.Error(t, err)
		got, err := c.resolve(func() (enrollmentPatternChoice, error) { runs++; return picked, nil })
		require.NoError(t, err)
		assert.Equal(t, "p", got.Pattern)
		assert.Equal(t, 2, runs)
	})

	t.Run("'no candidate accepted' is cached too: the next test skips without probing again", func(t *testing.T) {
		var c enrollmentPatternCache
		runs := 0
		none := enrollmentPatternChoice{Candidates: 2, Rejected: []enrollmentPatternRejection{{Name: "a", Reason: "no"}}}
		for i := 0; i < 3; i++ {
			got, err := c.resolve(func() (enrollmentPatternChoice, error) { runs++; return none, nil })
			require.NoError(t, err)
			assert.Empty(t, got.Pattern)
			assert.Len(t, got.Rejected, 1)
		}
		assert.Equal(t, 1, runs)
	})
}

// With KEYFACTOR_ENROLLMENT_PATTERN set the pin wins: the client is never used (nil here, a call would panic) and
// nothing is probed.
func TestUnitDiscoverEnrollmentPatternEnvOverrideSkipsProbe(t *testing.T) {
	t.Setenv("KEYFACTOR_ENROLLMENT_PATTERN", "Pinned Pattern")
	assert.Equal(t, "Pinned Pattern", discoverEnrollmentPattern(t, nil))
}

// A probed choice that is already cached is returned without a client (nil here).
func TestUnitDiscoverEnrollmentPatternUsesCachedProbe(t *testing.T) {
	t.Setenv("KEYFACTOR_ENROLLMENT_PATTERN", "")

	enrollmentPatternProbeCache.mu.Lock()
	saved, savedDone := enrollmentPatternProbeCache.choice, enrollmentPatternProbeCache.done
	enrollmentPatternProbeCache.choice = enrollmentPatternChoice{
		Pattern: "Lab - AnyCA (lab-root-role)", ID: 6, Candidates: 3, ProbeCertID: 1006,
		Rejected: []enrollmentPatternRejection{{Name: "Lab - AnyCA (Alt DV SSL UCC)", ID: 50, Tenant: "certinext-caplugin", Reason: "invalid custom extension"}},
	}
	enrollmentPatternProbeCache.done = true
	enrollmentPatternProbeCache.mu.Unlock()
	t.Cleanup(func() {
		enrollmentPatternProbeCache.mu.Lock()
		enrollmentPatternProbeCache.choice, enrollmentPatternProbeCache.done = saved, savedDone
		enrollmentPatternProbeCache.mu.Unlock()
	})

	assert.Equal(t, "Lab - AnyCA (lab-root-role)", discoverEnrollmentPattern(t, nil))
}
