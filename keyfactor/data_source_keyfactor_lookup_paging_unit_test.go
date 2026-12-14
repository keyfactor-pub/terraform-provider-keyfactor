package keyfactor

// Regression tests for the name lookups of the keyfactor_certificate_template,
// keyfactor_certificate_authority and keyfactor_pam_provider data sources.
//
// Each looks a name up by listing the endpoint and matching client-side
// (/Templates does not filter by name server-side, and the template data source
// matches three name fields). The list request carried no paging parameters, so
// Command answered with its default first page of 50 and an item beyond it was
// reported "not found". The lookups now read the list page by page.
//
// The fake Command below answers a list request the way Command does: it
// honors PageReturned (1-based) and ReturnLimit, and with neither it returns
// the first 50 items. The tests call Read against it in-process (see
// test_helpers_inprocess_test.go): no listener, no network.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// pagedListFake serves GET <listPath> with item(1..total) as Command pages it,
// and GET <listPath>/{id} with detail(id) when detail is set. ignorePaging
// makes it ignore PageReturned (it still honors ReturnLimit), as a server that
// does not support paging would.
type pagedListFake struct {
	listPath     string
	total        int
	item         func(i int) map[string]interface{}
	detail       func(id int) map[string]interface{}
	ignorePaging bool

	// queries holds the query of every list request, in order.
	queries []url.Values
}

func (f *pagedListFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if rest, ok := strings.CutPrefix(r.URL.Path, f.listPath+"/"); ok && f.detail != nil {
		id, err := strconv.Atoi(rest)
		if err != nil || id < 1 || id > f.total {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(f.detail(id))
		return
	}
	if r.URL.Path != f.listPath {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	q := r.URL.Query()
	f.queries = append(f.queries, q)

	page, limit := 1, 50
	if v, err := strconv.Atoi(q.Get("PageReturned")); err == nil && !f.ignorePaging {
		page = v
	}
	if v, err := strconv.Atoi(q.Get("ReturnLimit")); err == nil {
		limit = v
	}
	if page < 1 || limit < 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	out := []map[string]interface{}{}
	for i := (page-1)*limit + 1; i <= page*limit && i <= f.total; i++ {
		out = append(out, f.item(i))
	}
	_ = json.NewEncoder(w).Encode(out)
}

// listRequests returns the number of list requests the fake has served.
func (f *pagedListFake) listRequests() int { return len(f.queries) }

// readLookup reads a data source by identifier and returns the state and the
// diagnostics, for the caller to check.
func readLookup(
	t *testing.T,
	schema tfsdk.Schema,
	read func(context.Context, tfsdk.ReadDataSourceRequest, *tfsdk.ReadDataSourceResponse),
	identifier string,
) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()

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

	resp := &tfsdk.ReadDataSourceResponse{State: tfsdk.State{Schema: schema}}
	read(ctx, tfsdk.ReadDataSourceRequest{Config: config}, resp)
	return resp.State, resp.Diagnostics
}

// diagText joins the summary and detail of every diagnostic.
func diagText(d diag.Diagnostics) string {
	var parts []string
	for _, e := range d {
		parts = append(parts, e.Summary()+" "+e.Detail())
	}
	return strings.Join(parts, " | ")
}

// ---------------------------------------------------------------------------
// Fakes for the three endpoints
// ---------------------------------------------------------------------------

func templateFake(total int) *pagedListFake {
	item := func(i int) map[string]interface{} {
		return map[string]interface{}{
			"Id":           i,
			"CommonName":   fmt.Sprintf("tpl-common-%04d", i),
			"TemplateName": fmt.Sprintf("TplShort%04d", i),
			"DisplayName":  fmt.Sprintf("Tpl Display %04d", i),
		}
	}
	return &pagedListFake{
		listPath: "/KeyfactorAPI/Templates",
		total:    total,
		item:     item,
		detail:   func(id int) map[string]interface{} { return item(id) },
	}
}

func certificateAuthorityFake(total int) *pagedListFake {
	return &pagedListFake{
		listPath: "/KeyfactorAPI/CertificateAuthority",
		total:    total,
		item: func(i int) map[string]interface{} {
			return map[string]interface{}{
				"Id":          i,
				"LogicalName": fmt.Sprintf("Unit-CA-%04d", i),
				"HostName":    fmt.Sprintf("ca-%04d.example.invalid", i),
			}
		},
	}
}

func pamProviderFake(total int) *pagedListFake {
	return &pagedListFake{
		listPath: "/KeyfactorAPI/PamProviders",
		total:    total,
		item: func(i int) map[string]interface{} {
			return map[string]interface{}{
				"Id":   i,
				"Name": fmt.Sprintf("Unit-PAM-%04d", i),
				"ProviderType": map[string]interface{}{
					"Id":   "11111111-2222-3333-4444-555555555555",
					"Name": "UnitPAMType",
				},
			}
		},
	}
}

func readTemplateLookup(t *testing.T, f *pagedListFake, identifier string) (KeyfactorCertificateTemplateDataSource, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceCertificateTemplateType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	ds := dataSourceCertificateTemplate{p: provider{configured: true, sdkClient: newInProcessSDKClient(f)}}
	state, diags := readLookup(t, schema, ds.Read, identifier)
	var got KeyfactorCertificateTemplateDataSource
	if !diags.HasError() {
		if d := state.Get(ctx, &got); d.HasError() {
			t.Fatalf("reading back state: %+v", d)
		}
	}
	return got, diags
}

func readCALookup(t *testing.T, f *pagedListFake, identifier string) (KeyfactorCertificateAuthorityDataSource, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceCertificateAuthorityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	ds := dataSourceCertificateAuthority{p: provider{configured: true, sdkClient: newInProcessSDKClient(f)}}
	state, diags := readLookup(t, schema, ds.Read, identifier)
	var got KeyfactorCertificateAuthorityDataSource
	if !diags.HasError() {
		if d := state.Get(ctx, &got); d.HasError() {
			t.Fatalf("reading back state: %+v", d)
		}
	}
	return got, diags
}

func readPAMLookup(t *testing.T, f *pagedListFake, identifier string) (KeyfactorPAMProviderDataSource, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourcePAMProviderType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	ds := dataSourcePAMProvider{p: provider{configured: true, sdkClient: newInProcessSDKClient(f)}}
	state, diags := readLookup(t, schema, ds.Read, identifier)
	var got KeyfactorPAMProviderDataSource
	if !diags.HasError() {
		if d := state.Get(ctx, &got); d.HasError() {
			t.Fatalf("reading back state: %+v", d)
		}
	}
	return got, diags
}

// ---------------------------------------------------------------------------
// An item beyond Command's default first page of 50 is found
// ---------------------------------------------------------------------------

// Item 120 sits on page 2 at the lookup's page size, and past the first 50 at
// Command's default. Before the fix none of these was found.
func TestUnitLookupPaging_TemplateOnLaterPageIsFound(t *testing.T) {
	for _, tc := range []struct {
		name       string
		identifier string
	}{
		{"by common name", "tpl-common-0120"},
		{"by template name", "TplShort0120"},
		{"by display name", "Tpl Display 0120"},
		{"case-insensitively", "TPL-COMMON-0120"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := templateFake(150)
			got, diags := readTemplateLookup(t, f, tc.identifier)
			if diags.HasError() {
				t.Fatalf("Read returned an error: %s", diagText(diags))
			}
			if got.ID.Value != 120 || got.CommonName.Value != "tpl-common-0120" {
				t.Errorf("state = id %d common_name %q, want id 120 common_name %q", got.ID.Value, got.CommonName.Value, "tpl-common-0120")
			}
		})
	}
}

func TestUnitLookupPaging_CertificateAuthorityOnLaterPageIsFound(t *testing.T) {
	for _, identifier := range []string{"Unit-CA-0120", "unit-ca-0120"} {
		t.Run(identifier, func(t *testing.T) {
			f := certificateAuthorityFake(150)
			got, diags := readCALookup(t, f, identifier)
			if diags.HasError() {
				t.Fatalf("Read returned an error: %s", diagText(diags))
			}
			if got.ID.Value != "120" || got.LogicalName.Value != "Unit-CA-0120" {
				t.Errorf("state = id %q logical_name %q, want id %q logical_name %q", got.ID.Value, got.LogicalName.Value, "120", "Unit-CA-0120")
			}
		})
	}
}

func TestUnitLookupPaging_PAMProviderOnLaterPageIsFound(t *testing.T) {
	f := pamProviderFake(150)
	got, diags := readPAMLookup(t, f, "Unit-PAM-0120")
	if diags.HasError() {
		t.Fatalf("Read returned an error: %s", diagText(diags))
	}
	if got.ID.Value != 120 || got.Name.Value != "Unit-PAM-0120" {
		t.Errorf("state = id %d name %q, want id 120 name %q", got.ID.Value, got.Name.Value, "Unit-PAM-0120")
	}
}

// The PAM provider data source has always matched the name exactly; paging
// does not make it case-insensitive.
func TestUnitLookupPaging_PAMProviderNameStaysCaseSensitive(t *testing.T) {
	f := pamProviderFake(150)
	_, diags := readPAMLookup(t, f, "unit-pam-0120")
	if !diags.HasError() || !strings.Contains(diagText(diags), "PAM provider not found") {
		t.Fatalf("Read of a differently-cased name: diagnostics = %q, want %q", diagText(diags), "PAM provider not found")
	}
}

// ---------------------------------------------------------------------------
// How the pages are requested and when the search ends
// ---------------------------------------------------------------------------

// lookupFakes returns, for each data source, the fake, a lookup that reads it,
// and an identifier that no item matches.
func lookupCases() []struct {
	name   string
	fake   func(total int) *pagedListFake
	lookup func(t *testing.T, f *pagedListFake, identifier string) diag.Diagnostics
	hit    string // matches item 120
	miss   string
	// notFound is the summary Read reports when the list is exhausted.
	notFound string
} {
	return []struct {
		name     string
		fake     func(total int) *pagedListFake
		lookup   func(t *testing.T, f *pagedListFake, identifier string) diag.Diagnostics
		hit      string
		miss     string
		notFound string
	}{
		{
			name: "template",
			fake: templateFake,
			lookup: func(t *testing.T, f *pagedListFake, id string) diag.Diagnostics {
				_, d := readTemplateLookup(t, f, id)
				return d
			},
			hit: "tpl-common-0120", miss: "tpl-no-such-template", notFound: "Certificate template not found",
		},
		{
			name: "certificate authority",
			fake: certificateAuthorityFake,
			lookup: func(t *testing.T, f *pagedListFake, id string) diag.Diagnostics {
				_, d := readCALookup(t, f, id)
				return d
			},
			hit: "Unit-CA-0120", miss: "Unit-CA-none", notFound: "Certificate authority not found",
		},
		{
			name: "PAM provider",
			fake: pamProviderFake,
			lookup: func(t *testing.T, f *pagedListFake, id string) diag.Diagnostics {
				_, d := readPAMLookup(t, f, id)
				return d
			},
			hit: "Unit-PAM-0120", miss: "Unit-PAM-none", notFound: "PAM provider not found",
		},
	}
}

// Every page is requested with an explicit 1-based PageReturned and a
// ReturnLimit, and a match on page 2 ends the search there.
func TestUnitLookupPaging_RequestsPagesInOrderAndStopsAtTheMatch(t *testing.T) {
	for _, tc := range lookupCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.fake(250)
			if d := tc.lookup(t, f, tc.hit); d.HasError() {
				t.Fatalf("Read returned an error: %s", diagText(d))
			}
			if f.listRequests() != 2 {
				t.Fatalf("list requests = %d, want 2 (a match on page 2 ends the search)", f.listRequests())
			}
			for i, q := range f.queries {
				if got, want := q.Get("PageReturned"), strconv.Itoa(i+1); got != want {
					t.Errorf("request %d: PageReturned = %q, want %q", i+1, got, want)
				}
				if got := q.Get("ReturnLimit"); got != "100" {
					t.Errorf("request %d: ReturnLimit = %q, want 100", i+1, got)
				}
			}
		})
	}
}

// A page shorter than the page size is the last one: a name that is not in the
// list is reported not found after reading it, with no further request.
func TestUnitLookupPaging_ShortPageEndsTheSearch(t *testing.T) {
	for _, tc := range lookupCases() {
		for _, total := range []struct {
			items    int
			requests int
			why      string
		}{
			{30, 1, "a single short page"},
			{130, 2, "a full page then a short one"},
			{100, 2, "a full page then an empty one"},
		} {
			t.Run(fmt.Sprintf("%s with %d items (%s)", tc.name, total.items, total.why), func(t *testing.T) {
				f := tc.fake(total.items)
				d := tc.lookup(t, f, tc.miss)
				if !d.HasError() || !strings.Contains(diagText(d), tc.notFound) {
					t.Fatalf("Read of a missing name: diagnostics = %q, want %q", diagText(d), tc.notFound)
				}
				if f.listRequests() != total.requests {
					t.Errorf("list requests = %d, want %d", f.listRequests(), total.requests)
				}
			})
		}
	}
}

// The search is bounded: a list that is still full after lookupMaxPages pages
// is an error that says so, not "not found".
func TestUnitLookupPaging_PageBoundIsAnError(t *testing.T) {
	saved := lookupMaxPages
	lookupMaxPages = 3
	t.Cleanup(func() { lookupMaxPages = saved })

	for _, tc := range lookupCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.fake(1000)
			d := tc.lookup(t, f, tc.miss)
			if !d.HasError() {
				t.Fatal("Read of a missing name in a 1000-item list succeeded, want an error")
			}
			text := diagText(d)
			if strings.Contains(text, tc.notFound) {
				t.Errorf("diagnostics = %q: the bound was reported as %q", text, tc.notFound)
			}
			if !strings.Contains(text, "after 3 pages") {
				t.Errorf("diagnostics = %q, want it to say the list was not exhausted after 3 pages", text)
			}
			if f.listRequests() != 3 {
				t.Errorf("list requests = %d, want 3", f.listRequests())
			}
		})
	}
}

// A server that ignores PageReturned sends page 1 again for every page. That
// is an error naming the cause, not "not found", and it ends the search at
// page 2 instead of running to the bound.
func TestUnitLookupPaging_IgnoredPageParameterIsAnError(t *testing.T) {
	for _, tc := range lookupCases() {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.fake(1000)
			f.ignorePaging = true
			d := tc.lookup(t, f, tc.miss)
			if !d.HasError() {
				t.Fatal("Read against a server that ignores PageReturned succeeded, want an error")
			}
			text := diagText(d)
			if strings.Contains(text, tc.notFound) {
				t.Errorf("diagnostics = %q: an ignored page parameter was reported as %q", text, tc.notFound)
			}
			if !strings.Contains(text, "ignoring the PageReturned") {
				t.Errorf("diagnostics = %q, want it to say Command is ignoring the PageReturned parameter", text)
			}
			if f.listRequests() != 2 {
				t.Errorf("list requests = %d, want 2", f.listRequests())
			}
		})
	}
}

// A match on page 1 needs only that page, even from a server that ignores
// paging.
func TestUnitLookupPaging_MatchOnFirstPageNeedsOneRequest(t *testing.T) {
	f := templateFake(1000)
	f.ignorePaging = true
	if _, d := readTemplateLookup(t, f, "tpl-common-0007"); d.HasError() {
		t.Fatalf("Read returned an error: %s", diagText(d))
	}
	if f.listRequests() != 1 {
		t.Errorf("list requests = %d, want 1", f.listRequests())
	}
}

// A failing list request is reported with its status and body, as it was
// before paging.
func TestUnitLookupPaging_ListErrorCarriesTheResponseBody(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"Message":"unit list failure"}`))
	})
	ctx := context.Background()
	schema, d := dataSourceCertificateTemplateType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	ds := dataSourceCertificateTemplate{p: provider{configured: true, sdkClient: newInProcessSDKClient(handler)}}
	_, diags := readLookup(t, schema, ds.Read, "tpl-common-0001")
	text := diagText(diags)
	if !strings.Contains(text, "Error listing certificate templates.") || !strings.Contains(text, "unit list failure") {
		t.Errorf("diagnostics = %q, want the list error and the response body", text)
	}
}
