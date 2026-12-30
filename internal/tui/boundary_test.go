package tui

import (
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"
)

// TestImportBoundary enforces a rule of the design: the TUI is a pure
// front-end. Its non-test files may import only the seagull packages in
// allowed. Anything else under internal/ fails, the controller, the sync
// engine, the runtimes and the store, and their sub-packages (client/local,
// runtime/mem, runtime/docker) too.
func TestImportBoundary(t *testing.T) {
	const root = "github.com/lthiagol/seagull/internal/"
	allowed := map[string]bool{
		root + "client":    true,
		root + "model":     true,
		root + "plaintext": true,
		root + "theme":     true,
	}
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	files := 0
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			files++
			for _, imp := range f.Imports {
				path := importPath(imp.Path.Value)
				if strings.HasPrefix(path, root) && !allowed[path] {
					t.Errorf("%s imports %s: the TUI imports internal/client, model, plaintext and theme only", fset.Position(f.Pos()).Filename, path)
				}
			}
		}
	}
	if files == 0 {
		t.Fatal("no non-test files parsed: the boundary check would pass vacuously")
	}
}

func importPath(quoted string) string { return quoted[1 : len(quoted)-1] }
