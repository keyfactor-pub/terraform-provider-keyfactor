package keyfactor

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/dnaeon/go-vcr.v4/pkg/cassette"
)

// Tests for redactCassetteInteraction, the recorder's BeforeSaveHook
// (vcr_redaction_test.go). All values are synthetic.

const testRedactionGUID = "0f0e0d0c-0b0a-4009-8807-060504030201"

func newRedactionTestInteraction(reqBody, respBody string) *cassette.Interaction {
	return &cassette.Interaction{
		Request: cassette.Request{
			Body:          reqBody,
			ContentLength: int64(len(reqBody)),
			Headers: http.Header{
				"Authorization": []string{"Bearer synthetic-header-value"},
				"Content-Type":  []string{"application/json"},
			},
			URL:    "https://vcr.test.local/KeyfactorAPI/CertificateStores",
			Method: http.MethodPost,
		},
		Response: cassette.Response{
			Body:          respBody,
			ContentLength: int64(len(respBody)),
			Headers: http.Header{
				"Content-Length": []string{strconv.Itoa(len(respBody))},
				"Content-Type":   []string{"application/json"},
			},
			Code: 200,
		},
	}
}

func redactForTest(t *testing.T, i *cassette.Interaction) {
	t.Helper()
	if err := redactCassetteInteraction(i); err != nil {
		t.Fatalf("redactCassetteInteraction: %v", err)
	}
}

func decodeRedactionTestJSON(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("body is not a valid JSON object after redaction: %v", err)
	}
	return m
}

func assertRedactionValue(t *testing.T, label string, got interface{}, want interface{}) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", label, got, want)
	}
}

// A store create request carries Properties as a JSON-encoded string. The
// nested credential property must be redacted inside the string, and the string
// must stay valid JSON with the other properties intact.
func TestUnitVCRRedactionStringEncodedProperties(t *testing.T) {
	props := `{"KubeSecretType":"tls_secret","ServerPassword":"synthetic-nested-value","ServerUseSsl":"true","ServerUsername":"synthetic-user"}`
	reqBody, _ := json.Marshal(map[string]interface{}{
		"ClientMachine": "vcr-machine",
		"StorePath":     "default/vcr",
		"CertStoreType": 154,
		"Properties":    props,
		"Password":      "synthetic-top-level",
		"AgentId":       testRedactionGUID,
	})
	i := newRedactionTestInteraction(string(reqBody), `{"Id":"`+testRedactionGUID+`"}`)
	redactForTest(t, i)

	if i.Request.ContentLength != int64(len(i.Request.Body)) {
		t.Errorf("request content length %d does not match the redacted body length %d", i.Request.ContentLength, len(i.Request.Body))
	}
	body := decodeRedactionTestJSON(t, i.Request.Body)
	assertRedactionValue(t, "Password", body["Password"], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "ClientMachine", body["ClientMachine"], "vcr-machine")
	assertRedactionValue(t, "AgentId", body["AgentId"], testRedactionGUID)
	assertRedactionValue(t, "CertStoreType", body["CertStoreType"], float64(154))

	propsStr, ok := body["Properties"].(string)
	if !ok {
		t.Fatalf("Properties must stay a JSON-encoded string, got %T", body["Properties"])
	}
	inner := decodeRedactionTestJSON(t, propsStr)
	assertRedactionValue(t, "Properties.ServerPassword", inner["ServerPassword"], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "Properties.KubeSecretType", inner["KubeSecretType"], "tls_secret")
	assertRedactionValue(t, "Properties.ServerUseSsl", inner["ServerUseSsl"], "true")
	assertRedactionValue(t, "Properties.ServerUsername", inner["ServerUsername"], "synthetic-user")
	if strings.Contains(i.Request.Body, "synthetic-nested-value") || strings.Contains(i.Request.Body, "synthetic-top-level") {
		t.Error("a redacted value is still present in the request body")
	}
	if _, ok := i.Request.Headers["Authorization"]; ok {
		t.Error("the Authorization header must be removed")
	}
}

// Store properties sent as objects ({"value":{"SecretValue":...}}) and secrets
// nested under a sensitive key are redacted; an object is never replaced by a
// string, and non-string values are kept.
func TestUnitVCRRedactionObjectProperties(t *testing.T) {
	reqBody := `{"Properties":{"ServerPassword":{"value":{"SecretValue":"synthetic-a"}},"ServerUseSsl":{"value":"true"}},` +
		`"Password":{"Value":"synthetic-b"},"Secrets":["synthetic-c"],"SetNewPasswordAllowed":true,"SecretType":2,"ExplicitPassword":null}`
	i := newRedactionTestInteraction(reqBody, "")
	redactForTest(t, i)

	body := decodeRedactionTestJSON(t, i.Request.Body)
	props := body["Properties"].(map[string]interface{})
	sp, ok := props["ServerPassword"].(map[string]interface{})
	if !ok {
		t.Fatalf("Properties.ServerPassword must stay an object, got %T", props["ServerPassword"])
	}
	assertRedactionValue(t, "Properties.ServerPassword.value.SecretValue", sp["value"].(map[string]interface{})["SecretValue"], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "Properties.ServerUseSsl.value", props["ServerUseSsl"].(map[string]interface{})["value"], "true")
	assertRedactionValue(t, "Password.Value", body["Password"].(map[string]interface{})["Value"], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "Secrets[0]", body["Secrets"].([]interface{})[0], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "SetNewPasswordAllowed", body["SetNewPasswordAllowed"], true)
	assertRedactionValue(t, "SecretType", body["SecretType"], float64(2))
	if v, ok := body["ExplicitPassword"]; !ok || v != nil {
		t.Errorf("ExplicitPassword: a null must stay null, got %v", v)
	}
}

// Sensitive key names are matched case-insensitively and with '-'/'_' removed;
// the documented exemptions keep their values.
func TestUnitVCRRedactionKeyMatchingAndExemptions(t *testing.T) {
	sensitive := []string{"password", "ServerPassword", "client_secret", "ClientSecret", "SecretValue", "access_token",
		"Token", "kubeconfig", "KubeConfig", "ApiKey", "X-Api-Key", "privateKey", "private_key"}
	exempt := []string{"TokenURL", "TokenUrl", "token_url", "ClientId", "client_id", "KubeSecretType",
		"PrivateKeyAllowed", "PrivateKeyEntry", "IncludePrivateKey", "includeHasPrivateKey", "SecretTypeGuid"}
	nonSensitive := []string{"Name", "Host", "ServerUsername", "StorePath", "Value"}

	body := map[string]interface{}{}
	for _, k := range append(append(append([]string{}, sensitive...), exempt...), nonSensitive...) {
		body[k] = "synthetic-" + k
	}
	raw, _ := json.Marshal(body)
	i := newRedactionTestInteraction(string(raw), "")
	redactForTest(t, i)

	got := decodeRedactionTestJSON(t, i.Request.Body)
	for _, k := range sensitive {
		assertRedactionValue(t, k, got[k], cassetteRedactedPlaceholder)
	}
	for _, k := range append(append([]string{}, exempt...), nonSensitive...) {
		assertRedactionValue(t, k, got[k], "synthetic-"+k)
	}
}

// A body with nothing to redact, and a non-JSON body, are left byte-for-byte as
// recorded. Redaction is idempotent.
func TestUnitVCRRedactionLeavesCleanBodiesUntouched(t *testing.T) {
	clean := `{ "TokenURL": "https://idp.example.com/token", "Id": 12345678901234567890, "PasswordOptions": {"Style": "Default"},` +
		` "Password": "", "Properties": "{\"ServerPassword\":\" \",\"ServerUsername\":\"vcr\"}" }`
	i := newRedactionTestInteraction(clean, "plain text response")
	redactForTest(t, i)
	if i.Request.Body != clean {
		t.Error("a request body without sensitive values must not be rewritten")
	}
	if i.Response.Body != "plain text response" {
		t.Error("a non-JSON response body must not be rewritten")
	}

	// Large integers survive a re-encode unchanged.
	withSecret := `{"Id":12345678901234567890,"Password":"synthetic"}`
	i = newRedactionTestInteraction(withSecret, "")
	redactForTest(t, i)
	if !strings.Contains(i.Request.Body, "12345678901234567890") {
		t.Error("a large integer was not preserved exactly")
	}
	first := i.Request.Body
	redactForTest(t, i)
	if i.Request.Body != first {
		t.Error("redacting an already-redacted body must not change it")
	}
}

// Every Value in a PAM ProviderTypeParamValues array is redacted in requests.
// Responses keep GUID references and server-side masks, which carry no secret.
func TestUnitVCRRedactionPAMParamValuesAndResponseCarveOuts(t *testing.T) {
	reqBody := `{"Name":"vcr-pam","ProviderTypeParamValues":[` +
		`{"Value":"https://pam.example.com","ProviderTypeParam":{"Name":"Host"}},` +
		`{"Value":"synthetic-param","ProviderTypeParam":{"Name":"ApiKey"}}],` +
		`"ServerPassword":"` + testRedactionGUID + `"}`
	respBody := `{"Name":"vcr-pam","ProviderTypeParamValues":[` +
		`{"Value":"https://pam.example.com","ProviderTypeParam":{"Name":"Host"}},` +
		`{"Value":"` + testRedactionGUID + `","ProviderTypeParam":{"Name":"ApiKey"}}],` +
		`"Password":{"Value":"********************","SecretTypeGuid":"` + testRedactionGUID + `"},` +
		`"ClientSecret":{"SecretValue":"********"},"Properties":"{\"ServerPassword\":\"` + testRedactionGUID + `\"}",` +
		`"TokenURL":"https://idp.example.com/token","access_token":"synthetic-response-value"}`
	i := newRedactionTestInteraction(reqBody, respBody)
	redactForTest(t, i)

	req := decodeRedactionTestJSON(t, i.Request.Body)
	reqParams := req["ProviderTypeParamValues"].([]interface{})
	for idx, p := range reqParams {
		entry := p.(map[string]interface{})
		assertRedactionValue(t, "request ProviderTypeParamValues["+strconv.Itoa(idx)+"].Value", entry["Value"], cassetteRedactedPlaceholder)
	}
	assertRedactionValue(t, "request ProviderTypeParam.Name", reqParams[1].(map[string]interface{})["ProviderTypeParam"].(map[string]interface{})["Name"], "ApiKey")
	assertRedactionValue(t, "request Name", req["Name"], "vcr-pam")
	// Requests carry what the test sent: no GUID carve-out.
	assertRedactionValue(t, "request ServerPassword", req["ServerPassword"], cassetteRedactedPlaceholder)

	resp := decodeRedactionTestJSON(t, i.Response.Body)
	respParams := resp["ProviderTypeParamValues"].([]interface{})
	assertRedactionValue(t, "response ProviderTypeParamValues[0].Value", respParams[0].(map[string]interface{})["Value"], cassetteRedactedPlaceholder)
	assertRedactionValue(t, "response ProviderTypeParamValues[1].Value (GUID reference)", respParams[1].(map[string]interface{})["Value"], testRedactionGUID)
	assertRedactionValue(t, "response Password.Value (mask)", resp["Password"].(map[string]interface{})["Value"], "********************")
	assertRedactionValue(t, "response Password.SecretTypeGuid", resp["Password"].(map[string]interface{})["SecretTypeGuid"], testRedactionGUID)
	assertRedactionValue(t, "response ClientSecret.SecretValue (mask)", resp["ClientSecret"].(map[string]interface{})["SecretValue"], "********")
	assertRedactionValue(t, "response TokenURL", resp["TokenURL"], "https://idp.example.com/token")
	assertRedactionValue(t, "response access_token", resp["access_token"], cassetteRedactedPlaceholder)
	inner := decodeRedactionTestJSON(t, resp["Properties"].(string))
	assertRedactionValue(t, "response Properties.ServerPassword (GUID reference)", inner["ServerPassword"], testRedactionGUID)

	if i.Response.ContentLength != int64(len(i.Response.Body)) {
		t.Errorf("response content length %d does not match the redacted body length %d", i.Response.ContentLength, len(i.Response.Body))
	}
	if got := i.Response.Headers.Get("Content-Length"); got != strconv.Itoa(len(i.Response.Body)) {
		t.Errorf("response Content-Length header %q does not match the redacted body length %d", got, len(i.Response.Body))
	}
}

// Form-encoded request bodies and recorded form values are redacted too.
func TestUnitVCRRedactionFormValues(t *testing.T) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {"vcr-client"},
		"client_secret": {"synthetic-form-value"},
	}
	i := newRedactionTestInteraction(form.Encode(), "")
	i.Request.Headers.Set("Content-Type", "application/x-www-form-urlencoded")
	i.Request.Form = url.Values{
		"client_secret":        {"synthetic-form-value"},
		"includeHasPrivateKey": {"true"},
	}
	redactForTest(t, i)

	got, err := url.ParseQuery(i.Request.Body)
	if err != nil {
		t.Fatalf("redacted form body does not parse: %v", err)
	}
	assertRedactionValue(t, "body client_secret", got.Get("client_secret"), cassetteRedactedPlaceholder)
	assertRedactionValue(t, "body client_id", got.Get("client_id"), "vcr-client")
	assertRedactionValue(t, "body grant_type", got.Get("grant_type"), "client_credentials")
	assertRedactionValue(t, "form client_secret", i.Request.Form.Get("client_secret"), cassetteRedactedPlaceholder)
	assertRedactionValue(t, "form includeHasPrivateKey", i.Request.Form.Get("includeHasPrivateKey"), "true")
	if i.Request.ContentLength != int64(len(i.Request.Body)) {
		t.Errorf("request content length %d does not match the redacted body length %d", i.Request.ContentLength, len(i.Request.Body))
	}
}
