package keyfactor

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/dnaeon/go-vcr.v4/pkg/cassette"
)

// VCR recorder redaction.
//
// redactCassetteInteraction is the BeforeSaveHook of the cassette recorder (see
// newVCRProviderFactoriesOpts). It runs on every interaction right before a
// cassette is written to keyfactor/testdata/cassettes/, so nothing it removes ever
// reaches the repository. It only changes what is saved: the live run that is
// being recorded is unaffected. Replay is unaffected too, because makeVCRMatcher
// matches on method, normalised path and query only, never on bodies.
//
// What it does:
//
//   - Removes the Authorization request header.
//   - Walks JSON request AND response bodies recursively, including string values
//     that themselves hold JSON (e.g. a certificate store's string-encoded
//     "Properties"), and replaces the value of every sensitive key with
//     cassetteRedactedPlaceholder.
//   - Redacts the same keys in form-encoded request bodies and in the recorded
//     request form values.
//   - Rewrites a body only when something was redacted, and then updates the
//     recorded content length (and a response Content-Length header) to match.
//
// A key is sensitive when its name, lowercased with '-' and '_' removed, contains
// one of cassetteSensitiveKeyFragments and is not in cassetteRedactionExemptKeys.
// In addition:
//
//   - Under a sensitive key that holds an object or array, "Value"/"SecretValue"
//     children and plain string array elements are redacted too (e.g.
//     {"Password":{"Value":"..."}}, {"ServerPassword":{"value":{"SecretValue":"..."}}}).
//   - The "Value" of every entry in a PAM ProviderTypeParamValues (or
//     ProviderTypeParameterValues) array is redacted, whatever the parameter is.
//   - Only string values are replaced. Numbers, booleans and null are kept, and an
//     object is never replaced by a string, so a redacted response still decodes
//     into the same Go types on replay.
//   - Values that carry no secret are kept: empty or whitespace-only strings, the
//     placeholder itself, and, in RESPONSE bodies only, server-side masks (all
//     '*') and GUID references (e.g. a secret's SecretTypeGuid or a PAM-backed
//     InstanceGuid). In the committed recordings Command returns stored secrets
//     only in these forms, and the provider can read them back into state on
//     replay. Request bodies get no mask/GUID carve-out, because they carry what
//     the test sent.

// cassetteRedactedPlaceholder is the value written in place of a redacted secret.
// It is the same placeholder the recorder has always used for top-level
// ServerPassword/Password request fields.
const cassetteRedactedPlaceholder = "[REDACTED]"

// cassetteSensitiveKeyFragments are matched case-insensitively against key names
// normalised by cassetteNormaliseKey. "secretvalue" is covered by "secret" and is
// listed only to make the intent explicit.
var cassetteSensitiveKeyFragments = []string{
	"password",
	"secret",
	"secretvalue",
	"token",
	"kubeconfig",
	"apikey",
	"privatekey",
}

// cassetteRedactionExemptKeys lists key names (normalised by cassetteNormaliseKey)
// that contain a sensitive fragment but hold no secret. Their values are kept so
// that recordings stay replayable and readable. Every entry needs a reason:
//
//   - tokenurl (TokenURL, TokenUrl, token_url): OAuth token endpoint URL. It is
//     configuration, not a credential, and is read back into state.
//   - clientid (ClientId, client_id): OAuth client identifier, not a secret. It
//     matches no fragment today; it is listed so that a future fragment cannot
//     start redacting it.
//   - kubesecrettype: store property naming the Kubernetes secret kind (an enum
//     read back into state).
//   - privatekeyallowed, privatekeyentry: store-type enums ("Optional",
//     "Required", ...) that the provider reads on replay.
//   - includeprivatekey, includehasprivatekey, hasprivatekey, hasaltprivatekey:
//     flags and query parameters, not key material.
//   - passwordoptions, setnewpasswordallowed: store-type password rules and flags.
//     Their children (Style, EntrySupported, StoreRequired) are not secrets.
//   - secrettype, secrettypeguid: type identifiers of a stored secret, not the
//     secret itself.
var cassetteRedactionExemptKeys = map[string]struct{}{
	"tokenurl":              {},
	"clientid":              {},
	"kubesecrettype":        {},
	"privatekeyallowed":     {},
	"privatekeyentry":       {},
	"includeprivatekey":     {},
	"includehasprivatekey":  {},
	"hasprivatekey":         {},
	"hasaltprivatekey":      {},
	"passwordoptions":       {},
	"setnewpasswordallowed": {},
	"secrettype":            {},
	"secrettypeguid":        {},
}

// cassettePAMParamValueKeys are the (normalised) array keys whose entries' "Value"
// is always redacted.
var cassettePAMParamValueKeys = map[string]struct{}{
	"providertypeparamvalues":     {},
	"providertypeparametervalues": {},
}

// cassetteMaxRedactionDepth bounds the recursion through nested and
// string-encoded JSON.
const cassetteMaxRedactionDepth = 64

var (
	cassetteGUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	cassetteMaskPattern = regexp.MustCompile(`^\*+$`)
)

// cassetteNormaliseKey lowercases a key and drops '-' and '_' so that
// "client_secret", "X-Api-Key" and "privateKey" match the plain fragments.
func cassetteNormaliseKey(key string) string {
	return strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(key))
}

// cassetteKeyIsSensitive reports whether a key's value must be redacted.
func cassetteKeyIsSensitive(key string) bool {
	k := cassetteNormaliseKey(key)
	if _, exempt := cassetteRedactionExemptKeys[k]; exempt {
		return false
	}
	for _, fragment := range cassetteSensitiveKeyFragments {
		if strings.Contains(k, fragment) {
			return true
		}
	}
	return false
}

// cassetteKeepValue reports whether a string under a sensitive key carries no
// secret and is kept as recorded (see the carve-outs in the comment above).
func cassetteKeepValue(s string, isResponse bool) bool {
	if strings.TrimSpace(s) == "" || s == cassetteRedactedPlaceholder {
		return true
	}
	return isResponse && (cassetteMaskPattern.MatchString(s) || cassetteGUIDPattern.MatchString(s))
}

// redactCassetteInteraction scrubs credentials from a recorded interaction. It is
// the recorder's BeforeSaveHook.
func redactCassetteInteraction(i *cassette.Interaction) error {
	delete(i.Request.Headers, "Authorization")

	if body, changed := redactCassetteRequestBody(i.Request.Body, i.Request.Headers.Get("Content-Type")); changed {
		i.Request.Body = body
		i.Request.ContentLength = int64(len(body))
	}
	redactCassetteForm(i.Request.Form)

	if body, changed := redactCassetteJSONBody(i.Response.Body, true); changed {
		i.Response.Body = body
		i.Response.ContentLength = int64(len(body))
		if i.Response.Headers.Get("Content-Length") != "" {
			i.Response.Headers.Set("Content-Length", strconv.Itoa(len(body)))
		}
	}
	return nil
}

// redactCassetteRequestBody redacts a JSON or form-encoded request body.
func redactCassetteRequestBody(body, contentType string) (string, bool) {
	if body, changed := redactCassetteJSONBody(body, false); changed {
		return body, true
	}
	if !strings.Contains(strings.ToLower(contentType), "application/x-www-form-urlencoded") {
		return body, false
	}
	values, err := url.ParseQuery(body)
	if err != nil || !redactCassetteForm(values) {
		return body, false
	}
	return values.Encode(), true
}

// redactCassetteForm redacts sensitive keys of form values in place.
func redactCassetteForm(values url.Values) bool {
	changed := false
	for key, vals := range values {
		if !cassetteKeyIsSensitive(key) {
			continue
		}
		for idx, v := range vals {
			if !cassetteKeepValue(v, false) {
				vals[idx] = cassetteRedactedPlaceholder
				changed = true
			}
		}
	}
	return changed
}

// redactCassetteJSONBody redacts a body that holds a JSON object or array. Any
// other body is returned unchanged.
func redactCassetteJSONBody(body string, isResponse bool) (string, bool) {
	if !cassetteLooksLikeJSONContainer(body) {
		return body, false
	}
	v, err := cassetteDecodeJSON(body)
	if err != nil {
		return body, false
	}
	redacted, changed := redactCassetteValue(v, false, false, isResponse, 0)
	if !changed {
		return body, false
	}
	encoded, err := cassetteEncodeJSON(redacted)
	if err != nil {
		return body, false
	}
	return encoded, true
}

// redactCassetteValue walks a decoded JSON value. sensitiveParent is true when
// the value sits under a sensitive key; pamEntry is true when the value is an
// entry of a PAM ProviderTypeParamValues array.
func redactCassetteValue(v interface{}, sensitiveParent, pamEntry, isResponse bool, depth int) (interface{}, bool) {
	if depth > cassetteMaxRedactionDepth {
		return v, false
	}
	switch t := v.(type) {
	case map[string]interface{}:
		changed := false
		for key, child := range t {
			norm := cassetteNormaliseKey(key)
			redactChild := cassetteKeyIsSensitive(key) ||
				((sensitiveParent || pamEntry) && (norm == "value" || norm == "secretvalue"))
			if s, ok := child.(string); ok && redactChild {
				if !cassetteKeepValue(s, isResponse) {
					t[key] = cassetteRedactedPlaceholder
					changed = true
				}
				continue
			}
			if arr, ok := child.([]interface{}); ok {
				if _, pam := cassettePAMParamValueKeys[norm]; pam {
					for idx, entry := range arr {
						if newEntry, c := redactCassetteValue(entry, false, true, isResponse, depth+1); c {
							arr[idx] = newEntry
							changed = true
						}
					}
					continue
				}
			}
			if newChild, c := redactCassetteValue(child, redactChild, false, isResponse, depth+1); c {
				t[key] = newChild
				changed = true
			}
		}
		return t, changed
	case []interface{}:
		changed := false
		for idx, elem := range t {
			if s, ok := elem.(string); ok && sensitiveParent {
				if !cassetteKeepValue(s, isResponse) {
					t[idx] = cassetteRedactedPlaceholder
					changed = true
				}
				continue
			}
			if newElem, c := redactCassetteValue(elem, sensitiveParent, false, isResponse, depth+1); c {
				t[idx] = newElem
				changed = true
			}
		}
		return t, changed
	case string:
		// A string that itself holds a JSON object or array (e.g. string-encoded
		// store Properties): redact inside it and re-encode it as a string.
		if !cassetteLooksLikeJSONContainer(t) {
			return t, false
		}
		inner, err := cassetteDecodeJSON(t)
		if err != nil {
			return t, false
		}
		redacted, changed := redactCassetteValue(inner, false, false, isResponse, depth+1)
		if !changed {
			return t, false
		}
		encoded, err := cassetteEncodeJSON(redacted)
		if err != nil {
			return t, false
		}
		return encoded, true
	default:
		return v, false
	}
}

// cassetteLooksLikeJSONContainer reports whether s starts like a JSON object or
// array, so that only plausible candidates are decoded.
func cassetteLooksLikeJSONContainer(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")
}

// cassetteDecodeJSON decodes exactly one JSON value, keeping numbers as
// json.Number so that large integer IDs survive a re-encode unchanged.
func cassetteDecodeJSON(s string) (interface{}, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v interface{}
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return v, nil
}

// cassetteEncodeJSON encodes compactly without HTML escaping and without the
// trailing newline json.Encoder adds.
func cassetteEncodeJSON(v interface{}) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
