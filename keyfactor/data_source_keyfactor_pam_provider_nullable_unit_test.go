package keyfactor

// Regression tests for the keyfactor_pam_provider data source's remote and area
// attributes. Command's response carries both as optional fields, and the SDK
// models them as pointers (nil when the response omits them). The data source
// read them through GetRemote() / GetArea(), which return false / 0 for a nil
// pointer, so a response that omitted them was reported as remote = false and
// area = 0: values Command never returned. The keyfactor_pam_provider resource
// already maps them with boolPtrToTfBool / int32PtrToTfInt64 (nil is null); the
// data source now does the same. Both attributes are computed, so null is a
// valid value for them.
//
// The tests call Read against an in-process handler (see
// test_helpers_inprocess_test.go): no listener, no network.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// pamProviderHandler answers both ways the data source looks a provider up:
// GET PamProviders/{id} (identifier is a number) and GET PamProviders (name).
// extra is merged into the provider's JSON body.
func pamProviderHandler(extra map[string]interface{}) http.Handler {
	body := map[string]interface{}{
		"Id":   5,
		"Name": "unit-pam-provider",
		"ProviderType": map[string]interface{}{
			"Id":   "11111111-2222-3333-4444-555555555555",
			"Name": "UnitPAMType",
		},
	}
	for k, v := range extra {
		body[k] = v
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/KeyfactorAPI/PamProviders/5", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/KeyfactorAPI/PamProviders", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]map[string]interface{}{body})
	})
	return mux
}

// readPAMProviderDataSource looks a provider up by identifier ("5" by id,
// "unit-pam-provider" by name) and returns the resulting state.
func readPAMProviderDataSource(t *testing.T, handler http.Handler, identifier string) KeyfactorPAMProviderDataSource {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourcePAMProviderType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}

	// Config: every attribute null except identifier.
	objType, ok := schema.TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatalf("schema type is %T, want tftypes.Object", schema.TerraformType(ctx))
	}
	vals := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	vals["identifier"] = tftypes.NewValue(objType.AttributeTypes["identifier"], identifier)
	config := tfsdk.Config{Schema: schema, Raw: tftypes.NewValue(objType, vals)}

	ds := dataSourcePAMProvider{p: provider{configured: true, sdkClient: newInProcessSDKClient(handler)}}
	resp := &tfsdk.ReadDataSourceResponse{State: tfsdk.State{Schema: schema}}
	ds.Read(ctx, tfsdk.ReadDataSourceRequest{Config: config}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read returned an error: %+v", resp.Diagnostics)
	}

	var got KeyfactorPAMProviderDataSource
	if d := resp.State.Get(ctx, &got); d.HasError() {
		t.Fatalf("reading back state: %+v", d)
	}
	if got.ID.Value != 5 || got.Name.Value != "unit-pam-provider" {
		t.Fatalf("state = id %d name %q, want id 5 name %q", got.ID.Value, got.Name.Value, "unit-pam-provider")
	}
	return got
}

// A response that omits Remote and Area leaves both null, whichever way the
// provider is looked up. Before the fix they read as false and 0.
func TestUnitPAMProviderDataSource_OmittedRemoteAndAreaAreNull(t *testing.T) {
	for _, tc := range []struct {
		name       string
		identifier string
	}{
		{"by id", "5"},
		{"by name", "unit-pam-provider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readPAMProviderDataSource(t, pamProviderHandler(nil), tc.identifier)

			if !got.Remote.Null {
				t.Errorf("remote = %v (null: %v), want null for a response that omits Remote", got.Remote.Value, got.Remote.Null)
			}
			if !got.Area.Null {
				t.Errorf("area = %d (null: %v), want null for a response that omits Area", got.Area.Value, got.Area.Null)
			}
		})
	}
}

// Values Command does return are reported as returned, including an explicit
// false and 0, which must not be turned into null.
func TestUnitPAMProviderDataSource_ReturnedRemoteAndAreaAreReported(t *testing.T) {
	for _, tc := range []struct {
		name       string
		extra      map[string]interface{}
		wantRemote bool
		wantArea   int64
	}{
		{"true and 3", map[string]interface{}{"Remote": true, "Area": 3}, true, 3},
		{"explicit false and 0", map[string]interface{}{"Remote": false, "Area": 0}, false, 0},
	} {
		for _, identifier := range []string{"5", "unit-pam-provider"} {
			t.Run(tc.name+" looked up by "+identifier, func(t *testing.T) {
				got := readPAMProviderDataSource(t, pamProviderHandler(tc.extra), identifier)

				if got.Remote.Null || got.Remote.Value != tc.wantRemote {
					t.Errorf("remote = %v (null: %v), want %v", got.Remote.Value, got.Remote.Null, tc.wantRemote)
				}
				if got.Area.Null || got.Area.Value != tc.wantArea {
					t.Errorf("area = %d (null: %v), want %d", got.Area.Value, got.Area.Null, tc.wantArea)
				}
			})
		}
	}
}

// Only one of the two omitted: the other is still reported.
func TestUnitPAMProviderDataSource_OmittedRemoteDoesNotNullArea(t *testing.T) {
	got := readPAMProviderDataSource(t, pamProviderHandler(map[string]interface{}{"Area": 2}), "5")

	if !got.Remote.Null {
		t.Errorf("remote = %v (null: %v), want null for a response that omits Remote", got.Remote.Value, got.Remote.Null)
	}
	if got.Area.Null || got.Area.Value != 2 {
		t.Errorf("area = %d (null: %v), want 2", got.Area.Value, got.Area.Null)
	}
}
