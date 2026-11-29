package plan

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danieldonoghue/container-compose/internal/project"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func svc(name string, deps ...project.Dependency) project.Service {
	return project.Service{Name: name, Image: "alpine", DependsOn: deps}
}

func dep(name, cond string) project.Dependency {
	return project.Dependency{Service: name, Condition: cond, Required: true}
}

const (
	started   = project.ConditionStarted
	completed = project.ConditionCompleted
)

// A typical stack: an application with a database, a cache and a migration that must complete.
func stack() *project.Project {
	return &project.Project{Name: "shop", Services: []project.Service{
		svc("app", dep("cache", started), dep("db", started), dep("migrate", completed)),
		svc("cache"),
		svc("db"),
		svc("migrate", dep("db", started)),
		svc("worker", dep("app", started), dep("nats", started)),
		svc("nats"),
	}}
}

func golden(t *testing.T, name string, pl *Plan) {
	t.Helper()
	var b bytes.Buffer
	if err := pl.Write(&b, func(s string) string { return pl.Project + "-" + s + "-1" }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if b.String() != string(want) {
		t.Errorf("%s:\ngot:\n%s\nwant:\n%s", name, b.String(), want)
	}
}

func TestPlanGolden(t *testing.T) {
	for name, sel := range map[string][]string{"stack-all": nil, "stack-app": {"app"}, "stack-nats": {"nats"}} {
		pl, err := Build(stack(), sel)
		if err != nil {
			t.Fatal(err)
		}
		golden(t, name, pl)
	}
}

// The plan must not depend on the sequence of the input.
func TestPlanIsStable(t *testing.T) {
	first, _ := Build(stack(), nil)
	for range 50 {
		p := stack()
		for i, j := 0, len(p.Services)-1; i < j; i, j = i+1, j-1 {
			p.Services[i], p.Services[j] = p.Services[j], p.Services[i]
		}
		again, _ := Build(p, nil)
		var a, b bytes.Buffer
		name := func(s string) string { return s }
		_ = first.Write(&a, name)
		_ = again.Write(&b, name)
		if a.String() != b.String() {
			t.Fatalf("different plans:\n%s\n%s", a.String(), b.String())
		}
	}
}

func TestOneShot(t *testing.T) {
	pl, _ := Build(stack(), nil)
	for _, s := range pl.Steps {
		if s.OneShot != (s.Service == "migrate") {
			t.Errorf("%s: OneShot = %v", s.Service, s.OneShot)
		}
	}
}

func TestCycle(t *testing.T) {
	p := &project.Project{Name: "c", Services: []project.Service{
		svc("a", dep("b", started)), svc("b", dep("c", started)), svc("c", dep("a", started)), svc("d"),
	}}
	_, err := Build(p, nil)
	var pe *project.Error
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), `"a" -> "b" -> "c" -> "a"`) {
		t.Errorf("got %v", err)
	}
	p = &project.Project{Name: "c", Services: []project.Service{svc("a", dep("a", started))}}
	if _, err := Build(p, nil); err == nil {
		t.Error("accepted a service that depends on itself")
	}
}

func TestMissingDependencies(t *testing.T) {
	p := &project.Project{Name: "m", Services: []project.Service{
		svc("a", project.Dependency{Service: "off", Condition: started, Required: false}),
	}}
	pl, err := Build(p, nil)
	if err != nil || len(pl.Steps) != 1 || len(pl.Steps[0].Waits) != 0 {
		t.Errorf("optional dependency: %+v, %v", pl, err)
	}
	p.Services[0].DependsOn[0].Required = true
	if _, err := Build(p, nil); err == nil {
		t.Error("accepted a missing required dependency")
	}
	if _, err := Build(stack(), []string{"nothere"}); err == nil {
		t.Error("accepted an unknown service")
	}
}

func TestHealthSteps(t *testing.T) {
	p := &project.Project{Name: "h", Services: []project.Service{
		svc("app", dep("db", project.ConditionHealthy)), svc("db"),
	}}
	pl, err := Build(p, nil)
	if err != nil || len(pl.Steps) != 2 || !pl.Steps[0].NeedsHealth || pl.Steps[1].NeedsHealth {
		t.Fatalf("got %+v, %v", pl, err)
	}
	p.Services = append(p.Services, svc("job", dep("db", completed)))
	if _, err := Build(p, nil); err == nil {
		t.Error("accepted a service that is one-shot and health-checked")
	}
}
