package keyfactor

// Tests for keyfactor_template_role_binding Read noticing that the role was detached from a template outside
// Terraform (removed from the template's AllowedRequesters, or UseAllowedRequesters switched off). Read used to
// check only that each recorded template still existed, so a detached template stayed in state and the next plan
// showed no change.

import (
	"context"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roleBindingReadResult runs Read for a binding of role "Role" with the given recorded template names against a
// Command that holds templates, and returns the response and the resulting state.
func roleBindingReadResult(t *testing.T, templates []api.GetTemplateResponse, recorded ...string) (*tfsdk.ReadResourceResponse, CertificateTemplateRoleBinding) {
	t.Helper()
	ctx := context.Background()
	srv := templatesServer(t, templates, nil)
	defer srv.Close()

	res := resourceCertificateTemplateRoleBinding{p: provider{client: newTemplateTestClient(srv)}}
	schema, _ := resourceCertificateTemplateRoleBindingType{}.GetSchema(ctx)
	st := stateWith(t, schema, CertificateTemplateRoleBinding{
		ID:            types.String{Value: "abc"},
		RoleName:      types.String{Value: "Role"},
		TemplateNames: stringList(recorded...),
	})
	resp := &tfsdk.ReadResourceResponse{State: st}
	res.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp)
	require.False(t, resp.Diagnostics.HasError(), "unexpected error: %v", resp.Diagnostics)

	var got CertificateTemplateRoleBinding
	require.False(t, resp.State.Get(ctx, &got).HasError())
	return resp, got
}

func warningsMentioning(d diag.Diagnostics, name string) []diag.Diagnostic {
	var out []diag.Diagnostic
	for _, x := range d {
		if x.Severity() == diag.SeverityWarning && strings.Contains(x.Detail(), name) {
			out = append(out, x)
		}
	}
	return out
}

func attachedTemplate(id int, name string, requesters ...string) api.GetTemplateResponse {
	return api.GetTemplateResponse{Id: id, CommonName: name, UseAllowedRequesters: true, AllowedRequesters: requesters}
}

// A template the role was removed from, and one whose AllowedRequesters list is no longer enforced, drop out of
// state with a warning that names them; a template that still carries the role stays.
func TestUnitTemplateRoleBindingRead_DropsTemplatesTheRoleWasDetachedFrom(t *testing.T) {
	resp, got := roleBindingReadResult(t, []api.GetTemplateResponse{
		attachedTemplate(1, "WebServer", "Role"),
		attachedTemplate(2, "Database", "SomeOtherRole"),
		{Id: 3, CommonName: "Workstation", UseAllowedRequesters: false, AllowedRequesters: []string{"Role"}},
	}, "WebServer", "Database", "Workstation")

	assert.Equal(t, []string{"WebServer"}, listStrings(t, got.TemplateNames),
		"templates the role was detached from outside Terraform must leave state so the next plan shows the re-attach")
	assert.Equal(t, "abc", got.ID.Value, "the stored id is kept")

	for _, name := range []string{"Database", "Workstation"} {
		w := warningsMentioning(resp.Diagnostics, name)
		require.Len(t, w, 1, "a warning must name %s: %v", name, resp.Diagnostics)
		assert.NotContains(t, w[0].Detail(), "WebServer", "the warning must not name a template that is still attached")
	}
}

// A template that is gone and a template the role was detached from are different situations and are reported
// as such.
func TestUnitTemplateRoleBindingRead_ReportsDeletedAndDetachedTemplatesSeparately(t *testing.T) {
	resp, got := roleBindingReadResult(t, []api.GetTemplateResponse{
		attachedTemplate(1, "WebServer", "Role"),
		attachedTemplate(2, "Database", "SomeOtherRole"),
	}, "WebServer", "Database", "Gone")

	assert.Equal(t, []string{"WebServer"}, listStrings(t, got.TemplateNames))
	gone := warningsMentioning(resp.Diagnostics, "Gone")
	detached := warningsMentioning(resp.Diagnostics, "Database")
	require.Len(t, gone, 1)
	require.Len(t, detached, 1)
	assert.NotEqual(t, gone[0].Summary(), detached[0].Summary(), "the two causes get their own warning")
	assert.NotContains(t, gone[0].Detail(), "Database")
	assert.NotContains(t, detached[0].Detail(), "Gone")
}

// When the role is no longer attached to any recorded template, the binding stays in state with an empty template
// list, exactly as it does when every recorded template was deleted: the next plan then shows the attachments
// as an in-place update instead of a create, and the id and role name are kept.
func TestUnitTemplateRoleBindingRead_NoTemplateStillAttachedKeepsTheBindingWithAnEmptyList(t *testing.T) {
	resp, got := roleBindingReadResult(t, []api.GetTemplateResponse{
		attachedTemplate(1, "WebServer", "SomeOtherRole"),
		{Id: 2, CommonName: "Database", UseAllowedRequesters: false},
	}, "WebServer", "Database")

	assert.False(t, resp.State.Raw.IsNull(), "the resource is not removed from state")
	assert.Empty(t, got.TemplateNames.Elems)
	assert.False(t, got.TemplateNames.Null, "an empty list, not null: the configuration still lists templates")
	assert.Equal(t, "abc", got.ID.Value)
	assert.Equal(t, "Role", got.RoleName.Value)
	assert.Len(t, warningsMentioning(resp.Diagnostics, "WebServer"), 1)
}

// Command compares role names and template names without regard to case, and so does Read.
func TestUnitTemplateRoleBindingRead_MatchesRoleAndTemplateNamesCaseInsensitively(t *testing.T) {
	resp, got := roleBindingReadResult(t, []api.GetTemplateResponse{
		attachedTemplate(1, "WebServer", "ROLE"),
	}, "webserver")

	assert.Equal(t, []string{"webserver"}, listStrings(t, got.TemplateNames), "a kept name keeps the casing it was configured with")
	assert.Empty(t, resp.Diagnostics)
}

func TestUnitPartitionTemplateNamesByAttachment(t *testing.T) {
	templates := []api.GetTemplateResponse{
		attachedTemplate(1, "WebServer", "Other", "role"),
		attachedTemplate(2, "Database", "Other"),
		{Id: 3, CommonName: "Workstation", UseAllowedRequesters: false, AllowedRequesters: []string{"Role"}},
		{Id: 4, CommonName: "Empty", UseAllowedRequesters: true},
	}
	attached, detached := partitionTemplateNamesByAttachment(templates, "Role", []string{"webserver", "Database", "Workstation", "Empty"})
	assert.Equal(t, []string{"webserver"}, attached)
	assert.Equal(t, []string{"Database", "Workstation", "Empty"}, detached)
}
