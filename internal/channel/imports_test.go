package channel

import (
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The core knows no channel, no coding agent and no cloud: it imports nothing of
// this repo but the words about a newer file, and names none of them in code.
func TestTheCoreKnowsNobody(t *testing.T) {
	names := regexp.MustCompile(`(?i)telegram|slack|google|discord|claude|anthropic|codex|openai|opencode|\baws\b|amazon|azure`)
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		seen++
		file, err := parser.ParseFile(gotoken.NewFileSet(), f.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range file.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			if strings.HasPrefix(path, "github.com/culiops/") && path != "github.com/culiops/culibox/internal/datacompat" {
				t.Errorf("%s imports %s", f.Name(), path)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			word := ""
			switch n := n.(type) {
			case *ast.Ident:
				word = n.Name
			case *ast.BasicLit:
				word = n.Value
			}
			if names.MatchString(word) {
				t.Errorf("%s names one: %s", f.Name(), word)
			}
			return true
		})
	}
	if seen < 8 {
		t.Fatalf("only %d files were read", seen)
	}
}
