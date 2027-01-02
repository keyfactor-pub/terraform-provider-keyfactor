package keyfactor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// TestUnitCertificateStoreDataSourcePasswordNotLogged checks that
// data_source_keyfactor_certificate_store.go's Read() doesn't log the value of
// store_password, a Sensitive: true schema attribute, with a line of this
// form:
//
//	password := state.StorePassword.Value
//	tflog.Trace(ctx, fmt.Sprintf("Password for store %s: %s", sResp.Id, password))
//
// Unlike the certificate-store resource's Update() response logging (see
// certificate_store_credential_log_test.go /
// redactUpdateStoreResponseForLogging), there is no response-shape or
// JSON-escaping subtlety here: Read() doesn't log the value at all, redacted
// or not (a credential's value has no debugging value).
//
// This test has two parts:
//
//  1. It runs that line inline and checks that its output contains the
//     password, so the check in part 2 is about the right line.
//  2. It scans the production source file for that pattern -- the log
//     line cannot be reached directly in a unit test without a live Keyfactor
//     Command client (dataSourceCertificateStore.Read's password variable is
//     only reachable after a real API round trip), so asserting its absence
//     from the source is the most direct regression guard available at the
//     unit-test tier.
func TestUnitCertificateStoreDataSourcePasswordNotLogged(t *testing.T) {
	const testStorePassword = `S3cr3t-St0reP@ss"w0rd!`

	t.Run("logging the password by name writes it to the log", func(t *testing.T) {
		var buf bytes.Buffer
		ctx := tflogtest.RootLogger(context.Background(), &buf)

		// The line part 2 looks for.
		password := testStorePassword
		tflog.Trace(ctx, fmt.Sprintf("Password for store %s: %s", "test-store-id", password))

		messages := strings.Join(decodedLogMessages(t, buf.String()), "\n")
		if !strings.Contains(messages, testStorePassword) {
			t.Fatalf(
				"expected this log line to write the password, but it did not appear in captured "+
					"output -- this subtest no longer matches the line part 2 looks for: %s", messages,
			)
		}
	})

	t.Run("regression guard: production source does not log store_password by value", func(t *testing.T) {
		path := filepath.Join(".", "data_source_keyfactor_certificate_store.go")
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("could not read %s: %v", path, err)
		}
		source := string(src)

		// The format string and assignment of that line.
		forbidden := []string{
			`"Password for store %s: %s"`,
			"password := state.StorePassword.Value",
		}
		for _, pattern := range forbidden {
			if strings.Contains(source, pattern) {
				t.Fatalf(
					"data_source_keyfactor_certificate_store.go contains %q -- store_password is logged by "+
						"value", pattern,
				)
			}
		}
	})
}
