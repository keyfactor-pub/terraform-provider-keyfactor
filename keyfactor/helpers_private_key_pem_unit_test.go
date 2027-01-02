package keyfactor

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/Keyfactor/keyfactor-go-client/v3/api"
	pkcs12 "github.com/spbsoluble/go-pkcs12"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// decodeSingleKeyBlock decodes exactly one PEM block and returns it.
func decodeSingleKeyBlock(t *testing.T, keyPEM string) *pem.Block {
	t.Helper()
	block, rest := pem.Decode([]byte(keyPEM))
	require.NotNil(t, block, "output is not PEM: %q", keyPEM)
	assert.Empty(t, rest, "exactly one PEM block expected")
	return block
}

// assertEd25519PKCS8 parses a PEM key as PKCS#8 and checks it is the expected Ed25519 key, by value and
// by signing: a key that merely parses is not enough.
func assertEd25519PKCS8(t *testing.T, keyPEM string, want ed25519.PrivateKey) {
	t.Helper()
	block := decodeSingleKeyBlock(t, keyPEM)
	require.Equal(t, "PRIVATE KEY", block.Type, "an Ed25519 key is a PKCS#8 PRIVATE KEY block")
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	require.NoError(t, err, "the output must be valid PKCS#8")
	got, ok := parsed.(ed25519.PrivateKey)
	require.True(t, ok, "parsed key is %T, want ed25519.PrivateKey", parsed)
	assert.True(t, want.Equal(got), "the parsed key must be the original key")

	msg := []byte("keyfactor terraform provider")
	assert.True(t, ed25519.Verify(want.Public().(ed25519.PublicKey), msg, ed25519.Sign(got, msg)),
		"the parsed key must sign for the original public key")
}

// TestUnitParsePrivateKey_Ed25519IsPKCS8 is the regression test for Ed25519 keys being written as a block
// labelled "OPENSSH PRIVATE KEY" that held only the raw 32-byte seed, which no tool can read.
func TestUnitParsePrivateKey_Ed25519IsPKCS8(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	keyPEM, diags := parsePrivateKey(context.Background(), priv)

	require.False(t, diags.HasError(), "%v", diags)
	assert.NotContains(t, keyPEM, "OPENSSH")
	assertEd25519PKCS8(t, keyPEM, priv)
}

// RSA and EC keys keep their existing PEM conventions (PKCS#1 and SEC1).
func TestUnitParsePrivateKey_RSAAndECUnchanged(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	rsaPEM, diags := parsePrivateKey(context.Background(), rsaKey)
	require.False(t, diags.HasError())
	block := decodeSingleKeyBlock(t, rsaPEM)
	assert.Equal(t, "RSA PRIVATE KEY", block.Type)
	parsedRSA, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	require.NoError(t, err)
	assert.True(t, rsaKey.Equal(parsedRSA))

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ecPEM, diags := parsePrivateKey(context.Background(), ecKey)
	require.False(t, diags.HasError())
	block = decodeSingleKeyBlock(t, ecPEM)
	assert.Equal(t, "EC PRIVATE KEY", block.Type)
	parsedEC, err := x509.ParseECPrivateKey(block.Bytes)
	require.NoError(t, err)
	assert.True(t, ecKey.Equal(parsedEC))
}

// ed448PKCS8 builds a syntactically valid PKCS#8 PrivateKeyInfo for Ed448 (OID 1.3.101.113), the way an
// Ed448 key appears in a PKCS#12 file. Go cannot parse it, which is why it travels as opaque DER.
func ed448PKCS8(t *testing.T) []byte {
	t.Helper()
	seed := make([]byte, 57)
	_, err := rand.Read(seed)
	require.NoError(t, err)
	inner, err := asn1.Marshal(seed) // CurvePrivateKey ::= OCTET STRING
	require.NoError(t, err)
	der, err := asn1.Marshal(struct {
		Version    int
		Algorithm  pkix.AlgorithmIdentifier
		PrivateKey []byte
	}{
		Version:    0,
		Algorithm:  pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 3, 101, 113}},
		PrivateKey: inner,
	})
	require.NoError(t, err)
	return der
}

// An algorithm Go's x509 cannot parse (Ed448) used to fail with "Unsupported private key type"; its
// PKCS#8 DER is now emitted as a PRIVATE KEY block unchanged.
func TestUnitParsePrivateKey_Ed448OpaqueKeyIsPKCS8(t *testing.T) {
	der := ed448PKCS8(t)

	keyPEM, diags := parsePrivateKey(context.Background(), &pkcs12.OpaquePrivateKey{
		AlgorithmOID: asn1.ObjectIdentifier{1, 3, 101, 113},
		DER:          der,
	})

	require.False(t, diags.HasError(), "%v", diags)
	block := decodeSingleKeyBlock(t, keyPEM)
	assert.Equal(t, "PRIVATE KEY", block.Type)
	assert.Equal(t, der, block.Bytes, "the PKCS#8 DER must be passed through untouched")

	empty, diags := parsePrivateKey(context.Background(), &pkcs12.OpaquePrivateKey{})
	assert.False(t, diags.HasError())
	assert.Empty(t, empty)
	assert.NotEmpty(t, diags.Warnings(), "an empty opaque key is reported, not silently dropped")
}

func TestUnitParsePrivateKey_UnsupportedTypeIsStillAnError(t *testing.T) {
	_, diags := parsePrivateKey(context.Background(), "not a key")
	assert.True(t, diags.HasError())
}

// goClientEd25519PEM is what keyfactor-go-client's EncodePrivateKey writes for an Ed25519 key: the raw
// 64-byte Go representation under a "PRIVATE KEY" label.
func goClientEd25519PEM(priv ed25519.PrivateKey) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}))
}

func TestUnitNormalizePrivateKeyPEM(t *testing.T) {
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	t.Run("raw go-client Ed25519 bytes become PKCS#8", func(t *testing.T) {
		got := normalizePrivateKeyPEM(goClientEd25519PEM(ed))
		assertEd25519PKCS8(t, got, ed)
	})

	t.Run("already valid PKCS#8 is returned unchanged", func(t *testing.T) {
		der, err := x509.MarshalPKCS8PrivateKey(ed)
		require.NoError(t, err)
		in := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
		assert.Equal(t, in, normalizePrivateKeyPEM(in))
	})

	t.Run("RSA and EC blocks are returned unchanged", func(t *testing.T) {
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		require.NoError(t, err)
		in := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))
		assert.Equal(t, in, normalizePrivateKeyPEM(in))

		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		ecDER, err := x509.MarshalECPrivateKey(ecKey)
		require.NoError(t, err)
		in = string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER}))
		assert.Equal(t, in, normalizePrivateKeyPEM(in))
	})

	t.Run("an Ed448 PKCS#8 block Go cannot parse is returned unchanged", func(t *testing.T) {
		in := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ed448PKCS8(t)}))
		assert.Equal(t, in, normalizePrivateKeyPEM(in))
	})

	t.Run("a 64-byte block that is not an Ed25519 key is not rewritten", func(t *testing.T) {
		garbage := make([]byte, ed25519.PrivateKeySize)
		_, err := rand.Read(garbage)
		require.NoError(t, err)
		in := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: garbage}))
		assert.Equal(t, in, normalizePrivateKeyPEM(in))
	})

	t.Run("empty and non-PEM input are returned unchanged", func(t *testing.T) {
		assert.Equal(t, "", normalizePrivateKeyPEM(""))
		assert.Equal(t, "not pem", normalizePrivateKeyPEM("not pem"))
	})
}

// selfSignedPFX returns a PFX holding key and a self-signed certificate for it.
func selfSignedPFX(t *testing.T, key interface{}, pub interface{}, password string) []byte {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "pfx.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pfx, err := pkcs12.Encode(rand.Reader, key, cert, nil, password)
	require.NoError(t, err)
	return pfx
}

// TestUnitUnpackPKCS12_Ed25519KeyIsPKCS8 is the end-to-end form of the PFX enrollment path: an Ed25519 PFX
// is unpacked and the private key PEM must parse back to the key that went in. keyfactor-go-client's
// api.UnpackPkcs12 alone returns a "PRIVATE KEY" block that does not parse as PKCS#8.
func TestUnitUnpackPKCS12_Ed25519KeyIsPKCS8(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	pfx := selfSignedPFX(t, priv, pub, "pw")

	keyPEM, certPEM, chain, err := unpackPKCS12(pfx, "pw")

	require.NoError(t, err)
	assertEd25519PKCS8(t, keyPEM, priv)
	assert.Contains(t, certPEM, "BEGIN CERTIFICATE")
	assert.Empty(t, chain)

	// Documents why the wrapper exists: the library's own output is not parseable.
	// (If this ever starts to pass, the library is fixed and the wrapper becomes a no-op.)
	rawPEM, _, _, rawErr := api.UnpackPkcs12(pfx, "pw")
	require.NoError(t, rawErr)
	rawBlock := decodeSingleKeyBlock(t, rawPEM)
	if _, parseErr := x509.ParsePKCS8PrivateKey(rawBlock.Bytes); parseErr == nil {
		t.Log("keyfactor-go-client now emits valid PKCS#8 for Ed25519; unpackPKCS12's repair is a no-op")
	}
}

// RSA and EC PFX keys come through the wrapper exactly as the library returns them.
func TestUnitUnpackPKCS12_OtherKeyTypesUnchanged(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		key, pub interface{}
		label    string
	}{
		"rsa": {rsaKey, &rsaKey.PublicKey, "RSA PRIVATE KEY"},
		"ec":  {ecKey, &ecKey.PublicKey, "EC PRIVATE KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			pfx := selfSignedPFX(t, tc.key, tc.pub, "pw")
			viaWrapper, _, _, err := unpackPKCS12(pfx, "pw")
			require.NoError(t, err)
			direct, _, _, err := api.UnpackPkcs12(pfx, "pw")
			require.NoError(t, err)
			assert.Equal(t, direct, viaWrapper)
			assert.Equal(t, tc.label, decodeSingleKeyBlock(t, viaWrapper).Type)
		})
	}

	_, _, _, err = unpackPKCS12(selfSignedPFX(t, rsaKey, &rsaKey.PublicKey, "pw"), "wrong password")
	assert.Error(t, err, "an unpack failure is still returned")
}
