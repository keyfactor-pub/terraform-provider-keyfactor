package keyfactor

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// Regression tests for Secret-typed store properties set through the `properties` attribute (GH-158 sends them
// as {"value":{"SecretValue":...}}). `properties` is not Sensitive, so the provider warns, and the Update
// response trace log must not print them: it used to redact only a fixed allowlist of names
// (ServerUsername, ServerPassword, Password).

func secretPropertyTestStoreType() *api.CertificateStoreType {
	return &api.CertificateStoreType{
		ShortName: "TestSecretType",
		Properties: &[]api.StoreTypePropertyDefinition{
			{Name: "ApiKey", Type: "Secret"},
			{Name: "ClientCert", Type: "secret"},
			{Name: "Region", Type: "String"},
		},
	}
}

func TestUnitSecretStorePropertyWarning(t *testing.T) {
	csType := secretPropertyTestStoreType()
	const secretValue = "unit-test-secret-value-7d1e"

	t.Run("a Secret property in properties warns, naming the keys but never the value", func(t *testing.T) {
		diags := secretStorePropertyWarning(map[string]string{
			"ClientCert": secretValue,
			"ApiKey":     secretValue,
			"Region":     "eu-west-1",
		}, csType)
		if diags.HasError() {
			t.Fatalf("expected only a warning, got an error: %v", diags)
		}
		if got := diags.WarningsCount(); got != 1 {
			t.Fatalf("expected exactly 1 warning, got %d: %v", got, diags)
		}
		w := diags.Warnings()[0]
		text := w.Summary() + " " + w.Detail()
		for _, want := range []string{"`ApiKey`, `ClientCert`", "plan output", "state", "sensitive = true", "TestSecretType"} {
			if !strings.Contains(text, want) {
				t.Errorf("warning should mention %q, got: %s", want, text)
			}
		}
		if strings.Contains(text, "Region") {
			t.Errorf("a non-Secret property must not be named in the warning: %s", text)
		}
		if strings.Contains(text, secretValue) {
			t.Fatalf("the warning must never contain a property value: %s", text)
		}
		if w.Severity() != diag.SeverityWarning {
			t.Fatalf("expected warning severity, got %v", w.Severity())
		}
	})

	t.Run("no Secret property, no warning", func(t *testing.T) {
		if diags := secretStorePropertyWarning(map[string]string{"Region": "x"}, csType); len(diags) != 0 {
			t.Fatalf("expected no diagnostics, got %v", diags)
		}
		if diags := secretStorePropertyWarning(nil, csType); len(diags) != 0 {
			t.Fatalf("expected no diagnostics for empty properties, got %v", diags)
		}
		if diags := secretStorePropertyWarning(map[string]string{"ApiKey": "x"}, nil); len(diags) != 0 {
			t.Fatalf("expected no diagnostics without a store type, got %v", diags)
		}
	})
}

func updateResponseWithProperties(t *testing.T, properties map[string]interface{}) *api.UpdateStoreResponse {
	t.Helper()
	propertiesStr, err := mapToEscapedJSONString(properties)
	if err != nil {
		t.Fatalf("mapToEscapedJSONString: %v", err)
	}
	resp := &api.UpdateStoreResponse{}
	resp.Id = "00000000-0000-0000-0000-0000000000aa"
	resp.PropertiesString = propertiesStr
	return resp
}

func decodedResponseProperties(t *testing.T, resp *api.UpdateStoreResponse) map[string]interface{} {
	t.Helper()
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(resp.PropertiesString), &out); err != nil {
		t.Fatalf("redacted PropertiesString is not JSON: %v", err)
	}
	return out
}

// Red at 05a9f7d: the response redaction matched only ServerUsername/ServerPassword/Password by name, so a
// SecretValue under any other name was logged in the clear.
func TestUnitCertificateStoreUpdateResponseRedactsSecretValueShape(t *testing.T) {
	const s1, s2 = "shape-secret-object-91c2", "shape-secret-string-44ab"
	resp := updateResponseWithProperties(t, map[string]interface{}{
		"VaultToken": map[string]interface{}{"value": map[string]interface{}{"SecretValue": s1}},
		"Nested":     `{"value":{"SecretValue":"` + s2 + `"}}`,
		"Region":     "eu-west-1",
	})
	original := resp.PropertiesString

	redacted, err := redactUpdateStoreResponseForLogging(resp)
	if err != nil {
		t.Fatalf("redactUpdateStoreResponseForLogging: %v", err)
	}
	for _, s := range []string{s1, s2} {
		if strings.Contains(redacted.PropertiesString, s) {
			t.Fatalf("SecretValue %q leaked into the logged response: %s", s, redacted.PropertiesString)
		}
	}
	got := decodedResponseProperties(t, redacted)
	if got["VaultToken"] != redactedSecretLogPlaceholder || got["Nested"] != redactedSecretLogPlaceholder {
		t.Fatalf("expected both SecretValue properties to be redacted, got %v", got)
	}
	if got["Region"] != "eu-west-1" {
		t.Fatalf("a non-secret property must be kept, got %v", got["Region"])
	}
	if resp.PropertiesString != original {
		t.Fatal("redaction must not mutate the response used to build state")
	}
}

// A store type's Secret property may be echoed back as a plain string; it is redacted by name.
func TestUnitCertificateStoreUpdateResponseRedactsSecretTypedNames(t *testing.T) {
	const plain = "echoed-plain-secret-0f3d"
	resp := updateResponseWithProperties(t, map[string]interface{}{
		"ApiKey": plain,
		"Region": "eu-west-1",
	})
	redacted, err := redactUpdateStoreResponseForLoggingWithSecretNames(resp, secretStorePropertyNames(secretPropertyTestStoreType()))
	if err != nil {
		t.Fatalf("redactUpdateStoreResponseForLoggingWithSecretNames: %v", err)
	}
	if strings.Contains(redacted.PropertiesString, plain) {
		t.Fatalf("Secret-typed property leaked into the logged response: %s", redacted.PropertiesString)
	}
	got := decodedResponseProperties(t, redacted)
	if got["ApiKey"] != redactedSecretLogPlaceholder || got["Region"] != "eu-west-1" {
		t.Fatalf("unexpected redaction result: %v", got)
	}
}
