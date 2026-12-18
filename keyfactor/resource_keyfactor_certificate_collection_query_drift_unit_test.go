package keyfactor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	v1 "github.com/Keyfactor/keyfactor-go-client-sdk/v25/api/keyfactor/v1"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// ---------------------------------------------------------------------------
// Regression tests: out-of-band query edits on keyfactor_certificate_collection.
//
// GetById returns no Query, only Content (the server-normalized query). Before
// the fix, Read always copied query from the prior state and refreshed only
// content. When the query was changed outside Terraform (e.g. in the Command
// UI):
//
//   - Read stored the new server content but kept the old query, so config
//     query == state query and the plan showed no query drift;
//   - content's followsDriverModifier then pinned content to the new server
//     content;
//   - the next unrelated in-place update (e.g. description) re-sent the
//     configured query, Command answered with the content for THAT query, and
//     the apply failed with "Provider produced inconsistent result after
//     apply" (while silently reverting the out-of-band edit).
//
// The fix: Read compares the server Content with the Content recorded in the
// prior state. If it changed, query is refreshed to the server Content, so the
// drift shows in the plan and content is left unknown for the restoring Update.
//
// These tests use an explicit httptest fake for the API (no cassette).
// ---------------------------------------------------------------------------

const (
	driftUserQuery   = `(IssuedDN -contains "demo")`
	driftOrigContent = `( IssuedDN -contains "demo" )`
	driftUIContent   = `( IssuedDN -contains "edited-in-ui" )`
)

// newCollectionDriftServer fakes Command after an out-of-band query edit:
// GET /CertificateCollections/{id} returns getContent; PUT /CertificateCollections
// returns putContent (the content for the query Terraform sends back).
func newCollectionDriftServer(t *testing.T, getContent, putContent string) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			g := v1.CSSCMSDataModelModelsCertificateQuery{}
			g.SetId(42)
			g.SetName("Drift Collection_TF")
			g.SetContent(getContent)
			if err := json.NewEncoder(w).Encode(g); err != nil {
				t.Errorf("drift server GET: encode: %v", err)
			}
		case http.MethodPut:
			p := v1.CertificateCollectionsCertificateCollectionResponse{}
			p.SetId(42)
			p.SetName("Drift Collection_TF")
			p.SetDescription("changed description")
			p.SetContent(putContent)
			p.SetQuery(putContent)
			if err := json.NewEncoder(w).Encode(p); err != nil {
				t.Errorf("drift server PUT: encode: %v", err)
			}
		default:
			t.Errorf("drift server: unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
}

func driftPriorState() KeyfactorCertificateCollectionState {
	s := blankCertificateCollectionState()
	s.ID = types.Int64{Value: 42}
	s.Name = types.String{Value: "Drift Collection_TF"}
	s.Description = types.String{Value: "original description"}
	s.Query = types.String{Value: driftUserQuery}
	s.Content = types.String{Value: driftOrigContent}
	return s
}

// runCollectionRead drives Read against a fake server returning serverContent.
func runCollectionRead(t *testing.T, prior KeyfactorCertificateCollectionState, serverContent string) KeyfactorCertificateCollectionState {
	t.Helper()
	ctx := context.Background()
	server := newCollectionDriftServer(t, serverContent, serverContent)
	defer server.Close()
	schema := certificateCollectionSchemaForTest(t, ctx)

	r := resourceCertificateCollection{p: provider{configured: true, sdkClient: newTemplateUpdateSDKClient(server)}}
	req := tfsdk.ReadResourceRequest{State: asCertificateCollectionState(t, ctx, schema, prior)}
	resp := &tfsdk.ReadResourceResponse{State: tfsdk.State{Schema: schema}}
	r.Read(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Read returned unexpected diagnostics: %+v", resp.Diagnostics)
	}
	var got KeyfactorCertificateCollectionState
	if d := resp.State.Get(ctx, &got); d.HasError() {
		t.Fatalf("resp.State.Get: %+v", d)
	}
	return got
}

// TestUnitCertificateCollectionReadDetectsOutOfBandQueryChange: when the
// server content differs from the content recorded in state, Read must refresh
// query so the plan shows drift. Red before the fix (query stayed the user's
// value, hiding the edit).
func TestUnitCertificateCollectionReadDetectsOutOfBandQueryChange(t *testing.T) {
	got := runCollectionRead(t, driftPriorState(), driftUIContent)

	if got.Content.Value != driftUIContent {
		t.Fatalf("content = %q, want refreshed server content %q", got.Content.Value, driftUIContent)
	}
	if got.Query.Null || got.Query.Unknown || got.Query.Value != driftUIContent {
		t.Errorf(
			"query was not refreshed after an out-of-band edit (drift hidden):\n  got:  %+v\n  want: %q",
			got.Query, driftUIContent,
		)
	}
}

// TestUnitCertificateCollectionReadKeepsQuerySpellingWhenContentUnchanged:
// the server-normalization case must still produce no diff -- when the
// server content equals the recorded content, Read keeps the user's spelling
// even though it differs from the normalized content.
func TestUnitCertificateCollectionReadKeepsQuerySpellingWhenContentUnchanged(t *testing.T) {
	got := runCollectionRead(t, driftPriorState(), driftOrigContent)

	if got.Query.Value != driftUserQuery {
		t.Errorf("query = %+v, want the user's spelling %q preserved", got.Query, driftUserQuery)
	}
}

// TestUnitCertificateCollectionReadKeepsNullQueryAfterImport: an imported
// collection has a null query; Read must not invent one from content (the
// existing documented import behavior).
func TestUnitCertificateCollectionReadKeepsNullQueryAfterImport(t *testing.T) {
	prior := driftPriorState()
	prior.Query = types.String{Null: true}
	got := runCollectionRead(t, prior, driftUIContent)

	if !got.Query.Null {
		t.Errorf("query = %+v, want null preserved after import", got.Query)
	}
}

// TestUnitCertificateCollectionOutOfBandQueryEditThenDescriptionUpdateIsConsistent
// walks the full reported sequence: refresh after a UI query edit, plan an
// unrelated description change (content's plan modifier), then Update. The
// planned content must either be unknown or equal what Update stores;
// otherwise Terraform reports "Provider produced inconsistent result after
// apply". Red before the fix: content was pinned to the UI content while the
// PUT response carried the content of the configured query.
func TestUnitCertificateCollectionOutOfBandQueryEditThenDescriptionUpdateIsConsistent(t *testing.T) {
	ctx := context.Background()
	schema := certificateCollectionSchemaForTest(t, ctx)

	// 1. Refresh: the server now holds the UI-edited query.
	refreshed := runCollectionRead(t, driftPriorState(), driftUIContent)

	// 2. Plan: config keeps the original query, changes only description.
	config := blankCertificateCollectionState()
	config.Name = refreshed.Name
	config.Description = types.String{Value: "changed description"}
	config.Query = types.String{Value: driftUserQuery}
	cfg := asCertificateCollectionConfig(t, ctx, schema, config)
	st := asCertificateCollectionState(t, ctx, schema, refreshed)

	m := followsDriverModifier[types.String]{driverPath: path.Root("query")}
	mreq := tfsdk.ModifyAttributePlanRequest{
		Config:          cfg,
		State:           st,
		AttributeConfig: types.String{Null: true},
		AttributeState:  refreshed.Content,
	}
	mresp := &tfsdk.ModifyAttributePlanResponse{AttributePlan: types.String{Unknown: true}}
	m.Modify(ctx, mreq, mresp)
	plannedContent, ok := mresp.AttributePlan.(types.String)
	if !ok {
		t.Fatalf("AttributePlan is %T, want types.String", mresp.AttributePlan)
	}

	plan := refreshed
	plan.Description = config.Description
	plan.Query = config.Query
	plan.Content = plannedContent
	plan.EstimatedCertCount = types.Int64{Unknown: true}
	plan.LastEstimated = types.String{Unknown: true}

	// 3. Apply: Command returns the content of the configured query.
	server := newCollectionDriftServer(t, driftUIContent, driftOrigContent)
	defer server.Close()
	r := resourceCertificateCollection{p: provider{configured: true, sdkClient: newTemplateUpdateSDKClient(server)}}
	planObj := tfsdk.Plan{Schema: schema}
	if d := planObj.Set(ctx, &plan); d.HasError() {
		t.Fatalf("plan.Set: %+v", d)
	}
	ureq := tfsdk.UpdateResourceRequest{Plan: planObj, State: st, Config: cfg}
	uresp := &tfsdk.UpdateResourceResponse{State: tfsdk.State{Schema: schema}}
	r.Update(ctx, ureq, uresp)
	if uresp.Diagnostics.HasError() {
		t.Fatalf("Update returned unexpected diagnostics: %+v", uresp.Diagnostics)
	}
	var applied KeyfactorCertificateCollectionState
	if d := uresp.State.Get(ctx, &applied); d.HasError() {
		t.Fatalf("uresp.State.Get: %+v", d)
	}

	if !plannedContent.Unknown && plannedContent.Value != applied.Content.Value {
		t.Errorf(
			"inconsistent result after apply: planned content %q, applied content %q",
			plannedContent.Value, applied.Content.Value,
		)
	}
	if applied.Query.Value != driftUserQuery {
		t.Errorf("applied query = %q, want configured %q", applied.Query.Value, driftUserQuery)
	}

	// 4. The next refresh sees content matching state: no further drift.
	again := runCollectionRead(t, applied, driftOrigContent)
	if again.Query.Value != driftUserQuery {
		t.Errorf("post-apply refresh query = %q, want %q (no perpetual drift)", again.Query.Value, driftUserQuery)
	}
}
