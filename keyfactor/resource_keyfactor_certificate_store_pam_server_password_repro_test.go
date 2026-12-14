package keyfactor

// GH-158 reproduction: keyfactor_certificate_store 2.8.0 sends a ServerPassword that is a JSON document (the issue
// jsonencode()s a CyberArk reference, {"Folder":"Root","Object":"credential_name","Safe":"CyberArkSafe1"}) to Command as
// a bare string in the Properties of POST/PUT /CertificateStores:
//
//	{"ServerPassword":"{\"Folder\":\"Root\",...}"}
//
// 2.7.1's Update wrapped it as a Secret property value, {"ServerPassword":{"value":{"SecretValue":"{\"Folder\":...}"}}}, and
// the reporter's Command 25.1.1 accepted that; the bare string is what it rejects ("The 'ServerPassword' property with
// the value '{...}' is invalid."). The change is commit 7612b90 (between v2.7.1 and v2.8.0): Update stopped wrapping
// ServerUsername/ServerPassword/ServerUseSsl. Create has sent bare strings since the resource was written.
//
// What this does and does not prove: the test runs the real Create and Update against an in-process fake Command (an
// http.RoundTripper: no listener, no port) and records the request body, so the request shape is established here. That
// Command 25.1.1 rejects the bare string is the reporter's observation; the remote lab (Command 25.5.1) accepts both
// shapes (see make api-probe-store-server-password), so no lab run reproduces the rejection itself.
//
// This is a reproduction, not a regression test yet: it fails today by design, so it is named TestRepro_ (make testunit
// and CI run only TestUnit_) and skips unless GH158_REPRO=1. Run it with make testunit-repro-gh158. When the fix lands,
// rename it TestUnit..., drop the guard and keep it as the regression test.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gh158IssueValue is the issue's value as terraform's jsonencode() writes it (keys sorted).
const gh158IssueValue = `{"Folder":"Root","Object":"credential_name","Safe":"CyberArkSafe1"}`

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
		return reply(200, `[{"Name":"Test Store Type","ShortName":"TestStore","StoreType":5}]`)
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

func gh158Resource(f *gh158FakeCommand) resourceCertificateStore {
	auth := &mockTemplateAuthConfig{
		serverConfig: &auth_providers.Server{Host: "https://command.gh158.invalid", APIPath: "/KeyfactorAPI"},
		httpClient:   &http.Client{Transport: f},
	}
	ctx := context.Background()
	return resourceCertificateStore{
		p: provider{configured: true, client: api.NewKeyfactorClientWithAuth(auth, &ctx)},
		lookupAgents: func(string) ([]api.Agent, error) {
			return []api.Agent{{AgentId: "a1", Status: 2}}, nil
		},
	}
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

// TestRepro_GH158_ServerPasswordJSON_IsSentAsASecretValue feeds the issue's value through Create and Update, once as
// the dedicated server_password attribute and once as properties.ServerPassword, and asserts that it reaches Command as
// a Secret property value ({"value":{"SecretValue":"<the string>"}}, what 2.7.1's Update sent), not as a bare string.
func TestRepro_GH158_ServerPasswordJSON_IsSentAsASecretValue(t *testing.T) {
	if os.Getenv("GH158_REPRO") != "1" {
		t.Skip("reproduction of GH-158, fails until the fix: run it with make testunit-repro-gh158")
	}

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
				r := gh158Resource(f)
				plan := agentTestStore()
				set(&plan)

				var method string
				if op == "Create" {
					method = http.MethodPost
					resp := runStoreCreate(t, r, plan)
					require.False(t, resp.Diagnostics.HasError(), "Create: %v", resp.Diagnostics)
				} else {
					method = http.MethodPut
					prior := agentTestStore()
					prior.ID = types.String{Value: "6b3d1c4e-0000-4000-8000-000000000158"}
					resp := runStoreUpdate(t, r, prior, plan)
					require.False(t, resp.Diagnostics.HasError(), "Update: %v", resp.Diagnostics)
				}

				props := wireProperties(t, f.lastBody(t, method))
				raw, ok := props["ServerPassword"]
				require.True(t, ok, "ServerPassword is not in the request's Properties: %v", props)
				t.Logf("%s sends Properties.ServerPassword = %s", op, raw)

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
