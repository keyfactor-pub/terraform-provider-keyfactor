package keyfactor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// replayPollDelayCap is the longest sleep between two polls of the deployment wait while a VCR cassette is
// replayed. It is not zero so that a wait that never ends cannot spin a core.
const replayPollDelayCap = time.Millisecond

var (
	replayPollMu    sync.Mutex
	replayPollUsers int
)

// fastDeploymentPollsForReplay caps the sleep between the polls of the deployment wait (waitUntil) for the
// duration of t, so replaying a cassette does not sleep the real 2s, 4s, ... 30s backoff between interactions
// that the cassette answers in recorded order regardless of timing. Only the replay branch of the VCR helper
// calls it; recording keeps the real sleeps so that a new cassette captures real timing.
//
// What stays real: the wait's timeout (a wall-clock timer) and the context cancellation. Skipping the sleeps
// can therefore never make a wait time out early; the wait only reaches its poll count sooner. It cannot loop
// forever on a cassette either: every poll reads the store first, and a consume-once cassette answers each
// recorded interaction once, so a wait that outlasts the recording fails on the missing interaction.
//
// Limit: a replay test that expects a wait to run into its (short) timeout against a consume-once cassette
// would, with the sleeps skipped, poll far more often than the recording did and exhaust the cassette
// first. No such test exists; such a test should not use the VCR helper.
//
// Callers overlap safely (the cap stays on until the last of them has finished).
func fastDeploymentPollsForReplay(t *testing.T) {
	t.Helper()
	replayPollMu.Lock()
	replayPollUsers++
	deploymentPollDelayCap.Store(int64(replayPollDelayCap))
	replayPollMu.Unlock()

	t.Cleanup(func() {
		replayPollMu.Lock()
		defer replayPollMu.Unlock()
		replayPollUsers--
		if replayPollUsers == 0 {
			deploymentPollDelayCap.Store(0)
		}
	})
}

// ---- production behavior is unchanged ----

// TestUnitDeploymentPollDelay_DefaultIsTheRealBackoff proves that, with no test seam installed, the sleep
// between polls is exactly the backoff delay: nothing is shortened in production.
func TestUnitDeploymentPollDelay_DefaultIsTheRealBackoff(t *testing.T) {
	require.Zero(t, deploymentPollDelayCap.Load(), "the cap must be off unless a replay test has installed it")

	policy := deploymentWaitPolicy()
	delay := policy.initialDelay
	var seen []time.Duration
	for range 8 {
		assert.Equal(t, delay, deploymentPollDelay(delay), "the sleep must be the backoff delay itself")
		seen = append(seen, delay)
		delay = nextWaitDelay(delay, policy.maxDelay)
	}
	assert.Equal(t, []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		30 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second,
	}, seen, "the production backoff is 2s doubling up to MAX_WAIT_SECONDS")
}

// TestUnitWaitUntil_DefaultSleepsTheRealDelay proves that waitUntil really waits between polls by default.
func TestUnitWaitUntil_DefaultSleepsTheRealDelay(t *testing.T) {
	require.Zero(t, deploymentPollDelayCap.Load(), "the cap must be off unless a replay test has installed it")

	const gap = 150 * time.Millisecond
	var polls int
	var firstPoll, secondPoll time.Time
	err := waitUntil(context.Background(), 5*time.Second, waitPolicy{initialDelay: gap, maxDelay: gap}, "x",
		func(context.Context) (bool, error) {
			polls++
			if polls == 1 {
				firstPoll = time.Now()
				return false, nil
			}
			secondPoll = time.Now()
			return true, nil
		})
	require.NoError(t, err)
	require.Equal(t, 2, polls)
	assert.GreaterOrEqual(t, secondPoll.Sub(firstPoll), gap, "the second poll must come after the real delay")
}

// ---- the replay seam ----

func TestUnitDeploymentPollDelay_CapShortensOnlyLongerDelays(t *testing.T) {
	fastDeploymentPollsForReplay(t)

	assert.Equal(t, replayPollDelayCap, deploymentPollDelay(30*time.Second))
	assert.Equal(t, replayPollDelayCap, deploymentPollDelay(2*time.Second))
	assert.Equal(t, time.Microsecond, deploymentPollDelay(time.Microsecond), "a delay under the cap is left alone")
}

// TestUnitDeploymentPollDelay_CapIsRemovedByTheLastUser: the cap outlives overlapping replay tests and is off
// again once the last one finishes, so the real-sleep tests that run afterwards are not affected.
func TestUnitDeploymentPollDelay_CapIsRemovedByTheLastUser(t *testing.T) {
	require.Zero(t, deploymentPollDelayCap.Load())

	t.Run("overlapping users", func(t *testing.T) {
		t.Run("first", func(t *testing.T) { fastDeploymentPollsForReplay(t) })
		// first is done and its cleanup has run; nobody else holds the cap, so it must be off again.
		assert.Zero(t, deploymentPollDelayCap.Load())

		fastDeploymentPollsForReplay(t)
		t.Run("second", func(t *testing.T) { fastDeploymentPollsForReplay(t) })
		assert.NotZero(t, deploymentPollDelayCap.Load(), "the outer user still holds the cap")
	})
	assert.Zero(t, deploymentPollDelayCap.Load(), "the cap is off after the last user")
}

// TestUnitWaitUntil_CapSkipsTheSleepButNotTheTimeout: with the cap a wait with a one-hour backoff polls at
// once, yet its timeout is still the wall clock: it does not end before the timeout and ends with the timeout
// error at it.
func TestUnitWaitUntil_CapSkipsTheSleepButNotTheTimeout(t *testing.T) {
	fastDeploymentPollsForReplay(t)

	const timeout = 80 * time.Millisecond
	var polls int
	start := time.Now()
	err := waitUntil(context.Background(), timeout, waitPolicy{initialDelay: time.Hour, maxDelay: time.Hour}, "x",
		func(context.Context) (bool, error) { polls++; return false, nil })
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.True(t, errors.Is(err, errDeploymentWaitTimedOut), "got %v", err)
	assert.GreaterOrEqual(t, elapsed, timeout, "skipping the sleeps must not end the wait before its timeout")
	assert.Less(t, elapsed, 5*time.Second, "the timeout, not the one-hour backoff, ended the wait")
	assert.Greater(t, polls, 2, "the capped sleeps let it poll many times within the timeout")
}

// TestUnitWaitUntil_CapReachesDoneAtTheSamePollAsTheRealBackoff: the sequence of polls does not depend on the
// sleep length, which is what makes a consume-once cassette replay identically with and without the sleeps.
func TestUnitWaitUntil_CapReachesDoneAtTheSamePollAsTheRealBackoff(t *testing.T) {
	fastDeploymentPollsForReplay(t)

	var polls int
	start := time.Now()
	err := waitUntil(context.Background(), time.Hour, deploymentWaitPolicy(), "x", func(context.Context) (bool, error) {
		polls++
		return polls == 7, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 7, polls)
	assert.Less(t, time.Since(start), 2*time.Second, "six production backoff sleeps (2+4+8+16+30+30s) were skipped")
}

// TestUnitWaitUntil_CapStopsOnAPollError: a poll that fails (a consume-once cassette that has run out of
// interactions fails the store read) ends the wait with that error instead of looping.
func TestUnitWaitUntil_CapStopsOnAPollError(t *testing.T) {
	fastDeploymentPollsForReplay(t)

	boom := errors.New("requested interaction not found")
	var polls int
	err := waitUntil(context.Background(), time.Hour, deploymentWaitPolicy(), "x", func(context.Context) (bool, error) {
		polls++
		if polls == 3 {
			return false, boom
		}
		return false, nil
	})
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 3, polls)
}

// TestUnitWaitUntil_CapStillHonorsCancellation: the context is still the other way out of a wait.
func TestUnitWaitUntil_CapStillHonorsCancellation(t *testing.T) {
	fastDeploymentPollsForReplay(t)

	ctx, cancel := context.WithCancel(context.Background())
	var polls int
	err := waitUntil(ctx, time.Hour, deploymentWaitPolicy(), "x", func(context.Context) (bool, error) {
		polls++
		if polls == 5 {
			cancel()
		}
		return false, nil
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, errDeploymentWaitCancelled), "got %v", err)
	assert.Equal(t, 5, polls)
}
