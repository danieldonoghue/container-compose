package project

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// MaxReferencedFiles limits the files that include and extends can add (SECURITY.md T12).
const MaxReferencedFiles = 256

type refFile struct {
	path  string
	bases []string // directories that a relative path in this file can be relative to
}

// checkReferences follows include and extends through all files before compose-go reads them. Each
// file, project_directory and env_file that they name must be in the project directory, and each file
// gets the size limit. Values must not use interpolation, so the check sees the paths that compose-go
// uses (SECURITY.md §4a).
func checkReferences(dir string, files []string) error {
	queue := make([]refFile, 0, len(files))
	for _, f := range files {
		queue = append(queue, refFile{f, []string{dir, filepath.Dir(f)}})
	}
	seen := map[string]bool{}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		key, err := filepath.EvalSymlinks(f.path)
		if err != nil {
			continue // compose-go gives the error
		}
		if seen[key] {
			continue
		}
		if seen[key] = true; len(seen) > MaxReferencedFiles {
			return Errorf("include and extends name more than %d files", MaxReferencedFiles)
		}
		if err := checkFiles([]string{f.path}); err != nil {
			return err
		}
		docs, err := yamlDocuments(f.path)
		if err != nil {
			return Errorf("%s: %s", strconv.Quote(f.path), quoteMsg(err.Error()))
		}
		for _, doc := range docs {
			next, err := references(dir, f, doc)
			if err != nil {
				return err
			}
			queue = append(queue, next...)
		}
	}
	return nil
}

func yamlDocuments(path string) ([]map[string]any, error) {
	r, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var docs []map[string]any
	dec := yaml.NewDecoder(r)
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
}

// references checks the include and extends entries of one document and gives the files they add.
func references(dir string, f refFile, doc map[string]any) ([]refFile, error) {
	var next []refFile
	check := func(what string, v any) ([]string, error) {
		var vals []string
		switch v := v.(type) {
		case nil:
		case string:
			vals = []string{v}
		case []any:
			for _, e := range v {
				s, ok := e.(string)
				if !ok {
					return nil, Errorf("%s in %s: each value must be a string", what, strconv.Quote(f.path))
				}
				vals = append(vals, s)
			}
		default:
			return nil, Errorf("%s in %s: the value must be a string or a list", what, strconv.Quote(f.path))
		}
		var out []string
		for _, s := range vals {
			if strings.Contains(s, "$") {
				return nil, Errorf("%s %s in %s: the tool does not permit interpolation in this setting", what, strconv.Quote(s), strconv.Quote(f.path))
			}
			for _, base := range f.bases {
				p := s
				if !filepath.IsAbs(p) {
					p = filepath.Join(base, p)
				}
				if err := insideDir(dir, p); err != nil {
					return nil, Errorf("%s %s in %s: %s", what, strconv.Quote(s), strconv.Quote(f.path), quoteMsg(err.Error()))
				}
			}
			out = append(out, s)
		}
		return out, nil
	}
	abs := func(base, p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, p)
	}

	if inc, ok := doc["include"]; ok && inc != nil {
		list, ok := inc.([]any)
		if !ok {
			return nil, Errorf("include in %s: the value must be a list", strconv.Quote(f.path))
		}
		for _, e := range list {
			var paths, envs []string
			var projectDir string
			var err error
			switch e := e.(type) {
			case string:
				if paths, err = check("include", e); err != nil {
					return nil, err
				}
			case map[string]any:
				if paths, err = check("include path", e["path"]); err != nil {
					return nil, err
				}
				pd, err := check("include project_directory", e["project_directory"])
				if err != nil {
					return nil, err
				}
				if len(pd) > 0 {
					projectDir = abs(f.bases[0], pd[0])
				}
				if envs, err = check("include env_file", e["env_file"]); err != nil {
					return nil, err
				}
			default:
				return nil, Errorf("include in %s: each entry must be a string or a mapping", strconv.Quote(f.path))
			}
			if len(paths) == 0 {
				continue
			}
			if projectDir == "" {
				projectDir = filepath.Dir(abs(f.bases[0], paths[0]))
			}
			if len(envs) == 0 {
				// compose-go reads the .env of the included project; it can be a symlink that points out.
				if err := insideDir(dir, filepath.Join(projectDir, ".env")); err != nil {
					return nil, Errorf("include in %s: %s", strconv.Quote(f.path), quoteMsg(err.Error()))
				}
			}
			for _, p := range paths {
				for _, base := range f.bases {
					q := abs(base, p)
					next = append(next, refFile{q, []string{projectDir, filepath.Dir(q)}})
				}
			}
		}
	}

	services, _ := doc["services"].(map[string]any)
	for name, s := range services {
		svc, _ := s.(map[string]any)
		ext, _ := svc["extends"].(map[string]any)
		if ext == nil || ext["file"] == nil {
			continue
		}
		files, err := check(fmt.Sprintf("services.%s.extends.file", name), ext["file"])
		if err != nil {
			return nil, err
		}
		for _, p := range files {
			for _, base := range f.bases {
				q := abs(base, p)
				next = append(next, refFile{q, append([]string{filepath.Dir(q)}, f.bases...)})
			}
		}
	}
	return next, nil
}
