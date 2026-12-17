package keyfactor

// Regression tests for keyfactor_certificate_authority's last_scan.
//
// last_scan is the time of Command's latest synchronization of the CA, so Command changes it on every sync
// without Terraform being involved. It was Computed with tfsdk.UseStateForUnknown, which plans the value from
// state on every update. A plan made before a synchronization and applied after it therefore ended with
// "Provider produced inconsistent result after apply: .last_scan: was <the planned time>, but now <the time of
// the synchronization>", because the plan had promised the old value.
//
// Without the modifier the framework marks a Computed attribute that the config leaves null as unknown on any
// plan that changes the resource, and Command's value is accepted after apply. A plan with no change at all
// still leaves it alone.

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const lastScanAttr = "last_scan"

func TestUnitCALastScanIsUnknownInUpdatePlan(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	require.Equal(t, "2026-12-01T00:00:00Z", asString(t, h.attrs(prior)[lastScanAttr]), "the refreshed state holds Command's last_scan")

	planned := h.plan(prior, h.config(minimalCAConfig(5)))

	ls := h.attrs(planned)[lastScanAttr]
	assert.False(t, ls.IsKnown(), "last_scan must be unknown in a plan that changes the resource: Command can change it before apply, and a known planned value would then fail with an inconsistent-result error (planned %s)", ls)
}

// The scenario behind the error: the plan is made, Command synchronizes, then the plan is applied.
func TestUnitCALastScanChangingBetweenPlanAndApplyIsNotAnInconsistentResult(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")
	cfg := h.config(minimalCAConfig(5))

	planned := h.plan(prior, cfg)
	fake.setLastScan("2026-12-02T08:30:00Z") // Command synchronizes the CA after the plan
	applied, diags := h.apply(prior, planned, cfg)

	require.Empty(t, caDiagText(diags, tfprotov6.DiagnosticSeverityError), "apply returned errors")
	requireAppliedMatchesPlan(t, h, planned, applied)
	assert.Equal(t, "2026-12-02T08:30:00Z", asString(t, h.attrs(applied)[lastScanAttr]), "state records the time Command reports")
}

// Dropping the modifier must not make an unchanged resource show a difference.
func TestUnitCALastScanIsStableInAPlanWithNoChange(t *testing.T) {
	fake := newFakeCommandCA(t)
	h := newCAProtocol(t, fake)
	prior := h.managed("7")

	planned := h.plan(prior, h.config(minimalCAConfig(0)))

	require.True(t, planned.Equal(prior), "a configuration equal to the state plans no change (including last_scan)")
}

// The attribute must not be given back a plan modifier that pins it (tfsdk.UseStateForUnknown, or the
// state-or-null modifiers used elsewhere): any of them plans the stale value again.
func TestUnitCALastScanHasNoPlanModifier(t *testing.T) {
	schema := caSchema(t, context.Background())
	a := schema.Attributes[lastScanAttr]
	assert.True(t, a.Computed)
	assert.False(t, a.Optional)
	assert.Empty(t, a.PlanModifiers, "last_scan changes outside Terraform, so nothing may carry its prior value into a plan")
}

func asString(t *testing.T, v tftypes.Value) string {
	t.Helper()
	var s string
	require.NoError(t, v.As(&s))
	return s
}
