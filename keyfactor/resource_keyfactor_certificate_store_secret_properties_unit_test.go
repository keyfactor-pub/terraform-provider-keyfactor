package keyfactor

// Regression tests for GH-158: keyfactor_certificate_store 2.8.0 and later sent ServerUsername and ServerPassword to
// Command as bare strings in the Properties of POST/PUT /CertificateStores:
//
//	{"ServerPassword":"{\"Folder\":\"Root\",...}"}
//
// The issue's value is a jsonencode()d CyberArk reference, {"Folder":"Root","Object":"credential_name","Safe":"CyberArkSafe1"}.
// 2.7.1's Update wrapped it as a Secret property value, {"ServerPassword":{"value":{"SecretValue":"{\"Folder\":...}"}}}, and
// the reporter's Command 25.1.1 accepted that; the bare string is what it rejects ("The 'ServerPassword' property with
// the value '{...}' is invalid."). The change is commit 7612b90 (between v2.7.1 and v2.8.0): Update stopped wrapping
// ServerUsername/ServerPassword/ServerUseSsl. Create had sent bare strings since the resource was written.
//
// The fix sends a Secret property, in Create and in Update, as {"value":{"SecretValue":"<the string>"}}: the
// server_username and server_password attributes, and every `properties` entry that the store type defines with
// Type "Secret". The string is opaque: it is not parsed, so a PAM reference is not treated differently (references,
// {"value":{"Provider":...,"Parameters":...}}, are not supported by this resource).
//
// What this proves and does not prove: the tests run the real Create and Update against an in-process fake Command
// (an http.RoundTripper: no listener, no port) and record the request body, so the request shape is established
// here. That Command 25.1.1 rejects the bare string is the reporter's observation; the remote lab (Command 25.5.1)
// accepts both shapes (see make api-probe-store-server-password), so no lab run reproduces the rejection itself.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gh158IssueValue is the issue's value as terraform's jsonencode() writes it (keys sorted).
const gh158IssueValue = `{"Folder":"Root","Object":"credential_name","Safe":"CyberArkSafe1"}`

// gh158StoreTypeProperties are the property definitions the fake Command returns for the store type, in the shape
// GET /CertificateStoreTypes/Name/{name} has them (see the recorded store type cassettes): ServerUsername and
// ServerPassword are Type "Secret", ServerUseSsl is a "Bool", ApiToken is another Secret and Namespace a plain string.
const gh158StoreTypeProperties = `[` +
	`{"StoreTypeId":5,"Name":"ServerUsername","DisplayName":"Server Username","Type":"Secret","Required":false},` +
	`{"StoreTypeId":5,"Name":"ServerPassword","DisplayName":"Server Password","Type":"Secret","Required":false},` +
	`{"StoreTypeId":5,"Name":"ServerUseSsl","DisplayName":"Use SSL","Type":"Bool","DefaultValue":"true","Required":true},` +
	`{"StoreTypeId":5,"Name":"ApiToken","DisplayName":"API Token","Type":"Secret","Required":false},` +
	`{"StoreTypeId":5,"Name":"Namespace","DisplayName":"Namespace","Type":"String","Required":false}]`

// gh158FakeCommand answers the calls Create and Update make for a store and records the bodies of the POST and PUT.
type gh158FakeCommand struct {
	mu         sync.Mutex
	bodies     map[string][]string // method -> request bodies of /CertificateStores
	unexpected []string
}

func (f *gh158FakeCommand) RoundTrip(req *http.Request) (*http.Response, error) {
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}
	path := req.URL.Path
	const store = `{"Id":"6b3d1c4e-0000-4000-8000-000000000158","ContainerId":0,"ClientMachine":"cm","Storepath":"/path",` +
		`"CertStoreType":5,"Approved":false,"CreateIfMissing":false,"Properties":"{}","AgentId":"a1","AgentAssigned":false,` +
		`"SetNewPasswordAllowed":false}`
	switch {
	case req.Method == http.MethodGet && strings.Contains(path, "/CertificateStoreTypes/Name/"):
		return reply(200, `[{"Name":"Test Store Type","ShortName":"TestStore","StoreType":5,"Properties":`+gh158StoreTypeProperties+`}]`)
	case (req.Method == http.MethodPost || req.Method == http.MethodPut) && strings.HasSuffix(path, "/CertificateStores"):
		b, _ := io.ReadAll(req.Body)
		f.mu.Lock()
		if f.bodies == nil {
			f.bodies = map[string][]string{}
		}
		f.bodies[req.Method] = append(f.bodies[req.Method], string(b))
		f.mu.Unlock()
		return reply(200, store)
	}
	f.mu.Lock()
	f.unexpected = append(f.unexpected, req.Method+" "+path)
	f.mu.Unlock()
	return reply(500, `{"Message":"unexpected request"}`)
}

func (f *gh158FakeCommand) lastBody(t *testing.T, method string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Empty(t, f.unexpected, "Create/Update made calls the fake Command does not serve")
	require.NotEmpty(t, f.bodies[method], "no %s /CertificateStores request was sent", method)
	return f.bodies[method][len(f.bodies[method])-1]
}

func gh158Resource(ctx context.Context, f *gh158FakeCommand) resourceCertificateStore {
	auth := &mockTemplateAuthConfig{
		serverConfig: &auth_providers.Server{Host: "https://command.gh158.invalid", APIPath: "/KeyfactorAPI"},
		httpClient:   &http.Client{Transport: f},
	}
	return resourceCertificateStore{
		p: provider{configured: true, client: api.NewKeyfactorClientWithAuth(auth, &ctx)},
		lookupAgents: func(string) ([]api.Agent, error) {
			return []api.Agent{{AgentId: "a1", Status: 2}}, nil
		},
	}
}

// gh158Run runs the real Create ("Create") or Update ("Update") for a store configured by set, against the fake
// Command, and returns the full request body that reached it: the JSON of the POST or PUT /CertificateStores.
func gh158Run(t *testing.T, ctx context.Context, f *gh158FakeCommand, op string, set func(*CertificateStore)) string {
	t.Helper()
	r := gh158Resource(ctx, f)
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "schema: %v", d)

	plan := agentTestStore()
	set(&plan)
	pl := tfsdk.Plan{Schema: schema, Raw: stateWith(t, schema, plan).Raw}

	var method string
	switch op {
	case "Create":
		method = http.MethodPost
		resp := &tfsdk.CreateResourceResponse{State: emptyState(ctx, schema)}
		r.Create(ctx, tfsdk.CreateResourceRequest{Plan: pl}, resp)
		require.False(t, resp.Diagnostics.HasError(), "Create: %v", resp.Diagnostics)
	case "Update":
		method = http.MethodPut
		prior := agentTestStore()
		prior.ID = types.String{Value: "6b3d1c4e-0000-4000-8000-000000000158"}
		st := stateWith(t, schema, prior)
		resp := &tfsdk.UpdateResourceResponse{State: st}
		r.Update(ctx, tfsdk.UpdateResourceRequest{Plan: pl, State: st}, resp)
		require.False(t, resp.Diagnostics.HasError(), "Update: %v", resp.Diagnostics)
	default:
		t.Fatalf("unknown operation %q", op)
	}
	body := f.lastBody(t, method)
	t.Logf("%s sends %s /CertificateStores %s", op, method, body)
	return body
}

// wireProperties returns the Properties of a store request: the request carries them as a JSON document inside a string.
func wireProperties(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	var req struct {
		Properties string `json:"Properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req), "request body: %s", body)
	var props map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(req.Properties), &props), "Properties: %s", req.Properties)
	return props
}

func stringMap(m map[string]string) types.Map {
	elems := map[string]attr.Value{}
	for k, v := range m {
		elems[k] = types.String{Value: v}
	}
	return types.Map{ElemType: types.StringType, Elems: elems}
}

// TestUnitCertificateStore_GH158_ServerPasswordJSON_IsSentAsASecretValue feeds the issue's value through Create and
// Update, once as the dedicated server_password attribute and once as properties.ServerPassword, and asserts that it
// reaches Command as a Secret property value ({"value":{"SecretValue":"<the string>"}}, what 2.7.1's Update sent),
// not as a bare string.
func TestUnitCertificateStore_GH158_ServerPasswordJSON_IsSentAsASecretValue(t *testing.T) {
	configs := map[string]func(*CertificateStore){
		"server_password attribute": func(s *CertificateStore) { s.ServerPassword = types.String{Value: gh158IssueValue} },
		"properties.ServerPassword": func(s *CertificateStore) {
			s.Properties = stringMap(map[string]string{"ServerPassword": gh158IssueValue})
		},
	}
	for name, set := range configs {
		for _, op := range []string{"Create", "Update"} {
			t.Run(op+" with "+name, func(t *testing.T) {
				f := &gh158FakeCommand{}
				body := gh158Run(t, context.Background(), f, op, set)

				props := wireProperties(t, body)
				raw, ok := props["ServerPassword"]
				require.True(t, ok, "ServerPassword is not in the request's Properties: %v", props)

				var secret struct {
					Value struct {
						SecretValue string `json:"SecretValue"`
					} `json:"value"`
				}
				err := json.Unmarshal(raw, &secret)
				assert.NoError(t, err,
					"ServerPassword is sent as %s, a bare string: Command 25.1.1 rejects a JSON document there (\"The 'ServerPassword' property with the value '...' is invalid\"); it needs {\"value\":{\"SecretValue\":\"...\"}}", raw)
				assert.Equal(t, gh158IssueValue, secret.Value.SecretValue)
			})
		}
	}
}

// TestUnitCertificateStore_SecretProperties_WireShape pins what each kind of store property is sent as, in Create and
// in Update (the two share buildStoreProperties, and this is what keeps them from diverging again).
func TestUnitCertificateStore_SecretProperties_WireShape(t *testing.T) {
	cases := []struct {
		name string
		set  func(*CertificateStore)
		// want is the expected Properties document of the request, property name -> JSON.
		want map[string]string
	}{
		{
			name: "plain server_password is wrapped",
			set:  func(s *CertificateStore) { s.ServerPassword = types.String{Value: "hunter2"} },
			want: map[string]string{"ServerPassword": `{"value":{"SecretValue":"hunter2"}}`},
		},
		{
			name: "server_username is wrapped",
			set:  func(s *CertificateStore) { s.ServerUsername = types.String{Value: "svc-account"} },
			want: map[string]string{"ServerUsername": `{"value":{"SecretValue":"svc-account"}}`},
		},
		{
			name: "a non-Secret property stays a bare string",
			set: func(s *CertificateStore) {
				s.Properties = stringMap(map[string]string{"Namespace": "prod"})
			},
			want: map[string]string{"Namespace": `"prod"`},
		},
		{
			name: "server_use_ssl stays a bare string",
			set:  func(s *CertificateStore) { s.ServerUseSsl = types.Bool{Value: false} },
			want: map[string]string{"ServerUseSsl": `"false"`},
		},
		{
			name: "a properties entry the store type defines as Secret is wrapped",
			set: func(s *CertificateStore) {
				s.Properties = stringMap(map[string]string{"ApiToken": "tok-123", "Namespace": "prod"})
			},
			want: map[string]string{
				"ApiToken":  `{"value":{"SecretValue":"tok-123"}}`,
				"Namespace": `"prod"`,
			},
		},
		{
			name: "a properties entry the store type does not define stays a bare string",
			set: func(s *CertificateStore) {
				s.Properties = stringMap(map[string]string{"Undeclared": "v"})
			},
			want: map[string]string{"Undeclared": `"v"`},
		},
		{
			name: "server_password wins over properties.ServerPassword",
			set: func(s *CertificateStore) {
				s.Properties = stringMap(map[string]string{"ServerPassword": "from-properties"})
				s.ServerPassword = types.String{Value: "from-attribute"}
			},
			want: map[string]string{"ServerPassword": `{"value":{"SecretValue":"from-attribute"}}`},
		},
		{
			name: "the issue's JSON value is wrapped, not parsed",
			set:  func(s *CertificateStore) { s.ServerPassword = types.String{Value: gh158IssueValue} },
			want: map[string]string{
				"ServerPassword": `{"value":{"SecretValue":"{\"Folder\":\"Root\",\"Object\":\"credential_name\",\"Safe\":\"CyberArkSafe1\"}"}}`,
			},
		},
		{
			name: "all three dedicated attributes together",
			set: func(s *CertificateStore) {
				s.ServerUsername = types.String{Value: "svc-account"}
				s.ServerPassword = types.String{Value: "hunter2"}
				s.ServerUseSsl = types.Bool{Value: true}
			},
			want: map[string]string{
				"ServerUsername": `{"value":{"SecretValue":"svc-account"}}`,
				"ServerPassword": `{"value":{"SecretValue":"hunter2"}}`,
				"ServerUseSsl":   `"true"`,
			},
		},
	}
	for _, tc := range cases {
		for _, op := range []string{"Create", "Update"} {
			t.Run(op+": "+tc.name, func(t *testing.T) {
				f := &gh158FakeCommand{}
				props := wireProperties(t, gh158Run(t, context.Background(), f, op, tc.set))

				require.Len(t, props, len(tc.want), "Properties on the wire: %v", props)
				for name, want := range tc.want {
					raw, ok := props[name]
					require.True(t, ok, "%s is not in the request's Properties: %v", name, props)
					assert.JSONEq(t, want, string(raw), "Properties.%s", name)
				}
			})
		}
	}
}

// TestUnitCertificateStore_SecretProperties_AreRedactedInLogs checks that the wrapped values do not reach the logs:
// redactUpdateStoreFctArgsForLogging (the provider's DEBUG dumps of Update) and the go client's TRACE logging of the
// request (it redacts by key name, and a Secret property carries "SecretValue" under "value").
func TestUnitCertificateStore_SecretProperties_AreRedactedInLogs(t *testing.T) {
	const (
		password = "gh158-S3cr3t-Pw"
		username = "gh158-S3cr3t-User"
		apiToken = "gh158-S3cr3t-Tok"
	)
	set := func(s *CertificateStore) {
		s.ServerUsername = types.String{Value: username}
		s.ServerPassword = types.String{Value: password}
		s.ServerUseSsl = types.Bool{Value: true}
		s.Properties = stringMap(map[string]string{"ApiToken": apiToken, "Namespace": "prod"})
	}
	secrets := []string{password, username, apiToken, "credential_name", "CyberArkSafe1"}

	t.Run("redactUpdateStoreFctArgsForLogging", func(t *testing.T) {
		plan := agentTestStore()
		set(&plan)
		plan.ServerPassword = types.String{Value: password + gh158IssueValue}
		var configured map[string]string
		require.False(t, plan.Properties.ElementsAs(context.Background(), &configured, false).HasError())
		csType := &api.CertificateStoreType{}
		require.NoError(t, json.Unmarshal([]byte(`{"Properties":`+gh158StoreTypeProperties+`}`), csType))

		props := buildStoreProperties(plan, configured, csType)
		propsStr, err := mapToEscapedJSONString(props)
		require.NoError(t, err)
		require.Contains(t, propsStr, "SecretValue", "the properties of the request must carry the wrapped secrets")

		redacted, err := redactUpdateStoreFctArgsForLogging(&api.UpdateStoreFctArgs{
			Properties:       props,
			PropertiesString: propsStr,
		})
		require.NoError(t, err)

		asJSON, err := json.Marshal(redacted)
		require.NoError(t, err)
		rendered := fmt.Sprintf("%v | %s", *redacted, asJSON)
		for _, secret := range secrets {
			assert.NotContains(t, rendered, secret, "secret leaked into the redacted copy")
		}
		assert.Contains(t, rendered, redactedSecretLogPlaceholder)
		assert.Contains(t, rendered, "prod", "a non-secret property is not redacted")
		assert.Contains(t, redacted.PropertiesString, "Namespace")
		// The caller's original is untouched: it is what is sent to Command.
		assert.Contains(t, propsStr, password)
	})

	for _, op := range []string{"Create", "Update"} {
		t.Run(op+" logs at TRACE", func(t *testing.T) {
			var buf bytes.Buffer
			ctx := tflogtest.RootLogger(context.Background(), &buf)
			f := &gh158FakeCommand{}
			body := gh158Run(t, ctx, f, op, func(s *CertificateStore) {
				set(s)
				s.ServerPassword = types.String{Value: password + gh158IssueValue}
			})
			// The request does carry the secrets (this is what the redaction must keep out of the logs).
			require.Contains(t, body, "SecretValue")

			messages := strings.Join(decodedLogMessages(t, buf.String()), "\n")
			require.Contains(t, messages, "Request body", "the go client's TRACE line for the request must be in the capture")
			for _, secret := range secrets {
				assert.NotContains(t, messages, secret, "secret leaked into the logs")
				assert.NotContains(t, buf.String(), secret, "secret leaked into the raw log output")
			}
		})
	}
}
