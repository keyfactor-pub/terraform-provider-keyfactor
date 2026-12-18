package keyfactor

// Regression tests for keyfactor_certificate Read and ImportState after a failed certificate GET (here a 503).
//
// Both logged a warning and carried on to recover or download a certificate that had not been read, which added
// unrelated errors on top of the real one (and, for an id that is not a number, sent certificate ID 0 to the
// client); ImportState could also reach a dereference of the missing certificate record. The failed read is now
// the only error, and no recovery request is made.

import (
	"context"
	"strings"
	"testing"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requireOnlyTheReadError(t *testing.T, diags diag.Diagnostics, command *unreadableCommand) {
	t.Helper()
	errs := errorDiagnostics(diags)
	require.Len(t, errs, 1, "exactly one error is expected, got %v", errs)
	assert.Contains(t, errs[0].Detail(), "Could not retrieve certificate")
	assert.NotContains(t, errs[0].Detail(), "AND issuer DN required")
	assert.Empty(t, command.recoveryRequests(), "no key recovery may be attempted for a certificate that was not read")
	assert.Empty(t, command.downloadRequests(), "no download may be attempted for a certificate that was not read")
}

func TestUnitCertificateResourceRead_FailedGetIsTheOnlyError(t *testing.T) {
	for name, id := range map[string]string{
		"numeric id":    "7",
		"thumbprint id": "0A1B2C3D4E5F60718293A4B5C6D7E8F901234567",
	} {
		t.Run(name, func(t *testing.T) {
			useDefaultPFXPasswordPolicy(t)
			ctx := context.Background()
			schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "%v", d)

			prior := certResourceState("PEM", "", "")
			prior.ID.Value = id
			st := stateWith(t, schema, prior)
			command := &unreadableCommand{}
			res := resourceCommandCertificate{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
			resp := &tfsdk.ReadResourceResponse{State: st}

			require.NotPanics(t, func() { res.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp) })

			requireOnlyTheReadError(t, resp.Diagnostics, command)
			assert.True(t, resp.State.Raw.Equal(st.Raw), "a failed read leaves the state as it was")
		})
	}
}

func TestUnitCertificateResourceImportState_FailedGetIsTheOnlyError(t *testing.T) {
	for name, id := range map[string]string{
		"numeric id":    "7",
		"thumbprint id": "0A1B2C3D4E5F60718293A4B5C6D7E8F901234567",
	} {
		t.Run(name, func(t *testing.T) {
			useDefaultPFXPasswordPolicy(t)
			ctx := context.Background()
			schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
			require.False(t, d.HasError(), "%v", d)

			command := &unreadableCommand{}
			res := resourceCommandCertificate{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
			resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}

			require.NotPanics(t, func() { res.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: id}, resp) })

			requireOnlyTheReadError(t, resp.Diagnostics, command)
		})
	}
}

// A 2xx answer with nothing in it is no certificate either; Read and ImportState must stop on it instead of
// dereferencing the missing record.
func TestUnitCertificateRecordUnavailable(t *testing.T) {
	t.Run("an empty record", func(t *testing.T) {
		var diags diag.Diagnostics
		assert.True(t, certificateRecordUnavailable(context.Background(), nil, nil, "7", &diags))
		require.Len(t, errorDiagnostics(diags), 1)
		assert.Contains(t, errorDiagnostics(diags)[0].Detail(), "empty response")
	})
	t.Run("a failed read", func(t *testing.T) {
		var diags diag.Diagnostics
		assert.True(t, certificateRecordUnavailable(context.Background(), nil, assert.AnError, "7", &diags))
		require.Len(t, errorDiagnostics(diags), 1, "one error: the failed read, not also an empty response")
	})
	t.Run("a record", func(t *testing.T) {
		var diags diag.Diagnostics
		assert.False(t, certificateRecordUnavailable(context.Background(), &api.GetCertificateResponse{}, nil, "7", &diags))
		assert.Empty(t, diags)
	})
}

// downloadRequests are the certificate download requests the fake Command received.
func (c *unreadableCommand) downloadRequests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.requests {
		if strings.Contains(r, "/Certificates/Download") {
			out = append(out, r)
		}
	}
	return out
}
