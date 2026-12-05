package orchestrate

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
)

func testProject() *project.Project {
	return &project.Project{Name: "web", Dir: "/src/web", Services: []project.Service{
		{Name: "app", Image: "alpine:3.20", Command: []string{"sleep", "infinity"}},
		{Name: "db", Image: "postgres:17"},
	}}
}

func newOrch(rt runtime.Runtime) (*Orchestrator, *bytes.Buffer) {
	var out bytes.Buffer
	return &Orchestrator{RT: rt, Progress: &out, Version: "test"}, &out
}

func mutating(calls []string) []string {
	var out []string
	for _, c := range calls {
		if !strings.HasPrefix(c, "list") && !strings.HasPrefix(c, "network list") && !strings.HasPrefix(c, "volume list") && !strings.HasPrefix(c, "image inspect") && !strings.HasPrefix(c, "image list") && !strings.HasPrefix(c, "inspect") {
			out = append(out, strings.TrimSpace(c))
		}
	}
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

func TestUpCreatesNetworkAndContainers(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	// app and db have no dependencies, so they can start in either sequence.
	want := []string{"create web-app-1", "create web-db-1", "network create web_default", "start web-app-1", "start web-db-1"}
	if got := sorted(mutating(rt.Calls())); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	c, _ := rt.Inspect(ctx, "web-app-1")
	if c.Labels[LabelProject] != "web" || c.Labels[LabelService] != "app" || c.Labels[LabelConfigHash] == "" {
		t.Errorf("labels %v", c.Labels)
	}
}

func TestUpTwiceChangesNothing(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	before := len(rt.Calls())
	out.Reset()
	if err := o.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("second up changed resources: %q", got)
	}
	if !strings.Contains(out.String(), "web-app-1  Running") {
		t.Errorf("output %q", out.String())
	}
}

func TestUpStartsStoppedAndRecreatesChanged(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	_ = rt.Stop(ctx, "web-db-1", 0)
	p := testProject()
	p.Services[0].Command = []string{"sleep", "60"}
	before := len(rt.Calls())
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"create web-app-1", "delete web-app-1", "start web-app-1", "start web-db-1", "stop web-app-1"}
	if got := sorted(mutating(rt.Calls()[before:])); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestUpSelectedServices(t *testing.T) {
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), testProject(), UpOptions{Services: []string{"db", "db"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"network create web_default", "create web-db-1", "start web-db-1"}
	if got := mutating(rt.Calls()); !reflect.DeepEqual(got, want) {
		t.Errorf("calls %q", got)
	}
	var pe *project.Error
	if err := o.Up(context.Background(), testProject(), UpOptions{Services: []string{"nothere"}}); !errors.As(err, &pe) {
		t.Errorf("got %v, want a project.Error", err)
	}
}

func TestUpRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.FailOn("start", "web-db-1", errors.New("boom"))
	o, _ := newOrch(rt)
	err := o.Up(ctx, testProject(), UpOptions{})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("got %v", err)
	}
	cs, _ := rt.ListContainers(ctx, true)
	nets, _ := rt.ListNetworks(ctx)
	if len(cs) != 0 || len(nets) != 1 {
		t.Errorf("rollback left resources: %v %v", cs, nets)
	}
}

func TestUpRollbackKeepsWhatExisted(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{Services: []string{"app"}})
	_ = rt.Stop(ctx, "web-app-1", 0)
	rt.FailOn("create", "web-db-1", errors.New("boom"))
	if err := o.Up(ctx, testProject(), UpOptions{}); err == nil {
		t.Fatal("no error")
	}
	// The network and web-app-1 existed before. The rollback only stops web-app-1 again.
	c, err := rt.Inspect(ctx, "web-app-1")
	if err != nil || c.State != runtime.StateStopped {
		t.Errorf("got %+v, %v", c, err)
	}
	nets, _ := rt.ListNetworks(ctx)
	if len(nets) != 2 {
		t.Errorf("the rollback deleted a network that existed: %v", nets)
	}
}

func TestUpRollbackAfterCancel(t *testing.T) {
	rt := fake.New()
	o, _ := newOrch(rt)
	ctx, cancel := context.WithCancel(context.Background())
	rt.FailOn("start", "web-db-1", context.Canceled)
	cancel()
	if err := o.Up(ctx, testProject(), UpOptions{}); err == nil {
		t.Fatal("no error")
	}
	cs, _ := rt.ListContainers(context.Background(), true)
	if len(cs) != 0 {
		t.Errorf("rollback did not run after cancel: %v", cs)
	}
}

func TestUpRefusesForeignResources(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.AddNetwork(runtime.Network{ID: "web_default", Labels: map[string]string{}})
	o, _ := newOrch(rt)
	if err := o.Up(ctx, testProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("got %v", err)
	}

	rt = fake.New()
	rt.AddContainer(runtime.ContainerSpec{Name: "web-app-1", Image: "alpine"}, true)
	o, _ = newOrch(rt)
	if err := o.Up(ctx, testProject(), UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("got %v", err)
	}
	if c, err := rt.Inspect(ctx, "web-app-1"); err != nil || c.State != runtime.StateRunning {
		t.Error("up changed a container that it does not own")
	}
}

func TestDownDeletesOnlyOwned(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, out := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	// The same label, but a name that does not agree: not ours.
	rt.AddContainer(runtime.ContainerSpec{Name: "other-app-1", Image: "alpine",
		Labels: map[string]string{LabelProject: "web", LabelService: "app"}}, true)
	// Another project.
	other := testProject()
	other.Name = "web2"
	_ = o.Up(ctx, other, UpOptions{})
	out.Reset()

	if err := o.Down(ctx, "web", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	cs, _ := rt.ListContainers(ctx, true)
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	want := []string{"other-app-1", "web2-app-1", "web2-db-1"}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("left %q, want %q", ids, want)
	}
	nets, _ := rt.ListNetworks(ctx)
	for _, n := range nets {
		if n.ID == "web_default" {
			t.Error("network web_default is still there")
		}
	}
	if !strings.Contains(out.String(), `"other-app-1"  Skipped`) {
		t.Errorf("output %q", out.String())
	}
}

func TestDownContinuesWhenStopFails(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	rt.FailOn("stop", "web-app-1", errors.New("VZErrorDomain"))
	if err := o.Down(ctx, "web", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("left %v", cs)
	}
}

func TestDownReportsDeleteFailure(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	rt.FailOn("delete", "web-app-1", errors.New("boom"))
	err := o.Down(ctx, "web", DownOptions{})
	if err == nil {
		t.Fatal("no error")
	}
	// web-db-1 is deleted. The network stays, because web-app-1 still refers to it.
	if _, err := rt.Inspect(ctx, "web-db-1"); !errors.Is(err, runtime.ErrNotFound) {
		t.Error("down stopped at the first failure")
	}
}

func TestPS(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	_ = o.Up(ctx, testProject(), UpOptions{})
	_ = rt.Stop(ctx, "web-db-1", 0)
	rt.AddContainer(runtime.ContainerSpec{Name: "x-app-1", Image: "alpine",
		Labels: map[string]string{LabelProject: "web", LabelService: "app"}}, true)

	rows, err := o.PS(ctx, "web", nil, false, nil)
	if err != nil || len(rows) != 1 || rows[0].Name != "web-app-1" || len(rows[0].IPs) != 1 || rows[0].Ports == nil {
		t.Fatalf("got %+v, %v", rows, err)
	}
	rows, _ = o.PS(ctx, "web", nil, true, nil)
	if len(rows) != 2 || rows[1].State != runtime.StateStopped || len(rows[1].IPs) != 0 {
		t.Errorf("got %+v", rows)
	}
	rows, _ = o.PS(ctx, "web", []string{"db"}, true, nil)
	if len(rows) != 1 || rows[0].Service != "db" {
		t.Errorf("got %+v", rows)
	}
}

func TestNames(t *testing.T) {
	if _, err := ContainerName("p", strings.Repeat("s", 60)); err == nil {
		t.Error("accepted a container name longer than 63 characters")
	}
	if n, err := NetworkName("p", "default"); err != nil || n != "p_default" {
		t.Errorf("got %q, %v", n, err)
	}
	p := testProject()
	p.Services[0].Name = strings.Repeat("s", 60)
	rt := fake.New()
	o, _ := newOrch(rt)
	if err := o.Up(context.Background(), p, UpOptions{}); err == nil {
		t.Error("accepted a long name")
	}
	if len(rt.Calls()) != 0 {
		t.Errorf("runtime calls before validation: %q", rt.Calls())
	}
}

func TestContainerNameAndEntrypoint(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	o, _ := newOrch(rt)
	p := &project.Project{Name: "web", Services: []project.Service{{
		Name: "db", Image: "postgres:17", ContainerName: "my-db",
		Entrypoint: []string{"tini", "--"}, Command: []string{"postgres"}, WorkingDir: "/srv",
	}}}
	if err := o.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	c, err := rt.Inspect(ctx, "my-db")
	if err != nil || c.Labels[LabelContainerName] != "my-db" {
		t.Fatalf("got %+v, %v", c, err)
	}
	args, _ := runtime.CreateArgs(rt.Spec("my-db"))
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--entrypoint=tini") || !strings.HasSuffix(joined, "postgres:17 -- postgres") || !strings.Contains(joined, "--workdir=/srv") {
		t.Errorf("argv %q", joined)
	}
	if rows, _ := o.PS(ctx, "web", nil, true, nil); len(rows) != 1 || rows[0].Name != "my-db" {
		t.Errorf("ps %+v", rows)
	}
	// A container with the custom-name label, but another ID, is not ours.
	rt.AddContainer(runtime.ContainerSpec{Name: "other-db", Image: "alpine",
		Labels: map[string]string{LabelProject: "web", LabelService: "db", LabelContainerName: "my-db"}}, false)
	if err := o.Down(ctx, "web", DownOptions{}); err != nil {
		t.Fatal(err)
	}
	cs, _ := rt.ListContainers(ctx, true)
	if len(cs) != 1 || cs[0].ID != "other-db" {
		t.Errorf("left %+v", cs)
	}
}

// A Compose file in another directory with the same project name does not own the resources
// (review finding 5). Only -p without a file (no ID) and resources without the label agree.
func TestProjectIDOwnership(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	p := testProject()
	p.Volumes = []project.Volume{{Key: "data", Name: "web_data"}}
	p.Services[1].Mounts = []project.Mount{{Type: project.MountVolume, Source: "web_data", Target: "/data"}}
	mine, _ := newOrch(rt)
	mine.ProjectID = "aaaa"
	if err := mine.Up(ctx, p, UpOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"web-app-1", "web-db-1"} {
		if c, _ := rt.Inspect(ctx, id); c.Labels[LabelProjectID] != "aaaa" {
			t.Errorf("%s labels %v", id, c.Labels)
		}
	}
	nets, _ := rt.ListNetworks(ctx)
	vols, _ := rt.ListVolumes(ctx)
	if len(nets) == 0 || nets[len(nets)-1].Labels[LabelProjectID] != "aaaa" || len(vols) != 1 || vols[0].Labels[LabelProjectID] != "aaaa" {
		t.Errorf("networks %v, volumes %v", nets, vols)
	}

	other, out := newOrch(rt)
	other.ProjectID = "bbbb"
	before := len(rt.Calls())
	if err := other.Up(ctx, p, UpOptions{}); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Errorf("up from another directory: %v", err)
	}
	if err := other.Down(ctx, p.Name, DownOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); len(got) != 0 {
		t.Errorf("another directory changed resources: %q\n%s", got, out)
	}

	noID, _ := newOrch(rt) // down -p web
	if err := noID.Down(ctx, p.Name, DownOptions{Volumes: true}); err != nil {
		t.Fatal(err)
	}
	if cs, _ := rt.ListContainers(ctx, true); len(cs) != 0 {
		t.Errorf("down -p left %v", cs)
	}
}

func TestProjectIDLabelIsAddedToOlderContainers(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	old, _ := newOrch(rt)
	if err := old.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	o, _ := newOrch(rt)
	o.ProjectID = "aaaa"
	before := len(rt.Calls())
	if err := o.Up(ctx, testProject(), UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mutating(rt.Calls()[before:]); !slices.Contains(got, "create web-app-1") {
		t.Errorf("older container not recreated: %q", got)
	}
	if c, _ := rt.Inspect(ctx, "web-app-1"); c.Labels[LabelProjectID] != "aaaa" {
		t.Errorf("labels %v", c.Labels)
	}
}

// A failed delete of a temporary file gives a warning. A file that is gone already does not.
func TestRemoveFile(t *testing.T) {
	o, out := newOrch(fake.New())
	o.removeFile(func() error { return fs.ErrNotExist }, "env file of a")
	if out.Len() != 0 {
		t.Errorf("warning for a missing file: %q", out.String())
	}
	o.removeFile(func() error { return fs.ErrPermission }, "env file of a")
	if !strings.Contains(out.String(), "Warning: env file of a  the temporary file stays") {
		t.Errorf("no warning for a failed delete: %q", out.String())
	}
}
