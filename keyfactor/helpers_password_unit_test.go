package keyfactor

import (
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingReader is an entropy source that always fails, standing in for an
// unavailable system random number generator.
type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("simulated entropy failure") }

// useRandSource swaps the password entropy source for the duration of a test.
func useRandSource(t *testing.T, r io.Reader) {
	t.Helper()
	orig := passwordRandSource
	passwordRandSource = r
	t.Cleanup(func() { passwordRandSource = orig })
}

// TestUnitGeneratePassword_Composition pins the composition rules that the
// crypto/rand rewrite must keep: exact length (when the minimums fit), at least
// the requested number of special, numeric and uppercase characters, and only
// characters from the documented sets.
func TestUnitGeneratePassword_Composition(t *testing.T) {
	cases := []struct {
		name                        string
		length, special, digits, up int
	}{
		{"defaults-like", 16, 2, 2, 2},
		{"long", 64, 5, 7, 9},
		{"only-minimums", 9, 3, 3, 3},
		{"no-minimums", 24, 0, 0, 0},
		{"single-char", 1, 0, 0, 0},
		{"empty", 0, 0, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 200; i++ {
				pw, err := generatePassword(tc.length, tc.special, tc.digits, tc.up)
				require.NoError(t, err)
				require.Len(t, pw, tc.length)

				var specials, digits, uppers int
				for _, c := range pw {
					switch {
					case strings.ContainsRune(specialCharSet, c):
						specials++
					case strings.ContainsRune(numberSet, c):
						digits++
					case strings.ContainsRune(upperCharSet, c):
						uppers++
					case strings.ContainsRune(lowerCharSet, c):
					default:
						t.Fatalf("password %q contains %q, which is not in any allowed character set", pw, c)
					}
				}
				// Special characters are only ever added as the guaranteed minimum.
				assert.Equal(t, tc.special, specials, "special characters in %q", pw)
				assert.GreaterOrEqual(t, digits, tc.digits, "digits in %q", pw)
				assert.GreaterOrEqual(t, uppers, tc.up, "uppercase letters in %q", pw)
			}
		})
	}
}

// TestUnitGeneratePassword_MinimumsExceedLength keeps the historical behaviour
// when the requested minimums add up to more than the length: every minimum is
// still honoured and the result is as long as the minimums need.
func TestUnitGeneratePassword_MinimumsExceedLength(t *testing.T) {
	pw, err := generatePassword(4, 3, 3, 3)
	require.NoError(t, err)
	assert.Len(t, pw, 9)
}

// TestUnitGeneratePassword_EntropyFailureIsReturned proves that a failure of the
// random number generator is returned to the caller and never turned into an
// empty or partial password (which would then protect a private key).
func TestUnitGeneratePassword_EntropyFailureIsReturned(t *testing.T) {
	useRandSource(t, failingReader{})

	pw, err := generatePassword(16, 2, 2, 2)
	require.Error(t, err)
	assert.Empty(t, pw, "no password may be returned when the entropy source fails")
	assert.Contains(t, err.Error(), "simulated entropy failure")

	// The same must hold for a password with no guaranteed minimums.
	pw, err = generatePassword(2, 0, 0, 0)
	require.Error(t, err)
	assert.Empty(t, pw)
}

// TestUnitGeneratePassword_ShuffleMovesGuaranteedCharacters shows the final
// shuffle really mixes the positions: the guaranteed special characters are
// appended first, so without a working shuffle they would always lead the
// password.
func TestUnitGeneratePassword_ShuffleMovesGuaranteedCharacters(t *testing.T) {
	moved := false
	for i := 0; i < 300 && !moved; i++ {
		pw, err := generatePassword(20, 3, 0, 0)
		require.NoError(t, err)
		for _, c := range pw[3:] {
			if strings.ContainsRune(specialCharSet, c) {
				moved = true
				break
			}
		}
	}
	assert.True(t, moved, "special characters never left the first three positions in 300 passwords: the shuffle is not working")
}

// TestUnitCryptoRandIntn_BoundsAndDistribution checks the index chooser: it
// rejects a non-positive bound, always stays inside [0, n), and shows no
// modulo bias for a bound that does not divide 256 (a plain `byte % n` would
// favour the low residues here).
func TestUnitCryptoRandIntn_BoundsAndDistribution(t *testing.T) {
	_, err := cryptoRandIntn(0)
	require.Error(t, err)
	_, err = cryptoRandIntn(-3)
	require.Error(t, err)

	for i := 0; i < 50; i++ {
		v, err := cryptoRandIntn(1)
		require.NoError(t, err)
		assert.Equal(t, 0, v)
	}

	const n, samples = 7, 70000
	counts := make([]int, n)
	for i := 0; i < samples; i++ {
		v, err := cryptoRandIntn(n)
		require.NoError(t, err)
		require.GreaterOrEqual(t, v, 0)
		require.Less(t, v, n)
		counts[v]++
	}
	expected := samples / n // 10000; the standard deviation is about 92
	for v, c := range counts {
		assert.InDelta(t, expected, c, 700, "value %d was drawn %d times, expected about %d", v, c, expected)
	}
}

// TestUnitNoMathRandInProviderCode guards the whole provider package against
// math/rand coming back: it is a predictable generator and must never feed a
// password or any other secret. (Test files are not inspected.)
func TestUnitNoMathRandInProviderCode(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		require.NoError(t, err, name)
		checked++
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.NotContains(t, []string{"math/rand", "math/rand/v2"}, path,
				"%s imports %s: use crypto/rand for anything secret", name, path)
		}
	}
	assert.Greater(t, checked, 10, "expected to inspect the provider's non-test source files")
}
