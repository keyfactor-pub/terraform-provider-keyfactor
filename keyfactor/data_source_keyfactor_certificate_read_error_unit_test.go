package keyfactor

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unreadableCommand is a Command that fails every certificate lookup with a 503 and records every request it
// receives, so a test can see what the data source does after the failed read.
type unreadableCommand struct {
	mu       sync.Mutex
	requests []string
}

func (c *unreadableCommand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"Message":"service unavailable"}`))
}

func (c *unreadableCommand) recoveryRequests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.requests {
		if strings.Contains(r, "/Certificates/Recover") {
			out = append(out, r)
		}
	}
	return out
}

// readCertificateDataSource runs the keyfactor_certificate data source Read for the given id against command.
func readCertificateDataSource(t *testing.T, command http.Handler, id string) diag.Diagnostics {
	t.Helper()
	ctx := context.Background()
	schema, d := dataSourceCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	nullStr := types.String{Null: true}
	nullList := types.List{Null: true, ElemType: types.StringType}
	cfg := DataCommandCertificate{
		TfId:                nullStr,
		ID:                  types.String{Value: id},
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
	req := tfsdk.ReadDataSourceRequest{Config: tfsdk.Config{Schema: schema, Raw: stateWith(t, schema, cfg).Raw}}
	resp := &tfsdk.ReadDataSourceResponse{State: emptyState(ctx, schema)}
	res := dataSourceCertificate{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
	require.NotPanics(t, func() { res.Read(ctx, req, resp) })
	return resp.Diagnostics
}

func errorDiagnostics(d diag.Diagnostics) []diag.Diagnostic {
	var out []diag.Diagnostic
	for _, x := range d {
		if x.Severity() == diag.SeverityError {
			out = append(out, x)
		}
	}
	return out
}

// A failed certificate read (here a 503) is the one error the data source reports. It used to carry on and try to
// recover the private key for a certificate it had not read: with an id that is not a number that sent certificate
// ID 0 to the client, which added a second, unrelated error ("certID, thumbprint, or serial number AND issuer DN
// required").
func TestUnitDataSourceCertificate_FailedReadIsTheOnlyError(t *testing.T) {
	for name, id := range map[string]string{
		"thumbprint id": "0A1B2C3D4E5F60718293A4B5C6D7E8F901234567",
		"numeric id":    "7",
	} {
		t.Run(name, func(t *testing.T) {
			command := &unreadableCommand{}
			errs := errorDiagnostics(readCertificateDataSource(t, command, id))

			require.Len(t, errs, 1, "exactly one error is expected, got %v", errs)
			assert.Contains(t, errs[0].Detail(), "Could not retrieve certificate")
			assert.NotContains(t, errs[0].Detail(), "AND issuer DN required")
			assert.Empty(t, command.recoveryRequests(), "no key recovery may be attempted for a certificate that was not read")
		})
	}
}
