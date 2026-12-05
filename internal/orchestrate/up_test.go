package orchestrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
	"github.com/danieldonoghue/container-compose/internal/state"
)

func dep(s, cond string) project.Dependency {
	return project.Dependency{Service: s, Condition: cond, Required: true}
}

// shop: app needs db (started) and migrate (completed); migrate needs db.
func shop() *project.Project {
	return &project.Project{Name: "shop", Services: []project.Service{
		{Name: "app", Image: "alpine", DependsOn: []project.Dependency{
			dep("db", project.ConditionStarted), dep("migrate", project.ConditionCompleted)}},
		{Name: "db", Image: "postgres:17"},
		{Name: "migrate", Image: "alpine", DependsOn: []project.Dependency{dep("db", project.ConditionStarted)}},
		{Name: "other", Image: "alpine"},
	}}
}

func indexOf(calls []string, call string) int { return slices.Index(calls, call) }

func TestUpDependencySequence(t *testing.T) {
	rt := fake.New()
	o, out := newOrch(rt)
	if err := o.Up(context.Background(), shop(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()
	dbStart := indexOf(calls, "start shop-db-1")
	migrate := indexOf(calls, "start --attach shop-migrate-1")
	appCreate := indexOf(calls, "create shop-app-1")
	if dbStart < 0 || migrate < dbStart || appCreate < migrate {
		t.Errorf("wrong sequence: %q", calls)
	}
	if indexOf(calls, "start shop-migrate-1") >= 0 {
		t.Error("a one-shot service was started detached")
	}
	if !strings.Contains(out.String(), "shop-migrate-1  Completed") {
		t.Errorf("output %q", out.String())
	}
}

func TestUpOneShotFailure(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetExit("shop-migrate-1", 3, "applying 0001\nerror: \x1b[31mno table\n")
	o, _ := newOrch(rt)
	err := o.Up(ctx, shop(), UpOptions{})
	if err == nil || !strings.Contains(err.Error(), `service "migrate": exited with code 3`) || !strings.Contains(err.Error(), "no table") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), `service "app"`) {
		t.Errorf("a skipped service is shown as a cause: %v", err)
	}
	if indexOf(rt.Calls(), "create shop-app-1") >= 0 {
		t.Error("app was created after its dependency failed")
	}
	// Rollback: nothing of this up stays.
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("left %v", cs)
	}
	if nets, _ := rt.ListNetworks(ctx); len(nets) != 1 {
		t.Errorf("left %v", nets)
	}
}

func TestUpOneShotRunsAgain(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, shop(), UpOptions{})
	before := len(rt.Calls())
	if err := o.Up(ctx, shop(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	got := mutating(rt.Calls()[before:])
	if !slices.Equal(got, []string{"start --attach shop-migrate-1"}) {
		t.Errorf("second up: %q", got)
	}
}

func TestUpOneShotTimeout(t *testing.T) {
	rt := &slowRuntime{Runtime: fake.New(), delay: time.Second}
	o, _ := newOrch(rt)
	err := o.Up(context.Background(), shop(), UpOptions{WaitTimeout: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "did not complete in 50ms") {
		t.Errorf("got %v", err)
	}
}

// slowRuntime blocks RunAttached until its context ends or the delay passes.
type slowRuntime struct {
	*fake.Runtime
	delay time.Duration
}

func (s *slowRuntime) RunAttached(ctx context.Context, id string, out io.Writer) (int, error) {
	select {
	case <-ctx.Done():
		return -1, ctx.Err()
	case <-time.After(s.delay):
	}
	return s.Runtime.RunAttached(ctx, id, out)
}

func TestUpParallelLimit(t *testing.T) {
	var services []project.Service
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		services = append(services, project.Service{Name: n, Image: "alpine"})
	}
	p := &project.Project{Name: "par", Services: services}
	for _, limit := range []int{1, 3} {
		rt := &countingRuntime{Runtime: fake.New()}
		o, _ := newOrch(rt)
		if err := o.Up(context.Background(), p, UpOptions{Parallel: limit}); err != nil {
			t.Fatal(err)
		}
		if max := rt.max.Load(); max > int32(limit) || max < 1 {
			t.Errorf("limit %d: %d services did work at the same time", limit, max)
		}
	}
}

// countingRuntime counts the Create calls in progress.
type countingRuntime struct {
	*fake.Runtime
	now, max atomic.Int32
}

func (c *countingRuntime) Create(ctx context.Context, spec runtime.ContainerSpec) (string, error) {
	n := c.now.Add(1)
	defer c.now.Add(-1)
	for {
		m := c.max.Load()
		if n <= m || c.max.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(10 * time.Millisecond)
	return c.Runtime.Create(ctx, spec)
}

// A failure stops new work, but work in progress completes, and the rollback removes it too.
func TestUpFailureStopsNewWork(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.FailOn("start", "shop-db-1", errors.New("boom"))
	o, _ := newOrch(rt)
	err := o.Up(ctx, shop(), UpOptions{Parallel: 1})
	if err == nil || !strings.Contains(err.Error(), `service "db": boom`) {
		t.Fatalf("got %v", err)
	}
	for _, c := range []string{"create shop-migrate-1", "create shop-app-1"} {
		if indexOf(rt.Calls(), c) >= 0 {
			t.Errorf("%s ran after the failure", c)
		}
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("left %v", cs)
	}
}

func TestUpCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rt := &cancelRuntime{Runtime: fake.New(), cancel: cancel}
	o, _ := newOrch(rt)
	err := o.Up(ctx, shop(), UpOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if cs, _ := rt.ListContainers(context.Background(), true); len(cs) != 0 {
		t.Errorf("the rollback did not run after Ctrl-C: %v", cs)
	}
}

// cancelRuntime cancels the context (as Ctrl-C does) at the first start.
type cancelRuntime struct {
	*fake.Runtime
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelRuntime) Start(ctx context.Context, id string) error {
	c.once.Do(c.cancel)
	return ctx.Err()
}

func TestUpChecksConflictsBeforeChanges(t *testing.T) {
	rt := fake.New()
	rt.AddContainer(runtime.ContainerSpec{Name: "shop-other-1", Image: "alpine"}, false)
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), shop(), UpOptions{}); err == nil {
		t.Fatal("no error")
	}
	if got := mutating(rt.Calls()); len(got) != 0 {
		t.Errorf("changes before the conflict check: %q", got)
	}
}

func TestUpRunningOneShot(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, shop(), UpOptions{})
	_ = rt.Start(ctx, "shop-migrate-1")
	if err := o.Up(ctx, shop(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "cannot wait") {
		t.Errorf("got %v", err)
	}
}

// dirEnv writes env files to a test directory and counts the files that stay.
type dirEnv struct{ dir string }

func (d dirEnv) WriteEnvFile(data []byte) (string, func() error, error) {
	f, err := os.CreateTemp(d.dir, "env-")
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return "", nil, err
	}
	return f.Name(), func() error { return os.Remove(f.Name()) }, nil
}

func TestUpEnvironment(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	envDir := t.TempDir()
	o.Env = dirEnv{envDir}
	p := &project.Project{Name: "env", Services: []project.Service{{
		Name: "a", Image: "alpine", Environment: map[string]string{"SECRET": "s3cr3t value=x", "B": ""},
	}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := rt.Env("env-a-1"); got["SECRET"] != "s3cr3t value=x" || got["B"] != "" || len(got) != 2 {
		t.Errorf("container environment %v", got)
	}
	args, _ := runtime.CreateArgs(rt.Spec("env-a-1"))
	for _, a := range args {
		if strings.Contains(a, "s3cr3t") {
			t.Errorf("a secret value is in argv: %q", args)
		}
	}
	if entries, _ := os.ReadDir(envDir); len(entries) != 0 {
		t.Errorf("env files stay after up: %v", entries)
	}
	// A changed value makes the container again.
	before := len(rt.Calls())
	p.Services[0].Environment["SECRET"] = "new"
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rt.Calls()[before:], "create env-a-1") {
		t.Error("a changed environment value did not make the container again")
	}
	// Without a writer, up refuses before a change.
	o.Env = nil
	if err := o.Up(ctx, p, UpOptions{}); err == nil {
		t.Error("up without an env writer accepted environment values")
	}
}

func volProject() *project.Project {
	return &project.Project{Name: "vp",
		Volumes: []project.Volume{{Key: "data", Name: "vp_data"}, {Key: "named", Name: "my-named"}, {Key: "ext", Name: "shared", External: true}},
		Services: []project.Service{{Name: "db", Image: "postgres:17", Mounts: []project.Mount{
			{Type: project.MountVolume, Source: "vp_data", Target: "/data"},
			{Type: project.MountVolume, Source: "my-named", Target: "/named"},
			{Type: project.MountVolume, Source: "shared", Target: "/shared", ReadOnly: true},
			{Type: project.MountTmpfs, Target: "/tmp"},
		}}},
	}
}

func volumeNames(t *testing.T, rt *fake.Runtime) []string {
	t.Helper()
	vs, _ := rt.ListVolumes(context.Background())
	var names []string
	for _, v := range vs {
		names = append(names, v.Name)
	}
	return names
}

func TestUpVolumes(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(ctx, volProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), `external volume "shared" does not exist`) {
		t.Fatalf("got %v", err)
	}
	if got := mutating(rt.Calls()); len(got) != 0 {
		t.Errorf("changes before the check: %q", got)
	}
	rt.AddVolume(runtime.Volume{Name: "shared", Labels: map[string]string{}})
	if err := o.Up(ctx, volProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := volumeNames(t, rt); !slices.Equal(got, []string{"my-named", "shared", "vp_data"}) {
		t.Errorf("volumes %q", got)
	}
	args, _ := runtime.CreateArgs(rt.Spec("vp-db-1"))
	if j := strings.Join(args, " "); !strings.Contains(j, "--volume vp_data:/data") || !strings.Contains(j, "--volume shared:/shared:ro") || !strings.Contains(j, "--tmpfs /tmp") {
		t.Errorf("argv %q", j)
	}
	// A second up uses the volumes again.
	before := len(rt.Calls())
	if err := o.Up(ctx, volProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range rt.Calls()[before:] {
		if strings.HasPrefix(c, "volume create") {
			t.Errorf("second up: %s", c)
		}
	}
	// down without -v keeps the volumes; down -v removes only the volumes of the project.
	if err := o.Down(ctx, "vp", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := volumeNames(t, rt); len(got) != 3 {
		t.Errorf("down without -v removed volumes: %q", got)
	}
	if err := o.Down(ctx, "vp", DownOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if got := volumeNames(t, rt); !slices.Equal(got, []string{"shared"}) {
		t.Errorf("after down -v: %q", got)
	}
}

func TestUpForeignVolume(t *testing.T) {
	rt := fake.New()
	rt.AddVolume(runtime.Volume{Name: "shared", Labels: map[string]string{}})
	rt.AddVolume(runtime.Volume{Name: "vp_data", Labels: map[string]string{}})
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), volProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("got %v", err)
	}
	// down -v never deletes a volume without our labels.
	if err := o.Down(context.Background(), "vp", DownOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if got := volumeNames(t, rt); len(got) != 2 {
		t.Errorf("down -v deleted a foreign volume: %q", got)
	}
}

func TestRollbackKeepsVolumes(t *testing.T) {
	rt := fake.New()
	rt.AddVolume(runtime.Volume{Name: "shared", Labels: map[string]string{}})
	rt.FailOn("start", "vp-db-1", errors.New("boom"))
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), volProject(), UpOptions{}); err == nil {
		t.Fatal("no error")
	}
	if got := volumeNames(t, rt); len(got) != 3 {
		t.Errorf("the rollback deleted volumes: %q", got)
	}
}

func netProject() *project.Project {
	return &project.Project{Name: "np",
		Networks: []project.Network{{Key: "back", Name: "np_back", Internal: true}, {Key: "front", Name: "my-front"},
			{Key: "shared", Name: "dev-shared", External: true}},
		Services: []project.Service{
			{Name: "api", Image: "alpine", Networks: []string{"my-front", "np_back"}},
			{Name: "db", Image: "alpine", Networks: []string{"np_back"}},
			{Name: "tool", Image: "alpine", Networks: []string{"dev-shared"}},
		}}
}

func networkNames(rt *fake.Runtime) []string {
	ns, _ := rt.ListNetworks(context.Background())
	var out []string
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}

func TestUpNetworks(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(ctx, netProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "external network") {
		t.Fatalf("got %v", err)
	}
	rt.AddNetwork(runtime.Network{ID: "dev-shared", Labels: map[string]string{}})
	if err := o.Up(ctx, netProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := networkNames(rt); !slices.Equal(got, []string{"default", "dev-shared", "my-front", "np_back"}) {
		t.Errorf("networks %q", got)
	}
	if !slices.Contains(rt.Calls(), "network create np_back") {
		t.Error("np_back was not made")
	}
	args, _ := runtime.CreateArgs(rt.Spec("np-api-1"))
	if j := strings.Join(args, " "); !strings.Contains(j, "--network my-front --network np_back") {
		t.Errorf("argv %q", j)
	}
	if err := o.Down(ctx, "np", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := networkNames(rt); !slices.Equal(got, []string{"default", "dev-shared"}) {
		t.Errorf("after down: %q", got)
	}
}

func TestUpNetworkRollbackAndForeign(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.AddNetwork(runtime.Network{ID: "dev-shared", Labels: map[string]string{}})
	rt.FailOn("start", "np-db-1", errors.New("boom"))
	o, _ := newOrch(rt)
	if err := o.Up(ctx, netProject(), UpOptions{}); err == nil {
		t.Fatal("no error")
	}
	if got := networkNames(rt); !slices.Equal(got, []string{"default", "dev-shared"}) {
		t.Errorf("after rollback: %q", got)
	}
	rt.AddNetwork(runtime.Network{ID: "np_back", Labels: map[string]string{LabelProject: "np", LabelNetwork: "other"}})
	if err := o.Up(ctx, netProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("got %v", err)
	}
}

func healthProject(hc *project.HealthCheck) *project.Project {
	return &project.Project{Name: "hp", Services: []project.Service{
		{Name: "app", Image: "alpine", DependsOn: []project.Dependency{dep("db", project.ConditionHealthy)}},
		{Name: "db", Image: "postgres:17", Health: hc},
		{Name: "log", Image: "alpine", DependsOn: []project.Dependency{dep("db", project.ConditionStarted)}},
	}}
}

func fastCheck() *project.HealthCheck {
	return &project.HealthCheck{Test: []string{"pg_isready"}, Interval: 5 * time.Millisecond, Timeout: time.Second,
		Retries: 3, StartInterval: time.Millisecond}
}

func TestUpHealthy(t *testing.T) {
	rt := fake.New()
	rt.SetExecResults("hp-db-1", 1, 1) // two failures, then healthy
	o, out := newOrch(rt)
	if err := o.Up(context.Background(), healthProject(fastCheck()), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()
	var execs int
	for _, c := range calls {
		if c == "exec hp-db-1" {
			execs++
		}
	}
	if execs != 3 {
		t.Errorf("%d checks, want 3", execs)
	}
	lastExec := slices.Index(calls, "exec hp-db-1") + execs - 1
	if appCreate := indexOf(calls, "create hp-app-1"); appCreate < lastExec {
		t.Errorf("app started before db was healthy: %q", calls)
	}
	if !strings.Contains(out.String(), "hp-db-1  Healthy") {
		t.Errorf("output %q", out.String())
	}
}

func TestUpUnhealthy(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetExecResults("hp-db-1", 1, 1, 1, 1)
	o, _ := newOrch(rt)
	err := o.Up(ctx, healthProject(fastCheck()), UpOptions{})
	if err == nil || !strings.Contains(err.Error(), `service "db": unhealthy after 3 failed checks`) || !strings.Contains(err.Error(), "check gave 1") {
		t.Fatalf("got %v", err)
	}
	if indexOf(rt.Calls(), "create hp-app-1") >= 0 {
		t.Error("app was made after db failed its checks")
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("rollback left %v", cs)
	}
}

func TestUpStartPeriodDoesNotCount(t *testing.T) {
	rt := fake.New()
	rt.SetExecResults("hp-db-1", 1, 1, 1, 1, 1, 1)
	hc := fastCheck()
	hc.StartPeriod = time.Hour // all failures are in the start period
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), healthProject(hc), UpOptions{}); err != nil {
		t.Fatalf("failures in the start period counted: %v", err)
	}
}

func TestUpHealthTimeout(t *testing.T) {
	rt := fake.New()
	hc := fastCheck()
	hc.Interval = time.Hour
	o, _ := newOrch(rt)
	err := o.Up(context.Background(), healthProject(hc), UpOptions{WaitTimeout: 30 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "did not become healthy in 30ms") {
		t.Errorf("got %v", err)
	}
}

// A service_started dependent does not wait for the checks.
func TestStartedDependentDoesNotWaitForHealth(t *testing.T) {
	rt := fake.New()
	rt.SetExecResults("hp-db-1", 1, 1)
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), healthProject(fastCheck()), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()
	if logStart, firstExec := indexOf(calls, "start hp-log-1"), indexOf(calls, "exec hp-db-1"); logStart < 0 || logStart > indexOf(calls, "create hp-app-1") || firstExec < 0 {
		t.Errorf("sequence %q", calls)
	}
}

// dirHosts is a HostsWriter in a test directory.
type dirHosts struct{ dir string }

func (d dirHosts) WriteHostsFile(content []byte) (string, string, error) {
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	path := filepath.Join(d.dir, "hosts-"+hash)
	return path, hash, os.WriteFile(path, content, 0o644)
}

func (d dirHosts) RemoveHostsFiles(keep map[string]bool) error {
	entries, _ := os.ReadDir(d.dir)
	for _, e := range entries {
		if h, ok := strings.CutPrefix(e.Name(), "hosts-"); ok && !keep[h] {
			os.Remove(filepath.Join(d.dir, e.Name()))
		}
	}
	return nil
}

func hostsProject() *project.Project {
	return &project.Project{Name: "hn", Services: []project.Service{
		{Name: "app", Image: "alpine", DependsOn: []project.Dependency{dep("api", project.ConditionStarted)},
			ExtraHosts: []project.HostEntry{{IP: netip.MustParseAddr("10.9.9.9"), Hosts: []string{"ext.local"}}}},
		{Name: "api", Image: "alpine", DependsOn: []project.Dependency{dep("db", project.ConditionStarted)},
			Aliases: map[string][]string{"hn_default": {"backend"}}},
		{Name: "db", Image: "alpine"},
		{Name: "other", Image: "alpine"},
	}}
}

func hostsOf(t *testing.T, rt *fake.Runtime, id string) string {
	t.Helper()
	for _, m := range rt.Spec(id).Mounts {
		if m.Target == "/etc/hosts" {
			if !m.ReadOnly {
				t.Error("the hosts file is not read-only")
			}
			b, err := os.ReadFile(m.Source)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatalf("%s has no hosts file", id)
	return ""
}

func ipOf(t *testing.T, rt *fake.Runtime, id string) string {
	t.Helper()
	c, err := rt.Inspect(context.Background(), id)
	if err != nil || len(c.Networks) == 0 {
		t.Fatalf("%s: %v %+v", id, err, c)
	}
	return c.Networks[0].IPv4.Addr().String()
}

func TestHostsFiles(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	dir := t.TempDir()
	o.Hosts = dirHosts{dir}
	if err := o.Up(ctx, hostsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	app := hostsOf(t, rt, "hn-app-1")
	want := "127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n127.0.1.1\thn-app-1 app\n" +
		ipOf(t, rt, "hn-api-1") + "\tapi hn-api-1 backend\n" +
		ipOf(t, rt, "hn-db-1") + "\tdb hn-db-1\n" +
		"10.9.9.9\text.local\n" +
		gatewayOf(t, rt, "hn_default") + "\thost.docker.internal host.containers.internal\n"
	if app != want {
		t.Errorf("app hosts:\n%s\nwant:\n%s", app, want)
	}
	if other := hostsOf(t, rt, "hn-other-1"); strings.Contains(other, "db") {
		t.Errorf("a service without depends_on resolves db:\n%s", other)
	}

	// A second up changes nothing.
	before := len(rt.Calls())
	if err := o.Up(ctx, hostsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("second up: %q", got)
	}

	// db gets a new address at a restart, so api and app are stale. other is not.
	_ = rt.Stop(ctx, "hn-db-1", 0)
	_ = rt.Start(ctx, "hn-db-1")
	out.Reset()
	before = len(rt.Calls())
	if err := o.Up(ctx, hostsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()[before:]
	for _, id := range []string{"hn-api-1", "hn-app-1"} {
		if !slices.Contains(calls, "create "+id) {
			t.Errorf("%s was not made again: %q", id, calls)
		}
	}
	if slices.Contains(calls, "create hn-other-1") || slices.Contains(calls, "create hn-db-1") {
		t.Errorf("a container that is not stale was made again: %q", calls)
	}
	if !strings.Contains(out.String(), "hn-app-1  Removed (name resolution changed)") {
		t.Errorf("output %q", out.String())
	}
	if got := hostsOf(t, rt, "hn-app-1"); !strings.Contains(got, ipOf(t, rt, "hn-db-1")+"\tdb") {
		t.Errorf("app has the old address of db:\n%s", got)
	}
	// Old files are removed; the files in use stay.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Errorf("%d hosts files, want 4 (one for each container)", len(entries))
	}
	if err := o.Down(ctx, "hn", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("down left %d hosts files", len(entries))
	}
}

func TestHealthCheckFromImage(t *testing.T) {
	p := healthProject(nil) // no check in the file
	rt := fake.New()
	o, out := newOrch(rt)
	if err := o.Up(context.Background(), p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "neither the Compose file nor the image") {
		t.Fatalf("without ImageHealth: %v", err)
	}
	var asked []string
	o.ImageHealth = func(ctx context.Context, image, _ string) (*project.HealthCheck, error) {
		asked = append(asked, image)
		return fastCheck(), nil
	}
	rt.SetExecResults("hp-db-1", 1)
	if err := o.Up(context.Background(), p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"postgres:17"}) || !strings.Contains(out.String(), "hp-db-1  Health check from the image") {
		t.Errorf("asked %q, output %q", asked, out.String())
	}
	o.ImageHealth = func(context.Context, string, string) (*project.HealthCheck, error) { return nil, nil }
	if err := o.Up(context.Background(), healthProject(nil), UpOptions{}); err == nil {
		t.Error("an image without a check was accepted")
	}
}

func TestLogs(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	rt.SetLogs("web-app-1", "one\ntwo\nthree")
	rt.SetLogs("web-db-1", "ready\n")
	var out strings.Builder
	if err := o.Logs(ctx, "web", LogsOptions{}, &out); err != nil {
		t.Fatal(err)
	}
	want := "app | one\napp | two\napp | three\ndb  | ready\n"
	if out.String() != want {
		t.Errorf("got:\n%q\nwant:\n%q", out.String(), want)
	}
	out.Reset()
	_ = o.Logs(ctx, "web", LogsOptions{Services: []string{"app"}, Tail: 1}, &out)
	if out.String() != "app | three\n" {
		t.Errorf("tail: %q", out.String())
	}
	out.Reset()
	_ = o.Logs(ctx, "web", LogsOptions{Services: []string{"db"}, Color: true}, &out)
	if !strings.HasPrefix(out.String(), "\x1b[") || !strings.HasSuffix(out.String(), "ready\n") {
		t.Errorf("color: %q", out.String())
	}
	// -f runs until the context ends.
	fctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	var fout syncBuilder
	if err := o.Logs(fctx, "web", LogsOptions{Follow: true}, &fout); err != nil {
		t.Errorf("follow: %v", err)
	}
	if !strings.Contains(fout.String(), "db  | ready") || !strings.Contains(fout.String(), "app | three") {
		t.Errorf("follow output %q", fout.String())
	}
	if err := o.Logs(ctx, "nothere", LogsOptions{}, &out); err == nil {
		t.Error("no error for a project without containers")
	}
}

type syncBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuilder) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuilder) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestPrefixWriterLongLine(t *testing.T) {
	var out strings.Builder
	var mu sync.Mutex
	w := &prefixWriter{out: &out, mu: &mu, prefix: []byte("p | ")}
	w.Write([]byte(strings.Repeat("x", maxLine+10)))
	w.Write([]byte("\nnext"))
	w.Flush()
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || lines[2] != "p | next" || len(lines[0]) != len("p | ")+maxLine {
		t.Errorf("got %d lines: %q", len(lines), lines[len(lines)-1])
	}
}

func TestPull(t *testing.T) {
	rt := fake.New()
	rt.SetImage("alpine:3.20", "sha256:"+strings.Repeat("a", 64), nil, true)
	rt.SetImage("postgres:17", "sha256:"+strings.Repeat("b", 64), nil, true)
	o, _ := newOrch(rt)
	p := testProject()
	p.Services = append(p.Services, project.Service{Name: "worker", Image: "alpine:3.20"})
	if err := o.Pull(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	var pulls []string
	for _, c := range rt.Calls() {
		if strings.HasPrefix(c, "image pull") {
			pulls = append(pulls, c)
		}
	}
	if !slices.Equal(pulls, []string{"image pull alpine:3.20", "image pull postgres:17"}) {
		t.Errorf("pulls %q", pulls)
	}
	if err := o.Pull(context.Background(), p, []string{"nothere"}); err == nil {
		t.Error("accepted an unknown service")
	}
}

func TestStopAndDownSequence(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	if err := o.Up(ctx, shop(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	order := []string{"app", "migrate", "other", "db"} // dependents first
	before := len(rt.Calls())
	out.Reset()
	if err := o.Stop(ctx, "shop", nil, order, time.Second); err != nil {
		t.Fatal(err)
	}
	// The stops run at the same time, so only the set of calls is fixed. The messages keep the order.
	// migrate is a completed one-shot service, so it does not run.
	got := sorted(mutating(rt.Calls()[before:]))
	if want := []string{"stop shop-app-1", "stop shop-db-1", "stop shop-other-1"}; !slices.Equal(got, want) {
		t.Errorf("stops %q, want %q", got, want)
	}
	var msgs []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		msgs = append(msgs, strings.Fields(l)[1])
	}
	if want := []string{"shop-app-1", "shop-other-1", "shop-db-1"}; !slices.Equal(msgs, want) {
		t.Errorf("stop messages %q, want %q", msgs, want)
	}
	before = len(rt.Calls())
	if err := o.Down(ctx, "shop", DownOptions{Order: order}); err != nil {
		t.Fatal(err)
	}
	var deletes []string
	for _, c := range rt.Calls()[before:] {
		if strings.HasPrefix(c, "delete ") {
			deletes = append(deletes, c)
		}
	}
	if want := []string{"delete shop-app-1", "delete shop-migrate-1", "delete shop-other-1", "delete shop-db-1"}; !slices.Equal(deletes, want) {
		t.Errorf("down sequence %q, want %q", deletes, want)
	}
}

func TestStartOnlyExisting(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	if err := o.Up(ctx, testProject(), UpOptions{OnlyExisting: true}); err == nil || !strings.Contains(err.Error(), "use up") {
		t.Fatalf("start without containers: %v", err)
	}
	if err := o.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	_ = o.Stop(ctx, "web", nil, nil, time.Second)
	p := testProject()
	p.Services[0].Command = []string{"changed"}
	out.Reset()
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{OnlyExisting: true}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()[before:]
	if slices.Contains(calls, "create web-app-1") || !slices.Contains(calls, "start web-app-1") {
		t.Errorf("start applied the changed configuration: %q", calls)
	}
	if !strings.Contains(out.String(), "run up to apply it") {
		t.Errorf("output %q", out.String())
	}
}

// After a restart of a dependency, start makes the stale dependent again (DESIGN.md §8).
func TestStartMakesStaleDependentsAgain(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	o.Hosts = dirHosts{t.TempDir()}
	if err := o.Up(ctx, hostsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	order := []string{"app", "other", "api", "db"}
	if err := o.Stop(ctx, "hn", nil, order, time.Second); err != nil {
		t.Fatal(err)
	}
	before := len(rt.Calls())
	if err := o.Up(ctx, hostsProject(), UpOptions{OnlyExisting: true}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()[before:]
	if !slices.Contains(calls, "create hn-app-1") || !slices.Contains(calls, "create hn-api-1") {
		t.Errorf("stale dependents were not made again: %q", calls)
	}
	if got := hostsOf(t, rt, "hn-app-1"); !strings.Contains(got, ipOf(t, rt, "hn-db-1")+"\tdb") {
		t.Errorf("app has an old address of db:\n%s", got)
	}
}

// restart db must also make the running dependents of db again, and not start a stopped one.
func TestStartServiceMakesRunningDependentsAgain(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	o.Hosts = dirHosts{t.TempDir()}
	if err := o.Up(ctx, hostsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	_ = rt.Stop(ctx, "hn-app-1", 0) // a stopped dependent stays stopped
	if err := o.Stop(ctx, "hn", []string{"db"}, nil, time.Second); err != nil {
		t.Fatal(err)
	}
	before := len(rt.Calls())
	if err := o.Up(ctx, hostsProject(), UpOptions{Services: []string{"db"}, OnlyExisting: true}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()[before:]
	if !slices.Contains(calls, "create hn-api-1") {
		t.Errorf("the running dependent api was not made again: %q", calls)
	}
	if slices.Contains(calls, "start hn-app-1") || slices.Contains(calls, "create hn-app-1") {
		t.Errorf("the stopped dependent app was started: %q", calls)
	}
}

func buildProject() *project.Project {
	b := &project.Build{Context: "/src/b/api", Dockerfile: "/src/b/api/Dockerfile", Args: map[string]string{"V": "1"}}
	return &project.Project{Name: "bp", Services: []project.Service{
		{Name: "api", Image: "bp-api", Build: b},
		{Name: "db", Image: "postgres:17"},
	}}
}

func countCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestUpBuilds(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	if err := o.Up(ctx, buildProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if countCalls(rt.Calls(), "build bp-api") != 1 || !strings.Contains(out.String(), "api | built bp-api") {
		t.Errorf("calls %q\noutput %q", rt.Calls(), out.String())
	}
	// The image exists: no build, no new container.
	before := len(rt.Calls())
	if err := o.Up(ctx, buildProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("second up: %q", got)
	}
	// --build makes a new image, so the container is made again.
	before = len(rt.Calls())
	if err := o.Up(ctx, buildProject(), UpOptions{Build: true}); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()[before:]
	if countCalls(calls, "build bp-api") != 1 || !slices.Contains(calls, "create bp-api-1") || slices.Contains(calls, "create bp-db-1") {
		t.Errorf("up --build: %q", calls)
	}
}

func TestBuildCommandAndPull(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("postgres:17", "sha256:"+strings.Repeat("c", 64), nil, true)
	o, _ := newOrch(rt)
	if err := o.Build(ctx, buildProject(), nil, true, false); err != nil {
		t.Fatal(err)
	}
	if err := o.Pull(ctx, buildProject(), nil); err != nil {
		t.Fatal(err)
	}
	calls := rt.Calls()
	if countCalls(calls, "build ") != 1 || slices.Contains(calls, "image pull bp-api") || !slices.Contains(calls, "image pull postgres:17") {
		t.Errorf("calls %q", calls)
	}
	if err := o.Build(ctx, buildProject(), []string{"nothere"}, false, false); err == nil {
		t.Error("accepted an unknown service")
	}
}

func TestStartNeedsBuiltImage(t *testing.T) {
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), buildProject(), UpOptions{OnlyExisting: true}); err == nil || !strings.Contains(err.Error(), "use up or build") {
		t.Errorf("got %v", err)
	}
}

func TestFailureShowsLastLogLines(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetExecResults("hp-db-1", 1, 1, 1, 1)
	rt.SetLogs("hp-db-1", "starting\nFATAL: password authentication failed\n")
	o, _ := newOrch(rt)
	err := o.Up(ctx, healthProject(fastCheck()), UpOptions{})
	if err == nil || !strings.Contains(err.Error(), "last log lines") || !strings.Contains(err.Error(), "FATAL: password authentication failed") {
		t.Errorf("got %v", err)
	}
	// The logs were read before the rollback deleted the container.
	calls := rt.Calls()
	if il, id := slices.Index(calls, "logs hp-db-1"), slices.Index(calls, "delete hp-db-1"); il < 0 || id < il {
		t.Errorf("sequence %q", calls)
	}
}

func gatewayOf(t *testing.T, rt *fake.Runtime, network string) string {
	t.Helper()
	ns, _ := rt.ListNetworks(context.Background())
	for _, n := range ns {
		if n.ID == network {
			return n.Gateway.String()
		}
	}
	t.Fatalf("no network %s", network)
	return ""
}

func TestHostname(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	o.Hosts = dirHosts{t.TempDir()}
	p := &project.Project{Name: "hn2", Services: []project.Service{{Name: "web", Image: "alpine", Hostname: "frontend.local"}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	c, err := rt.Inspect(ctx, "frontend.hn2-web-1")
	if err != nil || c.Labels[LabelContainerName] != "frontend.hn2-web-1" {
		t.Fatalf("got %+v, %v", c, err)
	}
	if h := hostsOf(t, rt, "frontend.hn2-web-1"); !strings.Contains(h, "127.0.1.1\tfrontend.hn2-web-1 web frontend.local\n") {
		t.Errorf("hosts:\n%s", h)
	}
	// A changed hostname gives a new name; the old container goes first.
	p.Services[0].Hostname = "other"
	out.Reset()
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	cs, _ := rt.ListContainers(ctx, true)
	if len(cs) != 1 || cs[0].ID != "other.hn2-web-1" || !strings.Contains(out.String(), "frontend.hn2-web-1  Removed (name changed)") {
		t.Errorf("containers %+v, output %q", cs, out.String())
	}
	if rows, _ := o.PS(ctx, "hn2", nil, true, nil); len(rows) != 1 {
		t.Errorf("ps %+v", rows)
	}
	if err := o.Down(ctx, "hn2", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("down left %+v", cs)
	}
}

func TestStopSettings(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := &project.Project{Name: "ss", Services: []project.Service{
		{Name: "db", Image: "postgres:17", StopSignal: "SIGINT", StopTimeout: 90 * time.Second},
		{Name: "web", Image: "alpine"},
	}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := o.Down(ctx, "ss", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := rt.Signals(); !slices.Equal(got, []string{"ss-db-1 SIGINT 1m30s"}) {
		t.Errorf("signals %q", got)
	}
	_ = o.Up(ctx, p, UpOptions{})
	if err := o.Stop(ctx, "ss", []string{"db"}, nil, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := rt.Signals(); got[len(got)-1] != "ss-db-1 SIGINT 5s" {
		t.Errorf("stop -t did not replace the time limit: %q", got)
	}
}

type dirSecrets struct{ dir string }

func (d dirSecrets) WriteSecretFile(content []byte) (string, error) {
	sum := sha256.Sum256(append([]byte("test-key"), content...))
	p := filepath.Join(d.dir, "secret-"+hex.EncodeToString(sum[:8]))
	return p, os.WriteFile(p, content, 0o644)
}

func (d dirSecrets) RemoveSecretFiles(inUse []string) error {
	m, _ := filepath.Glob(filepath.Join(d.dir, "secret-*"))
	for _, f := range m {
		if !slices.Contains(inUse, f) {
			os.Remove(f)
		}
	}
	return nil
}

func TestSecretMounts(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	dir := t.TempDir()
	o.Secrets = dirSecrets{dir}
	p := &project.Project{Name: "sec",
		Files: []project.FileSource{{Kind: "secret", Key: "pw", Inline: true, Content: "hunter2"}, {Kind: "config", Key: "c", File: "/src/sec/app.conf"}},
		Services: []project.Service{{Name: "a", Image: "alpine", Files: []project.FileMount{
			{Kind: "secret", Key: "pw", Target: "/run/secrets/pw"}, {Kind: "config", Key: "c", Target: "/etc/app.conf"}}}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	var mounts []string
	for _, m := range rt.Spec("sec-a-1").Mounts {
		mounts = append(mounts, fmt.Sprintf("%s->%s ro=%v", filepath.Base(m.Source), m.Target, m.ReadOnly))
	}
	if len(mounts) != 2 || !strings.HasSuffix(mounts[1], "app.conf->/etc/app.conf ro=true") || !strings.HasPrefix(mounts[0], "secret-") {
		t.Errorf("mounts %q", mounts)
	}
	args, _ := runtime.CreateArgs(rt.Spec("sec-a-1"))
	if strings.Contains(strings.Join(args, " "), "hunter2") {
		t.Error("a secret value is in argv")
	}
	// A second up changes nothing: the file name is the same for the same value.
	before := len(rt.Calls())
	_ = o.Up(ctx, p, UpOptions{})
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("second up: %q", got)
	}
	// A new value makes the container again. Then no container mounts the old file, so up removes it.
	old := rt.Spec("sec-a-1").Mounts[0].Source
	p.Files[0].Content = "hunter3"
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "secret-*")); len(m) != 1 || m[0] == old || m[0] != rt.Spec("sec-a-1").Mounts[0].Source {
		t.Errorf("after a new value: %v (old %s)", m, old)
	}
	_ = o.Down(ctx, "sec", DownOptions{})
	if m, _ := filepath.Glob(filepath.Join(dir, "secret-*")); len(m) != 0 {
		t.Errorf("down left %v", m)
	}
}

func TestExternalSecretFromKeychain(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	dir := t.TempDir()
	o.Secrets = dirSecrets{dir}
	var asked []string
	o.Keychain = func(_ context.Context, name string) (string, error) {
		asked = append(asked, name)
		if name == "missing" {
			return "", errors.New("it is not in the keychain")
		}
		return "kc-value", nil
	}
	p := &project.Project{Name: "kc",
		Files:    []project.FileSource{{Kind: "secret", Key: "db", External: "shared_db"}},
		Services: []project.Service{{Name: "a", Image: "alpine", Files: []project.FileMount{{Kind: "secret", Key: "db", Target: "/run/secrets/db"}}}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	m := rt.Spec("kc-a-1").Mounts[0]
	if b, _ := os.ReadFile(m.Source); string(b) != "kc-value" || !slices.Equal(asked, []string{"shared_db"}) {
		t.Errorf("mount %+v content %q asked %q", m, b, asked)
	}
	p.Files[0].External = "missing"
	if err := o.Up(ctx, p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "not in the keychain") {
		t.Errorf("got %v", err)
	}
}

func TestPSShowsStaleHosts(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	o.Hosts = dirHosts{t.TempDir()}
	p := hostsProject()
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	stale := func() map[string]bool {
		rows, err := o.PS(ctx, "hn", nil, true, p)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, r := range rows {
			m[r.Service] = r.HostsStale
		}
		return m
	}
	if s := stale(); s["api"] || s["app"] || s["db"] {
		t.Errorf("stale after up: %v", s)
	}
	before := len(rt.Calls())
	// The runtime gives a container a new address at each start (APPLE_CONTAINER.md §4).
	rt.Stop(ctx, "hn-db-1", time.Second)
	rt.Start(ctx, "hn-db-1")
	if s := stale(); !s["api"] || s["db"] {
		t.Errorf("after a new address of db: %v", s)
	}
	for _, c := range rt.Calls()[before+2:] {
		if !strings.HasPrefix(c, "list") && !strings.HasPrefix(c, "inspect") && !strings.HasPrefix(c, "network list") {
			t.Errorf("ps changed something: %q", c)
		}
	}
}

// An external volume or network that the tool made for another project needs --allow-shared-resources
// (second review, finding 6). One without our labels stays permitted.
func TestUpExternalOfAnotherProject(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.AddVolume(runtime.Volume{Name: "shared", Labels: map[string]string{LabelProject: "victim", LabelVolume: "data", LabelProjectID: "bbbb"}})
	o, _ := newOrch(rt)
	o.ProjectID = "aaaa"
	if err := o.Up(ctx, volProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "allow-shared-resources") {
		t.Fatalf("got %v", err)
	}
	if got := mutating(rt.Calls()); len(got) != 0 {
		t.Errorf("changes before the refusal: %q", got)
	}
	o.AllowShared = true
	if err := o.Up(ctx, volProject(), UpOptions{}); err != nil {
		t.Errorf("--allow-shared-resources: %v", err)
	}

	nrt := fake.New()
	nrt.AddNetwork(runtime.Network{ID: "victim_default", Labels: map[string]string{LabelProject: "victim", LabelNetwork: "default"}})
	no, _ := newOrch(nrt)
	p := &project.Project{Name: "np", Networks: []project.Network{{Key: "ext", Name: "victim_default", External: true}},
		Services: []project.Service{{Name: "a", Image: "alpine", Networks: []string{"victim_default"}}}}
	if err := no.Up(ctx, p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "allow-shared-resources") {
		t.Errorf("network: got %v", err)
	}
}

func TestPullPolicyAlways(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("alpine:3.20", "sha256:"+strings.Repeat("1", 64), nil, true)
	p := &project.Project{Name: "pp", Services: []project.Service{
		{Name: "a", Image: "alpine:3.20", PullPolicy: project.PullAlways},
		{Name: "b", Image: "alpine:3.20", PullPolicy: project.PullAlways},
	}}
	o, _ := newOrch(rt)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(rt.Calls(), "image pull alpine:3.20"); n != 1 {
		t.Errorf("%d pulls, want 1 for two services with the same image", n)
	}
	// The same digest: a pull, but no new container.
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); !slices.Equal(got, []string{"image pull alpine:3.20"}) {
		t.Errorf("second up: %q", got)
	}
	// A new digest replaces the containers.
	rt.SetImage("alpine:3.20", "sha256:"+strings.Repeat("2", 64), nil, true)
	before = len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if calls := rt.Calls()[before:]; !slices.Contains(calls, "create pp-a-1") || !slices.Contains(calls, "create pp-b-1") {
		t.Errorf("up after a new image: %q", calls)
	}
	// start uses the existing containers and never pulls. Its hash agrees with the hash of up.
	before = len(rt.Calls())
	o2, out := newOrch(rt)
	if err := o2.Up(ctx, p, UpOptions{OnlyExisting: true}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(rt.Calls()[before:], "image pull"); n != 0 {
		t.Errorf("start pulled %d times", n)
	}
	if strings.Contains(out.String(), "Configuration changed") {
		t.Errorf("start after up:\n%s", out.String())
	}
}

func TestPullPolicyNever(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	p := &project.Project{Name: "pn", Services: []project.Service{{Name: "a", Image: "local:1", PullPolicy: project.PullNever}}}
	o, _ := newOrch(rt)
	err := o.Up(ctx, p, UpOptions{})
	if err == nil || !strings.Contains(err.Error(), "is not on this Mac, and pull_policy is never") {
		t.Fatalf("got %v", err)
	}
	if got := mutating(rt.Calls()); len(got) != 0 {
		t.Errorf("calls after the error: %q", got)
	}
	rt.SetImage("local:1", "sha256:"+strings.Repeat("3", 64), nil, false)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(rt.Calls(), "image pull"); n != 0 {
		t.Errorf("%d pulls with never", n)
	}
	// never applies only to pulls, as in Docker Compose: a build service builds a missing image.
	bp := buildProject()
	bp.Services[0].PullPolicy = project.PullNever
	if err := o.Up(ctx, bp, UpOptions{}); err != nil || countCalls(rt.Calls(), "build bp-api") != 1 {
		t.Errorf("never with build: %v, calls %q", err, rt.Calls())
	}
	// The pull command skips a service with never.
	before := len(rt.Calls())
	if err := o.Pull(ctx, p, nil); err != nil || countCalls(rt.Calls()[before:], "image pull") != 0 {
		t.Errorf("pull with never: %v, calls %q", err, rt.Calls()[before:])
	}
}

func TestPullPolicyBuild(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	bp := buildProject()
	bp.Services[0].PullPolicy = project.PullBuild
	o, _ := newOrch(rt)
	for range 2 {
		if err := o.Up(ctx, bp, UpOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := countCalls(rt.Calls(), "build bp-api"); n != 2 {
		t.Errorf("%d builds, want one at each up", n)
	}
	if err := o.Up(ctx, bp, UpOptions{OnlyExisting: true}); err != nil || countCalls(rt.Calls(), "build bp-api") != 2 {
		t.Errorf("start built the image: %v", err)
	}
}

// sharedBuildProject has a worker that uses the image that api builds.
func sharedBuildProject(policy string) *project.Project {
	p := buildProject()
	p.Services = append(p.Services, project.Service{Name: "worker", Image: "bp-api", PullPolicy: policy})
	return p
}

// An image that a service of the project builds is local: never does not check it before the build.
func TestPullPolicyNeverBuiltImage(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := sharedBuildProject(project.PullNever)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(rt.Calls(), "build bp-api"); n != 1 {
		t.Errorf("%d builds, want 1", n)
	}
	// up of the worker alone does not build, so the check applies, with advice that operates.
	rt.DeleteImage("bp-api")
	err := o.Up(ctx, p, UpOptions{Services: []string{"worker"}})
	if err == nil || !strings.Contains(err.Error(), "container image pull bp-api") {
		t.Errorf("up worker without its image: %v", err)
	}
}

// always does not pull an image that a service of the project builds. The digest of the build goes
// into the hash of the service, so a new build replaces its container.
func TestPullPolicyAlwaysBuiltImage(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	rt.SetImage("postgres:17", "sha256:"+strings.Repeat("4", 64), nil, true)
	p := sharedBuildProject(project.PullAlways)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := countCalls(rt.Calls(), "image pull bp-api"); n != 0 {
		t.Errorf("%d pulls of a built image", n)
	}
	if !strings.Contains(out.String(), `Not pulled (service "api" builds it)`) {
		t.Errorf("output:\n%s", out.String())
	}
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{Build: true}); err != nil {
		t.Fatal(err)
	}
	if calls := rt.Calls()[before:]; !slices.Contains(calls, "create bp-worker-1") {
		t.Errorf("up --build did not replace the worker: %q", calls)
	}
	// The pull command also skips the image, one time.
	o2, out2 := newOrch(rt)
	before = len(rt.Calls())
	if err := o2.Pull(ctx, p, nil); err != nil || countCalls(rt.Calls()[before:], "image pull bp-api") != 0 {
		t.Errorf("pull: %v, calls %q", err, rt.Calls()[before:])
	}
	if n := strings.Count(out2.String(), "Skipped"); n != 1 {
		t.Errorf("%d skip messages, want 1:\n%s", n, out2.String())
	}
}

// start after the image of an always service is gone: no false "Configuration changed".
func TestPullPolicyAlwaysStartImageGone(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("alpine:3.20", "sha256:"+strings.Repeat("1", 64), nil, true)
	p := &project.Project{Name: "pg", Services: []project.Service{{Name: "a", Image: "alpine:3.20", PullPolicy: project.PullAlways}}}
	o, _ := newOrch(rt)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	rt.DeleteImage("alpine:3.20")
	o2, out := newOrch(rt)
	if err := o2.Up(ctx, p, UpOptions{OnlyExisting: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Configuration changed") {
		t.Errorf("start:\n%s", out.String())
	}
}

// start does not check the image of a never service: the container exists.
func TestPullPolicyNeverStart(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("local:1", "sha256:"+strings.Repeat("3", 64), nil, false)
	p := &project.Project{Name: "ps", Services: []project.Service{{Name: "a", Image: "local:1", PullPolicy: project.PullNever}}}
	o, _ := newOrch(rt)
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	rt.DeleteImage("local:1")
	if err := o.Up(ctx, p, UpOptions{OnlyExisting: true}); err != nil {
		t.Errorf("start: %v", err)
	}
}

// secretRT reads the build secret files while the build runs, as the runtime does.
type secretRT struct {
	*fake.Runtime
	got   map[string]string // ID -> value
	modes map[string]os.FileMode
	names map[string]string
	argv  []string
	// cancel makes Build return as a stopped build does after Ctrl-C.
	cancel bool
}

func (r *secretRT) Build(ctx context.Context, spec runtime.BuildSpec, out io.Writer) error {
	r.got, r.modes, r.names = map[string]string{}, map[string]os.FileMode{}, map[string]string{}
	r.argv, _ = runtime.BuildArgs(spec)
	for _, s := range spec.Secrets {
		b, err := os.ReadFile(s.Src)
		if err != nil {
			return err
		}
		fi, _ := os.Stat(s.Src)
		r.got[s.ID], r.modes[s.ID], r.names[s.ID] = string(b), fi.Mode().Perm(), s.Src
	}
	if r.cancel {
		return context.Canceled
	}
	return r.Runtime.Build(ctx, spec, out)
}

func buildSecretProject(projectFile string) *project.Project {
	p := buildProject()
	p.Files = []project.FileSource{
		{Kind: "secret", Key: "npm", Inline: true, Content: "npm-token-value"},
		{Kind: "secret", Key: "cert", File: projectFile},
		{Kind: "secret", Key: "kc", External: "kc-name"},
	}
	p.Services[0].Build.Secrets = []project.BuildSecret{{ID: "npm", Key: "npm"}, {ID: "tls", Key: "cert"}, {ID: "kc", Key: "kc"}}
	return p
}

func TestBuildSecrets(t *testing.T) {
	ctx := context.Background()
	envDir := t.TempDir()
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(certFile, []byte("file-value"), 0o600)
	rt := &secretRT{Runtime: fake.New()}
	o, out := newOrch(rt)
	o.Env = dirEnv{envDir}
	o.Keychain = func(_ context.Context, name string) (string, error) { return "keychain-value", nil }
	if err := o.Build(ctx, buildSecretProject(certFile), nil, false, false); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"npm": "npm-token-value", "tls": "file-value", "kc": "keychain-value"}; !maps.Equal(rt.got, want) {
		t.Errorf("the build got %v, want %v", rt.got, want)
	}
	if rt.modes["npm"] != 0o600 || rt.modes["kc"] != 0o600 {
		t.Errorf("modes %v, want 0600 for the written files", rt.modes)
	}
	joined := strings.Join(rt.argv, " ")
	for _, v := range []string{"npm-token-value", "keychain-value", "file-value"} {
		if strings.Contains(joined, v) || strings.Contains(out.String(), v) {
			t.Errorf("the value %q is in argv or in the output: %q", v, joined)
		}
	}
	if !strings.Contains(joined, "--secret=id=tls,src="+certFile) {
		t.Errorf("a file secret must go as its own path: %q", joined)
	}
	if left, _ := os.ReadDir(envDir); len(left) != 0 {
		t.Errorf("%d secret files stay after the build", len(left))
	}
}

// No written secret file stays after a failed build or a keychain error.
func TestBuildSecretsRemovedAfterFailure(t *testing.T) {
	ctx := context.Background()
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(certFile, []byte("file-value"), 0o600)
	for name, setup := range map[string]func(*secretRT, *Orchestrator){
		"build fails": func(rt *secretRT, _ *Orchestrator) { rt.FailOn("build", "bp-api", errors.New("build failed")) },
		"keychain fails": func(_ *secretRT, o *Orchestrator) {
			o.Keychain = func(context.Context, string) (string, error) { return "", errors.New("no item") }
		},
		"ctrl-c": func(rt *secretRT, _ *Orchestrator) { rt.cancel = true },
	} {
		envDir := t.TempDir()
		rt := &secretRT{Runtime: fake.New()}
		o, _ := newOrch(rt)
		o.Env = dirEnv{envDir}
		o.Keychain = func(context.Context, string) (string, error) { return "keychain-value", nil }
		setup(rt, o)
		if err := o.Up(ctx, buildSecretProject(certFile), UpOptions{}); err == nil {
			t.Errorf("%s: no error", name)
		}
		if left, _ := os.ReadDir(envDir); len(left) != 0 {
			t.Errorf("%s: %d secret files stay", name, len(left))
		}
	}
}

// The real state directory: a random env- name, mode 0600, and nothing stays.
func TestBuildSecretsWithStateDir(t *testing.T) {
	sr, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	d, err := sr.Project("/src/b", "bp")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	certFile := filepath.Join(t.TempDir(), "cert.pem")
	os.WriteFile(certFile, []byte("file-value"), 0o600)
	rt := &secretRT{Runtime: fake.New()}
	o, _ := newOrch(rt)
	o.Env = d
	o.Keychain = func(context.Context, string) (string, error) { return "keychain-value", nil }
	if err := o.Build(context.Background(), buildSecretProject(certFile), nil, false, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"npm", "kc"} {
		if !strings.HasPrefix(filepath.Base(rt.names[id]), "env-") || rt.modes[id] != 0o600 || rt.got[id] == "" {
			t.Errorf("%s: name %q, mode %v", id, rt.names[id], rt.modes[id])
		}
	}
	entries, err := os.ReadDir(filepath.Dir(rt.names["npm"]))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "env-") {
			t.Errorf("%s stays", e.Name())
		}
	}
}
