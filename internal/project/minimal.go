// Package project loads a Compose file into a validated model.
//
// This file is the temporary loader of Milestone 2. It reads only `name`, `services.<name>.image` and
// `services.<name>.command` (list form). Each other setting gives an error (CLAUDE.md rule 5).
// Milestone 3 replaces it with compose-go (DESIGN.md §5).
package project

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

const (
	MaxFileSize = 4 << 20 // SECURITY.md T12
	MaxServices = 256
)

// DefaultFiles is the search sequence of compose-go.
var DefaultFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

type Options struct {
	Files            []string
	ProjectName      string
	ProjectDirectory string
	WorkDir          string
	Getenv           func(string) string
}

type Project struct {
	Name     string
	Dir      string // canonical project directory
	Services []Service
}

type Service struct {
	Name    string
	Image   string
	Command []string
}

// Error is an error in the input (exit code 2). Its message quotes all values from the file.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func Errorf(format string, a ...any) error { return &Error{msg: fmt.Sprintf(format, a...)} }

func (p *Project) Service(name string) (Service, bool) {
	for _, s := range p.Services {
		if s.Name == name {
			return s, true
		}
	}
	return Service{}, false
}

// ResolveName gives the project name without a file if -p or COMPOSE_PROJECT_NAME sets it. `down` and
// `ps` need only the name.
func ResolveName(opts Options) (string, bool, error) {
	name := opts.ProjectName
	if name == "" && opts.Getenv != nil {
		name = opts.Getenv("COMPOSE_PROJECT_NAME")
	}
	if name == "" {
		return "", false, nil
	}
	return name, true, validate.ProjectName(name)
}

func Load(opts Options) (*Project, error) {
	if opts.Getenv == nil {
		opts.Getenv = func(string) string { return "" }
	}
	for _, v := range []string{"COMPOSE_FILE", "COMPOSE_PROFILES"} {
		if opts.Getenv(v) != "" {
			return nil, Errorf("%s is not supported yet (Milestone 3)", v)
		}
	}
	file, err := findFile(opts)
	if err != nil {
		return nil, err
	}
	data, err := readLimited(file)
	if err != nil {
		return nil, err
	}

	dir := opts.ProjectDirectory
	if dir == "" {
		dir = filepath.Dir(file)
	} else if !filepath.IsAbs(dir) {
		dir = filepath.Join(opts.WorkDir, dir)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}

	p, fileName, err := parse(data, filepath.Base(file))
	if err != nil {
		return nil, err
	}
	p.Dir = canonical

	switch name, ok, err := ResolveName(opts); {
	case err != nil:
		return nil, err
	case ok:
		p.Name = name
	case fileName != "":
		if err := validate.ProjectName(fileName); err != nil {
			return nil, err
		}
		p.Name = fileName
	default:
		p.Name = NormaliseName(filepath.Base(canonical))
		if err := validate.ProjectName(p.Name); err != nil {
			return nil, Errorf("cannot make a project name from directory %s; use -p", strconv.Quote(filepath.Base(canonical)))
		}
	}
	return p, nil
}

func findFile(opts Options) (string, error) {
	switch len(opts.Files) {
	case 0:
	case 1:
		f := opts.Files[0]
		if !filepath.IsAbs(f) {
			f = filepath.Join(opts.WorkDir, f)
		}
		return f, nil
	default:
		return "", Errorf("more than one -f is not supported yet (Milestone 3)")
	}
	dir := opts.WorkDir
	if opts.ProjectDirectory != "" {
		dir = opts.ProjectDirectory
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(opts.WorkDir, dir)
		}
	}
	for _, name := range DefaultFiles {
		f := filepath.Join(dir, name)
		if _, err := os.Stat(f); err == nil {
			return f, nil
		}
	}
	return "", Errorf("no Compose file found in %s (tried %s)", strconv.Quote(dir), strings.Join(DefaultFiles, ", "))
}

func readLimited(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, Errorf("%s is not a regular file", strconv.Quote(file))
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, Errorf("%s is larger than %d bytes", strconv.Quote(file), MaxFileSize)
	}
	return data, nil
}

func parse(data []byte, file string) (*Project, string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var top map[string]yaml.Node
	if err := dec.Decode(&top); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, "", Errorf("%s: the file is empty", file)
		}
		return nil, "", Errorf("%s: %s", file, quoteMsg(err.Error()))
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, "", Errorf("%s: more than one YAML document", file)
	}

	p := &Project{}
	var fileName string
	for _, key := range sortedKeys(top) {
		node := top[key]
		switch {
		case key == "name":
			if err := scalar(&node, &fileName); err != nil {
				return nil, "", Errorf("%s: name: %v", file, err)
			}
		case key == "version":
			// Obsolete in the Compose specification. It has no effect (ignored-harmless).
		case key == "services":
			if err := parseServices(p, &node, file); err != nil {
				return nil, "", err
			}
		case strings.HasPrefix(key, "x-") && key != "x-container-compose":
			// Extension fields have no meaning for Compose tools (ignored-harmless).
		default:
			return nil, "", Errorf("%s: top-level key %s is not supported yet (Milestone 3)", file, strconv.Quote(key))
		}
	}
	if len(p.Services) == 0 {
		return nil, "", Errorf("%s: no services", file)
	}
	return p, fileName, nil
}

func parseServices(p *Project, node *yaml.Node, file string) error {
	var services map[string]map[string]yaml.Node
	if err := node.Decode(&services); err != nil {
		return Errorf("%s: services: %s", file, quoteMsg(err.Error()))
	}
	if len(services) > MaxServices {
		return Errorf("%s: more than %d services", file, MaxServices)
	}
	for _, name := range sortedKeys(services) {
		if err := validate.ServiceName(name); err != nil {
			return Errorf("%s: %v", file, err)
		}
		s := Service{Name: name}
		fields := services[name]
		for _, key := range sortedKeys(fields) {
			n := resolve(fields[key])
			where := fmt.Sprintf("%s: service %s: %s", file, strconv.Quote(name), key)
			switch key {
			case "image":
				if err := scalar(n, &s.Image); err != nil {
					return Errorf("%s: %v", where, err)
				}
				if err := noInterpolation(s.Image); err != nil {
					return Errorf("%s: %v", where, err)
				}
				if err := validate.ImageRef(s.Image); err != nil {
					return Errorf("%s: %v", where, err)
				}
			case "command":
				if n.Kind != yaml.SequenceNode {
					return Errorf("%s: write the command as a list; the string form is not supported yet (Milestone 3)", where)
				}
				for _, item := range n.Content {
					var arg string
					if err := scalar(item, &arg); err != nil {
						return Errorf("%s: %v", where, err)
					}
					if err := noInterpolation(arg); err != nil {
						return Errorf("%s: %v", where, err)
					}
					s.Command = append(s.Command, arg)
				}
			default:
				return Errorf("%s: this setting is not supported yet (Milestone 3)", where)
			}
		}
		if s.Image == "" {
			return Errorf("%s: service %s: image is necessary (build is not supported yet)", file, strconv.Quote(name))
		}
		p.Services = append(p.Services, s)
	}
	return nil
}

func resolve(n yaml.Node) *yaml.Node {
	p := &n
	for p.Kind == yaml.AliasNode && p.Alias != nil {
		p = p.Alias
	}
	return p
}

func scalar(n *yaml.Node, out *string) error {
	n = resolve(*n)
	if n.Kind != yaml.ScalarNode {
		return errors.New("must be a string")
	}
	*out = n.Value
	if strings.IndexByte(*out, 0) >= 0 {
		return fmt.Errorf("value %s contains a NUL byte", strconv.Quote(*out))
	}
	return nil
}

// Interpolation is not available before compose-go. A '$' that stays in a value would be a silent
// change of meaning, so we refuse it.
func noInterpolation(s string) error {
	if strings.Contains(s, "$") {
		return fmt.Errorf("value %s: variable interpolation is not supported yet (Milestone 3)", strconv.Quote(s))
	}
	return nil
}

// NormaliseName makes a project name from a directory name, as compose-go does: lowercase, then
// only [a-z0-9_-], and no '_' or '-' at the start.
func NormaliseName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return strings.TrimLeft(b.String(), "_-")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// YAML errors can contain parts of the file. Quote them, so they cannot hold terminal escapes.
func quoteMsg(s string) string {
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}
