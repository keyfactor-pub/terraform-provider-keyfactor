package keyfactor

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/acctest"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// ---------------------------------------------------------------------------
// Integration tests
// ---------------------------------------------------------------------------

// TestIntKeyfactorEnrollmentPatternResource_Import verifies that an enrollment
// pattern can be imported by display name as well as by numeric ID.
// Enrollment patterns require Command v25+; the test skips on older labs.
//
// Step 1 creates the pattern via Terraform along with a role binding (some
//
//	Command deployments require at least one role to be associated).
//
// Step 2 imports it by name (the new name-based path) and verifies the
//
//	resulting state matches a subsequent Read.
//
// Step 3 imports it by numeric ID (the pre-existing path) to confirm that
//
//	path is still unbroken after the change.
func TestIntKeyfactorEnrollmentPatternResource_Import(t *testing.T) {
	client := testAccIntegrationPreCheck(t)

	// Confirm v25+ by checking that the enrollment patterns API is reachable.
	if _, err := client.GetEnrollmentPatterns(); err != nil {
		t.Skipf("Enrollment patterns API not available (requires Command v25+): %s", err)
	}

	templateID := discoverTemplateID(t, client)
	patternName := acctest.RandomWithPrefix("tf-int-ep-imp")
	roleName := acctest.RandomWithPrefix("tf-int-ep-imp-role")
	resourcePath := "keyfactor_enrollment_pattern.import_test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Step 1: Create the enrollment pattern via Terraform (with a role).
			{
				Config: testAccEnrollmentPatternResourceConfig(patternName, roleName, templateID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet(resourcePath, "id"),
					resource.TestCheckResourceAttr(resourcePath, "name", patternName),
					resource.TestCheckResourceAttr(resourcePath, "template_id", fmt.Sprintf("%d", templateID)),
				),
			},
			// Step 2: Import by name — exercises the new name-based import path.
			{
				ResourceName:      resourcePath,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(state *terraform.State) (string, error) {
					return patternName, nil
				},
			},
			// Step 3: Import by numeric ID — confirms the pre-existing path is unbroken.
			{
				ResourceName:      resourcePath,
				ImportState:       true,
				ImportStateVerify: true,
				// No ImportStateIdFunc: the test framework uses the resource's
				// "id" attribute from state (the numeric server-assigned ID).
			},
		},
	})
}

// testAccEnrollmentPatternResourceConfig returns a minimal HCL configuration
// for a keyfactor_enrollment_pattern resource, a
// keyfactor_enrollment_pattern_role_binding for it, and the roles they need.
//
// Command rejects an enrollment pattern that has no associated role (400
// 0xA011000F, "Enrollment Pattern needs to have at least one associated role"),
// and the binding cannot add one before the pattern exists, so the pattern is
// created with a bootstrap role that the binding does not touch.
// lifecycle.ignore_changes hands role membership to the binding resource after
// that first apply, as terraform/enrollment_pattern_demo does. The pattern
// references the bootstrap role, so on destroy Terraform deletes the binding,
// then the pattern, then the roles: the pattern is never left without a role.
func testAccEnrollmentPatternResourceConfig(patternName, roleName string, templateID int) string {
	return fmt.Sprintf(`
data "keyfactor_permission_set" "ep_import_global" {
  name = "Global"
}

resource "keyfactor_oauth_security_role" "ep_import_bootstrap_role" {
  name              = "%[1]s-boot"
  description       = "Created by terraform-provider integration test (bootstrap)"
  permission_set_id = data.keyfactor_permission_set.ep_import_global.id
  permissions       = ["/metadata/types/read/"]
}

resource "keyfactor_oauth_security_role" "ep_import_test_role" {
  name              = %[1]q
  description       = "Created by terraform-provider integration test"
  permission_set_id = data.keyfactor_permission_set.ep_import_global.id
  permissions       = ["/metadata/types/read/"]
}

resource "keyfactor_enrollment_pattern" "import_test" {
  name                  = %[2]q
  template_id           = %[3]d
  associated_role_names = [keyfactor_oauth_security_role.ep_import_bootstrap_role.name]

  lifecycle {
    ignore_changes = [associated_role_names]
  }
}

resource "keyfactor_enrollment_pattern_role_binding" "import_test_binding" {
  enrollment_pattern_name = keyfactor_enrollment_pattern.import_test.name
  role_name               = keyfactor_oauth_security_role.ep_import_test_role.name
}
`, roleName, patternName, templateID)
}
