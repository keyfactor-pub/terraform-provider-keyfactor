package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// DefaultDeploymentTimeout bounds the Create/Update/Delete wait of keyfactor_certificate_deployment when
// deployment_timeout is not set. It replaces the previous wait-forever behavior.
const DefaultDeploymentTimeout = 60 * time.Minute

// defaultDeploymentTimeoutString is DefaultDeploymentTimeout as it is written in docs and descriptions.
const defaultDeploymentTimeoutString = "60m"

// deploymentWaitInitialDelay is the first poll interval; it doubles after every poll up to
// MAX_WAIT_SECONDS.
const deploymentWaitInitialDelay = 2 * time.Second

// deploymentPollDelayCap is a test seam: when non-zero (nanoseconds), no sleep between two polls of
// waitUntil lasts longer than this. It is zero in production, so waitUntil sleeps exactly the backoff
// delay. Only the VCR replay helper of the tests sets it (see fastDeploymentPollsForReplay), because a
// cassette answers the polls in recorded order whatever the time between them, so the real backoff
// (2s, 4s, ... 30s) would only slow a replay down. It caps the sleep and nothing else: the timeout, the
// cancellation and the backoff sequence itself are unaffected. It is atomic because tests may run in
// parallel.
var deploymentPollDelayCap atomic.Int64

// deploymentPollDelay is how long waitUntil actually sleeps before the next poll when the backoff says
// delay: delay itself, unless the test seam deploymentPollDelayCap lowers it.
func deploymentPollDelay(delay time.Duration) time.Duration {
	if limit := time.Duration(deploymentPollDelayCap.Load()); limit > 0 && delay > limit {
		return limit
	}
	return delay
}

var (
	// errDeploymentWaitTimedOut is returned (wrapped) by waitUntil when the deadline passed before the
	// awaited condition became true. Check with errors.Is.
	errDeploymentWaitTimedOut = errors.New("timed out waiting for the store inventory")
	// errDeploymentWaitCancelled is returned (wrapped) by waitUntil when the caller's context was
	// cancelled (Terraform was interrupted) before the awaited condition became true. Check with errors.Is.
	errDeploymentWaitCancelled = errors.New("wait cancelled")
)

// isDeploymentWaitExpired reports whether err means the wait ended without an answer (timeout or
// cancellation), as opposed to a real error from the condition being polled.
func isDeploymentWaitExpired(err error) bool {
	return errors.Is(err, errDeploymentWaitTimedOut) || errors.Is(err, errDeploymentWaitCancelled)
}

// parseDeploymentTimeout resolves the deployment_timeout attribute: null or unknown means
// DefaultDeploymentTimeout; otherwise the value must be a Go duration string greater than zero.
func parseDeploymentTimeout(v types.String) (time.Duration, error) {
	if v.Null || v.Unknown {
		return DefaultDeploymentTimeout, nil
	}
	return parseDeploymentTimeoutString(v.Value)
}

func parseDeploymentTimeoutString(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a valid duration (use a Go duration string such as \"90m\" or \"2h\"): %w", s, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q must be greater than zero", s)
	}
	return d, nil
}

// Names of the two attributes that bound a wait, for diagnostics.
const (
	waitSourceDeploymentTimeout = "deployment_timeout"
	waitSourceMaxInventoryWait  = "max_inventory_wait"
)

// deploymentWait is how long Create, Update and Delete wait, and what an expired wait means. It combines
// the two attributes that bound the wait:
//
//   - max_inventory_wait (seconds), when set, wins: 0 skips the wait and the verification altogether
//     (fire-and-forget), a value above 0 bounds the wait. Setting it is the user's opt-in to the lenient
//     behavior it always had: an expired wait on destroy is a warning and the deployment leaves state.
//   - otherwise deployment_timeout (default DefaultDeploymentTimeout) bounds the wait, and an expired wait
//     on destroy is an error that keeps the deployment in state.
type deploymentWait struct {
	// Timeout bounds the wait. Unused when Skip is set.
	Timeout time.Duration
	// Skip is max_inventory_wait = 0: submit the job and do not wait for or verify anything.
	Skip bool
	// Lenient is "max_inventory_wait is set": an expired wait on destroy is a warning, not an error.
	Lenient bool
	// Source is the attribute that set Timeout (waitSourceDeploymentTimeout or waitSourceMaxInventoryWait).
	Source string
}

// resolveDeploymentWait resolves the wait from deployment_timeout and max_inventory_wait (see deploymentWait).
func resolveDeploymentWait(timeout types.String, maxInventoryWait types.Int64) (deploymentWait, error) {
	if !maxInventoryWait.Null && !maxInventoryWait.Unknown {
		switch {
		case maxInventoryWait.Value < 0:
			return deploymentWait{}, fmt.Errorf("max_inventory_wait must be at least 0, got %d", maxInventoryWait.Value)
		case maxInventoryWait.Value == 0:
			return deploymentWait{Skip: true, Lenient: true, Source: waitSourceMaxInventoryWait}, nil
		default:
			return deploymentWait{
				Timeout: time.Duration(maxInventoryWait.Value) * time.Second,
				Lenient: true,
				Source:  waitSourceMaxInventoryWait,
			}, nil
		}
	}
	d, err := parseDeploymentTimeout(timeout)
	if err != nil {
		return deploymentWait{}, err
	}
	return deploymentWait{Timeout: d, Source: waitSourceDeploymentTimeout}, nil
}

// deploymentTimeoutValidator rejects, at plan time, a deployment_timeout that is not a Go duration
// string greater than zero.
type deploymentTimeoutValidator struct{}

func (deploymentTimeoutValidator) Description(context.Context) string {
	return "Must be a Go duration string greater than zero, such as \"90m\" or \"2h\"."
}

func (v deploymentTimeoutValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (deploymentTimeoutValidator) Validate(
	_ context.Context,
	req tfsdk.ValidateAttributeRequest,
	resp *tfsdk.ValidateAttributeResponse,
) {
	if req.AttributeConfig == nil || req.AttributeConfig.IsNull() || req.AttributeConfig.IsUnknown() {
		return
	}
	s, ok := req.AttributeConfig.(types.String)
	if !ok {
		resp.Diagnostics.AddAttributeError(req.AttributePath, "Invalid deployment_timeout",
			fmt.Sprintf("Expected a string, got %T.", req.AttributeConfig))
		return
	}
	if _, err := parseDeploymentTimeoutString(s.Value); err != nil {
		resp.Diagnostics.AddAttributeError(req.AttributePath, "Invalid deployment_timeout", err.Error())
	}
}

// Compile-time check that the validator satisfies the framework interface.
var _ tfsdk.AttributeValidator = deploymentTimeoutValidator{}

// waitPolicy is the poll backoff of waitUntil: the first delay, doubled after every poll up to maxDelay.
type waitPolicy struct {
	initialDelay time.Duration
	maxDelay     time.Duration
}

// deploymentWaitPolicy is the one backoff policy for every deployment wait: 2s, 4s, ... capped at
// MAX_WAIT_SECONDS.
func deploymentWaitPolicy() waitPolicy {
	return waitPolicy{
		initialDelay: deploymentWaitInitialDelay,
		maxDelay:     time.Duration(MAX_WAIT_SECONDS) * time.Second,
	}
}

// waitUntil polls check until it reports done, the timeout elapses, or ctx is cancelled. It checks once
// immediately, then sleeps between polls (policy backoff) in a select on the deadline and ctx, so a
// timeout or an interrupt ends the sleep at once instead of after it.
//
// Return values:
//   - nil: check reported done.
//   - an error wrapping errDeploymentWaitTimedOut: the timeout elapsed first and one last check, made
//     at the deadline, still did not report done.
//   - an error wrapping errDeploymentWaitCancelled: ctx was cancelled first.
//   - any other error: check itself failed (a real read error); it is returned unchanged.
//
// check receives ctx (the caller's, not the deadline-bounded one), so a poll that is in flight when the
// deadline passes is not cut short; the deadline is enforced between polls.
func waitUntil(
	ctx context.Context,
	timeout time.Duration,
	policy waitPolicy,
	what string,
	check func(ctx context.Context) (done bool, err error),
) error {
	LogFunctionEntry(ctx, "waitUntil")
	defer LogFunctionExit(ctx, "waitUntil")

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	delay := policy.initialDelay
	for polls := 1; ; polls++ {
		LogFunctionCall(ctx, "waitUntil.check")
		done, err := check(ctx)
		LogFunctionReturned(ctx, "waitUntil.check")
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		// Not done yet: report cancellation/expiry that happened during the poll before sleeping.
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %s (after %d polls): %w", errDeploymentWaitCancelled, what, polls, ctx.Err())
		}
		pause := deploymentPollDelay(delay)
		tflog.Debug(ctx, fmt.Sprintf("%s: not yet; polling again in %s (poll %d, timeout %s)", what, pause, polls, timeout))
		sleep := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			sleep.Stop()
			return fmt.Errorf("%w: %s (after %d polls): %w", errDeploymentWaitCancelled, what, polls, ctx.Err())
		case <-deadline.C:
			sleep.Stop()
			if ctx.Err() != nil {
				// The deadline and an interrupt raced; the interrupt is the more useful thing to report.
				return fmt.Errorf("%w: %s (after %d polls): %w", errDeploymentWaitCancelled, what, polls, ctx.Err())
			}
			// The deadline fired during the sleep, so the condition was last evaluated up to a full
			// backoff delay (up to MAX_WAIT_SECONDS) ago. Look once more before giving up, so a
			// deployment that landed during that last sleep is not reported as unconfirmed.
			LogFunctionCall(ctx, "waitUntil.finalCheck")
			done, err := check(ctx)
			LogFunctionReturned(ctx, "waitUntil.finalCheck")
			if err != nil {
				return err
			}
			if done {
				return nil
			}
			return fmt.Errorf("%w: %s (after %d polls, %s)", errDeploymentWaitTimedOut, what, polls+1, timeout)
		case <-sleep.C:
		}
		delay = nextWaitDelay(delay, policy.maxDelay)
	}
}

// nextWaitDelay doubles delay, capped at maxDelay.
func nextWaitDelay(delay, maxDelay time.Duration) time.Duration {
	delay *= 2
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

// waitExpiryReason describes, for a diagnostic, why a wait that ended without an answer ended: the
// deployment_timeout elapsed, or Terraform was interrupted.
func waitExpiryReason(timeout time.Duration, waitErr error) string {
	return waitExpiryReasonFrom(waitSourceDeploymentTimeout, timeout, waitErr)
}

// waitExpiryReasonFrom is waitExpiryReason for a wait bounded by the attribute source.
func waitExpiryReasonFrom(source string, timeout time.Duration, waitErr error) string {
	if errors.Is(waitErr, errDeploymentWaitCancelled) {
		return "the wait was interrupted before the inventory confirmed it"
	}
	return fmt.Sprintf("the wait of %s (%s) ended before the inventory confirmed it", timeout, source)
}

// deploymentNotConfirmedWarning is the Create/Update WARNING for a deployment whose wait expired
// (timeout or cancel): the job was submitted, state is written, and confirmation is left to a later
// refresh.
func deploymentNotConfirmedWarning(
	certificateId int64,
	storeId, alias string,
	timeout time.Duration,
	waitErr error,
) (summary, detail string) {
	return deploymentNotConfirmedWarningFrom(waitSourceDeploymentTimeout, certificateId, storeId, alias, timeout, waitErr)
}

// deploymentNotConfirmedWarningFrom is deploymentNotConfirmedWarning for a wait bounded by the attribute source.
func deploymentNotConfirmedWarningFrom(
	source string,
	certificateId int64,
	storeId, alias string,
	timeout time.Duration,
	waitErr error,
) (summary, detail string) {
	why := waitExpiryReasonFrom(source, timeout, waitErr)
	return "Deployment not yet confirmed in store inventory.",
		fmt.Sprintf(
			"The deployment job for certificate '%d'%s was submitted to store '%s', but it is not yet confirmed in the store inventory: %s. "+
				"The job may still complete (it depends on the orchestrator checking in and running inventory), so the deployment has been "+
				"recorded in Terraform state. Run `terraform plan` or `terraform refresh` later, once the orchestrator has run the job and the "+
				"store inventory, to verify that the certificate was deployed successfully. Set a longer `%s` if your "+
				"orchestrator needs more time. Detail: %s",
			certificateId, aliasParenthetical(alias), storeId, why, source, waitErr.Error(),
		)
}

// deploymentRemovalNotConfirmedError is the Delete ERROR for a removal whose wait expired (timeout or
// cancel). It is an error, not a warning, because the framework drops state on any Delete without an
// error, which could leave a certificate or key in the store untracked.
func deploymentRemovalNotConfirmedError(
	certificateId int64,
	storeId, alias string,
	timeout time.Duration,
	waitErr error,
) (summary, detail string) {
	why := waitExpiryReason(timeout, waitErr)
	return "Removal not yet confirmed in store inventory.",
		fmt.Sprintf(
			"The removal job for certificate '%d'%s was submitted to store '%s', but the certificate is still listed in the store inventory: %s. "+
				"The removal job may still complete. The deployment has been kept in Terraform state so the certificate is not left in the "+
				"store untracked. Wait for the orchestrator to run the job and the store inventory, then run `terraform destroy` (or apply) "+
				"again to confirm the removal. The wait on destroy uses the `deployment_timeout` recorded in state, so setting a longer value "+
				"in configuration only helps if the resource is still in configuration and you apply that change first (a destroy or a "+
				"removed resource block cannot pick up a new value). Detail: %s",
			certificateId, aliasParenthetical(alias), storeId, why, waitErr.Error(),
		)
}

// String is the wait as it is logged: "skipped" for max_inventory_wait = 0, otherwise the timeout and
// the attribute it came from.
func (w deploymentWait) String() string {
	if w.Skip {
		return "skipped (" + w.Source + " = 0)"
	}
	return fmt.Sprintf("%s (%s)", w.Timeout, w.Source)
}
