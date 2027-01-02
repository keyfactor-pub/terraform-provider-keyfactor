package keyfactor

import (
	"context"
	"strings"
	"testing"
)

// Regression test: the keyfactor_certificate_authority data source and a 2xx response with an empty body.
//
// The SDK's decode() returns (nil, httpResp, nil) for a 2xx response whose body is empty. The lookup by ID checked
// only the error and passed the nil response to caResponseToDataSourceState, which dereferences it. It must now
// return an error diagnostic instead of panicking.
func TestUnitCertificateAuthorityDataSourceByIDStopsOnAnEmptyResponse(t *testing.T) {
	ctx := context.Background()
	server := emptyBody200Server(t)
	defer server.Close()

	schema, d := dataSourceCertificateAuthorityType{}.GetSchema(ctx)
	if d.HasError() {
		t.Fatalf("GetSchema returned diagnostics: %+v", d)
	}
	ds := dataSourceCertificateAuthority{p: provider{configured: true, sdkClient: newTemplateUpdateSDKClient(server)}}

	var text string
	var failed bool
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Read by ID panicked on an empty-body 200 response: %v", r)
			}
		}()
		_, diags := readLookup(t, schema, ds.Read, "7")
		text, failed = diagText(diags), diags.HasError()
	}()

	if !failed {
		t.Fatal("Read by ID with an empty-body 200 response must return an error, got none")
	}
	if !strings.Contains(text, "empty body") {
		t.Errorf("error should say the response body was empty, got: %s", text)
	}
}
