package keyfactor

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitResolveDataSourceCertificateFormat(t *testing.T) {
	cases := []struct {
		in          string
		wantRequest string
		wantOutput  string
		wantOK      bool
	}{
		{"", "PFX", "PEM", true}, // unset: recover as PFX, populate the PEM attributes
		{"PEM", "PEM", "PEM", true},
		{"pem", "PEM", "PEM", true},
		{"Pem", "PEM", "PEM", true},
		{"PFX", "PFX", "PFX", true},
		{"pfx", "PFX", "PFX", true},
		{"Pfx", "PFX", "PFX", true},
		{"JKS", "JKS", "JKS", true},
		{"jks", "JKS", "JKS", true},
		{"ZIP", "ZIP", "ZIP", true},
		{"zip", "ZIP", "ZIP", true},
		{"STORE", "PEM", "PEM", true}, // internal value: behaves as PEM
		{"store", "PEM", "PEM", true},
		{" pfx ", "PFX", "PFX", true},
		{"TXT", "", "", false},
		{"PKCS12", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			request, output, ok := resolveDataSourceCertificateFormat(tc.in)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.wantRequest, request)
			assert.Equal(t, tc.wantOutput, output)
		})
	}
}

// fakeCertLookupCommand stands in for Command for the certificate data source: it serves the certificate
// and, for a recovery, a PFX encrypted with the password it was sent, recording that password and the
// requested format.
type fakeCertLookupCommand struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey

	// adjustGet, when set, edits the GET /Certificates/{id} response the fake serves (its template name,
	// request ID, ...), on top of the defaults.
	adjustGet func(*api.GetCertificateResponse)

	// emptyKeystore makes a recovery answer with no keystore data (nothing for Command to recover).
	emptyKeystore bool

	// noPrivateKey makes a recovery fail the way Command does when it holds no private key for the certificate
	// (key retention off, a CSR-enrolled certificate): a 404 with Command's message, as recorded in the
	// certificate_resource_csr_rootfirst cassette.
	noPrivateKey bool

	mu          sync.Mutex
	recoveries  int
	password    string
	formatAsked string
}

func newFakeCertLookupCommand(t *testing.T) *fakeCertLookupCommand {
	t.Helper()
	return newFakeCertLookupCommandValidity(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
}

// newFakeCertLookupCommandValidity is newFakeCertLookupCommand with a certificate valid between notBefore and notAfter.
func newFakeCertLookupCommandValidity(t *testing.T, notBefore, notAfter time.Time) *fakeCertLookupCommand {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "lookup.example.com"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     []string{"lookup.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &fakeCertLookupCommand{cert: cert, key: key}
}

func (f *fakeCertLookupCommand) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Certificates/Recover"):
			var body struct{ Password string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.recoveries++
			f.password = body.Password
			f.formatAsked = r.Header.Get("x-certificateformat")
			f.mu.Unlock()
			if f.noPrivateKey {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"ErrorCode":"0xA0110002","Message":"No private key could be found for the given certificate."}`))
				return
			}
			if f.emptyKeystore {
				_ = json.NewEncoder(w).Encode(map[string]string{"PFX": "", "FileName": "cert"})
				return
			}
			pfx, err := pkcs12.Encode(rand.Reader, f.key, f.cert, nil, body.Password)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"PFX": base64.StdEncoding.EncodeToString(pfx), "FileName": "cert"})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/Certificates/"):
			resp := api.GetCertificateResponse{
				Id:           7,
				Thumbprint:   "AABBCC",
				SerialNumber: "42",
				ContentBytes: base64.StdEncoding.EncodeToString(f.cert.Raw),
			}
			if f.adjustGet != nil {
				f.adjustGet(&resp)
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"Message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// lookup runs the data source Read for certificate 7 with the given certificate_format and key_password
// ("" for unset) and returns the response and the resulting state.
func (f *fakeCertLookupCommand) lookup(t *testing.T, format, keyPassword string) (*tfsdk.ReadDataSourceResponse, DataCommandCertificate) {
	t.Helper()

	// The provider sets these when it is configured; the unit tests do not configure it.
	oldLen, oldDigits, oldSpecial, oldUpper := PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases
	PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases = DEFAULT_PFX_PASSWORD_LEN, DEFAULT_PFX_PASSWORD_NUMBER_COUNT, DEFAULT_PFX_PASSWORD_SPECIAL_CHAR_COUNT, DEFAULT_PFX_PASSWORD_UPPER_COUNT
	t.Cleanup(func() {
		PFXPasswordLength, PFXPasswordDigits, PFXPasswordSpecialChars, PFXPasswordUpperCases = oldLen, oldDigits, oldSpecial, oldUpper
	})

	ctx := context.Background()
	schema, d := dataSourceCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	nullStr := types.String{Null: true}
	nullList := types.List{Null: true, ElemType: types.StringType}
	cfg := DataCommandCertificate{
		TfId:                nullStr,
		ID:                  types.String{Value: "7"},
		CSR:                 nullStr,
		FriendlyName:        nullStr,
		UseCNAsFriendlyName: types.Bool{Null: true},
		CommonName:          nullStr, Locality: nullStr, State: nullStr, Country: nullStr, Organization: nullStr, OrganizationalUnit: nullStr,
		DNSSANs: nullList, IPSANs: nullList, URISANs: nullList,
		SerialNumber: nullStr, IssuerDN: nullStr, Thumbprint: nullStr,
		PEM: nullStr, PEMCACert: nullStr, PEMChain: nullStr, PFX: nullStr, JKS: nullStr, Zip: nullStr,
		PrivateKey: nullStr, KeyPassword: nullStr, EnrollmentPassword: nullStr,
		CertificateFormat:    nullStr,
		CertificateAuthority: nullStr, CertificateTemplate: nullStr,
		RequestId: types.Int64{Null: true}, CertificateId: types.Int64{Null: true},
		Metadata:          types.Map{Null: true, ElemType: types.StringType},
		CollectionId:      types.Int64{Null: true},
		ExpiryWarningDays: types.Int64{Null: true},
		IsExpired:         types.Bool{Null: true}, IsRevoked: types.Bool{Null: true}, IsPendingRevocation: types.Bool{Null: true},
		OwnerRoleName: nullStr, EnrollmentPattern: nullStr, RevocationEffDate: nullStr,
		NotBefore: nullStr, NotAfter: nullStr,
		KeyType: nullStr, KeySize: types.Int64{Null: true}, Curve: nullStr,
	}
	if format != "" {
		cfg.CertificateFormat = types.String{Value: format}
	}
	if keyPassword != "" {
		cfg.KeyPassword = types.String{Value: keyPassword}
	}

	req := tfsdk.ReadDataSourceRequest{Config: tfsdk.Config{Schema: schema, Raw: stateWith(t, schema, cfg).Raw}}
	resp := &tfsdk.ReadDataSourceResponse{State: emptyState(ctx, schema)}
	res := dataSourceCertificate{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}
	require.NotPanics(t, func() { res.Read(ctx, req, resp) })

	var out DataCommandCertificate
	if !resp.Diagnostics.HasError() {
		require.False(t, resp.State.Get(ctx, &out).HasError())
	}
	return resp, out
}

func isSet(s types.String) bool { return !s.Null && !s.Unknown && s.Value != "" }

// certificate_format is case-insensitive, like the resource's: a lower-case value used to fail the
// validation (and, because the error did not stop the read, still fell into a mixed-case switch arm).
func TestUnitDataSourceCertificate_FormatIsCaseInsensitive(t *testing.T) {
	for _, format := range []string{"pfx", "Pfx", "PFX"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, out := f.lookup(t, format, "")

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, "PFX", f.formatAsked, "Command is asked for the upper-case format")
			assert.True(t, isSet(out.PFX), "the pfx attribute must be populated")
			assert.Equal(t, format, out.CertificateFormat.Value, "the configured value is kept as written")
			assert.False(t, isSet(out.PEM), "only the requested format is populated")
		})
	}

	for _, format := range []string{"jks", "zip"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, out := f.lookup(t, format, "")

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, strings.ToUpper(format), f.formatAsked)
			if format == "jks" {
				assert.True(t, isSet(out.JKS))
			} else {
				assert.True(t, isSet(out.Zip))
			}
		})
	}

	t.Run("pem", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.lookup(t, "pem", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, "PEM", f.formatAsked)
		assert.True(t, isSet(out.PEM))
		assert.True(t, isSet(out.PEMChain))
		assert.True(t, isSet(out.PrivateKey), "the private key is recovered with the PEM format")
	})
}

func TestUnitDataSourceCertificate_InvalidFormatIsAnErrorAndNothingIsRecovered(t *testing.T) {
	for _, format := range []string{"TXT", "pkcs12"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, _ := f.lookup(t, format, "")

			require.True(t, resp.Diagnostics.HasError())
			assert.Contains(t, resp.Diagnostics[0].Detail(), "is not valid")
			assert.Contains(t, resp.Diagnostics[0].Detail(), "PFX, PEM, JKS, ZIP, STORE")
			assert.Zero(t, f.recoveries, "no recovery is requested for an invalid format")
			assert.True(t, resp.State.Raw.IsNull(), "no state is written")
		})
	}
}

// STORE is treated as PEM, as the resource's effectiveCertificateFormat does: it used to populate none of the
// certificate, chain, private key or keystore attributes.
func TestUnitDataSourceCertificate_StoreIsTreatedAsPEM(t *testing.T) {
	for _, format := range []string{"STORE", "store"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			resp, out := f.lookup(t, format, "")

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, "PEM", f.formatAsked, "STORE is requested as PEM")
			assert.True(t, isSet(out.PEM), "certificate_pem")
			assert.True(t, isSet(out.PEMCACert) || isSet(out.PEMChain), "chain attributes")
			assert.True(t, isSet(out.PEMChain), "certificate_chain")
			assert.True(t, isSet(out.PrivateKey), "private_key")
			assert.Equal(t, format, out.CertificateFormat.Value)
		})
	}
}

// With no certificate_format the PEM attributes are populated, as before (recovered through PFX).
func TestUnitDataSourceCertificate_UnsetFormatPopulatesPEM(t *testing.T) {
	f := newFakeCertLookupCommand(t)
	resp, out := f.lookup(t, "", "")

	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.Equal(t, "PFX", f.formatAsked)
	assert.True(t, isSet(out.PEM))
	assert.True(t, isSet(out.PrivateKey))
	assert.False(t, isSet(out.PFX))
}

// The password that protects the recovered keystore must be the one reported as enrollment_password. When
// key_password was not set the recovery used a second, unrelated generated password, so the reported one
// could not open the PFX.
func TestUnitDataSourceCertificate_EnrollmentPasswordOpensTheRecoveredKeystore(t *testing.T) {
	t.Run("generated password", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.lookup(t, "PFX", "")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		require.NotEmpty(t, f.password)
		assert.Equal(t, f.password, out.EnrollmentPassword.Value,
			"enrollment_password must be the password the keystore was recovered with")

		// And it really opens the PFX the data source returned.
		pfxDER, err := base64.StdEncoding.DecodeString(out.PFX.Value)
		require.NoError(t, err)
		key, cert, err := pkcs12.Decode(pfxDER, out.EnrollmentPassword.Value)
		require.NoError(t, err, "the reported enrollment_password must open the returned PFX")
		assert.NotNil(t, key)
		assert.Equal(t, "lookup.example.com", cert.Subject.CommonName)
	})

	t.Run("configured key_password", func(t *testing.T) {
		f := newFakeCertLookupCommand(t)
		resp, out := f.lookup(t, "PFX", "My-Own-Passw0rd!")

		require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
		assert.Equal(t, "My-Own-Passw0rd!", f.password)
		assert.Equal(t, "My-Own-Passw0rd!", out.EnrollmentPassword.Value)
	})
}

// csr is deprecated: Command does not return a certificate's CSR when it is looked up, so it is always null.
func TestUnitDataSourceCertificate_CSRIsDeprecatedAndAlwaysNull(t *testing.T) {
	schema, d := dataSourceCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError())
	csr, ok := schema.Attributes["csr"]
	require.True(t, ok, "csr stays in the schema so existing references keep working")
	assert.True(t, csr.Computed)
	assert.NotEmpty(t, csr.DeprecationMessage)
	assert.Contains(t, csr.Description, "always null")
	assert.Contains(t, csr.DeprecationMessage, "always null")

	f := newFakeCertLookupCommand(t)
	resp, out := f.lookup(t, "", "")
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	assert.True(t, out.CSR.Null, "csr must be null")

	// The documented format behaviour matches the code.
	format := schema.Attributes["certificate_format"].Description
	assert.NotContains(t, format, "upper case", "the value is not case-sensitive any more")
	assert.Contains(t, format, "not case-sensitive")
	assert.Contains(t, format, "behaves the same as `PEM`")
	assert.NotContains(t, format, "returns none of")
}

// The recovered certificate in PEM is the fake's certificate.
func TestUnitDataSourceCertificate_PEMMatchesTheCertificate(t *testing.T) {
	f := newFakeCertLookupCommand(t)
	resp, out := f.lookup(t, "PEM", "")
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	block, _ := pem.Decode([]byte(out.PEM.Value))
	require.NotNil(t, block)
	assert.Equal(t, f.cert.Raw, block.Bytes)
}

// When Command returns no keystore data the pfx, jks or zip attribute is null, and enrollment_password must
// not report the password that was generated for the recovery: it protects nothing that is returned. The
// keystore branches only checked that the recovered data was not nil, so an empty keystore was reported
// as null alongside a generated password, as the resource's `*rawData != ""` guard already prevents.
//
// Only ZIP can be exercised: keyfactor-go-client's RecoverCertificate dereferences a nil error (and panics)
// when the PFX field of the response is empty for the PFX and JKS formats, before it returns the empty data,
// so those two guards cannot be reached through the client.
func TestUnitDataSourceCertificate_EmptyKeystoreReportsNoPassword(t *testing.T) {
	for _, format := range []string{"ZIP"} {
		t.Run(format, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			f.emptyKeystore = true
			resp, out := f.lookup(t, format, "")

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, 1, f.recoveries, "the keystore was requested")
			assert.False(t, isSet(out.PFX), "pfx")
			assert.False(t, isSet(out.JKS), "jks")
			assert.False(t, isSet(out.Zip), "zip")
			assert.True(t, out.EnrollmentPassword.Null, "no generated password is reported with a null keystore")
		})
	}
}
