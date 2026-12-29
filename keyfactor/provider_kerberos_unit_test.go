package keyfactor

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-auth-client-go/auth_providers"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/iana/msgtype"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/iana/patype"
	"github.com/jcmturner/gokrb5/v8/keytab"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"
	"github.com/stretchr/testify/require"
)

// The tests in this file configure the provider for Kerberos/SPNEGO through
// the real provider.Configure, the way Terraform does, and check that the API
// requests of both client libraries (keyfactor-go-client and
// keyfactor-go-client-sdk v1 and v2) reach Command with a valid
// "Authorization: Negotiate" token.
//
// Everything runs offline. The KDC is a localhost fake that issues real
// tickets for a made-up realm, made with gokrb5 and throwaway in-memory keys.
// The Command server is an httptest TLS server behind gokrb5's server-side
// SPNEGO handler, so a request only gets through if its token verifies with
// the service key. The fakes follow the ones in keyfactor-go-client's
// v3/api/client_kerberos_test.go and keyfactor-auth-client-go's
// auth_providers/auth_kerberos_fakekdc_test.go.

const (
	krbTestRealm    = "TEST.GOKRB5"
	krbTestSPN      = "HTTP/command.test.gokrb5"
	krbTestUser     = "alice"
	krbTestPassword = "test-only-password"
	krbTestAPIPath  = "KeyfactorAPI"

	// krbTestMaxLoginsPerConfigure is the most AS exchanges one Configure may
	// make with password or keytab credentials: one for each Kerberos config
	// that is built, the provider's own credential check plus one each in
	// keyfactor-go-client, SDK v1 and SDK v2. More than that means a config
	// logs in more than once (a retry, or a login per request).
	krbTestMaxLoginsPerConfigure = 4
)

// isolateProviderKerberosEnv clears every environment variable that
// getServerConfig or keyfactor-auth-client-go's Kerberos validation would fall
// back to, and points the auth library's config file at a path that does not
// exist, so a developer's shell or ~/.keyfactor/command_config.json can't fill
// in or override test values.
func isolateProviderKerberosEnv(t *testing.T) {
	t.Helper()
	isolateProviderAuthEnv(t)
	unsetEnvForTest(t,
		auth_providers.EnvKeyfactorPort,
		auth_providers.EnvKeyfactorAuthProvider,
		auth_providers.EnvKeyfactorAuthProfile,
		auth_providers.EnvKeyfactorKrbUsername,
		auth_providers.EnvKeyfactorKrbPassword,
		auth_providers.EnvKeyfactorKrbRealm,
		auth_providers.EnvKeyfactorKrbKeytab,
		auth_providers.EnvKeyfactorKrbConfig,
		auth_providers.EnvKeyfactorKrbCCache,
		auth_providers.EnvKeyfactorKrbSPN,
		auth_providers.EnvKeyfactorKrbDisablePAFXFast,
	)
	t.Setenv(auth_providers.EnvKeyfactorConfigFile, filepath.Join(t.TempDir(), "no-command-config.json"))
}

// writeKrbTestConf writes a krb5.conf whose only KDC for krbTestRealm is
// kdcAddr, with DNS lookups off and TCP forced, so every KDC request is a TCP
// connection to kdcAddr.
func writeKrbTestConf(t *testing.T, kdcAddr string) string {
	t.Helper()
	conf := fmt.Sprintf(`[libdefaults]
  default_realm = %[1]s
  dns_lookup_kdc = false
  dns_lookup_realm = false
  udp_preference_limit = 1

[realms]
  %[1]s = {
    kdc = %[2]s
  }
`, krbTestRealm, kdcAddr)
	p := filepath.Join(t.TempDir(), "krb5.conf")
	require.NoError(t, os.WriteFile(p, []byte(conf), 0o600))
	return p
}

// writeKrbTestKeytab writes a keytab with one AES256 entry for user in
// krbTestRealm, derived from password.
func writeKrbTestKeytab(t *testing.T, user, password string) string {
	t.Helper()
	kt := keytab.New()
	require.NoError(t, kt.AddEntry(user, krbTestRealm, password, time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96))
	b, err := kt.Marshal()
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), user+".keytab")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	return p
}

// newKrbTestServiceKeytab returns the keytab of the Command service principal
// krbTestSPN. The fake KDC issues service tickets with it and the fake Command
// server verifies SPNEGO tokens with it.
func newKrbTestServiceKeytab(t *testing.T) *keytab.Keytab {
	t.Helper()
	kt := keytab.New()
	require.NoError(t, kt.AddEntry(krbTestSPN, krbTestRealm, "test-only-service-key", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96))
	return kt
}

// krbTestKDC is a localhost KDC for krbTestRealm that issues real tickets. It
// speaks the RFC 4120 TCP framing (a 4-byte big-endian length, then the
// message) and records every AS-REQ and TGS-REQ it reads.
//
// It doesn't ask for pre-authentication, so a login is exactly one AS-REQ.
// The AS-REP is encrypted with the key derived from clientPassword, so only a
// client with that password, or a keytab entry made from it, can decrypt it.
type krbTestKDC struct {
	addr           string
	clientPassword string
	krbtgtKT       *keytab.Keytab
	serviceKT      *keytab.Keytab

	mu        sync.Mutex
	asReqs    []messages.ASReq
	tgsReqs   int
	replyErrs []error
}

// startKrbTestKDC starts a krbTestKDC and stops it when the test ends. A reply
// the KDC failed to build fails the test then.
func startKrbTestKDC(t *testing.T, clientPassword string, serviceKT *keytab.Keytab) *krbTestKDC {
	t.Helper()
	krbtgtKT := keytab.New()
	require.NoError(t, krbtgtKT.AddEntry(
		"krbtgt/"+krbTestRealm, krbTestRealm, "test-only-krbtgt-key", time.Now(), 1, etypeID.AES256_CTS_HMAC_SHA1_96,
	))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err, "listen for the fake KDC")
	k := &krbTestKDC{
		addr:           l.Addr().String(),
		clientPassword: clientPassword,
		krbtgtKT:       krbtgtKT,
		serviceKT:      serviceKT,
	}
	var handlers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, aErr := l.Accept()
			if aErr != nil {
				return
			}
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				k.handle(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		handlers.Wait()
		k.mu.Lock()
		defer k.mu.Unlock()
		for _, rErr := range k.replyErrs {
			t.Errorf("fake KDC failed to build a reply: %v", rErr)
		}
	})
	return k
}

// handle reads one KDC request from conn, records it and writes the reply.
func (k *krbTestKDC) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var size [4]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return
	}
	n := binary.BigEndian.Uint32(size[:])
	if n == 0 || n > 1<<20 {
		return
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(conn, msg); err != nil {
		return
	}

	var (
		rep    []byte
		rErr   error
		asReq  messages.ASReq
		tgsReq messages.TGSReq
	)
	switch {
	case asReq.Unmarshal(msg) == nil:
		k.mu.Lock()
		k.asReqs = append(k.asReqs, asReq)
		k.mu.Unlock()
		rep, rErr = k.asRep(asReq)
	case tgsReq.Unmarshal(msg) == nil:
		k.mu.Lock()
		k.tgsReqs++
		k.mu.Unlock()
		rep, rErr = k.tgsRep(tgsReq)
	default:
		return
	}
	if rErr != nil {
		k.mu.Lock()
		k.replyErrs = append(k.replyErrs, rErr)
		k.mu.Unlock()
		return
	}
	out := make([]byte, 4, 4+len(rep))
	binary.BigEndian.PutUint32(out, uint32(len(rep)))
	_, _ = conn.Write(append(out, rep...))
}

// asRep issues a TGT for the AS-REQ's client.
func (k *krbTestKDC) asRep(req messages.ASReq) ([]byte, error) {
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(time.Hour)
	tgt, sessionKey, err := messages.NewTicket(
		req.ReqBody.CName, req.ReqBody.Realm,
		req.ReqBody.SName, req.ReqBody.Realm,
		types.NewKrbFlags(), k.krbtgtKT, etypeID.AES256_CTS_HMAC_SHA1_96, 1,
		now, now, end, end,
	)
	if err != nil {
		return nil, fmt.Errorf("AS-REP: failed to issue TGT: %w", err)
	}
	clientKey, _, err := crypto.GetKeyFromPassword(
		k.clientPassword, req.ReqBody.CName, req.ReqBody.Realm, etypeID.AES256_CTS_HMAC_SHA1_96, types.PADataSequence{},
	)
	if err != nil {
		return nil, fmt.Errorf("AS-REP: failed to derive client key: %w", err)
	}
	encPart, err := krbTestKDCRepEncPart(sessionKey, clientKey, keyusage.AS_REP_ENCPART, 1, req.ReqBody, now, end)
	if err != nil {
		return nil, fmt.Errorf("AS-REP: %w", err)
	}
	rep := messages.ASRep{KDCRepFields: messages.KDCRepFields{
		PVNO:    5,
		MsgType: msgtype.KRB_AS_REP,
		CRealm:  req.ReqBody.Realm,
		CName:   req.ReqBody.CName,
		Ticket:  tgt,
		EncPart: encPart,
	}}
	return rep.Marshal()
}

// tgsRep issues a service ticket for the TGS-REQ's service principal. It
// decrypts the TGT in the request's PA-TGS-REQ to get the session key the
// reply is encrypted with.
func (k *krbTestKDC) tgsRep(req messages.TGSReq) ([]byte, error) {
	var apReq messages.APReq
	found := false
	for _, pa := range req.PAData {
		if pa.PADataType == patype.PA_TGS_REQ {
			if err := apReq.Unmarshal(pa.PADataValue); err != nil {
				return nil, fmt.Errorf("TGS-REP: failed to unmarshal PA-TGS-REQ: %w", err)
			}
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("TGS-REP: TGS-REQ has no PA-TGS-REQ")
	}
	if err := apReq.Ticket.DecryptEncPart(k.krbtgtKT, nil); err != nil {
		return nil, fmt.Errorf("TGS-REP: failed to decrypt TGT: %w", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	end := now.Add(time.Hour)
	svcTkt, svcKey, err := messages.NewTicket(
		req.ReqBody.CName, req.ReqBody.Realm,
		req.ReqBody.SName, req.ReqBody.Realm,
		types.NewKrbFlags(), k.serviceKT, etypeID.AES256_CTS_HMAC_SHA1_96, 1,
		now, now, end, end,
	)
	if err != nil {
		return nil, fmt.Errorf("TGS-REP: failed to issue service ticket for %s: %w", req.ReqBody.SName.PrincipalNameString(), err)
	}
	encPart, err := krbTestKDCRepEncPart(
		svcKey, apReq.Ticket.DecryptedEncPart.Key, keyusage.TGS_REP_ENCPART_SESSION_KEY, 0, req.ReqBody, now, end,
	)
	if err != nil {
		return nil, fmt.Errorf("TGS-REP: %w", err)
	}
	rep := messages.TGSRep{KDCRepFields: messages.KDCRepFields{
		PVNO:    5,
		MsgType: msgtype.KRB_TGS_REP,
		CRealm:  req.ReqBody.Realm,
		CName:   req.ReqBody.CName,
		Ticket:  svcTkt,
		EncPart: encPart,
	}}
	return rep.Marshal()
}

// krbTestKDCRepEncPart builds and encrypts the enc-part of an AS-REP or
// TGS-REP that hands the client ticketKey for the ticket requested in body. It
// sets no flags, so gokrb5 doesn't look for an encrypted FAST reply.
func krbTestKDCRepEncPart(
	ticketKey, replyKey types.EncryptionKey,
	usage uint32, kvno int,
	body messages.KDCReqBody,
	start, end time.Time,
) (types.EncryptedData, error) {
	part := messages.EncKDCRepPart{
		Key:       ticketKey,
		LastReqs:  []messages.LastReq{{LRType: 0, LRValue: start}},
		Nonce:     body.Nonce,
		Flags:     types.NewKrbFlags(),
		AuthTime:  start,
		StartTime: start,
		EndTime:   end,
		RenewTill: end,
		SRealm:    body.Realm,
		SName:     body.SName,
	}
	b, err := part.Marshal()
	if err != nil {
		return types.EncryptedData{}, fmt.Errorf("failed to marshal enc-part: %w", err)
	}
	ed, err := crypto.GetEncryptedData(b, replyKey, usage, kvno)
	if err != nil {
		return types.EncryptedData{}, fmt.Errorf("failed to encrypt enc-part: %w", err)
	}
	return ed, nil
}

func (k *krbTestKDC) asReqCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.asReqs)
}

func (k *krbTestKDC) tgsReqCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.tgsReqs
}

func (k *krbTestKDC) recordedASReqs() []messages.ASReq {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]messages.ASReq(nil), k.asReqs...)
}

// startKrbTestCountingKDC listens on localhost and counts the connections it
// accepts, closing each one without answering. It shows whether a client
// tried to reach a KDC at all.
func startKrbTestCountingKDC(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err, "listen for the counting KDC")
	var count atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, aErr := l.Accept()
			if aErr != nil {
				return
			}
			count.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
	})
	return l.Addr().String(), &count
}

// krbTestRequest is one request the fake Command server received.
type krbTestRequest struct {
	path          string
	authorization string
}

// krbTestCommand is a fake Command server behind gokrb5's server-side SPNEGO
// handler. It records every request it receives (seen) and the paths of the
// requests whose "Authorization: Negotiate" token verified with the service
// key (authed). A request without a valid token gets a 401 and is not in
// authed.
type krbTestCommand struct {
	srv *httptest.Server
	// host is the hostname attribute for the provider: "127.0.0.1:<port>".
	host string
	// caPath is a PEM file with the server's self-signed certificate, for
	// command_ca_certificate.
	caPath string

	mu     sync.Mutex
	seen   []krbTestRequest
	authed []string
}

func startKrbTestCommand(t *testing.T, serviceKT *keytab.Keytab) *krbTestCommand {
	t.Helper()
	c := &krbTestCommand{}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.authed = append(c.authed, r.URL.Path)
		c.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/Status/Endpoints"):
			// The auth library checks its credentials with this request.
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-keyfactor-product-version", "25.5.0")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`["endpoint1"]`))
		case strings.HasSuffix(r.URL.Path, "/Status/HealthCheck"):
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}
	})
	spnegoHandler := spnego.SPNEGOKRB5Authenticate(inner, serviceKT)
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, krbTestRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization")})
		c.mu.Unlock()
		spnegoHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(c.srv.Close)

	c.host = strings.TrimPrefix(c.srv.URL, "https://")
	c.caPath = filepath.Join(t.TempDir(), "command-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.srv.Certificate().Raw})
	require.NoError(t, os.WriteFile(c.caPath, caPEM, 0o600))
	return c
}

func (c *krbTestCommand) snapshot() ([]krbTestRequest, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]krbTestRequest(nil), c.seen...), append([]string(nil), c.authed...)
}

// requireEveryRequestNegotiated checks that the server received at least one
// request, that every request carried "Authorization: Negotiate <token>", and
// that every token verified (each request reached the inner handler).
func (c *krbTestCommand) requireEveryRequestNegotiated(t *testing.T) {
	t.Helper()
	seen, authed := c.snapshot()
	require.NotEmpty(t, seen, "the fake Command server received no request")
	for i, r := range seen {
		require.Truef(t,
			strings.HasPrefix(r.authorization, "Negotiate ") && len(r.authorization) > len("Negotiate "),
			"request %d (%s): Authorization header = %q, want \"Negotiate <token>\"", i, r.path, r.authorization,
		)
	}
	require.Lenf(t, authed, len(seen),
		"%d of %d requests passed SPNEGO verification; requests seen: %v, verified: %v", len(authed), len(seen), seen, authed)
}

// countAuthed returns how many SPNEGO-verified requests had a path ending in
// suffix.
func (c *krbTestCommand) countAuthed(suffix string) int {
	_, authed := c.snapshot()
	n := 0
	for _, p := range authed {
		if strings.HasSuffix(p, suffix) {
			n++
		}
	}
	return n
}

// krbTestProviderConfig builds the provider configuration Terraform would send
// for the given attributes. Every other attribute is null.
func krbTestProviderConfig(t *testing.T, ctx context.Context, p *provider, attrs map[string]tftypes.Value) tfsdk.Config {
	t.Helper()
	schema, diags := p.GetSchema(ctx)
	require.False(t, diags.HasError(), "GetSchema diagnostics: %v", diags)
	objType, ok := schema.TerraformType(ctx).(tftypes.Object)
	require.True(t, ok, "provider schema type is %T, want tftypes.Object", schema.TerraformType(ctx))
	for name := range attrs {
		require.Containsf(t, objType.AttributeTypes, name, "attribute %q is not in the provider schema", name)
	}
	vals := make(map[string]tftypes.Value, len(objType.AttributeTypes))
	for name, typ := range objType.AttributeTypes {
		if v, set := attrs[name]; set {
			vals[name] = v
			continue
		}
		vals[name] = tftypes.NewValue(typ, nil)
	}
	return tfsdk.Config{Raw: tftypes.NewValue(objType, vals), Schema: schema}
}

func krbTestString(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
func krbTestBool(b bool) tftypes.Value     { return tftypes.NewValue(tftypes.Bool, b) }

// configureKrbTestProvider runs provider.Configure with attrs and returns the
// provider and the diagnostics.
func configureKrbTestProvider(t *testing.T, ctx context.Context, attrs map[string]tftypes.Value) (*provider, *tfsdk.ConfigureProviderResponse) {
	t.Helper()
	p := &provider{}
	resp := &tfsdk.ConfigureProviderResponse{}
	p.Configure(ctx, tfsdk.ConfigureProviderRequest{Config: krbTestProviderConfig(t, ctx, p, attrs)}, resp)
	for _, d := range resp.Diagnostics {
		t.Logf("Configure diagnostic (%s): %s: %s", d.Severity(), d.Summary(), d.Detail())
	}
	return p, resp
}

// krbTestWant is the Kerberos config every client library must end up with.
type krbTestWant struct {
	host, caPath                                      string
	username, password, realm, keytab, config, ccache string
	spn                                               string
	disablePAFXFast                                   bool
}

// requireLibraryKerberosConfigs checks that keyfactor-go-client and SDK v1 and
// v2 each hold a CommandAuthConfigKerberos with every Kerberos field the
// provider resolved. Those configs are built only from the Server config
// Configure hands to the libraries (the environment and config file are
// isolated), so this checks the hand-off field by field.
func requireLibraryKerberosConfigs(t *testing.T, p *provider, want krbTestWant) {
	t.Helper()
	require.True(t, p.configured, "provider is not marked configured")
	require.NotNil(t, p.client, "keyfactor-go-client client")
	require.NotNil(t, p.sdkClient, "SDK client")
	clients := []struct {
		name string
		auth interface{}
	}{
		{"keyfactor-go-client", p.client.AuthClient},
		{"SDK v1", p.sdkClient.V1.AuthClient},
		{"SDK v2", p.sdkClient.V2.AuthClient},
	}
	for _, c := range clients {
		k, ok := c.auth.(*auth_providers.CommandAuthConfigKerberos)
		require.Truef(t, ok, "%s auth config is %T, want *auth_providers.CommandAuthConfigKerberos", c.name, c.auth)
		checks := []struct {
			field     string
			got, want interface{}
		}{
			{"CommandHostName", k.CommandHostName, want.host},
			{"CommandAPIPath", k.CommandAPIPath, krbTestAPIPath},
			{"CommandCACert", k.CommandCACert, want.caPath},
			{"Username", k.Username, want.username},
			{"Password", k.Password, want.password},
			{"Realm", k.Realm, want.realm},
			{"KeytabPath", k.KeytabPath, want.keytab},
			{"ConfigPath", k.ConfigPath, want.config},
			{"CCachePath", k.CCachePath, want.ccache},
			{"SPN", k.SPN, want.spn},
			{"DisablePAFXFast", k.DisablePAFXFast, want.disablePAFXFast},
			{"GetServerConfig().AuthType", k.GetServerConfig().AuthType, "kerberos"},
		}
		for _, chk := range checks {
			require.Equalf(t, chk.want, chk.got, "%s: %s", c.name, chk.field)
		}
	}
}

// sendKrbTestRequestsThroughClients sends one request through each client
// library after Configure.
//
// The keyfactor-go-client request is sent with the http.Client its
// AuthClient hands out (the one api.Client.sendRequest uses) rather than
// through a go-client API method: sendRequest url.Parse()s the bare
// "host:port" hostname, which fails for an IP:port before any request is sent
// (see TestUnitProviderRequestTimeout_BoundsSDKAndGoClientRequests).
func sendKrbTestRequestsThroughClients(t *testing.T, ctx context.Context, p *provider, cmd *krbTestCommand) {
	t.Helper()
	hc, err := p.client.AuthClient.GetHttpClient()
	require.NoError(t, err, "keyfactor-go-client AuthClient.GetHttpClient")
	resp, err := hc.Get(cmd.srv.URL + "/" + krbTestAPIPath + "/Certificates")
	require.NoError(t, err, "keyfactor-go-client GET /Certificates")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "keyfactor-go-client GET /Certificates (401 means SPNEGO was rejected)")

	_, err = p.sdkClient.V1.StatusApi.NewGetStatusHealthCheckRequest(ctx).Execute()
	require.NoError(t, err, "SDK v1 GET /Status/HealthCheck")

	_, _, err = p.sdkClient.V2.SecurityRolesApi.NewGetSecurityRolesRequest(ctx).Execute()
	require.NoError(t, err, "SDK v2 GET /Security/Roles")

	require.Equal(t, 1, cmd.countAuthed("/Certificates"), "SPNEGO-verified keyfactor-go-client requests")
	require.Equal(t, 1, cmd.countAuthed("/Status/HealthCheck"), "SPNEGO-verified SDK v1 requests")
	require.Equal(t, 1, cmd.countAuthed("/Security/Roles"), "SPNEGO-verified SDK v2 requests")
}

// TestUnitProviderConfigure_Kerberos_PasswordAndKeytab configures the provider
// with Kerberos password and keytab credentials and checks that:
//
//   - Configure succeeds, and keyfactor-go-client and SDK v1 and v2 each hold
//     a Kerberos config with every field the provider resolved;
//   - every request Command receives, during Configure and through each client
//     library afterwards, carries a Negotiate token that verifies;
//   - Configure logs in to the KDC at most once per Kerberos config it builds
//     (krbTestMaxLoginsPerConfigure), and requests after Configure don't log in
//     or ask for service tickets again;
//   - kerberos_disable_pafxfast, and the KEYFACTOR_AUTH_KRB_DISABLE_PAFXFAST
//     environment variable, reach every AS-REQ the KDC receives. gokrb5 adds a
//     PA-REQ-ENC-PA-REP entry to every AS-REQ unless PA-FX-FAST is disabled.
//     A false attribute does not override the variable set to true, and an
//     explicit true is not turned off by the variable set to false.
func TestUnitProviderConfigure_Kerberos_PasswordAndKeytab(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	strPtr := func(s string) *string { return &s }
	cases := []struct {
		name   string
		keytab bool
		// disableAttr is kerberos_disable_pafxfast; nil leaves it unset.
		disableAttr *bool
		// disableEnv is KEYFACTOR_AUTH_KRB_DISABLE_PAFXFAST; nil leaves it unset.
		disableEnv   *string
		wantDisabled bool
	}{
		{name: "password", wantDisabled: false},
		{name: "password/kerberos_disable_pafxfast=false", disableAttr: boolPtr(false), wantDisabled: false},
		{name: "password/kerberos_disable_pafxfast=true", disableAttr: boolPtr(true), wantDisabled: true},
		{name: "keytab", keytab: true, wantDisabled: false},
		{name: "keytab/kerberos_disable_pafxfast=true", keytab: true, disableAttr: boolPtr(true), wantDisabled: true},
		{name: "password/env=true", disableEnv: strPtr("true"), wantDisabled: true},
		{name: "password/kerberos_disable_pafxfast=false/env=true", disableAttr: boolPtr(false), disableEnv: strPtr("true"), wantDisabled: true},
		{name: "password/kerberos_disable_pafxfast=true/env=false", disableAttr: boolPtr(true), disableEnv: strPtr("false"), wantDisabled: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateProviderKerberosEnv(t)
			if tc.disableEnv != nil {
				t.Setenv(auth_providers.EnvKeyfactorKrbDisablePAFXFast, *tc.disableEnv)
			}
			ctx := context.Background()
			serviceKT := newKrbTestServiceKeytab(t)
			kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
			cmd := startKrbTestCommand(t, serviceKT)
			krb5Conf := writeKrbTestConf(t, kdc.addr)

			want := krbTestWant{
				host:            cmd.host,
				caPath:          cmd.caPath,
				username:        krbTestUser,
				realm:           krbTestRealm,
				config:          krb5Conf,
				spn:             krbTestSPN,
				disablePAFXFast: tc.wantDisabled,
			}
			attrs := map[string]tftypes.Value{
				"hostname":               krbTestString(cmd.host),
				"api_path":               krbTestString(krbTestAPIPath),
				"command_ca_certificate": krbTestString(cmd.caPath),
				// Lower case: the auth library upper-cases the realm.
				"kerberos_realm":    krbTestString(strings.ToLower(krbTestRealm)),
				"kerberos_username": krbTestString(krbTestUser),
				"kerberos_config":   krbTestString(krb5Conf),
				// The service keytab only has this SPN. Derived from the host,
				// the SPN would be HTTP/127.0.0.1.
				"kerberos_spn": krbTestString(krbTestSPN),
			}
			if tc.keytab {
				want.keytab = writeKrbTestKeytab(t, krbTestUser, krbTestPassword)
				attrs["kerberos_keytab"] = krbTestString(want.keytab)
			} else {
				want.password = krbTestPassword
				attrs["kerberos_password"] = krbTestString(krbTestPassword)
			}
			if tc.disableAttr != nil {
				attrs["kerberos_disable_pafxfast"] = krbTestBool(*tc.disableAttr)
			}

			p, resp := configureKrbTestProvider(t, ctx, attrs)
			require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
			requireLibraryKerberosConfigs(t, p, want)

			logins := kdc.asReqCount()
			t.Logf("one Configure made %d AS exchanges and %d TGS exchanges; Command saw %d Status/Endpoints requests",
				logins, kdc.tgsReqCount(), cmd.countAuthed("/Status/Endpoints"))
			require.GreaterOrEqual(t, logins, 1, "Configure did not log in to the KDC")
			require.LessOrEqualf(t, logins, krbTestMaxLoginsPerConfigure,
				"Configure made %d AS exchanges, want at most one per Kerberos config built (%d)", logins, krbTestMaxLoginsPerConfigure)
			require.GreaterOrEqual(t, cmd.countAuthed("/Status/Endpoints"), 1,
				"Configure did not check its credentials against Command's Status/Endpoints")
			tgsAfterConfigure := kdc.tgsReqCount()

			sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
			cmd.requireEveryRequestNegotiated(t)
			require.Equal(t, logins, kdc.asReqCount(), "requests after Configure logged in to the KDC again")
			require.Equal(t, tgsAfterConfigure, kdc.tgsReqCount(),
				"requests after Configure asked the KDC for a service ticket again instead of using the cached one")

			for i, req := range kdc.recordedASReqs() {
				got := req.PAData.Contains(patype.PA_REQ_ENC_PA_REP)
				require.Equalf(t, !tc.wantDisabled, got,
					"AS-REQ %d of %d carries PA-REQ-ENC-PA-REP = %t, want %t (PA-FX-FAST disabled = %t)",
					i+1, logins, got, !tc.wantDisabled, tc.wantDisabled)
			}
		})
	}
}

// TestUnitProviderConfigure_Kerberos_CCache configures the provider with only a
// Kerberos credential cache (no realm, username or password) and checks that
// Configure succeeds without contacting the KDC, using the service ticket in
// the cache, and that every request through each client library carries a
// Negotiate token that verifies.
func TestUnitProviderConfigure_Kerberos_CCache(t *testing.T) {
	isolateProviderKerberosEnv(t)
	ctx := context.Background()

	now := time.Now()
	start, end := now.Add(-time.Minute), now.Add(time.Hour)
	clientName := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, krbTestUser)
	serviceKT := newKrbTestServiceKeytab(t)
	krbtgt := "krbtgt/" + krbTestRealm
	kdcKT := keytab.New()
	require.NoError(t, kdcKT.AddEntry(krbtgt, krbTestRealm, "test-only-krbtgt-key", now, 1, etypeID.AES256_CTS_HMAC_SHA1_96))
	tgt, tgtKey := newKrbTestTicket(t, kdcKT, clientName, types.NewPrincipalName(nametype.KRB_NT_SRV_INST, krbtgt), start, end)
	svcTkt, svcKey := newKrbTestTicket(t, serviceKT, clientName, types.NewPrincipalName(nametype.KRB_NT_SRV_INST, krbTestSPN), start, end)
	ccachePath := writeKrbTestCCache(t, clientName, []krbTestCCacheEntry{
		{ticket: tgt, sessionKey: tgtKey, start: start, end: end},
		{ticket: svcTkt, sessionKey: svcKey, start: start, end: end},
	})

	kdcAddr, kdcConns := startKrbTestCountingKDC(t)
	krb5Conf := writeKrbTestConf(t, kdcAddr)
	cmd := startKrbTestCommand(t, serviceKT)

	p, resp := configureKrbTestProvider(t, ctx, map[string]tftypes.Value{
		"hostname":               krbTestString(cmd.host),
		"api_path":               krbTestString(krbTestAPIPath),
		"command_ca_certificate": krbTestString(cmd.caPath),
		"kerberos_ccache":        krbTestString(ccachePath),
		"kerberos_config":        krbTestString(krb5Conf),
		"kerberos_spn":           krbTestString(krbTestSPN),
	})
	require.False(t, resp.Diagnostics.HasError(), "Configure failed: %v", resp.Diagnostics)
	requireLibraryKerberosConfigs(t, p, krbTestWant{
		host:   cmd.host,
		caPath: cmd.caPath,
		config: krb5Conf,
		ccache: ccachePath,
		spn:    krbTestSPN,
	})
	require.GreaterOrEqual(t, cmd.countAuthed("/Status/Endpoints"), 1,
		"Configure did not check its credentials against Command's Status/Endpoints")

	sendKrbTestRequestsThroughClients(t, ctx, p, cmd)
	cmd.requireEveryRequestNegotiated(t)
	require.Zero(t, kdcConns.Load(), "a ccache with a valid service ticket must not contact the KDC")
}

// TestUnitProviderConfigure_Kerberos_BadPasswordLogsInOnce checks that a
// Kerberos password the KDC's reply can't be decrypted with fails Configure
// with an error after exactly one AS exchange: the provider's own credential
// check fails first, and Configure stops there instead of letting the client
// libraries (and Configure's connection retries) log in again. Repeated failed
// logins can lock an Active Directory account. (A real KDC answers a wrong
// password with KDC_ERR_PREAUTH_FAILED; this fake doesn't ask for
// pre-authentication, so the client fails to decrypt the AS-REP instead.)
func TestUnitProviderConfigure_Kerberos_BadPasswordLogsInOnce(t *testing.T) {
	isolateProviderKerberosEnv(t)
	ctx := context.Background()
	serviceKT := newKrbTestServiceKeytab(t)
	kdc := startKrbTestKDC(t, krbTestPassword, serviceKT)
	cmd := startKrbTestCommand(t, serviceKT)

	p, resp := configureKrbTestProvider(t, ctx, map[string]tftypes.Value{
		"hostname":               krbTestString(cmd.host),
		"api_path":               krbTestString(krbTestAPIPath),
		"command_ca_certificate": krbTestString(cmd.caPath),
		"kerberos_realm":         krbTestString(krbTestRealm),
		"kerberos_username":      krbTestString(krbTestUser),
		"kerberos_password":      krbTestString("test-only-wrong-password"),
		"kerberos_config":        krbTestString(writeKrbTestConf(t, kdc.addr)),
		"kerberos_spn":           krbTestString(krbTestSPN),
	})
	require.True(t, resp.Diagnostics.HasError(), "Configure succeeded with a wrong Kerberos password")
	require.False(t, p.configured, "provider is marked configured after a failed Kerberos login")
	require.Equal(t, 1, kdc.asReqCount(), "AS exchanges for one Configure with a wrong password")
	seen, _ := cmd.snapshot()
	require.Empty(t, seen, "Command was contacted although the Kerberos login failed")
}

// newKrbTestTicket issues a ticket for sname, encrypted with sname's key from
// kt, the way a KDC would. It returns the ticket and its session key.
func newKrbTestTicket(
	t *testing.T,
	kt *keytab.Keytab,
	client, sname types.PrincipalName,
	start, end time.Time,
) (messages.Ticket, types.EncryptionKey) {
	t.Helper()
	tkt, key, err := messages.NewTicket(
		client, krbTestRealm,
		sname, krbTestRealm,
		types.NewKrbFlags(),
		kt,
		etypeID.AES256_CTS_HMAC_SHA1_96,
		1,
		start, start, end, end,
	)
	require.NoErrorf(t, err, "create test ticket for %s", sname.PrincipalNameString())
	return tkt, key
}

// krbTestCCacheEntry is one credential for writeKrbTestCCache.
type krbTestCCacheEntry struct {
	ticket     messages.Ticket
	sessionKey types.EncryptionKey
	start      time.Time
	end        time.Time
}

// writeKrbTestCCache writes an MIT credential cache (file format version 4, as
// parsed by gokrb5's credentials.CCache.Unmarshal) with client@krbTestRealm as
// the default principal and one credential per entry. gokrb5 has no ccache
// writer, so the test writes the documented binary layout itself:
// https://web.mit.edu/kerberos/krb5-latest/doc/formats/ccache_file_format.html
func writeKrbTestCCache(t *testing.T, client types.PrincipalName, entries []krbTestCCacheEntry) string {
	t.Helper()
	var b bytes.Buffer
	be := binary.BigEndian
	w16 := func(v uint16) { _ = binary.Write(&b, be, v) }
	w32 := func(v uint32) { _ = binary.Write(&b, be, v) }
	wData := func(d []byte) {
		w32(uint32(len(d)))
		b.Write(d)
	}
	wPrincipal := func(p types.PrincipalName, r string) {
		w32(uint32(p.NameType))
		w32(uint32(len(p.NameString)))
		wData([]byte(r))
		for _, c := range p.NameString {
			wData([]byte(c))
		}
	}

	b.Write([]byte{5, 4}) // file format version 0x0504
	w16(0)                // header length: no header fields
	wPrincipal(client, krbTestRealm)
	for _, e := range entries {
		tb, err := e.ticket.Marshal()
		require.NoErrorf(t, err, "marshal ticket for %s", e.ticket.SName.PrincipalNameString())
		wPrincipal(client, krbTestRealm)
		wPrincipal(e.ticket.SName, e.ticket.Realm)
		w16(uint16(e.sessionKey.KeyType))
		wData(e.sessionKey.KeyValue)
		w32(uint32(e.start.Unix())) // authtime
		w32(uint32(e.start.Unix())) // starttime
		w32(uint32(e.end.Unix()))   // endtime
		w32(uint32(e.end.Unix()))   // renew_till
		b.WriteByte(0)              // is_skey
		w32(0)                      // ticket flags
		w32(0)                      // address count
		w32(0)                      // authdata count
		wData(tb)                   // ticket
		wData(nil)                  // second ticket
	}

	p := filepath.Join(t.TempDir(), "krb5cc_test")
	require.NoError(t, os.WriteFile(p, b.Bytes(), 0o600))
	return p
}
