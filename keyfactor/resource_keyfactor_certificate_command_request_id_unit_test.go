package keyfactor

// Regression tests for keyfactor_certificate and command_request_id across Read, Update and CSR enrollment.
//
// command_request_id is Computed with UseStateForUnknown. Read, both result literals of Update, and enrollCSR built
// their state from a struct literal that never set RequestId, so each stored the zero value of the type, a known 0:
//   - Read replaced the request ID Create or ImportState had stored with 0 on every refresh;
//   - a CSR enrollment stored 0 instead of the request ID Command assigned;
//   - Update stored 0 whatever the plan said. That went unnoticed only because Read had already reset the value to
//     0, so the plan carried 0 as well. Once Read keeps the real value, an in-place update would plan the real
//     value and store 0: "Provider produced inconsistent result after apply", on every certificate.

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	api "github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitCertificateRead_KeepsTheCommandRequestID(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prior  types.Int64
		server int
		want   types.Int64
	}{
		{"Command holds the request ID", types.Int64{Value: 555}, 555, types.Int64{Value: 555}},
		{"Command reports a different request ID", types.Int64{Value: 555}, 777, types.Int64{Value: 777}},
		{"Command reports none, state keeps its own", types.Int64{Value: 555}, 0, types.Int64{Value: 555}},
		{"state has none, Command reports one", types.Int64{Null: true}, 777, types.Int64{Value: 777}},
		{"neither has one: 0, not null (a null plans as known after apply)", types.Int64{Null: true}, 0, types.Int64{Value: 0}},
		{"state holds 0 and Command reports none", types.Int64{Value: 0}, 0, types.Int64{Value: 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCertLookupCommand(t)
			f.adjustGet = func(r *api.GetCertificateResponse) { r.CertRequestId = tc.server }
			prior := certResourceState("PEM", "", "")
			prior.RequestId = tc.prior

			resp, out := f.readResource(t, prior)

			require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, tc.want, out.RequestId)
		})
	}
}

// requestIDOf reads command_request_id out of an object value.
func requestIDOf(t *testing.T, v tftypes.Value) tftypes.Value {
	t.Helper()
	var attrs map[string]tftypes.Value
	require.NoError(t, v.As(&attrs))
	id, ok := attrs["command_request_id"]
	require.True(t, ok, "command_request_id is part of the object")
	return id
}

// csrCertificateState is a refreshed certificate that was enrolled from a CSR: Update takes a different branch
// for it than for one enrolled from a common name, and both stored a 0.
func csrCertificateState() CommandCertificate {
	c := certResourceState("PEM", "", "")
	c.CSR = types.String{Value: "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----"}
	c.CommonName = types.String{Null: true}
	return c
}

// plannedAndStoredRequestID plans an in-place update of prior (friendly_name changes, so there is an apply)
// through the real framework server, runs Update with that plan against a Command that reports serverRequestID
// for the certificate, and returns the planned command_request_id and the one Update stored. Terraform rejects an
// apply whose stored value differs from a known planned one.
func plannedAndStoredRequestID(t *testing.T, prior CommandCertificate, serverRequestID int) (planned, stored tftypes.Value, out CommandCertificate) {
	t.Helper()
	p := planCertificate(t, &prior, types.String{Null: true}, func(c *CommandCertificate) {
		c.FriendlyName = types.String{Value: "renamed"}
	})
	f := newFakeCertLookupCommand(t)
	f.adjustGet = func(r *api.GetCertificateResponse) { r.CertRequestId = serverRequestID }
	resp, out := f.updateResource(t, prior, plannedCertificate(t, p))
	require.False(t, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)

	schema, d := resourceCommandCertificateType{}.GetSchema(context.Background())
	require.False(t, d.HasError(), "%v", d)
	return requestIDOf(t, p.planned), requestIDOf(t, stateWith(t, schema, out).Raw), out
}

// An in-place update keeps the request ID: the plan carries the one in state and Update stores exactly that.
func TestUnitCertificateUpdate_StoresTheRequestIDItWasPlanned(t *testing.T) {
	for name, prior := range map[string]CommandCertificate{
		"certificate enrolled from a common name": certResourceState("PEM", "", ""),
		"certificate enrolled from a CSR":         csrCertificateState(),
	} {
		t.Run(name, func(t *testing.T) {
			prior.RequestId = types.Int64{Value: 4242}

			planned, stored, out := plannedAndStoredRequestID(t, prior, 4242)

			require.True(t, planned.IsKnown(), "the plan carries the request ID in state")
			assert.True(t, planned.Equal(stored),
				"the stored command_request_id (%s) must equal the planned one (%s), or Terraform reports an inconsistent result after apply", stored, planned)
			assert.Equal(t, types.Int64{Value: 4242}, out.RequestId)
		})
	}
}

// With no request ID in state the plan has nothing to carry (UseStateForUnknown does nothing on a null prior
// value), so command_request_id is planned unknown and Update stores what Command reports, not an invented 0.
func TestUnitCertificateUpdate_LearnsTheRequestIDWhenStateHasNone(t *testing.T) {
	for name, prior := range map[string]CommandCertificate{
		"certificate enrolled from a common name": certResourceState("PEM", "", ""),
		"certificate enrolled from a CSR":         csrCertificateState(),
	} {
		t.Run(name, func(t *testing.T) {
			prior.RequestId = types.Int64{Null: true}

			planned, stored, out := plannedAndStoredRequestID(t, prior, 777)

			assert.False(t, planned.IsKnown(), "there is nothing in state to plan it from")
			assert.True(t, stored.IsKnown(), "an unknown value must never be stored")
			assert.Equal(t, types.Int64{Value: 777}, out.RequestId)
		})
	}

	t.Run("Command reports none either", func(t *testing.T) {
		prior := certResourceState("PEM", "", "")
		prior.RequestId = types.Int64{Null: true}

		_, stored, out := plannedAndStoredRequestID(t, prior, 0)

		assert.True(t, stored.IsKnown())
		assert.Equal(t, types.Int64{Value: 0}, out.RequestId, "no request ID is stored as 0, as before, not as null (a null plans as known after apply)")
	})
}

// CSR enrollment stores the request ID Command assigned. The fake Command lets the first enrollment attempt time
// out and the provider adopts the certificate that was issued (request ID 4242), the same route a successful
// enrollment response takes into the state.
func TestUnitEnrollCSR_StoresTheCommandRequestID(t *testing.T) {
	useFakeOrphanClock(t)
	f := newTimedOutCSRFixture(t)
	f.command.rows = []api.GetCertificateResponse{csrOrphanRow(777, f.issued, time.Now().UTC())}
	srv := httptest.NewTLSServer(f.command.handler())
	defer srv.Close()

	result, diags, _ := enrollCSRVia(t, context.Background(), srv, "Enrollment/CSR", newMinimalCSRPlan(f.csrPEM))

	require.False(t, diags.HasError(), "%v", diags)
	require.NotNil(t, result)
	assert.Equal(t, types.Int64{Value: 4242}, result.RequestId)
}

// PFX enrollment already stored it; this keeps it that way.
func TestUnitEnrollPFX_StoresTheCommandRequestID(t *testing.T) {
	r, plan := pfxEnrollmentWithTimeoutRecovery(t)

	result, diags := r.enrollPFXV2(context.Background(), plan)

	require.False(t, diags.HasError(), "%v", diags)
	assert.Equal(t, types.Int64{Value: 999}, result.RequestId)
}

// A response without a request ID stores 0, the same as a PFX enrollment and a refresh do, never null.
func TestUnitRequestIDFromEnrollment(t *testing.T) {
	assert.Equal(t, types.Int64{Value: 4242}, requestIDFromEnrollment(4242))
	assert.Equal(t, types.Int64{Value: 0}, requestIDFromEnrollment(0))
}
