package keyfactor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

type roleBindingTestCase struct {
	roleName     string
	templates    []string
	templatesStr string
	resourceName string
}

func TestAccKeyfactorTemplateRoleBindingResource(t *testing.T) {

	t.Skip("TestAcc* tests disabled - legacy SDKv2 harness")
	r := roleBindingTestCase{
		roleName: os.Getenv("KEYFACTOR_TEMPLATE_ROLE_BINDING_ROLE_NAME"),
		templates: []string{
			os.Getenv("KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME1"),
		},
		resourceName: "keyfactor_template_role_binding.terraform_test",
	}
	pStr, _ := json.Marshal(r.templates)
	r.templatesStr = string(pStr)

	// Update to multiple roleBindings test
	r2 := r
	additionalTemplates := []string{
		os.Getenv("KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME2"),
		os.Getenv("KEYFACTOR_TEMPLATE_ROLE_BINDING_TEMPLATE_NAME3"),
	}
	r2.templates = append(r2.templates, additionalTemplates...)
	r2Str, _ := json.Marshal(r2.templates)
	r2.templatesStr = string(r2Str)

	// Update to no roleBindings test
	r3 := r2
	r3.templates = []string{}
	r3Str, _ := json.Marshal(r3.templates)
	r3.templatesStr = string(r3Str)

	// Testing Role
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Create and Read testing
			{
				//ResourceName: "",
				//PreConfig:    nil,
				//Taint:        nil,
				Config: testAccKeyfactorTemplateRoleBindingResourceConfig(r),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(r.resourceName, "id"),
					resource.TestCheckResourceAttrSet(r.resourceName, "role_name"),              // TODO: Check specific value
					resource.TestCheckResourceAttrSet(r.resourceName, "template_short_names.0"), // TODO: Check specific value

				),
				//Destroy:                   false,
				//ExpectNonEmptyPlan:        false,
				//ExpectError:               nil,
				//PlanOnly:                  false,
				//PreventDiskCleanup:        false,
				//PreventPostDestroyRefresh: false,
				//SkipFunc:                  nil,
				//ImportState:               false,
				//ImportStateId:             "",
				//ImportStateIdPrefix:       "",
				//ImportStateIdFunc:         nil,
				//ImportStateCheck:          nil,
				//ImportStateVerify:         false,
				//ImportStateVerifyIgnore:   nil,
				//ProviderFactories:         nil,
				//ProtoV5ProviderFactories:  nil,
				//ProtoV6ProviderFactories:  nil,
				//ExternalProviders:         nil,
			},
			// ImportState testing
			//{
			//	ResourceName:      "scaffolding_example.test",
			//	ImportState:       false,
			//	ImportStateVerify: false,
			//	// This is not normally necessary, but is here because this
			//	// example code does not have an actual upstream service.
			//	// Once the Read method is able to refresh information from
			//	// the upstream service, this can be removed.
			//	ImportStateVerifyIgnore: []string{"configurable_attribute"},
			//},
			// Update and Read testing
			{
				Config: testAccKeyfactorTemplateRoleBindingResourceConfig(r2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(r2.resourceName, "id"),
					resource.TestCheckResourceAttrSet(r2.resourceName, "role_name"),              // TODO: Check specific value
					resource.TestCheckResourceAttrSet(r2.resourceName, "template_short_names.0"), // TODO: Check specific value
					resource.TestCheckResourceAttrSet(r2.resourceName, "template_short_names.1"), // TODO: Check specific value
					resource.TestCheckResourceAttrSet(r2.resourceName, "template_short_names.2"), // TODO: Check specific value
				),
			},
			{
				Config: testAccKeyfactorTemplateRoleBindingResourceConfig(r3),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(r3.resourceName, "id"),
					resource.TestCheckResourceAttrSet(r3.resourceName, "role_name"), // TODO: Check specific value
					resource.TestCheckResourceAttrSet(r3.resourceName, "template_short_names.#"),
				),
			},
			// Delete testing automatically occurs in TestCase
		},
	})
}

func testAccKeyfactorTemplateRoleBindingResourceConfig(t roleBindingTestCase) string {
	output := fmt.Sprintf(`
resource "keyfactor_template_role_binding" "terraform_test" {
  role_name            = "%s"
  template_short_names = %s
}
`, t.roleName, t.templatesStr)
	return output
}

// testAccKeyfactorTemplateRoleBindingImportConfig returns HCL that declares
// the binding with no templates : used as the Config for import-only test steps
// where the actual template list is discovered by ImportState at runtime.
func testAccKeyfactorTemplateRoleBindingImportConfig(roleName string) string {
	return fmt.Sprintf(`
resource "keyfactor_template_role_binding" "import_test" {
  role_name            = %q
  template_short_names = []
}
`, roleName)
}

// ---------------------------------------------------------------------------
// Unit tests (VCR cassettes)
// ---------------------------------------------------------------------------

// TestUnitKeyfactorTemplateRoleBindingResource exercises the template role
// binding resource against a cassette recorded before the TemplatePolicy bug was fixed:
// the vendored keyfactor-go-client's UpdateTemplateArg had no TemplatePolicy
// field, so Command v25+ rejected the update with "'Policies' cannot be
// empty", and this cassette captures that exact recorded server response.
// VCR here matches on method/path/query only (never request body), so this
// cassette keeps replaying the same recorded error regardless of what the
// provider actually sends on the wire -- it cannot demonstrate that the bug is
// fixed, only preserve historical evidence of the original bug.
//
// The actual fix (UpdateTemplateArg.TemplatePolicy now exists upstream, see
// the go.mod replace directive, and addAllowedRequesterToTemplate /
// removeRoleFromTemplate now carry the fetched template's TemplatePolicy
// through unchanged) is regression-tested at the wire level by
// TestUnitAddAllowedRequesterToTemplatePreservesTemplatePolicy and
// TestUnitRemoveRoleFromTemplatePreservesTemplatePolicy instead, since
// re-recording this cassette against a fixed lab would require a mutating
// PUT against a live Command instance.
func TestUnitKeyfactorTemplateRoleBindingResource(t *testing.T) {
	cassetteName := "template_role_binding_resource"
	cassettePath := filepath.Join("testdata", "cassettes", cassetteName)

	var roleName, templateName string
	if os.Getenv("RECORD_CASSETTES") == "1" {
		client := testAccIntegrationPreCheck(t)
		enrollmentPattern := discoverEnrollmentPattern(t, client)
		if enrollmentPattern == "" {
			t.Skip("Template role binding requires enrollment patterns (Command v25+)")
		}
		templateName = discoverEnrollmentPatternTemplate(t, client, enrollmentPattern)
		if templateName == "" {
			templateName = discoverTemplate(t, client)
		}
		roleName = fmt.Sprintf("tf-unit-binding-%d", time.Now().UnixNano())
		writeRoleBindingTestParams(cassettePath, roleBindingTestParams{RoleName: roleName, TemplateName: templateName})
	} else {
		params := readRoleBindingTestParams(cassettePath)
		if params.RoleName == "" {
			t.Skip("No template role binding cassette recorded. Run with RECORD_CASSETTES=1 against a v25+ lab.")
		}
		roleName = params.RoleName
		templateName = params.TemplateName
	}

	factories, cleanup := newVCRProviderFactories(t, cassetteName)
	defer cleanup()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "keyfactor_role" "unit_binding_test" {
  name        = %q
  description = "Unit test role for binding"
  permissions = []
}

resource "keyfactor_template_role_binding" "unit_test" {
  role_name            = keyfactor_role.unit_binding_test.name
  template_short_names = [%q]
}
`, roleName, templateName),
				ExpectError: regexp.MustCompile(`(?i)Policies.*cannot be empty|Error updating template`),
			},
		},
	})
}

// TestUnitKeyfactorTemplateRoleBindingResource_Import tests ImportState for the
// template role binding resource using VCR cassettes. The cassette captures two
// GetTemplates calls (one inside findTemplateRoleAttachments and one for the
// name→ID mapping). Import ID is the role name.
//
// To record cassettes:
//
//	RECORD_CASSETTES=1 make testunit-record-one TEST_NAME=TestUnitKeyfactorTemplateRoleBindingResource_Import
func TestUnitKeyfactorTemplateRoleBindingResource_Import(t *testing.T) {
	cassetteName := "template_role_binding_resource_import"
	cassettePath := filepath.Join("testdata", "cassettes", cassetteName)

	var roleName string
	if os.Getenv("RECORD_CASSETTES") == "1" {
		client := testAccIntegrationPreCheck(t)
		var templateName string
		roleName, templateName = discoverRoleBinding(t, client)
		writeRoleBindingTestParams(cassettePath, roleBindingTestParams{RoleName: roleName, TemplateName: templateName})
	} else {
		params := readRoleBindingTestParams(cassettePath)
		if params.RoleName == "" {
			t.Skip("No template role binding import cassette recorded. Run with RECORD_CASSETTES=1 against a lab with existing role bindings.")
		}
		roleName = params.RoleName
	}

	factories, cleanup := newVCRProviderFactories(t, cassetteName)
	defer cleanup()

	resourceName := "keyfactor_template_role_binding.import_test"

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy:             nil,
		Steps: []resource.TestStep{
			{
				Config:            testAccKeyfactorTemplateRoleBindingImportConfig(roleName),
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateId:     roleName,
				ImportStateVerify: false,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(resourceName, "id"),
					resource.TestCheckResourceAttr(resourceName, "role_name", roleName),
				),
			},
		},
	})
}

// ---------------------------------------------------------------------------
// Integration tests (auto-discovery)
// ---------------------------------------------------------------------------

func TestIntKeyfactorTemplateRoleBindingResource(t *testing.T) {
	client := testAccIntegrationPreCheck(t)

	// Template must be associated with an enrollment pattern for binding to work.
	// If no enrollment patterns are available, skip this test.
	enrollmentPattern := discoverEnrollmentPattern(t, client)
	if enrollmentPattern == "" {
		t.Skip("Template role binding requires templates with enrollment patterns (Command v25+)")
	}

	// Use the template from the enrollment pattern : it's guaranteed to be linked
	templateName := discoverEnrollmentPatternTemplate(t, client, enrollmentPattern)
	if templateName == "" {
		templateName = discoverTemplate(t, client)
	}
	roleName := fmt.Sprintf("tf-int-test-binding-%d", time.Now().UnixNano())
	bindingPath := "keyfactor_template_role_binding.int_test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// This step used to expect an error ("'Policies' cannot be empty"): the
				// binding's PUT /Templates did not carry the template's TemplatePolicy
				// through, so Command v25+ rejected it for a template linked to an
				// enrollment pattern (#190). 4f1efa7 fixed that, so the apply now
				// succeeds and the step asserts the binding instead.
				Config: fmt.Sprintf(`
resource "keyfactor_role" "int_binding_test" {
	name        = "%s"
	description = "Integration test role for binding"
	permissions = []
}

resource "keyfactor_template_role_binding" "int_test" {
	role_name            = keyfactor_role.int_binding_test.name
	template_short_names = ["%s"]
}
`, roleName, templateName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(bindingPath, "id"),
					resource.TestCheckResourceAttr(bindingPath, "role_name", roleName),
					resource.TestCheckResourceAttr(bindingPath, "template_short_names.#", "1"),
					resource.TestCheckResourceAttr(bindingPath, "template_short_names.0", templateName),
					// The role is really in the template's allowed requesters in Command, and
					// is enforced there (UseAllowedRequesters).
					testAccCheckTemplateAllowedRequesterHasRole(client, templateName, roleName),
				),
			},
		},
	})
}

// testAccCheckTemplateAllowedRequesterHasRole reads the template back from Command, with the same
// client calls and role-name comparison the provider uses (GetTemplate, allowedRequestersContainRole,
// findTemplateRoleAttachments, which ImportState relies on), and fails unless roleName is one of the
// template's allowed requesters, the list is enforced, and the role is discoverable as attached to
// that template.
func testAccCheckTemplateAllowedRequesterHasRole(client *api.Client, templateName, roleName string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		templates, err := client.GetTemplates()
		if err != nil {
			return fmt.Errorf("listing templates: %w", err)
		}
		listed := findTemplateByName(templates, templateName)
		if listed == nil {
			return fmt.Errorf("template %q not found in Command", templateName)
		}
		template, err := client.GetTemplate(listed.Id)
		if err != nil {
			return fmt.Errorf("reading template %q (ID %d): %w", templateName, listed.Id, err)
		}
		if !allowedRequestersContainRole(template.AllowedRequesters, roleName) {
			return fmt.Errorf("role %q is not in template %q's allowed requesters %v", roleName, templateName, template.AllowedRequesters)
		}
		if !template.UseAllowedRequesters {
			return fmt.Errorf("role %q is listed in template %q's allowed requesters but UseAllowedRequesters is false, so it grants nothing", roleName, templateName)
		}
		diags, attachedIDs := findTemplateRoleAttachments(context.Background(), client, roleName)
		if diags.HasError() {
			return fmt.Errorf("finding the templates role %q is attached to: %v", roleName, diags)
		}
		for _, id := range attachedIDs {
			if id == template.Id {
				return nil
			}
		}
		return fmt.Errorf("role %q is not discoverable as attached to template %q (ID %d); attached template IDs: %v", roleName, templateName, template.Id, attachedIDs)
	}
}

// TestIntKeyfactorTemplateRoleBindingResource_Import discovers an existing
// template role binding in the lab and imports it by role name. Verifies that
// ImportState correctly discovers and populates template_short_names.
//
// This test is read-only and does not require Create to work : it uses
// pre-existing role bindings already in the lab.
func TestIntKeyfactorTemplateRoleBindingResource_Import(t *testing.T) {
	client := testAccIntegrationPreCheck(t)
	roleName, _ := discoverRoleBinding(t, client)

	resourceName := "keyfactor_template_role_binding.import_test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             nil,
		Steps: []resource.TestStep{
			{
				Config:            testAccKeyfactorTemplateRoleBindingImportConfig(roleName),
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateId:     roleName,
				ImportStateVerify: false,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(resourceName, "id"),
					resource.TestCheckResourceAttr(resourceName, "role_name", roleName),
					resource.TestCheckResourceAttrSet(resourceName, "template_short_names.#"),
				),
			},
		},
	})
}
