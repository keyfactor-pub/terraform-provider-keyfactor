package keyfactor

// GH-158: what does Command accept for the ServerPassword of a certificate store when the value is a PAM reference?
//
// This is an investigation probe, not a test (it only runs with PROBE_STORE_SERVER_PASSWORD=1, see
// make api-probe-store-server-password). It creates throwaway objects named tf-int-test-gh158-*: two PAM providers of
// the lab's CyberArk provider type (one remote, one local) and a few certificate stores of a K8S store type that are
// never approved and never assigned to an orchestrator, so no job ever runs. It sends the shapes of the issue to
// POST and PUT /CertificateStores exactly as the provider's go client does (Properties is a JSON string) and records,
// for each shape, the HTTP status, Command's answer and what a GET returns afterwards. Everything it creates is deleted
// again and checked to be gone.
//
// The values are made up (nothing here is a real credential): the password is gh158-plain-password and the PAM
// references name a safe and an object that do not exist, because Command stores a PAM reference without resolving it.

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
)

const (
	gh158Password = "gh158-plain-password"
	// gh158IssueRef is the value of the issue, JSON-encoded as terraform's jsonencode() writes it (keys sorted).
	gh158IssueRef = `{"Folder":"Root","Object":"credential_name","Safe":"CyberArkSafe1"}`
)

var gh158GUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type gh158Probe struct {
	t           *testing.T
	c           *api.Client
	agentID     string
	storeTypes  map[string]int // short name -> store type id
	stores      []string
	providers   []int
	remoteID    int
	localID     int
	baseStoreID string
}

func (p *gh158Probe) line(format string, args ...interface{}) {
	p.t.Helper()
	p.t.Logf("PROBE "+format, args...)
}

func trimBody(b []byte, n int) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > n {
		s = s[:n] + "..."
	}
	return s
}

// do sends a request to the Command API and returns the status and body.
func (p *gh158Probe) do(method, endpoint string, payload interface{}) (int, []byte) {
	p.t.Helper()
	body, status, err := commandHTTPDo(p.c, method, endpoint, payload)
	if err != nil {
		p.line("transport error on %s %s: %v", method, endpoint, err)
	}
	return status, body
}

func TestProbe_StoreServerPassword(t *testing.T) {
	if os.Getenv("PROBE_STORE_SERVER_PASSWORD") != "1" {
		t.Skip("investigation probe: run it with make api-probe-store-server-password KEYFACTOR_ENV_FILE=<env file>")
	}
	c := newTestClient(t)
	p := &gh158Probe{t: t, c: c, storeTypes: map[string]int{}}
	defer p.cleanup()

	p.line("command_version=%s", c.AuthClient.GetCommandVersion())
	if !p.discover() {
		return
	}
	p.createProviders()
	p.createBaseStore()
	p.probeServerPasswordShapes()
	p.probeServerUsernameShape()
	p.probeStorePasswordShapes()
	p.probeUpdateWithoutServerPassword()
}

// probeUpdateWithoutServerPassword: after a PAM reference was set on the base store, does a PUT whose Properties leave
// ServerPassword out keep the reference (the provider omits the key when server_password is not configured)?
//
// It runs only when PROBE_CASES selects it by name, never by default: observed on Command 25.5.1, the PUT without
// ServerPassword turns the secret back into an ordinary one but leaves the PAM reference's instance values behind on the
// provider, and a provider with such an orphaned instance cannot be deleted ("This provider is already in use") although
// no store uses it. The run's providers are then left in the lab.
func (p *gh158Probe) probeUpdateWithoutServerPassword() {
	if p.remoteID == 0 || os.Getenv("PROBE_CASES") == "" || !wanted("S_put_without_serverpassword") {
		return
	}
	ref := map[string]interface{}{"value": map[string]interface{}{"Provider": p.remoteID, "Parameters": map[string]string{"Folder": "Root", "Object": "credential_name"}}}
	status, body := p.do("PUT", "CertificateStores", p.storeBody(p.baseStoreID, "tf-int-test-gh158-base", "K8SCluster", k8sClusterProps(map[string]interface{}{"ServerPassword": ref}), nil))
	p.line("case S_put_without_serverpassword: PUT with the reference -> HTTP %d %s", status, putAnswer(status, body))
	p.readBack("S_after_PUT_with_reference", p.baseStoreID)
	status, body = p.do("PUT", "CertificateStores", p.storeBody(p.baseStoreID, "tf-int-test-gh158-base", "K8SCluster", k8sClusterProps(nil), nil))
	p.line("case S_put_without_serverpassword: PUT without ServerPassword -> HTTP %d %s", status, putAnswer(status, body))
	p.readBack("S_after_PUT_without", p.baseStoreID)
}

// discover finds an approved orchestrator with the K8SCluster capability and the ids of the store types the probe uses.
func (p *gh158Probe) discover() bool {
	t := p.t
	agents, err := p.c.GetAgentList()
	if err != nil {
		t.Fatalf("list agents: %v", err)
	}
	want := os.Getenv("KEYFACTOR_CERTIFICATE_STORE_ORCHESTRATOR_AGENT_ID")
	for _, a := range agents {
		if a.Status != 2 {
			continue
		}
		if want != "" && !strings.EqualFold(a.AgentId, want) {
			continue
		}
		for _, cap := range a.Capabilities {
			if cap == "K8SCluster" {
				p.agentID = a.AgentId
			}
		}
		if p.agentID != "" {
			p.line("agent=%s client_machine=%s", a.AgentId, a.ClientMachine)
			break
		}
	}
	if p.agentID == "" {
		t.Skip("no approved agent with the K8SCluster capability")
	}
	status, body := p.do("GET", "CertificateStoreTypes", nil)
	var types []struct {
		StoreType int    `json:"StoreType"`
		ShortName string `json:"ShortName"`
	}
	if status != 200 || json.Unmarshal(body, &types) != nil {
		t.Fatalf("list store types: HTTP %d %s", status, trimBody(body, 200))
	}
	for _, st := range types {
		p.storeTypes[st.ShortName] = st.StoreType
	}
	for _, n := range []string{"K8SCluster", "K8SPKCS12"} {
		if p.storeTypes[n] == 0 {
			t.Skipf("store type %s is not defined in this lab", n)
		}
	}
	return true
}

// createProviders creates two throwaway PAM providers of the CyberArk type: remote (what the issue uses: the
// orchestrator resolves the reference) and local (Command resolves it). Safe and AppId are provider-level parameters of
// the type; Folder and Object are instance-level (they come with each reference).
func (p *gh158Probe) createProviders() {
	status, body := p.do("GET", "PamProviders/Types", nil)
	var types []struct {
		Id         string `json:"Id"`
		Name       string `json:"Name"`
		Parameters []struct {
			Id            int    `json:"Id"`
			Name          string `json:"Name"`
			DisplayName   string `json:"DisplayName"`
			InstanceLevel bool   `json:"InstanceLevel"`
		} `json:"Parameters"`
	}
	if status != 200 || json.Unmarshal(body, &types) != nil {
		p.line("providers: cannot list PAM provider types: HTTP %d %s", status, trimBody(body, 200))
		return
	}
	for _, ty := range types {
		if ty.Name != "CyberArk" {
			continue
		}
		var values []map[string]interface{}
		for _, prm := range ty.Parameters {
			p.line("pam_type=CyberArk param id=%d name=%s instance_level=%v", prm.Id, prm.Name, prm.InstanceLevel)
		}
		for _, prm := range ty.Parameters {
			if prm.InstanceLevel {
				continue
			}
			values = append(values, map[string]interface{}{
				"Value": "gh158-" + strings.ToLower(prm.Name),
				"ProviderTypeParam": map[string]interface{}{
					"Id": prm.Id, "Name": prm.Name, "DisplayName": prm.DisplayName, "InstanceLevel": false,
				},
			})
		}
		suffix := fmt.Sprint(time.Now().Unix())
		p.remoteID = p.createProvider("tf-int-test-gh158-remote-"+suffix, ty.Id, true, nil)
		p.localID = p.createProvider("tf-int-test-gh158-local-"+suffix, ty.Id, false, values)
		return
	}
	p.line("providers: the lab has no CyberArk PAM provider type")
}

func (p *gh158Probe) createProvider(name, typeID string, remote bool, values []map[string]interface{}) int {
	req := map[string]interface{}{
		"Name":                    name,
		"Remote":                  remote,
		"Area":                    1,
		"ProviderType":            map[string]interface{}{"Id": typeID},
		"ProviderTypeParamValues": values,
	}
	if values == nil {
		req["ProviderTypeParamValues"] = []interface{}{}
	}
	status, body := p.do("POST", "PamProviders", req)
	var created struct{ Id int }
	if status < 200 || status > 299 || json.Unmarshal(body, &created) != nil || created.Id == 0 {
		p.line("create_pam_provider remote=%v: HTTP %d %s", remote, status, trimBody(body, 300))
		return 0
	}
	p.providers = append(p.providers, created.Id)
	p.line("create_pam_provider remote=%v: HTTP %d id=%d", remote, status, created.Id)
	return created.Id
}

// storeBody is the request body of POST (id == "") and PUT /CertificateStores the way the go client builds it:
// Properties is a JSON string.
func (p *gh158Probe) storeBody(id, machine, storeType string, props map[string]interface{}, password interface{}) map[string]interface{} {
	propsJSON, _ := json.Marshal(props)
	body := map[string]interface{}{
		"ClientMachine":         machine,
		"StorePath":             "/",
		"CertStoreType":         p.storeTypes[storeType],
		"Approved":              false,
		"CreateIfMissing":       false,
		"Properties":            string(propsJSON),
		"AgentId":               p.agentID,
		"AgentAssigned":         false,
		"ContainerName":         "",
		"SetNewPasswordAllowed": false,
	}
	if id != "" {
		body["Id"] = id
	}
	if password != nil {
		body["Password"] = password
	}
	return body
}

func k8sClusterProps(extra map[string]interface{}) map[string]interface{} {
	props := map[string]interface{}{"ServerUseSsl": "true"}
	for k, v := range extra {
		props[k] = v
	}
	return props
}

func (p *gh158Probe) createBaseStore() {
	machine := fmt.Sprintf("tf-int-test-gh158-base-%d", time.Now().Unix())
	status, body := p.do("POST", "CertificateStores", p.storeBody("", machine, "K8SCluster", k8sClusterProps(nil), nil))
	var created struct{ Id string }
	if status < 200 || status > 299 || json.Unmarshal(body, &created) != nil || created.Id == "" {
		p.t.Fatalf("cannot create the base store: HTTP %d %s", status, trimBody(body, 300))
	}
	p.stores = append(p.stores, created.Id)
	p.baseStoreID = created.Id
	p.line("create_base_store: HTTP %d (no ServerPassword)", status)
	p.readBack("base_store_initial", created.Id)
}

type gh158Case struct {
	name    string
	secret  interface{} // the value of the property (a string, or an object)
	remote  bool        // needs the remote provider
	local   bool        // needs the local provider
	comment string
}

func (p *gh158Probe) shapes() []gh158Case {
	ref := func(id int, params map[string]string) map[string]interface{} {
		return map[string]interface{}{"Provider": id, "Parameters": params}
	}
	rp := map[string]string{"Folder": "Root", "Object": "credential_name"}
	rpSafe := map[string]string{"Folder": "Root", "Object": "credential_name", "Safe": "CyberArkSafe1"}
	var cases []gh158Case
	cases = append(cases,
		gh158Case{name: "A_plain_string", secret: gh158Password, comment: "plain string (provider 2.7.1 Create, 2.8.0+ Create and Update)"},
		gh158Case{name: "B_wrapped_secretvalue", secret: map[string]interface{}{"value": map[string]string{"SecretValue": gh158Password}}, comment: `{"value":{"SecretValue":...}} (provider 2.7.1 Update)`},
		gh158Case{name: "C_issue_json_as_plain_string", secret: gh158IssueRef, comment: "the issue's value as a plain string (provider 2.8.0+, Create and Update)"},
		gh158Case{name: "D_issue_json_wrapped_secretvalue", secret: map[string]interface{}{"value": map[string]string{"SecretValue": gh158IssueRef}}, comment: "the issue's value as SecretValue (provider 2.7.1 Update)"},
	)
	if p.remoteID != 0 {
		id := p.remoteID
		cases = append(cases,
			gh158Case{name: "E_remote_ref_wrapped", remote: true, secret: map[string]interface{}{"value": ref(id, rp)}, comment: `{"value":{"Provider":<remote id>,"Parameters":{Folder,Object}}}`},
			gh158Case{name: "F_remote_ref_wrapped_with_safe", remote: true, secret: map[string]interface{}{"value": ref(id, rpSafe)}, comment: "as E, with the issue's Safe in Parameters (Safe is a provider-level parameter of the type)"},
			gh158Case{name: "G_remote_ref_unwrapped", remote: true, secret: ref(id, rp), comment: `no "value" wrapper`},
			gh158Case{name: "H_remote_ref_provider_as_string", remote: true, secret: map[string]interface{}{"value": map[string]interface{}{"Provider": fmt.Sprint(id), "Parameters": rp}}, comment: "Provider id as a JSON string"},
			gh158Case{name: "I_remote_ref_as_json_string", remote: true, secret: mustJSON(ref(id, rp)), comment: "the PAM reference JSON-encoded into a plain string (what a user following the issue's pattern would send)"},
			gh158Case{name: "J_remote_ref_in_secretvalue", remote: true, secret: map[string]interface{}{"value": map[string]string{"SecretValue": mustJSON(ref(id, rp))}}, comment: "the PAM reference JSON-encoded into SecretValue"},
		)
	}
	if p.localID != 0 {
		cases = append(cases,
			gh158Case{name: "K_local_ref_wrapped", local: true, secret: map[string]interface{}{"value": ref(p.localID, rp)}, comment: "same shape as E against the local provider"},
			gh158Case{name: "O_local_ref_with_safe", local: true, secret: map[string]interface{}{"value": ref(p.localID, rpSafe)}, comment: "as F against the local provider"},
		)
	}
	if p.remoteID != 0 {
		id := p.remoteID
		cases = append(cases,
			gh158Case{name: "L_remote_ref_missing_object", remote: true, secret: map[string]interface{}{"value": ref(id, map[string]string{"Folder": "Root"})}, comment: "an instance-level parameter (Object) is missing"},
			gh158Case{name: "M_remote_ref_unknown_key", remote: true, secret: map[string]interface{}{"value": ref(id, map[string]string{"Folder": "Root", "Object": "credential_name", "Bogus": "x"})}, comment: "a key that is no parameter of the type"},
			gh158Case{name: "N_unknown_provider", remote: true, secret: map[string]interface{}{"value": ref(2147000000, rp)}, comment: "a provider id that does not exist"},
			gh158Case{name: "Q_remote_ref_with_null_secretvalue", remote: true, secret: map[string]interface{}{"value": map[string]interface{}{"SecretValue": nil, "Provider": id, "Parameters": rp}}, comment: "a full KeyfactorAPISecret with SecretValue null"},
		)
	}
	return cases
}

// wanted reports whether the case is selected by PROBE_CASES (a regular expression on the case name; unset = all).
func wanted(name string) bool {
	re := os.Getenv("PROBE_CASES")
	if re == "" {
		return true
	}
	ok, err := regexp.MatchString(re, name)
	return err == nil && ok
}

func mustJSON(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// probeServerPasswordShapes tries every shape as the ServerPassword of a new store (POST) and of the base store (PUT).
func (p *gh158Probe) probeServerPasswordShapes() {
	for _, cs := range p.shapes() {
		if !wanted(cs.name) {
			continue
		}
		props := k8sClusterProps(map[string]interface{}{"ServerPassword": cs.secret})
		p.line("case %s: %s", cs.name, cs.comment)
		p.line("case %s: request Properties=%s", cs.name, mustJSON(props))

		machine := fmt.Sprintf("tf-int-test-gh158-%s-%d", strings.ToLower(cs.name[:1]), time.Now().UnixNano()%1000000)
		status, body := p.do("POST", "CertificateStores", p.storeBody("", machine, "K8SCluster", props, nil))
		var created struct{ Id string }
		if status >= 200 && status < 300 && json.Unmarshal(body, &created) == nil && created.Id != "" {
			p.stores = append(p.stores, created.Id)
			p.line("case %s: POST -> HTTP %d store created", cs.name, status)
			p.readBack(cs.name+"_after_POST", created.Id)
		} else {
			p.line("case %s: POST -> HTTP %d %s", cs.name, status, trimBody(body, 400))
		}

		status, body = p.do("PUT", "CertificateStores", p.storeBody(p.baseStoreID, "tf-int-test-gh158-base", "K8SCluster", props, nil))
		p.line("case %s: PUT  -> HTTP %d %s", cs.name, status, putAnswer(status, body))
		if status >= 200 && status < 300 {
			p.readBack(cs.name+"_after_PUT", p.baseStoreID)
		}
	}
}

func putAnswer(status int, body []byte) string {
	if status >= 200 && status < 300 {
		return "updated"
	}
	return trimBody(body, 400)
}

// probeServerUsernameShape: ServerUsername is a Secret property too; does a PAM reference work there the same way?
func (p *gh158Probe) probeServerUsernameShape() {
	if p.remoteID == 0 || !wanted("ServerUsername_remote_ref_wrapped") {
		return
	}
	props := k8sClusterProps(map[string]interface{}{
		"ServerUsername": map[string]interface{}{"value": map[string]interface{}{"Provider": p.remoteID, "Parameters": map[string]string{"Folder": "Root", "Object": "credential_name"}}},
	})
	machine := fmt.Sprintf("tf-int-test-gh158-u-%d", time.Now().UnixNano()%1000000)
	status, body := p.do("POST", "CertificateStores", p.storeBody("", machine, "K8SCluster", props, nil))
	var created struct{ Id string }
	if status >= 200 && status < 300 && json.Unmarshal(body, &created) == nil && created.Id != "" {
		p.stores = append(p.stores, created.Id)
		p.line("case ServerUsername_remote_ref_wrapped: POST -> HTTP %d store created", status)
		p.readBack("ServerUsername_remote_ref_wrapped_after_POST", created.Id)
		return
	}
	p.line("case ServerUsername_remote_ref_wrapped: POST -> HTTP %d %s", status, trimBody(body, 400))
}

// probeStorePasswordShapes: the top-level Password field (the store password) is a KeyfactorAPISecret, which can carry
// SecretValue or Provider+Parameters. The provider's store_password only ever sends SecretValue.
func (p *gh158Probe) probeStorePasswordShapes() {
	props := map[string]interface{}{"ServerUseSsl": "true", "KubeSecretType": "pkcs12", "CertificateDataFieldName": "pfx"}
	variants := []struct {
		name     string
		password interface{}
	}{
		{"Password_secretvalue", map[string]interface{}{"SecretValue": gh158Password}},
	}
	if p.remoteID != 0 {
		variants = append(variants, struct {
			name     string
			password interface{}
		}{"Password_remote_ref", map[string]interface{}{"Provider": p.remoteID, "Parameters": map[string]string{"Folder": "Root", "Object": "credential_name"}}})
	}
	for _, v := range variants {
		if !wanted(v.name) {
			continue
		}
		machine := fmt.Sprintf("tf-int-test-gh158-p-%d", time.Now().UnixNano()%1000000)
		status, body := p.do("POST", "CertificateStores", p.storeBody("", machine, "K8SPKCS12", props, v.password))
		var created struct{ Id string }
		if status >= 200 && status < 300 && json.Unmarshal(body, &created) == nil && created.Id != "" {
			p.stores = append(p.stores, created.Id)
			p.line("case %s: POST -> HTTP %d store created", v.name, status)
			p.readBack(v.name+"_after_POST", created.Id)
			continue
		}
		p.line("case %s: POST -> HTTP %d %s", v.name, status, trimBody(body, 400))
	}
}

// readBack GETs the store and says what it returns for the secret properties: Command never returns a secret, it
// returns the id of the stored secret. When that id is the instance of a PAM provider (a PAM reference), it prints the
// parameters Command kept for it.
func (p *gh158Probe) readBack(label, id string) {
	status, body := p.do("GET", "CertificateStores/"+id, nil)
	if status != 200 {
		p.line("readback %s: GET -> HTTP %d %s", label, status, trimBody(body, 200))
		return
	}
	var store struct {
		Properties string          `json:"Properties"`
		Password   json.RawMessage `json:"Password"`
	}
	if err := json.Unmarshal(body, &store); err != nil {
		p.line("readback %s: cannot parse the store: %v", label, err)
		return
	}
	var props map[string]interface{}
	_ = json.Unmarshal([]byte(store.Properties), &props)
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k != "ServerPassword" && k != "ServerUsername" {
			continue
		}
		p.line("readback %s: %s -> %s", label, k, p.describeSecret(props[k]))
	}
	if _, has := props["ServerPassword"]; !has {
		p.line("readback %s: ServerPassword is not in the returned Properties (keys: %s)", label, strings.Join(keys, ","))
	}
	if len(store.Password) > 0 && string(store.Password) != "null" {
		p.line("readback %s: Password -> %s", label, p.describeSecret(store.Password))
	}
}

// describeSecret describes a value Command returned for a secret without printing a secret: a GUID is looked up among
// the instances of the probe's PAM providers.
func (p *gh158Probe) describeSecret(v interface{}) string {
	if raw, ok := v.(json.RawMessage); ok {
		var any interface{}
		if json.Unmarshal(raw, &any) == nil {
			v = any
		}
	}
	switch val := v.(type) {
	case string:
		if gh158GUID.MatchString(val) {
			return "secret id " + p.instanceOf(val)
		}
		return fmt.Sprintf("string of %d characters (NOT a secret id)", len(val))
	case nil:
		return "null"
	default:
		if m, ok := val.(map[string]interface{}); ok {
			if managed, _ := m["IsManaged"].(bool); !managed {
				return fmt.Sprintf("ordinary secret (IsManaged=false ProviderId=%v InstanceGuid=%v SecretType=%v RemoteProviderName=%v)",
					m["ProviderId"], m["InstanceGuid"], m["SecretType"], m["RemoteProviderName"])
			}
		}
		return "PAM reference " + trimBody([]byte(mustJSON(val)), 1200)
	}
}

func (p *gh158Probe) instanceOf(guid string) string {
	for _, pair := range []struct {
		name string
		id   int
	}{{"remote", p.remoteID}, {"local", p.localID}} {
		if pair.id == 0 {
			continue
		}
		status, body := p.do("GET", fmt.Sprintf("PamProviders/%d", pair.id), nil)
		if status != 200 {
			continue
		}
		var prov struct {
			ProviderTypeParamValues []struct {
				Value             string `json:"Value"`
				InstanceGuid      string `json:"InstanceGuid"`
				ProviderTypeParam struct {
					Name     string `json:"Name"`
					DataType int    `json:"DataType"`
				} `json:"ProviderTypeParam"`
			} `json:"ProviderTypeParamValues"`
		}
		if json.Unmarshal(body, &prov) != nil {
			continue
		}
		var found []string
		for _, v := range prov.ProviderTypeParamValues {
			if strings.EqualFold(v.InstanceGuid, guid) {
				val := v.Value
				if v.ProviderTypeParam.DataType == 2 {
					val = "<secret>"
				}
				found = append(found, v.ProviderTypeParam.Name+"="+val)
			}
		}
		if len(found) > 0 {
			sort.Strings(found)
			return fmt.Sprintf("= an instance of the %s PAM provider %d with values %s", pair.name, pair.id, strings.Join(found, ","))
		}
	}
	return "(not an instance of a probe PAM provider: an ordinary stored secret)"
}

// cleanup deletes what the probe created and checks it is gone: stores first (a PAM provider in use cannot be deleted),
// then the providers. Command 26 can answer 204 to a delete without deleting, so every delete is verified by a GET.
func (p *gh158Probe) cleanup() {
	t := p.t
	for _, id := range p.stores {
		gone := false
		for attempt := 1; attempt <= 4 && !gone; attempt++ {
			status, body := p.do("DELETE", "CertificateStores/"+id, nil)
			if status != 204 && status != 200 && status != 404 {
				p.line("cleanup: DELETE store %s (attempt %d) -> HTTP %d %s", id, attempt, status, trimBody(body, 200))
			}
			time.Sleep(2 * time.Second)
			if st, _ := p.do("GET", "CertificateStores/"+id, nil); st == 404 {
				gone = true
			}
		}
		p.line("cleanup: store %s gone=%v", id, gone)
	}
	for _, id := range p.providers {
		gone := false
		for attempt := 1; attempt <= 4 && !gone; attempt++ {
			status, body := p.do("DELETE", fmt.Sprintf("PamProviders/%d", id), nil)
			if status != 204 && status != 200 && status != 404 {
				p.line("cleanup: DELETE PAM provider %d (attempt %d) -> HTTP %d %s", id, attempt, status, trimBody(body, 200))
			}
			time.Sleep(2 * time.Second)
			if st, _ := p.do("GET", fmt.Sprintf("PamProviders/%d", id), nil); st == 404 {
				gone = true
			}
		}
		p.line("cleanup: PAM provider %d gone=%v", id, gone)
		if !gone {
			t.Errorf("PAM provider %d was not deleted: delete it with make api-delete-pam-provider PAM_ID=%d", id, id)
		}
	}
}
