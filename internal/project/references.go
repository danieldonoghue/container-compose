package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

// MaxReferencedFiles limits the files that include and extends can add (SECURITY.md T12).
const MaxReferencedFiles = 256

type refFile struct {
	path  string   // absolute
	bases []string // directories that a relative path in this file can be relative to
	// via is "" for a file of the user, "include" or "extends". In nested files, compose-go joins some
	// relative paths with a relative working directory, so the result depends on the current directory.
	via string
}

// checkReferences follows include and extends through all files before compose-go reads them. Each
// file, project_directory and env_file that they name must be in the project directory, and each file
// gets the size limit. compose-go decodes each file (!reset, !override, merge keys), so the check sees
// the values that compose-go uses. Values must not use interpolation (SECURITY.md §4a).
func checkReferences(ctx context.Context, dir string, files []string, env map[string]string) error {
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	ports := 0
	queue := make([]refFile, 0, len(files))
	for _, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			return Errorf("%s", quoteMsg(err.Error()))
		}
		queue = append(queue, refFile{abs, []string{dir, filepath.Dir(abs)}, ""})
	}
	seen := map[string]bool{}     // a file in one context: the bases and the nesting change the check
	distinct := map[string]bool{} // distinct files, for the limit
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		resolved, err := filepath.EvalSymlinks(f.path)
		if err != nil {
			continue // compose-go gives the error
		}
		key := resolved + "\x00" + f.via + "\x00" + strings.Join(f.bases, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		if distinct[resolved] = true; len(distinct) > MaxReferencedFiles {
			return Errorf("include and extends name more than %d files", MaxReferencedFiles)
		}
		if len(seen) > 4*MaxReferencedFiles {
			return Errorf("include and extends name the same files in too many ways")
		}
		if err := checkFiles([]string{f.path}); err != nil {
			return err
		}
		model, err := fileModel(ctx, f.path)
		if err != nil {
			return Errorf("%s: %s", strconv.Quote(f.path), quoteMsg(err.Error()))
		}
		next, err := references(dir, f, model)
		if err != nil {
			return err
		}
		if ports += portCount(model, lookup); ports > MaxPublishedPorts {
			return Errorf("the Compose files publish more than %d ports; compose-go would make an entry for each one", MaxPublishedPorts)
		}
		queue = append(queue, next...)
	}
	return nil
}

// fileModel gives the model of one file, decoded by compose-go, without include, extends,
// interpolation, normalization and validation. compose-go applies include and extends to each YAML
// document, but the model merges the documents, so a later document could hide an entry. Thus a file
// must have one document.
func fileModel(ctx context.Context, path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for n := 0; ; n++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, errors.New("the file has more than one YAML document; the tool does not support this")
		}
	}
	return loader.LoadModelWithContext(ctx, types.ConfigDetails{
		WorkingDir:  filepath.Dir(path),
		ConfigFiles: []types.ConfigFile{{Filename: path}},
		Environment: types.Mapping{},
	}, func(o *loader.Options) {
		o.SkipInclude, o.SkipExtends, o.SkipInterpolation = true, true, true
		o.SkipNormalization, o.SkipConsistencyCheck, o.SkipValidation = true, true, true
		o.SkipResolveEnvironment, o.SkipResolveLabels, o.SkipDefaultValues = true, true, true
		o.ResolvePaths = false
		o.SetProjectName("reference-check", true)
	})
}

var includeKeys = []string{"path", "project_directory", "env_file"}

// references checks the include and extends entries of one file and gives the files they add.
func references(dir string, f refFile, doc map[string]any) ([]refFile, error) {
	var next []refFile
	q := strconv.Quote(f.path)
	strs := func(what string, v any) ([]string, error) {
		switch v := v.(type) {
		case nil:
			return nil, nil
		case string:
			return []string{v}, nil
		case []any:
			var out []string
			for _, e := range v {
				s, ok := e.(string)
				if !ok {
					return nil, Errorf("%s in %s: each value must be a string", what, q)
				}
				out = append(out, s)
			}
			return out, nil
		}
		return nil, Errorf("%s in %s: the value must be a string or a list", what, q)
	}
	// check refuses interpolation and, in nested files, relative paths (see refFile.via). It
	// examines each other value against each base.
	check := func(what string, vals []string, relativeOK bool) error {
		for _, s := range vals {
			if strings.Contains(s, "$") {
				return Errorf("%s %s in %s: the tool does not permit interpolation in this setting", what, strconv.Quote(s), q)
			}
			if !filepath.IsAbs(s) && !relativeOK {
				return Errorf("%s %s in %s: a relative path is not supported in a file from include or extends; use a path in the first file", what, strconv.Quote(s), q)
			}
			for _, base := range f.bases {
				if err := insideDir(dir, abs(base, s)); err != nil {
					return Errorf("%s %s in %s: %s", what, strconv.Quote(s), q, quoteMsg(err.Error()))
				}
			}
		}
		return nil
	}
	nested := f.via != ""
	fromExtends := f.via == "extends"

	if inc, ok := doc["include"]; ok && inc != nil {
		list, ok := inc.([]any)
		if !ok {
			return nil, Errorf("include in %s: the value must be a list", q)
		}
		for _, e := range list {
			entry := map[string]any{}
			switch e := e.(type) {
			case string:
				entry["path"] = e
			case map[string]any:
				for k := range e {
					// compose-go matches these keys in any letter case; the check reads them exactly.
					if !slices.Contains(includeKeys, k) {
						return nil, Errorf("include in %s: the key %s is not supported (use path, project_directory or env_file)", q, strconv.Quote(k))
					}
				}
				entry = e
			default:
				return nil, Errorf("include in %s: each entry must be a string or a mapping", q)
			}
			paths, err := strs("include path", entry["path"])
			if err != nil {
				return nil, err
			}
			pd, err := strs("include project_directory", entry["project_directory"])
			if err != nil {
				return nil, err
			}
			envs, err := strs("include env_file", entry["env_file"])
			if err != nil {
				return nil, err
			}
			if err := check("include", paths, !fromExtends); err != nil {
				return nil, err
			}
			if err := check("include project_directory", pd, !nested); err != nil {
				return nil, err
			}
			if err := check("include env_file", envs, !nested); err != nil {
				return nil, err
			}
			if len(paths) == 0 {
				continue
			}
			projectDir := filepath.Dir(abs(f.bases[0], paths[0]))
			if len(pd) > 0 {
				projectDir = abs(f.bases[0], pd[0])
			}
			if len(envs) == 0 {
				// compose-go reads the .env of the included project; it can be a symlink that points out.
				if err := insideDir(dir, filepath.Join(projectDir, ".env")); err != nil {
					return nil, Errorf("include in %s: %s", q, quoteMsg(err.Error()))
				}
			}
			via := "include"
			if fromExtends {
				via = "extends"
			}
			for _, p := range paths {
				for _, base := range f.bases {
					q := abs(base, p)
					next = append(next, refFile{q, []string{projectDir, filepath.Dir(q)}, via})
				}
			}
		}
	}

	// compose-go applies extends to services and to jobs.
	for _, section := range []string{"services", "jobs"} {
		var err error
		next, err = extendsRefs(dir, f, doc, section, next, check)
		if err != nil {
			return nil, err
		}
	}
	return next, nil
}

func extendsRefs(dir string, f refFile, doc map[string]any, section string, next []refFile, check func(string, []string, bool) error) ([]refFile, error) {
	q := strconv.Quote(f.path)
	fromExtends := f.via == "extends"
	entries, _ := doc[section].(map[string]any)
	for name, s := range entries {
		svc, _ := s.(map[string]any)
		ext, _ := svc["extends"].(map[string]any)
		if ext == nil || ext["file"] == nil {
			continue
		}
		what := fmt.Sprintf("%s.%s.extends.file", section, name)
		file, ok := ext["file"].(string)
		if !ok {
			return nil, Errorf("%s in %s: the value must be a string", what, q)
		}
		if err := check(what, []string{file}, !fromExtends); err != nil {
			return nil, err
		}
		for _, base := range f.bases {
			q := abs(base, file)
			next = append(next, refFile{q, append([]string{filepath.Dir(q)}, f.bases...), "extends"})
		}
	}
	return next, nil
}

func abs(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// MaxPublishedPorts limits the ports of all port ranges (SECURITY.md T12). compose-go makes an entry for
// each port of a range, and a full range 1-65535 costs seconds and about 150 MiB.
const MaxPublishedPorts = 2 * 65536

var rePortRange = regexp.MustCompile(`(\d+)\s*-\s*(\d+)`)

// portCount counts the ports of the services of one file before compose-go expands the ranges. A
// value with ${...} is substituted from the project environment, the same as in the load.
func portCount(doc map[string]any, lookup template.Mapping) int {
	width := func(s string) int {
		if v, err := template.Substitute(s, lookup); err == nil {
			s = v
		}
		n := 1
		for _, m := range rePortRange.FindAllStringSubmatch(s, -1) {
			a, err1 := strconv.Atoi(m[1])
			b, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && b >= a && b-a < 1<<20 {
				n = max(n, b-a+1)
			}
		}
		return n
	}
	total := 0
	services, _ := doc["services"].(map[string]any)
	for _, s := range services {
		svc, _ := s.(map[string]any)
		list, _ := svc["ports"].([]any)
		for _, e := range list {
			switch e := e.(type) {
			case string:
				total += width(e)
			case map[string]any:
				pub, _ := e["published"].(string)
				total += width(pub)
			default:
				total++
			}
		}
	}
	return total
}
