package keyfactor

// Tests for the bounded retry of the orphaned-certificate search (helpers_orphan_retry.go).
//
// Evidence behind it: a PFX RSA-8192 enrollment got a 504 from the proxy at about 3 minutes. Create searched for
// the orphaned certificate once, found nothing, and failed with "Could not safely recover from enrollment
// timeout"; Command issued the certificate at about 4.6 minutes. The tests drive locateOrphanedCertificate with
// a fake search, an injected clock and an injected sleep, so no test waits.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every other test in this package that reaches recoverOrphanedPFXEnrollment expects ONE search, as before the
// retry existed; a zero bound is exactly that, and keeps them from sleeping through the real 5 minutes. The
// tests of the retry itself pass their own policy to locateOrphanedCertificate, or set the variable through
// useOrphanSearchPolicy.
func init() {
	orphanRecoverySearchPolicy = orphanSearchPolicy{}
}

// useOrphanSearchPolicy installs p for the calling test and restores the previous policy afterwards.
func useOrphanSearchPolicy(t *testing.T, p orphanSearchPolicy) {
	t.Helper()
	prev := orphanRecoverySearchPolicy
	orphanRecoverySearchPolicy = p
	t.Cleanup(func() { orphanRecoverySearchPolicy = prev })
}

// fakeOrphanClock is a clock that only moves when a (fake) sleep happens.
type fakeOrphanClock struct {
	now    time.Time
	sleeps []time.Duration
	// onSleep, when set, runs at the start of each sleep and may fail it.
	onSleep func(ctx context.Context, d time.Duration) error
}

func newFakeOrphanClock() *fakeOrphanClock {
	return &fakeOrphanClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeOrphanClock) Now() time.Time { return c.now }

func (c *fakeOrphanClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	if c.onSleep != nil {
		if err := c.onSleep(ctx, d); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.now = c.now.Add(d)
	return nil
}

// policy returns the production schedule (bound, delays, cap) on this clock, with no jitter unless set.
func (c *fakeOrphanClock) policy(jitter float64, rnd float64) orphanSearchPolicy {
	p := defaultOrphanSearchPolicy()
	p.Jitter = jitter
	p.Now = c.Now
	p.Sleep = c.Sleep
	p.Rand = func() float64 { return rnd }
	return p
}

const orphanRetryCN = "tf-unit-orphan-retry.example.com"

func orphanRetryCriteria(start time.Time) orphanRecoveryCriteria {
	return orphanRecoveryCriteria{
		CommonName:           orphanRetryCN,
		Subject:              &api.CertificateSubject{SubjectCommonName: orphanRetryCN},
		Template:             "WebServer_shortname",
		TemplateId:           42,
		CertificateAuthority: "IssuingCA1",
		EnrollStartTime:      start,
	}
}

// orphanRetryMatch is a certificate that satisfies every discriminator of orphanRetryCriteria.
func orphanRetryMatch(id int, issuedAt time.Time) api.GetCertificateResponse {
	c := realisticOrphanCert(id, orphanRetryCN, "Web Server (Enhanced)", issuedAt)
	c.TemplateId = 42
	c.CertificateAuthorityName = `ca-host.example.com\IssuingCA1`
	return c
}

// scriptedSearch returns, call by call, the next entry of results; the last entry repeats.
type scriptedSearch struct {
	results [][]api.GetCertificateResponse
	errs    []error // parallel to results; nil entries are successful searches
	calls   int
}

func (s *scriptedSearch) search(context.Context) ([]api.GetCertificateResponse, error) {
	i := s.calls
	s.calls++
	if i >= len(s.results) {
		i = len(s.results) - 1
	}
	var err error
	if i < len(s.errs) {
		err = s.errs[i]
	}
	return s.results[i], err
}

func TestUnitOrphanSearchPolicy_Defaults(t *testing.T) {
	p := defaultOrphanSearchPolicy()
	assert.Equal(t, 5*time.Minute, p.Bound)
	assert.Equal(t, []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second}, p.Delays)
	assert.Equal(t, 60*time.Second, p.MaxDelay)
	assert.InDelta(t, 0.2, p.Jitter, 0.0001)
}

// The default jitter source (crypto/rand: the package may not import math/rand) stays in [0, 1), so a real
// wait stays within 20% of its step and under the cap.
func TestUnitOrphanSearchPolicy_DefaultRandomSourceStaysWithinTheJitterBounds(t *testing.T) {
	p := defaultOrphanSearchPolicy()
	sawBelow, sawAbove := false, false
	for i := 0; i < 500; i++ {
		r := p.rand()
		require.GreaterOrEqual(t, r, 0.0)
		require.Less(t, r, 1.0)
		d := p.delayAfter(1)
		require.GreaterOrEqual(t, d, 12*time.Second)
		require.LessOrEqual(t, d, 18*time.Second)
		require.LessOrEqual(t, p.delayAfter(3), 60*time.Second)
		sawBelow = sawBelow || d < 15*time.Second
		sawAbove = sawAbove || d > 15*time.Second
	}
	assert.True(t, sawBelow && sawAbove, "500 draws should land on both sides of the unjittered 15s")
}

func TestUnitOrphanSearchPolicy_DelayAfter_StepsThenRepeatsAndCaps(t *testing.T) {
	p := defaultOrphanSearchPolicy()
	p.Jitter = 0
	var got []time.Duration
	for attempt := 1; attempt <= 6; attempt++ {
		got = append(got, p.delayAfter(attempt))
	}
	assert.Equal(t, []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second, 60 * time.Second,
		60 * time.Second, 60 * time.Second}, got)
}

func TestUnitOrphanSearchPolicy_DelayAfter_JitterStaysWithinBoundsAndNeverPastTheCap(t *testing.T) {
	p := defaultOrphanSearchPolicy()

	p.Rand = func() float64 { return 0 } // lowest: -20%
	assert.Equal(t, 12*time.Second, p.delayAfter(1))
	assert.Equal(t, 24*time.Second, p.delayAfter(2))
	assert.Equal(t, 48*time.Second, p.delayAfter(3))

	p.Rand = func() float64 { return 0.999999 } // highest: just under +20%
	assert.InDelta(t, float64(18*time.Second), float64(p.delayAfter(1)), float64(time.Millisecond))
	assert.InDelta(t, float64(36*time.Second), float64(p.delayAfter(2)), float64(time.Millisecond))
	assert.Equal(t, 60*time.Second, p.delayAfter(3), "+20% of 60s must be capped at 60s")
	assert.Equal(t, 60*time.Second, p.delayAfter(9))

	p.Rand = func() float64 { return 0.5 } // middle: no change
	assert.Equal(t, 15*time.Second, p.delayAfter(1))
}

// The evidence case: nothing for the first searches, the certificate once Command has issued it.
func TestUnitLocateOrphanedCertificate_AdoptsOnALaterAttempt(t *testing.T) {
	clock := newFakeOrphanClock()
	criteria := orphanRetryCriteria(clock.Now())
	orphan := orphanRetryMatch(777, clock.Now().Add(4*time.Minute))
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}, {}, {}, {orphan}}}

	match, stats, err := locateOrphanedCertificate(context.Background(), s.search, criteria, clock.policy(0, 0.5))

	require.NoError(t, err)
	require.NotNil(t, match)
	assert.Equal(t, 777, match.Id)
	assert.Equal(t, 4, stats.Attempts)
	assert.Equal(t, 4, s.calls)
	assert.Equal(t, []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second}, clock.sleeps)
	assert.Equal(t, 105*time.Second, stats.Elapsed)
}

func TestUnitLocateOrphanedCertificate_AdoptsOnTheFirstAttemptWithoutSleeping(t *testing.T) {
	clock := newFakeOrphanClock()
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{orphanRetryMatch(5, clock.Now())}}}

	match, stats, err := locateOrphanedCertificate(
		context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0.2, 0.5),
	)

	require.NoError(t, err)
	assert.Equal(t, 5, match.Id)
	assert.Equal(t, 1, stats.Attempts)
	assert.Empty(t, clock.sleeps)
}

// Giving up: the error says how long the search ran and how many attempts it made, and it is still the
// ordinary "no certificate matching" failure.
func TestUnitLocateOrphanedCertificate_GivesUpAtTheBound_ErrorSaysDurationAndAttempts(t *testing.T) {
	clock := newFakeOrphanClock()
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}

	match, stats, err := locateOrphanedCertificate(
		context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
	)

	require.Error(t, err)
	assert.Nil(t, match)
	assert.True(t, errors.Is(err, errOrphanNoMatch))
	assert.Equal(t, 5*time.Minute, stats.Elapsed, "the last wait is cut to what is left of the bound")
	// Searches at 0s, 15s, 45s, 105s, 165s, 225s, 285s and 300s.
	assert.Equal(t, 8, stats.Attempts)
	assert.Equal(t, 8, s.calls)
	assert.Equal(t, []time.Duration{
		15 * time.Second, 30 * time.Second, 60 * time.Second, 60 * time.Second, 60 * time.Second, 60 * time.Second,
		15 * time.Second,
	}, clock.sleeps)
	msg := err.Error()
	assert.Contains(t, msg, "no certificate matching the enrollment request", "the original failure text stays")
	assert.Contains(t, msg, "searched for 5m0s in 8 attempts")
	assert.Contains(t, msg, "the 5m0s search bound was reached")
}

func TestUnitLocateOrphanedCertificate_ZeroBoundSearchesOnce(t *testing.T) {
	clock := newFakeOrphanClock()
	policy := clock.policy(0, 0.5)
	policy.Bound = 0
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}

	_, stats, err := locateOrphanedCertificate(context.Background(), s.search, orphanRetryCriteria(clock.Now()), policy)

	require.Error(t, err)
	assert.Equal(t, 1, stats.Attempts)
	assert.Empty(t, clock.sleeps)
	assert.Contains(t, err.Error(), "searched for 0s in 1 attempt)", "singular, and no bound reason when retry is off")
}

// Cancellation ends the wait at once, with the real sleep: a 15 second wait must not outlive the context.
func TestUnitLocateOrphanedCertificate_ContextCancelStopsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	policy := defaultOrphanSearchPolicy() // real clock, real sleep
	started := time.Now()
	match, stats, err := locateOrphanedCertificate(ctx, s.search, orphanRetryCriteria(started), policy)

	require.Error(t, err)
	assert.Nil(t, match)
	assert.Less(t, time.Since(started), 3*time.Second, "must not sleep out the 15s delay after cancellation")
	assert.Equal(t, 1, stats.Attempts)
	assert.True(t, errors.Is(err, errOrphanNoMatch))
	assert.Contains(t, err.Error(), "the operation was cancelled")
	assert.Contains(t, err.Error(), "in 1 attempt")
}

func TestUnitLocateOrphanedCertificate_ContextCancelledDuringAFakeSleepStops(t *testing.T) {
	clock := newFakeOrphanClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.onSleep = func(context.Context, time.Duration) error {
		cancel()
		return nil // the cancel is observed by Sleep's own ctx check
	}
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}

	_, stats, err := locateOrphanedCertificate(ctx, s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5))

	require.Error(t, err)
	assert.Equal(t, 1, stats.Attempts, "no search runs after the context ended")
	assert.Len(t, clock.sleeps, 1)
	assert.Contains(t, err.Error(), "the operation was cancelled")
}

func TestUnitLocateOrphanedCertificate_AlreadyCancelledContextStillSearchesOnceThenStops(t *testing.T) {
	clock := newFakeOrphanClock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}

	_, stats, err := locateOrphanedCertificate(ctx, s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5))

	require.Error(t, err)
	assert.Equal(t, 1, stats.Attempts)
	assert.Empty(t, clock.sleeps, "no wait is started on a cancelled context")
}

// A deadline on the operation is honoured too: when it falls before the next attempt, give up now rather than
// sleep up to it.
func TestUnitLocateOrphanedCertificate_OperationDeadlineBeforeNextAttemptGivesUpWithoutSleeping(t *testing.T) {
	clock := newFakeOrphanClock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // the first wait is 15s
	defer cancel()
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}}}

	_, stats, err := locateOrphanedCertificate(ctx, s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5))

	require.Error(t, err)
	assert.Equal(t, 1, stats.Attempts)
	assert.Empty(t, clock.sleeps)
	assert.Contains(t, err.Error(), "the operation deadline leaves no time for another attempt")
}

// An ambiguous result is the safety refusal, not a transient: it must end the search, on the first attempt or
// after earlier empty ones, and must never be waited out in the hope that it turns into one adoptable match.
func TestUnitLocateOrphanedCertificate_AmbiguousResultIsNotRetriedIntoAdoption(t *testing.T) {
	t.Run("ambiguous on the first attempt", func(t *testing.T) {
		clock := newFakeOrphanClock()
		a, b := orphanRetryMatch(1, clock.Now()), orphanRetryMatch(2, clock.Now())
		s := &scriptedSearch{results: [][]api.GetCertificateResponse{{a, b}, {a}}}

		match, stats, err := locateOrphanedCertificate(
			context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
		)

		assert.Nil(t, match)
		require.Error(t, err)
		assert.True(t, errors.Is(err, errOrphanAmbiguous))
		assert.False(t, errors.Is(err, errOrphanNoMatch))
		assert.Equal(t, 1, stats.Attempts)
		assert.Equal(t, 1, s.calls, "the next scripted result (a single match) must never be reached")
		assert.Empty(t, clock.sleeps)
		assert.Contains(t, err.Error(), "cannot safely determine which one")
		assert.Contains(t, err.Error(), "in 1 attempt")
	})
	t.Run("ambiguous after empty attempts", func(t *testing.T) {
		clock := newFakeOrphanClock()
		a, b := orphanRetryMatch(1, clock.Now()), orphanRetryMatch(2, clock.Now())
		s := &scriptedSearch{results: [][]api.GetCertificateResponse{{}, {a, b}, {a}}}

		match, stats, err := locateOrphanedCertificate(
			context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
		)

		assert.Nil(t, match)
		require.Error(t, err)
		assert.True(t, errors.Is(err, errOrphanAmbiguous))
		assert.Equal(t, 2, stats.Attempts)
		assert.Equal(t, 2, s.calls)
		assert.Equal(t, []time.Duration{15 * time.Second}, clock.sleeps, "no wait after the ambiguous result")
	})
}

// A candidate that fails a safety rule is rejected on every attempt and never adopted, however long the search
// runs: the retry changes when the search happens, not what a match is.
func TestUnitLocateOrphanedCertificate_CandidateFailingASafetyRuleStaysRejected(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(c *api.GetCertificateResponse, start time.Time)
	}{
		{"issued before the enrollment began", func(c *api.GetCertificateResponse, start time.Time) {
			c.ImportDate = start.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
		}},
		{"different template", func(c *api.GetCertificateResponse, _ time.Time) { c.TemplateId = 99 }},
		{"different CA", func(c *api.GetCertificateResponse, _ time.Time) {
			c.CertificateAuthorityName = `ca-host.example.com\OtherCA`
		}},
		{"different subject", func(c *api.GetCertificateResponse, _ time.Time) {
			c.IssuedDN = "CN=" + orphanRetryCN + ",O=Somebody Else"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := newFakeOrphanClock()
			criteria := orphanRetryCriteria(clock.Now())
			criteria.Subject = &api.CertificateSubject{SubjectCommonName: orphanRetryCN, SubjectOrganization: "Example Corp"}
			good := orphanRetryMatch(5, clock.Now().Add(time.Minute))
			good.IssuedDN = "CN=" + orphanRetryCN + ",O=Example Corp"
			bad := good
			tc.mutate(&bad, clock.Now())
			// The rejected certificate is present from the very first search and on every later one.
			s := &scriptedSearch{results: [][]api.GetCertificateResponse{{bad}}}

			match, stats, err := locateOrphanedCertificate(
				context.Background(), s.search, criteria, clock.policy(0, 0.5),
			)

			assert.Nil(t, match, "a certificate that fails a safety rule must never be adopted")
			require.Error(t, err)
			assert.True(t, errors.Is(err, errOrphanNoMatch))
			assert.Greater(t, stats.Attempts, 1, "it is retried, as any no-match is")
			assert.Equal(t, stats.Attempts, s.calls)
			assert.Contains(t, err.Error(), "search bound was reached")
		})
	}
}

// ...and when the genuine certificate appears later next to the rejected one, only the genuine one is adopted.
func TestUnitLocateOrphanedCertificate_RejectedCandidateDoesNotMakeTheLaterGenuineOneAmbiguous(t *testing.T) {
	clock := newFakeOrphanClock()
	criteria := orphanRetryCriteria(clock.Now())
	older := orphanRetryMatch(1, clock.Now().Add(-time.Hour)) // before the enrollment began: rejected
	genuine := orphanRetryMatch(2, clock.Now().Add(3*time.Minute))
	s := &scriptedSearch{results: [][]api.GetCertificateResponse{{older}, {older}, {older, genuine}}}

	match, stats, err := locateOrphanedCertificate(context.Background(), s.search, criteria, clock.policy(0, 0.5))

	require.NoError(t, err)
	assert.Equal(t, 2, match.Id)
	assert.Equal(t, 3, stats.Attempts)
}

func TestUnitLocateOrphanedCertificate_TimeoutShapedSearchErrorIsRetried(t *testing.T) {
	clock := newFakeOrphanClock()
	orphan := orphanRetryMatch(9, clock.Now().Add(time.Minute))
	s := &scriptedSearch{
		results: [][]api.GetCertificateResponse{nil, nil, {orphan}},
		errs:    []error{&fakeStatusError{status: http.StatusGatewayTimeout}, context.DeadlineExceeded, nil},
	}

	match, stats, err := locateOrphanedCertificate(
		context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
	)

	require.NoError(t, err)
	assert.Equal(t, 9, match.Id)
	assert.Equal(t, 3, stats.Attempts)
}

func TestUnitLocateOrphanedCertificate_OtherSearchErrorIsNotRetried(t *testing.T) {
	clock := newFakeOrphanClock()
	s := &scriptedSearch{
		results: [][]api.GetCertificateResponse{nil, {orphanRetryMatch(9, clock.Now())}},
		errs:    []error{errors.New("401 - unauthorized")},
	}

	match, stats, err := locateOrphanedCertificate(
		context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
	)

	assert.Nil(t, match)
	require.Error(t, err)
	assert.True(t, errors.Is(err, errOrphanSearchFailed))
	assert.Equal(t, 1, stats.Attempts)
	assert.Equal(t, 1, s.calls)
	assert.Contains(t, err.Error(), "Searching Keyfactor Command for CN '"+orphanRetryCN+"' failed: 401 - unauthorized")
}

func TestUnitLocateOrphanedCertificate_PersistentTimeoutShapedSearchErrorEndsAsASearchFailure(t *testing.T) {
	clock := newFakeOrphanClock()
	s := &scriptedSearch{
		results: [][]api.GetCertificateResponse{nil},
		errs:    []error{&fakeStatusError{status: http.StatusBadGateway}},
	}

	_, stats, err := locateOrphanedCertificate(
		context.Background(), s.search, orphanRetryCriteria(clock.Now()), clock.policy(0, 0.5),
	)

	require.Error(t, err)
	assert.True(t, errors.Is(err, errOrphanSearchFailed))
	assert.Equal(t, 8, stats.Attempts)
	assert.Contains(t, err.Error(), "searched for 5m0s in 8 attempts")
}

// ---- through enrollPFXV2: the wiring in recoverOrphanedPFXEnrollment ----

// laterSearchHandler wraps next: the first emptySearches searches of Certificates answer with an empty list, as
// Command does until it has issued the certificate; every later request goes to next.
func laterSearchHandler(t *testing.T, emptySearches int32, searches *int32, next http.HandlerFunc) http.HandlerFunc {
	t.Helper()
	empty := certsToSDKSearchJSON(t, []api.GetCertificateResponse{})
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "Certificates") {
			if atomic.AddInt32(searches, 1) <= emptySearches {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(empty)
				return
			}
		}
		next(w, r)
	}
}

func TestUnitEnrollPFX_TimeoutRecovery_RetriesTheSearchUntilCommandHasIssuedTheCertificate(t *testing.T) {
	const password = "TestPassword123!"
	leaf, leafKey := buildSelfSignedLeaf(t, orphanRetryCN)
	pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, nil, password)
	require.NoError(t, err)
	orphan := realisticOrphanCert(777, orphanRetryCN, "SomeTemplate", time.Now().UTC())
	orphan.Thumbprint = "AABBCCDDEEFF00112233445566778899AABBCCDD"
	orphan.SerialNumber = "01"
	orphan.IssuerDN = "CN=Test Root CA"
	orphan.CertRequestId = 999

	clock := &fakeOrphanClock{now: time.Now().UTC()}
	policy := defaultOrphanSearchPolicy()
	policy.Now, policy.Sleep, policy.Jitter = clock.Now, clock.Sleep, 0
	useOrphanSearchPolicy(t, policy)

	var searches int32
	inner := certSearchAndRecoverHandler(
		t, []api.GetCertificateResponse{orphan}, base64.StdEncoding.EncodeToString(pfxDER),
	)
	srv := httptest.NewTLSServer(laterSearchHandler(t, 2, &searches, inner))
	defer srv.Close()

	var enrollAttempts int
	client, sdkClient := newTimeoutMockClient(t, srv, "Enrollment/PFX", &enrollAttempts)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(orphanRetryCN, password))

	require.False(t, diags.HasError(), "the certificate appeared on the third search: %v", diags)
	require.NotNil(t, result)
	assert.Equal(t, int32(3), atomic.LoadInt32(&searches), "two empty searches, then the one that finds it")
	assert.Equal(t, []time.Duration{15 * time.Second, 30 * time.Second}, clock.sleeps)
	assert.Equal(t, 1, enrollAttempts, "recovery must never enroll again")
	assert.EqualValues(t, 777, result.CertificateId.Value)
}

func TestUnitEnrollPFX_TimeoutRecovery_StillNoCertificateAtTheBound_FailsWithTheSearchedDuration(t *testing.T) {
	clock := &fakeOrphanClock{now: time.Now().UTC()}
	policy := defaultOrphanSearchPolicy()
	policy.Now, policy.Sleep, policy.Jitter = clock.Now, clock.Sleep, 0
	useOrphanSearchPolicy(t, policy)

	srv := httptest.NewTLSServer(certSearchAndRecoverHandler(t, []api.GetCertificateResponse{}, ""))
	defer srv.Close()
	var enrollAttempts int
	client, sdkClient := newTimeoutMockClient(t, srv, "Enrollment/PFX", &enrollAttempts)
	r := resourceCommandCertificate{p: provider{configured: true, client: client, sdkClient: sdkClient}}

	result, diags := r.enrollPFXV2(context.Background(), newMinimalPFXPlan(orphanRetryCN, "TestPassword123!"))

	require.True(t, diags.HasError())
	assert.Nil(t, result)
	var recoverDetail string
	for _, d := range diags.Errors() {
		if d.Summary() == "Could not safely recover from enrollment timeout" {
			recoverDetail = d.Detail()
		}
	}
	require.NotEmpty(t, recoverDetail, "got: %v", diags)
	assert.Contains(t, recoverDetail, "searched for 5m0s in 8 attempts")
	assert.Equal(t, 1, enrollAttempts)
}
