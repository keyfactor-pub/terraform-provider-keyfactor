package keyfactor

// Regression tests: nested Optional+Computed attributes of list-nested
// entries (regexes, metadata_fields, policies.*_key_algorithms) were planned
// with tfsdk.UseStateForUnknown(). The framework runs a nested attribute's
// plan modifiers against the prior state at the SAME LIST INDEX, so after an
// entry was inserted, reordered or had a nested attribute removed, an
// undeclared nested attribute was planned to the value of whatever entry used
// to be at that index. Update() builds the PUT from config, so that value was
// never sent; Command's full-replace PUT stored its default instead, and
// Terraform core rejected the apply with "Provider produced inconsistent
// result after apply".
//
// These tests go through the real framework server (PlanResourceChange,
// ApplyResourceChange, ReadResource) against a fake Command, with the
// proposed new state computed the way Terraform core does it (an
// Optional+Computed attribute left null in config keeps its prior value,
// list entries correlated by index). The apply result is then checked the way
// core does it: every value that was known in the plan must be unchanged in
// the new state.
//
// fakeCommandEP models the Command behaviour these tests depend on:
//   - GET /EnrollmentPatterns/{id} returns the stored pattern.
//   - PUT /EnrollmentPatterns/{id} is a full replacement of Regexes,
//     MetadataFields and the Policies key algorithm lists: an entry attribute
//     left out of the body gets Command's default (empty string, false, 0, or
//     no list). Scalars in the body replace the stored ones. Template,
//     AssociatedRoles, CertificateAuthorities and
//     Policies.DefaultCertificateOwnerRoleName are kept as stored.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/require"
)

type fakeCommandEP struct {
	t       *testing.T
	mu      sync.Mutex
	stored  map[string]any
	putBody map[string]any
	srv     *httptest.Server
}

func newFakeCommandEP(t *testing.T, initial string) *fakeCommandEP {
	t.Helper()
	f := &fakeCommandEP{t: t}
	require.NoError(t, json.Unmarshal([]byte(initial), &f.stored))
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCommandEP) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.Contains(r.URL.Path, "/EnrollmentPatterns/") {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		raw, err := io.ReadAll(r.Body)
		require.NoError(f.t, err)
		var body map[string]any
		require.NoError(f.t, json.Unmarshal(raw, &body))
		f.putBody = body
		f.applyPUT(body)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	require.NoError(f.t, json.NewEncoder(w).Encode(f.stored))
}

// withDefaults returns the entries with every listed attribute that the body
// left out set to Command's default.
func withDefaults(v any, defaults map[string]any) []any {
	entries, _ := v.([]any)
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		m := map[string]any{}
		for k, val := range e.(map[string]any) {
			m[k] = val
		}
		for k, d := range defaults {
			if _, ok := m[k]; !ok {
				m[k] = d
			}
		}
		out = append(out, m)
	}
	return out
}

func (f *fakeCommandEP) applyPUT(body map[string]any) {
	for _, k := range []string{"Name", "Description", "TemplateDefault", "UseADPermissions", "AllowedEnrollmentTypes", "RestrictCAs"} {
		if v, ok := body[k]; ok {
			f.stored[k] = v
		}
	}
	f.stored["Regexes"] = withDefaults(body["Regexes"], map[string]any{"Error": "", "CaseSensitive": false})
	f.stored["MetadataFields"] = withDefaults(body["MetadataFields"], map[string]any{
		"DefaultValue": "", "Validation": "", "Message": "", "Enrollment": 0, "CaseSensitive": false,
	})
	if d, ok := body["Defaults"]; ok {
		f.stored["Defaults"] = d
	}
	if ef, ok := body["EnrollmentFields"]; ok {
		f.stored["EnrollmentFields"] = ef
	}
	oldPol, _ := f.stored["Policies"].(map[string]any)
	newPol := map[string]any{}
	if p, ok := body["Policies"].(map[string]any); ok {
		for k, v := range p {
			newPol[k] = v
		}
	}
	for _, k := range []string{"PrimaryKeyAlgorithms", "AlternativeKeyAlgorithms"} {
		if v, ok := newPol[k]; ok {
			newPol[k] = withDefaults(v, nil)
		}
	}
	if oldPol != nil {
		newPol["DefaultCertificateOwnerRoleName"] = oldPol["DefaultCertificateOwnerRoleName"]
	}
	f.stored["Policies"] = newPol
}

// epFakeInitial is the pattern Command holds before each test.
const epFakeInitial = `{
  "Id": 42,
  "Name": "EP_TF",
  "Description": "before",
  "Template": {"Id": 6, "TemplateName": "WebServer", "CommonName": "WebServer"},
  "TemplateDefault": false,
  "UseADPermissions": false,
  "AllowedEnrollmentTypes": 3,
  "RestrictCAs": false,
  "Regexes": [
    {"SubjectPart": "CN", "Regex": "^a", "Error": "CN must start with a", "CaseSensitive": true}
  ],
  "MetadataFields": [
    {"MetadataId": 1, "DefaultValue": "dv1", "Validation": "^x", "Enrollment": 2, "Message": "m1", "CaseSensitive": true}
  ],
  "Policies": {
    "AllowKeyReuse": false,
    "AllowWildcards": false,
    "RFCEnforcement": false,
    "PrimaryKeyAlgorithms": [{"name": "RSA", "bit_lengths": [2048, 4096]}]
  },
  "Defaults": [],
  "EnrollmentFields": []
}`

type epNestedHarness struct {
	t      *testing.T
	ctx    context.Context
	schema tfsdk.Schema
	typ    tftypes.Object
	server tfprotov6.ProviderServer
	fake   *fakeCommandEP
}

func newEPNestedHarness(t *testing.T) *epNestedHarness {
	t.Helper()
	ctx := context.Background()
	fake := newFakeCommandEP(t, epFakeInitial)
	schema := enrollmentPatternSchemaForTest(t, ctx)
	p := &provider{configured: true, sdkClient: newTemplateUpdateSDKClient(fake.srv)}
	server, err := providerserver.NewProtocol6WithError(p)()
	require.NoError(t, err)
	return &epNestedHarness{t: t, ctx: ctx, schema: schema, typ: schema.TerraformType(ctx).(tftypes.Object), server: server, fake: fake}
}

func (h *epNestedHarness) dyn(v tftypes.Value) *tfprotov6.DynamicValue {
	dv, err := tfprotov6.NewDynamicValue(h.typ, v)
	require.NoError(h.t, err)
	return &dv
}

// read refreshes the pattern from the fake, giving the prior state the next plan starts from.
func (h *epNestedHarness) read() tftypes.Value {
	h.t.Helper()
	current := blankEnrollmentPatternState()
	current.ID = types.Int64{Value: 42}
	resp, err := h.server.ReadResource(h.ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     epTypeName,
		CurrentState: h.dyn(stateWith(h.t, h.schema, &current).Raw),
	})
	require.NoError(h.t, err)
	require.Empty(h.t, caDiagText(resp.Diagnostics, tfprotov6.DiagnosticSeverityError), "read returned errors")
	v, err := resp.NewState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return v
}

// config turns a model into a configuration value; the model must leave every Computed-only attribute null.
func (h *epNestedHarness) config(m KeyfactorEnrollmentPatternState) tftypes.Value {
	h.t.Helper()
	return stateWith(h.t, h.schema, &m).Raw
}

// proposedAttrs computes Terraform core's proposed new value for an object: an attribute that is Computed and
// null in config keeps its prior value; nested objects are merged recursively, list entries by index.
func proposedAttrs(t *testing.T, attrs map[string]tfsdk.Attribute, prior, config tftypes.Value) tftypes.Value {
	t.Helper()
	if config.IsNull() || !config.IsKnown() {
		return config
	}
	var cfg, pri map[string]tftypes.Value
	require.NoError(t, config.As(&cfg))
	if !prior.IsNull() && prior.IsKnown() {
		require.NoError(t, prior.As(&pri))
	}
	out := map[string]tftypes.Value{}
	for name, a := range attrs {
		cv := cfg[name]
		pv, hasPrior := pri[name]
		switch {
		case a.Computed && cv.IsNull() && hasPrior:
			out[name] = pv
		case a.Attributes != nil && hasPrior && !cv.IsNull() && cv.IsKnown():
			nested := a.Attributes.GetAttributes()
			switch a.Attributes.GetNestingMode() {
			case tfsdk.NestingModeSingle:
				out[name] = proposedAttrs(t, nested, pv, cv)
			case tfsdk.NestingModeList:
				var cl, pl []tftypes.Value
				require.NoError(t, cv.As(&cl))
				if !pv.IsNull() && pv.IsKnown() {
					require.NoError(t, pv.As(&pl))
				}
				elems := make([]tftypes.Value, 0, len(cl))
				for i, ce := range cl {
					if i < len(pl) {
						elems = append(elems, proposedAttrs(t, nested, pl[i], ce))
					} else {
						elems = append(elems, ce)
					}
				}
				out[name] = tftypes.NewValue(cv.Type(), elems)
			default:
				out[name] = cv
			}
		default:
			out[name] = cv
		}
	}
	return tftypes.NewValue(config.Type(), out)
}

func (h *epNestedHarness) plan(prior, config tftypes.Value) tftypes.Value {
	h.t.Helper()
	resp, err := h.server.PlanResourceChange(h.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         epTypeName,
		PriorState:       h.dyn(prior),
		ProposedNewState: h.dyn(proposedAttrs(h.t, h.schema.Attributes, prior, config)),
		Config:           h.dyn(config),
	})
	require.NoError(h.t, err)
	require.Empty(h.t, caDiagText(resp.Diagnostics, tfprotov6.DiagnosticSeverityError), "plan returned errors")
	require.Empty(h.t, resp.RequiresReplace, "plan must be an in-place update")
	planned, err := resp.PlannedState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return planned
}

func (h *epNestedHarness) apply(prior, planned, config tftypes.Value) tftypes.Value {
	h.t.Helper()
	resp, err := h.server.ApplyResourceChange(h.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     epTypeName,
		PriorState:   h.dyn(prior),
		PlannedState: h.dyn(planned),
		Config:       h.dyn(config),
	})
	require.NoError(h.t, err)
	require.Empty(h.t, caDiagText(resp.Diagnostics, tfprotov6.DiagnosticSeverityError), "apply returned errors")
	applied, err := resp.NewState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return applied
}

// inconsistencies lists every value that was known in the plan but differs in the applied state -- the check
// behind Terraform core's "Provider produced inconsistent result after apply".
func inconsistencies(t *testing.T, planned, applied tftypes.Value) []string {
	t.Helper()
	var out []string
	err := tftypes.Walk(planned, func(p *tftypes.AttributePath, v tftypes.Value) (bool, error) {
		if !v.IsFullyKnown() {
			return true, nil
		}
		av, _, err := tftypes.WalkAttributePath(applied, p)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: planned %s, missing after apply", p, v))
			return false, nil
		}
		if !v.Equal(av.(tftypes.Value)) {
			out = append(out, fmt.Sprintf("%s: planned %s, applied %s", p, v, av))
		}
		return false, nil
	})
	require.NoError(t, err)
	return out
}

// valueAt returns the value at a path such as regexes[0].error.
func valueAt(t *testing.T, v tftypes.Value, p *tftypes.AttributePath) tftypes.Value {
	t.Helper()
	got, _, err := tftypes.WalkAttributePath(v, p)
	require.NoError(t, err, "path %s", p)
	return got.(tftypes.Value)
}

func epPath(steps ...any) *tftypes.AttributePath {
	p := tftypes.NewAttributePath()
	for _, s := range steps {
		switch s := s.(type) {
		case string:
			p = p.WithAttributeName(s)
		case int:
			p = p.WithElementKeyInt(s)
		}
	}
	return p
}

// epBaseConfig is the configuration matching epFakeInitial with no list-nested attributes declared.
func epBaseConfig() KeyfactorEnrollmentPatternState {
	c := blankEnrollmentPatternState()
	c.Name = types.String{Value: "EP_TF"}
	c.Description = types.String{Value: "before"}
	c.TemplateId = types.Int64{Value: 6}
	return c
}

func strVal(s string) types.String { return types.String{Value: s} }
func nullStr() types.String        { return types.String{Null: true} }
func nullBoolV() types.Bool        { return types.Bool{Null: true} }

func epRegex(subject, regex string) EnrollmentPatternResourceRegex {
	return EnrollmentPatternResourceRegex{SubjectPart: strVal(subject), Regex: strVal(regex), Error: nullStr(), CaseSensitive: nullBoolV()}
}

func epMetadata(id int64) EnrollmentPatternResourceMetadataField {
	return EnrollmentPatternResourceMetadataField{
		MetadataId: types.Int64{Value: id}, DefaultValue: nullStr(), Validation: nullStr(),
		Enrollment: types.Int64{Null: true}, Message: nullStr(), CaseSensitive: nullBoolV(),
	}
}

func epAlgorithm(name string) EnrollmentPatternResourceAlgorithm {
	return EnrollmentPatternResourceAlgorithm{
		Name:       strVal(name),
		BitLengths: types.List{Null: true, ElemType: types.Int64Type},
		Curves:     types.List{Null: true, ElemType: types.StringType},
	}
}

func epNullPolicies() *EnrollmentPatternResourcePolicy {
	p := enrollmentPatternNullPolicy()
	return &p
}

// requireConsistentUpdate plans and applies config over prior and fails on any inconsistency.
func (h *epNestedHarness) requireConsistentUpdate(prior tftypes.Value, cfg KeyfactorEnrollmentPatternState) (planned, applied tftypes.Value) {
	h.t.Helper()
	config := h.config(cfg)
	planned = h.plan(prior, config)
	applied = h.apply(prior, planned, config)
	require.Empty(h.t, inconsistencies(h.t, planned, applied),
		"Provider produced inconsistent result after apply: a nested value planned from the prior state at the same "+
			"list index was not what Command stored")
	return planned, applied
}

// TestUnitEnrollmentPatternRegexInsertedEntryIsConsistent is the scenario from the PR #210 review: a new first
// regex entry without an error message, inserted before an existing entry that has one.
func TestUnitEnrollmentPatternRegexInsertedEntryIsConsistent(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	cfg := epBaseConfig()
	existing := epRegex("CN", "^a")
	existing.Error = strVal("CN must start with a")
	existing.CaseSensitive = types.Bool{Value: true}
	cfg.Regexes = []EnrollmentPatternResourceRegex{epRegex("O", "^b"), existing}

	planned, applied := h.requireConsistentUpdate(prior, cfg)

	require.True(t, !valueAt(t, planned, epPath("regexes", 0, "error")).IsKnown(),
		"the new entry's undeclared error must be unknown, not the old first entry's error")
	require.True(t, valueAt(t, applied, epPath("regexes", 1, "error")).Equal(tftypes.NewValue(tftypes.String, "CN must start with a")))
}

// TestUnitEnrollmentPatternRegexReorderIsConsistent swaps two entries whose error messages are not declared.
func TestUnitEnrollmentPatternRegexReorderIsConsistent(t *testing.T) {
	h := newEPNestedHarness(t)
	// Command holds two entries, both with an error message.
	first := epRegex("CN", "^a")
	first.Error = strVal("CN must start with a")
	second := epRegex("O", "^b")
	second.Error = strVal("O must start with b")
	cfg := epBaseConfig()
	cfg.Regexes = []EnrollmentPatternResourceRegex{first, second}
	_, prior := h.requireConsistentUpdate(h.read(), cfg)

	// Reorder and stop declaring the error messages.
	cfg.Regexes = []EnrollmentPatternResourceRegex{epRegex("O", "^b"), epRegex("CN", "^a")}
	planned, _ := h.requireConsistentUpdate(prior, cfg)
	for i := 0; i < 2; i++ {
		require.False(t, valueAt(t, planned, epPath("regexes", i, "error")).IsKnown(),
			"regexes[%d].error must not be planned to the other entry's error", i)
	}
}

// TestUnitEnrollmentPatternRegexRemovedNestedAttributeKeepsValue removes `error` from an unchanged entry. The
// plan keeps the current value (as for the resource's other Optional+Computed attributes) and Update must send
// it, or Command clears it and the apply is inconsistent.
func TestUnitEnrollmentPatternRegexRemovedNestedAttributeKeepsValue(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	cfg := epBaseConfig()
	cfg.Regexes = []EnrollmentPatternResourceRegex{epRegex("CN", "^a")}
	planned, applied := h.requireConsistentUpdate(prior, cfg)

	want := tftypes.NewValue(tftypes.String, "CN must start with a")
	require.True(t, valueAt(t, planned, epPath("regexes", 0, "error")).Equal(want))
	require.True(t, valueAt(t, applied, epPath("regexes", 0, "error")).Equal(want))
	sent := h.fake.putBody["Regexes"].([]any)[0].(map[string]any)
	require.Equal(t, "CN must start with a", sent["Error"], "Update must send the planned error")
	require.Equal(t, true, sent["CaseSensitive"], "Update must send the planned case_sensitive")
}

// TestUnitEnrollmentPatternMetadataFieldInsertedEntryIsConsistent inserts a metadata field entry before an
// existing one; the new entry's undeclared attributes must not take the old first entry's values.
func TestUnitEnrollmentPatternMetadataFieldInsertedEntryIsConsistent(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	existing := epMetadata(1)
	existing.DefaultValue = strVal("dv1")
	existing.Validation = strVal("^x")
	existing.Enrollment = types.Int64{Value: 2}
	existing.Message = strVal("m1")
	existing.CaseSensitive = types.Bool{Value: true}
	cfg := epBaseConfig()
	cfg.MetadataFields = []EnrollmentPatternResourceMetadataField{epMetadata(2), existing}

	planned, _ := h.requireConsistentUpdate(prior, cfg)
	for _, name := range []string{"default_value", "validation", "enrollment", "message", "case_sensitive"} {
		require.False(t, valueAt(t, planned, epPath("metadata_fields", 0, name)).IsKnown(),
			"metadata_fields[0].%s must be unknown, not the old first entry's value", name)
	}
}

// TestUnitEnrollmentPatternKeyAlgorithmInsertedEntryIsConsistent inserts a primary key algorithm before an
// existing one inside policies.
func TestUnitEnrollmentPatternKeyAlgorithmInsertedEntryIsConsistent(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	ecdsa := epAlgorithm("ECDSA")
	ecdsa.Curves = stringSliceToTfList([]string{"P-256"})
	rsa := epAlgorithm("RSA")
	rsa.BitLengths = types.List{ElemType: types.Int64Type, Elems: convertIntArrayToTerraform([]int32{2048, 4096})}
	cfg := epBaseConfig()
	cfg.Policies = epNullPolicies()
	cfg.Policies.PrimaryKeyAlgorithms = []EnrollmentPatternResourceAlgorithm{ecdsa, rsa}

	planned, _ := h.requireConsistentUpdate(prior, cfg)
	require.False(t, valueAt(t, planned, epPath("policies", "primary_key_algorithms", 0, "bit_lengths")).IsKnown(),
		"ECDSA's undeclared bit_lengths must be unknown, not RSA's")
}

// TestUnitEnrollmentPatternNestedListNoOpPlanHasNoDiff guards the other side: an unchanged configuration that
// leaves the nested attributes undeclared plans exactly the prior state.
func TestUnitEnrollmentPatternNestedListNoOpPlanHasNoDiff(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	cfg := epBaseConfig()
	cfg.Regexes = []EnrollmentPatternResourceRegex{epRegex("CN", "^a")}
	cfg.MetadataFields = []EnrollmentPatternResourceMetadataField{epMetadata(1)}
	cfg.Policies = epNullPolicies()
	cfg.Policies.PrimaryKeyAlgorithms = []EnrollmentPatternResourceAlgorithm{epAlgorithm("RSA")}

	planned := h.plan(prior, h.config(cfg))
	require.True(t, planned.Equal(prior), "a no-op plan must equal the prior state: %v", inconsistencies(t, planned, prior))
}

// TestUnitEnrollmentPatternNestedListUnchangedEntriesStayKnown: when another attribute changes, the undeclared
// nested attributes of unchanged entries keep their prior values in the plan (no "known after apply" noise).
func TestUnitEnrollmentPatternNestedListUnchangedEntriesStayKnown(t *testing.T) {
	h := newEPNestedHarness(t)
	prior := h.read()

	cfg := epBaseConfig()
	cfg.Description = strVal("after")
	cfg.Regexes = []EnrollmentPatternResourceRegex{epRegex("CN", "^a")}
	cfg.MetadataFields = []EnrollmentPatternResourceMetadataField{epMetadata(1)}
	cfg.Policies = epNullPolicies()
	cfg.Policies.PrimaryKeyAlgorithms = []EnrollmentPatternResourceAlgorithm{epAlgorithm("RSA")}

	planned, _ := h.requireConsistentUpdate(prior, cfg)
	for _, p := range []*tftypes.AttributePath{
		epPath("regexes", 0, "error"), epPath("regexes", 0, "case_sensitive"),
		epPath("metadata_fields", 0, "default_value"), epPath("metadata_fields", 0, "enrollment"),
		epPath("policies", "primary_key_algorithms", 0, "bit_lengths"),
	} {
		require.True(t, valueAt(t, planned, p).Equal(valueAt(t, prior, p)), "%s must keep its prior value in the plan", p)
	}
}
