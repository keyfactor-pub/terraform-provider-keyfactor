package keyfactor

import (
	"context"
	"fmt"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type dataSourceAgentType struct{}

func (r dataSourceAgentType) GetSchema(_ context.Context) (tfsdk.Schema, diag.Diagnostics) {
	return tfsdk.Schema{
		Attributes: map[string]tfsdk.Attribute{
			"id": {
				Type:        types.StringType,
				Computed:    true,
				Description: "Read-only mirror of agent_id for Terraform test framework compatibility.",
			},
			"agent_id": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the GUID of the orchestrator.",
			},
			"agent_identifier": {
				Type:        types.StringType,
				Required:    true,
				Description: "Either the GUID or ClientMachine name of the Keyfactor Command Agent.",
			},
			"client_machine": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the client machine on which the orchestrator is installed.",
			},
			"username": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the Active Directory user or service account the orchestrator is using to connect to Keyfactor Command.",
			},
			"agent_platform": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "An integer indicating the platform for the orchestrator.",
			},
			"status": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "An integer indicating the orchestrator status. 1 = New, 2 = Approved, 3 = Disapproved.",
			},
			"version": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the version of the orchestrator.",
			},
			"last_seen": {
				Type:        types.StringType,
				Computed:    true,
				Description: "The time, in UTC, at which the orchestrator last contacted Keyfactor Command.",
			},
			"capabilities": {
				Type:        types.ListType{ElemType: types.StringType},
				Computed:    true,
				Description: "An array of strings indicating the capabilities reported by the orchestrator. These may be built-in or custom capabilities. ",
			},
			"blueprint": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the name of the blueprint associated with the orchestrator.",
			},
			"thumbprint": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the thumbprint of the certificate that Keyfactor Command is expecting the orchestrator to use for client certificate authentication.",
			},
			"legacy_thumbprint": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the thumbprint of the certificate previously used by the orchestrator for client certificate authentication before a certificate renewal operation took place (rotating the current thumbprint into the legacy thumbprint). The legacy thumbprint is cleared once the orchestrator successfully registers with the new thumbprint.",
			},
			"auth_certificate_reenrollment": {
				Type:        types.StringType,
				Computed:    true,
				Description: "The orchestrator certificate reenrollment request or require status, as the enum name Command returns (for example `None`), not its number. `None` (0): the orchestrator will not request a new client authentication certificate based on this value. `Requested` (1): the orchestrator will request a new client authentication certificate when it next registers for a session and may continue as usual. `Required` (2): the orchestrator will request a new client authentication certificate when it next registers for a session, and will not be granted a new session or allowed to continue until it acquires a new certificate.",
			},
			"last_thumbprint_used": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the thumbprint of the certificate that the orchestrator most recently used for client certificate authentication. In most cases, this will match the Thumbprint.",
			},
			"last_error_code": {
				Type:        types.Int64Type,
				Computed:    true,
				Description: "An integer indicating the last error code, if any, reported from the orchestrator when trying to register a session. This code is cleared on successful session registration.",
			},
			"last_error_message": {
				Type:        types.StringType,
				Computed:    true,
				Description: "A string indicating the last error message, if any, reported from the orchestrator when trying to register a session. This message is cleared on successful session registration.",
			},
		},
		Description: "Reads an existing agent (/orchestrator) from Keyfactor Command using the `/Agents` API. This can be used for `keyfactor_certificate_store` resources.",
	}, nil
}

func (r dataSourceAgentType) NewDataSource(ctx context.Context, p tfsdk.Provider) (tfsdk.DataSource, diag.Diagnostics) {
	return dataSourceAgent{
		p: *(p.(*provider)),
	}, nil
}

type dataSourceAgent struct {
	p provider
}

// agentLastSeen reads an agent's LastSeen time. A LastSeen that is empty (the
// agent has never contacted Command) or is not an RFC 3339 timestamp is the zero
// time, so such an agent counts as the oldest.
func agentLastSeen(ctx context.Context, a api.Agent) time.Time {
	if a.LastSeen == "" {
		return time.Time{}
	}
	seen, err := time.Parse(time.RFC3339, a.LastSeen)
	if err != nil {
		tflog.Warn(ctx, fmt.Sprintf("Error parsing LastSeen time %q for agent '%s', treating it as never seen", a.LastSeen, a.AgentId))
		return time.Time{}
	}
	return seen
}

// selectNewestApprovedAgent returns the approved agent (Status 2) with the most
// recent LastSeen, and false when none of the agents is approved. An agent whose
// LastSeen is empty or unparseable counts as the oldest; of equally recent
// agents the first listed wins, so the choice is stable.
func selectNewestApprovedAgent(ctx context.Context, agents []api.Agent) (api.Agent, bool) {
	var newest api.Agent
	var newestSeen time.Time
	found := false
	for _, a := range agents {
		// 1 = New
		// 2 = Approved
		// 3 = Disapproved
		if a.Status != 2 {
			tflog.Debug(ctx, fmt.Sprintf("Agent '%s' is not approved. Skipping.", a.AgentId))
			continue
		}
		seen := agentLastSeen(ctx, a)
		if !found || seen.After(newestSeen) {
			newest, newestSeen, found = a, seen, true
		}
	}
	return newest, found
}

func (r dataSourceAgent) Read(
	ctx context.Context,
	request tfsdk.ReadDataSourceRequest,
	response *tfsdk.ReadDataSourceResponse,
) {
	var state CommandAgent
	diags := request.Config.Get(ctx, &state)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}

	if state.AgentIdentifier.IsNull() || state.AgentIdentifier.Value == "" {
		response.Diagnostics.AddError(
			"Invalid Agent Identifier",
			"agent_identifier must not be null or empty, please provide either a GUID or ClientMachine name.",
		)
		return
	}

	tflog.Info(ctx, "Read called on agent data source")
	agentIdentifier := state.AgentIdentifier.Value
	tflog.SetField(ctx, "identifier", agentIdentifier)

	agents, err := r.p.client.GetAgent(agentIdentifier)

	if err != nil {
		response.Diagnostics.AddError(
			ERR_SUMMARY_AGENT_READ,
			fmt.Sprintf("Error querying Keyfactor Command for agent '%s': %s", agentIdentifier, err.Error()),
		)
		return
	}

	if len(agents) == 0 {
		response.Diagnostics.AddError(
			"Agent Not Found",
			fmt.Sprintf("No agent found with identifier '%s'", agentIdentifier),
		)
		return
	}

	agent := agents[0]
	if len(agents) > 1 {
		// Several agents match: choose among the approved ones only, so a
		// store never gets handed an unapproved orchestrator.
		selected, found := selectNewestApprovedAgent(ctx, agents)
		if !found {
			response.Diagnostics.AddError(
				"Approved Agent Not Found",
				fmt.Sprintf(
					"Multiple agents were found with identifier '%s', but none of them is approved. Please review your agents on the Keyfactor Command Portal by going to Orchestrators > Management, and ensure the one you're looking for is approved.",
					agentIdentifier,
				),
			)
			return
		}
		agent = selected
		response.Diagnostics.AddWarning(
			"Multiple Agents Found",
			fmt.Sprintf(
				"Multiple agents found with identifier '%s'. Using the approved agent that was seen most recently: '%s'.",
				agentIdentifier,
				agent.AgentId,
			),
		)
	}

	var cababilityValues []attr.Value
	for _, perm := range agent.Capabilities {
		tflog.Debug(ctx, fmt.Sprintf("Capability: %v", perm))
		cababilityValues = append(cababilityValues, types.String{Value: perm})
	}

	var result = CommandAgent{
		AgentId: types.String{Value: agent.AgentId, Null: isNullString(agent.AgentId)},
		AgentIdentifier: types.String{
			Value: state.AgentIdentifier.Value,
			Null:  isNullString(state.AgentIdentifier.Value),
		},
		ClientMachine: types.String{Value: agent.ClientMachine, Null: isNullString(agent.ClientMachine)},
		Username:      types.String{Value: agent.Username, Null: isNullString(agent.Username)},
		AgentPlatform: types.Int64{Value: int64(agent.AgentPlatform)},
		Status:        types.Int64{Value: int64(agent.Status)},
		Version:       types.String{Value: agent.Version, Null: isNullString(agent.Version)},
		LastSeen:      types.String{Value: agent.LastSeen, Null: isNullString(agent.LastSeen)},
		Capabilities:  types.List{ElemType: types.StringType, Elems: cababilityValues},
		Blueprint:     types.String{Value: agent.Blueprint, Null: isNullString(agent.Blueprint)},
		Thumbprint:    types.String{Value: agent.Thumbprint, Null: isNullString(agent.Thumbprint)},
		LegacyThumbprint: types.String{
			Value: agent.LegacyThumbprint,
			Null:  isNullString(agent.LegacyThumbprint),
		},
		AuthCertificateReenrollment: types.String{
			Value: agent.AuthCertificateReenrollment,
			Null:  isNullString(agent.AuthCertificateReenrollment),
		},
		LastThumbprintUsed: types.String{
			Value: agent.LastThumbprintUsed,
			Null:  isNullString(agent.LastThumbprintUsed),
		},
		LastErrorCode: types.Int64{Value: int64(agent.LastErrorCode)},
		LastErrorMessage: types.String{
			Value: agent.LastErrorMessage,
			Null:  isNullString(agent.LastErrorMessage),
		},
	}

	result.syncTfId()

	diags = response.State.Set(ctx, &result)
	response.Diagnostics.Append(diags...)
	if response.Diagnostics.HasError() {
		return
	}
}
