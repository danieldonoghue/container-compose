// Package archtest checks architecture rules from DESIGN.md that the compiler cannot check.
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
			// cmd/ uses syscall for signal names. internal/state and internal/plugin use it for Stat_t
			// and O_NOFOLLOW (SECURITY.md §5, §6). A review must examine each new use.
			syscallOK := strings.HasPrefix(rel, "cmd"+string(filepath.Separator)) ||
				rel == filepath.Join("internal", "state", "state.go") ||
				rel == filepath.Join("internal", "plugin", "plugin.go")
			if path == "os/exec" || (path == "syscall" && !syscallOK) {
				t.Errorf("%s imports %s; only internal/runtime may start processes", rel, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
