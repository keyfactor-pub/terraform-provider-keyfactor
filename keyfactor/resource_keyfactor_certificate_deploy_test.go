package keyfactor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
)

// ---------------------------------------------------------------------------
// Unit tests (VCR cassettes)
// ---------------------------------------------------------------------------

func TestUnitKeyfactorCertificateDeployResource(t *testing.T) {
	cassetteName := "certificate_deploy_resource"
	cassettePath := filepath.Join("testdata", "cassettes", cassetteName)

	var params deployTestParams
	if os.Getenv("RECORD_CASSETTES") == "1" {
		client := testAccIntegrationPreCheck(t)
		agentID, clientMachine := discoverDeployAgent(t, client)
		storeType := discoverDeployStoreTypeForAgent(t, client, agentID)

		var storePath string
		if strings.HasPrefix(strings.ToLower(storeType), "k8s") {
			if !k8sCredentialsAvailable() {
				t.Skip("Skipping K8S deploy test: set KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD, or KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 for a lab with in-cluster pod identity")
			}
			storePath = fmt.Sprintf("default/tf-unit-deploy-%d", time.Now().UnixNano())
		} else {
			storePath = fmt.Sprintf("/tf-unit-deploy-%d", time.Now().UnixNano())
		}

		ca := discoverCA(t, client)
		enrollmentPattern := discoverEnrollmentPattern(t, client)
		var templateName string
		if enrollmentPattern == "" {
			templateName = discoverTemplate(t, client)
		}
		cn := randomTestCN("tf-unit-deploy")

		params = deployTestParams{
			CN:                cn,
			StoreType:         storeType,
			ClientMachine:     clientMachine,
			AgentID:           agentID,
			StorePath:         storePath,
			CAName:            ca,
			TemplateName:      templateName,
			EnrollmentPattern: enrollmentPattern,
		}
		writeDeployTestParams(cassettePath, params)
	} else {
		params = readDeployTestParams(cassettePath)
		if params.CN == "" {
			t.Skip("No deploy cassette recorded. Run with RECORD_CASSETTES=1 against a live lab with an agent.")
		}
	}

	factories, cleanup := newVCRProviderFactories(t, cassetteName)
	defer cleanup()

	var certConfig string
	if params.EnrollmentPattern != "" {
		// NoCA: Command v25.5+ takes the CA from the pattern, and use_cn_as_friendly_name is off because the
		// AnyCA gateways of kfclab reject a custom friendly name on enrollment.
		certConfig = testAccCertPFXConfigEnrollmentPatternNoCA(params.EnrollmentPattern, params.CN)
	} else {
		certConfig = testAccCertPFXConfig(params.TemplateName, params.CAName, params.CN)
	}
	storeConfig := testAccCertStoreConfig(params.StoreType, params.ClientMachine, params.AgentID, params.StorePath)
	deployConfig := testAccCertDeployConfig("keyfactor_certificate.test", "keyfactor_certificate_store.test")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				Config: certConfig + "\n" + storeConfig + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("keyfactor_certificate.test", "serial_number"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_store.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
					// Job tracking: the deployment followed the Command job and confirmed the certificate in the store.
					resource.TestCheckResourceAttr("keyfactor_certificate_deployment.test", "deployment_status", "confirmed"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "last_job_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "last_job_history_id"),
				),
			},
		},
	})
}

// TestUnitKeyfactorCertificateDeployResource_FireAndForget verifies that deploying
// with max_inventory_wait = 0 completes immediately without any inventory polling,
// emits a warning, and sets state correctly.
//
// This test reuses the certificate_deploy_resource_no_inv_schedule cassette: the
// fire-and-forget path makes a strict subset of those requests (it skips the
// GetCertificateStoreByID inventory-schedule check and all polling), so the unused
// cassette interaction is harmless.
//
// To record: use make testunit-record-cert-deploy-no-inv (same cassette).
func TestUnitKeyfactorCertificateDeployResource_FireAndForget(t *testing.T) {
	cassetteName := "certificate_deploy_resource_no_inv_schedule"
	cassettePath := filepath.Join("testdata", "cassettes", cassetteName)

	params := readDeployTestParams(cassettePath)
	if params.CN == "" {
		t.Skip("No no-inv-schedule deploy cassette recorded. Run: make testunit-record-cert-deploy-no-inv")
	}

	factories, cleanup := newVCRProviderFactories(t, cassetteName)
	defer cleanup()

	var certConfig string
	if params.EnrollmentPattern != "" {
		certConfig = testAccCertPFXConfigEnrollmentPattern(params.EnrollmentPattern, params.CAName, params.CN)
	} else {
		certConfig = testAccCertPFXConfig(params.TemplateName, params.CAName, params.CN)
	}
	// Store config without inventory_schedule — cassette was recorded for this store type.
	storeConfig := testAccCertStoreConfig(params.StoreType, params.ClientMachine, params.AgentID, params.StorePath)
	// fire-and-forget: max_inventory_wait = 0 skips all inventory polling.
	deployConfig := testAccCertDeployConfigFireAndForget("keyfactor_certificate.test", "keyfactor_certificate_store.test")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories,
		Steps: []resource.TestStep{
			{
				// Apply must succeed without error even though polling is skipped.
				// A non-fatal warning is emitted instead of polling inventory.
				Config: certConfig + "\n" + storeConfig + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("keyfactor_certificate.test", "serial_number"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_store.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
					resource.TestCheckResourceAttr("keyfactor_certificate_deployment.test", "max_inventory_wait", "0"),
				),
			},
		},
	})
}

// ---------------------------------------------------------------------------
// Integration tests (auto-discovery)
// ---------------------------------------------------------------------------

func TestIntKeyfactorCertificateDeployResource(t *testing.T) {
	client := testAccIntegrationPreCheck(t)
	ca := discoverCA(t, client)
	agentID, clientMachine := discoverDeployAgent(t, client)
	requireActiveAgent(t, client)
	storeType := discoverDeployStoreTypeForAgent(t, client, agentID)

	// For K8S store types, require credentials and use namespace/name path format
	var storePath string
	if strings.HasPrefix(strings.ToLower(storeType), "k8s") {
		if !k8sCredentialsAvailable() {
			t.Skip("Skipping K8S deployment test: set KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD, or KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 for a lab with in-cluster pod identity")
		}
		storePath = fmt.Sprintf("default/tf-int-test-deploy-%d", time.Now().UnixNano())
	} else {
		storePath = fmt.Sprintf("/tf-int-test-deploy-%d", time.Now().UnixNano())
	}

	// Build cert config (enrollment pattern or template)
	cn := randomTestCN("tf-int-deploy")
	enrollmentPattern := discoverEnrollmentPattern(t, client)
	var certConfig string
	if enrollmentPattern != "" {
		// The CA comes from the pattern (Command v25.5+) and the friendly name is left alone: on kfclab a discovered
		// CA of another tenant than the pattern's is refused ("configuration tenant is mismatched"), and the AnyCA
		// gateways reject a custom friendly name. The certificate is only the fixture of the deployment here.
		certConfig = testAccCertPFXConfigEnrollmentPatternNoCA(enrollmentPattern, cn)
	} else {
		templateName := discoverTemplate(t, client)
		certConfig = testAccCertPFXConfig(templateName, ca, cn)
	}

	storeConfig := testAccCertStoreConfig(storeType, clientMachine, agentID, storePath)
	deployConfig := testAccCertDeployConfig("keyfactor_certificate.test", "keyfactor_certificate_store.test")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: certConfig + "\n" + storeConfig + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					// Certificate checks
					resource.TestCheckResourceAttrSet("keyfactor_certificate.test", "serial_number"),
					// Store checks
					resource.TestCheckResourceAttrSet("keyfactor_certificate_store.test", "id"),
					// Deploy checks
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
				),
			},
		},
	})
}

func TestIntKeyfactorCertificateDeployResource_WithInventory(t *testing.T) {
	client := testAccIntegrationPreCheck(t)
	ca := discoverCA(t, client)
	agentID, clientMachine := discoverDeployAgent(t, client)
	requireActiveAgent(t, client)
	storeType := discoverDeployStoreTypeForAgent(t, client, agentID)

	var storePath string
	if strings.HasPrefix(strings.ToLower(storeType), "k8s") {
		if !k8sCredentialsAvailable() {
			t.Skip("Skipping K8S deployment test: set KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD, or KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 for a lab with in-cluster pod identity")
		}
		storePath = fmt.Sprintf("default/tf-int-test-deploy-inv-%d", time.Now().UnixNano())
	} else {
		storePath = fmt.Sprintf("/tf-int-test-deploy-inv-%d", time.Now().UnixNano())
	}

	// Test-side hard deadline: fail (not skip) after 10 minutes so this test
	// doesn't silently block a full integration run when the orchestrator is slow.
	timer := time.AfterFunc(10*time.Minute, func() {
		t.Errorf("TestIntKeyfactorCertificateDeployResource_WithInventory: timed out after 10 minutes waiting for orchestrator inventory")
	})
	defer timer.Stop()

	cn := randomTestCN("tf-int-deploy-inv")
	enrollmentPattern := discoverEnrollmentPattern(t, client)
	var certConfig string
	if enrollmentPattern != "" {
		// The CA comes from the pattern (Command v25.5+) and the friendly name is left alone: on kfclab a discovered
		// CA of another tenant than the pattern's is refused ("configuration tenant is mismatched"), and the AnyCA
		// gateways reject a custom friendly name. The certificate is only the fixture of the deployment here.
		certConfig = testAccCertPFXConfigEnrollmentPatternNoCA(enrollmentPattern, cn)
	} else {
		templateName := discoverTemplate(t, client)
		certConfig = testAccCertPFXConfig(templateName, ca, cn)
	}

	storeConfig := testAccCertStoreConfigWithInventory(storeType, clientMachine, agentID, storePath)
	deployConfig := testAccCertDeployConfig("keyfactor_certificate.test", "keyfactor_certificate_store.test")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: certConfig + "\n" + storeConfig + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("keyfactor_certificate.test", "serial_number"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_store.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
				),
			},
		},
	})
}

func TestIntKeyfactorCertificateDeployResource_BothPaths(t *testing.T) {
	client := testAccIntegrationPreCheck(t)
	ca := discoverCA(t, client)
	agentID, clientMachine := discoverAgentWithCapability(t, client, "K8SPKCS12")
	requireActiveAgent(t, client)

	// K8SPKCS12 is required: it does NOT auto-assign an inventory schedule,
	// so step 1 exercises the no-schedule warning path without needing an orchestrator.
	// K8STLSSecr always gets a server-side daily schedule, so it can't test this path.
	storeType := "K8SPKCS12"
	if !k8sCredentialsAvailable() {
		t.Skip("Skipping K8SPKCS12 BothPaths deploy test: set KEYFACTOR_K8S_CREDENTIALS_FILE or KEYFACTOR_K8S_SERVER_PASSWORD, or KEYFACTOR_K8S_IN_CLUSTER_AUTH=1 for a lab with in-cluster pod identity")
	}

	// Verify the agent supports K8SPKCS12 by checking its capabilities.
	agents, agentErr := client.GetAgentList()
	if agentErr != nil {
		t.Fatalf("Failed to list agents for capability check: %s", agentErr)
	}
	agentHasK8SPKCS12 := false
	for _, agent := range agents {
		if agent.AgentId == agentID {
			for _, cap := range agent.Capabilities {
				if strings.EqualFold(cap, "K8SPKCS12") {
					agentHasK8SPKCS12 = true
					break
				}
			}
			break
		}
	}
	if !agentHasK8SPKCS12 {
		t.Skip("Skipping K8SPKCS12 BothPaths deploy test: agent does not support K8SPKCS12")
	}

	storePath := fmt.Sprintf("default/tf-int-test-deploy-both-%d", time.Now().UnixNano())

	cn := randomTestCN("tf-int-deploy-both")
	enrollmentPattern := discoverEnrollmentPattern(t, client)
	var certConfig string
	if enrollmentPattern != "" {
		// The CA comes from the pattern (Command v25.5+) and the friendly name is left alone: on kfclab a discovered
		// CA of another tenant than the pattern's is refused ("configuration tenant is mismatched"), and the AnyCA
		// gateways reject a custom friendly name. The certificate is only the fixture of the deployment here.
		certConfig = testAccCertPFXConfigEnrollmentPatternNoCA(enrollmentPattern, cn)
	} else {
		templateName := discoverTemplate(t, client)
		certConfig = testAccCertPFXConfig(templateName, ca, cn)
	}

	// 30-min timeout: step 1 should be fast (no-schedule path), step 2 needs orchestrator. The test needs about 15
	// minutes on the slow v25 lab, so 10 minutes was too short.
	timer := time.AfterFunc(30*time.Minute, func() {
		t.Errorf("TestIntKeyfactorCertificateDeployResource_BothPaths: timed out after 30 minutes (step 2 requires a live orchestrator)")
	})
	defer timer.Stop()

	storeConfigNoSchedule := testAccCertStoreConfig(storeType, clientMachine, agentID, storePath)
	storeConfigWithSchedule := testAccCertStoreConfigWithInventory(storeType, clientMachine, agentID, storePath)
	// K8SPKCS12 requires an alias in the format "<CertificateDataFieldName>/<keystore_alias>".
	// CertificateDataFieldName is "pfx" (set in testAccCertStoreConfig for K8SPKCS12).
	deployConfig := testAccCertDeployConfigWithAlias("keyfactor_certificate.test", "keyfactor_certificate_store.test", "pfx/tf-int-deploy-both")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Step 1: K8SPKCS12 store without inventory_schedule.
				// Command does NOT auto-assign a schedule → provider emits a warning
				// and returns success immediately without polling.
				Config: certConfig + "\n" + storeConfigNoSchedule + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("keyfactor_certificate.test", "serial_number"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_store.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
				),
			},
			{
				// Step 2: Add inventory_schedule : provider now polls validateDeployment.
				// Requires orchestrator online; times out at 30 minutes via AfterFunc above.
				Config: certConfig + "\n" + storeConfigWithSchedule + "\n" + deployConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_id"),
					resource.TestCheckResourceAttrSet("keyfactor_certificate_deployment.test", "certificate_store_id"),
				),
			},
		},
	})
}
