package keyfactor

// Shared harness for the keyfactor_certificate_authority tests that need the real plan/apply machinery.
//
// The tests that use it go through the real framework server (providerserver: PlanResourceChange,
// ApplyResourceChange, ReadResource, ImportResourceState) against a fake Command, with the proposed new state
// computed the way Terraform core does it (a Computed attribute with a null config keeps its prior value). They
// therefore exercise the schema flags, the plan modifiers and Create/Read/Update/Delete together, which is what
// a plan modifier or a PUT body that depends on a plan value needs: neither can be judged from one function in
// isolation (an Unknown plan value is what makes buildCARequest drop a schedule).
//
// fakeCommandCA models the Command behaviour these tests depend on:
//   - GET /CertificateAuthority/{id} returns the CA with the schedules it currently holds.
//   - PUT /CertificateAuthority is a FULL REPLACEMENT of the three schedules: a schedule that is absent from
//     the body (or null) is cleared. Every other field in the body is merged into the CA. Secrets are never
//     returned.
//   - DELETE /CertificateAuthority/{id} answers from a queue of canned replies (204 when the queue is empty).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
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

var caScheduleKeys = []string{"FullScan", "IncrementalScan", "ThresholdCheck"}

// caSecretKeys are the request fields Command never echoes back.
var caSecretKeys = map[string]bool{"ExplicitPassword": true, "AuthCertificate": true, "AuthCertificatePassword": true, "ClientSecret": true}

type caPut struct {
	body      map[string]json.RawMessage
	forceSave bool
}

type caDeleteReply struct {
	status int
	body   string
}

type fakeCommandCA struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	id          int
	base        map[string]interface{}
	sched       map[string]json.RawMessage
	puts        []caPut
	events      []string
	getStatus   int
	deleteQueue []caDeleteReply
}

// newFakeCommandCA starts a fake Command that holds one HTTPS certificate authority (id 7) with no schedules.
func newFakeCommandCA(t *testing.T) *fakeCommandCA {
	t.Helper()
	f := &fakeCommandCA{
		t:  t,
		id: 7,
		base: map[string]interface{}{
			"Id": 7, "LogicalName": "Test-CA", "HostName": "http://ca.example.com/ejbca", "CAType": 1,
			"Delegate": false, "DelegateEnrollment": false, "Remote": false, "Standalone": false, "UseCAConnector": false,
			"MonitorThresholds": false, "IssuanceMax": 0, "IssuanceMin": 0, "FailureMax": 0,
			"RFCEnforcement": false, "AllowedEnrollmentTypes": 0, "KeyRetention": 0, "EnforceUniqueDN": false,
			"SubscriberTerms": false, "AllowOneClickRenewals": false, "NewEndEntityOnRenewAndReissue": false,
			"UseForEnrollment": true, "UseAllowedRequesters": false, "AllowedRequesters": []string{},
			"ExplicitCredentials": false, "TokenURL": "", "ClientId": "", "Scope": "", "Audience": "",
			"LastScan": "2026-12-01T00:00:00Z",
		},
		sched: map[string]json.RawMessage{},
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

// hold sets the schedule Command currently holds under key ("FullScan", ...); "" removes it.
func (f *fakeCommandCA) hold(key, schedule string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if schedule == "" {
		delete(f.sched, key)
		return
	}
	f.sched[key] = json.RawMessage(schedule)
}

// held returns the schedule Command holds under key as decoded JSON (nil when none).
func (f *fakeCommandCA) held(key string) interface{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.sched[key]
	if !ok {
		return nil
	}
	var v interface{}
	require.NoError(f.t, json.Unmarshal(raw, &v))
	return v
}

func (f *fakeCommandCA) setLastScan(v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.base["LastScan"] = v
}

func (f *fakeCommandCA) failGets(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getStatus = status
}

func (f *fakeCommandCA) queueDeletes(r ...caDeleteReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteQueue = append(f.deleteQueue, r...)
}

func (f *fakeCommandCA) putBodies() []caPut {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]caPut(nil), f.puts...)
}

func (f *fakeCommandCA) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeCommandCA) responseLocked() []byte {
	out := map[string]interface{}{}
	for k, v := range f.base {
		out[k] = v
	}
	for k, v := range f.sched {
		out[k] = v
	}
	b, err := json.Marshal(out)
	require.NoError(f.t, err)
	return b
}

func (f *fakeCommandCA) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	byID := strings.HasSuffix(r.URL.Path, fmt.Sprintf("/CertificateAuthority/%d", f.id))
	switch {
	case r.Method == http.MethodGet && byID:
		f.events = append(f.events, "GET")
		if f.getStatus != 0 {
			w.WriteHeader(f.getStatus)
			_, _ = w.Write([]byte(`{"Message":"fake Command: GET refused"}`))
			return
		}
		_, _ = w.Write(f.responseLocked())
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/CertificateAuthority"):
		f.events = append(f.events, "PUT")
		raw, err := io.ReadAll(r.Body)
		require.NoError(f.t, err)
		body := map[string]json.RawMessage{}
		require.NoError(f.t, json.Unmarshal(raw, &body))
		f.puts = append(f.puts, caPut{body: body, forceSave: strings.EqualFold(r.URL.Query().Get("forceSave"), "true")})
		for _, k := range caScheduleKeys {
			if v, ok := body[k]; ok && string(v) != "null" {
				f.sched[k] = v
			} else {
				delete(f.sched, k)
			}
		}
		for k, v := range body {
			if caSecretKeys[k] || k == "Id" || contains(caScheduleKeys, k) {
				continue
			}
			var decoded interface{}
			require.NoError(f.t, json.Unmarshal(v, &decoded))
			f.base[k] = decoded
		}
		_, _ = w.Write(f.responseLocked())
	case r.Method == http.MethodDelete && byID:
		f.events = append(f.events, "DELETE")
		if len(f.deleteQueue) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		reply := f.deleteQueue[0]
		f.deleteQueue = f.deleteQueue[1:]
		w.WriteHeader(reply.status)
		_, _ = w.Write([]byte(reply.body))
	default:
		f.t.Errorf("fake Command: unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// caProtocol drives the real framework server for keyfactor_certificate_authority.
type caProtocol struct {
	t      *testing.T
	ctx    context.Context
	schema tfsdk.Schema
	typ    tftypes.Object
	server tfprotov6.ProviderServer
}

// newCAProtocol returns a harness whose provider talks to fake (nil for plan-only tests).
func newCAProtocol(t *testing.T, fake *fakeCommandCA) *caProtocol {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCertificateAuthorityType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)
	p := &provider{configured: true}
	if fake != nil {
		p.sdkClient = newTemplateUpdateSDKClient(fake.srv)
	}
	server, err := providerserver.NewProtocol6WithError(p)()
	require.NoError(t, err)
	return &caProtocol{t: t, ctx: ctx, schema: schema, typ: schema.TerraformType(ctx).(tftypes.Object), server: server}
}

const caTypeName = "keyfactor_certificate_authority"

func (h *caProtocol) dyn(v tftypes.Value) *tfprotov6.DynamicValue {
	dv, err := tfprotov6.NewDynamicValue(h.typ, v)
	require.NoError(h.t, err)
	return &dv
}

func (h *caProtocol) null() tftypes.Value { return tftypes.NewValue(h.typ, nil) }

func (h *caProtocol) attrs(v tftypes.Value) map[string]tftypes.Value {
	h.t.Helper()
	var m map[string]tftypes.Value
	require.NoError(h.t, v.As(&m))
	return m
}

// value turns a model into a state value.
func (h *caProtocol) value(m KeyfactorCertificateAuthority) tftypes.Value {
	h.t.Helper()
	return stateWith(h.t, h.schema, m).Raw
}

// model turns a state value back into a model.
func (h *caProtocol) model(v tftypes.Value) KeyfactorCertificateAuthority {
	h.t.Helper()
	var m KeyfactorCertificateAuthority
	d := tfsdk.State{Schema: h.schema, Raw: v}.Get(h.ctx, &m)
	require.False(h.t, d.HasError(), "%v", d)
	return m
}

// config turns a model into a configuration value: a Computed-only attribute cannot be set in config.
func (h *caProtocol) config(m KeyfactorCertificateAuthority) tftypes.Value {
	h.t.Helper()
	cfg := h.attrs(h.value(m))
	for name, a := range h.schema.Attributes {
		if a.Computed && !a.Optional {
			cfg[name] = tftypes.NewValue(cfg[name].Type(), nil)
		}
	}
	return tftypes.NewValue(h.typ, cfg)
}

// proposed is what Terraform core hands the provider as the proposed new state: a Computed attribute that the
// config leaves null keeps its prior value (null on a create).
func (h *caProtocol) proposed(prior, config tftypes.Value) tftypes.Value {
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

// caDiagText renders diagnostics of one severity for assertion messages and Contains checks.
func caDiagText(diags []*tfprotov6.Diagnostic, severity tfprotov6.DiagnosticSeverity) string {
	var parts []string
	for _, d := range diags {
		if d.Severity == severity {
			parts = append(parts, d.Summary+": "+d.Detail)
		}
	}
	return strings.Join(parts, "\n")
}

// plan runs PlanResourceChange and returns the planned state.
func (h *caProtocol) plan(prior, config tftypes.Value) tftypes.Value {
	h.t.Helper()
	resp, err := h.server.PlanResourceChange(h.ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName:         caTypeName,
		PriorState:       h.dyn(prior),
		ProposedNewState: h.dyn(h.proposed(prior, config)),
		Config:           h.dyn(config),
	})
	require.NoError(h.t, err)
	require.Empty(h.t, caDiagText(resp.Diagnostics, tfprotov6.DiagnosticSeverityError), "plan returned errors")
	planned, err := resp.PlannedState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return planned
}

// apply runs ApplyResourceChange for a planned state and returns the new state and the diagnostics.
func (h *caProtocol) apply(prior, planned, config tftypes.Value) (tftypes.Value, []*tfprotov6.Diagnostic) {
	h.t.Helper()
	resp, err := h.server.ApplyResourceChange(h.ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName:       caTypeName,
		PriorState:     h.dyn(prior),
		PlannedState:   h.dyn(planned),
		Config:         h.dyn(config),
		PlannedPrivate: nil,
	})
	require.NoError(h.t, err)
	if resp.NewState == nil {
		return h.null(), resp.Diagnostics
	}
	newState, err := resp.NewState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return newState, resp.Diagnostics
}

// update plans and applies a change from prior to config, and checks the result the way Terraform core does.
func (h *caProtocol) update(prior, config tftypes.Value) (planned, applied tftypes.Value, diags []*tfprotov6.Diagnostic) {
	h.t.Helper()
	planned = h.plan(prior, config)
	applied, diags = h.apply(prior, planned, config)
	return planned, applied, diags
}

// destroy runs the Delete of a resource whose prior state is given.
func (h *caProtocol) destroy(prior tftypes.Value) []*tfprotov6.Diagnostic {
	h.t.Helper()
	_, diags := h.apply(prior, h.null(), h.null())
	return diags
}

// read runs ReadResource.
func (h *caProtocol) read(current tftypes.Value) (tftypes.Value, []*tfprotov6.Diagnostic) {
	h.t.Helper()
	resp, err := h.server.ReadResource(h.ctx, &tfprotov6.ReadResourceRequest{TypeName: caTypeName, CurrentState: h.dyn(current)})
	require.NoError(h.t, err)
	if resp.NewState == nil {
		return h.null(), resp.Diagnostics
	}
	state, err := resp.NewState.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return state, resp.Diagnostics
}

// importState runs ImportResourceState for id and returns the imported state and the diagnostics.
func (h *caProtocol) importState(id string) (tftypes.Value, []*tfprotov6.Diagnostic) {
	h.t.Helper()
	resp, err := h.server.ImportResourceState(h.ctx, &tfprotov6.ImportResourceStateRequest{TypeName: caTypeName, ID: id})
	require.NoError(h.t, err)
	if len(resp.ImportedResources) == 0 {
		return h.null(), resp.Diagnostics
	}
	state, err := resp.ImportedResources[0].State.Unmarshal(h.typ)
	require.NoError(h.t, err)
	return state, resp.Diagnostics
}

// imported is what `terraform import` leaves in state: ImportResourceState followed by the refresh that
// Terraform core runs on the imported object.
func (h *caProtocol) imported(id string) tftypes.Value {
	h.t.Helper()
	st, diags := h.importState(id)
	require.Empty(h.t, caDiagText(diags, tfprotov6.DiagnosticSeverityError), "import returned errors")
	refreshed, diags := h.read(st)
	require.Empty(h.t, caDiagText(diags, tfprotov6.DiagnosticSeverityError), "read after import returned errors")
	return refreshed
}

// requireAppliedMatchesPlan is Terraform core's "Provider produced inconsistent result after apply" rule: every
// attribute that was fully known in the plan must have exactly that value after apply.
func requireAppliedMatchesPlan(t *testing.T, h *caProtocol, planned, applied tftypes.Value) {
	t.Helper()
	p, a := h.attrs(planned), h.attrs(applied)
	var bad []string
	for name, pv := range p {
		if pv.IsFullyKnown() && !pv.Equal(a[name]) {
			bad = append(bad, fmt.Sprintf(".%s (planned %s, applied %s)", name, pv, a[name]))
		}
	}
	sort.Strings(bad)
	require.Empty(t, bad, "Provider produced inconsistent result after apply")
}

// requireDecodedJSONEqual compares a captured request body field with the expected JSON.
func requireDecodedJSONEqual(t *testing.T, want string, got json.RawMessage, msg string) {
	t.Helper()
	var w, g interface{}
	require.NoError(t, json.Unmarshal([]byte(want), &w), "bad expectation %s", want)
	require.NoError(t, json.Unmarshal(got, &g), "%s: body field is not JSON: %s", msg, string(got))
	if !reflect.DeepEqual(w, g) {
		t.Fatalf("%s: want %s, got %s", msg, want, string(got))
	}
}

// minimalCAConfig is a configuration that declares only what the resource requires, plus issuance_max (the
// attribute the update tests change, so the plan has a difference to apply).
func minimalCAConfig(issuanceMax int64) KeyfactorCertificateAuthority {
	cfg := blankCAConfig()
	cfg.IssuanceMax.Null = false
	cfg.IssuanceMax.Value = issuanceMax
	return cfg
}

// managed is the state of a CA that Terraform created from a configuration declaring no secret: the imported
// and refreshed object, with the write-only secrets null as Create leaves them. (Import leaves them null too
// since the import-secrets fix; the explicit nulling keeps this helper independent of how import behaves.)
func (h *caProtocol) managed(id string) tftypes.Value {
	h.t.Helper()
	m := h.model(h.imported(id))
	null := func() types.String { return types.String{Null: true} }
	m.ExplicitPassword, m.AuthCertificate, m.AuthCertificatePassword, m.ClientSecret = null(), null(), null(), null()
	return h.value(m)
}
