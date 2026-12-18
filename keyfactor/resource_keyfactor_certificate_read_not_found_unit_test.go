package keyfactor

// Regression tests: keyfactor_certificate Read removes the resource from the state when Command answers the
// certificate GET with a 404 "Unable to find 'Certificate'" (the certificate was deleted outside Terraform), so
// the next plan re-creates it. It used to fail every refresh with a hard error. Every other failed read is
// still a hard error, and ImportState of an id that does not exist still fails.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingCertGetCommand answers every request with status and body, recording the requests.
type failingCertGetCommand struct {
	status      int
	contentType string
	body        string

	mu       sync.Mutex
	requests []string
}

func (c *failingCertGetCommand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.requests = append(c.requests, r.Method+" "+r.URL.Path)
	c.mu.Unlock()
	w.Header().Set("Content-Type", c.contentType)
	w.WriteHeader(c.status)
	_, _ = w.Write([]byte(c.body))
}

func (c *failingCertGetCommand) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// Command's answer for GET /Certificates/{id} of a certificate that does not exist (the Message, as observed
// on Command 25.5, is recorded in isNotFoundError's comment).
func certificateNotFoundCommand() *failingCertGetCommand {
	return &failingCertGetCommand{
		status:      http.StatusNotFound,
		contentType: "application/json",
		body:        `{"Message":"Unable to find 'Certificate' with Id '7'"}`,
	}
}

func readCertificateResourceAgainst(t *testing.T, command http.Handler, collectionID int64) (*tfsdk.ReadResourceResponse, tfsdk.State) {
	t.Helper()
	useDefaultPFXPasswordPolicy(t)
	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	prior := certResourceState("PFX", oldKeystorePassword, oldKeystorePassword)
	prior.ID.Value = "7"
	prior.CollectionId = types.Int64{Value: collectionID}
	st := stateWith(t, schema, prior)
	res := resourceCommandCertificate{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
	resp := &tfsdk.ReadResourceResponse{State: stateWith(t, schema, prior)}
	require.NotPanics(t, func() { res.Read(ctx, tfsdk.ReadResourceRequest{State: st}, resp) })
	return resp, st
}

func TestUnitCertificateResourceRead_NotFoundRemovesResource(t *testing.T) {
	command := certificateNotFoundCommand()
	resp, _ := readCertificateResourceAgainst(t, command, 0)

	assert.Empty(t, errorDiagnostics(resp.Diagnostics), "a deleted certificate is not an error: %v", resp.Diagnostics)
	assert.Contains(t, warningSummaries(resp.Diagnostics), "Certificate not found")
	assert.True(t, resp.State.Raw.IsNull(), "the resource is removed from the state, so the next plan re-creates it")
	assert.Equal(t, 1, command.count(), "nothing is recovered or downloaded for a certificate that does not exist")
}

// Only Command's own not-found answer removes the resource. Anything else keeps the state and fails the read.
func TestUnitCertificateResourceRead_OtherFailuresKeepTheResource(t *testing.T) {
	cases := map[string]*failingCertGetCommand{
		// A wrong API path: IIS or a proxy answers with its own 404 page, which says nothing about the
		// certificate. Removing it would re-enroll every certificate in the state.
		"404 without Command's message": {status: http.StatusNotFound, contentType: "text/html", body: "<html><body>404 - File or directory not found.</body></html>"},
		"404 with another message":      {status: http.StatusNotFound, contentType: "application/json", body: `{"Message":"The request is invalid."}`},
		"not-found text on a 400":       {status: http.StatusBadRequest, contentType: "application/json", body: `{"Message":"Certificate collection with id '3' does not exist."}`},
		"403":                           {status: http.StatusForbidden, contentType: "application/json", body: `{"Message":"User does not have the required permissions."}`},
		"503":                           {status: http.StatusServiceUnavailable, contentType: "application/json", body: `{"Message":"service unavailable"}`},
	}
	for name, command := range cases {
		t.Run(name, func(t *testing.T) {
			resp, st := readCertificateResourceAgainst(t, command, 0)

			require.Len(t, errorDiagnostics(resp.Diagnostics), 1, "%v", resp.Diagnostics)
			assert.False(t, resp.State.Raw.IsNull(), "the resource stays in the state")
			assert.True(t, resp.State.Raw.Equal(st.Raw), "a failed read leaves the state as it was")
		})
	}
}

// collectionScopedCommand answers the certificate GET scoped to a collection (collectionId > 0) with
// Command's not-found, and the unscoped GET with unscoped.
type collectionScopedCommand struct {
	unscoped http.Handler

	mu            sync.Mutex
	scopedReads   int
	unscopedReads int
}

func (c *collectionScopedCommand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("collectionId")
	c.mu.Lock()
	if id != "" && id != "0" {
		c.scopedReads++
	} else {
		c.unscopedReads++
	}
	c.mu.Unlock()
	if id != "" && id != "0" {
		certificateNotFoundCommand().ServeHTTP(w, r)
		return
	}
	c.unscoped.ServeHTTP(w, r)
}

// A read scoped to collection_id can answer not-found for a certificate that exists outside that collection.
// Only a read without the collection that also answers not-found removes the resource; anything else keeps it
// and fails the read, so a certificate that exists is never dropped (and enrolled again on the next apply).
func TestUnitCertificateResourceRead_NotFoundInCollectionIsConfirmed(t *testing.T) {
	t.Run("gone without the collection too", func(t *testing.T) {
		command := &collectionScopedCommand{unscoped: certificateNotFoundCommand()}
		resp, _ := readCertificateResourceAgainst(t, command, 3)

		assert.Empty(t, errorDiagnostics(resp.Diagnostics), "%v", resp.Diagnostics)
		assert.True(t, resp.State.Raw.IsNull(), "the resource is removed from the state")
		assert.Equal(t, 1, command.scopedReads)
		assert.Equal(t, 1, command.unscopedReads, "the not-found is confirmed without the collection")
	})

	cases := map[string]http.Handler{
		"exists outside the collection": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Id":7,"Thumbprint":"AABBCC"}`))
		}),
		"may only read the collection": &failingCertGetCommand{status: http.StatusForbidden, contentType: "application/json", body: `{"Message":"User does not have the required permissions."}`},
		"unscoped read fails":          &failingCertGetCommand{status: http.StatusServiceUnavailable, contentType: "application/json", body: `{"Message":"service unavailable"}`},
	}
	for name, unscoped := range cases {
		t.Run(name, func(t *testing.T) {
			command := &collectionScopedCommand{unscoped: unscoped}
			resp, st := readCertificateResourceAgainst(t, command, 3)

			errs := errorDiagnostics(resp.Diagnostics)
			require.Len(t, errs, 1, "%v", resp.Diagnostics)
			assert.Contains(t, errs[0].Detail(), "Unable to find 'Certificate'", "the error is the failed read")
			assert.True(t, resp.State.Raw.Equal(st.Raw), "the resource stays in the state as it was")
		})
	}
}

// Importing a certificate that does not exist is still an error.
func TestUnitCertificateResourceImportState_NotFoundIsAnError(t *testing.T) {
	useDefaultPFXPasswordPolicy(t)
	ctx := context.Background()
	schema, d := resourceCommandCertificateType{}.GetSchema(ctx)
	require.False(t, d.HasError(), "%v", d)

	command := certificateNotFoundCommand()
	res := resourceCommandCertificate{p: provider{configured: true, client: newInProcessLegacyClient(command)}}
	resp := &tfsdk.ImportResourceStateResponse{State: tfsdk.State{Schema: schema}}
	require.NotPanics(t, func() { res.ImportState(ctx, tfsdk.ImportResourceStateRequest{ID: "7"}, resp) })

	require.Len(t, errorDiagnostics(resp.Diagnostics), 1, "%v", resp.Diagnostics)
	assert.Contains(t, errorDiagnostics(resp.Diagnostics)[0].Detail(), "Unable to find 'Certificate'")
}

type statusErr struct {
	status int
	msg    string
}

func (e statusErr) Error() string       { return e.msg }
func (e statusErr) HTTPStatusCode() int { return e.status }

func TestUnitIsCertificateNotFoundError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"command 404", statusErr{http.StatusNotFound, "Unable to find 'Certificate' with Id '7'"}, true},
		{"wrapped command 404", fmt.Errorf("read: %w", statusErr{http.StatusNotFound, "Unable to find 'Certificate' with Id '7'"}), true},
		{"404 without command's message", statusErr{http.StatusNotFound, "404 - Unknown error connecting to Keyfactor Certificates/7, please check your connection."}, false},
		{"404 with another message", statusErr{http.StatusNotFound, "The request is invalid."}, false},
		{"not-found text on a 400", statusErr{http.StatusBadRequest, "Certificate collection with id '3' does not exist."}, false},
		{"untyped not-found text", errors.New("Unable to find 'Certificate' with Id '7'"), false},
		{"503", statusErr{http.StatusServiceUnavailable, "service unavailable"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isCertificateNotFoundError(tc.err))
		})
	}
}
