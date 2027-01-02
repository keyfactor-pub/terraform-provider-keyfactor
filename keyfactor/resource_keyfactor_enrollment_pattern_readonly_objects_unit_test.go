package keyfactor

// Regression tests for the read-only expanded objects of keyfactor_enrollment_pattern (template,
// associated_roles, certificate_authorities) and for regexes[].regex being Required.
//
// They run the real framework server (providerserver: ValidateResourceConfig, PlanResourceChange), so
// they exercise the schema flags and the plan modifiers together the way Terraform core drives them.
// No Command is contacted: validation and planning never call the API.
//
// The three objects are Computed-only: the user sets template_id, associated_role_names and
// certificate_authority_ids instead. A Computed-only attribute with no prior state must plan as unknown
// ("known after apply") on create, not as null: Create() writes the objects from Command's response, and
// Terraform core rejects a non-null applied value over a null planned one ("Provider produced inconsistent
// result after apply: .template: was null, but now ..."). On update the objects keep their prior state
// value unless their driver attribute changes.

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
)

const epTypeName = "keyfactor_enrollment_pattern"

var epReadOnlyObjects = []string{"template", "associated_roles", "certificate_authorities"}

// epProtocol drives the real framework server for keyfactor_enrollment_pattern (plan/validate only).
type epProtocol struct {
	t      *testing.T
	ctx    context.Context
	schema tfsdk.Schema
	typ    tftypes.Object
	server tfprotov6.ProviderServer
}

func newEPProtocol(t *testing.T) *epProtocol {
	t.Helper()
	ctx := context.Background()
	schema := enrollmentPatternSchemaForTest(t, ctx)
	server, err := providerserver.NewProtocol6WithError(&provider{configured: true})()
	require.NoError(t, err)
	return &epProtocol{t: t, ctx: ctx, schema: schema, typ: schema.TerraformType(ctx).(tftypes.Object), server: server}
}

func (h *epProtocol) dyn(v tftypes.Value) *tfprotov6.DynamicValue {
	dv, err := tfprotov6.NewDynamicValue(h.typ, v)
	require.NoError(h.t, err)
	return &dv
}

func (h *epProtocol) attrs(v tftypes.Value) map[string]tftypes.Value {
	h.t.Helper()
	var m map[string]tftypes.Value
	require.NoError(h.t, v.As(&m))
	return m
}

func (h *epProtocol) value(m KeyfactorEnrollmentPatternState) tftypes.Value {
	h.t.Helper()
	return stateWith(h.t, h.schema, m).Raw
}

// config turns a model into a configuration value: Computed-only attributes are nulled, as Terraform
// core never sends a value for them.
func (h *epProtocol) config(m KeyfactorEnrollmentPatternState) tftypes.Value {
	h.t.Helper()
	cfg := h.attrs(h.value(m))
	for name, a := range h.schema.Attributes {
		if a.Computed && !a.Optional {
			cfg[name] = tftypes.NewValue(cfg[name].Type(), nil)
		}
	}
	return tftypes.NewValue(h.typ, cfg)
}

// proposed mirrors Terraform core's proposed new state: a Computed attribute left null in config keeps
// its prior value (null on a create).
func (h *epProtocol) proposed(prior, config tftypes.Value) tftypes.Value {
	h.t.Helper()
	var priorAttrs map[string]tftypes.Value
	if !prior.IsNull() {
		priorAttrs = h.attrs(prior)
	}
	cfgAttrs := h.attrs(config)
	out := map[string]tftypes.Value{}
	for name, a := range h.schema.Attributes {
		cv := cfgAttrs[name]
		if a.Computed && cv.IsNull() && priorAttrs != nil {
			out[name] = priorAttrs[name]
			continue
		}
		out[name] = cv
	}
	return tftypes.NewValue(h.typ, out)
}

func epDiagText(diags []*tfprotov6.Diagnostic, severity tfprotov6.DiagnosticSeverity) string {
	var parts []string
	for _, d := range diags {
		if d.Severity == severity {
			parts = append(parts, d.Summary+": "+d.Detail)
		}
	}
	return strings.Join(parts, "\n")
}

func (h *epProtocol) plan(prior, config tftypes.Value) map[string]tftypes.Value {
	h.t.Helper()
	resp, err := h.server.PlanResourceChange(h.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         epTypeName,
		PriorState:       h.dyn(prior),
		ProposedNewState: h.dyn(h.proposed(prior, config)),
		Config:           h.dyn(config),
	})
	require.NoError(h.t, err)
	require.Empty(h.t, epDiagText(resp.Diagnostics, tfprotov6.DiagnosticSeverityError), "plan returned errors")
	planned, err := resp.PlannedState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return h.attrs(planned)
}

func (h *epProtocol) validate(config tftypes.Value) []*tfprotov6.Diagnostic {
	h.t.Helper()
	resp, err := h.server.ValidateResourceConfig(h.ctx, &tfprotov6.ValidateResourceConfigRequest{
		TypeName: epTypeName,
		Config:   h.dyn(config),
	})
	require.NoError(h.t, err)
	return resp.Diagnostics
}

// epMinimalConfig is the smallest valid configuration: a name, a template and AD permissions.
func epMinimalConfig() KeyfactorEnrollmentPatternState {
	s := blankEnrollmentPatternState()
	s.Name = types.String{Value: "tf-unit-pattern"}
	s.TemplateId = types.Int64{Value: 6}
	s.UseADPermissions = types.Bool{Value: true}
	return s
}

// epPriorState is a state as Read() leaves it, with the three expanded objects populated.
func epPriorState() KeyfactorEnrollmentPatternState {
	s := epMinimalConfig()
	s.ID = types.Int64{Value: 42}
	s.UseADPermissions = types.Bool{Value: false}
	s.AssociatedRoleNames = types.Set{ElemType: types.StringType, Elems: []attr.Value{types.String{Value: "RoleA"}}}
	s.CertificateAuthorityIds = types.Set{ElemType: types.Int64Type, Elems: []attr.Value{types.Int64{Value: 3}}}
	s.Template = &EnrollmentPatternResourceTemplate{
		Id:                  types.Int64{Value: 6},
		TemplateName:        types.String{Value: "WebServer"},
		CommonName:          types.String{Value: "WebServer"},
		ConfigurationTenant: types.String{Value: "lab.local"},
		RequiresApproval:    types.Bool{Value: false},
		FriendlyName:        types.String{Null: true},
	}
	s.AssociatedRoles = []EnrollmentPatternResourceRole{{Id: types.Int64{Value: 11}, Name: types.String{Value: "RoleA"}}}
	s.CertificateAuthorities = []EnrollmentPatternResourceCA{{
		Id:                  types.Int64{Value: 3},
		LogicalName:         types.String{Value: "LabCA"},
		HostName:            types.String{Value: "ca.lab.local"},
		ConfigurationTenant: types.String{Value: "lab.local"},
	}}
	return s
}

func TestUnitEnrollmentPatternReadOnlyObjectsAreComputedOnly(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	for _, name := range epReadOnlyObjects {
		a := h.schema.Attributes[name]
		if !a.Computed || a.Optional || a.Required {
			t.Errorf("%s: Computed=%v Optional=%v Required=%v, want Computed-only", name, a.Computed, a.Optional, a.Required)
		}
	}
}

func TestUnitEnrollmentPatternCreatePlansReadOnlyObjectsUnknown(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)

	for _, tc := range []struct {
		name string
		cfg  func() KeyfactorEnrollmentPatternState
	}{
		{"minimal config", epMinimalConfig},
		{"drivers declared", func() KeyfactorEnrollmentPatternState {
			s := epMinimalConfig()
			s.UseADPermissions = types.Bool{Value: false}
			s.AssociatedRoleNames = types.Set{ElemType: types.StringType, Elems: []attr.Value{types.String{Value: "RoleA"}}}
			s.RestrictCAs = types.Bool{Value: true}
			s.CertificateAuthorityIds = types.Set{ElemType: types.Int64Type, Elems: []attr.Value{types.Int64{Value: 3}}}
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planned := h.plan(tftypes.NewValue(h.typ, nil), h.config(tc.cfg()))
			for _, name := range epReadOnlyObjects {
				v := planned[name]
				if v.IsNull() {
					t.Errorf("%s: planned null on create, want unknown (known after apply)", name)
				} else if v.IsKnown() {
					t.Errorf("%s: planned known %v on create, want unknown", name, v)
				}
			}
		})
	}
}

func TestUnitEnrollmentPatternUpdateUnchangedDriversKeepReadOnlyObjects(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	prior := h.value(epPriorState())
	priorAttrs := h.attrs(prior)

	for _, tc := range []struct {
		name string
		cfg  func() KeyfactorEnrollmentPatternState
	}{
		{"drivers re-declared with their current values", func() KeyfactorEnrollmentPatternState {
			s := epPriorState()
			s.ID = types.Int64{Null: true}
			s.Description = types.String{Value: "changed"}
			return s
		}},
		{"drivers undeclared", func() KeyfactorEnrollmentPatternState {
			s := epMinimalConfig()
			s.UseADPermissions = types.Bool{Value: false}
			s.Description = types.String{Value: "changed"}
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planned := h.plan(prior, h.config(tc.cfg()))
			for _, name := range epReadOnlyObjects {
				if !planned[name].Equal(priorAttrs[name]) {
					t.Errorf("%s: planned %v, want the prior state value %v", name, planned[name], priorAttrs[name])
				}
			}
		})
	}
}

func TestUnitEnrollmentPatternUpdateChangedDriverPlansMirrorUnknown(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	prior := h.value(epPriorState())

	cfg := epPriorState()
	cfg.ID = types.Int64{Null: true}
	cfg.AssociatedRoleNames = types.Set{ElemType: types.StringType, Elems: []attr.Value{types.String{Value: "RoleB"}}}
	cfg.CertificateAuthorityIds = types.Set{ElemType: types.Int64Type, Elems: []attr.Value{types.Int64{Value: 4}}}
	planned := h.plan(prior, h.config(cfg))

	for _, name := range []string{"associated_roles", "certificate_authorities"} {
		if planned[name].IsKnown() {
			t.Errorf("%s: planned known %v while its driver changes, want unknown", name, planned[name])
		}
	}
	if !planned["template"].Equal(h.attrs(prior)["template"]) {
		t.Errorf("template: planned %v, want the prior state value (template_id unchanged)", planned["template"])
	}
}

// TestUnitEnrollmentPatternUpdateFromNullObjectsPlansUnknown: a resource that already has state but
// holds null objects (for example after an earlier failed or partial apply) must plan them as unknown when
// anything else changes. Update() writes the objects Command returns, so a null copied forward from the
// prior state (what useStateOrNullModifier did for template) fails with "was null, but now <object>".
func TestUnitEnrollmentPatternUpdateFromNullObjectsPlansUnknown(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)

	priorModel := epPriorState()
	priorModel.Template = nil
	priorModel.AssociatedRoles = nil
	priorModel.CertificateAuthorities = nil
	prior := h.value(priorModel)

	cfg := epPriorState()
	cfg.ID = types.Int64{Null: true}
	cfg.Description = types.String{Value: "changed"}
	planned := h.plan(prior, h.config(cfg))

	for _, name := range epReadOnlyObjects {
		v := planned[name]
		if v.IsNull() {
			t.Errorf("%s: planned null (copied from the null prior state), want unknown", name)
		} else if v.IsKnown() {
			t.Errorf("%s: planned known %v, want unknown", name, v)
		}
	}
}

func TestUnitEnrollmentPatternConfigSettingReadOnlyObjectsIsRejected(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	full := h.attrs(h.value(epPriorState()))

	for _, name := range epReadOnlyObjects {
		t.Run(name, func(t *testing.T) {
			cfg := h.attrs(h.config(epMinimalConfig()))
			cfg[name] = full[name]
			diags := epDiagText(h.validate(tftypes.NewValue(h.typ, cfg)), tfprotov6.DiagnosticSeverityError)
			if !strings.Contains(diags, "Invalid Configuration for Read-Only Attribute") {
				t.Errorf("%s set in config: want a read-only attribute error, got %q", name, diags)
			}
		})
	}
}

func epRegexesConfig(rx EnrollmentPatternResourceRegex) KeyfactorEnrollmentPatternState {
	s := epMinimalConfig()
	s.Regexes = []EnrollmentPatternResourceRegex{rx}
	return s
}

func TestUnitEnrollmentPatternRegexIsRequired(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)

	a, err := h.schema.AttributeAtPath(tftypes.NewAttributePath().WithAttributeName("regexes").WithElementKeyInt(0).WithAttributeName("regex"))
	require.NoError(t, err)
	if !a.Required || a.Optional || a.Computed {
		t.Errorf("regexes[].regex: Required=%v Optional=%v Computed=%v, want Required", a.Required, a.Optional, a.Computed)
	}

	missing := epDiagText(h.validate(h.config(epRegexesConfig(EnrollmentPatternResourceRegex{
		SubjectPart:   types.String{Value: "CN"},
		Regex:         types.String{Null: true},
		Error:         types.String{Null: true},
		CaseSensitive: types.Bool{Null: true},
	}))), tfprotov6.DiagnosticSeverityError)
	if !strings.Contains(missing, "Missing Configuration for Required Attribute") {
		t.Errorf("regex-less regexes entry: want a missing required attribute error, got %q", missing)
	}

	ok := epDiagText(h.validate(h.config(epRegexesConfig(EnrollmentPatternResourceRegex{
		SubjectPart:   types.String{Value: "CN"},
		Regex:         types.String{Value: "^[a-z]+$"},
		Error:         types.String{Null: true},
		CaseSensitive: types.Bool{Null: true},
	}))), tfprotov6.DiagnosticSeverityError)
	if ok != "" {
		t.Errorf("regexes entry with a regex: want no errors, got %q", ok)
	}
}
