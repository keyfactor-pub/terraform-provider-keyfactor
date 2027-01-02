package keyfactor

// Regression tests: keyfactor_certificate_store Read removes the resource from the state when Command answers
// GET CertificateStores/{id} with a 404 "Unable to locate a certificate store ..." (the store was deleted
// outside Terraform), so the next plan re-creates it. It used to fail every refresh with a hard error, and the
// only way out was `terraform state rm`. Every other failed read is still a hard error, and ImportState of an
// id that does not exist still fails.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const goneStoreID = "142496b6-2aa2-40b4-8787-910c2ffad24c"

// Command's answer for GET CertificateStores/{id} of a store that does not exist (Command 25.5.1 and 26.2.2).
func storeNotFoundCommand() *failingCertGetCommand {
	return &failingCertGetCommand{
		status:      http.StatusNotFound,
		contentType: "application/json",
		body:        `{"ErrorCode":"0xA0130000","Message":"Unable to locate a certificate store with the given Id or store path and client machine."}`,
	}
}

func goneStorePriorState() CertificateStore {
	prior := agentTestStore()
	prior.ID = types.String{Value: goneStoreID}
	prior.ContainerID = types.Int64{Null: true}
	prior.DisplayName = types.String{Value: "cm - /path"}
	prior.AgentId = types.String{Value: "agent-guid"}
	prior.AgentAssigned = types.Bool{Value: true}
	prior.Approved = types.Bool{Value: true}
	prior.CreateIfMissing = types.Bool{Value: false}
	prior.SetNewPasswordAllowed = types.Bool{Value: false}
	return prior
}

func readStoreResourceAgainst(t *testing.T, command http.Handler) (*tfsdk.ReadResourceResponse, tfsdk.State) {
	t.Helper()
	ctx := context.Background()
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	st := stateWith(t, schema, goneStorePriorState())
	res := resourceCertificateStore{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
	resp := &tfsdk.ReadResourceResponse{State: stateWith(t, schema, goneStorePriorState())}
	require.NotPanics(t, func() { res.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp) })
	return resp, st
}

func TestUnitCertificateStoreResourceRead_NotFoundRemovesResource(t *testing.T) {
	command := storeNotFoundCommand()
	resp, _ := readStoreResourceAgainst(t, command)

	assert.Empty(t, errorDiagnostics(resp.Diagnostics), "a deleted store is not an error: %v", resp.Diagnostics)
	assert.Contains(t, warningSummaries(resp.Diagnostics), "Certificate store not found")
	assert.True(t, resp.State.Raw.IsNull(), "the resource is removed from the state, so the next plan re-creates it")
	assert.Equal(t, 1, command.count(), "only the store GET is sent for a store that does not exist")
}

// Only Command's own store not-found answer removes the resource. Anything else keeps the state and fails the read.
func TestUnitCertificateStoreResourceRead_OtherFailuresKeepTheResource(t *testing.T) {
	cases := map[string]*failingCertGetCommand{
		// A wrong API path: IIS or a proxy answers with its own 404 page, which says nothing about the store.
		// Removing it would re-create every store in the state.
		"404 without Command's message": {status: http.StatusNotFound, contentType: "text/html", body: "<html><body>404 - File or directory not found.</body></html>"},
		"404 with an empty body":        {status: http.StatusNotFound, contentType: "text/plain", body: ""},
		"404 with another message":      {status: http.StatusNotFound, contentType: "application/json", body: `{"Message":"The request is invalid."}`},
		"store message on a 400":        {status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"Unable to locate a certificate store with the given Id or store path and client machine."}`},
		"403":                           {status: http.StatusForbidden, contentType: "application/json", body: `{"Message":"User does not have the required permissions."}`},
		"500":                           {status: http.StatusInternalServerError, contentType: "application/json", body: `{"Message":"An unexpected error occurred."}`},
		"503":                           {status: http.StatusServiceUnavailable, contentType: "application/json", body: `{"Message":"service unavailable"}`},
	}
	for name, command := range cases {
		t.Run(name, func(t *testing.T) {
			resp, st := readStoreResourceAgainst(t, command)

			require.Len(t, errorDiagnostics(resp.Diagnostics), 1, "%v", resp.Diagnostics)
			assert.Equal(t, ERR_SUMMARY_CERT_STORE_READ, errorDiagnostics(resp.Diagnostics)[0].Summary())
			assert.False(t, resp.State.Raw.IsNull(), "the resource stays in the state")
			assert.True(t, resp.State.Raw.Equal(st.Raw), "a failed read leaves the state as it was")
		})
	}
}

// Importing a store id that does not exist is still an error: there is nothing to import.
func TestUnitCertificateStoreResourceImportState_NotFoundStillFails(t *testing.T) {
	ctx := context.Background()
	schema, d := resourceCertificateStoreType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	res := resourceCertificateStore{p: provider{configured: true, client: newInProcessLegacyClient(storeNotFoundCommand())}}
	resp := &tfsdk.ImportResourceStateResponse{State: emptyState(ctx, schema)}
	require.NotPanics(t, func() {
		res.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: goneStoreID}, resp)
	})

	assert.True(t, resp.Diagnostics.HasError(), "importing a store that does not exist fails: %v", resp.Diagnostics)
	assert.True(t, resp.State.Raw.IsNull(), "nothing is imported")
}

// statusOnlyError carries an HTTP status through httpStatusCoder, like the go client's *api.HTTPError.
type statusOnlyError struct {
	status int
	msg    string
}

func (e statusOnlyError) Error() string       { return e.msg }
func (e statusOnlyError) HTTPStatusCode() int { return e.status }

func TestUnitIsStoreConfirmedNotFoundError(t *testing.T) {
	commandMsg := "Unable to locate a certificate store with the given Id or store path and client machine."
	cases := map[string]struct {
		err  error
		want bool
	}{
		"nil":                                {nil, false},
		"typed 404 with Command's message":   {statusOnlyError{http.StatusNotFound, commandMsg}, true},
		"wrapped typed 404 with the message": {fmt.Errorf("read: %w", statusOnlyError{http.StatusNotFound, commandMsg}), true},
		"untyped error with the message":     {errors.New(commandMsg), false},
		"typed 404 fallback (no JSON body)":  {statusOnlyError{http.StatusNotFound, "404 - Unknown error connecting to Keyfactor CertificateStores/x, please check your connection."}, false},
		"typed 404 generic not found":        {statusOnlyError{http.StatusNotFound, "Resource not found"}, false},
		"typed 400 with the message":         {statusOnlyError{http.StatusBadRequest, commandMsg}, false},
		"typed 503":                          {statusOnlyError{http.StatusServiceUnavailable, "service unavailable"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, isStoreConfirmedNotFoundError(tc.err)) })
	}
}
