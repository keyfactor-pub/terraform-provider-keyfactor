package keyfactor

// Regression test for keyfactor_certificate ImportState and command_request_id.
//
// ImportState read the certificate's request ID only on the branch that encodes the PEM from the certificate
// record (leafPEM == ""), so an import that recovered or downloaded the certificate, the usual case, left
// command_request_id null even though Command reports it. This is the same pattern as the owner_role_name bug
// fixed for the owner: the value belongs to the certificate record, whichever way the certificate itself was
// obtained.

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"testing"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const importRequestIDTestValue = 4242

func TestUnitCertificateImport_PopulatesCommandRequestIDOnEveryPath(t *testing.T) {
	for _, tc := range []struct {
		name          string
		hasPrivateKey bool
	}{
		{"key recovered (PFX-enrolled)", true},
		{"certificate downloaded (CSR-enrolled)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restorePFXPasswordFormatGlobals(t)

			const cn = "tf-requestid-import.example.com"
			root, intermediate, leaf, leafKey := buildSANLeaf(t, cn)
			pfxDER, err := pkcs12.Encode(rand.Reader, leafKey, leaf, []*x509.Certificate{intermediate, root}, "otp-password")
			require.NoError(t, err)
			certGetResp := api.GetCertificateResponse{
				Id:            204,
				HasPrivateKey: tc.hasPrivateKey,
				ContentBytes:  base64.StdEncoding.EncodeToString(leaf.Raw),
				KeyAlgorithm:  "RSA",
				KeySizeInBits: 2048,
				CertRequestId: importRequestIDTestValue,
				SerialNumber:  leaf.SerialNumber.String(),
			}
			srv := newImportSANsMockServer(t, certGetResp, pfxDER, leaf, intermediate, root)
			defer srv.Close()
			r := resourceCommandCertificate{p: provider{configured: true, client: newImportSANsMockClient(t, srv)}}

			ctx := context.Background()
			schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "%v", d)
			resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
			r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "204"}, resp)
			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

			var imported CommandCertificate
			require.False(t, resp.State.Get(ctx, &imported).HasError())
			assert.Equal(t, types.Int64{Value: importRequestIDTestValue}, imported.RequestId,
				"import reports the request ID Command holds for the certificate")

			// command_request_id is Computed only, so a config can never disagree with it; the plan after the
			// import must carry the imported value forward rather than propose a change to it.
			p := planCertificate(t, &imported, types.String{Null: true}, nil)
			var planned, prior map[string]tftypes.Value
			require.NoError(t, p.planned.As(&planned))
			require.NoError(t, p.prior.As(&prior))
			assert.True(t, planned["command_request_id"].Equal(prior["command_request_id"]),
				"the plan after import must not change command_request_id: %s -> %s",
				prior["command_request_id"], planned["command_request_id"])
		})
	}
}

// The mock in the test above cannot decrypt the keystore the provider asks Command to protect with its own
// one-time password, so for a PFX-enrolled certificate the recovery there falls through to encoding the PEM from
// the certificate record, the one path that used to read the request ID. This variant answers the recovery with a
// keystore protected by the password it was sent, so the certificate really is recovered, which is the path that
// left command_request_id null.
func TestUnitCertificateImport_RecoveredCertificateReportsCommandRequestID(t *testing.T) {
	restorePFXPasswordFormatGlobals(t)

	f := newFakeCertLookupCommand(t)
	f.adjustGet = func(r *api.GetCertificateResponse) {
		r.HasPrivateKey = true
		r.CertRequestId = importRequestIDTestValue
	}
	r := resourceCommandCertificate{p: provider{configured: true, client: newTemplateTestClient(f.server(t))}}

	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)
	resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
	r.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "7"}, resp)
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
	require.Equal(t, 1, f.recoveries, "the certificate is recovered, not encoded from the certificate record")

	var imported CommandCertificate
	require.False(t, resp.State.Get(ctx, &imported).HasError())
	assert.Equal(t, types.Int64{Value: importRequestIDTestValue}, imported.RequestId)
}
