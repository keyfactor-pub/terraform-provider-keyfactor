package keyfactor

// Unit tests for the store type discovery of the deployment integration tests.
//
// The deployment tests deploy a certificate to a store without naming an alias. On a lab whose agent supports
// K8SPKCS12 (which requires one) discoverStoreTypeForAgent picked it, because it takes the first agent capability
// that matches a store type, and Command refused to schedule the deployment: "An alias is required for
// certificate store with id ...". On a lab whose first match was alias-free (K8SSecret) the same tests passed.
// discoverDeployStoreTypeForAgent prefers a store type that does not require an alias.
//
// The selection is plain functions over the store type list, tested directly; one test runs the whole discovery
// against a fake Command that reports the store types and the agent.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func storeTypeNamed(short, alias string) api.CertificateStoreType {
	return api.CertificateStoreType{Name: short, ShortName: short, CustomAliasAllowed: alias}
}

func shortNames(sts []api.CertificateStoreType) []string {
	out := make([]string, 0, len(sts))
	for _, st := range sts {
		out = append(out, st.ShortName)
	}
	return out
}

func TestUnitStoreTypeRequiresAlias(t *testing.T) {
	for alias, want := range map[string]bool{
		"Required":   true,
		"required":   true,
		" REQUIRED ": true,
		"2":          true,
		"Optional":   false,
		"Forbidden":  false,
		"0":          false,
		"1":          false,
		"":           false, // not reported: not known to require one
	} {
		assert.Equal(t, want, storeTypeRequiresAlias(storeTypeNamed("X", alias)), "CustomAliasAllowed %q", alias)
	}
}

func TestUnitPickStoreTypeWithoutRequiredAlias(t *testing.T) {
	required, optional, forbidden := "Required", "Optional", "Forbidden"

	t.Run("skips a type that requires an alias", func(t *testing.T) {
		st, aliasFree, ok := pickStoreTypeWithoutRequiredAlias([]api.CertificateStoreType{
			storeTypeNamed("K8SPKCS12", required),
			storeTypeNamed("K8SSecret", forbidden),
		})
		require.True(t, ok)
		assert.True(t, aliasFree)
		assert.Equal(t, "K8SSecret", st.ShortName)
	})

	t.Run("keeps the caller's order when the first is already fine", func(t *testing.T) {
		st, aliasFree, _ := pickStoreTypeWithoutRequiredAlias([]api.CertificateStoreType{
			storeTypeNamed("K8SSecret", forbidden),
			storeTypeNamed("K8SPKCS12", required),
		})
		assert.True(t, aliasFree)
		assert.Equal(t, "K8SSecret", st.ShortName, "a lab whose first choice was alias-free picks what it always picked")
	})

	t.Run("an optional alias is fine", func(t *testing.T) {
		st, aliasFree, _ := pickStoreTypeWithoutRequiredAlias([]api.CertificateStoreType{
			storeTypeNamed("K8SPKCS12", required),
			storeTypeNamed("K8SJKS", optional),
		})
		assert.True(t, aliasFree)
		assert.Equal(t, "K8SJKS", st.ShortName)
	})

	t.Run("all require one: the first, flagged", func(t *testing.T) {
		st, aliasFree, ok := pickStoreTypeWithoutRequiredAlias([]api.CertificateStoreType{
			storeTypeNamed("K8SPKCS12", required),
			storeTypeNamed("K8SJKS", required),
		})
		require.True(t, ok)
		assert.False(t, aliasFree)
		assert.Equal(t, "K8SPKCS12", st.ShortName)
	})

	t.Run("none", func(t *testing.T) {
		_, _, ok := pickStoreTypeWithoutRequiredAlias(nil)
		assert.False(t, ok)
	})
}

func TestUnitDeployStoreTypeCandidates(t *testing.T) {
	all := []api.CertificateStoreType{
		storeTypeNamed("JKS", "Required"),
		storeTypeNamed("K8SPKCS12", "Required"),
		storeTypeNamed("K8SSecret", "Forbidden"),
		storeTypeNamed("K8SJKS", "Required"),
	}

	t.Run("agent capabilities, in capability order, matched case-insensitively", func(t *testing.T) {
		got := deployStoreTypeCandidates([]string{"k8spkcs12", "Unknown", "K8SSECRET", "K8SPKCS12"}, all)
		assert.Equal(t, []string{"K8SPKCS12", "K8SSecret"}, shortNames(got), "capability order, no duplicates, no store type without a capability")
	})

	t.Run("no capability matches a store type", func(t *testing.T) {
		assert.Empty(t, deployStoreTypeCandidates([]string{"Nothing"}, all))
	})

	t.Run("no capabilities: K8S store types first", func(t *testing.T) {
		got := deployStoreTypeCandidates(nil, all)
		assert.Equal(t, []string{"K8SPKCS12", "K8SSecret", "K8SJKS", "JKS"}, shortNames(got))
	})
}

// fakeStoreTypeLab serves the agent list and the store type list of a lab.
func fakeStoreTypeLab(t *testing.T, agentID string, capabilities []string, storeTypes []api.CertificateStoreType) *api.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/Agents"):
			_ = json.NewEncoder(w).Encode([]api.Agent{{AgentId: agentID, Capabilities: capabilities, Status: 2}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/CertificateStoreTypes"):
			_ = json.NewEncoder(w).Encode(storeTypes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return newTemplateTestClient(srv)
}

// The failing lab: the agent lists K8SPKCS12 (which requires an alias) before K8SSecret.
func TestUnitDiscoverDeployStoreTypeForAgent_AvoidsAStoreTypeThatRequiresAnAlias(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "")
	const agent = "agent-1"
	client := fakeStoreTypeLab(t, agent, []string{"K8SPKCS12", "K8SSecret", "K8SJKS"}, []api.CertificateStoreType{
		storeTypeNamed("K8SJKS", "Required"),
		storeTypeNamed("K8SSecret", "Forbidden"),
		storeTypeNamed("K8SPKCS12", "Required"),
	})

	assert.Equal(t, "K8SPKCS12", discoverStoreTypeForAgent(t, client, agent),
		"the regular discovery takes the first matching capability, and that one requires an alias (the failure)")
	assert.Equal(t, "K8SSecret", discoverDeployStoreTypeForAgent(t, client, agent),
		"the deployment discovery takes the first one that does not")
}

func TestUnitDiscoverDeployStoreTypeForAgent_KeepsAFirstChoiceThatNeedsNoAlias(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "")
	const agent = "agent-1"
	client := fakeStoreTypeLab(t, agent, []string{"K8SSecret", "K8SPKCS12"}, []api.CertificateStoreType{
		storeTypeNamed("K8SPKCS12", "Required"),
		storeTypeNamed("K8SSecret", "Forbidden"),
	})

	assert.Equal(t, discoverStoreTypeForAgent(t, client, agent), discoverDeployStoreTypeForAgent(t, client, agent),
		"on a lab where the regular discovery already picked an alias-free type (kind), nothing changes")
}

func TestUnitDiscoverDeployStoreTypeForAgent_EveryTypeRequiresAnAliasStillPicksOne(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "")
	const agent = "agent-1"
	client := fakeStoreTypeLab(t, agent, []string{"K8SPKCS12", "K8SJKS"}, []api.CertificateStoreType{
		storeTypeNamed("K8SJKS", "Required"),
		storeTypeNamed("K8SPKCS12", "Required"),
	})

	assert.Equal(t, "K8SPKCS12", discoverDeployStoreTypeForAgent(t, client, agent), "the regular choice, with a warning in the log")
}

// The environment override wins without any lookup (the client is nil: using it would panic).
func TestUnitDiscoverDeployStoreTypeForAgent_EnvironmentOverrideWins(t *testing.T) {
	t.Setenv("KEYFACTOR_CERTIFICATE_STORE_TYPE", "K8SPKCS12")

	assert.Equal(t, "K8SPKCS12", discoverDeployStoreTypeForAgent(t, nil, "agent-1"))
}
