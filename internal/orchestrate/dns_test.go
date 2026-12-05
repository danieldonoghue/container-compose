package orchestrate

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
	"github.com/danieldonoghue/container-compose/internal/state"
)

func dnsOrch(t *testing.T, rt runtime.Runtime) (*Orchestrator, string) {
	t.Helper()
	r, err := state.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	d, err := r.Project("/src/dp", "dp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	o, _ := newOrch(rt)
	o.Hosts, o.DNS, o.Secrets = d, d, d
	return o, filepath.Join(r.Path(), "projects", state.ProjectID("/src/dp", "dp"))
}

// dp: db on back, web on front and back, proxy on front.
func dnsProject() *project.Project {
	return &project.Project{Name: "dp", Discovery: project.DiscoveryDNS,
		Networks: []project.Network{{Key: "back", Name: "dp_back"}, {Key: "front", Name: "dp_front"}},
		Services: []project.Service{
			{Name: "db", Image: "postgres", Networks: []string{"dp_back"}, Aliases: map[string][]string{"dp_back": {"database"}}},
			{Name: "proxy", Image: "nginx", Networks: []string{"dp_front"}, DependsOn: []project.Dependency{{Service: "web", Condition: project.ConditionStarted}}},
			{Name: "web", Image: "app", Networks: []string{"dp_front", "dp_back"}, DependsOn: []project.Dependency{{Service: "db", Condition: project.ConditionStarted}}},
		}}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDNSMode(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, dir := dnsOrch(t, rt)
	p := dnsProject()
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	dns := rt.Spec("dp-dns")
	if dns.Image != DNSImage || !slices.Equal(dns.Networks, []string{"dp_back", "dp_front"}) || dns.Labels[LabelRole] != roleDNS {
		t.Fatalf("dns container %+v", dns)
	}
	if len(dns.Mounts) != 1 || dns.Mounts[0].Source != filepath.Join(dir, "dns") || !dns.Mounts[0].ReadOnly {
		t.Errorf("dns mounts %+v", dns.Mounts)
	}
	// The DNS container starts first.
	calls := mutating(rt.Calls())
	if i := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start") }); i < 0 || calls[i] != "start dp-dns" {
		t.Errorf("first start: %q", calls)
	}

	addr := func(id, net string) string {
		c, _ := rt.Inspect(ctx, id)
		for _, a := range c.Networks {
			if a.Network == net {
				return a.IPv4.Addr().String()
			}
		}
		t.Fatalf("%s has no address on %s", id, net)
		return ""
	}
	// web: its first network is front, so it reads the resolv file of front.
	web := rt.Spec("dp-web-1")
	i := slices.IndexFunc(web.Mounts, func(m runtime.Mount) bool { return m.Target == "/etc/resolv.conf" })
	if i < 0 || !web.Mounts[i].ReadOnly || readFile(t, web.Mounts[i].Source) != "nameserver "+addr("dp-dns", "dp_front")+"\n" {
		t.Fatalf("web resolv mount %+v", web.Mounts)
	}
	// The hosts file of a service has no other services.
	h := slices.IndexFunc(web.Mounts, func(m runtime.Mount) bool { return m.Target == "/etc/hosts" })
	if strings.Contains(readFile(t, web.Mounts[h].Source), "db") {
		t.Error("the hosts file of web has db")
	}
	// front: proxy and web (front addresses), then db from back, because web (first network front) is
	// also on back.
	front := readFile(t, filepath.Join(dir, "dns", "hosts-"+fileKey("dp_front")))
	want := addr("dp-proxy-1", "dp_front") + "\tproxy dp-proxy-1\n" + addr("dp-web-1", "dp_front") + "\tweb dp-web-1\n" +
		addr("dp-db-1", "dp_back") + "\tdb dp-db-1 database\n"
	if front != want {
		t.Errorf("front hosts:\n%s\nwant:\n%s", front, want)
	}
	back := readFile(t, filepath.Join(dir, "dns", "hosts-"+fileKey("dp_back")))
	if strings.Contains(back, "proxy") || !strings.Contains(back, addr("dp-web-1", "dp_back")+"\tweb") {
		t.Errorf("back hosts:\n%s", back)
	}
	core := readFile(t, filepath.Join(dir, "dns", dnsCorefile))
	if !strings.Contains(core, "incidr(client_ip(), '192.168.") || !strings.Contains(core, "/etc/ccdns/hosts-"+fileKey("dp_back")) {
		t.Errorf("corefile:\n%s", core)
	}

	// A second up changes nothing.
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("second up: %q", got)
	}

	// The DNS container gets a new address. The services stay, and the resolv file follows.
	resolv := web.Mounts[i].Source
	old := readFile(t, resolv)
	_ = rt.Stop(ctx, "dp-dns", 0)
	before = len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); !slices.Equal(got, []string{"start dp-dns"}) {
		t.Errorf("up after a stop of the DNS container: %q", got)
	}
	if now := readFile(t, resolv); now == old || now != "nameserver "+addr("dp-dns", "dp_front")+"\n" {
		t.Errorf("resolv: %q, before %q", now, old)
	}

	// A restarted service: the hosts file changes, its dependents stay.
	_ = rt.Stop(ctx, "dp-db-1", 0)
	before = len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); !slices.Equal(got, []string{"start dp-db-1"}) {
		t.Errorf("up after a stop of db: %q", got)
	}
	if back := readFile(t, filepath.Join(dir, "dns", "hosts-"+fileKey("dp_back"))); !strings.HasPrefix(back, addr("dp-db-1", "dp_back")+"\tdb") {
		t.Errorf("back hosts after the restart of db:\n%s", back)
	}

	// Back to hosts mode: the services change, and the DNS container goes.
	p.Discovery = project.DiscoveryHosts
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Inspect(ctx, "dp-dns"); err == nil {
		t.Error("the DNS container stays in hosts mode")
	}
	if web := rt.Spec("dp-web-1"); slices.ContainsFunc(web.Mounts, func(m runtime.Mount) bool { return m.Target == "/etc/resolv.conf" }) {
		t.Error("web still mounts a resolv file")
	}
	if _, err := os.Stat(filepath.Join(dir, "dns")); !os.IsNotExist(err) {
		t.Error("the dns dir stays in hosts mode")
	}
}

func TestDNSDown(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, dir := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := o.Down(ctx, "dp", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("down left %v", cs)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "resolv-*")); len(m) != 0 {
		t.Errorf("down left %v", m)
	}
	if _, err := os.Stat(filepath.Join(dir, "dns")); !os.IsNotExist(err) {
		t.Error("down left the dns dir")
	}
}

func TestDNSNameConflicts(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	p := dnsProject()
	p.Services[0].ContainerName = "dp-dns"
	if err := o.Up(ctx, p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "DNS container") {
		t.Errorf("container_name of the DNS container: %v", err)
	}
	// A container with the name, but not of this project.
	rt2 := fake.New()
	o2, _ := dnsOrch(t, rt2)
	_, _ = rt2.Create(ctx, runtime.ContainerSpec{Name: "dp-dns", Image: "x", Labels: map[string]string{LabelProject: "other"}})
	if err := o2.Up(ctx, dnsProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("a foreign dp-dns: %v", err)
	}
}

func TestOwnsDNSContainer(t *testing.T) {
	c := runtime.Container{ID: "dp-dns", Labels: map[string]string{LabelProject: "dp", LabelRole: roleDNS}}
	if !ownsContainer(c, "dp", "") {
		t.Error("the DNS container is not owned")
	}
	for _, bad := range []runtime.Container{
		{ID: "dp-web-1", Labels: map[string]string{LabelProject: "dp", LabelRole: roleDNS}},
		{ID: "dp-dns", Labels: map[string]string{LabelProject: "dp", LabelRole: "other"}},
		{ID: "dp-dns", Labels: map[string]string{LabelProject: "dp", LabelRole: roleDNS, LabelService: "web"}},
	} {
		if ownsContainer(bad, "dp", "") {
			t.Errorf("owns %+v", bad)
		}
	}
}

func TestRenderCorefile(t *testing.T) {
	got := string(renderCorefile([]string{"p_a"}, map[string]netip.Prefix{"p_a": netip.MustParsePrefix("192.168.65.7/24")}))
	want := ".:53 {\n\tview n0 {\n\t\texpr incidr(client_ip(), '192.168.65.0/24')\n\t}\n" +
		"\thosts /etc/ccdns/hosts-" + fileKey("p_a") + " {\n\t\tttl 5\n\t\treload 500ms\n\t\tfallthrough\n\t}\n" +
		"\tforward . /etc/resolv.conf\n\terrors\n}\n.:53 {\n\tforward . /etc/resolv.conf\n\terrors\n}\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The wait after a change must be longer than the reload interval of CoreDNS.
func TestDNSSettle(t *testing.T) {
	if dnsSettle < 2*dnsReload {
		t.Errorf("settle %v, reload %v", dnsSettle, dnsReload)
	}
}

// An attached up ends when all services stop. The DNS container still runs then.
func TestDNSNotAService(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"dp-db-1", "dp-web-1", "dp-proxy-1"} {
		_ = rt.Stop(ctx, id, 0)
	}
	if run, err := o.anyRunning(ctx, "dp", nil); err != nil || run {
		t.Errorf("anyRunning: %v %v", run, err)
	}
	rows, _ := o.PS(ctx, "dp", nil, false, nil)
	if len(rows) != 1 || rows[0].Service != "(dns)" {
		t.Errorf("ps rows %+v", rows)
	}
}

func TestDNSStopsFirst(t *testing.T) {
	cs := []runtime.Container{
		{ID: "dp-web-1", Labels: map[string]string{LabelService: "web"}},
		{ID: "dp-dns", Labels: map[string]string{LabelRole: roleDNS}},
		{ID: "dp-db-1", Labels: map[string]string{LabelService: "db"}},
	}
	sortForStop(cs, []string{"web", "db"})
	if cs[0].ID != "dp-dns" {
		t.Errorf("order %v", cs)
	}
}

// Review finding: in hosts mode, a service with container_name <project>-dns is not the DNS container.
func TestHostsModeKeepsServiceNamedDNS(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	p := &project.Project{Name: "dp", Discovery: project.DiscoveryHosts,
		Services: []project.Service{{Name: "a", Image: "alpine", ContainerName: "dp-dns"}}}
	for range 2 {
		if err := o.Up(ctx, p, UpOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := rt.Inspect(ctx, "dp-dns"); err != nil || c.State != runtime.StateRunning {
		t.Errorf("the service container is gone: %v %v", c, err)
	}
}

// Review finding: a change to hosts mode with up <service> keeps the DNS container while another
// service still mounts a resolv file.
func TestHostsModeKeepsDNSInUse(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	p := dnsProject()
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	p.Discovery = project.DiscoveryHosts
	if err := o.Up(ctx, p, UpOptions{Services: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Inspect(ctx, "dp-dns"); err != nil {
		t.Error("the DNS container was removed while web and proxy use it")
	}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Inspect(ctx, "dp-dns"); err == nil {
		t.Error("the DNS container stays after up for all services")
	}
}

// Review finding: the rollback removes a new DNS container first.
func TestDNSRollbackOrder(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	rt.FailOn("start", "dp-proxy-1", errors.New("boom"))
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err == nil {
		t.Fatal("up did not fail")
	}
	var deletes []string
	for _, c := range mutating(rt.Calls()) {
		if strings.HasPrefix(c, "delete") {
			deletes = append(deletes, c)
		}
	}
	if len(deletes) == 0 || !strings.Contains(deletes[0], "dp-dns") {
		t.Errorf("deletes %q", deletes)
	}
}

// Review finding: a step waits also for a change that a parallel step wrote.
func TestSettleSharedChange(t *testing.T) {
	st := &dnsState{loaded: time.Now().Add(200 * time.Millisecond)}
	start := time.Now()
	if err := settle(context.Background(), st); err != nil || time.Since(start) < 150*time.Millisecond {
		t.Errorf("settle returned after %v: %v", time.Since(start), err)
	}
}

// The stops of down and stop run at the same time: each stop begins while the others still run.
func TestStopsRunAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	for _, op := range []string{"stop", "down"} {
		rt := &barrierRuntime{Runtime: fake.New(), n: 4}
		o, _ := dnsOrch(t, rt)
		if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
			t.Fatal(err)
		}
		rt.arm()
		var err error
		if op == "stop" {
			err = o.Stop(ctx, "dp", nil, nil, time.Second)
		} else {
			err = o.Down(ctx, "dp", DownOptions{})
		}
		if err != nil || rt.failed {
			t.Errorf("%s: %v, barrier failed %v", op, err, rt.failed)
		}
	}
}

// The rollback stops the running containers (started and new) at the same time.
func TestRollbackStopsAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	rt := &barrierRuntime{Runtime: fake.New(), n: 3}
	o, _ := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{Services: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	_ = rt.Runtime.Stop(ctx, "dp-db-1", 0)
	// The second up starts db again, makes web and proxy, and fails at the health check of proxy: db,
	// web and proxy run, so the rollback stops three containers.
	p := dnsProject()
	p.Services[1].Health = &project.HealthCheck{Test: []string{"CMD", "false"}, Interval: time.Millisecond, Timeout: time.Second, Retries: 1}
	p.Services = append(p.Services, project.Service{Name: "z", Image: "alpine", Networks: []string{"dp_front"},
		DependsOn: []project.Dependency{{Service: "proxy", Condition: project.ConditionHealthy}}})
	rt.SetExecResults("dp-proxy-1", 1, 1, 1)
	rt.arm()
	if err := o.Up(ctx, p, UpOptions{}); err == nil {
		t.Fatal("up did not fail")
	}
	if rt.failed {
		t.Error("the rollback stops did not run at the same time")
	}
}

// barrierRuntime lets a Stop return only when n stops have begun. Stops one after the other time out.
type barrierRuntime struct {
	*fake.Runtime
	n       int
	mu      sync.Mutex
	arrived int
	all     chan struct{}
	failed  bool
}

func (b *barrierRuntime) arm() { b.all = make(chan struct{}) }

func (b *barrierRuntime) Stop(ctx context.Context, id string, timeout time.Duration) error {
	if b.all != nil {
		b.mu.Lock()
		if b.arrived++; b.arrived == b.n {
			close(b.all)
		}
		b.mu.Unlock()
		select {
		case <-b.all:
		case <-time.After(5 * time.Second):
			b.mu.Lock()
			b.failed = true
			b.mu.Unlock()
			return errors.New("the stops did not run at the same time")
		}
	}
	return b.Runtime.Stop(ctx, id, timeout)
}

// down stops all containers before the first delete.
func TestDownStopsBeforeDelete(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	before := len(rt.Calls())
	if err := o.Down(ctx, "dp", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	lastStop, firstDelete := -1, -1
	for i, c := range mutating(rt.Calls()[before:]) {
		switch {
		case strings.HasPrefix(c, "stop"):
			lastStop = i
		case strings.HasPrefix(c, "delete") && firstDelete < 0:
			firstDelete = i
		}
	}
	if lastStop < 0 || firstDelete < lastStop {
		t.Errorf("calls %q", mutating(rt.Calls()[before:]))
	}
}

// The rollback stops the containers that up only started before the first delete.
func TestRollbackStopsBeforeDelete(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{Services: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	_ = rt.Stop(ctx, "dp-db-1", 0)
	rt.FailOn("start", "dp-proxy-1", errors.New("boom"))
	before := len(rt.Calls())
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err == nil {
		t.Fatal("up did not fail")
	}
	calls := mutating(rt.Calls()[before:])
	stop := slices.Index(calls, "stop dp-db-1")
	del := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "delete") })
	if stop < 0 || del < 0 || stop > del {
		t.Errorf("calls %q", calls)
	}
}

// A resolv file exists only for a first network, and up removes one that no container mounts.
func TestResolvFilesFollowFirstNetworks(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, dir := dnsOrch(t, rt)
	p := dnsProject()
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(dir, "resolv-"+fileKey("dp_back"))
	if _, err := os.Stat(back); err != nil {
		t.Fatalf("no resolv file for back (the first network of db): %v", err)
	}
	// db moves to front. Then back is no first network, and up removes its resolv file.
	p.Services[0].Networks = []string{"dp_front", "dp_back"}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(back); !os.IsNotExist(err) {
		t.Errorf("the resolv file of back stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "resolv-"+fileKey("dp_front"))); err != nil {
		t.Errorf("the resolv file of front is gone: %v", err)
	}
}

// A container without DNS settings keeps the hash of the version before them.
func TestConfigHashWithoutDNSUnchanged(t *testing.T) {
	spec := runtime.ContainerSpec{Name: "p-a-1", Image: "alpine", User: "1000"}
	before := configHash(spec, nil)
	spec.DNS = []string{"1.1.1.1"}
	if configHash(spec, nil) == before {
		t.Error("dns does not change the hash")
	}
	// The value from the version before the DNS settings (c18819f, computed with that version).
	if want := "64e6b30fee5dd6b9415b88538df4dc98729da8bdbb6001abbf352f6ccaf29722"; before != want {
		t.Errorf("hash %s, want %s: containers would be made again after the upgrade", before, want)
	}
}

// tty and stdin_open change the hash. Without them, the hash stays as before (the value above).
func TestConfigHashTTY(t *testing.T) {
	spec := runtime.ContainerSpec{Name: "p-a-1", Image: "alpine", User: "1000"}
	if got := configHash(spec, nil); got != "64e6b30fee5dd6b9415b88538df4dc98729da8bdbb6001abbf352f6ccaf29722" {
		t.Errorf("hash without tty %s: containers would be made again after the upgrade", got)
	}
	plain := configHash(runtime.ContainerSpec{Name: "p-a-1", Image: "alpine"}, nil)
	seen := map[string]bool{plain: true}
	for _, s := range []runtime.ContainerSpec{
		{Name: "p-a-1", Image: "alpine", TTY: true},
		{Name: "p-a-1", Image: "alpine", Interactive: true},
		{Name: "p-a-1", Image: "alpine", TTY: true, Interactive: true},
	} {
		h := configHash(s, nil)
		if seen[h] {
			t.Errorf("%+v: the hash does not change", s)
		}
		seen[h] = true
	}
}

// recDNS records the names of the resolv files that up writes.
type recDNS struct {
	*state.Dir
	mu    sync.Mutex
	names []string
}

func (r *recDNS) WriteResolvFile(name string, content []byte) (string, error) {
	r.mu.Lock()
	r.names = append(r.names, name)
	r.mu.Unlock()
	return r.Dir.WriteResolvFile(name, content)
}

// Review finding: a network that is no first network of a service gets no resolv file.
func TestResolvOnlyForFirstNetworks(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	rec := &recDNS{Dir: o.DNS.(*state.Dir)}
	o.DNS = rec
	p := dnsProject()
	p.Services[0].Networks = []string{"dp_front"} // db: now no service has back first
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(rec.names, "resolv-"+fileKey("dp_back")) || !slices.Contains(rec.names, "resolv-"+fileKey("dp_front")) {
		t.Errorf("written %q", rec.names)
	}
}

// noMounts gives containers without mount information, as an older runtime could.
type noMounts struct{ *fake.Runtime }

func (n noMounts) ListContainers(ctx context.Context, all bool) ([]runtime.Container, error) {
	cs, err := n.Runtime.ListContainers(ctx, all)
	for i := range cs {
		cs[i].Mounts = nil
	}
	return cs, err
}

// Review finding: without the mounts of the containers, up removes no resolv file.
func TestResolvKeptWhenMountsUnknown(t *testing.T) {
	ctx := context.Background()
	rt := noMounts{fake.New()}
	o, dir := dnsOrch(t, rt)
	extra, err := o.DNS.WriteResolvFile("resolv-0123456789abcdef", []byte("nameserver 192.168.64.9\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(extra); err != nil {
		t.Errorf("a resolv file was removed although the mounts are unknown: %v", err)
	}
	_ = dir
}

// Review finding: up <service> updates a resolv file that a container of another service still mounts.
func TestResolvUpdatedWhileMounted(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, dir := dnsOrch(t, rt)
	p := dnsProject()
	p.Services = append(p.Services, project.Service{Name: "x", Image: "alpine", Networks: []string{"dp_front"}})
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(dir, "resolv-"+fileKey("dp_back"))
	// The DNS container gets a new address, and db (which mounts the file of back) gets front first in
	// the file. up x does not make db again, so db still mounts the file of back.
	_ = rt.Stop(ctx, "dp-dns", 0)
	p.Services[0].Networks = []string{"dp_front", "dp_back"}
	if err := o.Up(ctx, p, UpOptions{Services: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	c, _ := rt.Inspect(ctx, "dp-dns")
	var want string
	for _, a := range c.Networks {
		if a.Network == "dp_back" {
			want = "nameserver " + a.IPv4.Addr().String() + "\n"
		}
	}
	if got := readFile(t, back); got != want {
		t.Errorf("resolv of back %q, want %q", got, want)
	}
}

// The service-level mac_address goes to the first network; the same address twice on a network is
// refused before any change.
func TestMACInSpecAndDuplicates(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := &project.Project{Name: "mp", Services: []project.Service{
		{Name: "a", Image: "alpine", MAC: "02:42:ac:11:00:02"},
		{Name: "b", Image: "alpine"},
	}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := rt.Spec("mp-a-1").NetworkMACs; got["mp_default"] != "02:42:ac:11:00:02" {
		t.Errorf("MACs %v", got)
	}
	_ = o.Down(ctx, "mp", DownOptions{})
	p.Services[1].MAC = "02:42:ac:11:00:02"
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "same MAC address") {
		t.Errorf("duplicate MAC: %v", err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("changes before the error: %q", got)
	}
}

// pull uses the platform of the service.
func TestPullPlatform(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("x86:1", "sha256:"+strings.Repeat("c", 64), nil, true)
	rt.SetImage("arm:1", "sha256:"+strings.Repeat("d", 64), nil, true)
	o, _ := newOrch(rt)
	p := &project.Project{Name: "pp", Services: []project.Service{
		{Name: "a", Image: "x86:1", Process: project.Process{Platform: "linux/amd64"}},
		{Name: "b", Image: "arm:1"},
	}}
	if err := o.Pull(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if rt.PullPlatform("x86:1") != "linux/amd64" || rt.PullPlatform("arm:1") != "" {
		t.Errorf("platforms %q %q", rt.PullPlatform("x86:1"), rt.PullPlatform("arm:1"))
	}
}

// Review: the build gets the platform, the labels, the tags and --ssh.
func TestBuildSpecGetsNewSettings(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := &project.Project{Name: "bp", Services: []project.Service{{Name: "a", Image: "bp-a",
		Build: &project.Build{Context: "/src", Dockerfile: "/src/Dockerfile", Platform: "linux/amd64", SSH: true,
			Labels: map[string]string{"k": "v"}, Tags: []string{"bp-a:x"}}}}}
	if err := o.Build(ctx, p, nil, false, false); err != nil {
		t.Fatal(err)
	}
	b := rt.BuildSpecOf("bp-a")
	if b.Platform != "linux/amd64" || !b.SSH || b.Labels["k"] != "v" || !slices.Equal(b.Tags, []string{"bp-a:x"}) {
		t.Errorf("build spec %+v", b)
	}
}

// Review: the image check gets the platform of the service.
func TestImageCheckGetsPlatform(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	var got string
	o.ImageHealth = func(_ context.Context, _, platform string) (*project.HealthCheck, error) {
		got = platform
		return &project.HealthCheck{Test: []string{"CMD", "true"}, Interval: time.Millisecond, Timeout: time.Second, Retries: 1}, nil
	}
	p := &project.Project{Name: "ip", Services: []project.Service{
		{Name: "db", Image: "alpine", Process: project.Process{Platform: "linux/amd64"}},
		{Name: "app", Image: "alpine", DependsOn: []project.Dependency{{Service: "db", Condition: project.ConditionHealthy}}},
	}}
	_ = o.Up(ctx, p, UpOptions{WaitTimeout: time.Second})
	if got != "linux/amd64" {
		t.Errorf("platform %q", got)
	}
}

// Review: a new MAC address or new DNS options make the container again; containerSpec passes them.
func TestMACAndDNSOptionsInSpecAndHash(t *testing.T) {
	spec := runtime.ContainerSpec{Name: "p-a-1", Image: "alpine", Networks: []string{"p_default"}}
	a := configHash(spec, nil)
	spec.NetworkMACs = map[string]string{"p_default": "02:42:ac:11:00:02"}
	b := configHash(spec, nil)
	spec.NetworkMACs = map[string]string{"p_default": "02:42:ac:11:00:03"}
	if c := configHash(spec, nil); a == b || b == c {
		t.Error("a MAC change does not change the config hash")
	}
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := &project.Project{Name: "op", Services: []project.Service{{Name: "a", Image: "alpine",
		Process: project.Process{DNS: []string{"1.1.1.1"}, DNSSearch: []string{"x.example"}, DNSOptions: []string{"ndots:2"}}}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	s := rt.Spec("op-a-1")
	if !slices.Equal(s.DNS, []string{"1.1.1.1"}) || !slices.Equal(s.DNSSearch, []string{"x.example"}) || !slices.Equal(s.DNSOptions, []string{"ndots:2"}) {
		t.Errorf("spec %+v", s)
	}
}

// logs and ps select the DNS container with "(dns)", and with "dns" when no service has that name.
func TestSelectDNSContainer(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := dnsOrch(t, rt)
	if err := o.Up(ctx, dnsProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	rt.SetLogs("dp-dns", "CoreDNS-1.15.0\n")
	rt.SetLogs("dp-db-1", "db line\n")
	for _, name := range []string{"(dns)", "dns"} {
		var out bytes.Buffer
		if err := o.Logs(ctx, "dp", LogsOptions{Services: []string{name}}, &out); err != nil || !strings.Contains(out.String(), "CoreDNS") || strings.Contains(out.String(), "db line") {
			t.Errorf("logs %s: %v %q", name, err, out.String())
		}
		rows, err := o.PS(ctx, "dp", []string{name}, false, nil)
		if err != nil || len(rows) != 1 || rows[0].Name != "dp-dns" {
			t.Errorf("ps %s: %v %+v", name, err, rows)
		}
	}
	// With a service named dns, "dns" is that service, and "(dns)" is the DNS container.
	c := []runtime.Container{
		{ID: "dp-dns", Labels: map[string]string{LabelProject: "dp", LabelRole: roleDNS}},
		{ID: "dp-dns-1", Labels: map[string]string{LabelProject: "dp", LabelService: "dns"}},
	}
	if selected(c[0], []string{"dns"}, c) || !selected(c[1], []string{"dns"}, c) || !selected(c[0], []string{"(dns)"}, c) {
		t.Error("a service named dns must win the name dns")
	}
}
