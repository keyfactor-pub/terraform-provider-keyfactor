package keyfactor

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// cassetteScrubDetector is one pattern that must never appear in a committed
// fixture under keyfactor/testdata/cassettes/. Findings are reported by file,
// line and detector name only: the matched text is never printed.
type cassetteScrubDetector struct {
	name    string
	pattern *regexp.Regexp
}

var cassetteScrubDetectors = []cassetteScrubDetector{
	{
		// "eyJ" + base64url + "." + base64url: the header and payload of a JWT.
		name:    "jwt",
		pattern: regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
	},
	{
		// PEM private keys of any kind (RSA, EC, ENCRYPTED, OPENSSH, PKCS#8).
		// Certificates and CSRs ("BEGIN CERTIFICATE", "BEGIN CERTIFICATE
		// REQUEST") are expected in fixtures and do not match.
		name:    "pem-private-key",
		pattern: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	},
	{
		name:    "client-key-data",
		pattern: regexp.MustCompile(`(?i)client-key-data`),
	},
	{
		name:    "client-certificate-data",
		pattern: regexp.MustCompile(`(?i)client-certificate-data`),
	},
	{
		// A kubeconfig-style "token:" entry with a real-looking value, in YAML
		// (token: abc...) or JSON at any escaping depth (\"token\":\"abc...\").
		// The key must be exactly "token", so TokenURL and access_token do not
		// match, and "[REDACTED]", "null" and short values do not match either.
		name:    "token-entry",
		pattern: regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_-])token(?:\\*["'])?\s*:\s*(?:\\*["'])?[A-Za-z0-9._~+/=-]{8,}`),
	},
	{
		// An Authorization (or Proxy-Authorization) header or key, in a YAML
		// headers map or in JSON. The recorder drops it before saving.
		name:    "authorization-header",
		pattern: regexp.MustCompile(`(?i)(?:^|[\s{,"'\\-])authorization(?:\\*["'])?\s*:`),
	},
}

// cassetteScrubAllowances lists known synthetic placeholders that a detector
// matches but that are not secrets, keyed by "<file relative to the cassettes
// directory>:<detector name>". Every entry needs a reason. It is empty: no
// committed fixture needs an allowance today.
var cassetteScrubAllowances = map[string]string{}

type cassetteScrubFinding struct {
	line     int
	detector string
}

// scanCassetteFixtureContent returns the detector findings in content, by
// 1-based line number and detector name, never the matched text.
func scanCassetteFixtureContent(content string) []cassetteScrubFinding {
	var findings []cassetteScrubFinding
	for idx, line := range strings.Split(content, "\n") {
		for _, d := range cassetteScrubDetectors {
			if d.pattern.MatchString(line) {
				findings = append(findings, cassetteScrubFinding{line: idx + 1, detector: d.name})
			}
		}
	}
	return findings
}

// TestUnitCassetteFixturesAreScrubbed scans every file under
// keyfactor/testdata/cassettes/ (cassettes and their .params.json files) and
// fails on credentials or credential-shaped values. It prints only the file,
// line and detector name.
func TestUnitCassetteFixturesAreScrubbed(t *testing.T) {
	root := filepath.Join("testdata", "cassettes")
	scanned := 0
	usedAllowances := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		scanned++
		for _, f := range scanCassetteFixtureContent(string(data)) {
			key := filepath.ToSlash(rel) + ":" + f.detector
			if _, allowed := cassetteScrubAllowances[key]; allowed {
				usedAllowances[key] = true
				continue
			}
			t.Errorf("%s:%d: matches the %q detector (value not shown). Remove it from the fixture; the recorder hook (vcr_redaction_test.go) should redact it on the next recording.",
				filepath.ToSlash(path), f.line, f.detector)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scanning %s: %v", root, err)
	}
	if scanned == 0 {
		t.Fatalf("no fixture files found under %s", root)
	}
	for key := range cassetteScrubAllowances {
		if !usedAllowances[key] {
			t.Errorf("allowance %q matches nothing any more; remove it", key)
		}
	}
	t.Logf("scanned %d fixture files with %d detectors", scanned, len(cassetteScrubDetectors))
}

// TestUnitCassetteFixtureScanDetectors proves each detector fires on a
// synthetic sample and stays quiet on values that are expected in fixtures, so
// that TestUnitCassetteFixturesAreScrubbed cannot pass vacuously. Samples are
// assembled at runtime so that this source file holds no credential-shaped
// literal.
func TestUnitCassetteFixtureScanDetectors(t *testing.T) {
	b64 := func(c string) string { return strings.Repeat(c, 16) }
	pemLabel := func(kind string) string { return "-----BEGIN " + kind + "-----" }

	positives := map[string][]string{
		"jwt": {
			`"Value":"` + "eyJ" + b64("a") + "." + "eyJ" + b64("b") + "." + b64("c") + `"`,
		},
		"pem-private-key": {
			pemLabel("RSA PRIVATE" + " KEY"),
			`\n` + pemLabel("PRIVATE"+" KEY") + `\nAAAA`,
			pemLabel("ENCRYPTED PRIVATE" + " KEY"),
		},
		"client-key-data": {
			"    client-" + "key-data: " + b64("Q"),
		},
		"client-certificate-data": {
			"    client-" + "certificate-data: " + b64("Q"),
		},
		"token-entry": {
			"      to" + "ken: " + b64("z"),
			`{\"to` + `ken\":\"` + b64("z") + `\"}`,
			`{\\\"to` + `ken\\\":\\\"` + b64("z") + `\\\"}`,
		},
		"authorization-header": {
			"            Author" + "ization:",
			`{"Author` + `ization":"x"}`,
		},
	}
	for detector, samples := range positives {
		for idx, sample := range samples {
			if !cassetteScrubDetectorFires(sample, detector) {
				t.Errorf("detector %q did not fire on positive sample %d", detector, idx)
			}
		}
	}

	negatives := []string{
		pemLabel("CERTIFICATE"),
		pemLabel("CERTIFICATE REQUEST"),
		`"TokenURL":"https://idp.example.com/oauth2/token"`,
		`{\"token\":\"[REDACTED]\"}`,
		`"access_token": "short"`,
		`"ServerPassword":"[REDACTED]"`,
		"        content_length: 4",
		`"Description":"requires authorization for this action"`,
		`"Pkcs12Blob":"MIIKeyJ` + b64("Q") + `=="`,
	}
	for idx, sample := range negatives {
		if findings := scanCassetteFixtureContent(sample); len(findings) != 0 {
			t.Errorf("negative sample %d matched the %q detector", idx, findings[0].detector)
		}
	}
}

func cassetteScrubDetectorFires(sample, detector string) bool {
	for _, f := range scanCassetteFixtureContent(sample) {
		if f.detector == detector {
			return true
		}
	}
	return false
}
