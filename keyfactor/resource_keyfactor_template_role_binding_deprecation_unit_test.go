package keyfactor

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

// Command v25.5 deprecates AllowedRequesters on PUT /Templates: it only affects the template's
// default enrollment pattern. keyfactor_template_role_binding still works by writing that field, so
// its Create/Update/Delete warn the practitioner and point at the per-pattern resources.

const templatesPutDocURL = "https://software.keyfactor.com/Core-OnPrem/v25.5/Content/WebAPI/KeyfactorAPI/TemplatesPUT.htm"

// allowedRequestersWarnings returns the AllowedRequesters deprecation warnings in diags (matched by
// summary), so a test can assert on them without depending on any other warning in the response.
func allowedRequestersWarnings(diags diag.Diagnostics) []diag.Diagnostic {
	var out []diag.Diagnostic
	for _, d := range diags {
		if d.Summary() == "AllowedRequesters is deprecated on Command v25+" {
			out = append(out, d)
		}
	}
	return out
}

func requireOneAllowedRequestersWarning(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	require.False(t, diags.HasError(), "unexpected error: %v", diags)
	warnings := allowedRequestersWarnings(diags)
	require.Len(t, warnings, 1, "exactly one deprecation warning expected, got diagnostics: %v", diags)
	assert.Equal(t, diag.SeverityWarning, warnings[0].Severity(), "the deprecation notice must be a warning, never an error")
}

func TestUnitAddAllowedRequestersDeprecationWarning_Content(t *testing.T) {
	var diags diag.Diagnostics
	addAllowedRequestersDeprecationWarning(&diags)

	require.Len(t, diags, 1)
	assert.False(t, diags.HasError(), "a deprecation notice must not fail the apply")
	assert.Equal(t, diag.SeverityWarning, diags[0].Severity())
	detail := diags[0].Detail()
	assert.Contains(t, detail, "AllowedRequesters")
	assert.Contains(t, detail, "keyfactor_enrollment_pattern", "must point at the per-pattern resource")
	assert.Contains(t, detail, "keyfactor_enrollment_pattern_role_binding", "must point at the per-pattern role binding resource")
	assert.Contains(t, detail, templatesPutDocURL, "must link the Command PUT /Templates documentation")
}

// The resources named in the notice must exist in this provider, otherwise the notice points the
// practitioner at something that is not there.
func TestUnitAllowedRequestersDeprecationWarning_NamesRegisteredResources(t *testing.T) {
	resources, diags := (&provider{}).GetResources(context.Background())
	require.False(t, diags.HasError(), "%v", diags)
	for _, name := range []string{"keyfactor_enrollment_pattern", "keyfactor_enrollment_pattern_role_binding"} {
		assert.Contains(t, resources, name)
		assert.Contains(t, allowedRequestersDeprecationDetail, name)
	}
}

func TestUnitRoleBindingCreate_EmitsAllowedRequestersDeprecationWarning(t *testing.T) {
	ctx := context.Background()
	_, srv := newStatefulTemplatesServer(t,
		api.GetTemplateResponse{Id: 4, CommonName: "A", UseAllowedRequesters: true, AllowedRequesters: []string{"Other"}},
	)
	schema := roleBindingSchema(t)
	plan := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Unknown: true}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("A"),
	}).Raw}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	roleBindingResource(srv).Create(ctx, tfsdk.CreateResourceRequest{Plan: plan}, resp)

	requireOneAllowedRequestersWarning(t, resp.Diagnostics)
}

func TestUnitRoleBindingUpdate_EmitsAllowedRequestersDeprecationWarning(t *testing.T) {
	ctx := context.Background()
	_, srv := newStatefulTemplatesServer(t,
		api.GetTemplateResponse{Id: 4, CommonName: "A", UseAllowedRequesters: true, AllowedRequesters: []string{"Role"}},
		api.GetTemplateResponse{Id: 5, CommonName: "B", UseAllowedRequesters: true, AllowedRequesters: []string{"Other"}},
	)
	schema := roleBindingSchema(t)
	state := stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Value: "abc"}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("A"),
	})
	plan := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Value: "abc"}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("A", "B"),
	}).Raw}
	resp := &tfsdk.UpdateResourceResponse{State: state}
	roleBindingResource(srv).Update(ctx, tfsdk.UpdateResourceRequest{State: state, Plan: plan}, resp)

	requireOneAllowedRequestersWarning(t, resp.Diagnostics)
}

func TestUnitRoleBindingDelete_EmitsAllowedRequestersDeprecationWarning(t *testing.T) {
	ctx := context.Background()
	_, srv := newStatefulTemplatesServer(t,
		api.GetTemplateResponse{Id: 4, CommonName: "A", UseAllowedRequesters: true, AllowedRequesters: []string{"Role", "Other"}},
	)
	schema := roleBindingSchema(t)
	state := stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Value: "abc"}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("A"),
	})
	resp := &tfsdk.DeleteResourceResponse{State: state}
	roleBindingResource(srv).Delete(ctx, tfsdk.DeleteResourceRequest{State: state}, resp)

	requireOneAllowedRequestersWarning(t, resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "the binding is removed from state")
}

// The notice is for people who use the deprecated mechanism. It must not appear when the operation
// fails (the error is the message), nor on a plain refresh or import, which a practitioner sees on
// every plan.
func TestUnitRoleBindingCreate_NoDeprecationWarningWhenTemplateIsMissing(t *testing.T) {
	ctx := context.Background()
	_, srv := newStatefulTemplatesServer(t,
		api.GetTemplateResponse{Id: 4, CommonName: "A", UseAllowedRequesters: true, AllowedRequesters: []string{"Other"}},
	)
	schema := roleBindingSchema(t)
	plan := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Unknown: true}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("DoesNotExist"),
	}).Raw}
	resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
	roleBindingResource(srv).Create(ctx, tfsdk.CreateResourceRequest{Plan: plan}, resp)

	require.True(t, resp.Diagnostics.HasError(), "a binding to a template Command does not have must fail")
	assert.Empty(t, allowedRequestersWarnings(resp.Diagnostics))
}

func TestUnitRoleBindingReadAndImport_NoDeprecationWarning(t *testing.T) {
	ctx := context.Background()
	_, srv := newStatefulTemplatesServer(t,
		api.GetTemplateResponse{Id: 4, CommonName: "A", UseAllowedRequesters: true, AllowedRequesters: []string{"Role"}},
	)
	schema := roleBindingSchema(t)
	res := roleBindingResource(srv)

	state := stateWith(t, schema, CertificateTemplateRoleBinding{
		ID: types.String{Value: "abc"}, RoleName: types.String{Value: "Role"}, TemplateNames: stringList("A"),
	})
	read := &tfsdk.ReadResourceResponse{State: state}
	res.Read(ctx, tfsdk.ReadResourceRequest{State: state}, read)
	require.False(t, read.Diagnostics.HasError(), "%v", read.Diagnostics)
	assert.Empty(t, allowedRequestersWarnings(read.Diagnostics), "Read runs on every plan and must stay quiet")

	imported := &tfsdk.ImportResourceStateResponse{State: emptyState(ctx, schema)}
	res.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "Role"}, imported)
	require.False(t, imported.Diagnostics.HasError(), "%v", imported.Diagnostics)
	assert.Empty(t, allowedRequestersWarnings(imported.Diagnostics))
}

// The schema text is what practitioners read in the registry docs: every place that exposes the
// deprecated fields names the replacement resources and links the Command documentation.
func TestUnitAllowedRequestersSchemaDescriptions_NameReplacementAndLinkDocs(t *testing.T) {
	ctx := context.Background()

	bindingSchema, d := resourceCertificateTemplateRoleBindingType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	templateResource, d := resourceCertificateTemplateType{}.GetSchema(ctx)
	require.False(t, d.HasError())
	templateDataSource, d := dataSourceCertificateTemplateType{}.GetSchema(ctx)
	require.False(t, d.HasError())

	texts := map[string]string{
		"keyfactor_template_role_binding Description":         bindingSchema.Description,
		"keyfactor_template_role_binding MarkdownDescription": bindingSchema.MarkdownDescription,
	}
	for name, schema := range map[string]tfsdk.Schema{
		"keyfactor_certificate_template resource":    templateResource,
		"keyfactor_certificate_template data source": templateDataSource,
	} {
		for _, attr := range []string{"use_allowed_requesters", "allowed_requesters"} {
			require.Contains(t, schema.Attributes, attr, name)
			texts[name+" "+attr] = schema.Attributes[attr].Description
		}
	}

	for where, text := range texts {
		assert.Contains(t, strings.ToLower(text), "deprecated", where)
		assert.Contains(t, text, "default enrollment pattern", where)
		assert.Contains(t, text, templatesPutDocURL, where)
	}
	// use_allowed_requesters has no per-pattern mapping to name; the roles do.
	for where, text := range texts {
		if where == "keyfactor_certificate_template resource use_allowed_requesters" ||
			where == "keyfactor_certificate_template data source use_allowed_requesters" {
			continue
		}
		assert.Contains(t, text, "keyfactor_enrollment_pattern", where)
	}
}
