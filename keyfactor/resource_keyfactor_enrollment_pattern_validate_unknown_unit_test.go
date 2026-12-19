package keyfactor

// Regression tests: keyfactor_enrollment_pattern must validate and plan a configuration whose list
// attributes (regexes, metadata_fields, policies.primary_key_algorithms,
// policies.alternative_key_algorithms) are unknown.
//
// Such values are unknown whenever they come from an input variable or a local derived from one
// during `terraform validate`, or from another not-yet-applied resource during plan. ValidateConfig
// used to decode the whole config into KeyfactorEnrollmentPatternState, whose list fields are Go
// slices, and failed with "Value Conversion Error ... unhandled unknown value" before any check ran.
//
// The tests drive the real framework server (providerserver: ValidateResourceConfig,
// PlanResourceChange) through the epProtocol harness. No Command is contacted.

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
)

// epUnknownListConfig builds a config from m and then marks the named root attributes and
// policies.<name> attributes unknown, the way Terraform core sends a variable-driven value.
func (h *epProtocol) epUnknownListConfig(m KeyfactorEnrollmentPatternState, roots []string, policyAttrs []string) tftypes.Value {
	h.t.Helper()
	cfg := h.attrs(h.config(m))
	for _, name := range roots {
		cfg[name] = tftypes.NewValue(cfg[name].Type(), tftypes.UnknownValue)
	}
	if len(policyAttrs) > 0 {
		pol := cfg["policies"]
		require.False(h.t, pol.IsNull(), "policies must be set in the model to mark nested attributes unknown")
		polAttrs := h.attrs(pol)
		for _, name := range policyAttrs {
			polAttrs[name] = tftypes.NewValue(polAttrs[name].Type(), tftypes.UnknownValue)
		}
		cfg["policies"] = tftypes.NewValue(pol.Type(), polAttrs)
	}
	return tftypes.NewValue(h.typ, cfg)
}

func epConfigWithPolicies(m KeyfactorEnrollmentPatternState) KeyfactorEnrollmentPatternState {
	pol := enrollmentPatternNullPolicy()
	m.Policies = &pol
	return m
}

var (
	epUnknownListRoots  = []string{"regexes", "metadata_fields"}
	epUnknownListPolicy = []string{"primary_key_algorithms", "alternative_key_algorithms"}
)

func TestUnitEnrollmentPatternValidateConfigToleratesUnknownLists(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)

	for _, tc := range []struct {
		name   string
		roots  []string
		policy []string
	}{
		{"unknown regexes", []string{"regexes"}, nil},
		{"unknown metadata_fields", []string{"metadata_fields"}, nil},
		{"unknown primary_key_algorithms", nil, []string{"primary_key_algorithms"}},
		{"unknown alternative_key_algorithms", nil, []string{"alternative_key_algorithms"}},
		{"all lists unknown", epUnknownListRoots, epUnknownListPolicy},
		{"unknown policies object", []string{"policies"}, nil},
		{"unknown defaults and enrollment_fields", []string{"defaults", "enrollment_fields"}, nil},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			cfg := h.epUnknownListConfig(epConfigWithPolicies(epMinimalConfig()), tc.roots, tc.policy)
			diags := h.validate(cfg)
			require.Empty(t, epDiagText(diags, tfprotov6.DiagnosticSeverityError), "validate returned errors")
			require.Empty(t, epDiagText(diags, tfprotov6.DiagnosticSeverityWarning), "validate returned warnings")
		})
	}
}

// The cross-field constraints must still fire for known values while the lists are unknown.
func TestUnitEnrollmentPatternValidateConfigConstraintsFireWithUnknownLists(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	emptyCAs := types.Set{ElemType: types.Int64Type, Elems: []attr.Value{}}
	emptyRoles := types.Set{ElemType: types.StringType, Elems: []attr.Value{}}

	for _, tc := range []struct {
		name     string
		mutate   func(*KeyfactorEnrollmentPatternState)
		severity tfprotov6.DiagnosticSeverity
		want     string
	}{
		{
			name: "restrict_cas true with empty certificate_authority_ids",
			mutate: func(s *KeyfactorEnrollmentPatternState) {
				s.RestrictCAs = types.Bool{Value: true}
				s.CertificateAuthorityIds = emptyCAs
			},
			severity: tfprotov6.DiagnosticSeverityError,
			want:     "Missing certificate authorities for restrict_cas",
		},
		{
			name: "use_ad_permissions false with empty associated_role_names",
			mutate: func(s *KeyfactorEnrollmentPatternState) {
				s.UseADPermissions = types.Bool{Value: false}
				s.AssociatedRoleNames = emptyRoles
			},
			severity: tfprotov6.DiagnosticSeverityError,
			want:     "Missing associated roles for use_ad_permissions = false",
		},
		{
			name: "force_template_default true with template_default false",
			mutate: func(s *KeyfactorEnrollmentPatternState) {
				s.ForceTemplateDefault = types.Bool{Value: true}
				s.TemplateDefault = types.Bool{Value: false}
			},
			severity: tfprotov6.DiagnosticSeverityError,
			want:     "Contradictory force_template_default and template_default",
		},
		{
			name: "restrict_cas false with certificate_authority_ids declared",
			mutate: func(s *KeyfactorEnrollmentPatternState) {
				s.RestrictCAs = types.Bool{Value: false}
				s.CertificateAuthorityIds = types.Set{ElemType: types.Int64Type, Elems: []attr.Value{types.Int64{Value: 3}}}
			},
			severity: tfprotov6.DiagnosticSeverityWarning,
			want:     "certificate_authority_ids has no effect",
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			m := epConfigWithPolicies(epMinimalConfig())
			tc.mutate(&m)
			for _, cfg := range []tftypes.Value{
				h.config(m),
				h.epUnknownListConfig(m, epUnknownListRoots, epUnknownListPolicy),
			} {
				got := epDiagText(h.validate(cfg), tc.severity)
				require.True(t, strings.Contains(got, tc.want), "want %q in diagnostics, got %q", tc.want, got)
			}
		})
	}
}

// An unknown value in one of the checked attributes is skipped, not an error.
func TestUnitEnrollmentPatternValidateConfigSkipsUnknownCheckedInputs(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)

	m := epConfigWithPolicies(epMinimalConfig())
	m.RestrictCAs = types.Bool{Value: true}
	m.UseADPermissions = types.Bool{Value: false}
	m.ForceTemplateDefault = types.Bool{Value: true}
	cfg := h.epUnknownListConfig(m,
		append([]string{"certificate_authority_ids", "associated_role_names", "template_default"}, epUnknownListRoots...),
		epUnknownListPolicy)
	diags := h.validate(cfg)
	require.Empty(t, epDiagText(diags, tfprotov6.DiagnosticSeverityError))
	require.Empty(t, epDiagText(diags, tfprotov6.DiagnosticSeverityWarning))
}

// Plan (create and update) must also accept the unknown lists: the plan modifiers on the nested
// attributes decode config per entry and must not choke on an unknown list.
func TestUnitEnrollmentPatternPlanToleratesUnknownLists(t *testing.T) {
	t.Parallel()
	h := newEPProtocol(t)
	cfg := h.epUnknownListConfig(epConfigWithPolicies(epMinimalConfig()), epUnknownListRoots, epUnknownListPolicy)

	t.Run("create", func(t *testing.T) {
		planned := h.plan(tftypes.NewValue(h.typ, nil), cfg)
		for _, name := range epUnknownListRoots {
			require.False(t, planned[name].IsKnown(), "%s should plan unknown", name)
		}
	})
	t.Run("update", func(t *testing.T) {
		prior := epConfigWithPolicies(epPriorState())
		planned := h.plan(h.value(prior), cfg)
		for _, name := range epUnknownListRoots {
			require.False(t, planned[name].IsKnown(), "%s should plan unknown", name)
		}
	})
}
