package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Bounded retry for a Command DELETE that fails with a server-side error.
//
// Why: Command runs a delete as a SQL transaction, and when Terraform destroys several siblings at once (the
// default parallelism is 10) two of those transactions can deadlock. SQL Server picks one as the victim and
// Command turns the exception into an HTTP 500 whose body is only the generic
//
//	Keyfactor encountered an error processing the request.  Please view the server log for more detail.
//
// Seen on Command 25.5.1: `terraform destroy` of 7 keyfactor_application resources failed on one of them, a
// different one each time, and Command's log had "Transaction (Process ID 103) was deadlocked on lock
// resources with another process and has been chosen as the deadlock victim. Rerun the transaction." The
// failed delete is rolled back, so running it again is exactly what SQL Server asks for, and a single delete
// of the left-over application always succeeded.
//
// A delete is idempotent, so it is safe to repeat. A create is not (it can duplicate), which is why this is
// not a general-purpose retry and is not applied to creates.

const (
	// transientRetryMaxAttempts is the number of times a delete is tried in total (the first call plus four
	// retries).
	transientRetryMaxAttempts = 5
	// transientRetryBaseDelay is the unjittered wait before the first retry; it doubles for each further
	// retry and is capped at transientRetryMaxDelay.
	transientRetryBaseDelay = 2 * time.Second
	// transientRetryMaxDelay caps one wait. With the base delay above the unjittered waits are 2s, 4s, 8s
	// and 16s: at most 30s of waiting in total across the four retries.
	transientRetryMaxDelay = 16 * time.Second
)

// transientRetryBackoff returns the wait before retry number `retry` (1 is the first retry). It is a variable so
// a test can replace it and not sleep for real.
var transientRetryBackoff = defaultTransientRetryBackoff

// defaultTransientRetryBackoff is an exponential backoff with jitter: half of the delay is fixed and the other
// half is random, so deletes that deadlocked with each other do not retry in lockstep and deadlock again.
func defaultTransientRetryBackoff(retry int) time.Duration {
	if retry < 1 {
		retry = 1
	}
	d := transientRetryBaseDelay
	for i := 1; i < retry && d < transientRetryMaxDelay; i++ {
		d *= 2
	}
	if d > transientRetryMaxDelay {
		d = transientRetryMaxDelay
	}
	return d/2 + randomDurationUpTo(d/2)
}

// errTransientRetriesExhausted is wrapped by the error retryOnTransientServerError returns when the server
// error persisted for every attempt, so a caller can tell "gave up" from "rejected".
var errTransientRetriesExhausted = errors.New("the server kept returning a transient error")

// transientServerErrorMessagePattern is the message-based signal for a server-side failure that is worth
// repeating, for an error that carries no HTTP status (go-client v3.6.0 and earlier return only the response's
// "Message" text, so a 500 reads as just Command's generic message). It matches, case-insensitively:
//   - Command's generic 500 text: "Keyfactor encountered an error processing the request"
//   - a SQL Server deadlock message, which can appear in a response body: "deadlocked", "deadlock victim"
//   - the go client's text for a 5xx whose body is not Command's JSON error document:
//     "500 - Unknown error connecting to Keyfactor <endpoint>, ...". The status must be the three-digit token
//     directly before " - Unknown error", so digits inside the endpoint (a resource ID such as "1504") cannot
//     match; a 4xx in the same shape never does.
var transientServerErrorMessagePattern = regexp.MustCompile(
	`(?i)keyfactor encountered an error processing the request|\bdeadlock|\b5\d\d - unknown error connecting to keyfactor `,
)

// isTransientServerError reports whether err is a server-side failure of a request that is worth repeating: an
// HTTP 5xx, Command's generic "encountered an error processing the request" response (which is a 500), or a
// message that names a deadlock. It is false for a 4xx, which is a definitive answer about the request itself
// (validation, authorisation, a missing object), and for the caller's own context ending.
//
// The status is read from the go client's typed error when it has one (see httpStatusCoder) and decides the
// matter either way; otherwise the message text is the only signal.
func isTransientServerError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var statusErr httpStatusCoder
	if errors.As(err, &statusErr) {
		if status := statusErr.HTTPStatusCode(); status >= 400 {
			return status >= 500
		}
	}
	msg := err.Error()
	return transientServerErrorMessagePattern.MatchString(msg) || gatewayStatusMessagePattern.MatchString(msg)
}

// isDeleteTargetGone reports whether a failed delete says the object does not exist (404): it is already gone.
// The status is read from the typed error when there is one; otherwise the message is matched by
// isNotFoundError, which looks for the wording Command uses for a missing object.
func isDeleteTargetGone(err error) bool {
	if err == nil {
		return false
	}
	var statusErr httpStatusCoder
	if errors.As(err, &statusErr) {
		if status := statusErr.HTTPStatusCode(); status >= 400 {
			return status == 404
		}
	}
	return isNotFoundError(err)
}

// retryOnTransientServerError runs del, a delete of `what` (for example "application 1055"), and runs it again
// when it fails with a transient server error (see isTransientServerError), up to transientRetryMaxAttempts
// times in total and with transientRetryBackoff between attempts: at most about 30s of waiting.
//
//   - A 4xx or any other error is returned at once and unchanged, so a rejection is not repeated.
//   - A "not found" on a retry counts as success: the earlier attempt that came back as an error may have
//     completed the delete (the server answered after committing, or answered 5xx for a delete it did carry out).
//     A "not found" on the first attempt is returned as the error it always was.
//   - When every attempt fails the error names the number of attempts and the time spent and wraps the last
//     error ("gave up after 5 attempts over 29s: the server kept returning a transient error: <last error>");
//     errors.Is(err, errTransientRetriesExhausted) is true.
//   - When ctx ends during a wait the error says so and wraps both ctx.Err() and the last server error.
//
// Every retry is logged at Warn through tflog.
func retryOnTransientServerError(ctx context.Context, what string, del func() error) error {
	return retryOnTransientServerErrorOpts(ctx, what, transientRetryMaxAttempts, transientRetryBackoff, del)
}

// retryOnTransientServerErrorOpts is retryOnTransientServerError with the attempt limit and the backoff
// injectable (production passes the package defaults; tests pass fakes).
func retryOnTransientServerErrorOpts(
	ctx context.Context,
	what string,
	maxAttempts int,
	backoff func(retry int) time.Duration,
	del func() error,
) error {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	start := time.Now()
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			delay := backoff(attempt - 1)
			tflog.Warn(ctx, fmt.Sprintf(
				"retrying delete of %s in %s (attempt %d of %d) after a transient server error: %s",
				what, delay, attempt, maxAttempts, lastErr,
			))
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf(
					"stopped before attempt %d of %d (%w); the last error was: %w",
					attempt, maxAttempts, ctx.Err(), lastErr,
				)
			}
		}

		err := del()
		if err == nil {
			if attempt > 1 {
				tflog.Info(ctx, fmt.Sprintf("delete of %s succeeded on attempt %d of %d", what, attempt, maxAttempts))
			}
			return nil
		}
		if attempt > 1 && isDeleteTargetGone(err) {
			tflog.Info(ctx, fmt.Sprintf(
				"delete of %s on attempt %d of %d found it already gone, so an earlier attempt completed it: %s",
				what, attempt, maxAttempts, err,
			))
			return nil
		}
		if !isTransientServerError(err) {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf(
		"gave up after %d attempts over %s: %w: %w",
		maxAttempts, time.Since(start).Round(time.Second), errTransientRetriesExhausted, lastErr,
	)
}
