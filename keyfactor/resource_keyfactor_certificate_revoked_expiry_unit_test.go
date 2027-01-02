package keyfactor

import (
	"context"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// revoke makes the fake Command report the certificate as revoked.
func revoke(r *api.GetCertificateResponse) {
	r.RevocationEffDate = "2026-01-02T03:04:05Z"
	r.RevocationReason = 1
}

// The resource's refresh used the same checkCertDiags, so a revoked certificate refreshed as is_expired = false
// however long ago its validity had ended.
func TestUnitCertificateResourceRead_RevokedCertificateReportsExpiry(t *testing.T) {
	t.Run("revoked and expired", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
		f.adjustGet = revoke
		resp, out := f.readResource(t, certResourceState("PEM", "", ""))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.IsRevoked.Value, "is_revoked")
		assert.True(t, out.IsExpired.Value, "is_expired")
	})

	t.Run("revoked and still valid", func(t *testing.T) {
		f := newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(365*24*time.Hour))
		f.adjustGet = revoke
		resp, out := f.readResource(t, certResourceState("PEM", "", ""))

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.True(t, out.IsRevoked.Value, "is_revoked")
		assert.False(t, out.IsExpired.Value, "is_expired")
	})
}

// planAttribute runs the schema's plan modifiers for one attribute the way the framework does, starting from
// an Unknown planned value, and returns the planned value.
func planAttribute(t *testing.T, schema tfsdk.Schema, name string, config, plan, prior CommandCertificate) attr.Value {
	t.Helper()
	ctx := context.Background()
	cfgState, planState, priorState := stateWith(t, schema, config), stateWith(t, schema, plan), stateWith(t, schema, prior)

	var attrConfig, attrPlan, attrState attr.Value
	require.False(t, cfgState.GetAttribute(ctx, path.Root(name), &attrConfig).HasError())
	require.False(t, planState.GetAttribute(ctx, path.Root(name), &attrPlan).HasError())
	require.False(t, priorState.GetAttribute(ctx, path.Root(name), &attrState).HasError())

	a, ok := schema.Attributes[name]
	require.True(t, ok, "attribute %s", name)
	for _, m := range a.PlanModifiers {
		req := tfsdk.ModifyAttributePlanRequest{
			AttributePath:   path.Root(name),
			Config:          tfsdk.Config{Schema: schema, Raw: cfgState.Raw},
			State:           priorState,
			Plan:            tfsdk.Plan{Schema: schema, Raw: planState.Raw},
			AttributeConfig: attrConfig,
			AttributeState:  attrState,
			AttributePlan:   attrPlan,
		}
		resp := &tfsdk.ModifyAttributePlanResponse{AttributePlan: attrPlan}
		m.Modify(ctx, req, resp)
		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		attrPlan = resp.AttributePlan
	}
	return attrPlan
}

// A revoked and expired certificate used to be stored with is_expired = false. Now that a refresh reports it
// as true, the plan must carry that value forward and Update must report the same one: a plan that said
// false while Update returned true (or the other way round) is "Provider produced inconsistent result after
// apply". (This does not assert on RequiresReplace: with this framework version the RequiresReplaceIf on the
// two attributes never fires, because both are Computed with a null config.)
func TestUnitCertificateResourceUpdate_RevokedExpiredCertificateIsConsistent(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	f := newFakeCertLookupCommandValidity(t, time.Now().Add(-48*time.Hour), time.Now().Add(-time.Hour))
	f.adjustGet = revoke

	// The state after a refresh with the fix: both true.
	prior := certResourceState("PEM", "", "")
	prior.IsRevoked.Value = true
	prior.IsExpired.Value = true
	plan := prior

	for _, name := range []string{"is_expired", "is_revoked"} {
		planned := plan
		planned.IsExpired.Unknown = true
		planned.IsRevoked.Unknown = true
		got, ok := planAttribute(t, schema, name, plan, planned, prior).(types.Bool)
		require.True(t, ok)
		assert.False(t, got.Unknown, "%s is planned from the state", name)
		assert.True(t, got.Value, "%s is planned as the refreshed true", name)
	}

	resp, out := f.updateResource(t, prior, plan)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, out.IsExpired.Value, "Update reports the refreshed is_expired the plan carried")
	assert.True(t, out.IsRevoked.Value, "Update reports the refreshed is_revoked the plan carried")
}
