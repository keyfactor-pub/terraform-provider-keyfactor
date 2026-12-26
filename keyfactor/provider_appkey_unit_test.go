package keyfactor

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnitProviderSchema_AppKeyIsDeprecatedNoOp pins the decision for the
// `appkey` provider attribute: it has never been read (API key authentication
// was a TODO in the initial release and was dropped), so it stays accepted --
// removing it would break existing configurations -- but is deprecated, says it
// has no effect, and no longer advertises the KEYFACTOR_APPKEY variable as if it
// did something.
func TestUnitProviderSchema_AppKeyIsDeprecatedNoOp(t *testing.T) {
	schema, diags := (&provider{}).GetSchema(context.Background())
	require.False(t, diags.HasError(), "%v", diags)

	attr, ok := schema.Attributes["appkey"]
	require.True(t, ok, "appkey must stay in the schema so existing configurations keep working")
	assert.True(t, attr.Optional)
	assert.True(t, attr.Sensitive, "a value someone configured as a secret stays sensitive")
	assert.NotEmpty(t, attr.DeprecationMessage, "appkey must be deprecated so practitioners are warned")
	assert.Contains(t, attr.DeprecationMessage, "no effect")
	assert.Contains(t, attr.Description, "no effect")
	assert.Contains(t, attr.Description, "KEYFACTOR_APPKEY", "the description must say the variable is not read")
	assert.Contains(t, attr.Description, "not read")
}

// TestUnitGetServerConfig_AppKeyDoesNotAuthenticate shows `appkey` is inert: it
// does not stand in for credentials, and it does not disturb working basic auth.
func TestUnitGetServerConfig_AppKeyDoesNotAuthenticate(t *testing.T) {
	t.Run("alone it is not a credential", func(t *testing.T) {
		isolateProviderAuthEnv(t)
		server := newFakeCommandServer(t)
		cfg := skipVerifyConfig(t, server.URL, types.Bool{Value: true})
		cfg.Username, cfg.Password, cfg.Domain = types.String{}, types.String{}, types.String{}
		cfg.ApiKey = types.String{Value: "some-application-key"}

		srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.True(t, diags.HasError())
		assert.Nil(t, srvCfg)
		assert.Equal(t, "client configuration error", diags[0].Summary())
	})

	t.Run("it does not change basic authentication", func(t *testing.T) {
		isolateProviderAuthEnv(t)
		server := newFakeCommandServer(t)
		cfg := skipVerifyConfig(t, server.URL, types.Bool{Value: true})
		cfg.ApiKey = types.String{Value: "some-application-key"}

		srvCfg, diags := (&provider{}).getServerConfig(cfg, context.Background())
		require.False(t, diags.HasError(), "%v", diags)
		assert.Equal(t, "user", srvCfg.Username)
		assert.Equal(t, "pass", srvCfg.Password)
	})
}
