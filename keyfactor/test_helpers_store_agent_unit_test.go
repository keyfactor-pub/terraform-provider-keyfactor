package keyfactor

// Unit tests for two pieces of the certificate store integration tests' plumbing.
//
//   - Store test discovery. discoverAgent takes the most recently seen approved agent whatever it manages, and
//     discoverStoreTypeForAgent the first store type matching the agent's capabilities. On a lab with a K8S
//     orchestrator and a remote-file one, that picked the remote-file agent and RFDER whenever it checked in
//     last, and testAccCertStoreConfig (which supplies no store password and no server credentials for a
//     non-K8S type) made Command answer "A password is required for certificate stores of type RFDER".
//     discoverStoreAgent / pickConfigurableStoreType prefer a store type the test config can configure.
//   - The Command version gate. Command 26 assigns stores to orchestrator pools and returns no agent for
//     them, so the assertions on agent_id / agent_assigned only hold on Command 25 and earlier.
//
// The selection logic is plain functions over agents and store types, tested directly.

import (
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storeTypeSpec builds a store type the way Command reports the fields the discovery looks at.
func storeTypeSpec(short string, storeRequired bool, requiredProps ...string) api.CertificateStoreType {
	props := []api.StoreTypePropertyDefinition{{Name: "ServerUseSsl", Required: true}}
	for _, name := range requiredProps {
		props = append(props, api.StoreTypePropertyDefinition{Name: name, Required: true})
	}
	return api.CertificateStoreType{
		Name:            short,
		ShortName:       short,
		PasswordOptions: &api.StoreTypePasswordOptions{StoreRequired: storeRequired},
		Properties:      &props,
	}
}

// labStoreTypes are the store types of the remote lab (Command 25.5.1), reduced to what the discovery reads.
func labStoreTypes() []api.CertificateStoreType {
	return []api.CertificateStoreType{
		storeTypeSpec("K8SCluster", false),
		storeTypeSpec("K8SJKS", true),
		storeTypeSpec("K8SPKCS12", true, "CertificateDataFieldName"),
		storeTypeSpec("K8SSecret", false),
		storeTypeSpec("HCVKVJKS", false, "ServerUsername", "ServerPassword"),
		storeTypeSpec("RFDER", true),
		storeTypeSpec("RFJKS", true),
		storeTypeSpec("RFPEM", true),
	}
}

func TestUnitStoreTypeNeedsCredentialsTestConfigLacks(t *testing.T) {
	cases := map[string]bool{
		"RFDER":      true,  // the failure: a store password is required, the config supplies none
		"RFJKS":      true,  //
		"K8SJKS":     true,  // a store password is required and the config only supplies one for K8SPKCS12
		"HCVKVJKS":   true,  // ServerUsername / ServerPassword required on a non-K8S type
		"K8SPKCS12":  false, // the config supplies store_password and CertificateDataFieldName
		"K8SCluster": false,
		"K8SSecret":  false,
	}
	byName := map[string]api.CertificateStoreType{}
	for _, st := range labStoreTypes() {
		byName[st.ShortName] = st
	}
	for name, want := range cases {
		assert.Equal(t, want, storeTypeNeedsCredentialsTestConfigLacks(byName[name]), name)
	}

	t.Run("a type without PasswordOptions or Properties needs nothing", func(t *testing.T) {
		assert.False(t, storeTypeNeedsCredentialsTestConfigLacks(api.CertificateStoreType{ShortName: "X"}))
	})
	t.Run("k8s prefix is case-insensitive", func(t *testing.T) {
		assert.False(t, storeTypeNeedsCredentialsTestConfigLacks(storeTypeSpec("k8sfoo", false, "ServerUsername")))
	})
}

func TestUnitPickConfigurableStoreType(t *testing.T) {
	t.Run("skips a type the config can not configure", func(t *testing.T) {
		// The remote lab's remote-file agent: every capability needs a store password.
		st, usable, ok := pickConfigurableStoreType(deployStoreTypeCandidates([]string{"RFDER", "RFJKS", "RFPEM"}, labStoreTypes()))
		require.True(t, ok)
		assert.False(t, usable, "every candidate needs credentials the config lacks")
		assert.Equal(t, "RFDER", st.ShortName, "falls back to the first candidate, as the discovery always did")
	})
	t.Run("takes the first usable type in capability order", func(t *testing.T) {
		// K8SJKS needs a store password the config lacks, K8SPKCS12 does not.
		st, usable, ok := pickConfigurableStoreType(deployStoreTypeCandidates([]string{"K8SJKS", "K8SPKCS12", "K8SSecret"}, labStoreTypes()))
		require.True(t, ok)
		assert.True(t, usable)
		assert.Equal(t, "K8SPKCS12", st.ShortName)
	})
	t.Run("a usable first choice is kept", func(t *testing.T) {
		st, usable, ok := pickConfigurableStoreType(deployStoreTypeCandidates([]string{"K8SPKCS12", "K8SCluster"}, labStoreTypes()))
		require.True(t, ok)
		assert.True(t, usable)
		assert.Equal(t, "K8SPKCS12", st.ShortName, "a lab whose first match already works picks what it always picked")
	})
	t.Run("no candidates", func(t *testing.T) {
		_, _, ok := pickConfigurableStoreType(nil)
		assert.False(t, ok)
	})
}

func TestUnitPickStoreTestAgent(t *testing.T) {
	k8sAgent := func(lastSeen string) api.Agent {
		return api.Agent{
			AgentId: "k8s-agent", ClientMachine: "k8s-uo", Status: 2, LastSeen: lastSeen,
			Capabilities: []string{"K8SPKCS12", "K8SSecret", "K8SCluster"},
		}
	}
	remoteFileAgent := func(lastSeen string) api.Agent {
		return api.Agent{
			AgentId: "rf-agent", ClientMachine: "remote-file-uo", Status: 2, LastSeen: lastSeen,
			Capabilities: []string{"RFDER", "RFJKS", "RFPEM"},
		}
	}

	t.Run("the remote-file agent seen last is passed over (the reported failure)", func(t *testing.T) {
		agent, ok := pickStoreTestAgent(
			[]api.Agent{remoteFileAgent("2026-12-15T22:00:00Z"), k8sAgent("2026-12-15T21:00:00Z")}, labStoreTypes())
		require.True(t, ok)
		assert.Equal(t, "k8s-agent", agent.AgentId)
	})
	t.Run("whichever order the lab lists them in", func(t *testing.T) {
		agent, ok := pickStoreTestAgent(
			[]api.Agent{k8sAgent("2026-12-15T21:00:00Z"), remoteFileAgent("2026-12-15T22:00:00Z")}, labStoreTypes())
		require.True(t, ok)
		assert.Equal(t, "k8s-agent", agent.AgentId)
	})
	t.Run("between usable agents the most recently seen wins, as in discoverAgent", func(t *testing.T) {
		older := k8sAgent("2026-12-15T20:00:00Z")
		newer := k8sAgent("2026-12-15T22:00:00Z")
		newer.AgentId = "k8s-newer"
		agent, ok := pickStoreTestAgent([]api.Agent{older, newer}, labStoreTypes())
		require.True(t, ok)
		assert.Equal(t, "k8s-newer", agent.AgentId)
	})
	t.Run("an unapproved agent is never picked", func(t *testing.T) {
		pending := k8sAgent("2026-12-15T22:00:00Z")
		pending.Status = 1
		_, ok := pickStoreTestAgent([]api.Agent{pending}, labStoreTypes())
		assert.False(t, ok)
	})
	t.Run("no agent with a usable store type: the caller falls back to discoverAgent", func(t *testing.T) {
		_, ok := pickStoreTestAgent([]api.Agent{remoteFileAgent("2026-12-15T22:00:00Z")}, labStoreTypes())
		assert.False(t, ok)
	})
	t.Run("the input order is not changed", func(t *testing.T) {
		agents := []api.Agent{remoteFileAgent("2026-12-15T22:00:00Z"), k8sAgent("2026-12-15T21:00:00Z")}
		_, _ = pickStoreTestAgent(agents, labStoreTypes())
		assert.Equal(t, "rf-agent", agents[0].AgentId)
	})
}

func TestUnitParseCommandMajorVersion(t *testing.T) {
	for version, want := range map[string]int{
		"26.2.2.0":   26,
		"25.5.1.0":   25,
		"10.5.0.0":   10,
		"26":         26,
		" 26.1.0.0 ": 26,
		"":           0,
		"not-a-ver":  0,
		"-3.0":       0,
	} {
		assert.Equal(t, want, parseCommandMajorVersion(version), "version %q", version)
	}
}

// versionedAuth is a mock auth config that reports a chosen Command version.
type versionedAuth struct {
	*containerLookupMockAuthConfig
	version string
}

func (v versionedAuth) GetCommandVersion() string { return v.version }

func TestUnitCommandReturnsStoreAgent(t *testing.T) {
	clientFor := func(version string) *api.Client {
		return &api.Client{AuthClient: versionedAuth{containerLookupMockAuthConfig: &containerLookupMockAuthConfig{}, version: version}}
	}
	assert.True(t, commandReturnsStoreAgent(clientFor("25.5.1.0")), "Command 25 returns the agent of a store")
	assert.True(t, commandReturnsStoreAgent(clientFor("12.4.0.0")))
	assert.False(t, commandReturnsStoreAgent(clientFor("26.2.2.0")), "Command 26 assigns stores to orchestrator pools")
	assert.False(t, commandReturnsStoreAgent(clientFor("27.0.0.0")))
	assert.Equal(t, 26, commandMajorVersion(clientFor("26.2.2.0")))
	assert.Equal(t, 0, commandMajorVersion(nil))
	assert.Equal(t, 0, commandMajorVersion(&api.Client{}))
}

func TestUnitStoreAgentCheckGates(t *testing.T) {
	clientFor := func(version string) *api.Client {
		return &api.Client{AuthClient: versionedAuth{containerLookupMockAuthConfig: &containerLookupMockAuthConfig{}, version: version}}
	}
	// A state with the attributes Command 26 produces: agent_id empty, agent_assigned false, agent_identifier null.
	state := &terraform.State{Modules: []*terraform.ModuleState{{
		Path: []string{"root"},
		Resources: map[string]*terraform.ResourceState{
			"keyfactor_certificate_store.test": {
				Type: "keyfactor_certificate_store",
				Primary: &terraform.InstanceState{
					ID:         "x",
					Attributes: map[string]string{"id": "x", "agent_id": "", "agent_assigned": "false", "approved": "true"},
				},
			},
		},
	}}}
	const name = "keyfactor_certificate_store.test"

	t.Run("Command 25 asserts the agent attributes", func(t *testing.T) {
		c := clientFor("25.5.1.0")
		assert.Error(t, checkStoreAgentAttrSet(c, name, "agent_id")(state), "an empty agent_id fails where the agent is returned")
		assert.Error(t, checkStoreAgentAttr(c, name, "agent_assigned", "true")(state))
		assert.Error(t, checkImportedStoreAgentIdentifier(c, name, "guid")(state), "agent_identifier is expected to be the GUID")
	})
	t.Run("Command 26 asserts none of them but the null agent_identifier", func(t *testing.T) {
		c := clientFor("26.2.2.0")
		assert.NoError(t, checkStoreAgentAttrSet(c, name, "agent_id")(state))
		assert.NoError(t, checkStoreAgentAttr(c, name, "agent_assigned", "true")(state))
		assert.NoError(t, checkImportedStoreAgentIdentifier(c, name, "guid")(state), "no agent_identifier attribute after import on 26+")
	})
}

// Command refuses a K8SPKCS12 store without a store password ("A password is required for certificate stores of
// type Kubernetes PKCS12"), and its CertificateDataFieldName property is required. testAccCertStoreConfig
// supplies both; the container / application variants did not, so TestIntKeyfactorCertificateStoreResource_Import_ViaContainer
// failed on a lab whose agent matched K8SPKCS12 first.
func TestUnitStoreConfigVariantsSupplyK8SPKCS12Requirements(t *testing.T) {
	t.Setenv("KEYFACTOR_K8S_IN_CLUSTER_AUTH", "1")
	t.Setenv("KEYFACTOR_K8S_CREDENTIALS_FILE", "")
	t.Setenv("KEYFACTOR_K8S_SERVER_PASSWORD", "")

	variants := map[string]func(storeType string) string{
		"testAccCertStoreConfig": func(st string) string {
			return testAccCertStoreConfig(st, "cm", "agent", "default/p")
		},
		"testAccCertStoreConfigWithAppName": func(st string) string {
			return testAccCertStoreConfigWithAppName(st, "cm", "agent", "default/p", "app")
		},
		"testAccCertStoreConfigWithContainerName": func(st string) string {
			return testAccCertStoreConfigWithContainerName(st, "cm", "agent", "default/p", "cnt")
		},
		"testAccCertStoreWithOwnContainerConfig": func(st string) string {
			return testAccCertStoreWithOwnContainerConfig("cnt", st, "cm", "agent", "default/p")
		},
	}
	for name, build := range variants {
		t.Run(name, func(t *testing.T) {
			pkcs12 := build("K8SPKCS12")
			assert.Contains(t, pkcs12, `store_password   = "Tftest123456"`, "K8SPKCS12 needs a store password")
			assert.Contains(t, pkcs12, `CertificateDataFieldName = "pfx"`, "K8SPKCS12 needs CertificateDataFieldName")
			assert.Contains(t, pkcs12, `KubeSecretType = "pkcs12"`)

			secret := build("K8SSecret")
			assert.NotContains(t, secret, "store_password", "other K8S types get no store password")
			assert.NotContains(t, secret, "CertificateDataFieldName")
		})
	}
	storePasswordLine, certDataFieldLine := k8sPKCS12StoreLines("k8scluster")
	assert.Empty(t, storePasswordLine)
	assert.Empty(t, certDataFieldLine)
}
