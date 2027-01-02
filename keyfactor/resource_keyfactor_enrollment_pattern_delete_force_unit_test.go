package keyfactor

// Regression tests for keyfactor_enrollment_pattern Delete and Command's "force" option.
//
// DELETE /EnrollmentPatterns/{id} is refused with HTTP 400 (0xA0110045, "enrollment pattern is associated with
// certificates") for any pattern a certificate was ever enrolled through, so `terraform destroy` could not
// remove such a pattern. The endpoint takes `force=true` to delete it anyway ("Forces deletion of the
// enrollment pattern even if associated with certificates"; the SDK's Force(bool) on the delete request).
// Delete now always sends it: the user decided that destroying the resource removes the pattern.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deleteRequest is one request the fake Command received.
type deleteRequest struct {
	method, path string
	query        map[string][]string
}

// deletePatternAgainst runs the resource's Delete for pattern 42 against a fake Command that answers every
// request with status and body, and returns the response and the requests the fake received.
func deletePatternAgainst(t *testing.T, status int, body string) (*tfsdk.DeleteResourceResponse, []deleteRequest) {
	t.Helper()
	ctx := context.Background()

	var mu sync.Mutex
	var seen []deleteRequest
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, deleteRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query()})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	schema := enrollmentPatternSchemaForTest(t, ctx)
	state := blankEnrollmentPatternState()
	state.ID = types.Int64{Value: 42}
	state.Name = types.String{Value: "Pattern_TF"}
	st := tfsdk.State{Schema: schema}
	require.False(t, st.Set(ctx, &state).HasError())

	r := resourceEnrollmentPattern{p: provider{configured: true, sdkClient: newTemplateUpdateSDKClient(server)}}
	resp := &tfsdk.DeleteResourceResponse{State: st}
	require.NotPanics(t, func() { r.Delete(ctx, tfsdk.DeleteResourceRequest{State: st}, resp) })

	mu.Lock()
	defer mu.Unlock()
	return resp, append([]deleteRequest(nil), seen...)
}

func TestUnitEnrollmentPatternDelete_SendsForceTrue(t *testing.T) {
	resp, seen := deletePatternAgainst(t, http.StatusNoContent, "")

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Len(t, seen, 1, "one request, no retry")
	assert.Equal(t, http.MethodDelete, seen[0].method)
	assert.True(t, strings.HasSuffix(seen[0].path, "/EnrollmentPatterns/42"), "path %q", seen[0].path)
	assert.Equal(t, []string{"true"}, seen[0].query["force"], "force=true is what lets Command delete a pattern certificates were enrolled through")
}

// What Delete did before still holds: a pattern that is already gone is not an error, and any other failure is
// reported with the status text and the body Command sent.
func TestUnitEnrollmentPatternDelete_AlreadyDeletedIsNotAnError(t *testing.T) {
	resp, seen := deletePatternAgainst(t, http.StatusNotFound, `{"Message":"not found"}`)

	assert.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Len(t, seen, 1)
}

func TestUnitEnrollmentPatternDelete_OtherFailuresAreReported(t *testing.T) {
	resp, seen := deletePatternAgainst(t, http.StatusBadRequest, `{"Message":"cannot delete the default enrollment pattern of the template","ErrorCode":"0xA0110099"}`)

	require.True(t, resp.Diagnostics.HasError())
	assert.Len(t, seen, 1)
	errs := resp.Diagnostics.Errors()
	assert.Equal(t, "Error deleting enrollment pattern.", errs[0].Summary())
	assert.Contains(t, errs[0].Detail(), "cannot delete the default enrollment pattern of the template", "Command's message reaches the user")
}

// Destroying a pattern removes it even when certificates still reference it, so the documentation says so and
// says what Command does to those certificates (the Enrollment Pattern Operations documentation: they are
// updated to remove the association) rather than leaving it to be discovered at destroy time.
func TestUnitEnrollmentPatternResource_DescriptionSaysDestroyForceDeletes(t *testing.T) {
	schema := enrollmentPatternSchemaForTest(t, context.Background())

	text := schema.MarkdownDescription
	assert.Contains(t, text, "**Destroy:**")
	assert.Contains(t, text, "force")
	assert.Contains(t, text, "even if certificates still reference it")
	assert.Contains(t, text, "remove the association")
	assert.Contains(t, text, "default enrollment pattern", "the restriction Command keeps for a template's default pattern")
}
