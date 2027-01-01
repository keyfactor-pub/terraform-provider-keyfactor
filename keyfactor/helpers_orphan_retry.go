package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Bounded retry of the orphaned-certificate search.
//
// After an enrollment answers with a timeout-shaped failure (see isTimeoutShapedError: a client-side timeout,
// or a 502, 503 or 504 from a proxy in front of Command), Command may still be issuing the certificate. A
// proxy's own timeout (often 3 minutes) is shorter than a slow enrollment (RSA-8192 took about 4.6 minutes on a
// lab), so a single search right after the failure finds nothing yet, fails with "Could not safely recover from
// enrollment timeout", and leaves a certificate that Command issues moments later orphaned.
//
// locateOrphanedCertificate therefore repeats the search, with a jittered, growing delay, until it finds the
// certificate or a time bound passes. The retry changes WHEN the search runs, never WHAT counts as a match:
// every attempt calls selectOrphanedCertificate with the same criteria (identity, subject, SANs, template,
// CA and the issued-after time taken from the original request's start), so a certificate that fails a safety
// rule is rejected on every attempt, and an ambiguous result ends the search at once instead of waiting for
// the ambiguity to resolve itself into something adoptable.
//
// The retry lengthens the time during which a certificate that satisfies every discriminator can appear by up
// to orphanSearchBound; what counts as a match is described in orphanRecoveryCriteria.

const (
	// orphanSearchBound is how long, counted from the first search, the search is repeated while it finds
	// nothing. It is a package constant, not a schema attribute: the value is about how long Command can take
	// to finish a request a proxy has already given up on, not something a configuration should tune.
	orphanSearchBound = 5 * time.Minute

	// orphanSearchMaxDelay caps the wait between two searches, jitter included.
	orphanSearchMaxDelay = 60 * time.Second

	// orphanSearchJitter is the fraction by which each wait is randomly shortened or lengthened, so several
	// applies that timed out together do not search Command in lockstep.
	orphanSearchJitter = 0.2
)

// orphanSearchDelays are the waits before the second, third and later searches; the last repeats.
var orphanSearchDelays = []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second}

// Sentinels for the way a search ended; the errors this file returns match them with errors.Is.
var (
	// errOrphanNoMatch: the search ran and no certificate satisfied every discriminator. Retryable.
	errOrphanNoMatch = errors.New("no certificate matched")
	// errOrphanAmbiguous: more than one certificate satisfied every discriminator. Never retried.
	errOrphanAmbiguous = errors.New("more than one certificate matched")
	// errOrphanSearchFailed: the search itself failed. Retried only when the failure is timeout-shaped.
	errOrphanSearchFailed = errors.New("the certificate search failed")
)

// orphanSearchError is an error with a fixed message that matches one of the sentinels above.
type orphanSearchError struct {
	kind error
	msg  string
	// cause is the error behind an errOrphanSearchFailed that did not come from the search call itself (for
	// example a candidate whose public key could not be read, see orphanRecoveryCriteria.PublicKeyCheck). It
	// lets locateOrphanedCertificate retry such a failure when it is timeout-shaped, as it does a failed search.
	cause error
}

func (e *orphanSearchError) Error() string { return e.msg }
func (e *orphanSearchError) Unwrap() error { return e.kind }

// retryableSearchFailure reports whether err is an errOrphanSearchFailed whose cause is timeout-shaped.
func retryableSearchFailure(err error) bool {
	var typed *orphanSearchError
	return errors.Is(err, errOrphanSearchFailed) && errors.As(err, &typed) && typed.cause != nil &&
		isTimeoutShapedError(typed.cause)
}

// orphanSearchPolicy says how long, and how often, locateOrphanedCertificate searches. The zero value
// searches once. Now, Sleep and Rand exist so tests run without waiting.
type orphanSearchPolicy struct {
	// Bound is how long after the first search the search is repeated. Zero or negative means search once.
	Bound time.Duration
	// Delays are the waits before the second, third and later searches; the last one repeats. Empty means
	// orphanSearchDelays.
	Delays []time.Duration
	// MaxDelay caps a wait after jitter. Zero means orphanSearchMaxDelay.
	MaxDelay time.Duration
	// Jitter is the fraction (0 to 1) by which a wait varies either way. Zero means none.
	Jitter float64

	// Now returns the current time; nil means time.Now.
	Now func() time.Time
	// Sleep waits d, returning early with ctx's error if ctx ends first; nil waits on a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Rand returns a number in [0, 1); nil means crypto/rand (this package does not import math/rand, see
	// TestUnitNoMathRandInProviderCode).
	Rand func() float64
}

// defaultOrphanSearchPolicy is the policy production uses.
func defaultOrphanSearchPolicy() orphanSearchPolicy {
	return orphanSearchPolicy{
		Bound:    orphanSearchBound,
		Delays:   orphanSearchDelays,
		MaxDelay: orphanSearchMaxDelay,
		Jitter:   orphanSearchJitter,
	}
}

// orphanRecoverySearchPolicy is the policy recoverOrphanedPFXEnrollment applies. Tests that go through it
// replace it (see the test files) so they never wait.
var orphanRecoverySearchPolicy = defaultOrphanSearchPolicy()

func (p orphanSearchPolicy) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p orphanSearchPolicy) sleep(ctx context.Context, d time.Duration) error {
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (p orphanSearchPolicy) rand() float64 {
	if p.Rand != nil {
		return p.Rand()
	}
	const resolution = 1_000_000
	n, err := cryptoRandIntn(resolution)
	if err != nil {
		// No jitter is better than a failed wait: 0.5 leaves the delay unchanged.
		return 0.5
	}
	return float64(n) / resolution
}

// delayAfter returns the wait after the attempt-th search (1-based): the configured delay for that step,
// varied by Jitter, then capped at MaxDelay.
func (p orphanSearchPolicy) delayAfter(attempt int) time.Duration {
	delays := p.Delays
	if len(delays) == 0 {
		delays = orphanSearchDelays
	}
	i := attempt - 1
	if i >= len(delays) {
		i = len(delays) - 1
	}
	if i < 0 {
		i = 0
	}
	d := delays[i]
	if p.Jitter > 0 {
		d = time.Duration(float64(d) * (1 + p.Jitter*(2*p.rand()-1)))
	}
	maxDelay := p.MaxDelay
	if maxDelay <= 0 {
		maxDelay = orphanSearchMaxDelay
	}
	if d > maxDelay {
		d = maxDelay
	}
	if d < 0 {
		d = 0
	}
	return d
}

// orphanSearchStats is what the search did, for the final error and for tests.
type orphanSearchStats struct {
	Attempts int
	Elapsed  time.Duration
	// ChosenByRequesterFrom is set when the certificate returned was chosen by the requester-name tie-breaker:
	// the number of matching certificates it was chosen from (see orphanSelection). It is 0 otherwise.
	ChosenByRequesterFrom int
}

func (s orphanSearchStats) describe(reason string) string {
	noun := "attempts"
	if s.Attempts == 1 {
		noun = "attempt"
	}
	text := fmt.Sprintf("searched for %s in %d %s", s.Elapsed.Round(time.Second), s.Attempts, noun)
	if reason != "" {
		text += "; " + reason
	}
	return "(" + text + ")"
}

// orphanSearchFunc runs one search of Command for certificates that might be the orphan.
type orphanSearchFunc func(ctx context.Context) ([]api.GetCertificateResponse, error)

// locateOrphanedCertificate searches Command for the certificate a timed-out enrollment may have caused,
// repeating the search per policy while it finds no match, and returns the single certificate that satisfies
// every discriminator in criteria. The returned error says how long it searched and how many attempts it made,
// and matches errOrphanNoMatch, errOrphanAmbiguous or errOrphanSearchFailed with errors.Is.
//
// The first search always runs. After that, a search repeats only when it found no matching certificate, or
// failed in a timeout-shaped way (see isTimeoutShapedError); an ambiguous result, and any other failure, end the
// search at once. The search also ends when the policy's bound is reached, when ctx is cancelled, and when the
// deadline of ctx would pass before the next attempt. It never waits past ctx.Done().
func locateOrphanedCertificate(
	ctx context.Context,
	search orphanSearchFunc,
	criteria orphanRecoveryCriteria,
	policy orphanSearchPolicy,
) (*api.GetCertificateResponse, orphanSearchStats, error) {
	start := policy.now()
	var stats orphanSearchStats

	for {
		stats.Attempts++
		certs, searchErr := search(ctx)

		var attemptErr error
		retryable := false
		outcome := "no_match"
		if searchErr != nil {
			outcome = "search_error"
			attemptErr = &orphanSearchError{
				kind: errOrphanSearchFailed,
				msg: fmt.Sprintf(
					"Searching Keyfactor Command for CN '%s' failed: %s", criteria.CommonName, searchErr.Error(),
				),
			}
			retryable = isTimeoutShapedError(searchErr)
		} else {
			selection, matchErr := selectOrphanedCertificate(certs, criteria)
			if matchErr == nil {
				stats.Elapsed = policy.now().Sub(start)
				stats.ChosenByRequesterFrom = selection.ChosenByRequesterFrom
				tflog.Info(
					ctx, "Orphan recovery search found a matching certificate", map[string]interface{}{
						"attempt":                  stats.Attempts,
						"elapsed_seconds":          stats.Elapsed.Seconds(),
						"chosen_by_requester_from": stats.ChosenByRequesterFrom,
					},
				)
				return selection.Cert, stats, nil
			}
			attemptErr = matchErr
			// A candidate whose key could not be checked because of a timeout is worth another attempt, like a
			// search that timed out; any other failure to check ends the search (nothing is adopted unchecked).
			retryable = errors.Is(matchErr, errOrphanNoMatch) || retryableSearchFailure(matchErr)
			if errors.Is(matchErr, errOrphanAmbiguous) {
				outcome = "ambiguous"
			} else if errors.Is(matchErr, errOrphanSearchFailed) {
				outcome = "search_error"
			}
		}
		stats.Elapsed = policy.now().Sub(start)

		if !retryable {
			tflog.Warn(
				ctx, "Orphan recovery search ended without retrying", map[string]interface{}{
					"attempt":         stats.Attempts,
					"elapsed_seconds": stats.Elapsed.Seconds(),
					"outcome":         outcome,
				},
			)
			return nil, stats, finishOrphanSearchError(attemptErr, stats, "")
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, stats, finishOrphanSearchError(
				attemptErr, stats, fmt.Sprintf("the operation was cancelled: %s", ctxErr),
			)
		}

		remaining := policy.Bound - stats.Elapsed
		if remaining <= 0 {
			reason := ""
			if policy.Bound > 0 {
				reason = fmt.Sprintf("the %s search bound was reached", policy.Bound)
			}
			tflog.Warn(
				ctx, "Orphan recovery search gave up", map[string]interface{}{
					"attempt":         stats.Attempts,
					"elapsed_seconds": stats.Elapsed.Seconds(),
					"outcome":         outcome,
					"reason":          "bound_reached",
				},
			)
			return nil, stats, finishOrphanSearchError(attemptErr, stats, reason)
		}

		delay := policy.delayAfter(stats.Attempts)
		if delay > remaining {
			// Spend what is left of the bound on one last search.
			delay = remaining
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			tflog.Warn(
				ctx, "Orphan recovery search gave up", map[string]interface{}{
					"attempt":         stats.Attempts,
					"elapsed_seconds": stats.Elapsed.Seconds(),
					"outcome":         outcome,
					"reason":          "operation_deadline",
				},
			)
			return nil, stats, finishOrphanSearchError(
				attemptErr, stats, "the operation deadline leaves no time for another attempt",
			)
		}

		tflog.Info(
			ctx, "Orphan recovery search found no matching certificate yet; searching again", map[string]interface{}{
				"attempt":              stats.Attempts,
				"elapsed_seconds":      stats.Elapsed.Seconds(),
				"outcome":              outcome,
				"next_delay_seconds":   delay.Seconds(),
				"search_bound_seconds": policy.Bound.Seconds(),
			},
		)
		if sleepErr := policy.sleep(ctx, delay); sleepErr != nil {
			stats.Elapsed = policy.now().Sub(start)
			return nil, stats, finishOrphanSearchError(
				attemptErr, stats, fmt.Sprintf("the operation was cancelled: %s", sleepErr),
			)
		}
	}
}

// finishOrphanSearchError returns err with the search's duration and attempt count appended, matching the same
// sentinel err matched.
func finishOrphanSearchError(err error, stats orphanSearchStats, reason string) error {
	var kind, cause error
	var typed *orphanSearchError
	if errors.As(err, &typed) {
		kind, cause = typed.kind, typed.cause
	}
	return &orphanSearchError{kind: kind, cause: cause, msg: err.Error() + " " + stats.describe(reason)}
}
