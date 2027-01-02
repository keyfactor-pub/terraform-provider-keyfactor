package keyfactor

// Regression tests for how the keyfactor_agent data source picks one agent when
// several match agent_identifier (a ClientMachine name can match more than one
// orchestrator registration).
//
// The documented intent is "the most recently seen agent", and the loop only
// looked at approved agents, but it started from agents[0] whatever its status
// and replaced it only when BOTH last-seen times parsed:
//
//   - an unapproved agent listed first was returned, even if an approved agent
//     was available, whenever it was newer or had never been seen (no LastSeen);
//   - an approved agent that had never been seen, listed first, was never
//     replaced by an approved agent that had been seen;
//   - when no agent was approved, agents[0] was returned with a warning that
//     claimed it was the most recently seen agent.
//
// A store that takes this agent's ID then hands an unapproved orchestrator a
// store. The data source now chooses only among approved agents (Status 2), the
// newest LastSeen first, with a LastSeen that is empty or not a timestamp
// counting as oldest, and reports an error when none is approved, as
// selectApprovedAgentID does for the certificate store resource.
//
// The tests call Read against an in-process handler (see
// test_helpers_inprocess_test.go): no listener, no network.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	agentStatusNew         = 1
	agentStatusApproved    = 2
	agentStatusDisapproved = 3

	agentTestMachine = "orch-01.example.test"
)

// agentRow is one entry of the GET Agents response. lastSeen "" is an agent
// that has never been seen (Command returns no usable timestamp).
func agentRow(id string, status int, lastSeen string) map[string]interface{} {
	return map[string]interface{}{
		"AgentId":       id,
		"ClientMachine": agentTestMachine,
		"Username":      "svc-orchestrator",
		"AgentPlatform": 1,
		"Status":        status,
		"Version":       "11.0.0",
		"LastSeen":      lastSeen,
		"Capabilities":  []string{},
	}
}

func agentsListHandler(agents []map[string]interface{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/KeyfactorAPI/Agents", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(agents)
	})
	return mux
}

// readAgentDataSource runs the agent data source's Read for agentTestMachine
// against the given list of agents.
func readAgentDataSource(t *testing.T, agents []map[string]interface{}) (*tfsdk.ReadDataSourceResponse, CommandAgent) {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceAgentType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}

	// Config: every attribute null except agent_identifier.
	objType, ok := schema.TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatalf("schema type is %T, want tftypes.Object", schema.TerraformType(ctx))
	}
	vals := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	vals["agent_identifier"] = tftypes.NewValue(objType.AttributeTypes["agent_identifier"], agentTestMachine)
	config := tfsdk.Config{Schema: schema, Raw: tftypes.NewValue(objType, vals)}

	ds := dataSourceAgent{p: provider{configured: true, client: newInProcessLegacyClient(agentsListHandler(agents))}}
	resp := &tfsdk.ReadDataSourceResponse{State: tfsdk.State{Schema: schema}}
	ds.Read(ctx, tfsdk.ReadDataSourceRequest{Config: config}, resp)

	var got CommandAgent
	if !resp.Diagnostics.HasError() {
		if d := resp.State.Get(ctx, &got); d.HasError() {
			t.Fatalf("reading back state: %+v", d)
		}
	}
	return resp, got
}

func requireAgentSelected(t *testing.T, agents []map[string]interface{}, wantID string) *tfsdk.ReadDataSourceResponse {
	t.Helper()
	resp, got := readAgentDataSource(t, agents)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read returned an error, want agent %q selected: %+v", wantID, resp.Diagnostics)
	}
	if got.AgentId.Value != wantID {
		t.Fatalf("selected agent %q (status %d, last seen %q), want %q", got.AgentId.Value, got.Status.Value, got.LastSeen.Value, wantID)
	}
	if got.Status.Value != agentStatusApproved {
		t.Errorf("selected agent has status %d, want approved (%d)", got.Status.Value, agentStatusApproved)
	}
	return resp
}

// An unapproved agent that was seen more recently than the approved one, listed
// first, must not win.
func TestUnitAgentDataSource_UnapprovedNewerAgentListedFirstIsNotSelected(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusNew, "2026-12-10T10:00:00Z"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// Same with a disapproved agent.
func TestUnitAgentDataSource_DisapprovedNewerAgentListedFirstIsNotSelected(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusDisapproved, "2026-12-10T10:00:00Z"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// An unapproved agent that has never been seen, listed first, must not win:
// the old code could not compare against its empty LastSeen and kept it.
func TestUnitAgentDataSource_UnapprovedNeverSeenAgentListedFirstIsNotSelected(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusNew, ""),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// No approved agent among several matches: an error, not agents[0].
func TestUnitAgentDataSource_NoApprovedAgentIsAnError(t *testing.T) {
	resp, _ := readAgentDataSource(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusNew, "2026-12-10T10:00:00Z"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusDisapproved, "2026-12-11T10:00:00Z"),
	})

	if !hasAttributeError(resp.Diagnostics, "Approved Agent Not Found") {
		t.Fatalf("diagnostics = %+v, want the %q error", resp.Diagnostics, "Approved Agent Not Found")
	}
	for _, d := range resp.Diagnostics.Errors() {
		if d.Summary() == "Approved Agent Not Found" && !strings.Contains(d.Detail(), "'"+agentTestMachine+"'") {
			t.Errorf("error detail %q must name the identifier %q", d.Detail(), agentTestMachine)
		}
	}
	if !resp.State.Raw.IsNull() {
		t.Errorf("state must not be written when no agent is approved, got: %v", resp.State.Raw)
	}
}

// An approved agent that has never been seen counts as oldest: an approved
// agent that has been seen wins, wherever it is listed. The old code kept the
// first agent when its LastSeen would not parse.
func TestUnitAgentDataSource_ApprovedNeverSeenAgentListedFirstLosesToASeenOne(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusApproved, ""),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// A LastSeen that is not a timestamp is treated like an empty one.
func TestUnitAgentDataSource_UnparseableLastSeenCountsAsOldest(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusApproved, "last tuesday"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// Several approved agents: the newest LastSeen wins, whatever the list order.
func TestUnitAgentDataSource_NewestApprovedAgentWins(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusApproved, "2026-10-01T10:00:00Z"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-12-01T10:00:00.1234567Z"),
		agentRow("33333333-3333-3333-3333-333333333333", agentStatusApproved, "2026-11-01T10:00:00Z"),
		agentRow("44444444-4444-4444-4444-444444444444", agentStatusNew, "2026-12-13T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")
}

// Two approved agents that have never been seen: the first listed, so the
// choice is stable.
func TestUnitAgentDataSource_ApprovedAgentsNeverSeenPickTheFirstListed(t *testing.T) {
	requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusApproved, ""),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, ""),
	}, "11111111-1111-1111-1111-111111111111")
}

// The warning about several matches says what was done: it names the selected
// agent and says it was chosen from the approved ones. It no longer claims it
// returned "the most recently seen agent" when that was not the agent returned.
func TestUnitAgentDataSource_MultipleMatchWarningDescribesTheSelection(t *testing.T) {
	resp := requireAgentSelected(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusNew, "2026-12-10T10:00:00Z"),
		agentRow("22222222-2222-2222-2222-222222222222", agentStatusApproved, "2026-11-01T10:00:00Z"),
	}, "22222222-2222-2222-2222-222222222222")

	if !hasAttributeWarning(resp.Diagnostics, "Multiple Agents Found") {
		t.Fatalf("diagnostics = %+v, want the %q warning", resp.Diagnostics, "Multiple Agents Found")
	}
	for _, d := range resp.Diagnostics.Warnings() {
		if d.Summary() != "Multiple Agents Found" {
			continue
		}
		if !strings.Contains(d.Detail(), "22222222-2222-2222-2222-222222222222") {
			t.Errorf("warning %q must name the selected agent", d.Detail())
		}
		if !strings.Contains(d.Detail(), "approved") {
			t.Errorf("warning %q must say the agent was chosen among the approved ones", d.Detail())
		}
		if strings.Contains(d.Detail(), "Returning the most recently seen agent.") {
			t.Errorf("warning %q still carries the old, inaccurate claim", d.Detail())
		}
	}
}

// A lookup that matches exactly one agent is unchanged: it is returned whatever
// its status (the status is an attribute of the data source).
func TestUnitAgentDataSource_SingleMatchIsReturnedWhateverItsStatus(t *testing.T) {
	resp, got := readAgentDataSource(t, []map[string]interface{}{
		agentRow("11111111-1111-1111-1111-111111111111", agentStatusNew, ""),
	})
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read of a single unapproved agent must not error, got: %+v", resp.Diagnostics)
	}
	if hasAttributeWarning(resp.Diagnostics, "Multiple Agents Found") {
		t.Errorf("a single match must not warn about multiple agents: %+v", resp.Diagnostics)
	}
	if got.AgentId.Value != "11111111-1111-1111-1111-111111111111" || got.Status.Value != agentStatusNew {
		t.Errorf("state = agent %q status %d, want the single agent with status %d", got.AgentId.Value, got.Status.Value, agentStatusNew)
	}
}
