package keyfactor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The enrollment_fields attributes id, default_value, validation, enrollment, message, depends_on,
// depends_on_value and hint are documented read-only outputs. The SDK model behind the pattern listing (and
// GET-by-id) carries only Name, DataType and Options, so the data source reads the selected pattern's fields
// from the go-client's GET-by-id model, which carries all of them.

const enrollmentPatternListBody = `[
  {"Id": 1, "Name": "Other", "EnrollmentFields": []},
  {"Id": 7, "Name": "Wanted",
   "EnrollmentFields": [{"Name": "Department", "DataType": 1, "Options": ["Sales", "IT"]},
                        {"Name": "Region", "DataType": 2}]}
]`

const enrollmentPatternByIdBody = `{"Id": 7, "Name": "Wanted",
  "EnrollmentFields": [
    {"Id": 11, "Name": "Department", "DefaultValue": "IT", "Validation": "^[A-Za-z]+$", "Enrollment": 2,
     "Message": "letters only", "Options": ["Sales", "IT"], "DependsOn": "Region", "DependsOnValue": "EMEA",
     "DataType": 1, "Hint": "your department"},
    {"Id": 12, "Name": "Region", "DataType": 2}
  ]}`

type enrollmentPatternStub struct {
	mu       sync.Mutex
	requests []string
	byIDBody string
	byIDCode int
}

func (s *enrollmentPatternStub) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/EnrollmentPatterns/7"):
			if s.byIDCode != 0 && s.byIDCode != http.StatusOK {
				w.WriteHeader(s.byIDCode)
				_, _ = w.Write([]byte(`{"Message":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(s.byIDBody))
		case strings.HasSuffix(r.URL.Path, "/EnrollmentPatterns"):
			_, _ = w.Write([]byte(enrollmentPatternListBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *enrollmentPatternStub) count(suffix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if strings.HasSuffix(r, suffix) {
			n++
		}
	}
	return n
}

// readEnrollmentPatternByIdentifier runs the data source's Read for identifier against the stub.
func readEnrollmentPatternByIdentifier(t *testing.T, srv *httptest.Server, identifier string) (*tfsdk.ReadDataSourceResponse, CertificateEnrollmentPattern) {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceEnrollmentPatternType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	cfg := CertificateEnrollmentPattern{
		Identifier:             types.String{Value: identifier},
		TemplateShortName:      types.String{Null: true},
		ID:                     types.Int64{Null: true},
		Name:                   types.String{Null: true},
		Description:            types.String{Null: true},
		TemplateDefault:        types.Bool{Null: true},
		UseADPermissions:       types.Bool{Null: true},
		AllowedEnrollmentTypes: types.Int64{Null: true},
		RestrictCAs:            types.Bool{Null: true},
	}
	config := tfsdk.Config{Schema: schema, Raw: stateWith(t, schema, cfg).Raw}
	ds := dataSourceEnrollmentPattern{p: provider{configured: true, client: newTemplateTestClient(srv), sdkClient: newTemplateUpdateSDKClient(srv)}}
	resp := &tfsdk.ReadDataSourceResponse{State: emptyState(ctx, schema)}
	require.NotPanics(t, func() { ds.Read(ctx, tfsdk.ReadDataSourceRequest{Config: config}, resp) })

	var got CertificateEnrollmentPattern
	if !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &got).HasError())
	}
	return resp, got
}

func TestUnitEnrollmentPatternDataSource_EnrollmentFieldsAreFullyPopulated(t *testing.T) {
	stub := &enrollmentPatternStub{byIDBody: enrollmentPatternByIdBody}

	resp, got := readEnrollmentPatternByIdentifier(t, stub.server(t), "Wanted")

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 7, got.ID.Value)
	require.NotNil(t, got.EnrollmentFields)
	require.Len(t, *got.EnrollmentFields, 2)

	f := (*got.EnrollmentFields)[0]
	assert.EqualValues(t, 11, f.Id.Value, "id")
	assert.False(t, f.Id.Null)
	assert.Equal(t, "Department", f.Name.Value)
	assert.Equal(t, "IT", f.DefaultValue.Value, "default_value")
	assert.Equal(t, "^[A-Za-z]+$", f.Validation.Value, "validation")
	assert.EqualValues(t, 2, f.Enrollment.Value, "enrollment")
	assert.Equal(t, "letters only", f.Message.Value, "message")
	assert.Equal(t, "Region", f.DependsOn.Value, "depends_on")
	assert.Equal(t, "EMEA", f.DependsOnValue.Value, "depends_on_value")
	assert.EqualValues(t, 1, f.DataType.Value, "data_type")
	assert.Equal(t, "your department", f.Hint.Value, "hint")
	assert.Len(t, f.Options.Elems, 2, "options")

	// A field the server returns with only a name and data type has the others null, not zero values.
	g := (*got.EnrollmentFields)[1]
	assert.EqualValues(t, 12, g.Id.Value)
	assert.True(t, g.DefaultValue.Null)
	assert.True(t, g.Validation.Null)
	assert.True(t, g.Enrollment.Null)
	assert.True(t, g.Message.Null)
	assert.True(t, g.DependsOn.Null)
	assert.True(t, g.DependsOnValue.Null)
	assert.True(t, g.Hint.Null)
	assert.True(t, g.Options.Null)

	assert.Equal(t, 1, stub.count("/EnrollmentPatterns/7"), "one GET by id for the selected pattern")
}

// A pattern without enrollment fields needs no extra request: the listing already says there are none.
func TestUnitEnrollmentPatternDataSource_NoFieldsNoExtraGet(t *testing.T) {
	stub := &enrollmentPatternStub{byIDBody: enrollmentPatternByIdBody}

	resp, got := readEnrollmentPatternByIdentifier(t, stub.server(t), "Other")

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.EqualValues(t, 1, got.ID.Value)
	require.NotNil(t, got.EnrollmentFields)
	assert.Empty(t, *got.EnrollmentFields)
	assert.Zero(t, stub.count("/EnrollmentPatterns/1"), "no GET by id when the listing shows no enrollment fields")
	assert.Equal(t, 1, stub.count("/EnrollmentPatterns"), "the listing is requested once")
}

// If the by-id call fails the data source fails: it must not silently report the fields as null.
func TestUnitEnrollmentPatternDataSource_ByIdFailureIsAnError(t *testing.T) {
	stub := &enrollmentPatternStub{byIDCode: http.StatusInternalServerError}

	resp, _ := readEnrollmentPatternByIdentifier(t, stub.server(t), "Wanted")

	require.True(t, resp.Diagnostics.HasError())
	assert.Equal(t, "Error reading enrollment pattern fields from Keyfactor.", resp.Diagnostics.Errors()[0].Summary())
}

func TestUnitEnrollmentFieldsFromClientResponse(t *testing.T) {
	got := enrollmentFieldsFromClientResponse([]api.EnrollmentPatternFieldResponse{
		{Id: 3, Name: "n", DefaultValue: "d", Validation: "v", Enrollment: 1, Message: "m", Options: []string{"a"}, DependsOn: "x", DependsOnValue: "y", DataType: 4, Hint: "h"},
		{Name: "bare"},
	})
	require.Len(t, got, 2)
	assert.EqualValues(t, 3, got[0].Id.Value)
	assert.Equal(t, "h", got[0].Hint.Value)
	assert.True(t, got[1].Id.Null && got[1].DataType.Null && got[1].Hint.Null && got[1].Options.Null)
}
