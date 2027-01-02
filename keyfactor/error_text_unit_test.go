package keyfactor

// Static check for a bug class that shipped in error diagnostics: a message built as
//
//	"Error creating certificate store: %s"+err.Error()
//
// is not a format string, so the user sees a literal "%s" followed by the error text. The compiler and go vet
// accept it (the left operand is a plain string), and a test that only checks the diagnostic's severity passes.
// The check parses the package's non-test sources and fails on any "+" chain that joins a string literal
// containing a printf verb with an `.Error()` call, unless the chain sits inside a printf-style call
// (fmt.Sprintf, fmt.Errorf, ...), where the verb is legitimate.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var printfVerbPattern = regexp.MustCompile(`%[-+# 0-9.*]*[a-zA-Z]`)

// findVerbConcatenatedWithError returns "file:line: <literal>" for every "+" chain in src that joins a string
// literal holding a printf verb with an .Error() call outside a printf-style call.
func findVerbConcatenatedWithError(t *testing.T, filename string, src interface{}) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", filename, err)
	}

	var (
		stack []ast.Node
		found []string
	)
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)

		be, ok := n.(*ast.BinaryExpr)
		if !ok || be.Op != token.ADD {
			return true
		}
		// Examine each chain once, from its outermost "+".
		if len(stack) >= 2 {
			if parent, isBin := stack[len(stack)-2].(*ast.BinaryExpr); isBin && parent.Op == token.ADD {
				return true
			}
		}
		if insidePrintfCall(stack) {
			return true
		}

		var verbLiteral string
		var hasErrorCall bool
		var flatten func(e ast.Expr)
		flatten = func(e ast.Expr) {
			switch x := e.(type) {
			case *ast.BinaryExpr:
				if x.Op == token.ADD {
					flatten(x.X)
					flatten(x.Y)
				}
			case *ast.ParenExpr:
				flatten(x.X)
			case *ast.BasicLit:
				if x.Kind != token.STRING {
					return
				}
				s, uerr := strconv.Unquote(x.Value)
				if uerr != nil {
					return
				}
				if printfVerbPattern.MatchString(strings.ReplaceAll(s, "%%", "")) && verbLiteral == "" {
					verbLiteral = s
				}
			case *ast.CallExpr:
				if sel, isSel := x.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Error" && len(x.Args) == 0 {
					hasErrorCall = true
				}
			}
		}
		flatten(be)

		if verbLiteral != "" && hasErrorCall {
			found = append(found, fset.Position(be.Pos()).String()+": "+strconv.Quote(verbLiteral))
		}
		return true
	})
	return found
}

// insidePrintfCall reports whether any enclosing call in stack is printf-style (its name ends in "f":
// Sprintf, Errorf, Fatalf, Logf, ...), where a verb in a concatenated format string is legitimate.
func insidePrintfCall(stack []ast.Node) bool {
	for _, n := range stack {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			continue
		}
		var name string
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fn.Sel.Name
		case *ast.Ident:
			name = fn.Name
		}
		if strings.HasSuffix(name, "f") {
			return true
		}
	}
	return false
}

// TestUnitErrorTextHasNoLiteralVerbBeforeErrorCall fails on any non-test source in this package that builds
// error text as "…%s"+err.Error().
func TestUnitErrorTextHasNoLiteralVerbBeforeErrorCall(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		for _, hit := range findVerbConcatenatedWithError(t, file, nil) {
			t.Errorf("a printf verb in a string that is concatenated with .Error() is printed literally: %s", hit)
		}
	}
}

// TestUnitErrorTextCheckDetectsTheBug proves the check above fires on the shape it exists for, and stays quiet on
// legitimate uses, so a passing run of the package scan means something.
func TestUnitErrorTextCheckDetectsTheBug(t *testing.T) {
	const src = `package p

import "fmt"

func bad(err error) {
	add("Error creating certificate store", "Error creating certificate store: %s"+err.Error())
	add("x", "Failed: %d items, reason: %v. "+"more "+err.Error())
}

func good(err error, n int) {
	add("x", "Could not create the certificate store: "+err.Error())
	add("x", fmt.Sprintf("Failed with %d items: ", n)+err.Error())
	add("x", fmt.Sprintf("Failed with %d items: "+err.Error(), n))
	add("x", "100%% sure it failed: "+err.Error())
	_ = fmt.Errorf("wrap %s: "+err.Error(), "x")
}
`
	got := findVerbConcatenatedWithError(t, "p.go", src)
	if len(got) != 2 {
		t.Fatalf("detected %d problems, want exactly the 2 in bad(): %v", len(got), got)
	}
	for _, hit := range got {
		if !strings.HasPrefix(hit, "p.go:6:") && !strings.HasPrefix(hit, "p.go:7:") {
			t.Errorf("detected a problem outside bad(): %s", hit)
		}
	}
}
