package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/plugin"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
)

func TestUsageName(t *testing.T) {
	cases := map[string]string{
		"/usr/local/libexec/container-plugins/compose/bin/compose": "container compose",
		"compose":                               "container compose",
		"/Users/x/.local/bin/container-compose": "container-compose",
		"container-compose":                     "container-compose",
	}
	for in, want := range cases {
		if got := UsageName(in); got != want {
			t.Errorf("UsageName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommandsRegistered(t *testing.T) {
	root := NewRoot("container-compose", &bytes.Buffer{}, &bytes.Buffer{})
	for _, name := range []string{"up", "down", "start", "stop", "restart", "ps", "logs", "exec", "build", "pull", "config", "version", "plugin"} {
		if c, _, err := root.Find([]string{name}); err != nil || c.Name() != name {
			t.Errorf("command %q not registered", name)
		}
	}
}

// The debug log shows argv with secret values hidden.
func TestDebugLog(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "container")
	// A stand-in for the container CLI is not possible here (only internal/runtime starts processes),
	// so this test uses the adapter with a binary that does not exist: the call fails, and the log
	// still has the argv.
	var errOut bytes.Buffer
	deps := Deps{
		NewRuntime: func(string) (runtime.Runtime, error) { return runtime.NewApple(bin) },
		Getenv:     func(string) string { return "" },
		Environ:    func() []string { return nil },
		StateDir:   filepath.Join(t.TempDir(), "state"),
	}
	root := newRoot("container-compose", &bytes.Buffer{}, &errOut, deps)
	root.SetArgs([]string{"--debug", "-p", "dbg", "exec", "-T", "-e", "TOKEN=hunter2", "svc", "true"})
	_ = root.ExecuteContext(context.Background())
	if !strings.Contains(errOut.String(), "level=DEBUG") || !strings.Contains(errOut.String(), "list") {
		t.Errorf("no debug line: %q", errOut.String())
	}
	if strings.Contains(errOut.String(), "hunter2") {
		t.Errorf("the debug log shows a secret: %q", errOut.String())
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	root := NewRoot("compose", &out, &bytes.Buffer{})
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "container-compose ") {
		t.Errorf("unexpected output %q", out.String())
	}
}

// The plugin commands without root tell the exact sudo command. version tells when the registered
// plugin is a different binary.
func TestPluginCommands(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "container-compose")
	if err := os.WriteFile(exe, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	pl := plugin.Installer{
		Libexec:    filepath.Join(dir, "libexec"),
		Geteuid:    func() int { return 501 },
		Executable: func() (string, error) { return exe, nil },
	}
	for _, sub := range []string{"install", "uninstall"} {
		root := newRoot("container-compose", &bytes.Buffer{}, &bytes.Buffer{}, Deps{Plugin: pl})
		root.SetArgs([]string{"plugin", sub})
		err := root.Execute()
		if want := "Do: sudo " + exe + " plugin " + sub; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("plugin %s: %v, want %q", sub, err, want)
		}
	}

	version := func() string {
		var errOut bytes.Buffer
		root := newRoot("container-compose", &bytes.Buffer{}, &errOut, Deps{Plugin: pl})
		root.SetArgs([]string{"version"})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		return errOut.String()
	}
	if got := version(); got != "" {
		t.Errorf("a note without a registered plugin: %q", got)
	}
	bin := filepath.Join(pl.PluginDir(), "bin", "compose")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := version(); !strings.Contains(got, "different binary") || !strings.Contains(got, "plugin install") {
		t.Errorf("no note for an old plugin: %q", got)
	}
	if err := os.WriteFile(bin, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := version(); got != "" {
		t.Errorf("a note for the same binary: %q", got)
	}
}

// testDeps changes the working directory to wd, because compose-go reads it.
func testDeps(t *testing.T, rt runtime.Runtime, wd string, env map[string]string) Deps {
	t.Helper()
	t.Chdir(wd)
	return Deps{
		NewRuntime: func(bin string) (runtime.Runtime, error) {
			if bin != "" && bin != "/opt/container" {
				t.Errorf("unexpected binary %q", bin)
			}
			return rt, nil
		},
		Getenv: func(k string) string { return env[k] },
		Environ: func() []string {
			var kv []string
			for k, v := range env {
				kv = append(kv, k+"="+v)
			}
			return kv
		},
		StateDir: filepath.Join(t.TempDir(), "state"),
		// A test must not reach os.Exit, the default of the load watchdog.
		OnLoadLimit: func(msg string) { t.Errorf("load watchdog: %s", msg) },
	}
}

func run(t *testing.T, deps Deps, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	root := newRoot("container-compose", &out, &errOut, deps)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

func TestUpPsDown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {a: {image: alpine, command: [sleep, infinity], configs: [c]}}\nconfigs: {c: {content: hi}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, map[string]string{BinEnv: "/opt/container"})
	secretFiles := func() []string {
		m, _ := filepath.Glob(filepath.Join(deps.StateDir, "projects", "*", "secret-*"))
		return m
	}

	if _, stderr, err := run(t, deps, "up", "-d"); err != nil || !strings.Contains(stderr, "demo-a-1  Started") {
		t.Fatalf("up: %v %q", err, stderr)
	}
	out, _, err := run(t, deps, "ps")
	if err != nil || !strings.Contains(out, "demo-a-1") || !strings.Contains(out, "running") {
		t.Fatalf("ps: %v %q", err, out)
	}
	out, _, err = run(t, deps, "ps", "--format", "json")
	var rows []map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 {
		t.Fatalf("ps json: %v %q", err, out)
	}
	if len(secretFiles()) != 1 {
		t.Fatalf("secret files %v", secretFiles())
	}
	// down needs no file when -p gives the name. The project-id label gives the state directory.
	t.Chdir(t.TempDir())
	if _, stderr, err := run(t, deps, "-p", "demo", "down"); err != nil || !strings.Contains(stderr, "demo_default  Removed") {
		t.Fatalf("down: %v %q", err, stderr)
	}
	if cs, _ := rt.ListContainers(context.Background(), true); len(cs) != 0 {
		t.Errorf("left %v", cs)
	}
	if f := secretFiles(); len(f) != 0 {
		t.Errorf("down -p left %v", f)
	}
}

func TestExitCodes(t *testing.T) {
	deps := testDeps(t, fake.New(), t.TempDir(), nil)
	for _, args := range [][]string{
		{"up"},                     // not implemented without -d
		{"up", "-d"},               // no Compose file
		{"-p", "Bad/Name", "ps"},   // validation
		{"ps", "--format", "yaml"}, // usage
		{"ps", "--nothere"},        // unknown flag
		{"config"},                 // no Compose file
	} {
		_, _, err := run(t, deps, args...)
		if code := ExitCode(err); code != 2 {
			t.Errorf("%q: exit code %d (%v), want 2", args, code, err)
		}
	}
	if ExitCode(errors.New("runtime failed")) != 1 || ExitCode(nil) != 0 {
		t.Error("wrong exit code for a runtime error or nil")
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(
		"name: demo\nservices: {a: {image: alpine, restart: always}, b: {image: alpine, privileged: true}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	out, _, err := run(t, deps, "config")
	if ExitCode(err) != 2 {
		t.Errorf("config with an error finding: exit code %d (%v)", ExitCode(err), err)
	}
	var got struct {
		Name     string `json:"name"`
		Findings []struct {
			Severity string `json:"severity"`
			Field    string `json:"field"`
		} `json:"findings"`
	}
	if json.Unmarshal([]byte(out), &got) != nil || got.Name != "demo" || len(got.Findings) != 2 {
		t.Errorf("config output %s", out)
	}
	if _, _, err := run(t, deps, "up", "-d"); ExitCode(err) != 2 || !strings.Contains(err.Error(), "privileged") {
		t.Errorf("up with an error finding: %v", err)
	}
	if len(rt.Calls()) != 0 {
		t.Errorf("runtime calls before the findings stopped up: %q", rt.Calls())
	}
}

func TestEnvironmentEndToEnd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(
		"name: envp\nservices: {a: {image: alpine, env_file: a.env, environment: {B: two}}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.env"), []byte("A=one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	out, _, err := run(t, deps, "config")
	if err != nil || strings.Contains(out, "one") || !strings.Contains(out, `"A": "***"`) {
		t.Errorf("config shows a value: %v\n%s", err, out)
	}
	if out, _, _ := run(t, deps, "config", "--show-secrets"); !strings.Contains(out, `"A": "one"`) {
		t.Errorf("--show-secrets: %s", out)
	}
	if _, _, err := run(t, deps, "up", "-d"); err != nil {
		t.Fatal(err)
	}
	if env := rt.Env("envp-a-1"); env["A"] != "one" || env["B"] != "two" {
		t.Errorf("container environment %v", env)
	}
	entries, _ := filepath.Glob(filepath.Join(deps.StateDir, "projects", "*", "env-*"))
	if len(entries) != 0 {
		t.Errorf("env files stay in the state directory: %v", entries)
	}
}

func TestUpDryRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(`name: shop
services:
  app: {image: alpine, depends_on: {migrate: {condition: service_completed_successfully}}}
  migrate: {image: alpine, container_name: shop-migrations}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	out, _, err := run(t, deps, "up", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	want := "1. migrate (container shop-migrations): create and run to completion (attached)\n" +
		"2. app (container shop-app-1): create and start, after migrate completed successfully\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	if len(rt.Calls()) != 0 {
		t.Errorf("--dry-run called the runtime: %q", rt.Calls())
	}
	for _, args := range [][]string{{"up", "-d", "--parallel", "0"}, {"up", "-d", "--wait-timeout", "2h"}} {
		if _, _, err := run(t, deps, args...); ExitCode(err) != 2 {
			t.Errorf("%q: %v", args, err)
		}
	}
}

func TestPluginHelpName(t *testing.T) {
	var out bytes.Buffer
	root := NewRoot("/usr/local/libexec/container-plugins/compose/bin/compose", &out, &bytes.Buffer{})
	root.SetArgs([]string{"up", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "container compose up [SERVICE...]") {
		t.Errorf("help does not show the plugin name:\n%s", out.String())
	}
}

func TestEscape(t *testing.T) {
	in := "container \"a\" exists\x1b[2J\r\nnext"
	if got, want := Escape(in), "container \"a\" exists\\x1b[2J\\r\nnext"; got != want {
		t.Errorf("Escape = %q, want %q", got, want)
	}
}

func TestSafe(t *testing.T) {
	if safe("ok-1") != "ok-1" || safe("a\x1b[31mb") != `"a\x1b[31mb"` {
		t.Error("safe does not quote control characters")
	}
}

// Each command must build its flag set and show its help. A clash of short options panics here.
func TestEachCommandHelp(t *testing.T) {
	root := NewRoot("container-compose", &bytes.Buffer{}, &bytes.Buffer{})
	for _, c := range root.Commands() {
		var out bytes.Buffer
		r := NewRoot("container-compose", &out, &out)
		r.SetArgs([]string{c.Name(), "--help"})
		if err := r.Execute(); err != nil {
			t.Errorf("%s --help: %v", c.Name(), err)
		}
	}
}

func TestGlobalOptionsBeforeCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other.yaml"), []byte("name: g\nservices: {a: {image: alpine}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, t.TempDir(), nil)
	if _, _, err := run(t, deps, "-f", filepath.Join(dir, "other.yaml"), "up", "-d"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := newRoot("container-compose", &out, &out, deps)
	root.SetArgs([]string{"-p", "g", "logs", "-f", "-n", "1"})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := root.ExecuteContext(ctx); err != nil {
		t.Errorf("logs -f: %v", err)
	}
}

func TestExec(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("name: ex\nservices: {db: {image: alpine}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	if _, _, err := run(t, deps, "up", "-d"); err != nil {
		t.Fatal(err)
	}
	// Options after the service belong to the command.
	rt.SetExecResults("ex-db-1", 3)
	_, _, err := run(t, deps, "exec", "-T", "db", "psql", "-U", "x")
	if ExitCode(err) != 3 || !IsCommandExit(err) {
		t.Errorf("exit code %d (%v), want 3", ExitCode(err), err)
	}
	// stdin goes to the command.
	var out bytes.Buffer
	root := newRoot("container-compose", &out, &bytes.Buffer{}, deps)
	root.SetIn(strings.NewReader("from-stdin"))
	root.SetArgs([]string{"exec", "-T", "-e", "A=secret", "-e", "B", "db", "cat"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "from-stdin") {
		t.Errorf("stdin did not reach the command: %q", out.String())
	}
	entries, _ := filepath.Glob(filepath.Join(deps.StateDir, "projects", "*", "env-*"))
	if len(entries) != 0 {
		t.Errorf("env files stay: %v", entries)
	}
	for _, args := range [][]string{{"exec", "db"}, {"exec", "nothere", "sh"}, {"exec", "-e", "A B=1", "db", "sh"}} {
		if _, _, err := run(t, deps, args...); err == nil {
			t.Errorf("%q: accepted", args)
		}
	}
}

// Without -d, up shows the logs and ends when no container runs.
func TestUpAttachedEndsWhenAllExit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("name: att\nservices: {a: {image: alpine}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	rt.SetLogs("att-a-1", "hello from a\n")
	deps := testDeps(t, rt, dir, nil)
	deps.Poll = 10 * time.Millisecond
	go func() {
		// The container exits after it ran. A fixed delay was a race on a slow CI runner: the stop
		// came before up made the container, and the container then ran until the test timed out.
		for range 1000 {
			if c, err := rt.Inspect(context.Background(), "att-a-1"); err == nil && c.State == runtime.StateRunning {
				time.Sleep(20 * time.Millisecond)
				rt.Stop(context.Background(), "att-a-1", 0)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	out, _, err := run(t, deps, "up")
	if err != nil || !strings.Contains(out, "a | hello from a") {
		t.Errorf("got %v, %q", err, out)
	}
}

// Ctrl-C during attached up stops the services.
func TestUpAttachedCtrlC(t *testing.T) {
	calls := attachedCtrlC(t, "name: att\nservices: {a: {image: alpine}, b: {image: alpine, depends_on: [a]}}\n")
	// The stops run at the same time, so their sequence is not fixed.
	if !slices.Contains(calls, "stop att-a-1") || !slices.Contains(calls, "stop att-b-1") {
		t.Errorf("Ctrl-C did not stop a and b: %q", calls)
	}
}

// After up of all services in dns mode, Ctrl-C also stops the DNS container (in the same group).
func TestUpAttachedCtrlCStopsDNS(t *testing.T) {
	calls := attachedCtrlC(t, "name: att\nservices: {a: {image: alpine}, b: {image: alpine, depends_on: [a]}}\nx-container-compose: {discovery: dns}\n")
	for _, want := range []string{"stop att-a-1", "stop att-b-1", "stop att-dns"} {
		if !slices.Contains(calls, want) {
			t.Errorf("Ctrl-C did not do %q: %q", want, calls)
		}
	}
}

// attachedCtrlC runs up attached, sends Ctrl-C when b runs, and gives the runtime calls.
func attachedCtrlC(t *testing.T, compose string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	deps.Poll = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// Ctrl-C when up follows the logs. A fixed delay could come during the load on a slow runner,
		// or during the wait of dns mode after a start.
		for range 2000 {
			if slices.Contains(rt.Calls(), "logs att-b-1") {
				time.Sleep(20 * time.Millisecond)
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	var out, errOut bytes.Buffer
	root := newRoot("container-compose", &out, &errOut, deps)
	root.SetArgs([]string{"up"})
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Stopping the services") {
		t.Errorf("stderr %q", errOut.String())
	}
	return rt.Calls()
}

// The watchdog stops a load that uses too much memory or time (review of the port ranges, F2 to F4).
func TestLoadWatchdog(t *testing.T) {
	for name, deps := range map[string]Deps{
		"memory": {LoadMemory: 1, LoadTime: time.Hour},
		"time":   {LoadMemory: 1 << 40, LoadTime: time.Millisecond},
	} {
		got := make(chan string, 1)
		deps.OnLoadLimit = func(msg string) { got <- msg }
		e := &env{deps: deps}
		stop := e.guardLoad(context.Background())
		select {
		case msg := <-got:
			if !strings.Contains(msg, "the tool stops") {
				t.Errorf("%s: message %q", name, msg)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: the watchdog did not stop the load", name)
		}
		stop()
	}
	got := make(chan string, 1)
	e := &env{deps: Deps{OnLoadLimit: func(msg string) { got <- msg }}}
	stop := e.guardLoad(context.Background())
	time.Sleep(200 * time.Millisecond)
	stop()
	select {
	case msg := <-got:
		t.Errorf("the default limits stopped a normal load: %q", msg)
	default:
	}
}

// compose-go does not look at the context, so the watchdog stops a load at Ctrl-C (third review of
// the port ranges, F1).
func TestLoadWatchdogCtrlC(t *testing.T) {
	got := make(chan string, 1)
	e := &env{deps: Deps{OnLoadLimit: func(msg string) { got <- msg }}}
	ctx, cancel := context.WithCancel(context.Background())
	stop := e.guardLoad(ctx)
	defer stop()
	cancel()
	select {
	case msg := <-got:
		if !strings.Contains(msg, "stopped") {
			t.Errorf("message %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Error("Ctrl-C did not stop the load")
	}
}

// config never shows the value of a build secret, also not with --show-secrets: only its name.
func TestConfigBuildSecret(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0o644)
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(
		"name: bs\nservices: {a: {build: {context: ., secrets: [npm]}}}\nsecrets: {npm: {environment: NPM_TOKEN}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NPM_TOKEN", "env-value-x")
	deps := testDeps(t, fake.New(), dir, nil)
	for _, args := range [][]string{{"config"}, {"config", "--show-secrets"}} {
		out, _, err := run(t, deps, args...)
		if err != nil || strings.Contains(out, "env-value-x") || !strings.Contains(out, `"npm"`) {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
}
