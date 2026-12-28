package keyfactor

// Regression tests for the keyfactor_agents data source reading the whole
// agent list.
//
// The data source sent one GET /Agents with no paging parameters. Command
// answers that with its default first page of 50, so with more than 50 agents
// the rest were never returned, and status_filter, client_machine_filter and
// capability_filter only looked at that first page. The data source now reads
// the list page by page.
//
// The fake Command is pagedListFake (data_source_keyfactor_lookup_paging_unit_test.go):
// it honors PageReturned (1-based) and ReturnLimit and, with neither, returns
// the first 50 agents, as Command does. Read is called against it in-process
// (see test_helpers_inprocess_test.go): no listener, no network. Both the
// keyfactor-go-client and the SDK client of the provider are pointed at it.

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// agentTestID is the AgentId of agent i of the fake.
func agentTestID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

// agentTestItem is agent i of the fake. Statuses cycle New (1), Approved (2),
// Disapproved (3) from agent 3 on (agent i has status i%3+1), and every fifth
// agent reports the K8SSecret capability.
func agentTestItem(i int) map[string]interface{} {
	caps := []string{"K8SCert"}
	if i%5 == 0 {
		caps = append(caps, "K8SSecret")
	}
	return map[string]interface{}{
		"AgentId":                     agentTestID(i),
		"ClientMachine":               fmt.Sprintf("agent-host-%03d", i),
		"Username":                    "svc-orchestrator",
		"AgentPlatform":               1,
		"Version":                     "25.4.1.0",
		"Status":                      i%3 + 1,
		"LastSeen":                    "2026-03-20T00:20:11.017Z",
		"Capabilities":                caps,
		"Blueprint":                   nil,
		"Thumbprint":                  nil,
		"LegacyThumbprint":            nil,
		"AuthCertificateReenrollment": "None",
		"LastThumbprintUsed":          nil,
		"LastErrorCode":               0,
		"LastErrorMessage":            nil,
	}
}

func agentsFake(total int) *pagedListFake {
	return &pagedListFake{listPath: "/KeyfactorAPI/Agents", total: total, item: agentTestItem}
}

// agentsFilters are the optional filter arguments of a keyfactor_agents read.
type agentsFilters struct {
	status     *int64
	machine    string
	capability string
}

// readAgents reads keyfactor_agents against handler with the given filters.
// It returns the state model (zero when the read failed), the raw state and
// the diagnostics.
func readAgents(t *testing.T, handler http.Handler, filters agentsFilters) (dataSourceAgentsModel, tfsdk.State, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()

	schema, d := dataSourceAgentsType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	objType, ok := schema.TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatalf("schema type is %T, want tftypes.Object", schema.TerraformType(ctx))
	}
	vals := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	if filters.status != nil {
		vals["status_filter"] = tftypes.NewValue(tftypes.Number, *filters.status)
	}
	if filters.machine != "" {
		vals["client_machine_filter"] = tftypes.NewValue(tftypes.String, filters.machine)
	}
	if filters.capability != "" {
		vals["capability_filter"] = tftypes.NewValue(tftypes.String, filters.capability)
	}
	config := tfsdk.Config{Schema: schema, Raw: tftypes.NewValue(objType, vals)}

	ds := dataSourceAgents{p: provider{
		configured: true,
		client:     newInProcessLegacyClient(handler),
		sdkClient:  newInProcessSDKClient(handler),
	}}
	resp := &tfsdk.ReadDataSourceResponse{State: tfsdk.State{Schema: schema}}
	ds.Read(ctx, tfsdk.ReadDataSourceRequest{Config: config}, resp)

	var model dataSourceAgentsModel
	if !resp.Diagnostics.HasError() {
		if gd := resp.State.Get(ctx, &model); gd.HasError() {
			t.Fatalf("State.Get returned diagnostics: %+v", gd)
		}
	}
	return model, resp.State, resp.Diagnostics
}

// agentAttrs returns the attributes of every agent in the model, in order.
func agentAttrs(t *testing.T, m dataSourceAgentsModel) []map[string]interface{} {
	t.Helper()
	out := make([]map[string]interface{}, 0, len(m.Agents.Elems))
	for _, e := range m.Agents.Elems {
		obj, ok := e.(types.Object)
		if !ok {
			t.Fatalf("agents element is %T, want types.Object", e)
		}
		row := map[string]interface{}{}
		for name, v := range obj.Attrs {
			row[name] = v
		}
		out = append(out, row)
	}
	return out
}

// agentIDs returns the agent_id of every agent in the model, in order.
func agentIDs(t *testing.T, m dataSourceAgentsModel) []string {
	t.Helper()
	var ids []string
	for _, row := range agentAttrs(t, m) {
		ids = append(ids, row["agent_id"].(types.String).Value)
	}
	return ids
}

// wantAgentIDs returns agentTestID(i) for every i in 1..total that keep reports true for.
func wantAgentIDs(total int, keep func(i int) bool) []string {
	var ids []string
	for i := 1; i <= total; i++ {
		if keep(i) {
			ids = append(ids, agentTestID(i))
		}
	}
	return ids
}

// checkIDs fails the test when got is not want, naming the first difference.
func checkIDs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d agents, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("agent %d is %s, want %s (the list must keep Command's order)", i, got[i], want[i])
		}
	}
}

// checkPageQueries fails the test unless the fake served exactly pages
// 1..pages, in order, each with ReturnLimit lookupPageSize.
func checkPageQueries(t *testing.T, f *pagedListFake, pages int) {
	t.Helper()
	if f.listRequests() != pages {
		t.Fatalf("list requests = %d, want %d", f.listRequests(), pages)
	}
	for i, q := range f.queries {
		if got, want := q.Get("PageReturned"), strconv.Itoa(i+1); got != want {
			t.Errorf("request %d PageReturned = %q, want %q", i+1, got, want)
		}
		if got, want := q.Get("ReturnLimit"), strconv.Itoa(int(lookupPageSize)); got != want {
			t.Errorf("request %d ReturnLimit = %q, want %q", i+1, got, want)
		}
	}
}

// Every agent is returned, in the order Command lists them, however many
// pages the list takes. The read ends at the first page holding fewer than
// lookupPageSize agents: a short page, or an empty one when the total is a
// multiple of the page size.
func TestUnitAgentsPaging_ReturnsEveryAgentAcrossPages(t *testing.T) {
	ps := int(lookupPageSize)
	cases := []struct {
		total int
		pages int
	}{
		{total: 1, pages: 1},
		{total: 50, pages: 1},
		{total: 51, pages: 1},
		{total: ps, pages: 2}, // full page, then an empty one
		{total: 120, pages: 2},
		{total: 2 * ps, pages: 3}, // two full pages, then an empty one
		{total: 2*ps + 50, pages: 3},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d agents", tc.total), func(t *testing.T) {
			f := agentsFake(tc.total)
			m, _, d := readAgents(t, f, agentsFilters{})
			if d.HasError() {
				t.Fatalf("Read returned diagnostics: %s", diagText(d))
			}
			checkIDs(t, agentIDs(t, m), wantAgentIDs(tc.total, func(int) bool { return true }))
			checkPageQueries(t, f, tc.pages)
		})
	}
}

// The filters apply to the whole list, not only to its first page: agents
// beyond the first 50 (and beyond the first page of lookupPageSize) match.
func TestUnitAgentsPaging_FiltersApplyAcrossPages(t *testing.T) {
	const total = 120
	approved := int64(2)
	cases := []struct {
		name    string
		filters agentsFilters
		keep    func(i int) bool
	}{
		{
			name:    "status_filter",
			filters: agentsFilters{status: &approved},
			keep:    func(i int) bool { return i%3+1 == 2 },
		},
		{
			name:    "client_machine_filter",
			filters: agentsFilters{machine: "HOST-115"},
			keep:    func(i int) bool { return i == 115 },
		},
		{
			name:    "capability_filter",
			filters: agentsFilters{capability: "k8ssecret"},
			keep:    func(i int) bool { return i%5 == 0 },
		},
		{
			name:    "status_filter and capability_filter",
			filters: agentsFilters{status: &approved, capability: "K8SSecret"},
			keep:    func(i int) bool { return i%3+1 == 2 && i%5 == 0 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := wantAgentIDs(total, tc.keep)
			if want[len(want)-1] <= agentTestID(int(lookupPageSize)) {
				t.Fatalf("test setup: the last expected match %s is not beyond the first page", want[len(want)-1])
			}
			f := agentsFake(total)
			m, _, d := readAgents(t, f, tc.filters)
			if d.HasError() {
				t.Fatalf("Read returned diagnostics: %s", diagText(d))
			}
			checkIDs(t, agentIDs(t, m), want)
			checkPageQueries(t, f, 2)
		})
	}
}

// A failed request for any page fails the read with the response body, and
// no partial list is written to state.
func TestUnitAgentsPaging_PageErrorFailsTheRead(t *testing.T) {
	for _, failPage := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("page %d fails", failPage), func(t *testing.T) {
			f := agentsFake(2*int(lookupPageSize) + 50)
			requests := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Query().Get("PageReturned") == strconv.Itoa(failPage) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = fmt.Fprintf(w, `{"ErrorCode":"0xA0110001","Message":"unit agents page %d failure"}`, failPage)
					return
				}
				f.ServeHTTP(w, r)
			})

			_, state, d := readAgents(t, handler, agentsFilters{})
			if !d.HasError() {
				t.Fatalf("Read succeeded after page %d failed, want an error", failPage)
			}
			text := diagText(d)
			if !strings.Contains(text, ERR_SUMMARY_AGENT_READ) {
				t.Errorf("diagnostics = %q, want the summary %q", text, ERR_SUMMARY_AGENT_READ)
			}
			if !strings.Contains(text, fmt.Sprintf("unit agents page %d failure", failPage)) {
				t.Errorf("diagnostics = %q, want the response body of the failed page", text)
			}
			if !state.Raw.IsNull() {
				t.Errorf("state = %s, want it left unset (no partial list)", state.Raw)
			}
			if requests != failPage {
				t.Errorf("requests = %d, want %d (the read stops at the failed page)", requests, failPage)
			}
		})
	}
}

// An empty agent list is an empty agents list, not null, and takes one request.
func TestUnitAgentsPaging_EmptyFirstPage(t *testing.T) {
	f := agentsFake(0)
	m, _, d := readAgents(t, f, agentsFilters{})
	if d.HasError() {
		t.Fatalf("Read returned diagnostics: %s", diagText(d))
	}
	if m.Agents.Null || m.Agents.Unknown {
		t.Fatalf("agents is null or unknown, want an empty list")
	}
	if len(m.Agents.Elems) != 0 {
		t.Fatalf("got %d agents, want 0", len(m.Agents.Elems))
	}
	checkPageQueries(t, f, 1)
}

// A server that ignores PageReturned sends page 1 again for every page. That
// is an error naming the cause, not a list holding page 1 over and over.
func TestUnitAgentsPaging_IgnoredPageParameterIsAnError(t *testing.T) {
	f := agentsFake(2*int(lookupPageSize) + 50)
	f.ignorePaging = true
	_, state, d := readAgents(t, f, agentsFilters{})
	if !d.HasError() {
		t.Fatal("Read succeeded against a server that ignores PageReturned, want an error")
	}
	if text := diagText(d); !strings.Contains(text, "ignoring the PageReturned") {
		t.Errorf("diagnostics = %q, want it to say Command is ignoring the PageReturned parameter", text)
	}
	if !state.Raw.IsNull() {
		t.Errorf("state = %s, want it left unset", state.Raw)
	}
	if f.listRequests() != 2 {
		t.Errorf("list requests = %d, want 2", f.listRequests())
	}
}

// An agent on a later page keeps the field values the data source wrote
// before paging: strings exactly as Command sent them (LastSeen is not
// re-formatted, so its trailing zero stays), empty and null strings as null,
// AuthCertificateReenrollment as the enum name, and an AgentPlatform the
// SDK's enum does not list as its number, without failing the read.
func TestUnitAgentsPaging_AgentFieldsKeepTheirValues(t *testing.T) {
	const total, odd = 120, 101
	f := agentsFake(total)
	f.item = func(i int) map[string]interface{} {
		item := agentTestItem(i)
		if i == odd {
			item["AgentPlatform"] = 99
			item["Status"] = 2
			item["LastSeen"] = "2026-03-20T00:20:11.010Z"
			item["Username"] = ""
			item["Blueprint"] = "unit-blueprint"
			item["Thumbprint"] = "ABCDEF0123456789"
			item["AuthCertificateReenrollment"] = "Required"
			item["LastErrorCode"] = -2147483648
			item["LastErrorMessage"] = "unit session error"
		}
		return item
	}

	m, _, d := readAgents(t, f, agentsFilters{machine: fmt.Sprintf("agent-host-%03d", odd)})
	if d.HasError() {
		t.Fatalf("Read returned diagnostics: %s", diagText(d))
	}
	rows := agentAttrs(t, m)
	if len(rows) != 1 {
		t.Fatalf("got %d agents, want 1 (agent %d)", len(rows), odd)
	}
	row := rows[0]

	wantStrings := map[string]string{
		"agent_id":                      agentTestID(odd),
		"client_machine":                fmt.Sprintf("agent-host-%03d", odd),
		"version":                       "25.4.1.0",
		"last_seen":                     "2026-03-20T00:20:11.010Z",
		"blueprint":                     "unit-blueprint",
		"thumbprint":                    "ABCDEF0123456789",
		"auth_certificate_reenrollment": "Required",
		"last_error_message":            "unit session error",
	}
	for name, want := range wantStrings {
		got := row[name].(types.String)
		if got.Null || got.Value != want {
			t.Errorf("%s = %v, want %q", name, got, want)
		}
	}
	for _, name := range []string{"username", "legacy_thumbprint", "last_thumbprint_used"} {
		if got := row[name].(types.String); !got.Null {
			t.Errorf("%s = %v, want null", name, got)
		}
	}
	wantInts := map[string]int64{"agent_platform": 99, "status": 2, "last_error_code": -2147483648}
	for name, want := range wantInts {
		got := row[name].(types.Int64)
		if got.Null || got.Value != want {
			t.Errorf("%s = %v, want %d", name, got, want)
		}
	}
	caps := row["capabilities"].(types.List)
	if len(caps.Elems) != 1 || caps.Elems[0].(types.String).Value != "K8SCert" {
		t.Errorf("capabilities = %v, want [K8SCert]", caps)
	}
}
