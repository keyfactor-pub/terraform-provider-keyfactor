package keyfactor

// Unit tests for the deployment tests' agent and store type discovery on a lab whose orchestrators include one that
// manages Hashicorp Vault store types (the kind lab, Command 26.2.2).
//
// That agent's capabilities are HCVKVPEM, HCVKVPFX, HCVPKI, HCVKVP12 and HCVKVJKS. All but HCVPKI require an alias,
// so the alias filter left HCVPKI, an alias-free type whose store path is fixed ("/"). The tests give every store a
// unique path, and Command refused it: "The certificate store 'Storepath' value '/tf-int-test-deploy-...' is not
// valid. Valid values are '/'." Nine deployment tests failed at that first step. Which of the lab's two agents the
// tests used was not stable either: discoverAgent takes the one that checked in last.
//
// The discovery now reads the store type's own metadata (StorePathType, StorePathValue) and chooses the agent by
// identity. The selection is plain functions over agents and store types, tested directly with the shapes the lab
// reports; the store type names below are only fixture data, the code never branches on one.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// vaultStoreType is a store type the way the kind lab reports a Hashicorp Vault one.
func vaultStoreType(short, alias, storePathValue string) api.CertificateStoreType {
	return api.CertificateStoreType{
		Name: short, ShortName: short, CustomAliasAllowed: alias, StorePathValue: storePathValue,
		PasswordOptions: &api.StoreTypePasswordOptions{StoreRequired: false},
	}
}

// A store type that is alias-free but takes only one store path is not used while another type is usable.
func TestUnitDiscoverDeployStoreTypeForAgent_SkipsAStoreTypeWithAFixedStorePath(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "")
	const agent = "agent-1"
	client := fakeStoreTypeLab(t, agent, []string{"HCVKVPEM", "HCVPKI", "K8SSecret"}, []api.CertificateStoreType{
		vaultStoreType("HCVKVPEM", "Required", ""),
		vaultStoreType("HCVPKI", "Forbidden", "/"),
		storeTypeNamed("K8SSecret", "Forbidden"),
	})

	assert.Equal(t, "K8SSecret", discoverDeployStoreTypeForAgent(t, client, agent),
		"HCVPKI needs no alias but accepts only the store path \"/\"; the tests cannot make a store unique with it")
}

func TestUnitStoreTypeStorePathRestriction(t *testing.T) {
	free := func(pathType, value string) api.CertificateStoreType {
		return api.CertificateStoreType{ShortName: "X", StorePathType: pathType, StorePathValue: value}
	}
	for name, tc := range map[string]struct {
		st         api.CertificateStoreType
		restricted bool
	}{
		"nothing reported (free form)":                    {free("", ""), false},
		"free form, spelled out":                          {free("Freeform", ""), false},
		"free form, other spellings":                      {free(" free form ", "  "), false},
		"free form by number":                             {free("0", ""), false},
		"one required value (the lab's Vault PKI type)":   {free("", "/"), true},
		"a placeholder value":                             {free("", "n/a"), true},
		"a fixed value":                                   {free("My", ""), true},
		"multiple choice, as a JSON list of values":       {free("", `["Production","Staging"]`), true},
		"fixed type with its value":                       {free("Fixed", "/"), true},
		"multiple choice type":                            {free("MultipleChoice", `["a","b"]`), true},
		"a type this does not know is read as restricted": {free("SomethingNew", ""), true},
		"free form with a value is not trusted as free":   {free("Freeform", "/"), true},
	} {
		got := storeTypeStorePathRestriction(tc.st)
		assert.Equal(t, tc.restricted, got != "", "%s: %q", name, got)
	}
}

// kindStoreTypes are the store types of the kind lab that matter here, with the metadata Command reports.
func kindStoreTypes() []api.CertificateStoreType {
	return []api.CertificateStoreType{
		vaultStoreType("HCVKVPEM", "Required", ""),
		vaultStoreType("HCVKVPFX", "Required", ""),
		vaultStoreType("HCVKVP12", "Required", ""),
		vaultStoreType("HCVKVJKS", "Required", ""),
		vaultStoreType("HCVPKI", "Forbidden", "/"),
		storeTypeNamed("K8SSecret", "Forbidden"),
		storeTypeNamed("K8STLSSecr", "Forbidden"),
		storeTypeNamed("K8SCert", "Forbidden"),
		storeTypeNamed("K8SPKCS12", "Required"),
		storeTypeNamed("K8SJKS", "Required"),
		storeTypeNamed("K8SCluster", "Required"),
		storeTypeNamed("K8SNS", "Required"),
	}
}

const (
	kindPrimaryID   = "693c722e-2bdf-4e70-b829-b943e6509e21"
	kindSecondaryID = "e829a3db-fe67-412d-a744-716cc0ec96ff"
)

// kindAgents are the kind lab's two approved orchestrators, seen at the given times.
func kindAgents(primarySeen, secondarySeen time.Time) []api.Agent {
	return []api.Agent{
		{
			AgentId: kindSecondaryID, ClientMachine: "kfclab-uo-secondary-uo", Status: 2, LastSeen: secondarySeen.Format(time.RFC3339Nano),
			Capabilities: []string{"HCVKVPEM", "HCVKVPFX", "HCVPKI", "SSL", "HCVKVP12", "HCVKVJKS"},
		},
		{
			AgentId: kindPrimaryID, ClientMachine: "kfclab-uo-primary-uo", Status: 2, LastSeen: primarySeen.Format(time.RFC3339Nano),
			Capabilities: []string{"K8SSecret", "K8STLSSecr", "K8SCluster", "K8SCert", "K8SPKCS12", "SSL", "K8SJKS", "K8SNS"},
		},
	}
}

func TestUnitPickDeployStoreType(t *testing.T) {
	t.Run("the Vault agent has no type the tests can use, and says why for each", func(t *testing.T) {
		candidates := deployStoreTypeCandidates([]string{"HCVKVPEM", "HCVKVPFX", "HCVPKI", "SSL", "HCVKVP12", "HCVKVJKS"}, kindStoreTypes())

		st, usable, ok, notes := pickDeployStoreType(candidates)

		require.True(t, ok)
		assert.False(t, usable)
		assert.Equal(t, "HCVKVPEM", st.ShortName, "the least bad choice: the first that only needs an alias, so Command's own error is the failure")
		require.Len(t, notes, 5)
		assert.Contains(t, strings.Join(notes, "\n"), `store type HCVPKI skipped: its store path is restricted (StorePathType="", StorePathValue="/")`)
		assert.Contains(t, notes[0], "store type HCVKVPEM skipped: it requires an alias")
	})

	t.Run("the K8S agent gets the first alias-free type", func(t *testing.T) {
		candidates := deployStoreTypeCandidates([]string{"K8SSecret", "K8STLSSecr", "K8SCluster", "K8SCert", "K8SPKCS12", "SSL", "K8SJKS", "K8SNS"}, kindStoreTypes())

		st, usable, ok, notes := pickDeployStoreType(candidates)

		require.True(t, ok)
		assert.True(t, usable)
		assert.Equal(t, "K8SSecret", st.ShortName)
		assert.Empty(t, notes)
	})

	t.Run("a type with a fixed path is not chosen over an alias-requiring one with a free path", func(t *testing.T) {
		st, usable, ok, _ := pickDeployStoreType([]api.CertificateStoreType{
			vaultStoreType("A", "Forbidden", "/"),
			vaultStoreType("B", "Required", ""),
		})
		require.True(t, ok)
		assert.False(t, usable)
		assert.Equal(t, "B", st.ShortName, "a unique store can still be created with B; the failure is then Command's alias message")
	})

	t.Run("only restricted types", func(t *testing.T) {
		st, usable, ok, _ := pickDeployStoreType([]api.CertificateStoreType{vaultStoreType("A", "Forbidden", "/"), vaultStoreType("B", "Forbidden", "n/a")})
		require.True(t, ok)
		assert.False(t, usable)
		assert.Equal(t, "A", st.ShortName)
	})

	t.Run("no candidates", func(t *testing.T) {
		_, _, ok, _ := pickDeployStoreType(nil)
		assert.False(t, ok)
	})
}

func TestUnitPickDeployAgent(t *testing.T) {
	now := time.Now()
	const maxStale = 24 * time.Hour

	// The kind lab: whichever orchestrator checked in last, the K8S one is used, and always with the same type.
	t.Run("the agent that checked in last does not decide", func(t *testing.T) {
		for name, ages := range map[string][2]time.Duration{
			"the Vault agent checked in last (the failing run)": {5 * time.Minute, time.Minute},
			"the K8S agent checked in last":                     {time.Minute, 5 * time.Minute},
			"both at the same moment":                           {time.Minute, time.Minute},
		} {
			choice, ok, notes := pickDeployAgent(kindAgents(now.Add(-ages[0]), now.Add(-ages[1])), kindStoreTypes(), now, maxStale)
			require.True(t, ok, name)
			assert.Equal(t, kindPrimaryID, choice.Agent.AgentId, name)
			assert.Equal(t, "K8SSecret", choice.StoreType.ShortName, name)
			assert.True(t, choice.Fresh, name)
			assert.Contains(t, strings.Join(notes, "\n"), "agent "+kindSecondaryID+" (machine kfclab-uo-secondary-uo) skipped: no store type the tests can use", name)
			assert.Contains(t, strings.Join(notes, "\n"), "store type HCVPKI skipped: its store path is restricted", name)
		}
	})

	t.Run("the order of the agent list does not decide", func(t *testing.T) {
		agents := kindAgents(now, now)
		reversed := []api.Agent{agents[1], agents[0]}
		a, _, _ := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		b, _, _ := pickDeployAgent(reversed, kindStoreTypes(), now, maxStale)
		assert.Equal(t, a.Agent.AgentId, b.Agent.AgentId)
	})

	t.Run("only the Vault agent: none, with the reasons", func(t *testing.T) {
		_, ok, notes := pickDeployAgent(kindAgents(now, now)[:1], kindStoreTypes(), now, maxStale)
		assert.False(t, ok)
		require.Len(t, notes, 1)
		assert.Contains(t, notes[0], "kfclab-uo-secondary-uo")
		assert.Contains(t, notes[0], "HCVPKI skipped")
	})

	t.Run("two usable agents: the first by machine name, the other is logged", func(t *testing.T) {
		agents := []api.Agent{
			{AgentId: "b-id", ClientMachine: "uo-b", Status: 2, LastSeen: now.Format(time.RFC3339Nano), Capabilities: []string{"K8SSecret"}},
			{AgentId: "a-id", ClientMachine: "uo-a", Status: 2, LastSeen: now.Add(-time.Hour).Format(time.RFC3339Nano), Capabilities: []string{"K8SSecret"}},
		}
		choice, ok, notes := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		require.True(t, ok)
		assert.Equal(t, "a-id", choice.Agent.AgentId)
		require.Len(t, notes, 1)
		assert.Contains(t, notes[0], "agent b-id (machine uo-b) not used")
	})

	t.Run("an agent that is not approved is never chosen", func(t *testing.T) {
		agents := kindAgents(now, now)
		agents[1].Status = 1
		_, ok, notes := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		assert.False(t, ok)
		assert.Contains(t, strings.Join(notes, "\n"), "not approved (status 1)")
	})

	t.Run("an active agent beats a stale one whatever their names", func(t *testing.T) {
		agents := []api.Agent{
			{AgentId: "a-id", ClientMachine: "uo-a", Status: 2, LastSeen: now.Add(-72 * time.Hour).Format(time.RFC3339Nano), Capabilities: []string{"K8SSecret"}},
			{AgentId: "b-id", ClientMachine: "uo-b", Status: 2, LastSeen: now.Add(-time.Minute).Format(time.RFC3339Nano), Capabilities: []string{"K8SSecret"}},
		}
		choice, ok, notes := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		require.True(t, ok)
		assert.Equal(t, "b-id", choice.Agent.AgentId)
		assert.Contains(t, strings.Join(notes, "\n"), "agent a-id (machine uo-a) last seen")
	})

	t.Run("a stale agent is used when no active one can be", func(t *testing.T) {
		agents := kindAgents(now.Add(-72*time.Hour), now.Add(-time.Minute)) // K8S agent stale, Vault agent active but unusable
		choice, ok, _ := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		require.True(t, ok)
		assert.Equal(t, kindPrimaryID, choice.Agent.AgentId)
		assert.False(t, choice.Fresh)
	})

	t.Run("a LastSeen that cannot be read counts as active", func(t *testing.T) {
		agents := []api.Agent{{AgentId: "a-id", ClientMachine: "uo-a", Status: 2, LastSeen: "not a time", Capabilities: []string{"K8SSecret"}}}
		choice, ok, _ := pickDeployAgent(agents, kindStoreTypes(), now, maxStale)
		require.True(t, ok)
		assert.True(t, choice.Fresh)
	})

	t.Run("no agents", func(t *testing.T) {
		_, ok, notes := pickDeployAgent(nil, kindStoreTypes(), now, maxStale)
		assert.False(t, ok)
		assert.Empty(t, notes)
	})
}

// fakeDeployLab serves the agent list and the store type list of a lab with several agents.
func fakeDeployLab(t *testing.T, agents []api.Agent, storeTypes []api.CertificateStoreType) *api.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/Agents"):
			_ = json.NewEncoder(w).Encode(agents)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/CertificateStoreTypes"):
			_ = json.NewEncoder(w).Encode(storeTypes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return newTemplateTestClient(srv)
}

// The whole discovery the deployment tests run (agent, then store type for that agent), against the kind lab's shape.
func TestUnitDiscoverDeployAgent_KindLabUsesTheK8SAgentAndAUsableStoreType(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID", "")
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "")
	now := time.Now()

	// The Vault agent checked in last: discoverAgent takes it (the failure), discoverDeployAgent does not.
	client := fakeDeployLab(t, kindAgents(now.Add(-5*time.Minute), now.Add(-time.Minute)), kindStoreTypes())

	oldID, oldMachine := discoverAgent(t, client)
	assert.Equal(t, kindSecondaryID, oldID, "the regular discovery takes the most recently seen agent")
	assert.Equal(t, "kfclab-uo-secondary-uo", oldMachine)

	agentID, machine := discoverDeployAgent(t, client)
	assert.Equal(t, kindPrimaryID, agentID)
	assert.Equal(t, "kfclab-uo-primary-uo", machine)
	assert.Equal(t, "K8SSecret", discoverDeployStoreTypeForAgent(t, client, agentID))

	// Again, with the other agent seen last: the same answer.
	client = fakeDeployLab(t, kindAgents(now.Add(-time.Minute), now.Add(-5*time.Minute)), kindStoreTypes())
	again, _ := discoverDeployAgent(t, client)
	assert.Equal(t, agentID, again)
}

// With no agent that can run the tests the discovery falls back to the regular one, so the test fails with
// Command's own message, as before.
func TestUnitDiscoverDeployAgent_NoUsableAgentFallsBackToTheRegularDiscovery(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID", "")
	now := time.Now()
	client := fakeDeployLab(t, kindAgents(now, now)[:1], kindStoreTypes())

	agentID, _ := discoverDeployAgent(t, client)

	assert.Equal(t, kindSecondaryID, agentID)
}

// The override wins without any lookup (the client is nil: using it would panic).
func TestUnitDiscoverDeployAgent_EnvironmentOverrideWins(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID", "agent-from-env")
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_CLIENT_MACHINE", "machine-from-env")

	agentID, machine := discoverDeployAgent(t, nil)

	assert.Equal(t, "agent-from-env", agentID)
	assert.Equal(t, "machine-from-env", machine)
}
