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
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/consts"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/sirupsen/logrus"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

const (
	MaxFileSize = 4 << 20 // SECURITY.md T12
	MaxServices = 256
	MaxNetworks = 256
	MaxVolumes  = 256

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
	// AllowSensitiveMounts permits bind mounts of sensitive host paths (SECURITY.md T8).
	AllowSensitiveMounts bool
	// AllowOutsideMounts permits bind mounts and build inputs outside the project directory.
	AllowOutsideMounts bool
	// AllowSSHAgent permits build.ssh: default, which forwards the SSH agent into a build.
	AllowSSHAgent bool
}

type Project struct {
	Name         string       `json:"name"`
	Dir          string       `json:"directory"` // canonical project directory
	ComposeFiles []string     `json:"files"`
	Services     []Service    `json:"services"`           // sorted by name
	Networks     []Network    `json:"networks,omitempty"` // sorted by key
	Files        []FileSource `json:"secrets_and_configs,omitempty"`
	Volumes      []Volume     `json:"volumes,omitempty"` // sorted by key
	Findings     []Finding    `json:"findings"`
	Strict       bool         `json:"strict"`
	// Discovery is DiscoveryHosts or DiscoveryDNS (DESIGN.md §8).
	Discovery string `json:"discovery"`
}

const (
	DiscoveryHosts = "hosts"
	DiscoveryDNS   = "dns"
)

type Service struct {
	Name       string   `json:"name"`
	Image      string   `json:"image"`
	Entrypoint []string `json:"entrypoint,omitempty"`
	Command    []string `json:"command,omitempty"`
	WorkingDir string   `json:"working_dir,omitempty"`
	// Environment has the resolved values. A variable without a value in the file and in the
	// environment of the project is not in the map, the same as in Compose.
	Environment   map[string]string `json:"environment,omitempty"`
	ContainerName string            `json:"container_name,omitempty"`
	Hostname      string            `json:"hostname,omitempty"`
	DependsOn     []Dependency      `json:"depends_on,omitempty"` // sorted by service name
	Ports         []Port            `json:"ports,omitempty"`
	Mounts        []Mount           `json:"mounts,omitempty"`
	Networks      []string          `json:"networks,omitempty"` // final names; the first gets the ports
	Health        *HealthCheck      `json:"healthcheck,omitempty"`
	Files         []FileMount       `json:"secrets_and_configs,omitempty"`
	Build         *Build            `json:"build,omitempty"`
	Process       Process           `json:"process,omitzero"`
	StopSignal    string            `json:"stop_signal,omitempty"`
	StopTimeout   time.Duration     `json:"stop_grace_period,omitempty"` // 0: the default (10 s)
	CPUs          int               `json:"cpus,omitempty"`              // 0: the runtime default
	MemoryMiB     int               `json:"memory_mib,omitempty"`        // 0: the runtime default
	// Aliases by network name, and ExtraHosts, go into the generated hosts files (DESIGN.md §8).
	Aliases map[string][]string `json:"aliases,omitempty"`
	// MAC is the service-level mac_address (for the first network). NetworkMACs are by network name.
	MAC         string            `json:"mac_address,omitempty"`
	NetworkMACs map[string]string `json:"network_mac_addresses,omitempty"`
	ExtraHosts  []HostEntry       `json:"extra_hosts,omitempty"`
	// PullPolicy is PullAlways, PullNever, PullBuild, or "" (pull or build a missing image).
	PullPolicy string `json:"pull_policy,omitempty"`
}

const (
	PullAlways = "always"
	PullNever  = "never"
	PullBuild  = "build"
)

// HostEntry is one validated line of a hosts file (SECURITY.md T3).
type HostEntry struct {
	IP    netip.Addr `json:"ip,omitzero"`
	Hosts []string   `json:"hosts"`
	// Gateway is true for host-gateway: the address of the Mac on the first network of the container.
	Gateway bool `json:"host_gateway,omitempty"`
}

// A Port without HostIP binds to 127.0.0.1 (D9). The runtime cannot choose a host port.
type Port struct {
	HostIP        netip.Addr `json:"host_ip,omitzero"`
	HostPort      int        `json:"host_port"`
	ContainerPort int        `json:"container_port"`
	Protocol      string     `json:"protocol"`
	// Count is the number of ports in a range (host and container ports go up together); 0 means 1.
	Count int `json:"count,omitempty"`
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

// Redacted gives a copy for output, with each environment value replaced (SECURITY.md T6).
func (p *Project) Redacted() *Project {
	c := *p
	c.Services = slices.Clone(p.Services)
	hide := func(m map[string]string) map[string]string {
		if len(m) == 0 {
			return m
		}
		out := map[string]string{}
		for k := range m {
			out[k] = "***"
		}
		return out
	}
	for i, s := range c.Services {
		c.Services[i].Environment = hide(s.Environment)
		// Build arguments often come from interpolation of shell variables.
		if s.Build != nil {
			b := *s.Build
			b.Args = hide(b.Args)
			c.Services[i].Build = &b
		}
	}
	return &c
}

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

func Load(ctx context.Context, opts Options) (p *Project, err error) {
	logMu.Lock()
	defer logMu.Unlock()
	// A hostile file must not stop the tool with a stack trace (compose-go has type assertions).
	defer func() {
		if r := recover(); r != nil {
			p, err = nil, Errorf("the Compose file cannot be loaded: %s", quoteMsg(fmt.Sprint(r)))
		}
	}()
	hook := &logHook{}
	oldOut, oldHooks := logrus.StandardLogger().Out, logrus.StandardLogger().ReplaceHooks(logrus.LevelHooks{})
	logrus.SetOutput(io.Discard)
	logrus.AddHook(hook)
	defer func() {
		logrus.SetOutput(oldOut)
		logrus.StandardLogger().ReplaceHooks(oldHooks)
	}()

	looked := map[string]bool{}
	tp, err := loadCompose(ctx, opts, recordLookups(looked))
	if err != nil {
		return nil, err
	}
	shell := map[string]string{}
	for _, kv := range environ(opts) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			shell[k] = v
		}
	}
	p, err = normalise(tp, opts)
	if err != nil {
		return nil, err
	}
	p.Findings = append(p.Findings, secretWarnings(p, looked, shell)...)
	for _, m := range hook.msgs {
		p.Findings = append(p.Findings, Finding{Severity: Warning, Field: "compose-go", Message: strconv.Quote(m)})
	}
	sortFindings(p.Findings)
	return p, nil
}

func loadCompose(ctx context.Context, opts Options, loadOpts ...func(*loader.Options)) (*types.Project, error) {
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
	if len(opts.EnvFiles) == 0 {
		// The .env file that compose-go finds itself can be a symlink that points out of the project.
		for _, f := range o.EnvFiles {
			if err := insideDir(filepath.Dir(f), f); err != nil {
				return nil, Errorf("%s", quoteMsg(err.Error()))
			}
		}
	}
	// compose-go must not read env_file and label_file. The tool reads them itself after the path
	// check (SECURITY.md §4a).
	steps := []cli.ProjectOptionsFn{cli.WithDotEnv, cli.WithConfigFileEnv, composeFileFromDotEnv(opts), cli.WithDefaultConfigPath,
		cli.WithName(opts.ProjectName), cli.WithResolvedPaths(true),
		cli.WithoutEnvironmentResolution, cli.WithoutLabelsResolution, cli.WithLoadOptions(loadOpts...)}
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
	// A file from the default search (or from COMPOSE_FILE in .env) can be a symlink in a cloned
	// repository to the Compose file of another project. -f and the shell are the choice of the user.
	fromShell := slices.ContainsFunc(environ(opts), func(kv string) bool { return strings.HasPrefix(kv, consts.ComposeFilePath+"=") })
	if len(opts.Files) == 0 && !fromShell {
		for _, f := range o.ConfigPaths {
			if err := insideDir(filepath.Dir(f), f); err != nil {
				return nil, Errorf("%s", quoteMsg(err.Error()))
			}
		}
	}
	wd, err := o.GetWorkingDir()
	if err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	if err := checkReferences(ctx, wd, o.ConfigPaths, o.Environment); err != nil {
		return nil, err
	}
	tp, err := o.LoadProject(ctx)
	if err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	return tp, nil
}

// recordLookups records each variable name that interpolation looks up.
func recordLookups(names map[string]bool) func(*loader.Options) {
	return func(lo *loader.Options) {
		if lo.Interpolate == nil || lo.Interpolate.LookupValue == nil {
			return
		}
		prev := *lo.Interpolate
		lookup := prev.LookupValue
		prev.LookupValue = func(k string) (string, bool) {
			names[k] = true
			return lookup(k)
		}
		lo.Interpolate = &prev
	}
}

var reSecretName = regexp.MustCompile(`(?i)(secret|passw|token|api_?key|private_?key|credential|access_?key|auth)`)

// secretWarnings: a Compose file from a cloned repository can copy a secret from the shell into a
// container. Warn when it takes a variable with a name that looks like a secret (SECURITY.md §4a).
func secretWarnings(p *Project, looked map[string]bool, shell map[string]string) []Finding {
	var fs []Finding
	warn := func(service, field, name, how string) {
		fs = append(fs, Finding{Severity: Warning, Service: service, Field: field,
			Message: fmt.Sprintf("takes %s from your shell environment (%s); make sure that you trust this file", strconv.Quote(name), how)})
	}
	for _, k := range sortedKeys(looked) {
		if _, ok := shell[k]; ok && reSecretName.MatchString(k) {
			warn("", "interpolation", k, "${...}")
		}
	}
	// A variable without a value gets the shell value. compose-go resolves the list form early, so
	// compare the final value.
	for _, s := range p.Services {
		for _, k := range sortedKeys(s.Environment) {
			if v, ok := shell[k]; ok && !looked[k] && v == s.Environment[k] && reSecretName.MatchString(k) {
				warn(s.Name, "environment", k, "a variable without a value")
			}
		}
	}
	return fs
}

// checkFiles applies the size limit before compose-go reads the files. Files from `include` and
// `extends` do not get this check (SECURITY.md T12).
// composeFileFromDotEnv refuses a COMPOSE_FILE from a .env file that names a file outside the
// directory of the .env file. Such a file would choose another project directory (SECURITY.md T9).
func composeFileFromDotEnv(opts Options) cli.ProjectOptionsFn {
	return func(o *cli.ProjectOptions) error {
		v, ok := o.Environment[consts.ComposeFilePath]
		if !ok || len(opts.Files) > 0 || slices.Contains(environ(opts), consts.ComposeFilePath+"="+v) {
			return nil
		}
		for _, f := range o.ConfigPaths {
			inside := false
			for _, env := range o.EnvFiles {
				if insideDir(filepath.Dir(env), f) == nil {
					inside = true
					break
				}
			}
			if !inside {
				return Errorf("COMPOSE_FILE in a .env file names %s, which is not in the directory of the .env file", strconv.Quote(f))
			}
		}
		return nil
	}
}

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

func normalise(tp *types.Project, opts Options) (*Project, error) {
	strict := opts.Strict
	if err := validate.ProjectName(tp.Name); err != nil {
		return nil, err
	}
	if len(tp.Services) > MaxServices || len(tp.Networks) > MaxNetworks || len(tp.Volumes) > MaxVolumes {
		return nil, Errorf("more than %d services, %d networks or %d volumes", MaxServices, MaxNetworks, MaxVolumes)
	}
	p := &Project{Name: tp.Name, Dir: tp.WorkingDir, ComposeFiles: tp.ComposeFiles, Findings: []Finding{}, Strict: strict}
	p.Discovery = DiscoveryHosts
	p.Findings = append(p.Findings, projectFindings(tp, p)...)

	for _, name := range sortedKeys(tp.Services) {
		if err := checkServiceFiles(tp.WorkingDir, tp.Services[name]); err != nil {
			return nil, err
		}
	}
	// Only now read env_file and label_file, with the Compose rules of compose-go.
	tp, err := tp.WithServicesEnvironmentResolved(false)
	if err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	if tp, err = tp.WithServicesLabelsResolved(false); err != nil {
		return nil, Errorf("%s", quoteMsg(err.Error()))
	}
	files, fileFindings, err := fileSources(tp, tp.WorkingDir)
	if err != nil {
		return nil, err
	}
	p.Files = files
	p.Findings = append(p.Findings, fileFindings...)
	nets, netFindings, err := projectNetworks(tp)
	if err != nil {
		return nil, err
	}
	p.Networks = nets
	p.Findings = append(p.Findings, netFindings...)
	netByKey := map[string]Network{}
	for _, n := range nets {
		netByKey[n.Key] = n
	}
	vols, volFindings, err := projectVolumes(tp)
	if err != nil {
		return nil, err
	}
	p.Volumes = vols
	p.Findings = append(p.Findings, volFindings...)
	projectDir, err := filepath.EvalSymlinks(tp.WorkingDir)
	if err != nil {
		return nil, err
	}
	// The state directory and the keychain service use the canonical path (D20).
	p.Dir = projectDir
	// compose-go expands "~" with os.UserHomeDir, so the check uses the same home directory.
	home, err := canonicalHome()
	if err != nil {
		return nil, err
	}
	mc := mountContext{project: tp.Name, projectDir: projectDir, home: home, allowSensitive: opts.AllowSensitiveMounts, allowOutside: opts.AllowOutsideMounts, allowSSHAgent: opts.AllowSSHAgent, volumes: tp.Volumes, networks: netByKey}
	for _, name := range sortedKeys(tp.Services) {
		s, findings, err := normaliseService(tp.Services[name], mc)
		if err != nil {
			return nil, err
		}
		p.Services = append(p.Services, s)
		p.Findings = append(p.Findings, findings...)
	}
	if len(p.Services) == 0 {
		return nil, Errorf("no services (check the profiles)")
	}
	p.Findings = append(p.Findings, buildSecretFindings(p, tp.Secrets)...)
	// The same MAC address twice on one network gives no connectivity (APPLE_CONTAINER.md §4). A
	// service without networks is on <project>_default; a service MAC is for the first network.
	macs := map[string]string{}
	for _, s := range p.Services {
		nets := s.Networks
		if len(nets) == 0 {
			nets = []string{p.Name + "_default"}
		}
		own := maps.Clone(s.NetworkMACs)
		if own == nil {
			own = map[string]string{}
		}
		if s.MAC != "" {
			own[nets[0]] = s.MAC
		}
		for _, n := range slices.Sorted(maps.Keys(own)) {
			key := n + " " + own[n]
			if other, ok := macs[key]; ok {
				p.Findings = append(p.Findings, Finding{Severity: Failure, Service: s.Name, Field: "mac_address",
					Message: fmt.Sprintf("the MAC address %s on network %s is also used by service %s", own[n], strconv.Quote(n), strconv.Quote(other))})
			}
			macs[key] = s.Name
		}
	}
	if p.Discovery == DiscoveryDNS {
		// The dns mode mounts its own /etc/resolv.conf, so these settings would have no effect (rule 5).
		for _, s := range p.Services {
			if len(s.Process.DNS)+len(s.Process.DNSSearch)+len(s.Process.DNSOptions) > 0 {
				p.Findings = append(p.Findings, Finding{Severity: Failure, Service: s.Name, Field: "dns",
					Message: "dns, dns_search and dns_opt are not possible with discovery: dns"})
			}
		}
	}
	if err := checkUnique(p.Services); err != nil {
		return nil, err
	}
	if err := checkPorts(p.Services); err != nil {
		return nil, err
	}
	for i, s := range p.Services {
		p.Services[i].Ports = combinePorts(s.Ports)
		// One warning for each range, not for each port of it.
		for _, port := range p.Services[i].Ports {
			if port.HostIP.IsValid() && !port.HostIP.IsLoopback() {
				ports := strconv.Itoa(port.HostPort)
				if port.Count > 1 {
					ports = fmt.Sprintf("%d-%d", port.HostPort, port.HostPort+port.Count-1)
				}
				p.Findings = append(p.Findings, Finding{Severity: Warning, Service: s.Name, Field: "ports",
					Message: fmt.Sprintf("port %s is published on %s; other computers can connect to it", ports, port.HostIP)})
			}
		}
		if n := len(p.Services[i].Ports); n > MaxPortDescriptors {
			p.Findings = append(p.Findings, Finding{Severity: Failure, Service: s.Name, Field: "ports",
				Message: fmt.Sprintf("%d port publications after ranges are combined; the runtime permits %d for each container", n, MaxPortDescriptors)})
		}
	}
	return p, nil
}

// MaxPortDescriptors is the limit of the runtime for --publish values in one container
// (APPLE_CONTAINER.md §4). A range is one value.
const MaxPortDescriptors = 64

// combinePorts makes one range from ports with the same host IP and protocol whose host and container
// ports go up by one together. compose-go gives each port of "10000-10099" separately.
func combinePorts(ports []Port) []Port {
	if len(ports) == 0 {
		return ports
	}
	sorted := slices.Clone(ports)
	slices.SortStableFunc(sorted, func(a, b Port) int {
		if c := a.HostIP.Compare(b.HostIP); c != 0 {
			return c
		}
		if c := strings.Compare(a.Protocol, b.Protocol); c != 0 {
			return c
		}
		return a.HostPort - b.HostPort
	})
	out := []Port{}
	for _, p := range sorted {
		if p.Count < 1 {
			p.Count = 1
		}
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.HostIP == p.HostIP && last.Protocol == p.Protocol &&
				p.HostPort == last.HostPort+last.Count && p.ContainerPort == last.ContainerPort+last.Count {
				last.Count += p.Count
				continue
			}
		}
		out = append(out, p)
	}
	for i := range out {
		if out[i].Count == 1 {
			out[i].Count = 0 // one port: keep the JSON of config as before
		}
	}
	return out
}

func projectFindings(tp *types.Project, p *Project) []Finding {
	var fs []Finding
	add := func(sev Severity, field, msg string) {
		fs = append(fs, Finding{Severity: sev, Field: field, Message: msg})
	}
	if len(tp.Models) > 0 {
		add(Failure, "models", "not supported")
	}
	if len(tp.Jobs) > 0 {
		add(Failure, "jobs", "not supported")
	}
	if ext, ok := tp.Extensions[ExtensionKey]; ok {
		fs = append(fs, extensionFindings(ext, p)...)
	}
	return fs
}

func extensionFindings(ext any, p *Project) []Finding {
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
				p.Strict = true
			}
		case "discovery":
			switch v {
			case DiscoveryHosts, DiscoveryDNS:
				p.Discovery = v.(string)
			default:
				fs = append(fs, Finding{Severity: Failure, Field: ExtensionKey + ".discovery",
					Message: fmt.Sprintf("discovery %s is not known; use hosts or dns (DESIGN.md §8)", strconv.Quote(fmt.Sprint(v)))})
			}
		default:
			fs = append(fs, Finding{Severity: Failure, Field: ExtensionKey + "." + k, Message: "unknown setting"})
		}
	}
	return fs
}

func normaliseService(s types.ServiceConfig, mc mountContext) (Service, []Finding, error) {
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
		return Service{}, nil, Errorf("%s: image or build is necessary", where("image"))
	}
	if s.Build != nil {
		b, err := normaliseBuild(s.Build, mc, find)
		if err != nil {
			return Service{}, nil, Errorf("%s: %v", where("build"), err)
		}
		out.Build = b
		if out.Image == "" {
			out.Image = DefaultImage(mc.project, s.Name)
			if err := validate.ImageRef(out.Image); err != nil {
				return Service{}, nil, Errorf("%s: %v", where("build"), err)
			}
		}
	}
	if err := pullPolicy(s, &out, find); err != nil {
		return Service{}, nil, Errorf("%s: %v", where("pull_policy"), err)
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
	for _, v := range s.Volumes {
		m, ok, err := mc.normalise(v, find)
		if err != nil {
			return Service{}, nil, Errorf("%s: %v", where("volumes"), err)
		}
		if ok {
			out.Mounts = append(out.Mounts, m)
		}
	}
	tmpfs, err := tmpfsMounts(s.Tmpfs, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("tmpfs"), err)
	}
	out.Mounts = append(out.Mounts, tmpfs...)
	for _, sp := range s.Ports {
		port, msg := normalisePort(sp)
		if msg != "" {
			find(Failure, "ports", msg)
			continue
		}
		out.Ports = append(out.Ports, port)
	}
	for _, k := range sortedKeys(s.Environment) {
		v := s.Environment[k]
		if err := validate.EnvName(k); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("environment"), err)
		}
		if v == nil {
			continue
		}
		if err := validate.EnvValue(k, *v); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("environment"), err)
		}
		if strings.ContainsAny(*v, "\r\n") {
			// The --env-file format of the runtime has one variable on each line.
			find(Failure, "environment", fmt.Sprintf("the value of %s has a line break; this is not supported yet", strconv.Quote(k)))
			continue
		}
		if out.Environment == nil {
			out.Environment = map[string]string{}
		}
		out.Environment[k] = *v
	}
	fm, err := fileMounts(s, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("secrets and configs"), err)
	}
	out.Files = fm
	normaliseResources(s, &out, find)
	if s.StopSignal != "" {
		if err := validate.Signal(s.StopSignal); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("stop_signal"), err)
		}
		out.StopSignal = s.StopSignal
	}
	if s.StopGracePeriod != nil {
		d := time.Duration(*s.StopGracePeriod)
		if d < 0 || d > time.Hour {
			return Service{}, nil, Errorf("%s: %v must be from 0 to 1h", where("stop_grace_period"), d)
		}
		out.StopTimeout = d
	}
	proc, err := normaliseProcess(s, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("process settings"), err)
	}
	out.Process = proc
	if b := out.Build; b != nil {
		// The built image must be for the platform that the container runs with. compose-go already
		// refuses a platform that is not in build.platforms. An arm64 build sets nothing, so the config
		// hash of the container stays as before (arm64 is the default).
		switch {
		case b.Platform == "":
			b.Platform = proc.Platform
		case proc.Platform == "" && b.Platform == "linux/amd64":
			out.Process.Platform = b.Platform
		}
	}
	if s.Hostname != "" {
		if err := validate.Hostname(s.Hostname); err != nil {
			return Service{}, nil, Errorf("%s: %v", where("hostname"), err)
		}
		if strings.Contains(s.Hostname, ".") {
			find(Warning, "hostname", fmt.Sprintf("%s: the runtime sets only the first label as the hostname; the full name is in the hosts file of the container", strconv.Quote(s.Hostname)))
		}
		out.Hostname = s.Hostname
	}
	if s.Restart != "" && s.Restart != "no" {
		find(Warning, "restart", fmt.Sprintf("restart policy %s is not supported; the runtime has none (D12)", strconv.Quote(s.Restart)))
	}
	if s.Scale != nil && *s.Scale != 1 {
		find(Failure, "scale", "only one container for each service is supported")
	}
	hc, err := normaliseHealth(s.HealthCheck, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("healthcheck"), err)
	}
	out.Health = hc
	nets, aliases, macs, err := serviceNetworks(s, mc.networks, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("networks"), err)
	}
	out.Networks = nets
	if len(aliases) > 0 {
		out.Aliases = aliases
	}
	if len(macs) > 0 {
		out.NetworkMACs = macs
	}
	if s.MacAddress != "" {
		mac, err := validate.MAC(s.MacAddress)
		if err != nil {
			return Service{}, nil, Errorf("%s: %v", where("mac_address"), err)
		}
		if len(nets) > 0 && macs[nets[0]] != "" && macs[nets[0]] != mac {
			return Service{}, nil, Errorf("%s: it is different from mac_address of network %s", where("mac_address"), strconv.Quote(nets[0]))
		}
		out.MAC = mac
	}
	extra, err := extraHosts(s.ExtraHosts, find)
	if err != nil {
		return Service{}, nil, Errorf("%s: %v", where("extra_hosts"), err)
	}
	out.ExtraHosts = extra
	for _, dep := range sortedKeys(s.DependsOn) {
		d := s.DependsOn[dep]
		switch d.Condition {
		case ConditionStarted, ConditionCompleted:
		case ConditionHealthy:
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
	// compose-go also reads the files of pre_start hooks, before the finding for pre_start stops up.
	for _, h := range s.PreStart {
		for _, f := range h.EnvFiles {
			paths = append(paths, f.Path)
		}
		paths = append(paths, h.LabelFiles...)
	}
	for _, p := range paths {
		if err := insideDir(projectDir, p); err != nil {
			return Errorf("service %s: %v", strconv.Quote(s.Name), err)
		}
		if _, err := os.Stat(p); err == nil {
			if err := checkFiles([]string{p}); err != nil {
				return err
			}
		}
	}
	return nil
}

func evalSymlinks(p string) (string, error) { return filepath.EvalSymlinks(p) }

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

func normalisePort(sp types.ServicePortConfig) (Port, string) {
	p := Port{ContainerPort: int(sp.Target), Protocol: sp.Protocol}
	if p.Protocol == "" {
		p.Protocol = "tcp"
	}
	if err := validate.Protocol(p.Protocol); err != nil {
		return Port{}, err.Error()
	}
	if err := validate.Port(p.ContainerPort); err != nil {
		return Port{}, err.Error()
	}
	if sp.Published == "" {
		return Port{}, fmt.Sprintf("container port %d has no host port; the runtime cannot choose one", p.ContainerPort)
	}
	hp, err := strconv.Atoi(sp.Published)
	if err != nil || validate.Port(hp) != nil {
		return Port{}, fmt.Sprintf("host port %s: only one port from 1 to 65535 is supported", strconv.Quote(sp.Published))
	}
	p.HostPort = hp
	if sp.HostIP != "" {
		ip, err := validate.IP(sp.HostIP)
		if err != nil {
			return Port{}, err.Error()
		}
		p.HostIP = ip
	}
	return p, ""
}

// checkPorts: two services cannot publish the same host port.
// extraHosts validates each name and address separately, so no value can add a line (SECURITY.md T3).
func extraHosts(h types.HostsList, find func(Severity, string, string)) ([]HostEntry, error) {
	byIP := map[netip.Addr][]string{}
	var gateway []string
	for _, host := range sortedKeys(h) {
		if err := validate.Hostname(host); err != nil {
			return nil, err
		}
		for _, ipText := range h[host] {
			if ipText == "host-gateway" {
				gateway = append(gateway, host)
				continue
			}
			ip, err := validate.IP(ipText)
			if err != nil {
				return nil, err
			}
			byIP[ip] = append(byIP[ip], host)
		}
	}
	var out []HostEntry
	for ip, hosts := range byIP {
		sort.Strings(hosts)
		out = append(out, HostEntry{IP: ip, Hosts: hosts})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP.Less(out[j].IP) })
	if len(gateway) > 0 {
		out = append(out, HostEntry{Hosts: gateway, Gateway: true})
	}
	return out, nil
}

func checkPorts(services []Service) error {
	type use struct {
		addr    netip.Addr
		service string
	}
	// 0.0.0.0 binds each IPv4 address, and :: each IPv6 address only (APPLE_CONTAINER.md §4).
	// IPv4-mapped IPv6 addresses are compared as IPv4.
	overlaps := func(a, b netip.Addr) bool {
		wide := func(w, o netip.Addr) bool { return w.IsUnspecified() && w.Is4() == o.Is4() }
		return a == b || wide(a, b) || wide(b, a)
	}
	seen := map[string][]use{}
	for _, s := range services {
		for _, p := range s.Ports {
			addr := netip.AddrFrom4([4]byte{127, 0, 0, 1})
			if p.HostIP.IsValid() {
				addr = p.HostIP.Unmap()
			}
			key := fmt.Sprintf("%d/%s", p.HostPort, p.Protocol)
			for _, u := range seen[key] {
				if overlaps(u.addr, addr) {
					if u.service == s.Name {
						return Errorf("service %s publishes port %s two times (on %s and %s)", strconv.Quote(s.Name), key, u.addr, addr)
					}
					return Errorf("services %s and %s both publish port %s (on %s and %s)", strconv.Quote(u.service), strconv.Quote(s.Name), key, u.addr, addr)
				}
			}
			seen[key] = append(seen[key], use{addr, s.Name})
		}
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

// pullPolicy needs out.Build. A time-based policy needs the time of the last pull, which the tool
// does not keep.
func pullPolicy(s types.ServiceConfig, out *Service, find func(Severity, string, string)) error {
	policy, _, err := s.GetPullPolicy()
	if err != nil {
		return fmt.Errorf("invalid value %s", strconv.Quote(s.PullPolicy))
	}
	switch policy {
	case types.PullPolicyAlways:
		out.PullPolicy = PullAlways
		if out.Build != nil {
			find(Warning, "pull_policy", "always with build: the tool builds the image at each up; it does not pull it")
			out.PullPolicy = PullBuild
		}
	case types.PullPolicyNever:
		out.PullPolicy = PullNever
	case types.PullPolicyBuild:
		if out.Build == nil {
			return fmt.Errorf("build needs a build section")
		}
		out.PullPolicy = PullBuild
	case types.PullPolicyRefresh:
		find(Warning, "pull_policy", fmt.Sprintf("%s is not supported; the tool pulls only a missing image. Use pull_policy: always or container-compose pull", strconv.Quote(s.PullPolicy)))
	}
	return nil
}

// buildSecretFindings checks that each build secret is a top-level secret, and that a file source can
// go into the --secret value, where a comma separates the fields (APPLE_CONTAINER.md §6). A declared
// secret without a source already has its own finding.
func buildSecretFindings(p *Project, declared types.Secrets) []Finding {
	var fs []Finding
	for _, s := range p.Services {
		if s.Build == nil {
			continue
		}
		for _, bs := range s.Build.Secrets {
			i := slices.IndexFunc(p.Files, func(f FileSource) bool { return f.Kind == "secret" && f.Key == bs.Key })
			switch {
			case i < 0:
				if _, ok := declared[bs.Key]; !ok {
					fs = append(fs, Finding{Severity: Failure, Service: s.Name, Field: "build.secrets", Message: fmt.Sprintf("%s is not a top-level secret; add it under secrets:", strconv.Quote(bs.Key))})
				}
			case strings.ContainsAny(p.Files[i].File, ",\"") || strings.ContainsFunc(p.Files[i].File, unicode.IsControl):
				fs = append(fs, Finding{Severity: Failure, Service: s.Name, Field: "build.secrets", Message: fmt.Sprintf("the file path of %s contains ',', '\"' or a control character, which the runtime cannot take; rename the file", strconv.Quote(bs.Key))})
			}
		}
	}
	return fs
}
