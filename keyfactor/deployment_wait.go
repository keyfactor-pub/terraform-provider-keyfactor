package keyfactor

import (
	"context"
	"errors"
	"fmt"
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
//   - an error wrapping errDeploymentWaitTimedOut: the timeout elapsed first.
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
		tflog.Debug(ctx, fmt.Sprintf("%s: not yet; polling again in %s (poll %d, timeout %s)", what, delay, polls, timeout))
		sleep := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			sleep.Stop()
			return fmt.Errorf("%w: %s (after %d polls): %w", errDeploymentWaitCancelled, what, polls, ctx.Err())
		case <-deadline.C:
			sleep.Stop()
			return fmt.Errorf("%w: %s (after %d polls, %s)", errDeploymentWaitTimedOut, what, polls, timeout)
		case <-sleep.C:
		}
		delay *= 2
		if delay > policy.maxDelay {
			delay = policy.maxDelay
		}
	}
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
	why := fmt.Sprintf("the wait of %s (deployment_timeout) ended before the inventory confirmed it", timeout)
	if errors.Is(waitErr, errDeploymentWaitCancelled) {
		why = "the wait was interrupted before the inventory confirmed it"
	}
	return "Deployment not yet confirmed in store inventory.",
		fmt.Sprintf(
			"The deployment job for certificate '%d'%s was submitted to store '%s', but it is not yet confirmed in the store inventory: %s. "+
				"The job may still complete (it depends on the orchestrator checking in and running inventory), so the deployment has been "+
				"recorded in Terraform state. Run `terraform plan` or `terraform refresh` later, once the orchestrator has run the job and the "+
				"store inventory, to verify that the certificate was deployed successfully. Set a longer `deployment_timeout` if your "+
				"orchestrator needs more time. Detail: %s",
			certificateId, aliasParenthetical(alias), storeId, why, waitErr.Error(),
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
	why := fmt.Sprintf("the wait of %s (deployment_timeout) ended before the inventory confirmed it", timeout)
	if errors.Is(waitErr, errDeploymentWaitCancelled) {
		why = "the wait was interrupted before the inventory confirmed it"
	}
	return "Removal not yet confirmed in store inventory.",
		fmt.Sprintf(
			"The removal job for certificate '%d'%s was submitted to store '%s', but the certificate is still listed in the store inventory: %s. "+
				"The removal job may still complete. The deployment has been kept in Terraform state so the certificate is not left in the "+
				"store untracked. Run `terraform destroy` (or apply) again later to confirm the removal; set a longer `deployment_timeout` "+
				"if your orchestrator needs more time. Detail: %s",
			certificateId, aliasParenthetical(alias), storeId, why, waitErr.Error(),
		)
}
