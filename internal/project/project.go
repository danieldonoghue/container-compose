// Package project loads Compose files with compose-go and makes a validated model from them. Each
// setting goes into one of four groups (fields.go). A setting that the tool does not do gives a
// finding (CLAUDE.md rule 5, DESIGN.md §5).
package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/sirupsen/logrus"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

const (
	MaxFileSize = 4 << 20 // SECURITY.md T12
	MaxServices = 256

	ExtensionKey = "x-container-compose"

	ConditionStarted   = "service_started"
	ConditionCompleted = "service_completed_successfully"
	ConditionHealthy   = "service_healthy"
)

type Options struct {
	Files            []string
	ProjectName      string
	ProjectDirectory string
	EnvFiles         []string
	Profiles         []string
	Environ          []string // the environment for interpolation; nil means os.Environ()
	Strict           bool
}

type Project struct {
	Name         string    `json:"name"`
	Dir          string    `json:"directory"` // canonical project directory
	ComposeFiles []string  `json:"files"`
	Services     []Service `json:"services"` // sorted by name
	Findings     []Finding `json:"findings"`
	Strict       bool      `json:"strict"`
}

type Service struct {
	Name          string       `json:"name"`
	Image         string       `json:"image"`
	Entrypoint    []string     `json:"entrypoint,omitempty"`
	Command       []string     `json:"command,omitempty"`
	WorkingDir    string       `json:"working_dir,omitempty"`
	ContainerName string       `json:"container_name,omitempty"`
	DependsOn     []Dependency `json:"depends_on,omitempty"` // sorted by service name
}

type Dependency struct {
	Service   string `json:"service"`
	Condition string `json:"condition"`
	Required  bool   `json:"required"`
}

type Severity string

const (
	Warning Severity = "warning"
	Failure Severity = "error"
)

// A Finding is a setting that the tool does not do as the file asks. All values in Message are quoted.
type Finding struct {
	Severity Severity `json:"severity"`
	Service  string   `json:"service,omitempty"`
	Field    string   `json:"field"`
	Message  string   `json:"message"`
}

func (f Finding) String() string {
	where := f.Field
	if f.Service != "" {
		where = "service " + strconv.Quote(f.Service) + ": " + f.Field
	}
	return fmt.Sprintf("%s: %s: %s", f.Severity, where, f.Message)
}

// Error is an error in the input (exit code 2). Its message quotes all values from the file.
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func Errorf(format string, a ...any) error { return &Error{msg: fmt.Sprintf(format, a...)} }

func (p *Project) Service(name string) (Service, bool) {
	i := slices.IndexFunc(p.Services, func(s Service) bool { return s.Name == name })
	if i < 0 {
		return Service{}, false
	}
	return p.Services[i], true
}

// Err gives an *Error if a finding stops `up`: each error finding, and with strict also each warning.
func (p *Project) Err() error {
	var msgs []string
	for _, f := range p.Findings {
		if f.Severity == Failure || p.Strict {
			msgs = append(msgs, f.String())
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return Errorf("the Compose file uses settings that are not supported:\n  %s", strings.Join(msgs, "\n  "))
}

// ResolveName gives the project name without a file if -p or COMPOSE_PROJECT_NAME sets it. `down` and
// `ps` need only the name.
func ResolveName(opts Options) (string, bool, error) {
	name := opts.ProjectName
	if name == "" {
		for _, kv := range environ(opts) {
			if v, ok := strings.CutPrefix(kv, "COMPOSE_PROJECT_NAME="); ok {
				name = v
			}
		}
	}
	if name == "" {
		return "", false, nil
	}
	return name, true, validate.ProjectName(name)
}

func environ(opts Options) []string {
	if opts.Environ != nil {
		return opts.Environ
	}
	return os.Environ()
}

// compose-go writes warnings through the global logrus logger. We keep them as findings, so they are
// escaped and not lost.
var logMu sync.Mutex

type logHook struct{ msgs []string }

func (h *logHook) Levels() []logrus.Level { return []logrus.Level{logrus.WarnLevel, logrus.ErrorLevel} }
func (h *logHook) Fire(e *logrus.Entry) error {
	h.msgs = append(h.msgs, e.Message)
	return nil
}

func Load(ctx context.Context, opts Options) (*Project, error) {
	logMu.Lock()
	defer logMu.Unlock()
	hook := &logHook{}
	oldOut, oldHooks := logrus.StandardLogger().Out, logrus.StandardLogger().ReplaceHooks(logrus.LevelHooks{})
	logrus.SetOutput(io.Discard)
	logrus.AddHook(hook)
	defer func() {
		logrus.SetOutput(oldOut)
		logrus.StandardLogger().ReplaceHooks(oldHooks)
	}()

	tp, err := loadCompose(ctx, opts)
	if err != nil {
		return nil, err
	}
	p, err := normalise(tp, opts.Strict)
	if err != nil {
		return nil, err
	}
	for _, m := range hook.msgs {
		p.Findings = append(p.Findings, Finding{Severity: Warning, Field: "compose-go", Message: strconv.Quote(m)})
	}
	sortFindings(p.Findings)
	return p, nil
}

func loadCompose(ctx context.Context, opts Options) (*types.Project, error) {
	for _, f := range opts.Files {
		if f == "-" {
			return nil, Errorf("-f - (standard input) is not supported")
		}
	}
	o, err := cli.NewProjectOptions(opts.Files,
		cli.WithWorkingDirectory(opts.ProjectDirectory),
		cli.WithEnv(environ(opts)),
		cli.WithEnvFiles(opts.EnvFiles...),
	)
	if err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	if err := checkFiles(o.EnvFiles); err != nil {
		return nil, err
	}
	// compose-go must not read env_file and label_file. The tool reads them itself after the path
	// check (SECURITY.md §4a).
	steps := []cli.ProjectOptionsFn{cli.WithDotEnv, cli.WithConfigFileEnv, cli.WithDefaultConfigPath,
		cli.WithName(opts.ProjectName), cli.WithResolvedPaths(true),
		cli.WithoutEnvironmentResolution, cli.WithoutLabelsResolution}
	if len(opts.Profiles) > 0 {
		steps = append(steps, cli.WithProfiles(opts.Profiles))
	} else {
		steps = append(steps, cli.WithDefaultProfiles())
	}
	for _, step := range steps {
		if err := step(o); err != nil {
			return nil, Errorf("%s", quoteMsg(err.Error()))
		}
	}
	if len(o.ConfigPaths) == 0 {
		return nil, Errorf("no Compose file found (tried %s in this directory and its parents)", strings.Join(cli.DefaultFileNames, ", "))
	}
	if err := checkFiles(o.ConfigPaths); err != nil {
		return nil, err
	}
	tp, err := o.LoadProject(ctx)
	if err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	return tp, nil
}

// checkFiles applies the size limit before compose-go reads the files. Files from `include` and
// `extends` do not get this check (SECURITY.md T12).
func checkFiles(files []string) error {
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			return Errorf("%s", quoteMsg(err.Error()))
		}
		if !fi.Mode().IsRegular() {
			return Errorf("%s is not a regular file", strconv.Quote(f))
		}
		if fi.Size() > MaxFileSize {
			return Errorf("%s is larger than %d bytes", strconv.Quote(f), MaxFileSize)
		}
	}
	return nil
}

func normalise(tp *types.Project, strict bool) (*Project, error) {
	if err := validate.ProjectName(tp.Name); err != nil {
		return nil, err
	}
	if len(tp.Services) > MaxServices {
		return nil, Errorf("more than %d services", MaxServices)
	}
	p := &Project{Name: tp.Name, Dir: tp.WorkingDir, ComposeFiles: tp.ComposeFiles, Findings: []Finding{}, Strict: strict}
	p.Findings = append(p.Findings, projectFindings(tp, &p.Strict)...)

	for _, name := range sortedKeys(tp.Services) {
		if err := checkServiceFiles(tp.WorkingDir, tp.Services[name]); err != nil {
			return nil, err
		}
		s, findings, err := normaliseService(tp.Services[name])
		if err != nil {
			return nil, err
		}
		p.Services = append(p.Services, s)
		p.Findings = append(p.Findings, findings...)
	}
	if len(p.Services) == 0 {
		return nil, Errorf("no services (check the profiles)")
	}
	if err := checkUnique(p.Services); err != nil {
		return nil, err
	}
	return p, nil
}

func projectFindings(tp *types.Project, strict *bool) []Finding {
	var fs []Finding
	add := func(sev Severity, field, msg string) {
		fs = append(fs, Finding{Severity: sev, Field: field, Message: msg})
	}
	for _, name := range sortedKeys(tp.Networks) {
		n := tp.Networks[name]
		n.Name = ""
		if name != "default" || !reflectZero(n) {
			add(Failure, "networks."+name, "networks other than a plain default network are not supported yet (Milestone 4)")
		}
	}
	if len(tp.Volumes) > 0 {
		add(Failure, "volumes", "volumes are not supported yet (Milestone 4)")
	}
	if len(tp.Secrets) > 0 {
		add(Failure, "secrets", "not supported")
	}
	if len(tp.Configs) > 0 {
		add(Failure, "configs", "not supported")
	}
	if len(tp.Models) > 0 {
		add(Failure, "models", "not supported")
	}
	if len(tp.Jobs) > 0 {
		add(Failure, "jobs", "not supported")
	}
	if ext, ok := tp.Extensions[ExtensionKey]; ok {
		fs = append(fs, extensionFindings(ext, strict)...)
	}
	return fs
}

func extensionFindings(ext any, strict *bool) []Finding {
	m, ok := ext.(map[string]any)
	if !ok {
		return []Finding{{Severity: Failure, Field: ExtensionKey, Message: "must be a mapping"}}
	}
	var fs []Finding
	for _, k := range sortedKeys(m) {
		switch v := m[k]; k {
		case "strict":
			b, ok := v.(bool)
			if !ok {
				fs = append(fs, Finding{Severity: Failure, Field: ExtensionKey + ".strict", Message: "must be true or false"})
			} else if b {
				*strict = true
			}
		case "discovery":
			fs = append(fs, Finding{Severity: Failure, Field: ExtensionKey + ".discovery", Message: "name resolution is not supported yet (Milestone 4)"})
		default:
			fs = append(fs, Finding{Severity: Failure, Field: ExtensionKey + "." + k, Message: "unknown setting"})
		}
	}
	return fs
}

func normaliseService(s types.ServiceConfig) (Service, []Finding, error) {
	if err := validate.ServiceName(s.Name); err != nil {
		return Service{}, nil, err
	}
	out := Service{Name: s.Name}
	var fs []Finding
	find := func(sev Severity, field, msg string) {
		fs = append(fs, Finding{Severity: sev, Service: s.Name, Field: field, Message: msg})
	}
	where := func(field string) string { return "service " + strconv.Quote(s.Name) + ": " + field }

	for _, f := range setFields(s) {
		r, ok := serviceFields[f.goName]
		if !ok {
			// The table test stops this. Keep a safe answer if a field is missing.
			find(Failure, f.yamlName, "unknown setting")
			continue
		}
		switch r.group {
		case IgnoredHarmless:
		case Unsupported:
			msg := "not supported"
			if r.later != "" {
				msg = "not supported yet (" + r.later + ")"
			}
			sev := Warning
			if r.err {
				sev = Failure
			}
			find(sev, f.yamlName, msg)
		}
	}

	switch {
	case s.Image != "":
		if err := validate.ImageRef(s.Image); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("image"), err)
		}
		out.Image = s.Image
	case s.Build == nil:
		return Service{}, nil, Errorf("%s: image is necessary", where("image"))
	}
	for _, field := range []struct {
		name string
		in   types.ShellCommand
		out  *[]string
	}{{"entrypoint", s.Entrypoint, &out.Entrypoint}, {"command", s.Command, &out.Command}} {
		for _, arg := range field.in {
			if strings.IndexByte(arg, 0) >= 0 {
				return Service{}, nil, Errorf("%s: value %s contains a NUL byte", where(field.name), strconv.Quote(arg))
			}
		}
		*field.out = slices.Clone([]string(field.in))
	}
	if len(out.Entrypoint) > 0 && out.Entrypoint[0] == "" {
		return Service{}, nil, Errorf("%s: the first word must not be empty", where("entrypoint"))
	}
	if s.WorkingDir != "" {
		if err := validate.ContainerPath(s.WorkingDir); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("working_dir"), err)
		}
		out.WorkingDir = s.WorkingDir
	}
	if s.ContainerName != "" {
		if err := validate.ContainerName(s.ContainerName); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("container_name"), err)
		}
		out.ContainerName = s.ContainerName
	}
	if s.Restart != "" && s.Restart != "no" {
		find(Warning, "restart", fmt.Sprintf("restart policy %s is not supported; the runtime has none (D12)", strconv.Quote(s.Restart)))
	}
	if s.Scale != nil && *s.Scale != 1 {
		find(Failure, "scale", "only one container for each service is supported")
	}
	for _, n := range sortedKeys(s.Networks) {
		if n != "default" || (s.Networks[n] != nil && !reflectZero(*s.Networks[n])) {
			find(Failure, "networks", fmt.Sprintf("network %s: only the default network without options is supported yet (Milestone 4)", strconv.Quote(n)))
		}
	}
	for _, dep := range sortedKeys(s.DependsOn) {
		d := s.DependsOn[dep]
		switch d.Condition {
		case ConditionStarted, ConditionCompleted:
		case ConditionHealthy:
			find(Failure, "depends_on", fmt.Sprintf("%s: condition service_healthy is not supported yet (Milestone 4)", strconv.Quote(dep)))
		default:
			find(Failure, "depends_on", fmt.Sprintf("%s: unknown condition %s", strconv.Quote(dep), strconv.Quote(d.Condition)))
		}
		if d.Restart {
			find(Warning, "depends_on", fmt.Sprintf("%s: restart is not supported yet (Milestone 5)", strconv.Quote(dep)))
		}
		out.DependsOn = append(out.DependsOn, Dependency{Service: dep, Condition: d.Condition, Required: d.Required})
	}
	return out, fs, nil
}

// checkServiceFiles: env_file and label_file must be in the project directory, also after symlinks.
// A Compose file from a cloned repository must not copy a file such as ~/.aws/credentials into a
// container (SECURITY.md §4a).
func checkServiceFiles(projectDir string, s types.ServiceConfig) error {
	var paths []string
	for _, f := range s.EnvFiles {
		paths = append(paths, f.Path)
	}
	paths = append(paths, s.LabelFiles...)
	for _, p := range paths {
		if err := insideDir(projectDir, p); err != nil {
			return Errorf("service %s: %v", strconv.Quote(s.Name), err)
		}
	}
	return nil
}

func insideDir(dir, path string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		// A file that does not exist cannot be read now. Examine its directory instead.
		parent, perr := filepath.EvalSymlinks(filepath.Dir(path))
		if perr != nil {
			parent = filepath.Clean(filepath.Dir(path))
		}
		resolved, err = filepath.Join(parent, filepath.Base(path)), nil
	}
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("file %s is outside the project directory %s", strconv.Quote(path), strconv.Quote(dir))
	}
	return nil
}

func checkUnique(services []Service) error {
	seen := map[string]string{}
	for _, s := range services {
		if s.ContainerName == "" {
			continue
		}
		if other, ok := seen[s.ContainerName]; ok {
			return Errorf("services %s and %s have the same container_name %s", strconv.Quote(other), strconv.Quote(s.Name), strconv.Quote(s.ContainerName))
		}
		seen[s.ContainerName] = s.Name
	}
	return nil
}

func sortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Service != fs[j].Service {
			return fs[i].Service < fs[j].Service
		}
		return fs[i].Field < fs[j].Field
	})
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// compose-go errors can contain parts of the file. Escape them, so they cannot hold terminal escapes.
func quoteMsg(s string) string {
	q := strconv.Quote(s)
	return q[1 : len(q)-1]
}

func reflectZero(v any) bool { return reflect.ValueOf(v).IsZero() }
