package project

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// Each field of types.ServiceConfig must have a group. A new compose-go version can add fields.
func TestEachFieldHasAGroup(t *testing.T) {
	seen := map[string]bool{}
	walkFields(reflect.ValueOf(types.ServiceConfig{}), func(f reflect.StructField, _ reflect.Value) {
		seen[f.Name] = true
		if _, ok := serviceFields[f.Name]; !ok {
			t.Errorf("field %s (%s) has no group in serviceFields", f.Name, yamlName(f))
		}
	})
	for name := range serviceFields {
		if !seen[name] {
			t.Errorf("serviceFields has %s, but types.ServiceConfig does not", name)
		}
	}
}

func writeProject(t *testing.T, dirName string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), dirName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	return dir
}

func load(t *testing.T, opts Options) (*Project, error) {
	t.Helper()
	if opts.Environ == nil {
		opts.Environ = []string{}
	}
	return Load(context.Background(), opts)
}

func TestLoadBasic(t *testing.T) {
	dir := writeProject(t, "My_App.v2", map[string]string{"compose.yaml": `
services:
  web:
    image: nginx:1.27
    depends_on:
      migrate: {condition: service_completed_successfully}
      db: {condition: service_started}
  db:
    image: postgres:17
    entrypoint: docker-entrypoint.sh
    command: postgres -c fsync=off
    working_dir: /var/lib
  migrate:
    image: alpine:3.20
    command: ["sh", "-c", "echo done"]
    container_name: my-migrate
`})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "my_appv2" {
		t.Errorf("name %q", p.Name)
	}
	canonical, _ := filepath.EvalSymlinks(dir)
	if p.Dir != canonical && p.Dir != dir {
		t.Errorf("dir %q", p.Dir)
	}
	var names []string
	for _, s := range p.Services {
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"db", "migrate", "web"}) {
		t.Errorf("services %q", names)
	}
	db, _ := p.Service("db")
	want := Service{Name: "db", Image: "postgres:17", Entrypoint: []string{"docker-entrypoint.sh"},
		Command: []string{"postgres", "-c", "fsync=off"}, WorkingDir: "/var/lib", Networks: []string{"my_appv2_default"}}
	if !reflect.DeepEqual(db, want) {
		t.Errorf("db = %+v", db)
	}
	web, _ := p.Service("web")
	wantDeps := []Dependency{{Service: "db", Condition: ConditionStarted, Required: true},
		{Service: "migrate", Condition: ConditionCompleted, Required: true}}
	if !reflect.DeepEqual(web.DependsOn, wantDeps) {
		t.Errorf("depends_on %+v", web.DependsOn)
	}
	if m, _ := p.Service("migrate"); m.ContainerName != "my-migrate" {
		t.Errorf("container_name %q", m.ContainerName)
	}
	if len(p.Findings) != 0 || p.Err() != nil {
		t.Errorf("findings %v", p.Findings)
	}
}

func TestInterpolationEnvFileAndProfiles(t *testing.T) {
	writeProject(t, "p", map[string]string{
		"compose.yaml": `
name: ${NAME:-fallback}
services:
  app: {image: "alpine:${TAG}"}
  debug: {image: alpine, profiles: [dbg]}
`,
		".env":      "TAG=3.20\n",
		"other.env": "TAG=3.19\nNAME=fromenvfile\n",
	})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "fallback" || len(p.Services) != 1 || p.Services[0].Image != "alpine:3.20" {
		t.Errorf("got %+v", p)
	}
	p, err = load(t, Options{EnvFiles: []string{"other.env"}, Profiles: []string{"dbg"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "fromenvfile" || len(p.Services) != 2 || p.Services[0].Image != "alpine:3.19" {
		t.Errorf("got %+v", p)
	}
	p, err = load(t, Options{Environ: []string{"COMPOSE_PROFILES=dbg", "TAG=1"}})
	if err != nil || len(p.Services) != 2 || p.Services[0].Image != "alpine:1" {
		t.Errorf("got %+v, %v", p, err)
	}
}

func TestProjectNameSequence(t *testing.T) {
	writeProject(t, "dir", map[string]string{"compose.yaml": "name: fromfile\nservices: {a: {image: alpine}}\n"})
	check := func(opts Options, want string) {
		t.Helper()
		p, err := load(t, opts)
		if err != nil || p.Name != want {
			t.Errorf("got %v, %v; want %q", p, err, want)
		}
	}
	check(Options{}, "fromfile")
	check(Options{Environ: []string{"COMPOSE_PROJECT_NAME=fromenv"}}, "fromenv")
	check(Options{ProjectName: "fromflag", Environ: []string{"COMPOSE_PROJECT_NAME=fromenv"}}, "fromflag")
	if _, err := load(t, Options{ProjectName: "Bad/Name"}); err == nil {
		t.Error("accepted an invalid -p")
	}
	name, ok, err := ResolveName(Options{Environ: []string{"COMPOSE_PROJECT_NAME=x"}})
	if name != "x" || !ok || err != nil {
		t.Errorf("ResolveName: %q %v %v", name, ok, err)
	}
}

func TestFindings(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a:
    image: alpine
    ports: ["80:80"]
    environment: {SECRET: "x"}
    restart: always
    labels: {a: b}
    expose: ["80"]
    develop: {watch: [{action: sync, path: ., target: /app}]}
    privileged: true
    depends_on:
      b: {condition: service_healthy}
  b:
    image: alpine
    healthcheck: {test: ["CMD", "true"]}
    networks: [other]
networks:
  other: {}
volumes:
  data: {}
x-container-compose:
  discovery: ldap
`})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Severity{}
	for _, f := range p.Findings {
		got[f.Service+"/"+f.Field] = f.Severity
	}
	want := map[string]Severity{
		"a/restart":                      Warning,
		"a/privileged":                   Failure,
		"/x-container-compose.discovery": Failure,
	}
	for k, sev := range want {
		if got[k] != sev {
			t.Errorf("finding %s: got %q, want %q", k, got[k], sev)
		}
	}
	for _, k := range []string{"a/expose", "a/develop"} {
		if _, ok := got[k]; ok {
			t.Errorf("harmless setting %s gave a finding", k)
		}
	}
	err = p.Err()
	var pe *Error
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), `service "a": privileged`) {
		t.Errorf("Err() = %v", err)
	}
	for _, f := range p.Findings {
		if strings.Contains(f.Message, "x") && strings.Contains(f.Message, "SECRET") {
			t.Errorf("a finding shows an environment value: %v", f)
		}
	}
}

func TestStrict(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, restart: always}}\n"})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatalf("a warning stopped the load: %v %v", err, p.Err())
	}
	p, _ = load(t, Options{Strict: true})
	if p.Err() == nil {
		t.Error("--strict did not change the warning into an error")
	}
	writeProject(t, "q", map[string]string{"compose.yaml": "services: {a: {image: alpine, restart: always}}\nx-container-compose: {strict: true}\n"})
	p, _ = load(t, Options{})
	if p.Err() == nil {
		t.Error("x-container-compose strict did not change the warning into an error")
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"service traversal":   "services: {'../x': {image: alpine}}",
		"service dot":         "services: {a.b: {image: alpine}}",
		"service option":      "services: {'-x': {image: alpine}}",
		"image option":        "services: {a: {image: '--privileged'}}",
		"image shell":         "services: {a: {image: 'alpine;id'}}",
		"no image":            "services: {a: {command: [x]}}",
		"container_name dot":  "services: {a: {image: alpine, container_name: a.b}}",
		"container_name opt":  "services: {a: {image: alpine, container_name: --rm}}",
		"working_dir rel":     "services: {a: {image: alpine, working_dir: tmp}}",
		"working_dir dotdot":  "services: {a: {image: alpine, working_dir: /a/../b}}",
		"same container_name": "services: {a: {image: alpine, container_name: x1}, b: {image: alpine, container_name: x1}}",
		"empty entrypoint":    "services: {a: {image: alpine, entrypoint: ['']}}",
		"no services":         "services: {a: {image: alpine, profiles: [x]}}",
		"cycle":               "services: {a: {image: alpine, depends_on: [b]}, b: {image: alpine, depends_on: [a]}}",
		"missing dependency":  "services: {a: {image: alpine, depends_on: [nothere]}}",
		"duplicate key":       "services: {a: {image: alpine}, a: {image: alpine}}",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			writeProject(t, "p", map[string]string{"compose.yaml": content})
			p, err := load(t, Options{})
			if err == nil && p.Err() == nil {
				t.Errorf("accepted")
			}
		})
	}
}

// compose-go normalises a name from the file. The result must be a safe project name.
func TestFileNameIsNormalised(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "name: '../X Y'\nservices: {a: {image: alpine}}"})
	p, err := load(t, Options{})
	if err != nil || p.Name != "xy" {
		t.Errorf("got %v, %v", p, err)
	}
}

func TestLoadLimitsAndFiles(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine}}\nx-pad: '" + strings.Repeat("a", MaxFileSize) + "'\n"})
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("got %v", err)
	}
	writeProject(t, "q", map[string]string{"compose.yaml": "services: {a: {image: alpine}}", "big.env": strings.Repeat("A=1\n", MaxFileSize)})
	if _, err := load(t, Options{EnvFiles: []string{"big.env"}}); err == nil {
		t.Error("accepted a large env file")
	}
	if _, err := load(t, Options{Files: []string{"-"}}); err == nil {
		t.Error("accepted standard input")
	}
	var vols strings.Builder
	for i := range MaxVolumes + 1 {
		fmt.Fprintf(&vols, "  v%d: {}\n", i)
	}
	writeProject(t, "r", map[string]string{"compose.yaml": "services: {a: {image: alpine}}\nvolumes:\n" + vols.String()})
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "volumes") {
		t.Errorf("too many volumes: %v", err)
	}
	t.Chdir(t.TempDir())
	if _, err := load(t, Options{}); err == nil {
		t.Error("found a file in an empty directory")
	}
}

func TestComposeGoWarningsBecomeFindings(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "version: '3.9'\nservices: {a: {image: alpine}}\n"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Findings) != 1 || p.Findings[0].Field != "compose-go" || p.Findings[0].Severity != Warning {
		t.Errorf("findings %+v", p.Findings)
	}
}

func TestServiceFilesMustBeInTheProject(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "credentials")
	if err := os.WriteFile(secret, []byte("AWS_SECRET=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine}}", "ok.env": "A=1\n"})
	if err := os.Symlink(secret, filepath.Join(dir, "link.env")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		"env_file: ok.env":                              true,
		"env_file: sub/missing.env":                     true,
		"env_file: [{path: none.env, required: false}]": true,
		"env_file: " + secret:                           false,
		"env_file: ../credentials":                      false,
		"env_file: link.env":                            false,
		"env_file: sub/../../x.env":                     false,
		"label_file: " + secret:                         false,
		"label_file: link.env":                          false,
	}
	for setting, ok := range cases {
		content := "services: {a: {image: alpine, " + setting + "}}"
		if strings.HasPrefix(setting, "env_file: [") {
			content = "services: {a: {image: alpine, env_file: [{path: none.env, required: false}]}}"
		}
		if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := load(t, Options{})
		if ok && err != nil && strings.Contains(err.Error(), "outside the project") {
			t.Errorf("%s: rejected: %v", setting, err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "outside the project")) {
			t.Errorf("%s: got %v, want an error", setting, err)
		}
	}
}

// compose-go must not read env_file, so a value never gets into the model before the path check.
func TestEnvFileIsNotRead(t *testing.T) {
	writeProject(t, "p", map[string]string{
		"compose.yaml": "services: {a: {image: alpine, env_file: x.env}}",
		"x.env":        "FROM_FILE=leak\n",
	})
	tp, err := loadCompose(context.Background(), Options{Environ: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(tp.Services["a"]); strings.Contains(string(b), "leak") {
		t.Errorf("compose-go read env_file: %s", b)
	}
}

func TestEnvironment(t *testing.T) {
	writeProject(t, "p", map[string]string{
		"compose.yaml": `
services:
  a:
    image: alpine
    env_file: [base.env, {path: optional.env, required: false}]
    environment:
      FROM_YAML: yaml
      OVERRIDE: from-yaml
      PASS_THROUGH:
      NOT_SET:
      SPACES: "  a = b  "
  b:
    image: alpine
    environment: ["MULTI=line1\nline2"]
`,
		"base.env": "OVERRIDE=from-file\nFROM_FILE='quoted # value'\nEXPANDED=${PROJECT_VAR}-x\n",
		".env":     "PROJECT_VAR=pv\n",
	})
	p, err := load(t, Options{Environ: []string{"PASS_THROUGH=shell"}})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := p.Service("a")
	want := map[string]string{
		"FROM_YAML": "yaml", "OVERRIDE": "from-yaml", "PASS_THROUGH": "shell", "SPACES": "  a = b  ",
		"FROM_FILE": "quoted # value", "EXPANDED": "pv-x",
	}
	if !reflect.DeepEqual(a.Environment, want) {
		t.Errorf("environment %v, want %v", a.Environment, want)
	}
	if b, _ := p.Service("b"); len(b.Environment) != 0 {
		t.Errorf("a value with a line break was accepted: %v", b.Environment)
	}
	if err := p.Err(); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Errorf("Err() = %v", err)
	}
	r := p.Redacted()
	if ra, _ := r.Service("a"); ra.Environment["FROM_YAML"] != "***" {
		t.Errorf("Redacted: %v", ra.Environment)
	}
	if a.Environment["FROM_YAML"] != "yaml" {
		t.Error("Redacted changed the original")
	}
	withArgs := &Project{Services: []Service{{Name: "s", Build: &Build{Args: map[string]string{"TOKEN": "v"}}}}}
	if r := withArgs.Redacted(); r.Services[0].Build.Args["TOKEN"] != "***" || withArgs.Services[0].Build.Args["TOKEN"] != "v" {
		t.Errorf("build args: %v", r.Services[0].Build.Args)
	}
}

func TestEnvironmentRejects(t *testing.T) {
	for name, env := range map[string]string{
		"bad name":     "{'A-B': x}",
		"name space":   "['A B=x']",
		"missing file": "{}\n    env_file: nothere.env",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    environment: " + env + "\n"})
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSecretWarnings(t *testing.T) {
	writeProject(t, "p", map[string]string{
		"compose.yaml": `
services:
  a:
    image: "alpine:${TAG}"
    command: ["echo", "${AWS_SECRET_ACCESS_KEY}", "${DB_PASSWORD}"]
    environment: [GITHUB_TOKEN, HOME_DIR]
`,
		".env": "DB_PASSWORD=local\nTAG=3\n",
	})
	p, err := load(t, Options{Environ: []string{"AWS_SECRET_ACCESS_KEY=x", "GITHUB_TOKEN=y", "HOME_DIR=/h", "TAG=3"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range p.Findings {
		if strings.Contains(f.Message, "shell environment") {
			got = append(got, f.Service+"/"+f.Message[:strings.Index(f.Message, " from")])
		}
	}
	want := []string{`/takes "AWS_SECRET_ACCESS_KEY"`, `a/takes "GITHUB_TOKEN"`}
	if !slices.Equal(got, want) {
		t.Errorf("warnings %q, want %q", got, want)
	}
}

func TestPorts(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a:
    image: alpine
    ports: ["8080:80", "127.0.0.1:5432:5432/tcp", "9000-9001:9000-9001/udp", "[::1]:6000:6000"]
  b:
    image: alpine
    ports: ["0.0.0.0:7000:7000", "192.168.1.5:7001:7001"]
`})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := p.Service("a")
	// Sorted by host IP, protocol and port; a range is one entry.
	want := []Port{
		{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"},
		{HostPort: 9000, ContainerPort: 9000, Protocol: "udp", Count: 2},
		{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 5432, ContainerPort: 5432, Protocol: "tcp"},
		{HostIP: netip.MustParseAddr("::1"), HostPort: 6000, ContainerPort: 6000, Protocol: "tcp"},
	}
	if !reflect.DeepEqual(a.Ports, want) {
		t.Errorf("ports %+v", a.Ports)
	}
	var warnings int
	for _, f := range p.Findings {
		if f.Service == "b" && f.Field == "ports" && f.Severity == Warning {
			warnings++
		}
	}
	if warnings != 2 || p.Err() != nil {
		t.Errorf("wide bindings: %d warnings, Err %v", warnings, p.Err())
	}
}

func TestPortsRejects(t *testing.T) {
	for name, ports := range map[string]string{
		"no host port": `["3000"]`,
		"host range":   `["8000-8001:80"]`,
		"sctp":         `["80:80/sctp"]`,
		"bad ip":       `["evil:80:80"]`,
		"duplicate":    `["8080:80", "8080:81"]`,
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, ports: " + ports + "}}"})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMounts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, d := range []string{".ssh", "projects/app/src"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(home, "projects", "app")
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`
services:
  a:
    image: alpine
    volumes:
      - data:/data
      - ext:/ext:ro
      - ./src:/src
      - type: tmpfs
        target: /cache
    tmpfs: ["/run:size=1m"]
volumes:
  data: {}
  ext: {external: true, name: shared-cache}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := p.Service("a")
	canonical, _ := filepath.EvalSymlinks(filepath.Join(dir, "src"))
	want := []Mount{
		{Type: MountVolume, Source: "app_data", Target: "/data"},
		{Type: MountVolume, Source: "shared-cache", Target: "/ext", ReadOnly: true},
		{Type: MountBind, Source: canonical, Target: "/src"},
		{Type: MountTmpfs, Target: "/cache"},
		{Type: MountTmpfs, Target: "/run"},
	}
	if !reflect.DeepEqual(a.Mounts, want) {
		t.Errorf("mounts %+v", a.Mounts)
	}
	wantVols := []Volume{{Key: "data", Name: "app_data"}, {Key: "ext", Name: "shared-cache", External: true}}
	if !reflect.DeepEqual(p.Volumes, wantVols) {
		t.Errorf("volumes %+v", p.Volumes)
	}
	if p.Err() != nil || len(p.Findings) != 1 || p.Findings[0].Field != "tmpfs" {
		t.Errorf("findings %v", p.Findings)
	}
}

func TestBindMountRules(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, d := range []string{".ssh", ".config/gcloud", "projects/app/data"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(home, "projects", "app")
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(dir, "keys")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	type want int
	const (
		ok want = iota
		warning
		failure        // an error finding
		refused        // a load error
		outsideRefused // a load error, unless --allow-outside-mounts
	)
	cases := map[string]want{
		"./data:/d":                 ok,
		"./missing:/d":              failure,
		outside + ":/d":             outsideRefused,
		"~/.ssh:/d":                 refused,
		"./keys:/d":                 refused, // a symlink to ~/.ssh
		"../..:/d":                  refused, // the home directory
		"/:/host":                   refused,
		home + "/.config/gcloud:/g": refused,
		"/var/run:/r":               refused,
		home + "/.kube:/k":          refused,
		home + "/.config:/c":        refused, // contains ~/.config/gcloud (second review, finding 7)
	}
	if goruntime.GOOS == "darwin" {
		// The same directories through an APFS firmlink and in other letter case (review finding 1).
		real, _ := filepath.EvalSymlinks(home)
		cases["/System/Volumes/Data"+real+"/.ssh:/d"] = refused
		cases[home+"/.SSH:/d"] = refused
		cases[strings.ToUpper(home)+":/d"] = refused
		// Directories above the home directory through the firmlink root (third review, finding 3).
		cases["/System/Volumes/Data:/d"] = refused
		cases["/private/var:/v"] = refused
		cases["/.vol:/v"] = refused // fourth review, F3
	}
	os.MkdirAll(filepath.Join(home, ".kube"), 0o755)
	for spec, w := range cases {
		t.Run(spec, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {a: {image: alpine, volumes: ['"+spec+"']}}"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)
			p, err := load(t, Options{})
			switch {
			case w == refused:
				if err == nil || !strings.Contains(err.Error(), "allow-sensitive-mounts") {
					t.Errorf("got %v, want a refusal", err)
				}
				if p2, err := load(t, Options{AllowSensitiveMounts: true}); err != nil || p2.Err() != nil {
					t.Errorf("--allow-sensitive-mounts: %v %v", err, p2.Err())
				}
				return
			case w == outsideRefused:
				if err == nil || !strings.Contains(err.Error(), "allow-outside-mounts") {
					t.Errorf("got %v, want a refusal", err)
				}
				if p, err = load(t, Options{AllowOutsideMounts: true}); err != nil {
					t.Fatalf("--allow-outside-mounts: %v", err)
				}
				w = warning
			case err != nil:
				t.Fatalf("load: %v", err)
			}
			var sev Severity
			for _, f := range p.Findings {
				if f.Field == "volumes" {
					sev = f.Severity
				}
			}
			if map[want]Severity{ok: "", warning: Warning, failure: Failure}[w] != sev {
				t.Errorf("severity %q, findings %v", sev, p.Findings)
			}
		})
	}
}

func TestVolumeRejects(t *testing.T) {
	for name, content := range map[string]string{
		"anonymous": "services: {a: {image: alpine, volumes: ['/data']}}",
		"driver":    "services: {a: {image: alpine, volumes: ['v:/v']}}\nvolumes: {v: {driver: nfs}}",
		"nocopy":    "services: {a: {image: alpine, volumes: [{type: volume, source: v, target: /v, volume: {nocopy: true}}]}}\nvolumes: {v: {}}",
		"bad name":  "services: {a: {image: alpine, volumes: ['v:/v']}}\nvolumes: {v: {name: '../x'}}",
		"target":    "services: {a: {image: alpine, volumes: ['v:/a:b']}}\nvolumes: {v: {}}",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": content})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNetworks(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a:
    image: alpine
    networks:
      back: {}
      front: {priority: 10}
  b:
    image: alpine
networks:
  front: {}
  back: {internal: true}
  shared: {external: true, name: dev-shared}
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	a, _ := p.Service("a")
	if !slices.Equal(a.Networks, []string{"p_front", "p_back"}) {
		t.Errorf("a networks %q", a.Networks)
	}
	if b, _ := p.Service("b"); !slices.Equal(b.Networks, []string{"p_default"}) {
		t.Errorf("b networks %q", b.Networks)
	}
	want := []Network{{Key: "back", Name: "p_back", Internal: true}, {Key: "default", Name: "p_default"},
		{Key: "front", Name: "p_front"}, {Key: "shared", Name: "dev-shared", External: true}}
	if !reflect.DeepEqual(p.Networks, want) {
		t.Errorf("networks %+v", p.Networks)
	}
}

func TestNetworkRejects(t *testing.T) {
	for name, content := range map[string]string{
		"driver":     "services: {a: {image: alpine, networks: [n]}}\nnetworks: {n: {driver: overlay}}",
		"ipam":       "services: {a: {image: alpine, networks: [n]}}\nnetworks: {n: {ipam: {config: [{subnet: 10.1.0.0/16}]}}}",
		"fixed ip":   "services: {a: {image: alpine, networks: {n: {ipv4_address: 10.1.0.5}}}}\nnetworks: {n: {}}",
		"bad name":   "services: {a: {image: alpine, networks: [n]}}\nnetworks: {n: {name: Upper_Case}}",
		"driver_opt": "services: {a: {image: alpine, networks: [n]}}\nnetworks: {n: {driver_opts: {mtu: '1400'}}}",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": content})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHealthCheck(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  app:
    image: alpine
    depends_on: {db: {condition: service_healthy}}
  db:
    image: postgres:17
    healthcheck:
      test: pg_isready -U postgres
      interval: 2s
      retries: 5
      start_period: 10s
  cache:
    image: alpine
    healthcheck: {test: ["CMD", "redis-cli", "ping"]}
  off:
    image: alpine
    healthcheck: {disable: true}
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	db, _ := p.Service("db")
	want := &HealthCheck{Test: []string{"/bin/sh", "-c", "pg_isready -U postgres"}, Interval: 2 * time.Second,
		Timeout: DefaultHealthTimeout, Retries: 5, StartPeriod: 10 * time.Second, StartInterval: DefaultHealthStartInterval}
	if !reflect.DeepEqual(db.Health, want) {
		t.Errorf("db health %+v", db.Health)
	}
	if c, _ := p.Service("cache"); !slices.Equal(c.Health.Test, []string{"redis-cli", "ping"}) {
		t.Errorf("cache health %+v", c.Health)
	}
	if o, _ := p.Service("off"); o.Health != nil {
		t.Error("a disabled check is not nil")
	}
}

func TestHealthCheckRejects(t *testing.T) {
	for name, content := range map[string]string{
		"option first": "services: {a: {image: alpine, healthcheck: {test: [CMD, --x]}}}",
		"interval 0":   "services: {a: {image: alpine, healthcheck: {test: [CMD, 'true'], interval: 0s}}}",
		"interval 2h":  "services: {a: {image: alpine, healthcheck: {test: [CMD, 'true'], interval: 2h}}}",
		"retries 0":    "services: {a: {image: alpine, healthcheck: {test: [CMD, 'true'], retries: 0}}}",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": content})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExtraHostsAndAliases(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a:
    image: alpine
    extra_hosts: ["db.local=10.0.0.5", "api.local:10.0.0.5", "v6.local=::1", "mac.local=host-gateway"]
    networks:
      default: {aliases: [api, api.internal]}
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	a, _ := p.Service("a")
	want := []HostEntry{{IP: netip.MustParseAddr("10.0.0.5"), Hosts: []string{"api.local", "db.local"}},
		{IP: netip.MustParseAddr("::1"), Hosts: []string{"v6.local"}}, {Hosts: []string{"mac.local"}, Gateway: true}}
	if !reflect.DeepEqual(a.ExtraHosts, want) {
		t.Errorf("extra_hosts %+v", a.ExtraHosts)
	}
	if !reflect.DeepEqual(a.Aliases, map[string][]string{"p_default": {"api", "api.internal"}}) {
		t.Errorf("aliases %v", a.Aliases)
	}
}

func TestHostsInjection(t *testing.T) {
	for name, content := range map[string]string{
		"newline in host": `services: {a: {image: alpine, extra_hosts: ["evil\n1.2.3.4 github.com=10.0.0.1"]}}`,
		"space in host":   `services: {a: {image: alpine, extra_hosts: ["a b=10.0.0.1"]}}`,
		"bad ip":          `services: {a: {image: alpine, extra_hosts: ["a=10.0.0.1 github.com"]}}`,
		"zone":            `services: {a: {image: alpine, extra_hosts: ["a=fe80::1%en0"]}}`,
		"bad alias":       `services: {a: {image: alpine, networks: {default: {aliases: ["a\nb"]}}}}`,
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": content})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A service_healthy dependency without a check in the file is accepted. up looks in the image.
func TestHealthyWithoutCheckInFile(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, depends_on: {b: {condition: service_healthy}}}, b: {image: alpine}}"})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Errorf("got %v, %v", err, p.Err())
	}
}

func TestHealthFromImage(t *testing.T) {
	hc, err := HealthFromImage([]string{"CMD-SHELL", "test -f /ready"}, 3*time.Second, 0, 0, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	want := &HealthCheck{Test: []string{"/bin/sh", "-c", "test -f /ready"}, Interval: 3 * time.Second,
		Timeout: DefaultHealthTimeout, Retries: 4, StartInterval: DefaultHealthStartInterval}
	if !reflect.DeepEqual(hc, want) {
		t.Errorf("got %+v", hc)
	}
	if hc, err := HealthFromImage([]string{"NONE"}, 0, 0, 0, 0, 0); hc != nil || err != nil {
		t.Errorf("NONE: %+v, %v", hc, err)
	}
	for _, bad := range [][]string{{"CMD", "--x"}, {"BAD", "x"}, {"CMD", "a\x00b"}} {
		if _, err := HealthFromImage(bad, 0, 0, 0, 0, 0); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, err := HealthFromImage([]string{"CMD", "true"}, 2*time.Hour, 0, 0, 0, 0); err == nil {
		t.Error("accepted an interval of 2h")
	}
}

func TestDiscovery(t *testing.T) {
	for _, mode := range []string{"", DiscoveryHosts, DiscoveryDNS} {
		ext := ""
		if mode != "" {
			ext = "x-container-compose: {discovery: " + mode + "}\n"
		}
		writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine}}\n" + ext})
		p, err := load(t, Options{})
		if err != nil || p.Err() != nil {
			t.Fatalf("discovery %q: %v %v", mode, err, p.Err())
		}
		if want := cmp.Or(mode, DiscoveryHosts); p.Discovery != want {
			t.Errorf("discovery %q: got %q", mode, p.Discovery)
		}
	}
}

func TestEachBuildFieldHasAGroup(t *testing.T) {
	seen := map[string]bool{}
	walkFields(reflect.ValueOf(types.BuildConfig{}), func(f reflect.StructField, _ reflect.Value) {
		seen[f.Name] = true
		if _, ok := buildFields[f.Name]; !ok {
			t.Errorf("build field %s (%s) has no group", f.Name, yamlName(f))
		}
	})
	for name := range buildFields {
		if !seen[name] {
			t.Errorf("buildFields has %s, but types.BuildConfig does not", name)
		}
	}
}

func TestBuild(t *testing.T) {
	dir := writeProject(t, "Shop", map[string]string{
		"compose.yaml": `
services:
  api:
    build:
      context: ./api
      dockerfile: docker/Dockerfile.dev
      target: dev
      args: {VERSION: "1.2", FROM_ENV: null, API_TOKEN: x}
      no_cache: true
  web:
    image: registry.local/web:1
    build: ./web
`,
	})
	for _, d := range []string{"api/docker", "web"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"api/docker/Dockerfile.dev", "web/Dockerfile"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("FROM alpine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := load(t, Options{Environ: []string{"FROM_ENV=env"}})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	canonical, _ := filepath.EvalSymlinks(dir)
	api, _ := p.Service("api")
	want := &Build{Context: filepath.Join(canonical, "api"), Dockerfile: filepath.Join(canonical, "api/docker/Dockerfile.dev"),
		Args: map[string]string{"VERSION": "1.2", "FROM_ENV": "env", "API_TOKEN": "x"}, Target: "dev", NoCache: true}
	if api.Image != "shop-api" || !reflect.DeepEqual(api.Build, want) {
		t.Errorf("api image %q build %+v", api.Image, api.Build)
	}
	if web, _ := p.Service("web"); web.Image != "registry.local/web:1" || web.Build.Dockerfile != filepath.Join(canonical, "web/Dockerfile") {
		t.Errorf("web %+v", web)
	}
	var warned bool
	for _, f := range p.Findings {
		warned = warned || (f.Field == "build.args" && strings.Contains(f.Message, "API_TOKEN"))
	}
	if !warned {
		t.Errorf("no warning for a secret-like build argument: %v", p.Findings)
	}
}

func TestBuildRejects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(home, ".ssh", "Dockerfile"), []byte("FROM alpine\n"), 0o600)
	os.WriteFile(filepath.Join(home, "Dockerfile"), []byte("FROM alpine\n"), 0o600)
	for name, build := range map[string]string{
		"home context":  "{context: " + home + "}",
		"ssh context":   "{context: " + filepath.Join(home, ".ssh") + "}",
		"remote":        "{context: 'https://github.com/x/y.git'}",
		"ssh agent":     "{context: ., ssh: [default]}",
		"no dockerfile": "{context: ., dockerfile: nothere}",
		"privileged":    "{context: ., privileged: true}",
		"platform":      "{context: ., platforms: [linux/amd64, linux/arm64]}",
		"platform-s390": "{context: ., platforms: [linux/s390x]}",
		"bad target":    "{context: ., target: 'a b'}",
		"bad arg":       "{context: ., args: {'A B': x}}",
	} {
		t.Run(name, func(t *testing.T) {
			writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {build: " + build + "}}", "Dockerfile": "FROM alpine\n"})
			p, err := load(t, Options{})
			if err == nil && p.Err() == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestResources(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a: {image: alpine, cpus: 1.5, mem_limit: 512m}
  b:
    image: alpine
    deploy: {resources: {limits: {cpus: "2", memory: 1g}, reservations: {memory: 64m}}}
  c: {image: alpine, mem_limit: 64m}
  d: {image: alpine, deploy: {replicas: 3}}
`})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	get := func(n string) Service { s, _ := p.Service(n); return s }
	if a := get("a"); a.CPUs != 2 || a.MemoryMiB != 512 {
		t.Errorf("a: %d CPUs, %d MiB", a.CPUs, a.MemoryMiB)
	}
	if b := get("b"); b.CPUs != 2 || b.MemoryMiB != 1024 {
		t.Errorf("b: %d CPUs, %d MiB", b.CPUs, b.MemoryMiB)
	}
	if c := get("c"); c.MemoryMiB != 200 {
		t.Errorf("c: %d MiB, want the minimum 200", c.MemoryMiB)
	}
	got := map[string]Severity{}
	for _, f := range p.Findings {
		got[f.Service+"/"+f.Field] = f.Severity
	}
	for k, sev := range map[string]Severity{"a/cpus": Warning, "b/deploy": Warning, "c/mem_limit": Warning, "d/deploy": Failure} {
		if got[k] != sev {
			t.Errorf("%s: %q, want %q", k, got[k], sev)
		}
	}
}

func TestProcessSettings(t *testing.T) {
	writeProject(t, "p", map[string]string{
		"compose.yaml": `
services:
  a:
    image: alpine
    user: "1000:1000"
    labels: {com.example.Team: core, "tier": "web"}
    label_file: extra.labels
    cap_add: [NET_ADMIN]
    cap_drop: [ALL]
    init: true
    read_only: true
    tty: true
    stdin_open: true
    ulimits: {nofile: {soft: 1024, hard: 2048}, nproc: 512}
    platform: linux/amd64
    shm_size: 128m
`,
		"extra.labels": "from.file=yes\n",
	})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	a, _ := p.Service("a")
	want := Process{User: "1000:1000", Labels: map[string]string{"com.example.Team": "core", "tier": "web", "from.file": "yes"},
		CapAdd: []string{"NET_ADMIN"}, CapDrop: []string{"ALL"}, Init: true, ReadOnly: true, TTY: true, StdinOpen: true,
		Ulimits: []Ulimit{{"nofile", 1024, 2048}, {"nproc", 512, 512}}, Platform: "linux/amd64", ShmSizeMiB: 128}
	if !reflect.DeepEqual(a.Process, want) {
		t.Errorf("got  %+v\nwant %+v", a.Process, want)
	}
}

// The runtime closes the input of a detached container without a TTY (APPLE_CONTAINER.md §8).
func TestStdinOpenWithoutTTY(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a: {image: alpine, stdin_open: true}
  b: {image: alpine, stdin_open: true, tty: true}
  c: {image: alpine, tty: true}
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	got := map[string]Severity{}
	for _, f := range p.Findings {
		got[f.Service+"/"+f.Field] = f.Severity
	}
	if len(got) != 1 || got["a/stdin_open"] != Warning {
		t.Errorf("findings %v, want only a warning for a/stdin_open", got)
	}
	if a, _ := p.Service("a"); !a.Process.StdinOpen || a.Process.TTY {
		t.Errorf("a: %+v", a.Process)
	}
	if c, _ := p.Service("c"); !c.Process.TTY || c.Process.StdinOpen {
		t.Errorf("c: %+v", c.Process)
	}
}

func TestProcessRejects(t *testing.T) {
	for name, setting := range map[string]string{
		"our label":     "labels: {dev.container-compose.project: other}",
		"our label up":  "labels: {Dev.Container-Compose.Project: other}",
		"label equals":  "labels: {a: 'b=c'}",
		"label newline": `labels: {a: "b\nc"}`,
		"label option":  "labels: {'-x': y}",
		"user option":   "user: '--privileged'",
		"user space":    "user: 'a b'",
		"cap":           "cap_add: ['net admin']",
		"ulimit":        "ulimits: {'no file': 1}",
		"ulimit order":  "ulimits: {nofile: {soft: 10, hard: 5}}",
		"platform":      "platform: linux/s390x",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    " + setting + "\n"})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStopSettingsLoad(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, stop_signal: SIGINT, stop_grace_period: 1m30s}}"})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	if a, _ := p.Service("a"); a.StopSignal != "SIGINT" || a.StopTimeout != 90*time.Second {
		t.Errorf("got %q %v", a.StopSignal, a.StopTimeout)
	}
	writeProject(t, "q", map[string]string{"compose.yaml": "services: {a: {image: alpine, stop_signal: 'SIG;KILL'}}"})
	if _, err := load(t, Options{}); err == nil {
		t.Error("accepted a bad signal")
	}
}

func TestSecretsAndConfigs(t *testing.T) {
	dir := writeProject(t, "p", map[string]string{
		"compose.yaml": `
services:
  a:
    image: alpine
    secrets: [db_pass, {source: api_key, target: api.txt}]
    configs: [{source: app_conf, target: /etc/app.conf}, inline]
secrets:
  db_pass: {file: ./secrets/db.txt}
  api_key: {environment: API_KEY}
configs:
  app_conf: {file: ./app.conf}
  inline: {content: "hello"}
`,
		"app.conf": "x=1\n",
	})
	os.MkdirAll(filepath.Join(dir, "secrets"), 0o700)
	os.WriteFile(filepath.Join(dir, "secrets", "db.txt"), []byte("pw"), 0o600)
	p, err := load(t, Options{Environ: []string{"API_KEY=key-value-123"}})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	a, _ := p.Service("a")
	var targets []string
	for _, f := range a.Files {
		targets = append(targets, f.Kind+":"+f.Key+"->"+f.Target)
	}
	want := []string{"config:app_conf->/etc/app.conf", "config:inline->/inline", "secret:api_key->/run/secrets/api.txt", "secret:db_pass->/run/secrets/db_pass"}
	if !slices.Equal(targets, want) {
		t.Errorf("mounts %q", targets)
	}
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "key-value-123") || strings.Contains(string(b), `"hello"`) {
		t.Errorf("a value is in the output: %s", b)
	}
}

func TestSecretsReject(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "id_rsa"), []byte("key"), 0o600)
	for name, content := range map[string]string{
		"outside file": "services: {a: {image: alpine, secrets: [s]}}\nsecrets: {s: {file: " + filepath.Join(outside, "id_rsa") + "}}",
		"missing file": "services: {a: {image: alpine, secrets: [s]}}\nsecrets: {s: {file: ./nothere}}",
		"external cfg": "services: {a: {image: alpine, configs: [c]}}\nconfigs: {c: {external: true}}",
		"bad ext name": "services: {a: {image: alpine, secrets: [s]}}\nsecrets: {s: {external: true, name: '../x'}}",
		"unset env":    "services: {a: {image: alpine, secrets: [s]}}\nsecrets: {s: {environment: NOT_SET_X}}",
		"bad target":   "services: {a: {image: alpine, configs: [{source: c, target: 'a:b'}]}}\nconfigs: {c: {content: x}}",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": content})
		p, err := load(t, Options{})
		if err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExternalSecret(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, secrets: [db, api]}}\nsecrets: {db: {external: true}, api: {external: true, name: shared_api_key}}"})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	got := map[string]string{}
	for _, f := range p.Files {
		got[f.Key] = f.External
	}
	if got["db"] != "db" || got["api"] != "shared_api_key" {
		t.Errorf("external names %v", got)
	}
}

func TestComposeFileFromDotEnv(t *testing.T) {
	victim := writeProject(t, "victim", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n"})
	writeProject(t, "p", map[string]string{
		"compose.yaml":  "services:\n  b:\n    image: alpine\n",
		"override.yaml": "services:\n  b:\n    command: [x]\n",
		".env":          "COMPOSE_FILE=" + victim + "/compose.yaml:override.yaml\n",
	})
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "COMPOSE_FILE") {
		t.Fatalf("accepted a COMPOSE_FILE outside the directory of .env: %v", err)
	}
	os.WriteFile(".env", []byte("COMPOSE_FILE=compose.yaml:override.yaml\n"), 0o644)
	p, err := load(t, Options{})
	if err != nil || len(p.ComposeFiles) != 2 {
		t.Fatalf("refused a COMPOSE_FILE inside the project: %v", err)
	}
	// The shell environment of the user is trusted.
	os.WriteFile(".env", nil, 0o644)
	if _, err := load(t, Options{Environ: []string{"COMPOSE_FILE=" + victim + "/compose.yaml"}}); err != nil {
		t.Errorf("refused COMPOSE_FILE from the environment: %v", err)
	}
}

func TestReferencesMustBeInTheProject(t *testing.T) {
	outside := writeProject(t, "outside", map[string]string{
		"compose.yaml": "services:\n  v:\n    image: alpine\n",
		"creds":        "AWS_SECRET_ACCESS_KEY=x\n",
		".env":         "X=1\n",
	})
	base := "services:\n  a:\n    image: alpine\n"
	inc := "services:\n  i:\n    image: alpine\n"
	// OUT is the absolute path of the outside directory, REL is the relative path to it.
	for name, files := range map[string]map[string]string{
		"include path":      {"compose.yaml": base + "include: [OUT/compose.yaml]\n"},
		"include relative":  {"compose.yaml": base + "include: [REL/compose.yaml]\n"},
		"include env_file":  {"compose.yaml": base + "include: [{path: inc.yaml, env_file: REL/creds}]\n", "inc.yaml": inc},
		"include proj dir":  {"compose.yaml": base + "include: [{path: inc.yaml, project_directory: REL}]\n", "inc.yaml": inc},
		"include variable":  {"compose.yaml": base + "include:\n  - ${HOME}/x.yaml\n"},
		"nested include":    {"compose.yaml": base + "include: [sub/inc.yaml]\n", "sub/inc.yaml": "include: [OUT/compose.yaml]\n" + inc},
		"extends file":      {"compose.yaml": "services:\n  a:\n    extends: {file: REL/compose.yaml, service: v}\n"},
		"nested extends":    {"compose.yaml": "services:\n  a:\n    extends: {file: base.yaml, service: b}\n", "base.yaml": "services:\n  b:\n    extends: {file: OUT/compose.yaml, service: v}\n"},
		"include in a list": {"compose.yaml": base + "include: [{path: [inc.yaml, OUT/compose.yaml]}]\n", "inc.yaml": inc},
	} {
		dir := writeProject(t, "p", nil)
		rel, _ := filepath.Rel(dir, outside)
		for f, c := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
			c = strings.ReplaceAll(strings.ReplaceAll(c, "OUT", outside), "REL", rel)
			os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644)
		}
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.Contains(err.Error(), "outside the project") && !strings.Contains(err.Error(), "interpolation") {
			t.Errorf("%s: wrong error: %v", name, err)
		}
	}

	// A .env symlink that points out, also the .env of an included directory.
	dir := writeProject(t, "p", map[string]string{"compose.yaml": base})
	os.Symlink(outside+"/creds", filepath.Join(dir, ".env"))
	if _, err := load(t, Options{}); err == nil {
		t.Error(".env symlink: accepted")
	}
	dir = writeProject(t, "p", map[string]string{"compose.yaml": base + "include: [sub/compose.yaml]\n"})
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "compose.yaml"), []byte("services:\n  s:\n    image: alpine\n"), 0o644)
	os.Symlink(outside+"/creds", filepath.Join(dir, "sub", ".env"))
	if _, err := load(t, Options{}); err == nil {
		t.Error("included .env symlink: accepted")
	}

	writeProject(t, "p", map[string]string{
		"compose.yaml": base + "  b:\n    extends: {file: base.yaml, service: b}\n    command: !reset []\n" +
			"include: [{path: inc.yaml, env_file: inc.env}]\n",
		"inc.yaml":  "services:\n  i:\n    image: alpine:${TAG}\n",
		"inc.env":   "TAG=3.20\n",
		"base.yaml": "services:\n  b:\n    image: alpine\n    command: [x]\n",
	})
	if p, err := load(t, Options{}); err != nil || len(p.Services) != 3 {
		t.Errorf("refused include and extends inside the project: %v", err)
	}
}

func TestProjectDirIsCanonical(t *testing.T) {
	dir := writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n"})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(link)
	p, err := load(t, Options{})
	want, _ := filepath.EvalSymlinks(dir)
	if err != nil || p.Dir != want {
		t.Errorf("got %q, %v, want %q", p.Dir, err, want)
	}
}

// compose-go normalises a hostile name. The result must be a safe name, not the value from the file.
func TestHostileProjectNameIsNormalised(t *testing.T) {
	for _, name := range []string{"-p", "../p", "P;id"} {
		writeProject(t, "x", map[string]string{"compose.yaml": "name: '" + name + "'\nservices: {a: {image: alpine}}\n"})
		p, err := load(t, Options{})
		if err == nil && (validate.ProjectName(p.Name) != nil || p.Name == name) {
			t.Errorf("%q gave the name %q", name, p.Name)
		}
	}
}

// docs/SETTINGS.md is generated. UPDATE_DOCS=1 (make docs) writes it again.
func TestSettingsDoc(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "SETTINGS.md")
	want := SettingsDoc()
	if os.Getenv("UPDATE_DOCS") == "1" {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("docs/SETTINGS.md is not current; run make docs (%v)", err)
	}
}

// The cases of the second review: each one loaded a file outside the project before the fix.
func TestReferencesReviewCases(t *testing.T) {
	outside := writeProject(t, "outside", map[string]string{
		"compose.yaml": "services:\n  v:\n    image: alpine\n",
		"creds":        "LEAK=x\n",
		".env":         "LEAK=y\n",
	})
	inc := "services:\n  i:\n    image: alpine\n"
	for name, files := range map[string]map[string]string{
		"key case Path":        {"compose.yaml": "include: [{Path: OUT/compose.yaml}]\n"},
		"key case PATH":        {"compose.yaml": "include: [{PATH: REL/compose.yaml}]\n"},
		"key case Env_File":    {"compose.yaml": "include: [{path: inc.yaml, Env_File: REL/creds}]\n", "inc.yaml": inc},
		"key case Project_Dir": {"compose.yaml": "include: [{path: inc.yaml, Project_Directory: REL}]\n", "inc.yaml": inc},
		"reset merge extends":  {"compose.yaml": "x-a: &a {file: REL/compose.yaml, service: v}\nservices:\n  a:\n    extends:\n      <<: *a\n      file: !reset inside.yaml\n", "inside.yaml": "services:\n  v:\n    image: alpine\n"},
		"reset merge include":  {"compose.yaml": "x-a: &a {path: REL/compose.yaml}\ninclude:\n  - <<: *a\n    path: !reset inc.yaml\n", "inc.yaml": inc},
		"reset merge env_file": {"compose.yaml": "x-a: &a {path: inc.yaml, env_file: REL/creds}\ninclude:\n  - <<: *a\n    env_file: !reset inc.env\n", "inc.yaml": inc, "inc.env": "A=1\n"},
		"nested env_file":      {"compose.yaml": "include: [inc/a.yaml]\n", "inc/a.yaml": "include: [{path: b.yaml, env_file: ../creds}]\n", "inc/b.yaml": inc},
		"nested project_dir":   {"compose.yaml": "include: [inc/a.yaml]\n", "inc/a.yaml": "include: [{path: b.yaml, project_directory: ..}]\n", "inc/b.yaml": inc},
		"nested extends file":  {"compose.yaml": "services:\n  a:\n    extends: {file: base/b.yaml, service: b}\n", "base/b.yaml": "services:\n  b:\n    extends: {file: c.yaml, service: c}\n", "base/c.yaml": "services:\n  c:\n    image: alpine\n"},
		"extends file list":    {"compose.yaml": "services:\n  a:\n    extends: {file: [x.yaml], service: v}\n", "x.yaml": "services:\n  v:\n    image: alpine\n"},
		"two contexts":         {"compose.yaml": "include: [a/b/x.yaml, {path: a/b/x.yaml, project_directory: .}]\n", "a/b/x.yaml": "include: [{path: y.yaml, env_file: ../../creds}]\n" + inc, "a/b/y.yaml": "services:\n  y:\n    image: alpine\n"},
	} {
		dir := writeProject(t, "p", nil)
		rel, _ := filepath.Rel(dir, outside)
		for f, c := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
			c = strings.ReplaceAll(strings.ReplaceAll(c, "OUT", outside), "REL", rel)
			os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644)
		}
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A relative -f from another directory, and a nested include without paths that depend on the
	// current directory, still load.
	dir := writeProject(t, "ok", map[string]string{"compose.yaml": "include: [inc/a.yaml]\n" + strings.Replace(inc, "i:", "m:", 1)})
	os.MkdirAll(filepath.Join(dir, "inc"), 0o755)
	os.WriteFile(filepath.Join(dir, "inc", "a.yaml"), []byte("include: [b.yaml]\n"+inc), 0o644)
	os.WriteFile(filepath.Join(dir, "inc", "b.yaml"), []byte("services:\n  b:\n    image: alpine\n"), 0o644)
	t.Chdir(filepath.Dir(dir))
	if p, err := load(t, Options{Files: []string{"ok/compose.yaml"}}); err != nil || len(p.Services) != 3 {
		t.Errorf("valid nested include with a relative -f: %v", err)
	}
}

// A Compose file from the default search must not be a symlink to the file of another project (second
// review, finding 5). With -f, the user chose the file.
func TestDefaultComposeFileSymlink(t *testing.T) {
	victim := writeProject(t, "victim", map[string]string{"compose.yaml": "services:\n  db:\n    image: postgres\n    environment: {DB_PASSWORD: secret}\n"})
	dir := writeProject(t, "p", map[string]string{"compose.override.yaml": "services:\n  db:\n    image: attacker/img\n"})
	if err := os.Symlink(filepath.Join(victim, "compose.yaml"), filepath.Join(dir, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("accepted a symlinked compose.yaml: %v", err)
	}
	if _, err := load(t, Options{Files: []string{filepath.Join(dir, "compose.yaml")}}); err != nil {
		t.Errorf("-f with a symlink: %v", err)
	}
}

// Third review: a second YAML document removed include and extends from the check, and jobs had
// extends too. Each case read a file outside the project before the fix.
func TestReferencesMultiDocumentAndJobs(t *testing.T) {
	outside := writeProject(t, "outside", map[string]string{
		"o.yaml": "services:\n  s:\n    image: alpine\n    environment: {SECRET: x}\n",
		"o.env":  "LEAK=x\n",
	})
	in := "services:\n  b:\n    image: alpine\n    command: ['${LEAK}']\n"
	for name, files := range map[string]map[string]string{
		"include reset":    {"compose.yaml": "include:\n  - OUT/o.yaml\n---\ninclude: !reset null\nservices:\n  a:\n    image: x\n"},
		"env_file reset":   {"compose.yaml": "include:\n  - path: in.yaml\n    env_file: OUT/o.env\n---\ninclude: !reset null\nservices:\n  a:\n    image: x\n", "in.yaml": in},
		"include override": {"compose.yaml": "include:\n  - OUT/o.yaml\n---\ninclude: !override [in.yaml]\n", "in.yaml": in},
		"extends replaced": {"compose.yaml": "services:\n  a:\n    extends: {file: OUT/o.yaml, service: s}\n---\nservices:\n  a:\n    extends: {file: in.yaml, service: b}\n", "in.yaml": in},
		"jobs extends":     {"compose.yaml": "services: {a: {image: x}}\njobs:\n  j:\n    profiles: [never]\n    triggers: {manual: true}\n    extends: {file: OUT/o.yaml, service: s}\n"},
	} {
		dir := writeProject(t, "p", nil)
		for f, c := range files {
			os.WriteFile(filepath.Join(dir, f), []byte(strings.ReplaceAll(c, "OUT", outside)), 0o644)
		}
		if p, err := load(t, Options{}); err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// compose-go reads env_file and label_file of pre_start hooks (fourth review, F1).
func TestPreStartFilesMustBeInTheProject(t *testing.T) {
	outside := writeProject(t, "outside", map[string]string{"o.env": "LEAK=x\n"})
	for _, key := range []string{"env_file", "label_file"} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    pre_start:\n      - command: [\"true\"]\n        " + key + ": " + outside + "/o.env\n"})
		if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "outside the project") {
			t.Errorf("%s: got %v", key, err)
		}
	}
}

// The runtime permits 64 --publish values, and a range is one (APPLE_CONTAINER.md §4).
func TestPortRanges(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  pbx:
    image: alpine
    ports: ["127.0.0.1:5060:5060/udp", "127.0.0.1:8088:8088/tcp", "127.0.0.1:10000-10099:10000-10099/udp",
      "11000-11009:21000-21009", "12000:12000", "12002:12002", "12001:12001/udp"]
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	s, _ := p.Service("pbx")
	lo := netip.MustParseAddr("127.0.0.1")
	want := []Port{
		{HostPort: 11000, ContainerPort: 21000, Protocol: "tcp", Count: 10},
		{HostPort: 12000, ContainerPort: 12000, Protocol: "tcp"},
		{HostPort: 12002, ContainerPort: 12002, Protocol: "tcp"},
		{HostPort: 12001, ContainerPort: 12001, Protocol: "udp"},
		{HostIP: lo, HostPort: 8088, ContainerPort: 8088, Protocol: "tcp"},
		{HostIP: lo, HostPort: 5060, ContainerPort: 5060, Protocol: "udp"},
		{HostIP: lo, HostPort: 10000, ContainerPort: 10000, Protocol: "udp", Count: 100},
	}
	if !reflect.DeepEqual(s.Ports, want) {
		t.Errorf("ports\n got  %+v\n want %+v", s.Ports, want)
	}

	var ports []string
	for i := range MaxPortDescriptors + 1 {
		ports = append(ports, fmt.Sprintf("'%d:%d'", 20000+2*i, 20000+2*i))
	}
	writeProject(t, "q", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: [" + strings.Join(ports, ", ") + "]\n"})
	p, err = load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if e := p.Err(); e == nil || !strings.Contains(e.Error(), "65 port publications") {
		t.Errorf("limit: %v", e)
	}
}

// compose-go makes an entry for each port of a range, so a few full ranges cost seconds and GiB (review
// of the port ranges, F1). The check counts the ranges before the load, also from .env.
func TestPublishedPortLimit(t *testing.T) {
	full := "services:\n  a:\n    image: alpine\n    ports: ['127.0.0.1:1-65535:1-65535', '127.0.0.2:1-65535:1-65535', '127.0.0.3:1-65535:1-65535']\n"
	viaEnv := "services:\n  a:\n    image: alpine\n    ports: ['127.0.0.1:${R}:${R}', '127.0.0.2:${R}:${R}', {target: 80, published: '${R}', host_ip: 127.0.0.3}]\n"
	for name, files := range map[string]map[string]string{
		"literal": {"compose.yaml": full},
		".env":    {"compose.yaml": viaEnv, ".env": "R=1-65535\n"},
	} {
		writeProject(t, "p", files)
		start := time.Now()
		_, err := load(t, Options{})
		if err == nil || !strings.Contains(err.Error(), "more than") {
			t.Errorf("%s: got %v", name, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: the refusal took %v", name, d)
		}
	}
	writeProject(t, "ok", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['127.0.0.1:10000-20000:10000-20000/udp', '127.0.0.1:5060:5060/udp']\n"})
	if p, err := load(t, Options{}); err != nil || p.Err() != nil {
		t.Errorf("an RTP range: %v %v", err, p.Err())
	}
}

// A range on an address that is not a loopback address gives one warning, not one for each port.
func TestWideRangeGivesOneWarning(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['0.0.0.0:10000-10999:10000-10999']\n"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, f := range p.Findings {
		if f.Field == "ports" {
			n++
			if !strings.Contains(f.Message, "10000-10999") {
				t.Errorf("message %q", f.Message)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d warnings", n)
	}
}

// 0.0.0.0 and :: bind each address, and an IPv4-mapped address is the IPv4 address (review of the port
// ranges, F6).
func TestPortConflictsWithWildcard(t *testing.T) {
	for name, pair := range map[string][2]string{
		"wildcard first": {"0.0.0.0:10000:80", "127.0.0.1:10000:80"},
		"wildcard last":  {"127.0.0.1:10000:80", "0.0.0.0:10000:80"},
		"ipv6 wildcard":  {"[::]:10000:80", "[::1]:10000:80"},
		"mapped":         {"[::ffff:127.0.0.1]:10000:80", "10000:80"},
		"range":          {"0.0.0.0:9990-10010:9990-10010", "127.0.0.1:10000:80"},
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['" + pair[0] + "']\n  b:\n    image: alpine\n    ports: ['" + pair[1] + "']\n"})
		if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "both publish") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// 0.0.0.0 does not bind IPv6 addresses (third review of the port ranges, F5).
	writeProject(t, "ok", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['127.0.0.1:10000:80', '0.0.0.0:10001:80']\n  b:\n    image: alpine\n    ports: ['127.0.0.2:10000:80', '127.0.0.1:10000:80/udp', '[::1]:10001:80', '[::]:10000:80']\n"})
	if _, err := load(t, Options{}); err != nil {
		t.Errorf("other address or protocol: %v", err)
	}
}

// The count runs on the raw YAML, before compose-go decodes the file and expands the ranges (second
// review of the port ranges, F1). 24 full ranges took 5 s and 1.6 GiB before the fix.
func TestPortCountBeforeDecode(t *testing.T) {
	var lines []string
	for i := range 24 {
		lines = append(lines, fmt.Sprintf("'127.0.0.%d:1-65535:1-65535'", i+1))
	}
	ports := "[" + strings.Join(lines, ", ") + "]"
	for name, compose := range map[string]string{
		"literal": "services:\n  a:\n    image: alpine\n    ports: " + ports + "\n",
		"merge":   "x-p: &p {ports: " + ports + "}\nservices:\n  a:\n    <<: *p\n    image: alpine\n",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": compose})
		start := time.Now()
		_, err := load(t, Options{})
		if err == nil || !strings.Contains(err.Error(), "more than") {
			t.Errorf("%s: got %v", name, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: the refusal took %v", name, d)
		}
	}
}

func TestPortConflictInOneService(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['0.0.0.0:80:80', '127.0.0.1:80:81']\n"})
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "two times") {
		t.Errorf("got %v", err)
	}
}

// compose-go expands a shared node at each use, and alias keys and merge keys can hide ports from a
// simple walk (third review of the port ranges, F2). A huge .env value must not make the count slow
// (F3), and the count must add no "variable is not set" finding (F5).
func TestPortCountSharedAndMerged(t *testing.T) {
	full := "['127.0.0.1:1-65535:1-65535']"
	for name, compose := range map[string]string{
		"shared alias":   "x-a: &a " + full + "\nservices:\n  a: {image: alpine, ports: *a}\n  b: {image: alpine, ports: *a}\n  c: {image: alpine, ports: *a}\n",
		"shared service": "x-s: &s {image: alpine, ports: " + full + "}\nservices:\n  a: *s\n  b: *s\n  c: *s\n",
		"alias key":      "x-k: &k ports\nservices:\n  a: {image: alpine, *k : " + full + "}\n  b: {image: alpine, *k : " + full + "}\n  c: {image: alpine, *k : " + full + "}\n",
		"root merge":     "x-r: &r {services: {a: {image: alpine, ports: " + full + "}, b: {image: alpine, ports: " + full + "}, c: {image: alpine, ports: " + full + "}}}\n<<: *r\n",
		"services merge": "x-m: &m {a: {image: alpine, ports: " + full + "}, b: {image: alpine, ports: " + full + "}, c: {image: alpine, ports: " + full + "}}\nservices:\n  <<: *m\n",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": compose})
		start := time.Now()
		_, err := load(t, Options{})
		if err == nil || !strings.Contains(err.Error(), "more than") {
			t.Errorf("%s: got %v", name, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s: the refusal took %v", name, d)
		}
	}

	// The count only; the full load of compose-go would substitute the huge value at each port, and
	// in the CLI the watchdog limits that.
	var ports []string
	for i := range 20000 {
		ports = append(ports, fmt.Sprintf("'${A}%d'", i))
	}
	dir := writeProject(t, "big", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: [" + strings.Join(ports, ", ") + "]\n"})
	raw, err := rawDocument(filepath.Join(dir, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if n := portCount(raw, map[string]string{"A": strings.Repeat("7", 4<<20)}); n != 20000 {
		t.Errorf("count %d", n)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("a huge environment value: the count took %v", d)
	}

	writeProject(t, "warn", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    ports: ['${Q:-8080}:80']\n"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Findings {
		if strings.Contains(f.Message, "variable is not set") {
			t.Errorf("finding from the count: %v", f)
		}
	}
}

func TestDNSSettings(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `services:
  a:
    image: alpine
    dns: [1.1.1.1, "2606:4700:4700::1111"]
    dns_search: [corp.example, b.example]
    dns_opt: ["ndots:2", rotate]
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatalf("%v %v", err, p.Err())
	}
	pr := p.Services[0].Process
	if !slices.Equal(pr.DNS, []string{"1.1.1.1", "2606:4700:4700::1111"}) || !slices.Equal(pr.DNSSearch, []string{"corp.example", "b.example"}) ||
		!slices.Equal(pr.DNSOptions, []string{"ndots:2", "rotate"}) {
		t.Errorf("process %+v", pr)
	}
	for _, bad := range []string{"dns: [not-an-ip]", "dns_search: [\"bad domain\"]", "dns_opt: [\"--evil\"]", "dns_opt: [\"a b\"]"} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    " + bad + "\n"})
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// dns mode gives its own resolv.conf, so the settings would have no effect.
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, dns: [1.1.1.1]}}\nx-container-compose: {discovery: dns}\n"})
	if p, err := load(t, Options{}); err != nil || p.Err() == nil {
		t.Errorf("dns with discovery dns: %v %v", err, p.Err())
	}
}

func TestMACAddresses(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `services:
  a:
    image: alpine
    mac_address: 02:42:AC:11:00:02
    networks:
      back: {mac_address: "02:42:ac:11:00:03"}
      front: {priority: 10}
networks: {front: {}, back: {}}
`})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatalf("%v %v", err, p.Err())
	}
	s := p.Services[0]
	if s.MAC != "02:42:ac:11:00:02" || s.NetworkMACs["p_back"] != "02:42:ac:11:00:03" || s.Networks[0] != "p_front" {
		t.Errorf("service %+v", s)
	}
	for _, bad := range []string{
		"mac_address: 01:00:5e:00:00:01", // multicast
		"mac_address: 00:00:00:00:00:00",
		"mac_address: 02:42:ac:11:00",
		"mac_address: 02-42-ac-11-00-02",
		"mac_address: 02:42:ac:11:00:02\n    networks: {default: {mac_address: \"02:42:ac:11:00:09\"}}", // different on the first network
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    image: alpine\n    " + bad + "\n"})
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBuildLabelsTagsSSH(t *testing.T) {
	compose := `services:
  a:
    build:
      context: .
      labels: {org.example.team: web}
      tags: ["a:extra", "registry.example/a:v1"]
      ssh: [default]
`
	writeProject(t, "p", map[string]string{"compose.yaml": compose, "Dockerfile": "FROM alpine\n"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Err() == nil {
		t.Error("build.ssh without --allow-ssh-agent gave no error")
	}
	p, err = load(t, Options{AllowSSHAgent: true})
	if err != nil || p.Err() != nil {
		t.Fatalf("%v %v", err, p.Err())
	}
	b := p.Services[0].Build
	if b.Labels["org.example.team"] != "web" || !slices.Equal(b.Tags, []string{"a:extra", "registry.example/a:v1"}) || !b.SSH {
		t.Errorf("build %+v", b)
	}
	for _, bad := range []string{
		"labels: {dev.container-compose.project: x}",
		"labels: {\"-k\": x}",
		"tags: [\"--evil\"]",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    build:\n      context: .\n      " + bad + "\n", "Dockerfile": "FROM alpine\n"})
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    build:\n      context: .\n      ssh: [\"mykey=/tmp/key\"]\n", "Dockerfile": "FROM alpine\n"})
	if p, err := load(t, Options{AllowSSHAgent: true}); err != nil || p.Err() == nil {
		t.Errorf("ssh with a key path: %v %v", err, p.Err())
	}
}

func TestBuildPlatform(t *testing.T) {
	for _, tc := range []struct{ service, build, wantBuild, wantService string }{
		{"", "", "", ""},
		{"linux/amd64", "", "linux/amd64", "linux/amd64"},
		{"", "linux/amd64", "linux/amd64", "linux/amd64"},
		{"linux/amd64", "linux/amd64", "linux/amd64", "linux/amd64"},
	} {
		c := "services:\n  a:\n    build:\n      context: .\n"
		if tc.build != "" {
			c += "      platforms: [" + tc.build + "]\n"
		}
		if tc.service != "" {
			c += "    platform: " + tc.service + "\n"
		}
		writeProject(t, "p", map[string]string{"compose.yaml": c, "Dockerfile": "FROM alpine\n"})
		p, err := load(t, Options{})
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if p.Err() != nil {
			t.Fatalf("%+v: %v", tc, p.Err())
		}
		s := p.Services[0]
		if s.Build.Platform != tc.wantBuild || s.Process.Platform != tc.wantService {
			t.Errorf("%+v: build %q, service %q", tc, s.Build.Platform, s.Process.Platform)
		}
	}
	writeProject(t, "p", map[string]string{"compose.yaml": "services:\n  a:\n    platform: linux/arm64\n    build:\n      context: .\n      platforms: [linux/amd64]\n", "Dockerfile": "FROM alpine\n"})
	// compose-go refuses it too (the service platform must be in build.platforms).
	if p, err := load(t, Options{}); err == nil && p.Err() == nil {
		t.Error("different platforms were accepted")
	}
}

// Review finding: the same MAC on one network, also between services that up does not start together.
func TestDuplicateMACAllServices(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `services:
  a: {image: alpine, mac_address: "02:42:ac:11:00:02"}
  b:
    image: alpine
    networks: {default: {mac_address: "02:42:AC:11:00:02"}}
`})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Err() == nil {
		t.Error("the same MAC on the default network gave no error")
	}
	writeProject(t, "p", map[string]string{"compose.yaml": `services:
  a: {image: alpine, mac_address: "02:42:ac:11:00:02", networks: [x]}
  b: {image: alpine, mac_address: "02:42:ac:11:00:02", networks: [y]}
networks: {x: {}, y: {}}
`})
	if p, err := load(t, Options{}); err != nil || p.Err() != nil {
		t.Errorf("the same MAC on two networks: %v %v", err, p.Err())
	}
}

// Review: the limits, dns_search alone in dns mode, and ssh default with a path.
func TestNewSettingLimits(t *testing.T) {
	for name, c := range map[string]string{
		"dns-limit":  "services: {a: {image: alpine, dns: [1.1.1.1,1.1.1.2,1.1.1.3,1.1.1.4,1.1.1.5,1.1.1.6,1.1.1.7,1.1.1.8,1.1.1.9]}}\n",
		"tags-limit": "services: {a: {build: {context: ., tags: [a:1,a:2,a:3,a:4,a:5,a:6,a:7,a:8,a:9,a:10,a:11,a:12,a:13,a:14,a:15,a:16,a:17]}}}\n",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": c, "Dockerfile": "FROM alpine\n"})
		if _, err := load(t, Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, c := range map[string]string{
		"dns_search-in-dns-mode": "services: {a: {image: alpine, dns_search: [x.example]}}\nx-container-compose: {discovery: dns}\n",
		"dns_opt-in-dns-mode":    "services: {a: {image: alpine, dns_opt: [rotate]}}\nx-container-compose: {discovery: dns}\n",
		"ssh-default-path":       "services: {a: {build: {context: ., ssh: [\"default=/tmp/agent.sock\"]}}}\n",
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": c, "Dockerfile": "FROM alpine\n"})
		if p, err := load(t, Options{AllowSSHAgent: true}); err == nil && p.Err() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// An arm64 build does not set the platform of the service (its config hash stays).
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {build: {context: ., platforms: [linux/arm64]}}}\n", "Dockerfile": "FROM alpine\n"})
	if p, err := load(t, Options{}); err != nil || p.Services[0].Process.Platform != "" {
		t.Errorf("arm64 build set the platform: %v %+v", err, p)
	}
}

func TestPullPolicy(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a: {image: alpine, pull_policy: always}
  b: {image: alpine, pull_policy: never}
  c: {build: ., pull_policy: build}
  d: {build: ., pull_policy: always}
  e: {image: alpine, pull_policy: daily}
  f: {image: alpine, pull_policy: if_not_present}
  g: {image: alpine}
`, "Dockerfile": "FROM alpine\n"})
	p, err := load(t, Options{})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	for name, want := range map[string]string{"a": PullAlways, "b": PullNever, "c": PullBuild, "d": PullBuild, "e": "", "f": "", "g": ""} {
		if s, _ := p.Service(name); s.PullPolicy != want {
			t.Errorf("%s: %q, want %q", name, s.PullPolicy, want)
		}
	}
	got := map[string]Severity{}
	for _, f := range p.Findings {
		got[f.Service+"/"+f.Field] = f.Severity
	}
	if len(got) != 2 || got["d/pull_policy"] != Warning || got["e/pull_policy"] != Warning {
		t.Errorf("findings %v, want warnings for d and e", got)
	}

	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {image: alpine, pull_policy: build}}\n"})
	if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), "build needs a build section") {
		t.Errorf("pull_policy build without build: %v", err)
	}
}

func TestBuildSecrets(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a:
    build:
      context: .
      secrets: [npm, {source: cert, target: tls, mode: 0400}]
secrets:
  npm: {environment: NPM_TOKEN}
  cert: {file: ./cert.pem}
`, "Dockerfile": "FROM alpine\n", "cert.pem": "x"})
	p, err := load(t, Options{Environ: []string{"NPM_TOKEN=t"}})
	if err != nil || p.Err() != nil {
		t.Fatal(err, p.Err())
	}
	a, _ := p.Service("a")
	if want := []BuildSecret{{ID: "npm", Key: "npm"}, {ID: "tls", Key: "cert"}}; !reflect.DeepEqual(a.Build.Secrets, want) {
		t.Errorf("got %+v", a.Build.Secrets)
	}
	if len(p.Findings) != 1 || p.Findings[0].Field != "build.secrets" || p.Findings[0].Severity != Warning {
		t.Errorf("findings %+v, want one warning for mode", p.Findings)
	}
}

func TestBuildSecretsRejects(t *testing.T) {
	for name, c := range map[string]struct{ file, want string }{
		"bad id":    {"services: {a: {build: {context: ., secrets: [{source: s, target: '../x'}]}}}\nsecrets: {s: {file: ./s}}\n", "invalid build secret ID"},
		"two times": {"services: {a: {build: {context: ., secrets: [s, {source: t, target: s}]}}}\nsecrets: {s: {file: ./s}, t: {file: ./s}}\n", "occurs two times"},
	} {
		writeProject(t, "p", map[string]string{"compose.yaml": c.file, "Dockerfile": "FROM alpine\n", "s": "x"})
		if _, err := load(t, Options{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A comma in the path of a file secret: the runtime would split the value there.
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {build: {context: ., secrets: [s]}}}\nsecrets: {s: {file: './a,b'}}\n", "Dockerfile": "FROM alpine\n", "a,b": "x"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Err() == nil || !strings.Contains(p.Err().Error(), "contains ','") {
		t.Errorf("comma: %v", p.Err())
	}
}

// An unset variable of a build secret gives one finding, not a second wrong one.
func TestBuildSecretUnsetVariable(t *testing.T) {
	writeProject(t, "p", map[string]string{"compose.yaml": `
services:
  a: {build: {context: ., secrets: [npm]}}
secrets:
  npm: {environment: NPM_TOKEN}
`, "Dockerfile": "FROM alpine\n"})
	p, err := load(t, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for _, f := range p.Findings {
		msgs = append(msgs, f.Field+": "+f.Message)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0], "NPM_TOKEN") {
		t.Errorf("findings %q, want only the unset variable", msgs)
	}
}

// A file secret that is a symlink to a file outside the project is refused (SECURITY.md T8).
func TestBuildSecretSymlinkOutside(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "id_rsa")
	os.WriteFile(outside, []byte("key"), 0o600)
	writeProject(t, "p", map[string]string{"compose.yaml": "services: {a: {build: {context: ., secrets: [k]}}}\nsecrets: {k: {file: ./link}}\n", "Dockerfile": "FROM alpine\n"})
	wd, _ := os.Getwd()
	if err := os.Symlink(outside, filepath.Join(wd, "link")); err != nil {
		t.Fatal(err)
	}
	p, err := load(t, Options{})
	if err == nil && p.Err() == nil {
		t.Error("a symlink to a file outside the project was accepted")
	}
}
