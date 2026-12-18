package keyfactor

// Regression tests for the Command v25+ certificate cleanup attributes of keyfactor_certificate_template
// (certificate_cleanup_enabled, time_after_expiration, time_after_expiration_units, delete_with_archived_key).
//
// They are Optional+Computed, but unlike every other Optional+Computed scalar in the schema they had no plan
// modifier. The framework marks a Computed attribute that the configuration leaves undeclared as unknown whenever
// anything else on the resource changes, so an apply that only touched (say) friendly_name planned all four as
// "(known after apply)" instead of keeping the values Command holds. They now carry prior state forward the way
// the sibling scalars do (tfsdk.UseStateForUnknown).
//
// The plan tests go through the real framework server (providerserver, PlanResourceChange) with a proposed new
// state computed the way Terraform core does it (a Computed attribute with a null config keeps its prior value),
// so they exercise the schema flags and the plan modifiers together, not either one in isolation.

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// templateCleanupFields are the four attributes under test.
var templateCleanupFields = []string{
	"certificate_cleanup_enabled",
	"time_after_expiration",
	"time_after_expiration_units",
	"delete_with_archived_key",
}

// templateWithCleanupState is a refreshed template as Command v25+ reports it: the four cleanup attributes hold
// values, and friendly_name is the one the plan tests change.
func templateWithCleanupState() KeyfactorCertificateTemplateState {
	s := blankTemplateState()
	s.ID = types.Int64{Value: 4}
	s.CommonName = types.String{Value: "WebServer"}
	s.FriendlyName = types.String{Value: "old name"}
	s.CertificateCleanupEnabled = types.Bool{Value: true}
	s.TimeAfterExpiration = types.Int64{Value: 30}
	s.TimeAfterExpirationUnits = types.Int64{Value: 1}
	s.DeleteWithArchivedKey = types.Bool{Value: true}
	return s
}

// planTemplate runs keyfactor_certificate_template PlanResourceChange through the real framework server. The config
// is the prior state's attributes with Computed-only attributes and the four cleanup attributes left null (not
// declared) and friendly_name set to newFriendlyName; the planned result is returned as an attribute map.
func planTemplate(t *testing.T, prior KeyfactorCertificateTemplateState, newFriendlyName string) (priorAttrs, planned map[string]tftypes.Value) {
	t.Helper()
	ctx := context.Background()
	schema := templateSchema(t, ctx)
	typ := schema.TerraformType(ctx).(tftypes.Object)

	priorVal := stateWith(t, schema, prior).Raw
	require.NoError(t, priorVal.As(&priorAttrs))

	undeclared := map[string]bool{}
	for _, name := range templateCleanupFields {
		undeclared[name] = true
	}
	config := map[string]tftypes.Value{}
	proposed := map[string]tftypes.Value{}
	for name, a := range schema.Attributes {
		cv := priorAttrs[name]
		switch {
		case name == "friendly_name":
			cv = tftypes.NewValue(tftypes.String, newFriendlyName)
		case a.Computed && !a.Optional, undeclared[name]:
			cv = tftypes.NewValue(cv.Type(), nil)
		}
		config[name] = cv
		if a.Computed && cv.IsNull() {
			// What Terraform core's ProposedNew does: a Computed attribute that the config leaves null keeps
			// its prior value.
			proposed[name] = priorAttrs[name]
			continue
		}
		proposed[name] = cv
	}
	configVal, proposedVal := tftypes.NewValue(typ, config), tftypes.NewValue(typ, proposed)

	server, err := providerserver.NewProtocol6WithError(New())()
	require.NoError(t, err)
	dyn := func(v tftypes.Value) *tfprotov6.DynamicValue {
		dv, err := tfprotov6.NewDynamicValue(typ, v)
		require.NoError(t, err)
		return &dv
	}
	resp, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "keyfactor_certificate_template",
		PriorState:       dyn(priorVal),
		ProposedNewState: dyn(proposedVal),
		Config:           dyn(configVal),
	})
	require.NoError(t, err)
	for _, dg := range resp.Diagnostics {
		require.NotEqual(t, tfprotov6.DiagnosticSeverityError, dg.Severity, "%s: %s", dg.Summary, dg.Detail)
	}
	plannedVal, err := resp.PlannedState.Unmarshal(typ)
	require.NoError(t, err)
	require.NoError(t, plannedVal.As(&planned))
	return priorAttrs, planned
}

// A plan that only changes friendly_name must keep the four cleanup values Command holds instead of planning them
// as unknown. Before the fix each of them planned "(known after apply)".
func TestUnitTemplatePlan_UndeclaredCleanupFieldsKeepTheirStateValue(t *testing.T) {
	priorAttrs, planned := planTemplate(t, templateWithCleanupState(), "new name")

	require.True(t, planned["friendly_name"].IsKnown(), "friendly_name is declared, so it is the change under test")
	for _, name := range templateCleanupFields {
		got := planned[name]
		assert.True(t, got.IsKnown(), "%s must not be planned as unknown when the config leaves it undeclared", name)
		assert.True(t, got.Equal(priorAttrs[name]), "%s must keep its prior value %s, got %s", name, priorAttrs[name], got)
	}
}

// The same plan with the siblings as the yardstick: every other Optional+Computed scalar the config
// leaves undeclared already keeps its state value, so the cleanup attributes must not be the odd ones out.
func TestUnitTemplatePlan_CleanupFieldsBehaveLikeTheirSiblings(t *testing.T) {
	s := templateWithCleanupState()
	s.KeyRetention = types.Int64{Value: 1}
	s.RequiresApproval = types.Bool{Value: false}
	priorAttrs, planned := planTemplate(t, s, "new name")

	for _, name := range append([]string{"key_retention", "requires_approval"}, templateCleanupFields...) {
		assert.True(t, planned[name].IsKnown(), "%s is planned unknown", name)
		assert.True(t, planned[name].Equal(priorAttrs[name]), "%s changed in the plan: %s -> %s", name, priorAttrs[name], planned[name])
	}
}
