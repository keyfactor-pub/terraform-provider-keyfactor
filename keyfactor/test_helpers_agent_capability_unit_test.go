package keyfactor

// Unit tests for the agent discovery of a test that needs one particular capability.
//
// TestIntKeyfactorCertificateDeployResource_BothPaths needs an agent that manages K8SPKCS12. It used discoverAgent,
// which takes the approved agent that checked in last. On the kind lab, with a K8S orchestrator and a Hashicorp
// Vault one, that was sometimes the Vault agent, and the test skipped itself ("agent does not support K8SPKCS12"):
// the same heartbeat instability that failed the other deployment tests, here silently dropping coverage.
// discoverAgentWithCapability picks, the same way on every run, an approved agent that has the capability.
// The fixtures are the kind lab's agents (kindAgents, in test_helpers_deploy_store_path_unit_test.go).

import (
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitPickAgentWithCapability(t *testing.T) {
	now := time.Now()
	const maxStale = 24 * time.Hour

	t.Run("the agent that checked in last does not decide", func(t *testing.T) {
		for name, ages := range map[string][2]time.Duration{
			"the Vault agent checked in last (the skipped run)": {5 * time.Minute, time.Minute},
			"the K8S agent checked in last":                     {time.Minute, 5 * time.Minute},
			"both at the same moment":                           {time.Minute, time.Minute},
		} {
			agent, ok, notes := pickAgentWithCapability(kindAgents(now.Add(-ages[0]), now.Add(-ages[1])), "K8SPKCS12", now, maxStale)
			require.True(t, ok, name)
			assert.Equal(t, kindPrimaryID, agent.AgentId, name)
			assert.Len(t, notes, 1, name)
			assert.Contains(t, notes[0], "agent "+kindSecondaryID+" (machine kfclab-uo-secondary-uo) skipped: no K8SPKCS12 capability", name)
		}
	})

	t.Run("the capability is matched without regard to case", func(t *testing.T) {
		agent, ok, _ := pickAgentWithCapability(kindAgents(now, now), "k8spkcs12", now, maxStale)
		require.True(t, ok)
		assert.Equal(t, kindPrimaryID, agent.AgentId)
	})

	t.Run("the other capability finds the other agent", func(t *testing.T) {
		agent, ok, _ := pickAgentWithCapability(kindAgents(now, now), "HCVPKI", now, maxStale)
		require.True(t, ok)
		assert.Equal(t, kindSecondaryID, agent.AgentId)
	})

	t.Run("no agent has the capability: not found, with a reason for each agent", func(t *testing.T) {
		_, ok, notes := pickAgentWithCapability(kindAgents(now, now), "RFDER", now, maxStale)
		assert.False(t, ok)
		assert.Len(t, notes, 2)
	})

	t.Run("the order of the agent list does not decide", func(t *testing.T) {
		agents := []api.Agent{
			{AgentId: "b-id", ClientMachine: "uo-b", Status: 2, LastSeen: now.Format(time.RFC3339Nano), Capabilities: []string{"K8SPKCS12"}},
			{AgentId: "a-id", ClientMachine: "uo-a", Status: 2, LastSeen: now.Add(-time.Hour).Format(time.RFC3339Nano), Capabilities: []string{"K8SPKCS12"}},
		}
		reversed := []api.Agent{agents[1], agents[0]}
		first, ok, notes := pickAgentWithCapability(agents, "K8SPKCS12", now, maxStale)
		second, _, _ := pickAgentWithCapability(reversed, "K8SPKCS12", now, maxStale)
		require.True(t, ok)
		assert.Equal(t, "a-id", first.AgentId, "by client machine, not by who checked in last")
		assert.Equal(t, first.AgentId, second.AgentId)
		require.Len(t, notes, 1)
		assert.Contains(t, notes[0], "agent b-id (machine uo-b) not used")
	})

	t.Run("an agent that is not approved is never chosen", func(t *testing.T) {
		agents := kindAgents(now, now)
		agents[1].Status = 1 // the K8S agent
		_, ok, notes := pickAgentWithCapability(agents, "K8SPKCS12", now, maxStale)
		assert.False(t, ok)
		assert.Contains(t, notes[0]+notes[1], "not approved (status 1)")
	})

	t.Run("an active agent beats a stale one, and a stale one is used when it is the only one", func(t *testing.T) {
		agents := []api.Agent{
			{AgentId: "a-id", ClientMachine: "uo-a", Status: 2, LastSeen: now.Add(-72 * time.Hour).Format(time.RFC3339Nano), Capabilities: []string{"K8SPKCS12"}},
			{AgentId: "b-id", ClientMachine: "uo-b", Status: 2, LastSeen: now.Add(-time.Minute).Format(time.RFC3339Nano), Capabilities: []string{"K8SPKCS12"}},
		}
		agent, ok, notes := pickAgentWithCapability(agents, "K8SPKCS12", now, maxStale)
		require.True(t, ok)
		assert.Equal(t, "b-id", agent.AgentId)
		assert.Contains(t, notes[0], "agent a-id (machine uo-a) last seen")

		agent, ok, _ = pickAgentWithCapability(agents[:1], "K8SPKCS12", now, maxStale)
		require.True(t, ok)
		assert.Equal(t, "a-id", agent.AgentId)
	})

	t.Run("no agents", func(t *testing.T) {
		_, ok, notes := pickAgentWithCapability(nil, "K8SPKCS12", now, maxStale)
		assert.False(t, ok)
		assert.Empty(t, notes)
	})
}

// The whole discovery against a fake Command that reports the kind lab's agents.
func TestUnitDiscoverAgentWithCapability_KindLabUsesTheK8SAgentWhicheverCheckedInLast(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID", "")
	now := time.Now()

	// The Vault agent checked in last: discoverAgent takes it (and the test skipped), the capability discovery does not.
	client := fakeDeployLab(t, kindAgents(now.Add(-5*time.Minute), now.Add(-time.Minute)), kindStoreTypes())
	oldID, _ := discoverAgent(t, client)
	assert.Equal(t, kindSecondaryID, oldID, "the regular discovery takes the most recently seen agent")
	agentID, machine := discoverAgentWithCapability(t, client, "K8SPKCS12")
	assert.Equal(t, kindPrimaryID, agentID)
	assert.Equal(t, "kfclab-uo-primary-uo", machine)

	// The K8S agent checked in last: the same agent.
	client = fakeDeployLab(t, kindAgents(now.Add(-time.Minute), now.Add(-5*time.Minute)), kindStoreTypes())
	again, _ := discoverAgentWithCapability(t, client, "K8SPKCS12")
	assert.Equal(t, agentID, again)
}

// The override wins without any lookup (the client is nil: using it would panic).
func TestUnitDiscoverAgentWithCapability_EnvironmentOverrideWins(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID", "agent-from-env")
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_CLIENT_MACHINE", "machine-from-env")

	agentID, machine := discoverAgentWithCapability(t, nil, "K8SPKCS12")

	assert.Equal(t, "agent-from-env", agentID)
	assert.Equal(t, "machine-from-env", machine)
}
