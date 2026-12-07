package keyfactor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
				"`terraform destroy` refreshes state first and fails with this error as well, so run it with `-refresh=false` "+
				"or remove the deployment from state first.",
			storeId, certificateId, aliasClause,
		)
}

// storeHasInventorySchedule reports whether the certificate store storeId has any
// inventory schedule configured (Immediate, Interval, Daily, or ExactlyOnce). When
// the store read itself fails, readErr is returned and hasSchedule is always false :
// callers must distinguish "store read failed" from "store genuinely has no
// schedule" in their own logging/diagnostics rather than conflating the two. A store
// that does not exist is returned as an error wrapping errCertificateStoreNotFound.
func storeHasInventorySchedule(conn *api.Client, storeId string) (hasSchedule bool, readErr error) {
	storeResp, err := conn.GetCertificateStoreByID(storeId)
	if err != nil {
		if isStoreNotFoundError(err) {
			return false, fmt.Errorf("%w: %s", errCertificateStoreNotFound, err.Error())
		}
		return false, err
	}
	sched := storeResp.InventorySchedule
	return sched.Immediate != nil || sched.Interval != nil || sched.Daily != nil || sched.ExactlyOnce != nil, nil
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
			"max_inventory_wait": {
				Type:     types.Int64Type,
				Optional: true,
				Description: "Maximum seconds to wait for inventory confirmation after deployment. " +
					"Null (default) waits indefinitely (current behavior). " +
					"0 skips inventory verification entirely (fire-and-forget). " +
					"Values greater than 0 wait up to that many seconds, then proceed with a warning if not confirmed.",
				Validators: []tfsdk.AttributeValidator{
					int64AtLeastValidator{min: 0},
				},
			},
			"inventory_confirmed": {
				Type:     types.BoolType,
				Computed: true,
				Description: "Computed by the provider; do not set. `true` once the store inventory (or the certificate's locations in Command) " +
					"has shown the certificate in the store, under the alias, at least once for this deployment. " +
					"Until then the deployment is not reported as removed from its store, so it is not redeployed, because " +
					"the certificate being absent from the inventory may only mean that the orchestrator has not run the " +
					"job or its inventory yet. A deployment stays `false` when `max_inventory_wait` is `0` or the bounded wait " +
					"timed out before the inventory showed the certificate; the next refresh sets it to `true` as soon as the " +
					"certificate shows up. A deployment from an earlier provider version has no value until its first refresh. " +
					"If the deployment job failed and the certificate never arrives, the deployment stays `false` and is never " +
					"redeployed automatically: replace it with `terraform apply -replace=<address>`.",
			},
		},
		Description: "Used to schedule a certificate deployment(" +
			"/management) job on Keyfactor Command using the `/OrchestratorJobs/Custom` API to deploy certificates to" +
			" `keyfactor_certificate_store` resources. " +
			"*NOTE:* The jobs are run asynchronously, and depend on orchestrator agent check in schedules. When the destination store has an inventory schedule configured in Command, the provider waits for the deployment to appear in the store inventory and may run for a long time (with `max_inventory_wait = 0` it does not wait, and with a bounded `max_inventory_wait` that expires first it finishes with a warning instead of an error); when it has none, the provider warns and does not wait. " +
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
			"*NOTE:* If the certificate is removed from the store outside Terraform, the next refresh removes the deployment from state " +
			"(with a warning) and the next apply redeploys it. This is only detected when the store has an inventory schedule " +
			"configured in Command, because the store inventory is what shows the removal; for a store without one the provider " +
			"cannot tell a removed entry from one that has not been inventoried yet, so no drift is reported." +
			" The store inventory is only as current as the last inventory job the orchestrator ran, so a removal is not noticed until after the next inventory, and a deployment whose inventory is partial can be reported as removed and redeployed on the next apply. A removal is only reported for a deployment that inventory has confirmed (see `inventory_confirmed`): with `max_inventory_wait = 0`, or a wait that timed out, the deployment is kept, and never redeployed by this detection, until the certificate has been seen in the store once.",
		MarkdownDescription: "\nUsed to schedule a certificate deployment(/management) job on Keyfactor Command using the `/OrchestratorJobs/Custom`\n" +
			"API to deploy certificates to `keyfactor_certificate_store` resources.\n\n" +
			"!> **Warning:** Orchestrator agent jobs are run asynchronously outside of Terraform, and depend on orchestrator agent check in schedules. When the destination store has an inventory schedule configured in Command, a `keyfactor_certificate_deployment` *will not finish* successfully until the store's certificate inventory has been updated to include the deployed certificate, unless `max_inventory_wait` says otherwise: with `max_inventory_wait = 0` `Create` and `Update` finish without waiting (with a warning), and with a bounded `max_inventory_wait` that expires before the inventory shows the certificate they finish with a warning instead of an error (see `inventory_confirmed`). When the store has no inventory schedule, the provider submits the deployment job, warns that the deployment cannot be validated, and finishes without waiting for inventory.\n\n" +
			"~> **Note:** `lifecycle { create_before_destroy = true }` is not supported for any replacement that keeps the same certificate and alias in the same store (for example a change to `include_private_key`, `redeploy` or `key_password`). Creating the replacement adopts the existing store entry, and the old instance's delete then removes that entry, leaving the store without the certificate. Use the default replacement order (destroy, then create) for this resource.\n\n" +
			"~> **Note:** `terraform apply -replace` (or `terraform taint`) on a deployment whose state has `skip_removal = true` and `include_private_key = false` is not supported: Terraform plans it without consulting the provider, the delete step does not remove the existing store entry, and the replacement's create step then refuses that entry because it may contain the private key. Set `skip_removal = false` and apply it first. Replacements the provider can see in the plan (a change to `certificate_id` (unless applied in place, see `overwrite`), `certificate_store_id`, `certificate_alias`, `key_password`, `redeploy` or `include_private_key`) are rejected at plan time in that situation.\n\n" +
			"~> **Note:** If the certificate is removed from the store outside Terraform, the next refresh removes the deployment from state (with a warning) and the next apply redeploys it. This is only detected when the store has an inventory schedule configured in Command, because the store inventory is what shows the removal; for a store without one the provider cannot tell a removed entry from one that has not been inventoried yet, so no drift is reported. The store inventory is only as current as the last inventory job the orchestrator ran, so a removal is not noticed until after the next inventory, and a deployment whose inventory is partial can be reported as removed and redeployed on the next apply. A removal is only reported for a deployment that inventory has confirmed (see `inventory_confirmed`): with `max_inventory_wait = 0`, or a wait that timed out, the deployment is kept, and never redeployed by this detection, until the certificate has been seen in the store once.\n",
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
	hid := fmt.Sprintf("%v-%s-%s", certificateId, storeId, certificateAlias)

	// Built once here since every input (hid, plan.*) is available before the
	// duplicate-deployment branching below, and reused for the end-of-Create
	// state set (U2).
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
		MaxInventoryWait:  plan.MaxInventoryWait,
	}

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	//ctx = tflog.SetField(ctx, "key_password", keyPassword)
	ctx = tflog.SetField(ctx, "overwrite", overwrite)
	ctx = tflog.SetField(ctx, "redeploy", forceRedploy)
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
	// not validateDeployment: an inventory READ error must not be mistaken for "not deployed",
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
	// inventory_confirmed: an existing entry that the inventory shows counts as confirmed; otherwise it is
	// whatever waitForInventory confirms after the job is submitted.
	inventoryConfirmed := alreadyDeployed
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
	if alreadyDeployed {
		response.Diagnostics.AddWarning(
			"Duplicate deployment.",
			fmt.Sprintf("Certificate '%v' is already deployed to %s", certificateId, deploymentTargetLabel(storeId, certificateAlias)),
		)
	} else {
		addErr := addCertificateToStore(ctx, kfClient, jobParams, &plan)
		if addErr != nil {
			response.Diagnostics.AddError(
				"Certificate deployment error",
				fmt.Sprintf(
					"Unknown error during deploy of certificate '%v'%s to store '%s': ",
					certificateId,
					aliasParenthetical(certificateAlias),
					storeId,
				)+addErr.Error(),
			)
		}
		if response.Diagnostics.HasError() {
			return
		}

		inventoryConfirmed = waitForInventory(ctx, &response.Diagnostics, kfClient, plan.MaxInventoryWait, storeId, certificateAlias, certificateData, certificateIdInt, false)
		if response.Diagnostics.HasError() {
			return
		}
	}
	result.InventoryConfirmed = types.Bool{Value: inventoryConfirmed}

	// Set state
	diags = response.State.Set(ctx, result)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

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
		// treats a confirmed-gone object. An agent-shaped "does not exist" is not a missing
		// certificate (see isAgentMissingNotFoundError), and any other failure (network, auth, 5xx)
		// says nothing about whether the deployment still exists, so both are reported as errors and
		// the prior state is left untouched.
		if isNotFoundError(err) && !isAgentMissingNotFoundError(err) {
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
	// band). Drop the deployment from state so the plan shows a create and the next apply redeploys.
	// Only a deployment that inventory has confirmed (inventory_confirmed) can have been removed: for one
	// that never was (max_inventory_wait = 0, a timed-out wait, a state from an earlier provider
	// version) the certificate's absence may only mean the orchestrator has not run the job or its
	// inventory yet, so it is kept, and marked confirmed as soon as the certificate shows up.
	presence, goneErr := deploymentStorePresence(ctx, kfClient, storeId, certificateAlias, certificateData)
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
	switch presence {
	case storePresenceShown:
		if !deploymentInventoryConfirmed(state) {
			tflog.Info(ctx, fmt.Sprintf(
				"Certificate %d is now shown in store %s: marking the deployment inventory_confirmed",
				certificateId, storeId))
			state.InventoryConfirmed = types.Bool{Value: true}
		}
	case storePresenceAbsent:
		if deploymentInventoryConfirmed(state) {
			response.Diagnostics.AddWarning(
				"Certificate deployment not found in store.",
				removedFromStoreWarningDetail(certificateId, storeId, certificateAlias),
			)
			response.State.RemoveResource(ctx)
			return
		}
		tflog.Info(ctx, fmt.Sprintf(
			"Certificate %d is not shown in store %s, but the inventory has not confirmed this deployment yet "+
				"(inventory_confirmed is not true: max_inventory_wait skipped or timed out the wait, or the state predates "+
				"the attribute), so it is not treated as removed",
			certificateId, storeId))
	}

	// Set state. This deployment resource has no server-refreshable fields of
	// its own (the certificate/store/alias identity and write-only knobs are
	// all sourced from state) -- the lookups above only decide whether the
	// deployment still exists, not refresh any field, so state is written
	// back as-is.
	diags = response.State.Set(ctx, state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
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
	hid := fmt.Sprintf("%v-%s-%s", certificateId, storeId, certificateAlias)

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateAlias)
	//ctx = tflog.SetField(ctx, "key_password", keyPassword)
	ctx = tflog.SetField(ctx, "overwrite", overwrite)
	ctx = tflog.SetField(ctx, "redeploy", forceRedploy)
	tflog.Info(ctx, "Update called on certificate deployment resource")
	if !state.CertificateId.Equal(plan.CertificateId) {
		tflog.Info(ctx, fmt.Sprintf(
			"certificate_id changed from %d to %d: deploying the new certificate over the existing entry with overwrite; "+
				"nothing is removed first",
			state.CertificateId.Value, certificateId,
		))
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
	// deployment, so it is not suppressed.)
	//
	// inventory_confirmed after Update: the inventory shows the certificate (alreadyDeployed), or
	// whatever waitForInventory confirms for the job submitted below.
	inventoryConfirmed := alreadyDeployed
	if !alreadyDeployed {
		addErr := addCertificateToStore(ctx, kfClient, jobParams, &plan)
		if addErr != nil {
			response.Diagnostics.AddError(
				"Certificate deployment error",
				fmt.Sprintf(
					"Unknown error during deploy of certificate '%v'%s to store '%s': ",
					certificateId,
					aliasParenthetical(certificateAlias),
					storeId,
				)+addErr.Error(),
			)
		}

		if response.Diagnostics.HasError() {
			return
		}

		// Same rule as Create: the wait polls the store inventory, which only changes once the
		// orchestrator has run an inventory, so without an inventory schedule it warns instead of polling.
		// This path also deploys a new certificate over an existing entry when certificate_id changes
		// with overwrite = true (see deploymentOverwriteOnCertIDChange).
		inventoryConfirmed = waitForInventory(ctx, &response.Diagnostics, kfClient, plan.MaxInventoryWait, storeId, certificateAlias, certificateData, certificateIdInt, false)
	}

	if response.Diagnostics.HasError() {
		return
	}

	// Set state
	var result = CommandCertificateDeployment{
		ID:                 types.String{Value: fmt.Sprintf("%x", sha256.Sum256([]byte(hid)))},
		CertificateId:      plan.CertificateId,
		StoreId:            plan.StoreId,
		CertificateAlias:   plan.CertificateAlias,
		KeyPassword:        plan.KeyPassword,
		JobParameters:      plan.JobParameters,
		Redeploy:           plan.Redeploy,
		Overwrite:          plan.Overwrite,
		SkipRemoval:        plan.SkipRemoval,
		IncludePrivateKey:  plan.IncludePrivateKey,
		MaxInventoryWait:   plan.MaxInventoryWait,
		InventoryConfirmed: types.Bool{Value: inventoryConfirmed},
	}

	diags = response.State.Set(ctx, result)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}

// updateWithoutInventoryScheduleWarning builds the warning (used by waitForInventory, for Create and
// Update alike) for a deployment job that was submitted to a store with no inventory schedule, so
// the provider cannot confirm it.
func updateWithoutInventoryScheduleWarning(certificateId interface{}, storeId, certificateAlias string) (summary, detail string) {
	return "Deployment submitted without inventory schedule.",
		fmt.Sprintf(
			"Certificate '%v' has been submitted for deployment to store '%s' (alias: '%s'), but the store "+
				"has no inventory schedule configured. Deployment cannot be validated until the orchestrator "+
				"runs inventory. Configure a daily or immediate inventory schedule on the store in Keyfactor "+
				"Command to enable deployment validation on future applies.",
			certificateId, storeId, certificateAlias,
		)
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
		if certificateAlias == "" {
			// Final fallback: use thumbprint
			lookupCertResp, lkErr := kfClient.GetCertificateContext(&api.GetCertificateContextArgs{Id: int(certificateId)})
			if lkErr != nil {
				response.Diagnostics.AddWarning(
					"Certificate removal error.",
					fmt.Sprintf("Error looking up certificate '%d' in Keyfactor: ", certificateId)+lkErr.Error(),
				)
				response.State.RemoveResource(ctx)
				return
			}
			certificateAlias = lookupCertResp.Thumbprint
		}
	}

	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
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

	if !state.SkipRemoval.Null && state.SkipRemoval.Value {
		tflog.Info(ctx, "Skipping removal of certificate from store 'skip_removal' set to `true`.")
		response.State.RemoveResource(ctx)
		return
	}

	tflog.Info(ctx, "Removing certificate from store.")
	certificateData, err := removeCertificateAliasFromStore(kfClient, &diff, certId)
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
		if isNotFoundError(err) && !isAgentMissingNotFoundError(err) {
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

	waitForInventory(ctx, &response.Diagnostics, kfClient, state.MaxInventoryWait, storeId, certificateAlias, certificateData, certId, true)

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

// waitForInventory waits for inventory confirmation after a deployment or removal job has
// been submitted. It encapsulates the fire-and-forget check, inventory-schedule check,
// deadline computation, and the pollInventory poll, writing diagnostics directly into diags.
//
// isRemoval controls message wording and the direction of the pollInventory call
// (wantPresent=false for removal, wantPresent=true for deployment). certId is the integer
// Keyfactor certificate ID used in diagnostic messages.
//
// The result is true only when the inventory was polled and showed the desired state (for a
// deployment: the certificate is in the store). It is false when verification was skipped
// (max_inventory_wait = 0), the store has no inventory schedule, the schedule could not be read,
// the bounded wait timed out, or polling failed. Create/Update record it as
// inventory_confirmed, which gates Read's removed-from-store detection.
func waitForInventory(
	ctx context.Context,
	diags *diag.Diagnostics,
	conn *api.Client,
	maxWait types.Int64,
	storeId string,
	certAlias string,
	certData *api.GetCertificateResponse,
	certId int,
	isRemoval bool,
) (confirmed bool) {
	action := "deployment"
	actionTitle := "Deployment"
	preposition := "to"
	if isRemoval {
		action = "removal"
		actionTitle = "Removal"
		preposition = "from"
	}

	// Fire-and-forget: max_inventory_wait = 0 → skip all validation.
	if !maxWait.Null && !maxWait.Unknown && maxWait.Value == 0 {
		diags.AddWarning(
			fmt.Sprintf("%s verification skipped.", actionTitle),
			fmt.Sprintf(
				"Certificate %d was submitted for %s %s store %s but inventory verification was skipped (max_inventory_wait = 0).",
				certId, action, preposition, storeId,
			),
		)
		return
	}

	// Check whether the store has an inventory schedule. If not, warn and skip the
	// validation poll: the orchestrator cannot confirm the operation without running
	// inventory, and we cannot reliably trigger inventory after the management job
	// without a race. Configure an inventory schedule on the store to enable future
	// validation.
	hasInventorySchedule, storeReadErr := storeHasInventorySchedule(conn, storeId)
	if storeReadErr != nil {
		tflog.Warn(ctx, fmt.Sprintf("Could not read store %s to check inventory schedule: %s", storeId, storeReadErr.Error()))
		diags.AddWarning(
			fmt.Sprintf("Certificate %s submitted — could not verify inventory schedule.", action),
			fmt.Sprintf(
				"Certificate %d has been submitted for %s %s store %s, but the store's "+
					"inventory schedule could not be verified due to an API error: %s. "+
					"The provider will skip inventory validation for this apply.",
				certId, action, preposition, deploymentTargetLabel(storeId, certAlias), storeReadErr.Error(),
			),
		)
		return
	}
	if !hasInventorySchedule {
		if !isRemoval {
			// Create and Update share this wording (see updateWithoutInventoryScheduleWarning).
			summary, detail := updateWithoutInventoryScheduleWarning(certId, storeId, certAlias)
			diags.AddWarning(summary, detail)
			return
		}
		diags.AddWarning(
			"Certificate removal submitted without inventory schedule.",
			fmt.Sprintf(
				"Certificate %d has been submitted for removal from store %s, but the store "+
					"has no inventory schedule configured. The removal cannot be validated until the orchestrator "+
					"runs inventory. Configure a daily or immediate inventory schedule on the store in Keyfactor "+
					"Command to enable validation on future applies.",
				certId, deploymentTargetLabel(storeId, certAlias),
			),
		)
		return
	}

	// Compute deadline: null/unknown → indefinite (nil), >0 → bounded.
	var deadline *time.Time
	if !maxWait.Null && !maxWait.Unknown && maxWait.Value > 0 {
		t := time.Now().Add(time.Duration(maxWait.Value) * time.Second)
		deadline = &t
	}

	// Poll until confirmed, deadline reached, or error.
	var vErr error
	confirmed, vErr = pollInventory(ctx, conn, storeId, certAlias, certData, !isRemoval, 1000000, deadline)

	if vErr != nil {
		diags.AddError(
			fmt.Sprintf("Certificate %s validation error.", action),
			fmt.Sprintf(
				"Unknown error during validation of %s of certificate %d %s store %s: ",
				action, certId, preposition, deploymentTargetLabel(storeId, certAlias),
			)+vErr.Error(),
		)
		return
	}

	if !confirmed {
		if maxWait.Null || maxWait.Unknown {
			// Indefinite wait exhausted all iterations — hard failure (preserves old behavior).
			if isRemoval {
				diags.AddError(
					"Removal validation failed.",
					fmt.Sprintf(
						"Certificate %d was not removed from store %s inventory after exhausting all retry attempts.",
						certId, storeId,
					),
				)
			} else {
				diags.AddError(
					"Deployment validation failed.",
					fmt.Sprintf(
						"Certificate %d was not found in store %s inventory after exhausting all retry attempts.",
						certId, storeId,
					),
				)
			}
		} else {
			// User-defined timeout — warn, don't fail (user opted into this behavior).
			diags.AddWarning(
				fmt.Sprintf("%s verification timed out.", actionTitle),
				fmt.Sprintf(
					"Certificate %d was submitted for %s %s store %s but inventory confirmation was not received within %d seconds. The %s may still complete — run `terraform plan` to check.",
					certId, action, preposition, storeId, maxWait.Value, action,
				),
			)
		}
	}
	return confirmed
}

// addCertificateToStore adds certificate certId to each of the stores configured by stores. Note that stores is a list of
// map[string]interface{} and contains the required configuration for api.AddCertificateToStores().
func addCertificateToStore(
	ctx context.Context,
	conn *api.Client,
	jobParams map[string]string,
	plan *CommandCertificateDeployment,
) error {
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
	err := tryAddCertificateToStore(
		ctx,
		conn,
		config,
		certificateStoreRequest,
		implicitOverwrite,
		plan.CertificateId.Value,
		plan.StoreId.Value,
	)
	if err != nil {
		return err
	}

	tflog.Debug(
		ctx,
		fmt.Sprintf(
			"Successfully added certificate %v to Keyfactor store %v",
			plan.CertificateId.Value,
			plan.StoreId.Value,
		),
	)
	return nil
}

// Extracted helper function to avoid duplication.
func tryAddCertificateToStore(
	ctx context.Context,
	conn *api.Client,
	config *api.AddCertificateToStore,
	certificateStoreRequest *api.CertificateStore,
	implicitOverwrite bool,
	certificateId interface{},
	storeId interface{},
) error {
	resp, err := conn.AddCertificateToStores(config)
	ctx = tflog.SetField(ctx, "certificate_id", certificateId)
	ctx = tflog.SetField(ctx, "certificate_store_id", storeId)
	ctx = tflog.SetField(ctx, "certificate_alias", certificateStoreRequest.Alias)
	ctx = tflog.SetField(ctx, "implicit_overwrite", implicitOverwrite)

	if err == nil {
		tflog.Trace(ctx, fmt.Sprintf("Response from Keyfactor: %v", resp))
		return nil // No error, exit early
	}

	// Some store types (e.g. K8S TLS Secret) require Overwrite=true when an alias is provided
	// but also require the alias to already exist in the Command inventory. For new stores with
	// empty inventory the first call fails with "does not exist in certificate store". Previously
	// the code retried with Overwrite=false, which caused a confusing secondary error
	// ("Overwrite must be true") for store types that mandate Overwrite=true. The retry is
	// removed: return the original, more informative error directly.

	tflog.Error(ctx, fmt.Sprintf("Error adding certificate %v to Keyfactor store %v: %v", certificateId, storeId, err))
	return err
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
// are shared with pollInventory (wantPresent=false path).
func undeploymentStillPresent(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (bool, error) {
	return certificateInInventory(ctx, conn, storeId, certAlias, certObj, false)
}

// deploymentPresentInInventory performs a single inventory read and reports whether the
// certificate is present in the store: matched by alias, or by leaf certificate ID when
// no alias is set. Matching semantics are shared with pollInventory.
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

// storePresence is what deploymentStorePresence found for a deployment whose certificate still
// exists in Command.
type storePresence int

const (
	// storePresenceUnknown: nothing can be concluded (the store has no inventory schedule, so an empty
	// result cannot tell "removed out of band" from "not inventoried yet").
	storePresenceUnknown storePresence = iota
	// storePresenceShown: the certificate's Locations or the store inventory list it in the store/alias.
	storePresenceShown
	// storePresenceAbsent: the store has an inventory schedule and neither Locations nor the inventory
	// list the certificate in the store/alias. Whether that is drift depends on whether the deployment
	// was ever confirmed (see deploymentInventoryConfirmed).
	storePresenceAbsent
)

// deploymentInventoryConfirmed reports whether inventory has shown this deployment's certificate in its
// store at least once (state attribute inventory_confirmed). Null or unknown (a state written by a
// provider version without the attribute) is not confirmed.
func deploymentInventoryConfirmed(state CommandCertificateDeployment) bool {
	v := state.InventoryConfirmed
	return !v.Null && !v.Unknown && v.Value
}

// deploymentRemovedFromStore reports whether a deployment that inventory has CONFIRMED is no longer in its
// store (drift). It is deploymentStorePresence reduced to a bool; Read itself uses the three-way result
// because it must also record the first confirmation, and must not report a never-confirmed deployment as
// removed.
func deploymentRemovedFromStore(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (bool, error) {
	presence, err := deploymentStorePresence(ctx, conn, storeId, certAlias, certObj)
	return presence == storePresenceAbsent, err
}

// deploymentStorePresence looks for a deployment whose certificate still exists in Command in its store.
// It returns storePresenceAbsent only on positive evidence.
//
// Presence source: the certificate's Locations (already fetched by Read, no extra call) are the fast
// path for "still deployed". Only when Locations do not list the store/alias is anything else
// consulted, in this order:
//
//  1. The store's inventory schedule. Command updates Locations and the store inventory only when the
//     orchestrator has run an inventory job. Create validates a new deployment against the inventory
//     only when the store has a schedule (without one it submits the job and returns), and a store
//     without a schedule is never refreshed on its own. For such a store an empty result cannot tell
//     "removed out of band" from "not inventoried yet", and treating it as removed would make every
//     apply redeploy, so no verdict is given (storePresenceUnknown).
//  2. The store inventory itself, with the same matching Create/Update use to validate a deployment
//     (deploymentPresentInInventory). Locations are derived data and can lag or differ in alias
//     normalisation from the inventory Create validated against, so a Locations miss alone is never
//     enough: a just-created deployment is kept even if Locations have not caught up.
//
// Absence is only DRIFT for a deployment that inventory had confirmed (inventory_confirmed): Create
// returns before the inventory shows the certificate when max_inventory_wait is 0 or its bounded wait
// times out, and a Read in that window must not report the deployment as removed and have the next apply
// submit it again. The caller applies that rule; this function only reports what is there.
//
// Any read failure is returned as an error and the caller keeps the prior state.
func deploymentStorePresence(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
) (storePresence, error) {
	if certificateLocatedInStore(certObj, storeId, certAlias) {
		return storePresenceShown, nil
	}
	hasSchedule, schedErr := storeHasInventorySchedule(conn, storeId)
	if schedErr != nil {
		return storePresenceUnknown, schedErr
	}
	if !hasSchedule {
		tflog.Warn(ctx, fmt.Sprintf(
			"Certificate %v is not listed for store %s, but the store has no inventory schedule, so the absence cannot be "+
				"told from a store that was never inventoried; not reporting drift", certObj.Id, storeId))
		return storePresenceUnknown, nil
	}
	present, invErr := deploymentPresentInInventory(ctx, conn, storeId, certAlias, certObj)
	if invErr != nil {
		return storePresenceUnknown, invErr
	}
	if present {
		tflog.Debug(ctx, fmt.Sprintf(
			"Certificate %v is in the inventory of store %s although its Locations do not list it yet", certObj.Id, storeId))
		return storePresenceShown, nil
	}
	return storePresenceAbsent, nil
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

// pollSleepDuration returns how long pollInventory should sleep before its next
// poll: retryDelaySeconds, clamped so the sleep never extends past deadline
// (when one is set). Without the clamp a poll that starts just before the
// deadline would sleep a full retry delay (up to 60 s) beyond max_inventory_wait.
// Returns 0 when the deadline has already passed.
func pollSleepDuration(retryDelaySeconds int, deadline *time.Time) time.Duration {
	d := time.Duration(retryDelaySeconds) * time.Second
	if deadline == nil {
		return d
	}
	if remaining := time.Until(*deadline); remaining < d {
		d = remaining
	}
	if d < 0 {
		d = 0
	}
	return d
}

// pollInventory polls the store inventory until the desired state is reached or the
// deadline/maxIterations is exhausted.
//
// When wantPresent is true (deploy path): polls until the certificate appears in inventory.
// When wantPresent is false (undeploy path): polls until the certificate is gone from inventory.
//
// Returns (true, nil) when the desired state is confirmed.
// Returns (false, nil) when the deadline or all iterations are exhausted without confirmation —
// callers should treat this as a timeout and emit a warning.
// Returns (false, err) if a context cancellation or inventory read error occurred.
func pollInventory(
	ctx context.Context,
	conn *api.Client,
	storeId string,
	certAlias string,
	certObj *api.GetCertificateResponse,
	wantPresent bool,
	maxIterations int,
	deadline *time.Time,
) (bool, error) {
	if wantPresent {
		tflog.Debug(ctx, fmt.Sprintf("Validating Keyfactor Command store %v inventory has been updated with %s", storeId, certAlias))
	} else {
		tflog.Debug(ctx, fmt.Sprintf("Validating Keyfactor Command store %v inventory has removed %s", storeId, certAlias))
	}
	retryDelay := 2
	for i := 0; i < maxIterations; i++ {
		if deadline != nil && time.Now().After(*deadline) {
			return false, nil // deadline reached
		}
		var present bool
		var invErr error
		if wantPresent {
			present, invErr = deploymentPresentInInventory(ctx, conn, storeId, certAlias, certObj)
		} else {
			present, invErr = undeploymentStillPresent(ctx, conn, storeId, certAlias, certObj)
		}
		if invErr != nil {
			return false, invErr
		}
		// Success condition: present matches wantPresent (deploy) or absent (!present) matches !wantPresent (undeploy).
		if present == wantPresent {
			return true, nil
		}
		// Skip sleep on the last iteration — there is no subsequent poll.
		if i == maxIterations-1 {
			break
		}
		if wantPresent {
			tflog.Debug(ctx, fmt.Sprintf("Certificate %s not found in Keyfactor store %v. Retrying in %v seconds", certAlias, storeId, retryDelay))
		} else {
			tflog.Debug(ctx, fmt.Sprintf(
				"Certificate '%s'(%v) found in Keyfactor Command store '%s'(%v). Retrying in %v seconds",
				certObj.Thumbprint, certObj.Id, certAlias, storeId, retryDelay,
			))
		}
		select {
		case <-time.After(pollSleepDuration(retryDelay, deadline)):
			// continue polling
		case <-ctx.Done():
			return false, ctx.Err()
		}
		retryDelay *= 2
		if retryDelay > 60 {
			retryDelay = 60
		}
	}
	return false, nil // all iterations exhausted
}

// removeCertificateAliasFromStore schedules a job to remove certId from each of the given
// stores. It returns the certificate context, which callers use for undeployment validation.
func removeCertificateAliasFromStore(
	conn *api.Client,
	certificateStores *[]api.CertificateStore,
	certId int,
) (*api.GetCertificateResponse, error) {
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
		return nil, cerErr
	}

	_, err := conn.RemoveCertificateFromStores(config)
	if err != nil {
		return certificateData, err
	}

	return certificateData, nil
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
