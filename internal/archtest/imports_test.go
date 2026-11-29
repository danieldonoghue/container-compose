// Package archtest enforces architecture rules from DESIGN.md that the compiler can't.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Only internal/runtime may start processes (DESIGN.md §3, SECURITY.md §5).
func TestOnlyRuntimeImportsOsExec(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if strings.HasPrefix(rel, filepath.Join("internal", "runtime")+string(filepath.Separator)) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			// syscall is allowed in cmd/ for signal names only.
			inCmd := strings.HasPrefix(rel, "cmd"+string(filepath.Separator))
			if path == "os/exec" || (path == "syscall" && !inCmd) {
				t.Errorf("%s imports %s; only internal/runtime may start processes", rel, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
