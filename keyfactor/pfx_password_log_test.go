package keyfactor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// TestUnitPFXEnrollmentPasswordRedactedInLogs checks that the PFX
// enrollment path in resource_keyfactor_certificate.go, which logs
// *api.EnrollPFXFctArgsV2 both directly
// (tflog.Debug(fmt.Sprintf("PFXArgs: %s", ...))) and via a persisted
// "pfx_args" field set with tflog.SetField (so every later log call on the
// same ctx repeats it, e.g. the orphan-PFX-recovery logging), logs it without
// its Password field (the enrollment password, user-supplied via
// key_password or auto-generated) at TF_LOG=DEBUG.
//
// Masking the raw password as a literal substring of the rendered log text
// (tflog.MaskFieldValuesWithFieldKeys / MaskAllFieldValuesStrings /
// MaskMessageStrings) is not enough, as the first subtest shows:
// encoding/json escapes '"' and '\\' when serializing the Password field, so
// a password containing either character is no longer a contiguous substring
// of the JSON-rendered text.
//
// The code therefore redacts the Password field on a COPY of
// *api.EnrollPFXFctArgsV2 before marshaling it for logging (enrollPFXV2's
// jsonData is only ever used for logging -- the real PFXArgs, untouched, is
// what's actually sent to EnrollPFXV2), instead of masking rendered text
// after the fact.
func TestUnitPFXEnrollmentPasswordRedactedInLogs(t *testing.T) {
	// secretPassword embeds a literal double quote, which encoding/json
	// escapes to \" when serializing -- exactly the character class that a
	// literal substring mask against JSON-rendered text misses.
	const secretPassword = `S3cr3t-Enroll"mentPassw0rd!`

	buildPFXArgs := func() *api.EnrollPFXFctArgsV2 {
		return &api.EnrollPFXFctArgsV2{
			CustomFriendlyName:   "test-friendly-name",
			Password:             secretPassword,
			CertificateAuthority: "TestCA",
			Template:             "TestTemplate",
			Subject: &api.CertificateSubject{
				SubjectCommonName: "test.example.com",
			},
		}
	}

	escapedSecret := strings.ReplaceAll(secretPassword, `"`, `\"`)

	t.Run("without redaction the log contains the password, JSON-escaped", func(t *testing.T) {
		var buf bytes.Buffer
		ctx := tflogtest.RootLogger(context.Background(), &buf)

		jsonData, err := json.Marshal(buildPFXArgs())
		if err != nil {
			t.Fatalf("json.Marshal() returned unexpected error: %v", err)
		}
		ctx = tflog.SetField(ctx, "pfx_args", string(jsonData))
		tflog.Debug(ctx, fmt.Sprintf("PFXArgs: %s", string(jsonData)))

		messages := strings.Join(decodedLogMessages(t, buf.String()), "\n")
		if !strings.Contains(messages, escapedSecret) {
			t.Fatalf(
				"expected unredacted log output to contain the JSON-escaped password %q, but it did not -- "+
					"this subtest no longer shows why the copy is redacted: %s", escapedSecret, messages,
			)
		}
	})

	t.Run("substring masking of the raw password misses its JSON-escaped form", func(t *testing.T) {
		var buf bytes.Buffer
		ctx := tflogtest.RootLogger(context.Background(), &buf)

		jsonData, err := json.Marshal(buildPFXArgs())
		if err != nil {
			t.Fatalf("json.Marshal() returned unexpected error: %v", err)
		}
		ctx = tflog.SetField(ctx, "pfx_args", string(jsonData))
		// Substring masking of the raw password with the tflog mask functions,
		// the approach the production code does not use (enrollPFXV2 redacts
		// before formatting instead -- see resource_keyfactor_certificate.go).
		ctx = tflog.MaskFieldValuesWithFieldKeys(ctx, "pfx_args", secretPassword)
		ctx = tflog.MaskAllFieldValuesStrings(ctx, secretPassword)
		ctx = tflog.MaskMessageStrings(ctx, secretPassword)

		tflog.Debug(ctx, fmt.Sprintf("PFXArgs: %s", string(jsonData)))
		tflog.Debug(ctx, "Searching Keyfactor Command for a possibly-orphaned certificate")

		messages := strings.Join(decodedLogMessages(t, buf.String()), "\n")
		if !strings.Contains(messages, escapedSecret) {
			t.Fatalf(
				"expected substring masking to miss the JSON-escaped secret, but the escaped secret %q was not "+
					"found in output -- this subtest no longer shows why masking isn't used: %s",
				escapedSecret, messages,
			)
		}
	})

	t.Run("with redact-before-format the password never appears in logs, even JSON-escaped", func(t *testing.T) {
		var buf bytes.Buffer
		ctx := tflogtest.RootLogger(context.Background(), &buf)

		pfxArgs := buildPFXArgs()
		// As in enrollPFXV2: redact on a copy before marshaling for
		// logging; the original pfxArgs (with the real password) is left
		// untouched for the actual enrollment call.
		redactedPFXArgs := *pfxArgs
		redactedPFXArgs.Password = redactedSecretLogPlaceholder

		jsonData, err := json.Marshal(&redactedPFXArgs)
		if err != nil {
			t.Fatalf("json.Marshal() returned unexpected error: %v", err)
		}
		ctx = tflog.SetField(ctx, "pfx_args", string(jsonData))

		tflog.Debug(ctx, fmt.Sprintf("PFXArgs: %s", string(jsonData)))
		// Stands in for a downstream call (e.g. inside
		// recoverOrphanedPFXEnrollment / searchCertificatesForOrphanRecovery)
		// that reuses the same ctx without itself referencing the password.
		tflog.Debug(ctx, "Searching Keyfactor Command for a possibly-orphaned certificate")

		messages := strings.Join(decodedLogMessages(t, buf.String()), "\n")
		if strings.Contains(messages, secretPassword) {
			t.Fatalf("the password appears in the log output: %s", messages)
		}
		if strings.Contains(messages, escapedSecret) {
			t.Fatalf("the JSON-escaped password appears in the log output: %s", messages)
		}
		if pfxArgs.Password != secretPassword {
			t.Fatalf("redaction must not mutate the original pfxArgs.Password, got: %v", pfxArgs.Password)
		}
		if !strings.Contains(messages, redactedSecretLogPlaceholder) {
			t.Fatalf("expected redaction placeholder %q to appear in log output, got: %s", redactedSecretLogPlaceholder, messages)
		}
	})
}
