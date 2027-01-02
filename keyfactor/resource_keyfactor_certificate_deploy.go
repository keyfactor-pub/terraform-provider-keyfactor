package keyfactor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// errCertificateStoreNotFound marks a store read that Command answered with "no such store", as
// opposed to any other failure, so callers can tell a store deleted out of band from a transient
// error (check with errors.Is). The original error text is kept in the wrapping error's message.
var errCertificateStoreNotFound = errors.New("certificate store not found")

// storeNotFoundStatusPrefix matches the go client's fallback error for an HTTP 404 whose body is not
// the usual JSON error object ("404 - Unknown error connecting to Keyfactor <endpoint>, ..."). Unlike
// the same fallback for other statuses (where "404" can be a digit run inside the endpoint), the
// leading number here is the response status code itself, so anchoring at the start of the message is
// an exact 404 test.
var storeNotFoundStatusPrefix = regexp.MustCompile(`^404 - Unknown error connecting to Keyfactor `)

// storeNotFoundMessageFragment is the (lower-case) wording of Command's real 404 body for
// GET CertificateStores/{id} (observed on Command 25.5): {"ErrorCode":"0xA0130000","Message":"Unable to
// locate a certificate store with the given Id or store path and client machine."}. The go client
// surfaces only the Message of a JSON error body, and that wording matches none of isNotFoundError's
// patterns. It is matched here, in the store classifier only, rather than broadening isNotFoundError
// (whose other callers would change behaviour).
const storeNotFoundMessageFragment = "unable to locate a certificate store"

// isStoreNotFoundError reports whether err, returned by a certificate store GET by ID, means the store
// does not exist (HTTP 404), as opposed to a failure that says nothing about the store (network, auth,
// 5xx). It uses isNotFoundError's conservative matching (a JSON 404 body such as "... does not exist"
// or "... not found") plus the anchored 404 fallback above; any other error, including the generic
// "Unknown error connecting" fallback of a non-404 status, is not a confirmed not-found.
func isStoreNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	return isNotFoundError(err) ||
		storeNotFoundStatusPrefix.MatchString(err.Error()) ||
		strings.Contains(strings.ToLower(err.Error()), storeNotFoundMessageFragment)
}

// isStoreConfirmedNotFoundError reports whether err, returned by GET CertificateStores/{id}, confirms the store
// no longer exists in Command: a typed HTTP 404 (httpStatusCoder) whose message is Command's own store
// not-found wording (storeNotFoundMessageFragment, observed on Command 25.5.1 and 26.2.2). Both are required,
// which makes it stricter than isStoreNotFoundError: a 404 without Command's message (a proxy's or IIS's 404
// page for a wrong API path, reported as "404 - Unknown error connecting to Keyfactor ...") says nothing
// about the store, and treating it as gone would drop every store from the state. Command's wording on any
// other status is not trusted either.
func isStoreConfirmedNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var coder httpStatusCoder
	if !errors.As(err, &coder) || coder.HTTPStatusCode() != http.StatusNotFound {
		return false
	}
	return isStoreNotFoundError(err) &&
		strings.Contains(strings.ToLower(err.Error()), storeNotFoundMessageFragment)
}

// deploymentCertificateConfirmedGone reports whether err, from the deployment's GET Certificates/{id} with
// args, confirms that the certificate no longer exists in Command. It is the only failed certificate read after
// which the deployment may leave the state without a removal job. The rule is keyfactor_certificate's
// (isCertificateNotFoundError, then certificateConfirmedGone): a typed HTTP 404 that carries Command's
// not-found message. An agent-shaped not-found is excluded as well (see isAgentMissingNotFoundError). Anything
// else says nothing about the certificate: a proxy's or IIS's 404 page, a "not found" from the OAuth token
// endpoint (which fails every read at once), a transport error whose URL holds the digits 404 (certificate
// 404), a 5xx. The caller then keeps the state and reports an error.
func deploymentCertificateConfirmedGone(ctx context.Context, conn *api.Client, args *api.GetCertificateContextArgs, err error) bool {
	return isCertificateNotFoundError(err) && !isAgentMissingNotFoundError(err) && certificateConfirmedGone(ctx, conn, args)
}

// deploymentTargetLabel renders a deployment's destination for diagnostics: the quoted store ID, with
// the alias in parentheses only when the deployment has one (alias-less deployments, such as
// K8SSecret, are matched by certificate ID and have no alias to show).
func deploymentTargetLabel(storeId, alias string) string {
	if alias == "" {
		return fmt.Sprintf("'%s'", storeId)
	}
	return fmt.Sprintf("'%s (%s)'", storeId, alias)
}

// aliasParenthetical renders " (alias)" for a deployment with an alias and "" for an alias-less one.
func aliasParenthetical(alias string) string {
	if alias == "" {
		return ""
	}
	return " (" + alias + ")"
}

// removedFromStoreWarningDetail is the Read warning for a deployment that is no longer in its store.
// It keeps the phrases "no longer in store" and "redeployed" (the lab-ipk-oob-check demo target greps
// for them) and omits the alias clause for alias-less deployments.
func removedFromStoreWarningDetail(certificateId int64, storeId, alias string) string {
	aliasClause := ""
	if alias != "" {
		aliasClause = fmt.Sprintf(" (alias '%s')", alias)
	}
	return fmt.Sprintf(
		"Certificate '%d' is no longer in store '%s'%s; it will be redeployed on the next apply.",
		certificateId, storeId, aliasClause,
	)
}

// storeNotFoundDiagnostic builds the Read error for a deployment whose certificate store no longer
// exists in Command. Read keeps the prior state (the deployment's fate is unknown), so the detail says
// how to get out of that state.
func storeNotFoundDiagnostic(certificateId int64, storeId, alias string) (summary, detail string) {
	aliasClause := ""
	if alias != "" {
		aliasClause = fmt.Sprintf(" with alias '%s'", alias)
	}
	return "Certificate store not found.",
		fmt.Sprintf(
			"The certificate store '%s', to which certificate '%d'%s is deployed, cannot be found in Keyfactor Command. "+
				"It was most likely deleted outside Terraform. The deployment's state has been kept. "+
				"Either restore the store, or remove this deployment from your configuration and from state "+
				"(`terraform state rm <address of this keyfactor_certificate_deployment>`). "+
				"`terraform destroy` refreshes state first and fails with this error as well, so run it with `-refresh=false`: "+
				"the destroy then finds the store gone, submits no removal job and removes the deployment from state.",
			storeId, certificateId, aliasClause,
		)
}

// storeGoneOnDeleteWarningDetail is the Delete warning for a deployment whose certificate store no
// longer exists in Command: no removal job is submitted and the deployment leaves state.
func storeGoneOnDeleteWarningDetail(certificateId int64, storeId, alias string) string {
	aliasClause := ""
	if alias != "" {
		aliasClause = fmt.Sprintf(" with alias '%s'", alias)
	}
	return fmt.Sprintf(
		"The certificate store '%s', to which certificate '%d'%s is deployed, cannot be found in Keyfactor Command; it was most "+
			"likely deleted outside Terraform. There is nothing left to remove the certificate from, so no removal job was "+
			"submitted and the deployment has been removed from state.",
		storeId, certificateId, aliasClause,
	)
}

// storeNotConfirmedGoneOnDeleteError is the Delete error for a store read that answered with a not-found
// which is not Command's own "no such store" (isStoreConfirmedNotFoundError): a proxy's or IIS's 404 page
// for a wrong API path, or a "not found" from the OAuth token endpoint, which fails every request alike.
// Neither says anything about the store, so the deployment is kept and no removal job is submitted.
func storeNotConfirmedGoneOnDeleteError(certificateId int64, storeId, alias string, err error) (summary, detail string) {
	aliasClause := ""
	if alias != "" {
		aliasClause = fmt.Sprintf(" with alias '%s'", alias)
	}
	return "Certificate store lookup error.",
		fmt.Sprintf(
			"Unable to read the certificate store '%s', to which certificate '%d'%s is deployed. The read answered with a "+
				"not-found that is not Keyfactor Command's own answer for a missing store (a proxy's or web server's 404 page "+
				"for a wrong API path, or a failing OAuth token endpoint, answer this way), so it does not show that the "+
				"store is gone. No removal job was submitted and the deployment has been kept in state, because the "+
				"certificate may still be in the store. Check the provider's hostname, API path and credentials and run the "+
				"destroy again. If you have confirmed in Keyfactor Command that the store was deleted, remove the deployment "+
				"from state instead (`terraform state rm <address of this keyfactor_certificate_deployment>`). Error: %s",
			storeId, certificateId, aliasClause, err.Error(),
		)
}

// deploymentOverwriteOnCertIDChange is the plan modifier on the certificate
// deployment's `certificate_id`. A change to `certificate_id` replaces the
// deployment (the existing entry is removed from the store, then the new
// certificate is added), except when the change can be applied in place by
// deploying the new certificate over the existing entry with `overwrite = true`.
//
// A change is applied in place only when ALL of these hold in the plan:
//   - `overwrite` is true. It is what asks Command to replace the entry;
//   - `certificate_alias` is set. Command's overwrite replaces the entry NAMED by
//     the alias, so without one there is no entry to overwrite and the old
//     certificate would be left behind in the store;
//   - `include_private_key` is not false (null means true). An in-place overwrite
//     cannot reliably strip the private key of the entry it replaces, which is why
//     changing `include_private_key` itself replaces the deployment.
//
// In every other case the change replaces the deployment, exactly as it did
// before this modifier was attached (it takes the place of tfsdk.RequiresReplace()
// on `certificate_id`, and treats a planned value that is not yet known as a
// change, as that modifier does).
//
// It is also run by deploymentSchemaRequiresReplace, so the resource-level
// ModifyPlan sees this decision.
type deploymentOverwriteOnCertIDChange struct{}

// Description returns a brief plain-text description of the plan modifier.
func (m deploymentOverwriteOnCertIDChange) Description(ctx context.Context) string {
	return "Require replace when certificate_id changes, unless `overwrite` is true, `certificate_alias` is set and `include_private_key` is not false, in which case it is updated in place."
}

// MarkdownDescription returns the description suitable for markdown rendering.
func (m deploymentOverwriteOnCertIDChange) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

// deploymentCertIDChangeInPlace reports whether a change of certificate_id can
// be applied as an in-place overwrite. See deploymentOverwriteOnCertIDChange.
// An unknown value is treated as "cannot be proven safe": the caller replaces.
func deploymentCertIDChangeInPlace(overwrite, includePrivateKey types.Bool, alias types.String) bool {
	overwriteTrue := !overwrite.Null && !overwrite.Unknown && overwrite.Value
	aliasSet := !alias.Null && !alias.Unknown && alias.Value != ""
	keyKept := !includePrivateKey.Unknown && includePrivateKeyOrDefault(includePrivateKey)
	return overwriteTrue && aliasSet && keyKept
}

// Modify marks certificate_id as requiring replacement when it changes, unless
// the change can be applied in place (see deploymentCertIDChangeInPlace).
//
// The method is a no-op when the resource is being created or destroyed, or
// when the old or new value is null. A new value that is unknown counts as a
// change.
func (m deploymentOverwriteOnCertIDChange) Modify(
	ctx context.Context,
	req tfsdk.ModifyAttributePlanRequest,
	resp *tfsdk.ModifyAttributePlanResponse,
) {
	// Only act when both plan and state exist
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	// Read old/new certificate_id
	var oldID, newID types.Int64
	if d := req.State.GetAttribute(ctx, req.AttributePath, &oldID); d.HasError() {
		resp.Diagnostics.Append(d...)
		return
	}
	if d := req.Plan.GetAttribute(ctx, req.AttributePath, &newID); d.HasError() {
		resp.Diagnostics.Append(d...)
		return
	}

	// A null on either side is not a change to reason about. An unknown planned value (for example a
	// certificate ID that only exists after another resource is applied) may differ from the current one,
	// so it counts as a change, as it does for tfsdk.RequiresReplace().
	if oldID.Unknown || oldID.Null || newID.Null {
		return
	}
	if !newID.Unknown && oldID.Value == newID.Value {
		return
	}

	// Anything that cannot be read is treated as "not allowed": the safe outcome is a replace.
	var overwrite, includePrivateKey types.Bool
	var alias types.String
	if d := req.Plan.GetAttribute(ctx, path.Root("overwrite"), &overwrite); d.HasError() {
		overwrite = types.Bool{Null: true}
	}
	if d := req.Plan.GetAttribute(ctx, path.Root("include_private_key"), &includePrivateKey); d.HasError() {
		includePrivateKey = types.Bool{Unknown: true}
	}
	if d := req.Plan.GetAttribute(ctx, path.Root("certificate_alias"), &alias); d.HasError() {
		alias = types.String{Null: true}
	}

	if !deploymentCertIDChangeInPlace(overwrite, includePrivateKey, alias) {
		// Older framework: this is a bool, not a slice
		resp.RequiresReplace = true
	}
}

type resourceCommandCertificateDeploymentType struct{}

func (r resourceCommandCertificateDeploymentType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A unique identifier for this certificate deployment.",
			},
			"certificate_id": {
				Type:          types.Int64Type,
				Required:      true,
				Description:   "Keyfactor certificate ID. Changing it replaces the deployment (the existing certificate is removed from the store, then the new one is added), unless `overwrite` is `true`, `certificate_alias` is set and `include_private_key` is not `false`: then the deployment is updated in place and the new certificate overwrites the existing entry.",
				PlanModifiers: []tfsdk.AttributePlanModifier{deploymentOverwriteOnCertIDChange{}},
			},
			"certificate_store_id": {
				Type:          types.StringType,
				Required:      true,
				Description:   "A string containing the GUID for the certificate store to which the certificate should be added.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"certificate_alias": {
				Type:          types.StringType,
				Required:      false,
				Optional:      true,
				Description:   "A string providing an alias to be used for the certificate upon entry into the certificate store. The function of the alias varies depending on the certificate store type. Please ensure that the alias is lowercase, or problems can arise in Terraform Plan. If not provided deployment validation will be done by Command certificate ID. Changing this forces the deployment to be replaced.",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"key_password": {
				Type:          types.StringType,
				Optional:      true,
				Sensitive:     true,
				Description:   "Password that protects PFX certificate, if the certificate was enrolled using PFX enrollment, or is password protected in general. Changing this value forces the deployment to be replaced (destroyed and re-created).",
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"job_parameters": {
				Type:        types.MapType{ElemType: types.StringType},
				Optional:    true,
				Description: "A map of entry parameters to be passed to the deployment job. These will only be used if the orchestrator extension supports them.",
			},
			"overwrite": {
				Type:     types.BoolType,
				Optional: true,
				Description: "If set to `true`, updating the `certificate_id` to a different certificate updates the deployment in place: the new certificate is deployed to the same `certificate_alias` and overwrites the existing entry in the store, and nothing is removed first. This requires `certificate_alias` to be set and `include_private_key` not to be `false` (an in-place overwrite cannot reliably strip the private key of the entry it replaces); otherwise a change to `certificate_id` replaces the deployment as described next. If set to `false` or not set, updating the `certificate_id` will cause the resource to be replaced, and the existing certificate will be removed from the store before the new certificate is added. " +
					"The value is also sent to Command when the certificate is deployed. " +
					"Command only accepts `overwrite = true` for an entry it already knows by name: for a store without a `certificate_alias` (for example a Kubernetes secret store) it rejects the request, because it looks for an existing entry with an empty alias. To overwrite such an entry, set `certificate_alias` to the entry's name in the store inventory (for a Kubernetes secret store, the secret name).",
				//PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
			},
			"redeploy": {
				Type:     types.BoolType,
				Optional: true,
				Description: "Changing `redeploy` to `true` (from unset or `false`) replaces the deployment: it is destroyed (the certificate is removed from the store unless `skip_removal` is set) and created again. " +
					"Leaving it `true` on later applies does nothing further, and changing it from `true` to `false` or unset does not replace the deployment. " +
					"It does not change how a deployment is created: a certificate that is already deployed to the store (and alias) is adopted, with a warning, whatever the value of `redeploy`; it is not deployed again.",
				PlanModifiers: []tfsdk.AttributePlanModifier{
					tfsdk.RequiresReplaceIf(
						// The conditional function
						forceIfTrue,
						"Triggers resource replacement when 'redeploy' is set to 'true'.", // Description
						"Triggers resource replacement when `redeploy` is set to `true`.", // Markdown Description
					),
				},
			},
			"include_private_key": {
				Type:     types.BoolType,
				Optional: true,
				Description: "If `true` (the default), the private key is deployed to the store along with the certificate. " +
					"Set to `false` to deploy the certificate without its private key (e.g. for trust stores). " +
					"With `false`, the deployment is refused if an entry already exists under the target `certificate_alias` (for this or any other certificate), because an existing entry may carry a private key that cannot be stripped. " +
					"Replacing an existing entry without its private key is refused for now; see issue #211. " +
					"Changing this value replaces the deployment (the existing entry is removed, then re-added), because an " +
					"in-place overwrite cannot reliably strip an existing private key. It cannot be changed while " +
					"`skip_removal` is `true` in the current state (apply `skip_removal = false` first). Because the " +
					"replacement keeps the same certificate and alias, changing this value is not supported with " +
					"`lifecycle { create_before_destroy = true }`: the replace must delete the existing deployment first " +
					"(the default), see the resource description. The value must be known at plan time (use a literal or an input variable, not a " +
					"value computed during apply), unless the deployment is already being replaced for another reason, because it " +
					"decides whether the deployment is replaced. Removing the " +
					"attribute reverts to the default of `true`.",
			},
			"skip_removal": {
				Type:        types.BoolType,
				Optional:    true,
				Description: "If set to `true`, deleting the resource will not remove the certificate from the store. Defaults to `false`.",
			},
			"deployment_timeout": {
				Type:     types.StringType,
				Optional: true,
				Validators: []tfsdk.AttributeValidator{
					deploymentTimeoutValidator{},
				},
				Description: "Maximum time to wait for the store to show the change of a deployment or removal (the certificate present after a deployment, absent after a removal), as a Go duration string such as `\"90m\"` or `\"2h\"`; it must be greater than zero. " +
					"It bounds the wait on create, update and destroy. Defaults to `\"" + defaultDeploymentTimeoutString + "\"` when not set. " +
					"This replaces the previous behavior of waiting indefinitely. " +
					"The store decides first: the wait ends as soon as the store shows the change, whatever the status of the job in Command; the job's status and this bound only decide what the store cannot. A deployment is shown only by the deployed certificate itself at the alias (matched by certificate ID): a different certificate at the alias, such as the one being replaced, does not confirm it. " +
					"A removal is confirmed by the certificate's absence only if the store listed the certificate before the removal was submitted (or a store inventory ran after the submission); otherwise the job decides. " +
					"`max_inventory_wait`, when set, takes the place of this value for the wait (see there). " +
					"On create or update, if the wait expires (or Terraform is interrupted) the deployment is recorded in state with `deployment_status = \"pending\"` and a warning that names the job: the deployment job was submitted but is not yet confirmed in the store, so run `terraform plan` or `terraform refresh` later to verify. " +
					"On destroy, if the wait expires the destroy fails and the deployment is kept in state, because the removal job may still complete; wait, then run the destroy again. " +
					"Destroy uses the value recorded in state, so a longer value only helps a destroy if you apply it first, while the resource is still in your configuration. " +
					"Changing only `deployment_timeout`, `max_inventory_wait`, `fail_on_job_failure`, `skip_removal` or `redeploy` (set to `false` or removed) submits no job and does not wait; the new value is simply recorded in state.",
			},
			"max_inventory_wait": {
				Type:     types.Int64Type,
				Optional: true,
				Validators: []tfsdk.AttributeValidator{
					int64AtLeastValidator{min: 0},
				},
				Description: "Maximum seconds to wait for a deployment or removal to be confirmed, instead of `deployment_timeout`. " +
					"Not set (the default): the wait is bounded by `deployment_timeout` (default `\"" + defaultDeploymentTimeoutString + "\"`). " +
					"`0` skips the wait and the verification entirely (fire-and-forget): the job is submitted, the deployment is recorded with `deployment_status = \"pending\"` and a warning says verification was skipped, and a destroy submits the removal job and drops the deployment from state without waiting for it. " +
					"A value greater than `0` waits up to that many seconds; if the wait expires, create and update record the deployment with `deployment_status = \"pending\"` and a warning (as with `deployment_timeout`), and destroy proceeds with a warning instead of failing, so the deployment is dropped from state although the removal is not confirmed. " +
					"`fail_on_job_failure` applies only while create or update follows the job, so it has no effect with `0` or when this wait ends before the job has failed: the deployment is recorded with `deployment_status = \"pending\"`, and a job that Command later reports as finally failed is never an error. The next refresh that finds the job finally failed (and the certificate not listed for the store) records it as `deployment_status = \"failed\"` with a warning that names the job and its message.",
			},
			"inventory_confirmed": {
				Type:     types.BoolType,
				Computed: true,
				Description: "Computed by the provider; do not set. `true` once the store inventory (or the certificate's locations in Command) " +
					"has shown the certificate in the store, under the alias, at least once for this deployment (that is when `deployment_status` is `confirmed`). " +
					"Until then the deployment is not reported as removed from its store, so it is not redeployed, however recent the store's inventory is, because " +
					"the certificate being absent from the inventory may only mean that the orchestrator has not run the " +
					"job or its inventory yet, or that the job did not keep the entry. A deployment stays `false` when `max_inventory_wait` is `0`, the wait " +
					"timed out before the inventory showed the certificate, or the job failed or reported success without the entry appearing; the next refresh sets it to `true` as soon as the " +
					"certificate shows up. A deployment from an earlier provider version has no value until its first refresh. " +
					"If the certificate never arrives, the deployment stays `false` and is never " +
					"redeployed automatically: replace it with `terraform apply -replace=<address>`.",
			},
			"fail_on_job_failure": {
				Type:     types.BoolType,
				Optional: true,
				Description: "If `true`, a deployment job that Command reports as finally failed (completed with a failure result and not going to be retried) makes create or update fail with an error. " +
					"The store is read first: a certificate that the store shows is confirmed even when its job is recorded as failed, so a failed job is an error only while the store does not show the certificate. " +
					"On create nothing is recorded in state (the next apply checks the store first, adopts the certificate if it landed, or submits the job again); on update the previous state is kept. " +
					"If `false` or not set (the default), the deployment is recorded in state with `deployment_status = \"failed\"` and a warning that names the job and its message, so the failure is visible without blocking the apply; a Command admin may retry the job. " +
					"A job that failed but that Command will retry is not a failure: it stays `pending`. " +
					"It applies only while create or update follows the job. When the wait is skipped (`max_inventory_wait = 0`) or ends before the job has failed (`deployment_timeout`, or a bounded `max_inventory_wait`, expires), the deployment is recorded with `deployment_status = \"pending\"` and a job that fails afterwards is never an error; the next refresh that finds the job finally failed (and the certificate not listed for the store) records it as `deployment_status = \"failed\"` with a warning. " +
					"This setting does not apply to destroy. A removal job that destroy follows and that fails always makes destroy fail and keeps the deployment in state; but destroy does not follow the removal job with `max_inventory_wait = 0`, and a bounded `max_inventory_wait` that expires before the job has failed drops the deployment from state with a warning, so a removal job that fails after that is not reported.",
			},
			"deployment_status": {
				Type:     types.StringType,
				Computed: true,
				Description: "Whether the deployment is confirmed in the store: `confirmed` (the certificate was seen in the store, by its locations or the store inventory), " +
					"`pending` (the job was submitted but is not confirmed yet: it is queued or being retried, the wait ended first, or it succeeded but the entry is not listed) or " +
					"`failed` (Command reports the deployment job as finally failed and the certificate is not in the store). A refresh moves a `pending` or `failed` deployment to `confirmed` as soon as the certificate is listed, and a `pending` one to `failed` when its job has finally failed and the certificate is not listed. " +
					"Job success alone never confirms a deployment, because some orchestrators report success for an entry they do not keep.",
			},
			"last_job_id": {
				Type:     types.StringType,
				Computed: true,
				Description: "The ID (GUID) of the last deployment job submitted to Command for this deployment (or, if Command rejected the request because a job for the same store, certificate and alias was already pending, that job). " +
					"Use it to find the job in the Orchestrator Jobs page of Command. A refresh never sets it: for a deployment that adopted a certificate that was already in the store, and for one created by an earlier provider version, it stays unset until a create or update submits a deployment job.",
			},
			"last_job_history_id": {
				Type:     types.Int64Type,
				Computed: true,
				Description: "The job history record ID that a refresh measures store inventory freshness against: the record of the deployment job, set once the job has completed (it succeeded or finally failed). " +
					"It is not set while the job is queued, running or being retried, for example after `max_inventory_wait = 0` or a wait that ended first; the next refresh that finds the job completed sets it. " +
					"A certificate that is not listed for its store is reported as removed only if a successful inventory job of the store with a newer record ID also lacks it. " +
					"For a deployment created by an earlier provider version, and for one that adopted a certificate that was already in the store (no job was submitted), it is set by the first refresh that finds the certificate in the store, to the newest successful inventory job of the store; it stays unset while the store has no successful inventory job or its job history cannot be read, and the next refresh that finds the certificate tries again.",
			},
		},
		Description: "Used to schedule a certificate deployment(" +
			"/management) job on Keyfactor Command using the `/CertificateStores/Certificates/Add` API to deploy certificates to" +
			" `keyfactor_certificate_store` resources, and `/CertificateStores/Certificates/Remove` to remove them. " +
			"*NOTE:* The jobs are run asynchronously, and depend on orchestrator agent check in schedules. The provider waits for the store to show the change (the status of the job in Command only decides what the store cannot), for at most `deployment_timeout` (default " + defaultDeploymentTimeoutString + "); this is a bounded wait, no longer an indefinite one. A set `max_inventory_wait` takes the place of `deployment_timeout` as the bound, and `max_inventory_wait = 0` skips the wait (with a warning). " +
			"*NOTE:* `lifecycle { create_before_destroy = true }` is not supported for any replacement that keeps the same certificate and " +
			"alias in the same store (for example a change to `include_private_key`, `redeploy` or `key_password`): creating the replacement " +
			"adopts the existing store entry, and the old instance's delete then removes that entry, leaving the store without the certificate. " +
			"Use the default replacement order (destroy, then create) for this resource. " +
			"*NOTE:* `terraform apply -replace` (or `terraform taint`) on a deployment whose state has `skip_removal = true` and " +
			"`include_private_key = false` is not supported: Terraform plans it without consulting the provider, the delete step does " +
			"not remove the existing store entry, and the replacement's create step then refuses that entry because it may contain the " +
			"private key. Set `skip_removal = false` and apply it first. Replacements the provider can see in the plan (a change to " +
			"`certificate_id` (unless applied in place, see `overwrite`), `certificate_store_id`, `certificate_alias`, `key_password`, `redeploy` or `include_private_key`) are " +
			"rejected at plan time in that situation. " +
			"*NOTE:* The provider follows the Command job that deploys the certificate (`last_job_id`) and reports `deployment_status`: " +
			"`confirmed`, `pending` or `failed`. Only the store contents confirm a deployment (the certificate's locations or the store inventory), never the job result alone. " +
			"*NOTE:* If the certificate is removed from the store outside Terraform, a refresh removes the deployment from state " +
			"(with a warning) and the next apply redeploys it. A removal is reported only on evidence: a successful inventory job of the store that ran after the " +
			"deployment job (a newer job history record, `last_job_history_id`) and does not list the certificate. Until then the deployment is kept with a warning, " +
			"for example because the job is still pending or the orchestrator has not inventoried the store yet. " +
			"A removal is also only reported for a deployment that inventory has confirmed (see `inventory_confirmed`): until the certificate has been seen in the store once (for example after `max_inventory_wait = 0`, a wait that timed out, or a job that failed), the deployment is kept with a warning and is never redeployed by this detection. " +
			"If a store is never inventoried, use `terraform apply -replace` to redeploy. " +
			"*NOTE:* Upgrading from earlier versions: a deployment created before job tracking has no recorded job. The first refresh after the upgrade uses the store's newest successful inventory job as the baseline " +
			"(see `last_job_history_id`): a certificate that is not listed for its store is reported as removed only if the store has a successful inventory job on record and its inventory lacks the certificate, " +
			"otherwise the deployment is kept with a warning. A deployment created before `inventory_confirmed` existed has no confirmation: the first refresh that finds the certificate in the store records it, together with the baseline, and until then a certificate that is not listed is kept with a warning, not reported as removed. " +
			"That refresh sets `deployment_status` to `confirmed`, `inventory_confirmed` to `true` and `last_job_history_id` to the store's newest successful inventory job " +
			"(it stays unset if the store has none or its job history cannot be read, and the next refresh that finds the certificate tries again), without a plan change; " +
			"a refresh that does not find the certificate leaves them unchanged. `last_job_id` is never set by a refresh: it stays unset until the next create or update submits a deployment job.",
		MarkdownDescription: "\nUsed to schedule a certificate deployment(/management) job on Keyfactor Command using the `/CertificateStores/Certificates/Add`\n" +
			"API to deploy certificates to `keyfactor_certificate_store` resources, and `/CertificateStores/Certificates/Remove` to remove them.\n\n" +
			"!> **Warning:** Orchestrator agent jobs are run asynchronously outside of Terraform, and depend on orchestrator agent check in schedules. A `keyfactor_certificate_deployment` waits for the destination certificate store to show the deployed certificate (its locations or the store inventory; the status of the deployment job in Command only decides what the store cannot), for at most `deployment_timeout` (default `" + defaultDeploymentTimeoutString + "`). If the wait expires on create or update, the deployment is recorded in state with `deployment_status = \"pending\"` and a warning that it is not yet confirmed; on destroy it fails and keeps the deployment in state. A set `max_inventory_wait` takes the place of `deployment_timeout` as the bound, and `max_inventory_wait = 0` skips the wait (with a warning); an expired `max_inventory_wait` on destroy is a warning, not a failure.\n\n" +
			"~> **Behavior change:** deployment waits are now bounded. Earlier provider versions waited indefinitely for the store inventory to confirm a deployment; they now give up after `deployment_timeout` (default `" + defaultDeploymentTimeoutString + "`). Set a longer `deployment_timeout` if your orchestrators check in slowly.\n\n" +
			"~> **Note:** `lifecycle { create_before_destroy = true }` is not supported for any replacement that keeps the same certificate and alias in the same store (for example a change to `include_private_key`, `redeploy` or `key_password`). Creating the replacement adopts the existing store entry, and the old instance's delete then removes that entry, leaving the store without the certificate. Use the default replacement order (destroy, then create) for this resource.\n\n" +
			"~> **Note:** `terraform apply -replace` (or `terraform taint`) on a deployment whose state has `skip_removal = true` and `include_private_key = false` is not supported: Terraform plans it without consulting the provider, the delete step does not remove the existing store entry, and the replacement's create step then refuses that entry because it may contain the private key. Set `skip_removal = false` and apply it first. Replacements the provider can see in the plan (a change to `certificate_id` (unless applied in place, see `overwrite`), `certificate_store_id`, `certificate_alias`, `key_password`, `redeploy` or `include_private_key`) are rejected at plan time in that situation.\n\n" +
			"~> **Note:** The provider follows the Command job that deploys the certificate (`last_job_id`) and reports `deployment_status`: `confirmed`, `pending` or `failed`. Only the store contents confirm a deployment (the certificate's locations or the store inventory), never the job result alone, because some orchestrators report success for an entry they do not keep. A job that failed but that Command will retry stays `pending`; only a job that failed for good is `failed` (an error instead, with `fail_on_job_failure = true`, when create or update sees the failure while following the job; a job that fails after the wait was skipped or ended is never an error).\n\n" +
			"~> **Note:** If the certificate is removed from the store outside Terraform, a refresh removes the deployment from state (with a warning) and the next apply redeploys it. A removal is reported only on evidence: a successful inventory job of the store that ran after the deployment job (a newer job history record, `last_job_history_id`) and does not list the certificate. Until then the deployment is kept with a warning, for example because the job is still pending or the orchestrator has not inventoried the store yet. A removal is also only reported for a deployment that inventory has confirmed (see `inventory_confirmed`): until the certificate has been seen in the store once (for example after `max_inventory_wait = 0`, a wait that timed out, or a job that failed), the deployment is kept with a warning and is never redeployed by this detection. If a store is never inventoried, use `terraform apply -replace` to redeploy.\n\n" +
			"~> **Upgrading from earlier versions:** a deployment created before job tracking has no recorded job. The first refresh after the upgrade uses the store's newest successful inventory job as the baseline (see `last_job_history_id`): a certificate that is not listed for its store is reported as removed only if the store has a successful inventory job on record and its inventory lacks the certificate, otherwise the deployment is kept with a warning. A deployment created before `inventory_confirmed` existed has no confirmation: the first refresh that finds the certificate in the store records it, together with the baseline, and until then a certificate that is not listed is kept with a warning, not reported as removed. That refresh sets `deployment_status` to `confirmed`, `inventory_confirmed` to `true` and `last_job_history_id` to the store's newest successful inventory job (it stays unset if the store has none or its job history cannot be read, and the next refresh that finds the certificate tries again), without a plan change; a refresh that does not find the certificate leaves them unchanged. `last_job_id` is never set by a refresh: it stays unset until the next create or update submits a deployment job.\n",
	}, nil
}

func (r resourceCommandCertificateDeploymentType) NewResource(_ context.Context, p tfsdk.Provider) (
	tfsdk.Resource,
	diag.Diagnostics,
) {
	return resourceCommandCertificateDeployment{
		p: *(p.(*provider)),
	}, nil
}

type resourceCommandCertificateDeployment struct {
	p provider
	// policy overrides the poll backoff of the waits; nil (always, in the provider) means
	// deploymentWaitPolicy(). Tests set a fast one so a wait takes polls, not seconds.
	policy *waitPolicy
}

func (r resourceCommandCertificateDeployment) Create(
	ctx context.Context, request tfsdk.CreateResourceRequest,
	response *tfsdk.CreateResourceResponse,
) {
	if !r.p.configured {
		response.Diagnostics.AddError(
			"Provider not configured",
			"The provider hasn't been configured before apply, likely because it depends on an unknown value from another resource. This leads to weird stuff happening, so we'd prefer if you didn't do that. Thanks!",
		)
		return
	}

	// Retrieve values from plan
	var plan CommandCertificateDeployment
	diags := request.Plan.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Generate API request body from plan

	kfClient := r.p.client

	certificateId := plan.CertificateId.Value
	certificateIdInt := int(certificateId)
	storeId := plan.StoreId.Value
	certificateAlias := plan.CertificateAlias.Value
	//keyPassword := plan.KeyPassword.Value

	overwrite := plan.Overwrite.Value
	forceRedploy := plan.Redeploy.Value

	jobParams, jpDiags := jobParametersFromPlan(ctx, plan.JobParameters)
	response.Diagnostics.Append(jpDiags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Resolve the wait bound before anything is submitted: an unusable value must not leave a job
	// running in Command with no state. (The attribute validator rejects it at plan time too.)
	wait, timeoutErr := resolveDeploymentWait(plan.DeploymentTimeout, plan.MaxInventoryWait)
	if timeoutErr != nil {
		response.Diagnostics.AddAttributeError(path.Root("deployment_timeout"), "Invalid deployment_timeout", timeoutErr.Error())
		return
	}

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	//ctx = tflog.SetField(ctx, "key_password", keyPassword)
	ctx = tflog.SetField(ctx, "overwrite", overwrite)
	ctx = tflog.SetField(ctx, "redeploy", forceRedploy)
	ctx = tflog.SetField(ctx, "deployment_wait", wait.String())
	tflog.Info(ctx, "Create called on certificate deployment resource")

	//Read cert from Keyfactor Command
	args := &api.GetCertificateContextArgs{
		IncludeLocations: boolToPointer(true),
		Id:               certificateIdInt,
	}
	certificateData, err := kfClient.GetCertificateContext(args)
	if err != nil {
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unknown error during read status of deployment of certificate '%v' to store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+err.Error(),
		)
		// certificateData is nil: nothing below can be decided without it.
		return
	}

	// Initial check to see if the cert is already deployed. This is a single inventory read,
	// not the job wait: an inventory READ error must not be mistaken for "not deployed",
	// otherwise we would submit a deployment job (possibly a duplicate or an overwrite) while
	// Command is unreachable.
	presence, presenceErr := deploymentInventoryPresence(kfClient, storeId, certificateAlias, certificateData)
	if presenceErr != nil {
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unable to read the inventory of store '%s' to check whether certificate '%v'%s is already deployed; "+
					"no deployment job was submitted: ",
				storeId,
				certificateId,
				aliasParenthetical(certificateAlias),
			)+presenceErr.Error(),
		)
		return
	}
	alreadyDeployed := presence.CertificatePresent
	if alreadyDeployed && !includePrivateKeyOrDefault(plan.IncludePrivateKey) {
		// The certificate is already in the store and we cannot verify that the existing entry
		// has no private key. An in-place overwrite does not reliably strip it (e.g. K8S secrets
		// keep tls.key), so fail loudly instead of reporting a false success.
		summary, detail := existingEntryPrivateKeyDiagnostic(certificateId, storeId, certificateAlias)
		response.Diagnostics.AddError(summary, detail)
		return
	}
	if presence.AliasOccupied && !includePrivateKeyOrDefault(plan.IncludePrivateKey) {
		// The target alias is held by a different certificate. Deploying would overwrite that entry
		// without a private key, and what is left of its old key material depends on the store type
		// (lab evidence only covers K8S store types), so refuse rather than overwrite silently.
		summary, detail := occupiedAliasPrivateKeyDiagnostic(certificateId, storeId, certificateAlias)
		response.Diagnostics.AddError(summary, detail)
		return
	}

	tracking := deploymentTracking{}
	if alreadyDeployed {
		// The certificate is already in the store: adopt it. No job is involved, so none is recorded.
		response.Diagnostics.AddWarning(
			"Duplicate deployment.",
			fmt.Sprintf("Certificate '%v' is already deployed to %s", certificateId, deploymentTargetLabel(storeId, certificateAlias)),
		)
		tracking.Status = deploymentStatusConfirmed
	} else {
		var ok bool
		// The inventory read above found no entry; the Locations already fetched say whether Command still lists the
		// certificate there (see submitAndAwaitDeployment).
		presentBefore := certificateLocatedInStore(certificateData, storeId, certificateAlias)
		tracking, ok = r.submitAndAwaitDeployment(ctx, &plan, jobParams, wait, true, presentBefore, &response.Diagnostics)
		if !ok {
			return
		}
	}

	// Set state. The wait may have ended because ctx was cancelled (Terraform was interrupted); the state
	// write must still happen, so it does not use the cancelled ctx.
	diags = response.State.Set(context.WithoutCancel(ctx), deploymentResultFromPlan(plan, tracking, tracking.Status == deploymentStatusConfirmed))
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}

// submitAndAwaitDeployment submits the add job for plan, follows it, and applies the outcome policy shared
// by Create and Update (one implementation, so the two cannot diverge). The store is read first on every poll
// of the wait and decides when it can; the job's status and the timeout are only the fallback (see
// storeJobWait.poll):
//
//   - the store shows the certificate: deployment_status "confirmed", even if the job is still listed as
//     queued or is recorded as failed. When the certificate was already listed at the alias before the job was
//     submitted (presentBefore: the Locations showed it although the inventory read did not), the store alone
//     proves nothing about this job and is accepted only once the job has succeeded or an inventory ran after
//     the submission;
//   - the wait expired (timeout or interrupt), or the job succeeded but a later store inventory still lacks
//     the certificate: a WARNING and "pending" (the job id is in the warning and in state);
//   - the job finally failed and the store does not show the certificate: a WARNING and "failed", or, with
//     fail_on_job_failure, an ERROR;
//   - any other error (a failed read, a rejected submit): an ERROR;
//   - max_inventory_wait = 0 (wait.Skip): the job is submitted and not followed; a WARNING and "pending".
//
// It returns the tracking to record, and false when the operation must fail with an error diagnostic (the
// caller then writes no state: Create records nothing, Update keeps the prior state).
func (r resourceCommandCertificateDeployment) submitAndAwaitDeployment(
	ctx context.Context,
	plan *CommandCertificateDeployment,
	jobParams map[string]string,
	wait deploymentWait,
	creating bool,
	presentBefore bool,
	diags *diag.Diagnostics,
) (deploymentTracking, bool) {
	LogFunctionEntry(ctx, "submitAndAwaitDeployment")
	defer LogFunctionExit(ctx, "submitAndAwaitDeployment")

	kfClient := r.p.client
	certificateId := plan.CertificateId.Value
	storeId := plan.StoreId.Value
	certificateAlias := plan.CertificateAlias.Value

	// The store's name in the job lists. Read before submitting, so a store that cannot be read stops the
	// operation before any job exists.
	store, storeErr := getStoreIdentity(kfClient, storeId)
	if storeErr != nil {
		diags.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unable to read store '%s' before deploying certificate '%v'%s; no deployment job was submitted: ",
				storeId, certificateId, aliasParenthetical(certificateAlias),
			)+storeErr.Error(),
		)
		return deploymentTracking{}, false
	}

	// What the store showed before the submission, so the wait can tell what the job produced from what was there.
	before := snapshotBeforeSubmit(ctx, kfClient, store, true, presentBefore)

	job, addErr := addCertificateToStore(ctx, kfClient, store, jobParams, plan)
	if addErr != nil {
		diags.AddError(
			"Certificate deployment error",
			fmt.Sprintf(
				"Unknown error during deploy of certificate '%v'%s to store '%s': ",
				certificateId, aliasParenthetical(certificateAlias), storeId,
			)+addErr.Error(),
		)
		return deploymentTracking{}, false
	}
	if job.Warning != "" {
		diags.AddWarning("Deployment job already pending.", job.Warning)
	}

	if wait.Skip {
		// max_inventory_wait = 0: fire-and-forget. The job is recorded (so it can be found in Command and a
		// later refresh can follow it) but nothing is waited for or verified, so the deployment is pending and
		// not inventory-confirmed.
		diags.AddWarning(
			"Deployment verification skipped.",
			fmt.Sprintf(
				"Certificate %d was submitted for deployment to store %s (job '%s') but verification was skipped (max_inventory_wait = 0). "+
					"The deployment is recorded with deployment_status = \"pending\" and is confirmed by a later refresh once the certificate is listed for the store.",
				certificateId, deploymentTargetLabel(storeId, certificateAlias), job.ID,
			),
		)
		return deploymentTracking{Status: deploymentStatusPending, JobID: job.ID}, true
	}

	w := &storeJobWait{
		conn:  kfClient,
		jobID: job.ID,
		store: store,
		effective: func(ctx context.Context) (bool, error) {
			return deploymentEffectiveInStore(ctx, kfClient, storeId, certificateAlias, int(certificateId))
		},
		before: before,
	}
	waitErr := w.run(
		ctx, wait.Timeout, r.pollPolicy(),
		fmt.Sprintf("certificate %s not found in Keyfactor store %v", certificateAlias, storeId),
	)
	switch {
	case waitErr == nil && w.Outcome == storeJobEffective:
		// The store confirmed it, possibly before the job was seen to finish: read the job once more so its history
		// row is recorded when it has completed (and never when it has not, see storeJobWait.tracking).
		w.observeAfterConfirm(ctx)
		return w.tracking(deploymentStatusConfirmed), true
	case waitErr == nil && w.Outcome == storeJobFailed:
		if failOnJobFailure(plan.FailOnJobFailure) {
			summary, detail := deploymentJobFailedError(certificateId, storeId, certificateAlias, w.jobID, w.Row, creating)
			diags.AddError(summary, detail)
			return deploymentTracking{}, false
		}
		summary, detail := deploymentJobFailedWarning(certificateId, storeId, certificateAlias, w.jobID, w.Row)
		diags.AddWarning(summary, detail)
		return w.tracking(deploymentStatusFailed), true
	case waitErr == nil && w.Outcome == storeJobNoEffect:
		summary, detail := deploymentNoEffectWarning(certificateId, storeId, certificateAlias, w.jobID)
		diags.AddWarning(summary, detail)
		return w.tracking(deploymentStatusPending), true
	case isDeploymentWaitExpired(waitErr):
		// The job was submitted; only the confirmation is missing. Record the deployment so it is not
		// orphaned, and leave confirmation to a later refresh.
		summary, detail := deploymentPendingWarning(wait.Source, certificateId, storeId, certificateAlias, wait.Timeout, waitErr, w)
		diags.AddWarning(summary, detail)
		return w.tracking(deploymentStatusPending), true
	default:
		diags.AddError(
			"Deployment validation error.",
			fmt.Sprintf(
				"Unknown error during validation of deploy of certificate '%v' to store %s: ",
				certificateId, deploymentTargetLabel(storeId, certificateAlias),
			)+waitErr.Error(),
		)
		return deploymentTracking{}, false
	}
}

// waitPolicy is the poll backoff of the resource's waits: the production policy unless a test set one.
func (r resourceCommandCertificateDeployment) pollPolicy() waitPolicy {
	if r.policy != nil {
		return *r.policy
	}
	return deploymentWaitPolicy()
}

func (r resourceCommandCertificateDeployment) Read(
	ctx context.Context,
	request tfsdk.ReadResourceRequest,
	response *tfsdk.ReadResourceResponse,
) {
	var state CommandCertificateDeployment
	diags := request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	kfClient := r.p.client

	certificateId := state.CertificateId.Value
	certificateIdInt := int(certificateId)
	storeId := state.StoreId.Value
	//storeIdInt := int(storeId)
	certificateAlias := state.CertificateAlias.Value
	//keyPassword := state.KeyPassword.Value
	//hid := fmt.Sprintf("%s-%s-%s", certificateId, storeId, certificateAlias)

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	tflog.Info(ctx, "Read called on certificate deployment resource")

	// Get certificate context
	args := &api.GetCertificateContextArgs{
		IncludeLocations: boolToPointer(true),
		Id:               certificateIdInt,
	}
	certificateData, err := kfClient.GetCertificateContext(args)
	if err != nil {
		// A certificate that no longer exists in Command cannot be deployed or tracked: drop the
		// deployment from state so the next plan shows it as missing (Create will then fail loudly
		// on the missing certificate rather than the resource silently vanishing), exactly as Delete
		// treats a confirmed-gone object. Only Command's own answer confirms it (see
		// deploymentCertificateConfirmedGone): a proxy's 404 page, an OAuth token endpoint's 404 (which
		// would drop every deployment at once), a transport error whose URL holds certificate id 404, an
		// agent-shaped "does not exist" and any other failure (network, auth, 5xx) say nothing about
		// whether the deployment still exists, so they are reported as errors and the prior state is
		// left untouched.
		if deploymentCertificateConfirmedGone(ctx, kfClient, args, err) {
			response.Diagnostics.AddWarning(
				"Certificate deployment not found.",
				fmt.Sprintf(
					"Certificate '%d' deployed to store %s was not found in Keyfactor Command, removing from state: ",
					certificateId,
					deploymentTargetLabel(storeId, certificateAlias),
				)+err.Error(),
			)
			response.State.RemoveResource(ctx)
			return
		}
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unknown error during read status of deployment of certificate '%d' to store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+err.Error(),
		)
		// certificateData is nil: nothing below can be decided without it.
		return
	}
	for _, location := range certificateData.Locations {
		tflog.Debug(ctx, fmt.Sprintf("Certificate %v stored in location: %v", certificateIdInt, location))
	}

	// Drift: the certificate exists in Command but is no longer in this store/alias (removed out of
	// band). Drop the deployment from state so the plan shows a create and the next apply redeploys, but
	// only on evidence (see evaluateDeploymentOnRead); otherwise keep it and refresh deployment_status.
	// The evidence has two parts: inventory freshness (a successful inventory job of the store newer than the
	// deployment lacks the certificate) and inventory_confirmed (the certificate was listed for the store at
	// least once for this deployment; for one that never was, for example with max_inventory_wait = 0 or a
	// wait that timed out, absence only means the job or its inventory has not happened yet).
	verdict, goneErr := evaluateDeploymentOnRead(ctx, kfClient, storeId, certificateAlias, certificateData, trackingFromModel(state), deploymentInventoryConfirmed(state))
	gone := verdict.Removed
	if errors.Is(goneErr, errCertificateStoreNotFound) {
		// The store itself is gone (deleted out of band): the deployment's fate cannot be decided and
		// the store cannot be redeployed to, so fail loudly, keep the prior state, and say how to recover.
		summary, detail := storeNotFoundDiagnostic(certificateId, storeId, certificateAlias)
		response.Diagnostics.AddError(
			summary,
			detail+" Command responded: "+strings.TrimPrefix(goneErr.Error(), errCertificateStoreNotFound.Error()+": "),
		)
		return
	}
	if goneErr != nil {
		// Transient or unexplained failure: say nothing about the deployment, keep the prior state.
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unable to determine whether certificate '%d' is still deployed to store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+goneErr.Error(),
		)
		return
	}
	if gone {
		response.Diagnostics.AddWarning(
			"Certificate deployment not found in store.",
			removedFromStoreWarningDetail(certificateId, storeId, certificateAlias),
		)
		response.State.RemoveResource(ctx)
		return
	}

	if verdict.Warning != "" {
		response.Diagnostics.AddWarning("Deployment not confirmed in store.", verdict.Warning)
	}

	// Set state. The only server-refreshed fields are the job-tracking attributes (deployment_status and
	// the recorded job rows); everything else (the certificate/store/alias identity and the write-only
	// knobs) is sourced from state and written back as-is.
	if verdict.Present && !deploymentInventoryConfirmed(state) {
		tflog.Info(ctx, fmt.Sprintf(
			"Certificate %d is now shown in store %s: marking the deployment inventory_confirmed",
			certificateId, storeId))
		state.InventoryConfirmed = types.Bool{Value: true}
	}
	verdict.Tracking.apply(&state)
	diags = response.State.Set(ctx, state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}

// deploymentResultFromPlan is the state written after Create and Update: the plan, with the hashed id
// recomputed from the deployment's identity (certificate, store, alias), and the job-tracking attributes
// (computed, so unknown in the plan) set from tracking. inventoryConfirmed is inventory_confirmed: whether the
// store has shown the certificate for this deployment (see Create, Update and Read).
func deploymentResultFromPlan(plan CommandCertificateDeployment, tracking deploymentTracking, inventoryConfirmed bool) CommandCertificateDeployment {
	hid := fmt.Sprintf("%v-%s-%s", plan.CertificateId.Value, plan.StoreId.Value, plan.CertificateAlias.Value)
	result := CommandCertificateDeployment{
		ID:                types.String{Value: fmt.Sprintf("%x", sha256.Sum256([]byte(hid)))},
		CertificateId:     plan.CertificateId,
		StoreId:           plan.StoreId,
		CertificateAlias:  plan.CertificateAlias,
		KeyPassword:       plan.KeyPassword,
		JobParameters:     plan.JobParameters,
		Redeploy:          plan.Redeploy,
		Overwrite:         plan.Overwrite,
		SkipRemoval:       plan.SkipRemoval,
		IncludePrivateKey: plan.IncludePrivateKey,
		DeploymentTimeout: plan.DeploymentTimeout,
		MaxInventoryWait:  plan.MaxInventoryWait,
		FailOnJobFailure:  plan.FailOnJobFailure,
		// computed (unknown in the plan): always a known value after apply.
		InventoryConfirmed: types.Bool{Value: inventoryConfirmed},
	}
	tracking.apply(&result)
	return result
}

// deploymentUpdateAffectsStore reports whether an Update from state to plan changes anything that is
// sent to Command in the add job or that decides where it goes. Update submits a job (and waits)
// only then; otherwise it just persists the plan.
//
// Attributes that do NOT affect the store, and why:
//   - deployment_timeout, max_inventory_wait, fail_on_job_failure: only steer the provider's own wait and outcome policy; never sent to Command.
//   - skip_removal: only read by Delete.
//   - redeploy: not sent in the add job and not read by Create or Update; it matters only through
//     its RequiresReplace modifier (a change to true replaces the resource, so it never reaches
//     Update as a real change), and going true to false/null has no effect on Command.
//   - id: computed from certificate_id, certificate_store_id and certificate_alias.
//
// Attributes compared (any difference means the store may be affected): certificate_id,
// certificate_store_id, certificate_alias, key_password, include_private_key, overwrite and
// job_parameters. Most of these force replacement and so cannot normally reach Update changed;
// they are compared anyway so a future schema change cannot silently skip a needed job.
func deploymentUpdateAffectsStore(plan, state CommandCertificateDeployment) bool {
	return !plan.CertificateId.Equal(state.CertificateId) ||
		!plan.StoreId.Equal(state.StoreId) ||
		!plan.CertificateAlias.Equal(state.CertificateAlias) ||
		!plan.KeyPassword.Equal(state.KeyPassword) ||
		!plan.IncludePrivateKey.Equal(state.IncludePrivateKey) ||
		!plan.Overwrite.Equal(state.Overwrite) ||
		!plan.JobParameters.Equal(state.JobParameters)
}

func (r resourceCommandCertificateDeployment) Update(
	ctx context.Context,
	request tfsdk.UpdateResourceRequest,
	response *tfsdk.UpdateResourceResponse,
) {
	// Retrieve values from plan
	var plan CommandCertificateDeployment
	diags := request.Plan.Get(ctx, &plan)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Get current state
	var state CommandCertificateDeployment
	diags = request.State.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Generate API request body from plan

	kfClient := r.p.client

	certificateId := plan.CertificateId.Value
	certificateIdInt := int(certificateId)
	storeId := plan.StoreId.Value
	certificateAlias := plan.CertificateAlias.Value
	//keyPassword := plan.KeyPassword.Value

	overwrite := plan.Overwrite.Value
	forceRedploy := plan.Redeploy.Value

	jobParams, jpDiags := jobParametersFromPlan(ctx, plan.JobParameters)
	response.Diagnostics.Append(jpDiags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Resolve the wait bound before anything is submitted (see Create).
	wait, timeoutErr := resolveDeploymentWait(plan.DeploymentTimeout, plan.MaxInventoryWait)
	if timeoutErr != nil {
		response.Diagnostics.AddAttributeError(path.Root("deployment_timeout"), "Invalid deployment_timeout", timeoutErr.Error())
		return
	}

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	//ctx = tflog.SetField(ctx, "key_password", keyPassword)
	ctx = tflog.SetField(ctx, "overwrite", overwrite)
	ctx = tflog.SetField(ctx, "redeploy", forceRedploy)
	ctx = tflog.SetField(ctx, "deployment_wait", wait.String())
	tflog.Info(ctx, "Update called on certificate deployment resource")
	if !state.CertificateId.Equal(plan.CertificateId) {
		tflog.Info(ctx, fmt.Sprintf(
			"certificate_id changed from %d to %d: deploying the new certificate over the existing entry with overwrite; "+
				"nothing is removed first",
			state.CertificateId.Value, certificateId,
		))
	}

	// Nothing that was sent to Command (or that decides where it goes) changed: persist the new
	// client-side settings only. In particular a deployment whose Create timed out is not confirmed yet,
	// and "not listed" there means "not inventoried yet", so re-adding would submit a duplicate job.
	if !deploymentUpdateAffectsStore(plan, state) {
		tflog.Info(ctx, "Only client-side settings changed (deployment_timeout, max_inventory_wait, fail_on_job_failure, skip_removal, redeploy); no job submitted and no wait")
		// The job-tracking attributes and inventory_confirmed are computed (unknown in the plan): carry them over
		// from state.
		diags = response.State.Set(context.WithoutCancel(ctx), deploymentResultFromPlan(plan, trackingFromModel(state), deploymentInventoryConfirmed(state)))
		response.Diagnostics.Append(diags...)
		return
	}

	//Read cert from Keyfactor Command
	args := &api.GetCertificateContextArgs{
		IncludeLocations: boolToPointer(true),
		Id:               certificateIdInt,
	}
	certificateData, err := kfClient.GetCertificateContext(args)
	if err != nil {
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unknown error during read status of deployment of certificate '%d' to store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+err.Error(),
		)
		// certificateData is nil: nothing below can be decided without it.
		return
	}

	// Initial presence check: a single inventory read. A read error is NOT "not deployed" (see Create).
	alreadyDeployed, presenceErr := deploymentPresentInInventory(ctx, kfClient, storeId, certificateAlias, certificateData)
	if presenceErr != nil {
		response.Diagnostics.AddError(
			"Deployment read error.",
			fmt.Sprintf(
				"Unable to read the inventory of store '%s' to check whether certificate '%d'%s is already deployed; "+
					"no deployment job was submitted: ",
				storeId,
				certificateId,
				aliasParenthetical(certificateAlias),
			)+presenceErr.Error(),
		)
		return
	}

	// include_private_key changes never reach Update with a real change: they force replacement
	// (see ModifyPlan). Update only re-adds a missing entry. (That also holds for a deployment that is
	// not inventory_confirmed yet: re-adding is how a failed or lost job is retried by editing the
	// deployment, so it is not suppressed.) A change of certificate_id with overwrite = true that is
	// applied in place (see deploymentOverwriteOnCertIDChange) deploys the new certificate over the
	// existing entry here; inventory_confirmed then says whether the new certificate was seen in the store.
	//
	// A job that is still pending for this entry (a deployment whose Create did not confirm) is not
	// "deployed", so a change that affects the store submits a job here, and Command answers it with
	// 0xA011000D; submitAndAwaitDeployment then waits on the pending job instead of duplicating it.
	tracking := trackingFromModel(state)
	if alreadyDeployed {
		tracking.Status = deploymentStatusConfirmed
	} else {
		var ok bool
		presentBefore := certificateLocatedInStore(certificateData, storeId, certificateAlias)
		tracking, ok = r.submitAndAwaitDeployment(ctx, &plan, jobParams, wait, false, presentBefore, &response.Diagnostics)
		if !ok {
			// The prior state is kept: nothing is written.
			return
		}
	}

	// ctx may have been cancelled during the wait (see Create); the state write must still happen.
	diags = response.State.Set(context.WithoutCancel(ctx), deploymentResultFromPlan(plan, tracking, tracking.Status == deploymentStatusConfirmed))
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}

func (r resourceCommandCertificateDeployment) Delete(
	ctx context.Context,
	request tfsdk.DeleteResourceRequest,
	response *tfsdk.DeleteResourceResponse,
) {
	var state CommandCertificateDeployment
	diags := request.State.Get(ctx, &state)

	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	// Vars and logging contexts
	kfClient := r.p.client

	certificateId := state.CertificateId.Value
	//certificateIdInt := int(certificateId)
	storeId := state.StoreId.Value
	//storeIdInt := int(storeId)
	certificateAlias := state.CertificateAlias.Value
	//keyPassword := state.KeyPassword.Value
	//hid := fmt.Sprintf("%s-%s-%s", certificateId, storeId, certificateAlias)

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)

	// skip_removal = true: the certificate stays in the store and the deployment only leaves state, so nothing
	// is read from Command. This comes before every lookup below (the alias lookup's inventory and certificate
	// reads, the store read, the inventory read before the removal): a failure of any of them would otherwise fail
	// a destroy that needs none of them.
	if !state.SkipRemoval.Null && state.SkipRemoval.Value {
		ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
		tflog.Info(ctx, "Delete called on certificate deployment resource")
		tflog.Info(ctx, "Skipping removal of certificate from store 'skip_removal' set to `true`.")
		response.State.RemoveResource(ctx)
		return
	}

	// inventoryRead, listedBefore: the inventory was read before the removal and did (not) list the certificate. The
	// alias lookup below is such a read; the wait reuses it instead of reading the inventory again.
	inventoryRead, listedBefore := false, false
	if certificateAlias == "" {
		// Look up the actual alias from the store inventory : the alias is the Name field in the inventory entry.
		// This handles store types (e.g. K8S TLS Secret) where the alias is not the thumbprint.
		inv, invErr := kfClient.GetCertStoreInventory(storeId)
		if invErr == nil && inv != nil {
			certIdInt := int(certificateId)
			for _, item := range *inv {
				for _, cert := range item.Certificates {
					if cert.Id == certIdInt {
						certificateAlias = item.Name
						break
					}
				}
				if certificateAlias != "" {
					break
				}
			}
		}
		if invErr == nil {
			inventoryRead, listedBefore = true, certificateAlias != ""
		}
		if certificateAlias == "" {
			// Final fallback: use thumbprint
			lookupArgs := &api.GetCertificateContextArgs{Id: int(certificateId)}
			lookupCertResp, lkErr := kfClient.GetCertificateContext(lookupArgs)
			if lkErr != nil {
				if deploymentCertificateConfirmedGone(ctx, kfClient, lookupArgs, lkErr) {
					// Command confirms the certificate no longer exists, so there is no entry to name in a removal.
					response.Diagnostics.AddWarning(
						"Certificate removal error.",
						fmt.Sprintf(
							"Certificate '%d' no longer exists in Keyfactor Command, so its entry in store '%s' cannot be "+
								"identified; no removal job was submitted and the deployment has been removed from state. "+
								"Command responded: ",
							certificateId, storeId,
						)+lkErr.Error(),
					)
					response.State.RemoveResource(ctx)
					return
				}
				// Any other failure (a 5xx, a timeout, an authentication or proxy error) says nothing about the
				// certificate, which may still be in the store: keep the deployment, as a failed removal does below.
				response.Diagnostics.AddError(
					"Certificate removal error.",
					fmt.Sprintf(
						"Unable to look up certificate '%d' in Keyfactor Command to find its entry in store '%s'. No removal "+
							"job was submitted and the deployment has been kept in state, because the certificate may still "+
							"be in the store. Error: ",
						certificateId, storeId,
					)+lkErr.Error(),
				)
				return
			}
			certificateAlias = lookupCertResp.Thumbprint
		}
	}

	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	tflog.Info(ctx, "Delete called on certificate deployment resource")

	// Remove certificate from store
	var diff []api.CertificateStore
	certStoreRequest := api.CertificateStore{
		CertificateStoreId: storeId,
		Alias:              certificateAlias,
	}
	diff = append(diff, certStoreRequest)

	// Remove resource from state
	//convert int64 to int
	certId := int(certificateId)

	tflog.Info(ctx, "Removing certificate from store.")
	// The store's error is classified here rather than by getStoreIdentity, whose "store not found" also takes a
	// proxy's 404 page and any "not found" text: dropping the deployment on those would leave the certificate (and
	// its key) in the store, untracked.
	store, storeErr := readStoreIdentity(kfClient, storeId)
	switch {
	case storeErr == nil:
	case isStoreConfirmedNotFoundError(storeErr):
		// The store itself is gone (Command answered the store read with its own 404 "no such store"): there is
		// nothing left to remove the certificate from, and Command refuses a removal job for a store it cannot
		// locate. The deployment leaves state with a warning instead of a removal that cannot succeed.
		response.Diagnostics.AddWarning(
			"Certificate store not found.",
			storeGoneOnDeleteWarningDetail(certificateId, storeId, state.CertificateAlias.Value)+
				" Command responded: "+storeErr.Error(),
		)
		response.State.RemoveResource(ctx)
		return
	case isStoreNotFoundError(storeErr):
		// A not-found that is not Command's (a proxy's 404 page, an OAuth token endpoint's 404): it says nothing
		// about the store, and every later request would fail the same way: a removal submitted now would fail
		// too, and its "not found" would read as a gone deployment below. Keep the deployment, with an error, and
		// submit nothing.
		summary, detail := storeNotConfirmedGoneOnDeleteError(certificateId, storeId, state.CertificateAlias.Value, storeErr)
		response.Diagnostics.AddError(summary, detail)
		return
	default:
		// Only the freshness shortcut of the wait needs it; the removal itself does not. A removal that then
		// fails is an error that keeps the deployment.
		tflog.Warn(ctx, "Cannot read the store to follow the removal job: "+storeErr.Error())
	}
	// What the store showed before the removal is submitted. The wait takes the certificate's absence as the
	// removal's effect only when the store listed it here (or an inventory ran after the submission): a store
	// that never listed it shows the same absence whether or not the job did anything. A read that fails
	// counts as "not listed", the cautious reading.
	if !inventoryRead {
		var listErr error
		listedBefore, listErr = undeploymentStillPresent(ctx, kfClient, storeId, certificateAlias, &api.GetCertificateResponse{Id: certId})
		if listErr != nil {
			tflog.Warn(ctx, "Cannot read the store inventory before submitting the removal: "+listErr.Error())
			listedBefore = false
		}
	}
	before := snapshotBeforeSubmit(ctx, kfClient, store, storeErr == nil, !listedBefore)

	// PR3 seam: a still-pending add job recorded in state (state.LastJobID) is to be unscheduled here, before
	// the removal is submitted. Until then Command refuses the removal with 0xA011000D, handled below.
	certificateData, removeJobIDs, err := removeCertificateAliasFromStore(kfClient, &diff, certId)
	removeJobID := ""
	if len(removeJobIDs) > 0 {
		removeJobID = removeJobIDs[0]
	}
	if err != nil && isManagementJobExists(err) {
		// A management job for this store, certificate and alias is already pending or being retried.
		refusal, pendingErr := pendingJobForRemoval(ctx, kfClient, store, state.LastJobID.Value)
		switch {
		case refusal.Blocked:
			summary, detail := deploymentBlockedByPendingJobError(certificateId, storeId, certificateAlias, refusal.JobID)
			response.Diagnostics.AddError(summary, detail)
			return
		case pendingErr != nil:
			response.Diagnostics.AddError(
				"Certificate deployment error",
				fmt.Sprintf(
					"Command refused the removal of certificate '%d' from store %s because a management job is already pending for it, "+
						"and that job could not be identified (%s): ",
					certificateId, deploymentTargetLabel(storeId, certificateAlias), pendingErr.Error(),
				)+err.Error(),
			)
			return
		}
		if refusal.FinishedAddJob != nil {
			// Nothing is pending: the only job Command could mean is the deployment's own add job, which JobHistory
			// shows as completed although Command still lists it. That is not a pending job and does not block the
			// removal, so submit it again, once. If Command refuses it again the listing is Command's to clear, and
			// the error says so rather than calling the job pending.
			tflog.Info(ctx, fmt.Sprintf(
				"Command refused the removal for job '%s', which its job history shows as completed; submitting the removal again", refusal.JobID))
			certificateData, removeJobIDs, err = removeCertificateAliasFromStore(kfClient, &diff, certId)
			removeJobID = ""
			if len(removeJobIDs) > 0 {
				removeJobID = removeJobIDs[0]
			}
			if err != nil && isManagementJobExists(err) {
				summary, detail := deploymentRemovalRefusedByFinishedJobError(certificateId, storeId, certificateAlias, *refusal.FinishedAddJob)
				response.Diagnostics.AddError(summary, detail)
				return
			}
			if err == nil {
				response.Diagnostics.AddWarning(
					"Removal submitted again.",
					fmt.Sprintf("Command first refused the removal of certificate '%d'%s from store '%s' because of the deployment job '%s', which its "+
						"job history shows as completed although Command still lists it in the scheduled jobs. The removal was submitted again and accepted.",
						certificateId, aliasParenthetical(certificateAlias), storeId, refusal.JobID),
				)
			}
		} else {
			// Not our add job: an earlier removal that is still pending. Wait on it instead of submitting another.
			removeJobID, err = refusal.JobID, nil
			response.Diagnostics.AddWarning(
				"Removal job already pending.",
				fmt.Sprintf("A removal job '%s' for certificate '%d'%s in store '%s' was already pending in Command, so no new job was submitted; waiting on it.",
					removeJobID, certificateId, aliasParenthetical(certificateAlias), storeId),
			)
		}
	}
	if err != nil {
		// This call site needs stricter not-found handling than the other
		// two isNotFoundError call sites in this codebase
		// (resource_keyfactor_security_role.go, resource_keyfactor_certificate_store_type.go):
		// those are simple single-resource GETs where "does not exist" is
		// unambiguous -- there is exactly one thing being read, so a
		// not-found error about it is safe to treat as "already gone."
		// Here, removeCertificateAliasFromStore's failure can instead be
		// about the STORE'S BACKING ORCHESTRATOR AGENT being gone (confirmed
		// live-Command message: "Agent with id of '<guid>' does not exist"),
		// which matches isNotFoundError's "does not exist" pattern just as
		// readily as a genuinely-gone deployment/store/alias/certificate
		// would -- but describes a completely different, higher-stakes
		// situation: the certificate is likely still physically deployed on
		// the target, with no agent left to run the removal job. Silently
		// dropping this resource from state in that case would make
		// Terraform believe the cert was cleanly removed when it was not --
		// an orphaned, untracked, still-deployed certificate/key. So an
		// agent-shaped not-found is deliberately NOT treated as safe here,
		// even though it is a "confirmed not found" by isNotFoundError's own
		// (correct, for its other callers) definition.
		//
		// Beyond that, only Command's own answer that the object is gone may drop the deployment without a removal
		// job (see removalTargetConfirmedGone): a proxy's 404 page, "not found" text on another status, an OAuth
		// token endpoint's 404 or a transport error (whose URL may hold certificate id 404) say nothing about it.
		if removalTargetConfirmedGone(ctx, kfClient, err) {
			ctx = tflog.SetField(ctx, "error", err.Error())
			tflog.Info(ctx, "Certificate deployment not found on Keyfactor Command, removing from state")
			response.Diagnostics.AddWarning(
				"Certificate deployment not found.",
				fmt.Sprintf(
					"Certificate deployment '%v' to store %s not found, removing from state.",
					certificateId,
					deploymentTargetLabel(storeId, certificateAlias),
				),
			)
			response.State.RemoveResource(ctx)
			return
		}
		response.Diagnostics.AddError(
			"Certificate deployment error",
			fmt.Sprintf(
				"Unknown error during removal of certificate '%d' from store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+err.Error(),
		)
		return
	}

	// The wait bound comes from state. It was validated at plan time, so a value that does not parse
	// can only come from edited state; destroy must not be blocked by it, so fall back to the default.
	wait, timeoutErr := resolveDeploymentWait(state.DeploymentTimeout, state.MaxInventoryWait)
	if timeoutErr != nil {
		tflog.Warn(ctx, "Ignoring unusable deployment_timeout or max_inventory_wait in state, using the default: "+timeoutErr.Error())
		wait = deploymentWait{Timeout: DefaultDeploymentTimeout, Source: waitSourceDeploymentTimeout}
	}
	if wait.Skip {
		// max_inventory_wait = 0: the removal job is submitted and not followed. The deployment leaves state
		// although the removal is not confirmed, which is what the setting asks for.
		response.Diagnostics.AddWarning(
			"Removal verification skipped.",
			fmt.Sprintf(
				"Certificate %d was submitted for removal from store %s but verification was skipped (max_inventory_wait = 0), so the removal is not confirmed.",
				certificateId, deploymentTargetLabel(storeId, certificateAlias),
			),
		)
		response.State.RemoveResource(ctx)
		return
	}

	// Follow the removal. The store is read first on every poll: the certificate no longer listed confirms the
	// removal, provided the store listed it before the removal was submitted (or an inventory ran after the
	// submission). The job's status and the timeout only decide what the store cannot: a failed job, or one that
	// succeeded while a later inventory still lists the certificate, or a wait that ran out.
	// In every case that does not end with that evidence the deployment is kept (an ERROR, because the
	// framework drops state on any Delete without an error, which could leave a certificate or key in the
	// store untracked). This does not depend on fail_on_job_failure.
	w := &storeJobWait{
		conn:  kfClient,
		jobID: removeJobID,
		store: store,
		effective: func(ctx context.Context) (bool, error) {
			stillPresent, err := undeploymentStillPresent(ctx, kfClient, storeId, certificateAlias, certificateData)
			return !stillPresent, err
		},
		before: before,
	}
	waitErr := w.run(
		ctx, wait.Timeout, r.pollPolicy(),
		fmt.Sprintf(
			"certificate '%s'%s is still in Keyfactor Command store %v",
			certificateData.Thumbprint, aliasParenthetical(certificateAlias), storeId,
		),
	)
	switch {
	case waitErr == nil && w.Outcome == storeJobEffective:
		// Confirmed absent: fall through to the state removal.
	case waitErr == nil && w.Outcome == storeJobFailed:
		summary, detail := deploymentRemovalFailedError(certificateId, storeId, certificateAlias, w.jobID, w.Row)
		response.Diagnostics.AddError(summary, detail)
	case waitErr == nil && w.Outcome == storeJobNoEffect:
		summary, detail := deploymentRemovalNoEffectError(certificateId, storeId, certificateAlias, w.jobID)
		response.Diagnostics.AddError(summary, detail)
	case isDeploymentWaitExpired(waitErr) && wait.Lenient:
		// max_inventory_wait is set: an expired wait is a warning, and the deployment leaves state although the
		// removal is not confirmed, as that setting always meant.
		response.Diagnostics.AddWarning(
			"Removal verification timed out.",
			fmt.Sprintf(
				"Certificate %d was submitted for removal from store %s but the removal was not confirmed within %d seconds (max_inventory_wait): %s. "+
					"The removal may still complete; the deployment has been dropped from Terraform state. %s",
				certificateId, deploymentTargetLabel(storeId, certificateAlias), int64(wait.Timeout/time.Second), waitErr.Error(), w.describe(),
			),
		)
	case isDeploymentWaitExpired(waitErr):
		summary, detail := deploymentRemovalNotConfirmedError(certificateId, storeId, certificateAlias, wait.Timeout, waitErr)
		response.Diagnostics.AddError(summary, detail+" "+w.describe())
	default:
		response.Diagnostics.AddError(
			"Certificate deployment error",
			fmt.Sprintf(
				"Unknown error during removal of certificate '%d' from store %s: ",
				certificateId,
				deploymentTargetLabel(storeId, certificateAlias),
			)+waitErr.Error(),
		)
	}

	if response.Diagnostics.HasError() {
		return
	}
	response.State.RemoveResource(ctx)
}

func (r resourceCommandCertificateDeployment) ImportState(
	ctx context.Context,
	request tfsdk.ImportResourceStateRequest,
	response *tfsdk.ImportResourceStateResponse,
) {
	tflog.Error(ctx, "Import called on certificate deployment resource")
	response.Diagnostics.AddError(
		"Certificate deployment imports not implemented.",
		fmt.Sprintf("Error, only create and delete actions are supported for certificate deployments."),
	)
	if response.Diagnostics.HasError() {
		return
	}
}

// submittedJob is the result of asking Command to deploy a certificate.
type submittedJob struct {
	// ID is the GUID of the management job to follow. Empty when Command returned none, or when several
	// pending jobs matched and the right one cannot be told.
	ID string
	// Warning is set when the request was answered by an already pending job (see addCertificateToStore).
	Warning string
}

// addCertificateToStore asks Command to add the plan's certificate to the plan's store and returns the
// management job Command created.
//
// If Command answers 0xA011000D (a management job for this store, certificate and alias is already pending
// or being retried), no job is submitted again: the pending job is located in the scheduled jobs (by
// the store's Target, since that list cannot be filtered by store) and returned, with a warning, to be
// waited on. That is also what an Update that changes job_parameters or overwrite meets while the
// previous job is still pending; the changed values apply only to a job submitted after it completes.
func addCertificateToStore(
	ctx context.Context,
	conn *api.Client,
	store storeIdentity,
	jobParams map[string]string,
	plan *CommandCertificateDeployment,
) (submittedJob, error) {
	var storesStruct []api.CertificateStore

	certificateIdInt := int(plan.CertificateId.Value)
	implicitOverwrite := plan.Overwrite.Value
	ctx = tflog.SetField(ctx, "certificate_id", certificateIdInt)
	ctx = tflog.SetField(ctx, "implicit_overwrite", implicitOverwrite)
	ctx = tflog.SetField(ctx, "certificate_alias", plan.CertificateAlias.Value)
	ctx = tflog.SetField(ctx, "store_id", plan.StoreId.Value)

	tflog.Debug(ctx, "Adding certificate to Keyfactor store")
	certificateStoreRequest := &api.CertificateStore{
		CertificateStoreId: plan.StoreId.Value,
		Alias:              plan.CertificateAlias.Value,
		IncludePrivateKey:  includePrivateKeyOrDefault(plan.IncludePrivateKey),
		Overwrite:          implicitOverwrite,
		PfxPassword:        plan.KeyPassword.Value,
		JobParameters:      jobParams,
	}
	storesStruct = append(storesStruct, *certificateStoreRequest)

	// Prepare configuration
	config := &api.AddCertificateToStore{
		CertificateId:     certificateIdInt,
		CertificateStores: &storesStruct,
		InventorySchedule: &api.InventorySchedule{
			Immediate: boolToPointer(true),
		},
	}

	// Add certificate to store
	jobIDs, err := tryAddCertificateToStore(
		ctx,
		conn,
		config,
		certificateStoreRequest,
		implicitOverwrite,
		plan.CertificateId.Value,
		plan.StoreId.Value,
	)
	if err != nil {
		if isManagementJobExists(err) {
			return adoptPendingManagementJob(ctx, conn, store, err)
		}
		return submittedJob{}, err
	}

	tflog.Debug(
		ctx,
		fmt.Sprintf(
			"Successfully added certificate %v to Keyfactor store %v",
			plan.CertificateId.Value,
			plan.StoreId.Value,
		),
	)
	if len(jobIDs) == 0 {
		return submittedJob{}, nil
	}
	return submittedJob{ID: jobIDs[0]}, nil
}

// adoptPendingManagementJob resolves Command's 0xA011000D answer to an add request: it finds the job that
// is already pending for the store and returns it to be waited on. When none is found the error is
// returned (the job may have completed in between, and the next apply re-checks the store); when several
// are pending the right one cannot be told, so no job id is returned and the wait relies on the store
// contents alone.
func adoptPendingManagementJob(
	ctx context.Context,
	conn *api.Client,
	store storeIdentity,
	submitErr error,
) (submittedJob, error) {
	jobs, err := findScheduledManagementJobs(conn, store)
	if err != nil {
		return submittedJob{}, fmt.Errorf("%w (and the pending job could not be looked up: %s)", submitErr, err.Error())
	}
	note := "A management job for this entry was already pending in Command, so no new job was submitted and the provider waits on it. " +
		"Changed `job_parameters` or `overwrite` apply only to a job submitted after it completes."
	switch len(jobs) {
	case 0:
		return submittedJob{}, fmt.Errorf(
			"%w (Command reports that a management job for this entry is already pending, but none was found for '%s' in the scheduled "+
				"jobs; it may just have completed, so run the apply again)", submitErr, store.target())
	case 1:
		tflog.Info(ctx, fmt.Sprintf("A management job (%s) is already pending for the entry; waiting on it instead of submitting another", jobs[0].Id))
		return submittedJob{ID: jobs[0].Id, Warning: note + " Job: '" + jobs[0].Id + "'."}, nil
	default:
		ids := make([]string, 0, len(jobs))
		for _, j := range jobs {
			ids = append(ids, j.Id)
		}
		return submittedJob{Warning: note + " Several management jobs are pending for the store (" + strings.Join(ids, ", ") +
			"), so the job for this entry cannot be identified and only the store contents are checked."}, nil
	}
}

// removalRefusal is what pendingJobForRemoval found behind Command's 0xA011000D answer to a remove request.
type removalRefusal struct {
	// JobID is the pending job: an earlier removal to wait on (Blocked false), or the deployment's own add
	// job that blocks the removal (Blocked true).
	JobID   string
	Blocked bool
	// FinishedAddJob is set when no job is pending and the deployment's own add job is only still listed:
	// JobHistory shows it completed. It does not block the removal, so the removal is to be submitted again.
	FinishedAddJob *finishedListedJob
}

// pendingJobForRemoval resolves Command's 0xA011000D answer to a remove request. The pending job is either
// the deployment's own add job (recordedAddJobID), which has to complete or be cancelled first (blocked),
// or an earlier removal that is still pending, whose id is returned to be waited on.
//
// Only jobs that are still pending count. A listed job whose newest JobHistory row is Completed and ended
// after the listing was requested is a leftover, not a pending job (Command can keep listing it for days; see
// jobPhaseOf), so it is neither waited on nor does it block the removal; when it is the deployment's own add job
// and nothing else is pending, that is reported as FinishedAddJob. A job that was requested again after its row
// ended, or whose timestamps cannot tell, is still pending.
func pendingJobForRemoval(ctx context.Context, conn *api.Client, store storeIdentity, recordedAddJobID string) (removalRefusal, error) {
	jobs, finished, err := pendingManagementJobs(ctx, conn, store)
	if err != nil {
		return removalRefusal{}, err
	}
	var others []api.ScheduledJob
	addPending := false
	for _, j := range jobs {
		if recordedAddJobID != "" && strings.EqualFold(j.Id, recordedAddJobID) {
			addPending = true
			continue
		}
		others = append(others, j)
	}
	var finishedAdd *finishedListedJob
	for i := range finished {
		if recordedAddJobID != "" && strings.EqualFold(finished[i].Job.Id, recordedAddJobID) {
			finishedAdd = &finished[i]
		}
	}
	switch {
	case len(others) == 1:
		return removalRefusal{JobID: others[0].Id}, nil
	case addPending:
		return removalRefusal{JobID: recordedAddJobID, Blocked: true}, nil
	case len(others) == 0 && finishedAdd != nil:
		return removalRefusal{JobID: finishedAdd.Job.Id, FinishedAddJob: finishedAdd}, nil
	case len(others) == 0:
		return removalRefusal{}, fmt.Errorf("no pending management job was found for '%s'", store.target())
	default:
		return removalRefusal{}, fmt.Errorf("%d management jobs are pending for '%s'", len(others), store.target())
	}
}

// Extracted helper function to avoid duplication. It returns the ids of the jobs Command created.
func tryAddCertificateToStore(
	ctx context.Context,
	conn *api.Client,
	config *api.AddCertificateToStore,
	certificateStoreRequest *api.CertificateStore,
	implicitOverwrite bool,
	certificateId interface{},
	storeId interface{},
) ([]string, error) {
	resp, err := conn.AddCertificateToStores(config)
	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateStoreRequest.Alias)
	ctx = tflog.SetField(ctx, "implicit_overwrite", implicitOverwrite)

	if err == nil {
		tflog.Trace(ctx, fmt.Sprintf("Response from Keyfactor: %v", resp))
		return resp, nil // No error, exit early
	}

	// Some store types (e.g. K8S TLS Secret) require Overwrite=true when an alias is provided
	// but also require the alias to already exist in the Command inventory. For new stores with
	// empty inventory the first call fails with "does not exist in certificate store". Previously
	// the code retried with Overwrite=false, which caused a confusing secondary error
	// ("Overwrite must be true") for store types that mandate Overwrite=true. The retry is
	// removed: return the original, more informative error directly.

	if isManagementJobExists(err) {
		tflog.Info(ctx, fmt.Sprintf("Command reports a management job already pending for certificate %v in store %v: %v", certificateId, storeId, err))
	} else {
		tflog.Error(ctx, fmt.Sprintf("Error adding certificate %v to Keyfactor store %v: %v", certificateId, storeId, err))
	}
	return nil, err
}

// jobParametersFromPlan converts the job_parameters map attribute to a Go map. A null or unknown
// map yields nil with no diagnostics; a conversion failure is returned to the caller instead of
// being dropped.
func jobParametersFromPlan(ctx context.Context, params types.Map) (map[string]string, diag.Diagnostics) {
	if params.Null || params.Unknown {
		return nil, nil
	}
	var out map[string]string
	diags := params.ElementsAs(ctx, &out, false)
	return out, diags
}

// inventoryPresence is the result of looking for a certificate (and the entry it would occupy) in
// a store's inventory.
type inventoryPresence struct {
	// CertificatePresent is true when certObj is in the store under the requested alias (or, for
	// matchEmptyAliasByLeafId lookups with no alias, anywhere in the store by leaf certificate ID).
	CertificatePresent bool
	// AliasOccupied is true when an inventory entry named certAlias exists, whichever certificate it
	// holds. It is only ever set for a non-empty alias: an alias-less deployment has no entry name to
	// compare, so the only entry that can be identified as the target is the certificate's own
	// (CertificatePresent).
	AliasOccupied bool
}

// inspectInventory performs a single inventory read and reports where certObj is and whether
// certAlias is already taken. See inventoryPresence.
func inspectInventory(
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
	matchEmptyAliasByLeafId bool,
) (inventoryPresence, error) {
	var res inventoryPresence
	inv, invErr := conn.GetCertStoreInventory(storeId)
	if invErr != nil {
		return res, invErr
	}
	// check if inv is empty or nil
	if inv == nil || len(*inv) == 0 {
		return res, nil
	}
	for _, cert := range *inv {
		if cert.Name == certAlias {
			if certAlias != "" {
				res.AliasOccupied = true
			}
			// Iterate through Certificates in the store and check if the certificate we're looking for is there
			for _, iCert := range cert.Certificates {
				if iCert.Id == certObj.Id {
					res.CertificatePresent = true
				}
			}
		} else if matchEmptyAliasByLeafId && certAlias == "" {
			// if not alias is provided then just compare cert ID of the leaf node
			if len(cert.Ids) > 0 && cert.Ids[0] == certObj.Id { //TODO: This may not be the best way to do this as a cert ID can show up multiple times in a store
				res.CertificatePresent = true
			}
		}
	}
	return res, nil
}

// certificateInInventory performs a single inventory read and reports whether certObj is
// present in the store under certAlias. It backs both undeploymentStillPresent and
// deploymentPresentInInventory, which differ only in matchEmptyAliasByLeafId: deployment
// checks also match by the leaf certificate's ID when no alias is set (certAlias == ""),
// while undeployment checks never fall back to ID-only matching for an empty alias.
func certificateInInventory(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
	matchEmptyAliasByLeafId bool,
) (bool, error) {
	res, err := inspectInventory(conn, storeId, certAlias, certObj, matchEmptyAliasByLeafId)
	return res.CertificatePresent, err
}

// undeploymentStillPresent performs a single inventory read and reports whether the
// certificate is still present in the store under the given alias. Matching semantics
// are shared with the Delete wait.
func undeploymentStillPresent(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (bool, error) {
	return certificateInInventory(ctx, conn, storeId, certAlias, certObj, false)
}

// deploymentEffectiveInStore reports whether the store shows the certificate: the certificate's Locations
// (read afresh, since they change as inventories are ingested) or, when they do not list it, the store
// inventory (Locations can lag the inventory). Either is evidence from the store; a job result is not.
func deploymentEffectiveInStore(
	ctx context.Context,
	conn *api.Client,
	storeId, certAlias string,
	certificateId int,
) (bool, error) {
	certObj, err := conn.GetCertificateContext(&api.GetCertificateContextArgs{
		IncludeLocations: boolToPointer(true),
		Id:               certificateId,
	})
	if err != nil {
		return false, err
	}
	if certificateLocatedInStore(certObj, storeId, certAlias) {
		return true, nil
	}
	return deploymentPresentInInventory(ctx, conn, storeId, certAlias, certObj)
}

// deploymentPresentInInventory performs a single inventory read and reports whether the
// certificate is present in the store : matched by alias, or by leaf certificate ID when
// no alias is set. Matching semantics are shared with deploymentEffectiveInStore.
func deploymentPresentInInventory(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (bool, error) {
	return certificateInInventory(ctx, conn, storeId, certAlias, certObj, true)
}

// certificateLocatedInStore reports whether the certificate's Locations (from GetCertificateContext
// with IncludeLocations) include the store, under certAlias or, when certAlias is empty, as the leaf
// (ChainLevel 0) of any entry. Like inspectInventory it matches the alias exactly and an alias-less
// deployment by certificate ID alone.
func certificateLocatedInStore(certObj *api.GetCertificateResponse, storeId, certAlias string) bool {
	for _, loc := range certObj.Locations {
		if !strings.EqualFold(loc.CertStoreId, storeId) {
			continue
		}
		if certAlias == "" {
			if loc.ChainLevel == 0 {
				return true
			}
			continue
		}
		if loc.Alias == certAlias {
			return true
		}
	}
	return false
}

// deploymentInventoryPresence is deploymentPresentInInventory plus whether the target alias is
// occupied by any entry (see inventoryPresence), from the same single inventory read.
func deploymentInventoryPresence(
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (inventoryPresence, error) {
	return inspectInventory(conn, storeId, certAlias, certObj, true)
}

// removeCertificateAliasFromStore schedules a job to remove certId from each of the given
// stores. It returns the certificate context, which callers use for undeployment validation, and the id of
// the removal job Command created (empty when Command returned none).
func removeCertificateAliasFromStore(
	conn *api.Client,
	certificateStores *[]api.CertificateStore,
	certId int,
) (*api.GetCertificateResponse, []string, error) {
	// We want Keyfactor to immediately apply these changes.
	schedule := &api.InventorySchedule{
		Immediate: boolToPointer(true),
	}
	config := &api.RemoveCertificateFromStore{
		CertificateStores: certificateStores,
		InventorySchedule: schedule,
	}

	args := &api.GetCertificateContextArgs{
		IncludeLocations: boolToPointer(true),
		Id:               certId,
	}
	certificateData, cerErr := conn.GetCertificateContext(args)
	if cerErr != nil {
		return nil, nil, &removalCertificateLookupError{args: args, err: cerErr}
	}

	jobIDs, err := conn.RemoveCertificateFromStores(config)
	if err != nil {
		return certificateData, nil, err
	}

	return certificateData, jobIDs, nil
}

// removalCertificateLookupError is a failed certificate read in removeCertificateAliasFromStore, kept apart from
// a failed removal request because the two are confirmed as gone by different rules (see
// removalTargetConfirmedGone). Its message is the read's error, unchanged.
type removalCertificateLookupError struct {
	args *api.GetCertificateContextArgs
	err  error
}

func (e *removalCertificateLookupError) Error() string { return e.err.Error() }
func (e *removalCertificateLookupError) Unwrap() error { return e.err }

// removalTargetConfirmedGone reports whether err, from removeCertificateAliasFromStore, confirms that what the
// removal names no longer exists in Command. It is the only removal failure after which Delete may drop the
// deployment without a removal job.
//   - The certificate read: deploymentCertificateConfirmedGone (Command's 404 "not found" for the certificate).
//   - The removal request: a typed HTTP 404 that carries Command's own not-found wording, for the store
//     (isStoreConfirmedNotFoundError) or for the certificate (isCertificateNotFoundError), and is not about the
//     orchestrator agent (isAgentMissingNotFoundError: with the agent gone the certificate may still be in the
//     store, with nothing left to remove it).
//
// Anything else says nothing about the deployment and keeps it in state with an error: a proxy's or IIS's 404
// page, "not found" text on another status, an OAuth token endpoint's 404, a transport error.
func removalTargetConfirmedGone(ctx context.Context, conn *api.Client, err error) bool {
	var lookup *removalCertificateLookupError
	if errors.As(err, &lookup) {
		return deploymentCertificateConfirmedGone(ctx, conn, lookup.args, lookup.err)
	}
	if isAgentMissingNotFoundError(err) {
		return false
	}
	return isStoreConfirmedNotFoundError(err) || isCertificateNotFoundError(err)
}

// includePrivateKeyChangeRequiresReplace reports whether moving include_private_key from
// state to plan must replace the deployment. Null means the default (true), so null<->true is
// not a change. An unknown plan value never reaches this function in a successful plan:
// ModifyPlan rejects it (see includePrivateKeyUnknownDiagnostic), because it cannot be proven
// unchanged.
func includePrivateKeyChangeRequiresReplace(state, plan types.Bool) bool {
	return includePrivateKeyOrDefault(state) != includePrivateKeyOrDefault(plan)
}

// includePrivateKeyUnknownDiagnostic returns the plan-time error text for an include_private_key
// whose planned value is unknown. include_private_key decides whether an existing deployment is
// replaced (a change in the effective value replaces it), and an unknown value cannot be classified
// as changed or unchanged during plan.
func includePrivateKeyUnknownDiagnostic() (summary, detail string) {
	return "include_private_key must be known at plan time",
		"include_private_key must be known at plan time (use a literal or input variable); it decides whether the " +
			"deployment is replaced, and a value that is only known after apply cannot be classified as a change or " +
			"not."
}

// includePrivateKeyReplaceBlockedBySkipRemoval reports whether an include_private_key
// replacement would be unsafe because skip_removal is true in the PRIOR STATE. Delete reads
// skip_removal from prior state, so only a state value of true makes the replace's delete step
// leave the existing store entry in place (and the key change unguaranteed). Setting
// skip_removal = true in the same apply as the change is safe (the removal still runs against
// the prior state), and an unknown or null plan value is irrelevant, so the plan value is not
// consulted.
func includePrivateKeyReplaceBlockedBySkipRemoval(stateSkip types.Bool) bool {
	return !stateSkip.Null && !stateSkip.Unknown && stateSkip.Value
}

// existingEntryPrivateKeyDiagnostic builds the Create error for include_private_key = false when
// the certificate is already deployed to the store entry.
func existingEntryPrivateKeyDiagnostic(certificateId interface{}, storeId, certificateAlias string) (summary, detail string) {
	return "Existing deployment may contain the private key.",
		fmt.Sprintf(
			"Certificate '%v' is already deployed to %s and include_private_key = false was requested. "+
				"The existing store entry may contain the private key, and it cannot be stripped in place. "+
				"Remove the entry from the store first, or set include_private_key = true (or remove the attribute). "+
				"Note: changing include_private_key is not supported with lifecycle { create_before_destroy = true }, "+
				"because the replacement is created while the old entry still exists; the replace must delete the "+
				"existing deployment first (the default).",
			certificateId, deploymentTargetLabel(storeId, certificateAlias),
		)
}

// occupiedAliasPrivateKeyDiagnostic builds the Create error for include_private_key = false when the
// target alias is already held by an entry for a different certificate.
func occupiedAliasPrivateKeyDiagnostic(certificateId interface{}, storeId, certificateAlias string) (summary, detail string) {
	return "Target alias is occupied by another store entry.",
		fmt.Sprintf(
			"The alias '%s' in store '%s' is already occupied by an entry for a different certificate, and "+
				"include_private_key = false was requested for certificate '%v'. Deploying would overwrite that entry without "+
				"a private key, and the provider cannot verify that no key material of the existing entry would remain. "+
				"Remove the entry from the store first, choose a different certificate_alias, or set include_private_key = true "+
				"(or remove the attribute).",
			certificateAlias, storeId, certificateId,
		)
}

// ModifyPlan owns the include_private_key replace decision (there is deliberately no attribute
// plan modifier for it, so the decision lives in one place). It is a resource-level hook rather
// than an attribute modifier because it must (a) read skip_removal from the PRIOR STATE (the
// replace's delete step does), (b) reject an unknown include_private_key outright, and (c) make
// one consolidated decision across attributes. (A tfsdk.RequiresReplaceIf on this attribute would
// evaluate a null config for a non-Computed attribute just like any other value; null is not the
// reason it is not used. It is attached to one attribute, so it could not reject an unknown value
// with this message, read skip_removal from prior state, or see the other attributes' replacements.)
//
// It rejects, at plan time:
//  1. an include_private_key that is unknown for an existing deployment, unless the deployment is
//     already being replaced for another reason (the value then resolves before Create, which has
//     its own guards on the resolved value);
//  2. an include_private_key change that would replace the deployment while skip_removal is true
//     in the current state: the replace's delete step reads skip_removal from prior state and so
//     could not remove the existing entry;
//  3. any other replacement (certificate_id, certificate_store_id, certificate_alias,
//     key_password, redeploy = true) while skip_removal is true in the current state and the
//     planned include_private_key is false: Delete would leave the entry in the store and the
//     replacement's Create would then refuse it (it cannot strip an existing private key).
//
// Otherwise a change in the effective include_private_key value (null means true) marks the
// attribute as requiring replacement. The framework passes the resource-level ModifyPlan a fresh
// RequiresReplace slice, so the decision in (3) is computed by running the schema's attribute
// plan modifiers (deploymentSchemaRequiresReplace) rather than read from resp.RequiresReplace.
func (r resourceCommandCertificateDeployment) ModifyPlan(
	ctx context.Context,
	req tfsdk.ModifyResourcePlanRequest,
	resp *tfsdk.ModifyResourcePlanResponse,
) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var stateObj, planObj CommandCertificateDeployment
	if d := req.State.Get(ctx, &stateObj); d.HasError() {
		resp.Diagnostics.Append(d...)
		return
	}
	if d := req.Plan.Get(ctx, &planObj); d.HasError() {
		resp.Diagnostics.Append(d...)
		return
	}
	// An unknown planned value cannot be classified as a change or not (see
	// includePrivateKeyUnknownDiagnostic). Only an existing deployment can be replaced, so a
	// value that is unknown while creating a new deployment is resolved before Create runs.
	if planObj.IncludePrivateKey.Unknown {
		// When the deployment is already being replaced for another reason the value is not what
		// decides the replace, and it resolves before Create runs (Create has its own guards on the
		// resolved value), so there is nothing to reject. Only when nothing else replaces the
		// deployment does the unknown value decide whether it is replaced, and that cannot be known.
		replaced, d := deploymentSchemaRequiresReplace(ctx, req)
		resp.Diagnostics.Append(d...)
		if d.HasError() || replaced {
			return
		}
		summary, detail := includePrivateKeyUnknownDiagnostic()
		resp.Diagnostics.AddAttributeError(path.Root("include_private_key"), summary, detail)
		return
	}
	if includePrivateKeyChangeRequiresReplace(stateObj.IncludePrivateKey, planObj.IncludePrivateKey) {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("include_private_key"))
		if includePrivateKeyReplaceBlockedBySkipRemoval(stateObj.SkipRemoval) {
			resp.Diagnostics.AddAttributeError(
				path.Root("include_private_key"),
				"include_private_key cannot be changed while skip_removal is true in the current state",
				"Changing include_private_key replaces the deployment, but while skip_removal is true in the current "+
					"state the replace's delete step does not remove the existing certificate entry from the store, so "+
					"the private-key change cannot be guaranteed (the existing entry may keep its private key). "+
					"Apply skip_removal = false first, then change include_private_key.",
			)
		}
		return
	}
	// include_private_key itself is unchanged. A replacement for any other reason is still unsafe
	// when the replacement must deploy without the private key but Delete will not remove the entry.
	if !includePrivateKeyReplaceBlockedBySkipRemoval(stateObj.SkipRemoval) || includePrivateKeyOrDefault(planObj.IncludePrivateKey) {
		return
	}
	replaced, d := deploymentSchemaRequiresReplace(ctx, req)
	resp.Diagnostics.Append(d...)
	if d.HasError() || !replaced {
		return
	}
	resp.Diagnostics.AddAttributeError(
		path.Root("include_private_key"),
		"Cannot replace a deployment with include_private_key = false while skip_removal is true in the current state",
		"This change replaces the deployment, but skip_removal is true in the current state, so the replace's delete "+
			"step will not remove the existing certificate entry from the store. The replacement's create step would "+
			"then find that entry and refuse to adopt it, because an existing entry may contain the private key and "+
			"include_private_key = false cannot strip it. Apply skip_removal = false first, then make this change.",
	)
}

// deploymentSchemaRequiresReplace reports whether any of the resource's attribute plan modifiers
// would require replacement of the resource for this plan. It runs the same modifiers, with the
// same inputs, that the framework runs before the resource-level ModifyPlan (whose own
// resp.RequiresReplace starts empty and so does not reflect them).
func deploymentSchemaRequiresReplace(ctx context.Context, req tfsdk.ModifyResourcePlanRequest) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	schema := req.State.Schema
	names := make([]string, 0, len(schema.Attributes))
	for name, a := range schema.Attributes {
		if len(a.PlanModifiers) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		p := path.Root(name)
		var attrState, attrPlan, attrConfig attr.Value
		diags.Append(req.State.GetAttribute(ctx, p, &attrState)...)
		diags.Append(req.Plan.GetAttribute(ctx, p, &attrPlan)...)
		if diags.HasError() {
			return false, diags
		}
		if cd := req.Config.GetAttribute(ctx, p, &attrConfig); cd.HasError() || attrConfig == nil {
			// No usable config (it is always present when the framework calls ModifyPlan);
			// fall back to the planned value so the modifiers evaluate state vs plan.
			attrConfig = attrPlan
		}
		modReq := tfsdk.ModifyAttributePlanRequest{
			AttributePath:   p,
			Config:          req.Config,
			State:           req.State,
			Plan:            req.Plan,
			AttributeConfig: attrConfig,
			AttributeState:  attrState,
			AttributePlan:   attrPlan,
		}
		for _, m := range schema.Attributes[name].PlanModifiers {
			modResp := &tfsdk.ModifyAttributePlanResponse{AttributePlan: attrPlan}
			m.Modify(ctx, modReq, modResp)
			diags.Append(modResp.Diagnostics...)
			if diags.HasError() {
				return false, diags
			}
			if modResp.RequiresReplace {
				return true, diags
			}
		}
	}
	return false, diags
}

// includePrivateKeyOrDefault returns the configured include_private_key value,
// defaulting to true (the historical behavior) when it is null or unknown.
func includePrivateKeyOrDefault(v types.Bool) bool {
	if v.Null || v.Unknown {
		return true
	}
	return v.Value
}
