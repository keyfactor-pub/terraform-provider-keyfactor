package keyfactor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	v1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUnitBuildPAMParamValuesClearReachesRequest is a regression test for the bug where clearing
// param_values (going from a real list to an explicit empty list) collapsed to a nil Go slice. The
// SDK's ToMap omits a nil ProviderTypeParamValues but serializes a non-nil empty slice as [], so the
// nil made the clear silently no-op server-side and the old parameter values stayed in place. The
// nil-versus-empty distinction of the input must survive: an explicit empty input yields a non-nil
// empty slice (the clear), a nil input (attribute never declared) stays nil (omitted).
func TestUnitBuildPAMParamValuesClearReachesRequest(t *testing.T) {
	got := buildPAMParamValues([]KeyfactorPAMParamValue{})
	require.NotNil(t, got, "an explicit empty param_values must produce a non-nil empty slice so the clear reaches the request")
	assert.Len(t, got, 0)

	updateReq := v1.PAMProviderUpdateRequestLegacy{}
	updateReq.ProviderTypeParamValues = got
	serialized, err := updateReq.ToMap()
	require.NoError(t, err)
	_, present := serialized["ProviderTypeParamValues"]
	assert.True(t, present, "cleared param_values must be present in the request body as an empty list, not omitted")

	assert.Nil(t, buildPAMParamValues(nil), "undeclared param_values must stay nil/omitted")

	populated := buildPAMParamValues([]KeyfactorPAMParamValue{
		{ParamID: types.Int64{Value: 3}, Name: types.String{Value: "Host"}, Value: types.String{Value: "h"}},
	})
	require.Len(t, populated, 1)
	assert.Equal(t, int32(3), populated[0].GetId())
}

// pamUpdateRequestBody drives resourcePAMProvider.Update with the given prior and planned
// param_values and returns the JSON object the provider PUT to /PamProviders.
func pamUpdateRequestBody(t *testing.T, stateParams, planParams []KeyfactorPAMParamValue) map[string]json.RawMessage {
	t.Helper()
	ctx := context.Background()

	var putBody []byte
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		putBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Id":7,"Name":"pam","ProviderType":{"Id":"11111111-2222-3333-4444-555555555555"}}`))
	})

	schema, diags := resourcePAMProviderResourceType{}.GetSchema(ctx)
	require.False(t, diags.HasError(), "%v", diags)
	mk := func(params []KeyfactorPAMParamValue) KeyfactorPAMProvider {
		return KeyfactorPAMProvider{
			ID:             types.String{Value: "7"},
			Name:           types.String{Value: "pam"},
			ProviderTypeID: types.String{Value: "11111111-2222-3333-4444-555555555555"},
			Remote:         types.Bool{Null: true},
			Area:           types.Int64{Null: true},
			ParamValues:    params,
		}
	}
	st := stateWith(t, schema, mk(stateParams))
	pl := stateWith(t, schema, mk(planParams))

	res := resourcePAMProvider{p: provider{configured: true, sdkClient: newInProcessSDKClient(h)}}
	resp := &tfsdk.UpdateResourceResponse{State: st}
	res.Update(ctx, tfsdk.UpdateResourceRequest{State: st, Plan: tfsdk.Plan{Schema: schema, Raw: pl.Raw}}, resp)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.NotEmpty(t, putBody, "Update must send a PUT")

	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(putBody, &body))
	return body
}

// An explicit param_values = [] (the user cleared every parameter) must reach the PUT as [] so
// Command removes the stored values.
func TestUnitPAMProviderUpdate_ExplicitEmptyParamValuesIsSentAsEmptyList(t *testing.T) {
	prior := []KeyfactorPAMParamValue{
		{ParamID: types.Int64{Value: 3}, Name: types.String{Value: "Host"}, Value: types.String{Value: "h"}},
	}
	body := pamUpdateRequestBody(t, prior, []KeyfactorPAMParamValue{})
	raw, present := body["ProviderTypeParamValues"]
	require.True(t, present, "an explicit empty param_values must be present in the PUT body; body keys: %v", body)
	assert.JSONEq(t, `[]`, string(raw))
}

// An undeclared param_values stays out of the PUT entirely (the server keeps whatever it has).
func TestUnitPAMProviderUpdate_UndeclaredParamValuesIsOmitted(t *testing.T) {
	body := pamUpdateRequestBody(t, nil, nil)
	_, present := body["ProviderTypeParamValues"]
	assert.False(t, present, "an undeclared param_values must be omitted from the PUT body")
}

// A populated param_values is still sent as the list the user wrote.
func TestUnitPAMProviderUpdate_PopulatedParamValuesIsSent(t *testing.T) {
	params := []KeyfactorPAMParamValue{
		{ParamID: types.Int64{Value: 3}, Name: types.String{Value: "Host"}, Value: types.String{Value: "h"}},
	}
	body := pamUpdateRequestBody(t, nil, params)
	raw, present := body["ProviderTypeParamValues"]
	require.True(t, present)
	var list []map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &list))
	require.Len(t, list, 1)
	assert.EqualValues(t, 3, list[0]["Id"])
}
