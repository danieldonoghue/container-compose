package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// FuzzLoad checks that a hostile Compose file cannot crash the loader, and that an accepted project
// obeys the rules that the orchestrator depends on.
func FuzzLoad(f *testing.F) {
	for _, s := range []string{
		"services: {a: {image: alpine}}",
		"services: {a: {image: alpine, volumes: ['./d:/d', '/:/host', '~/.ssh:/k']}}",
		"services: {a: {build: ., labels: {'-x': y}, environment: {A: b}}}",
		"services:\n  a:\n    image: alpine\n    extends: {file: ../x.yaml, service: b}\ninclude: [../y.yaml]\n",
		"name: Bad\nservices: {a: {image: '-x', ports: ['0.0.0.0:80:80']}}",
		"x: &a [*a, *a]\nservices: {a: {image: alpine}}",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, yaml string) {
		dir := filepath.Join(t.TempDir(), "p")
		if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "compose.yaml")
		if err := os.WriteFile(file, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := Load(context.Background(), Options{Files: []string{file}, Environ: []string{}})
		if err != nil {
			return
		}
		canon, _ := filepath.EvalSymlinks(dir)
		if validate.ProjectName(p.Name) != nil || p.Dir != canon {
			t.Fatalf("project %q in %q", p.Name, p.Dir)
		}
		for _, s := range p.Services {
			if validate.ServiceName(s.Name) != nil || s.Image != "" && validate.ImageRef(s.Image) != nil {
				t.Errorf("service %q image %q", s.Name, s.Image)
			}
			for _, m := range s.Mounts {
				if m.Type == MountBind && !within(canon, m.Source) {
					t.Errorf("bind source %q outside %q", m.Source, canon)
				}
			}
			for k := range s.Process.Labels {
				if k == "" || k[0] == '-' {
					t.Errorf("label key %q", k)
				}
			}
		}
	})
}
