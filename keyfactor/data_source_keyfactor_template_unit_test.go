package keyfactor

import (
	"context"
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
)

// walkAttributes calls visit for every attribute in attrs and, recursively,
// for every attribute nested beneath it, passing the dotted attribute path.
func walkAttributes(prefix string, attrs map[string]tfsdk.Attribute, visit func(path string, a tfsdk.Attribute)) {
	for name, a := range attrs {
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		visit(path, a)
		if a.Attributes != nil {
			walkAttributes(path, a.Attributes.GetAttributes(), visit)
		}
	}
}

// TestUnitCertificateTemplateDataSource_TemplatePolicyIsComputedOnly guards
// the data source's template_policy attribute and every attribute nested
// beneath it. The data source never reads a configured value for it, so it
// must be an output only: Computed, never Optional or Required. The nested
// schema is built from the certificate template resource's, whose leaves are
// Optional+Computed, and the generated registry docs list a nested attribute
// under "Optional:" whenever the schema says so (docs review finding
// template_policy#AT-3).
func TestUnitCertificateTemplateDataSource_TemplatePolicyIsComputedOnly(t *testing.T) {
	ctx := context.Background()

	schema, diags := dataSourceCertificateTemplateType{}.GetSchema(ctx)
	if diags.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", diags)
	}

	policy, ok := schema.Attributes["template_policy"]
	if !ok {
		t.Fatal("data source schema has no template_policy attribute")
	}
	if policy.Attributes == nil {
		t.Fatal("template_policy is not a nested attribute")
	}

	var visited []string
	check := func(path string, a tfsdk.Attribute) {
		visited = append(visited, path)
		if a.Optional {
			t.Errorf("%s is Optional; a data source output must not be configurable", path)
		}
		if a.Required {
			t.Errorf("%s is Required; a data source output must not be configurable", path)
		}
		if !a.Computed {
			t.Errorf("%s is not Computed; a data source output must be Computed", path)
		}
		if len(a.PlanModifiers) != 0 {
			t.Errorf("%s has %d plan modifier(s); plan modifiers do not apply to a data source", path, len(a.PlanModifiers))
		}
	}
	check("template_policy", policy)
	walkAttributes("template_policy", policy.Attributes.GetAttributes(), check)

	// Guard against the walk passing vacuously: these leaves are the ones the
	// docs review saw rendered under "Optional:", at every nesting depth.
	sort.Strings(visited)
	for _, want := range []string{
		"template_policy",
		"template_policy.allow_key_reuse",
		"template_policy.allow_wildcards",
		"template_policy.rfc_enforcement",
		"template_policy.certificate_owner_role",
		"template_policy.default_certificate_owner_role_id",
		"template_policy.default_certificate_owner_role_name",
		"template_policy.key_info",
		"template_policy.key_info.rsa",
		"template_policy.key_info.rsa.bit_lengths",
		"template_policy.key_info.ecdsa.curves",
		"template_policy.key_info.ed25519.bit_lengths",
		"template_policy.key_info.ed448.curves",
	} {
		i := sort.SearchStrings(visited, want)
		if i == len(visited) || visited[i] != want {
			t.Errorf("walk did not visit %s; visited %v", want, visited)
		}
	}
}

// TestUnitCertificateTemplateDataSource_SharedPolicySchemaStaysWritable proves
// that converting the data source's template_policy to output-only does not
// leak back into the certificate template resource, which shares the nested
// schema and must keep accepting configuration for it.
func TestUnitCertificateTemplateDataSource_SharedPolicySchemaStaysWritable(t *testing.T) {
	ctx := context.Background()

	if _, diags := (dataSourceCertificateTemplateType{}).GetSchema(ctx); diags.HasError() {
		t.Fatalf("data source GetSchema returned diagnostics: %+v", diags)
	}

	resSchema, diags := resourceCertificateTemplateType{}.GetSchema(ctx)
	if diags.HasError() {
		t.Fatalf("resource GetSchema returned diagnostics: %+v", diags)
	}
	policy := resSchema.Attributes["template_policy"]
	if !policy.Optional || !policy.Computed {
		t.Errorf("resource template_policy must stay Optional+Computed, got Optional=%v Computed=%v", policy.Optional, policy.Computed)
	}

	nested := policy.Attributes.GetAttributes()
	for _, name := range []string{"allow_key_reuse", "allow_wildcards", "rfc_enforcement", "certificate_owner_role", "default_certificate_owner_role_id", "key_info"} {
		a := nested[name]
		if !a.Optional || !a.Computed {
			t.Errorf("resource template_policy.%s must stay Optional+Computed, got Optional=%v Computed=%v", name, a.Optional, a.Computed)
		}
		if len(a.PlanModifiers) == 0 {
			t.Errorf("resource template_policy.%s lost its plan modifiers", name)
		}
	}
	rsa := nested["key_info"].Attributes.GetAttributes()["rsa"].Attributes.GetAttributes()["bit_lengths"]
	if !rsa.Optional || !rsa.Computed || len(rsa.PlanModifiers) == 0 {
		t.Errorf("resource template_policy.key_info.rsa.bit_lengths must stay Optional+Computed with plan modifiers, got Optional=%v Computed=%v modifiers=%d", rsa.Optional, rsa.Computed, len(rsa.PlanModifiers))
	}
}

// TestUnitCertificateTemplateDataSource_OnlyIdentifierIsConfigurable is a
// whole-schema guard: apart from the lookup key `identifier`, every attribute
// of the template data source, at every depth, is an output.
func TestUnitCertificateTemplateDataSource_OnlyIdentifierIsConfigurable(t *testing.T) {
	ctx := context.Background()

	schema, diags := dataSourceCertificateTemplateType{}.GetSchema(ctx)
	if diags.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", diags)
	}

	id := schema.Attributes["identifier"]
	if !id.Required || id.Computed {
		t.Errorf("identifier must be Required and not Computed, got Required=%v Computed=%v", id.Required, id.Computed)
	}

	walkAttributes("", schema.Attributes, func(path string, a tfsdk.Attribute) {
		if path == "identifier" {
			return
		}
		if a.Optional || a.Required || !a.Computed {
			t.Errorf("%s must be Computed only, got Required=%v Optional=%v Computed=%v", path, a.Required, a.Optional, a.Computed)
		}
	})
}
