package keyfactor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	kfsdk "github.com/Keyfactor/keyfactor-go-client-sdk/v25"
	kfv1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type resourceEnrollmentPatternRoleBindingType struct{}

func (r resourceEnrollmentPatternRoleBindingType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		MarkdownDescription: `
Binds a single security role to an enrollment pattern using the "/EnrollmentPatterns" API.

Use one ` + "`keyfactor_enrollment_pattern_role_binding`" + ` resource per (enrollment pattern, role) pair. This resource uses a GET-modify-PUT-verify retry loop to manage role membership alongside other bindings on the same pattern (see the concurrency note: the loop narrows the lost-update window, it does not remove it).

~> **Important:** Enrollment Patterns and this resource are only available in Keyfactor Command v25.0+

~> **Concurrency note:** Command's enrollment pattern PUT endpoint replaces the full role list atomically at the server; there is no per-role sub-endpoint. This resource uses a GET-modify-PUT-verify retry loop (up to ` + fmt.Sprint(reconcileMaxAttempts) + ` attempts with jittered backoff) to reduce — but not eliminate — the lost-update window when two bindings for the same pattern are applied concurrently. For best results, avoid running more than one ` + "`terraform apply`" + ` concurrently against the same enrollment pattern.

~> **Limitation (removing a role):** removal reads the pattern, removes the role, PUTs the whole pattern back, then reads it again to verify. If another writer's PUT, based on an older copy of the pattern, lands after that verify read, it can put the removed role back. Terraform still reports success and drops the binding from state, so the role keeps access to the pattern without Terraform knowing. To avoid this, don't manage one pattern's roles from both ` + "`keyfactor_enrollment_pattern.associated_role_names`" + ` and ` + "`keyfactor_enrollment_pattern_role_binding`" + ` resources, and don't run concurrent applies that change the same pattern's roles. After removing access, re-run ` + "`terraform plan`" + ` (or ` + "`terraform apply`" + `), or check the pattern's roles in Command.
`,
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Composite key `<enrollment_pattern_name>//<role_name>` (the enrollment pattern name, two slashes, the role name), stable across imports.",
			},
			"enrollment_pattern_name": {
				Type:          types.StringType,
				Required:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Name of the enrollment pattern to bind the role to. Changing this value forces a new resource.",
			},
			"role_name": {
				Type:          types.StringType,
				Required:      true,
				PlanModifiers: []tfsdk.AttributePlanModifier{tfsdk.RequiresReplace()},
				Description:   "Name of the security role to bind. Changing this value forces a new resource.",
			},
		},
	}, nil
}

func (r resourceEnrollmentPatternRoleBindingType) NewResource(_ context.Context, p tfsdk.Provider) (tfsdk.Resource, diag.Diagnostics) {
	return resourceEnrollmentPatternRoleBinding{p: *(p.(*provider))}, nil
}

type resourceEnrollmentPatternRoleBinding struct {
	p provider
}

func (r resourceEnrollmentPatternRoleBinding) Create(
	ctx context.Context,
	request tfsdk.CreateResourceRequest,
	response *tfsdk.CreateResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPatternRoleBinding.Create")

	ok := checkIfProviderIsConfigured(r.p, &response.Diagnostics)
	if !ok {
		return
	}

	tflog.Info(ctx, "Create called on enrollment pattern role binding resource")

	plan, ok := getPlan[EnrollmentPatternRoleBinding](ctx, &request.Plan, &response.Diagnostics)
	if !ok {
		return
	}

	patternName := plan.EnrollmentPatternName.Value
	roleName := plan.RoleName.Value

	tflog.SetField(ctx, "enrollment_pattern_name", patternName)
	tflog.SetField(ctx, "role_name", roleName)
	tflog.Debug(ctx, fmt.Sprintf("Creating enrollment pattern role binding: pattern=%q role=%q", patternName, roleName))

	// Resolve the pattern name to an ID once (outside the retry loop; the
	// ID is stable and looking it up on every retry wastes a round-trip).
	LogFunctionCall(ctx, "getEnrollmentPatternByName")
	foundPattern, err := getEnrollmentPatternByName(ctx, r.p.sdkClient, patternName)
	LogFunctionReturned(ctx, "getEnrollmentPatternByName")
	if err != nil {
		response.Diagnostics.AddError(
			"Error resolving enrollment pattern by name.",
			fmt.Sprintf("Could not find enrollment pattern %q: %s", patternName, err.Error()),
		)
		return
	}
	patternID := foundPattern.GetId()

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	// GET-modify-PUT-verify retry loop: Command's enrollment pattern PUT
	// endpoint replaces the full AssociatedRoles list (no atomic per-role
	// sub-endpoint exists -- confirmed by inspection of the v25 SDK's
	// EnrollmentPatternApi method list). Two concurrent Create calls on the
	// same pattern can both GET before either PUTs; the second PUT wins and
	// silently drops the first call's addition. reconcileWithRetry detects
	// this via the verify GET and retries with jittered backoff.
	created, lastErr := reconcileWithRetry(ctx, func(attempt int) (reconcileOutcome, error, time.Duration) {
		currentResp, httpResp, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp, "initial GET"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on initial GET"), retryDelay
			}
			if httpResp != nil && httpResp.StatusCode == 404 {
				response.Diagnostics.AddError(
					"Enrollment pattern not found.",
					fmt.Sprintf("Enrollment pattern %q (ID %d) no longer exists.", patternName, patternID),
				)
			} else {
				response.Diagnostics.AddError(
					"Error reading enrollment pattern.",
					fmt.Sprintf("Could not read enrollment pattern %q (ID %d): %s", patternName, patternID, err.Error()),
				)
			}
			return reconcileFatal, nil, 0
		}

		// Idempotency: if the role is already present, nothing left to do.
		if enrollmentPatternHasRole(currentResp, roleName) {
			tflog.Debug(ctx, fmt.Sprintf("Role %q already present on enrollment pattern %q -- skipping PUT", roleName, patternName))
			return reconcileDone, nil, 0
		}

		// Add the role to the current list.
		currentRoles := extractEnrollmentPatternRoleNames(currentResp)
		newRoles := append(currentRoles, roleName) //nolint:gocritic // intentional append-to-external slice

		// Build a full update request preserving all other fields.
		// Override AssociatedRoleNames with the newly computed list so
		// buildEnrollmentPatternUpdateRequest sends it verbatim.
		epState := enrollmentPatternResponseToState(currentResp)
		roleElems := make([]attr.Value, 0, len(newRoles))
		for _, r := range newRoles {
			roleElems = append(roleElems, types.String{Value: r})
		}
		epState.AssociatedRoleNames = types.Set{Elems: roleElems, ElemType: types.StringType}
		updateBody := buildEnrollmentPatternUpdateRequest(ctx, epState)

		tflog.Debug(ctx, fmt.Sprintf("Calling remote server to add role %q to enrollment pattern %q (attempt %d)...", roleName, patternName, attempt))

		_, httpResp2, err := patternApi.NewUpdateEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			EnrollmentPatternsEnrollmentPatternRequest(updateBody).
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp2, "PUT"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on PUT"), retryDelay
			}
			if is409, retryDelay, conflictErr := check409(httpResp2, "PUT"); is409 {
				return reconcileRetry, conflictErr, retryDelay
			}
			if is5xx, retryDelay, serverErr := check5xx(httpResp2, "PUT"); is5xx {
				return reconcileRetry, serverErr, retryDelay
			}
			if httpResp2 != nil && httpResp2.StatusCode == 404 {
				response.Diagnostics.AddError(
					"Enrollment pattern not found during update.",
					fmt.Sprintf("Enrollment pattern %q (ID %d) disappeared during role binding creation.", patternName, patternID),
				)
				return reconcileFatal, nil, 0
			}
			var body []byte
			if httpResp2 != nil {
				body, _ = io.ReadAll(httpResp2.Body)
				httpResp2.Body.Close()
			}
			response.Diagnostics.AddError(
				"Error updating enrollment pattern.",
				fmt.Sprintf("Could not add role %q to enrollment pattern %q: %s. Details: %s", roleName, patternName, err.Error(), string(body)),
			)
			return reconcileFatal, nil, 0
		}

		// Verify: a fresh GET confirms the change stuck and wasn't clobbered
		// by a concurrent writer whose PUT landed between our PUT and now.
		verifyResp, httpResp3, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp3, "verify GET"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on verify GET"), retryDelay
			}
			if httpResp3 != nil && httpResp3.StatusCode == 404 {
				response.Diagnostics.AddError(
					"Enrollment pattern not found during verification.",
					fmt.Sprintf("Enrollment pattern %q (ID %d) disappeared during role binding verification.", patternName, patternID),
				)
			} else {
				response.Diagnostics.AddError(
					"Error verifying enrollment pattern role binding.",
					fmt.Sprintf("Could not verify addition of role %q to enrollment pattern %q: %s", roleName, patternName, err.Error()),
				)
			}
			return reconcileFatal, nil, 0
		}

		if enrollmentPatternHasRole(verifyResp, roleName) {
			return reconcileDone, nil, 0
		}

		return reconcileRetry, fmt.Errorf("role %q was not present on enrollment pattern %q after PUT+verify (attempt %d) -- a concurrent writer likely overwrote it", roleName, patternName, attempt), 0
	})

	if !created && !response.Diagnostics.HasError() {
		summary, detail := reconcileFailureDiagnostic(
			"creating enrollment pattern role binding",
			fmt.Sprintf("add role %q to enrollment pattern %q", roleName, patternName),
			"pattern's roles", lastErr)
		response.Diagnostics.AddError(summary, detail)
		return
	}
	if !created {
		return
	}

	result := EnrollmentPatternRoleBinding{
		ID:                    types.String{Value: fmt.Sprintf("%s//%s", patternName, roleName)},
		EnrollmentPatternName: types.String{Value: patternName},
		RoleName:              types.String{Value: roleName},
	}

	tflog.Debug(ctx, fmt.Sprintf("Enrollment pattern role binding created: pattern=%q role=%q", patternName, roleName))

	ok = updateState(ctx, &response.State, &response.Diagnostics, result)
	if !ok {
		return
	}

	LogFunctionExit(ctx, "resourceEnrollmentPatternRoleBinding.Create")
	tflog.Info(ctx, "Enrollment pattern role binding created successfully.")
}

func (r resourceEnrollmentPatternRoleBinding) Read(
	ctx context.Context,
	request tfsdk.ReadResourceRequest,
	response *tfsdk.ReadResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPatternRoleBinding.Read")
	tflog.Info(ctx, "Read called on enrollment pattern role binding resource")

	state, ok := getState[EnrollmentPatternRoleBinding](ctx, &request.State, &response.Diagnostics)
	if !ok {
		return
	}

	patternName := state.EnrollmentPatternName.Value
	roleName := state.RoleName.Value

	tflog.SetField(ctx, "enrollment_pattern_name", patternName)
	tflog.SetField(ctx, "role_name", roleName)

	// Resolve by name on every Read: the name is the stable key practitioners
	// hold, and it doubles as the drift-detection mechanism (if the pattern
	// was renamed or deleted out-of-band, Read removes this binding from state
	// rather than silently leaving stale state behind).
	LogFunctionCall(ctx, "lookupEnrollmentPatternForBinding")
	foundPattern, err := lookupEnrollmentPatternForBinding(ctx, r.p.sdkClient, patternName)
	LogFunctionReturned(ctx, "lookupEnrollmentPatternForBinding")
	if err != nil {
		if errors.Is(err, errEnrollmentPatternNotListed) {
			// Command's list of patterns has none with this name (deleted or
			// renamed out-of-band) -- remove from state.
			tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %q not found; removing role binding from state: %s", patternName, err.Error()))
			response.State.RemoveResource(ctx)
			return
		}
		// Any other failure, including an HTTP 404 from the list endpoint, says
		// nothing about the pattern -- surface it so Terraform retries on the
		// next plan/apply instead of silently orphaning this binding in state.
		response.Diagnostics.AddError(
			"Error reading enrollment pattern.",
			fmt.Sprintf("Could not read enrollment pattern %q: %s", patternName, err.Error()),
		)
		return
	}

	if !enrollmentPatternHasRole(foundPattern, roleName) {
		// Role is no longer associated (removed out-of-band) -- remove from state.
		tflog.Info(ctx, fmt.Sprintf("Role %q no longer present on enrollment pattern %q; removing binding from state", roleName, patternName))
		response.State.RemoveResource(ctx)
		return
	}

	tflog.Debug(ctx, "Enrollment pattern role binding confirmed present on server")

	// State is unchanged -- just confirm it's still correct.
	result := EnrollmentPatternRoleBinding{
		ID:                    types.String{Value: fmt.Sprintf("%s//%s", patternName, roleName)},
		EnrollmentPatternName: types.String{Value: patternName},
		RoleName:              types.String{Value: roleName},
	}

	ok = updateState(ctx, &response.State, &response.Diagnostics, result)
	if !ok {
		return
	}

	LogFunctionExit(ctx, "resourceEnrollmentPatternRoleBinding.Read")
	tflog.Debug(ctx, "Enrollment pattern role binding resource read successfully.")
}

func (r resourceEnrollmentPatternRoleBinding) Update(
	ctx context.Context,
	request tfsdk.UpdateResourceRequest,
	response *tfsdk.UpdateResourceResponse,
) {
	// All attributes are ForceNew -- any change destroys and re-creates.
	// NOOP.
}

func (r resourceEnrollmentPatternRoleBinding) Delete(
	ctx context.Context,
	request tfsdk.DeleteResourceRequest,
	response *tfsdk.DeleteResourceResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPatternRoleBinding.Delete")
	tflog.Info(ctx, "Delete called on enrollment pattern role binding resource")

	state, ok := getState[EnrollmentPatternRoleBinding](ctx, &request.State, &response.Diagnostics)
	if !ok {
		return
	}

	patternName := state.EnrollmentPatternName.Value
	roleName := state.RoleName.Value

	tflog.SetField(ctx, "enrollment_pattern_name", patternName)
	tflog.SetField(ctx, "role_name", roleName)
	tflog.Debug(ctx, fmt.Sprintf("Deleting enrollment pattern role binding: pattern=%q role=%q", patternName, roleName))

	// Resolve the pattern name to an ID once before the retry loop.
	LogFunctionCall(ctx, "lookupEnrollmentPatternForBinding")
	foundPattern, err := lookupEnrollmentPatternForBinding(ctx, r.p.sdkClient, patternName)
	LogFunctionReturned(ctx, "lookupEnrollmentPatternForBinding")
	if err != nil {
		if errors.Is(err, errEnrollmentPatternNotListed) {
			// Command's list of patterns has none with this name -- the
			// binding is already gone.
			tflog.Info(ctx, fmt.Sprintf("Enrollment pattern %q not found during delete; treating as already removed: %s", patternName, err.Error()))
			return
		}
		// Any other failure, including an HTTP 404 from the list endpoint, says
		// nothing about the pattern -- surface it so Terraform reports failure
		// instead of silently claiming the resource was deleted.
		response.Diagnostics.AddError(
			"Error resolving enrollment pattern during delete.",
			fmt.Sprintf("Could not look up enrollment pattern %q: %s", patternName, err.Error()),
		)
		return
	}
	patternID := foundPattern.GetId()

	patternApi := r.p.sdkClient.V1.EnrollmentPatternApi

	// GET-modify-PUT-verify retry loop -- see Create()'s identical loop for
	// the full rationale. Mirrors the claim association resource's Delete shape.
	deleted, lastErr := reconcileWithRetry(ctx, func(attempt int) (reconcileOutcome, error, time.Duration) {
		currentResp, httpResp, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp, "initial GET"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on initial GET"), retryDelay
			}
			if httpResp != nil && httpResp.StatusCode == http.StatusNotFound {
				response.Diagnostics.AddError(
					"Enrollment pattern answered 404 during role removal.",
					enrollmentPatternUnconfirmed404Detail("GET", patternName, patternID, roleName, err, httpResp),
				)
				return reconcileFatal, nil, 0
			}
			response.Diagnostics.AddError(
				"Error reading enrollment pattern.",
				fmt.Sprintf("Could not read enrollment pattern %q (ID %d) before role removal: %s", patternName, patternID, err.Error()),
			)
			return reconcileFatal, nil, 0
		}

		// Idempotency: if the role is already absent, nothing left to do.
		if !enrollmentPatternHasRole(currentResp, roleName) {
			tflog.Debug(ctx, fmt.Sprintf("Role %q already absent from enrollment pattern %q -- skipping PUT", roleName, patternName))
			return reconcileDone, nil, 0
		}

		// Remove the role from the current list. Use case-insensitive
		// comparison to match the same normalisation applied by
		// enrollmentPatternHasRole: if Command stored "Admin" and the
		// practitioner wrote "admin", an exact-match filter would leave the
		// role in the list and the verify step would see it as still present.
		currentRoles := extractEnrollmentPatternRoleNames(currentResp)
		newRoles := make([]string, 0, len(currentRoles))
		for _, r := range currentRoles {
			if !strings.EqualFold(r, roleName) {
				newRoles = append(newRoles, r)
			}
		}

		// Build a full update request preserving all other fields.
		// Override AssociatedRoleNames with the newly computed list so
		// buildEnrollmentPatternUpdateRequest sends it verbatim.
		epState := enrollmentPatternResponseToState(currentResp)
		roleElems := make([]attr.Value, 0, len(newRoles))
		for _, r := range newRoles {
			roleElems = append(roleElems, types.String{Value: r})
		}
		epState.AssociatedRoleNames = types.Set{Elems: roleElems, ElemType: types.StringType}
		updateBody := buildEnrollmentPatternUpdateRequest(ctx, epState)

		tflog.Debug(ctx, fmt.Sprintf("Calling remote server to remove role %q from enrollment pattern %q (attempt %d)...", roleName, patternName, attempt))

		_, httpResp2, err := patternApi.NewUpdateEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			EnrollmentPatternsEnrollmentPatternRequest(updateBody).
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp2, "PUT"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on PUT"), retryDelay
			}
			if is409, retryDelay, conflictErr := check409(httpResp2, "PUT"); is409 {
				return reconcileRetry, conflictErr, retryDelay
			}
			if is5xx, retryDelay, serverErr := check5xx(httpResp2, "PUT"); is5xx {
				return reconcileRetry, serverErr, retryDelay
			}
			if httpResp2 != nil && httpResp2.StatusCode == http.StatusNotFound {
				response.Diagnostics.AddError(
					"Enrollment pattern answered 404 during role removal.",
					enrollmentPatternUnconfirmed404Detail("PUT", patternName, patternID, roleName, err, httpResp2),
				)
				return reconcileFatal, nil, 0
			}
			var body []byte
			if httpResp2 != nil {
				body, _ = io.ReadAll(httpResp2.Body)
				httpResp2.Body.Close()
			}
			response.Diagnostics.AddError(
				"Error updating enrollment pattern.",
				fmt.Sprintf("Could not remove role %q from enrollment pattern %q: %s. Details: %s", roleName, patternName, err.Error(), string(body)),
			)
			return reconcileFatal, nil, 0
		}

		// Verify the change stuck.
		verifyResp, httpResp3, err := patternApi.NewGetEnrollmentPatternsByIdRequest(ctx, patternID).
			XKeyfactorRequestedWith("APIClient").
			XKeyfactorApiVersion("1").
			Execute()
		if err != nil {
			if is429, retryDelay := check429(httpResp3, "verify GET"); is429 {
				return reconcileRetry, fmt.Errorf("server returned 429 Too Many Requests on verify GET"), retryDelay
			}
			if httpResp3 != nil && httpResp3.StatusCode == http.StatusNotFound {
				response.Diagnostics.AddError(
					"Enrollment pattern answered 404 during role removal.",
					enrollmentPatternUnconfirmed404Detail("verify GET", patternName, patternID, roleName, err, httpResp3),
				)
				return reconcileFatal, nil, 0
			}
			response.Diagnostics.AddError(
				"Error verifying enrollment pattern role removal.",
				fmt.Sprintf("Could not verify removal of role %q from enrollment pattern %q: %s", roleName, patternName, err.Error()),
			)
			return reconcileFatal, nil, 0
		}

		if !enrollmentPatternHasRole(verifyResp, roleName) {
			tflog.Debug(ctx, "Enrollment pattern role binding deleted successfully.")
			return reconcileDone, nil, 0
		}

		return reconcileRetry, fmt.Errorf("role %q was still present on enrollment pattern %q after PUT+verify (attempt %d) -- a concurrent writer likely reverted this change", roleName, patternName, attempt), 0
	})

	if !deleted && !response.Diagnostics.HasError() {
		summary, detail := reconcileFailureDiagnostic(
			"deleting enrollment pattern role binding",
			fmt.Sprintf("remove role %q from enrollment pattern %q", roleName, patternName),
			"pattern's roles", lastErr)
		response.Diagnostics.AddError(summary, detail)
	}

	LogFunctionExit(ctx, "resourceEnrollmentPatternRoleBinding.Delete")
}

// ImportState imports a role binding by its composite ID "<patternName>//<roleName>".
// The "//" delimiter avoids ambiguity when the pattern name contains a colon
// (e.g. "Dept:Finance"). Run: terraform import keyfactor_enrollment_pattern_role_binding.x 'PatternName//RoleName'
func (r resourceEnrollmentPatternRoleBinding) ImportState(
	ctx context.Context,
	request tfsdk.ImportResourceStateRequest,
	response *tfsdk.ImportResourceStateResponse,
) {
	LogFunctionEntry(ctx, "resourceEnrollmentPatternRoleBinding.ImportState")
	tflog.Info(ctx, "ImportState called on enrollment pattern role binding resource")

	// Split on the LAST occurrence of "//" so that pattern names containing "//"
	// (e.g. "Dept//Finance") are preserved intact. The role name is assumed to
	// never contain "//" — that is the invariant the delimiter was chosen to satisfy.
	const sep = "//"
	idx := strings.LastIndex(request.ID, sep)
	if idx == -1 {
		response.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected import ID in format '<enrollmentPatternName>//<roleName>', got %q.", request.ID),
		)
		return
	}
	patternName := request.ID[:idx]
	roleName := request.ID[idx+len(sep):]
	if patternName == "" || roleName == "" {
		response.Diagnostics.AddError(
			"Invalid import ID",
			fmt.Sprintf("Expected import ID in format '<enrollmentPatternName>//<roleName>', got %q.", request.ID),
		)
		return
	}

	tflog.SetField(ctx, "enrollment_pattern_name", patternName)
	tflog.SetField(ctx, "role_name", roleName)

	// Verify the binding exists on the server before importing.
	LogFunctionCall(ctx, "getEnrollmentPatternByName")
	foundPattern, err := getEnrollmentPatternByName(ctx, r.p.sdkClient, patternName)
	LogFunctionReturned(ctx, "getEnrollmentPatternByName")
	if err != nil {
		response.Diagnostics.AddError(
			"Error importing enrollment pattern role binding.",
			fmt.Sprintf("Could not find enrollment pattern %q: %s", patternName, err.Error()),
		)
		return
	}

	if !enrollmentPatternHasRole(foundPattern, roleName) {
		response.Diagnostics.AddError(
			"Role binding not found.",
			fmt.Sprintf("Role %q is not associated with enrollment pattern %q in Keyfactor Command.", roleName, patternName),
		)
		return
	}

	result := EnrollmentPatternRoleBinding{
		ID:                    types.String{Value: fmt.Sprintf("%s//%s", patternName, roleName)},
		EnrollmentPatternName: types.String{Value: patternName},
		RoleName:              types.String{Value: roleName},
	}

	LogFunctionExit(ctx, "resourceEnrollmentPatternRoleBinding.ImportState")
	diags := response.State.Set(ctx, &result)
	response.Diagnostics.Append(diags...)
}

// errEnrollmentPatternNotListed is returned (wrapped with %w) by lookupEnrollmentPatternForBinding when Command's
// list of enrollment patterns (GET /EnrollmentPatterns?QueryString=) answered successfully and holds no pattern
// with the name, not even case-insensitively. It is the only lookup result Read and Delete treat as "the pattern
// is gone". Command answers a query for a missing name with 200 and an empty list, never with a 404, so an HTTP
// error from that endpoint says nothing about the pattern: a 404 there comes from a proxy or a wrong API path,
// and its error text ("404 Not Found") would satisfy isNotFoundError, which is why text matching is not used.
var errEnrollmentPatternNotListed = errors.New("enrollment pattern not found")

// lookupEnrollmentPatternForBinding resolves patternName through Command's list of enrollment patterns, the same
// query getEnrollmentPatternByName sends, and picks the match with selectByExactName. It returns
// errEnrollmentPatternNotListed (wrapped) only when the list holds no pattern with that name; an HTTP or transport
// failure is returned unchanged, and an ambiguous name keeps selectByExactName's ambiguity error, so neither can
// be mistaken for a deleted pattern.
func lookupEnrollmentPatternForBinding(
	ctx context.Context,
	apiClient *kfsdk.APIClient,
	patternName string,
) (*kfv1.EnrollmentPatternsEnrollmentPatternResponse, error) {
	tflog.Debug(ctx, fmt.Sprintf("Looking up enrollment pattern %q for its role binding", patternName))

	patterns, _, err := apiClient.V1.EnrollmentPatternApi.
		NewGetEnrollmentPatternsRequest(ctx).
		QueryString(fmt.Sprintf("((Name -eq %s))", pqlQuote(patternName))).
		Execute()
	if err != nil {
		return nil, err
	}

	nameOf := func(p kfv1.EnrollmentPatternsEnrollmentPatternResponse) string { return p.GetName() }
	found, selErr := selectByExactName("enrollment pattern", patternName, patterns, nameOf)
	if selErr == nil {
		return found, nil
	}
	for _, p := range patterns {
		if strings.EqualFold(nameOf(p), patternName) {
			// Several patterns carry the name: not a missing pattern.
			return nil, selErr
		}
	}
	return nil, fmt.Errorf("%w: Command lists no enrollment pattern named %q (%d candidate(s) returned)",
		errEnrollmentPatternNotListed, patternName, len(patterns))
}

// enrollmentPatternUnconfirmed404Detail is the error detail for an HTTP 404 from a by-ID request for the pattern
// (GET, PUT or verify GET of /EnrollmentPatterns/{id}) while Delete removes a role from it. Command's own
// not-found answer for that endpoint has not been recorded, so a 404 there cannot be told apart from a proxy's
// or a wrong API path's 404 and does not confirm the pattern is gone. Delete therefore fails and keeps the
// binding in the state; once the pattern really is gone, the next refresh drops the binding (Read relies on the
// list lookup, which reports a missing pattern as an empty list).
func enrollmentPatternUnconfirmed404Detail(step, patternName string, patternID int32, roleName string, err error, httpResp *http.Response) string {
	detail := commandErrorDetail(readErrorResponseBody(httpResp))
	if detail == "" && err != nil {
		detail = err.Error()
	}
	return fmt.Sprintf(
		"The %s of enrollment pattern %q (ID %d) answered HTTP 404 (%s) while removing role %q from it. "+
			"Command's list of enrollment patterns still held the pattern, and a 404 from this endpoint does not confirm "+
			"the pattern is gone (a proxy or a wrong API path answers the same way), so the role binding is kept in the state. "+
			"If the pattern was deleted, the next refresh removes the binding from the state once Command no longer lists the pattern.",
		step, patternName, patternID, detail, roleName,
	)
}
