package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeCompose(t *testing.T, dirName, content string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), dirName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoad(t *testing.T) {
	dir := writeCompose(t, "My_App.v2", `
version: "3.9"
x-common: &cmd ["sleep", "infinity"]
services:
  web:
    image: nginx:1.27
  worker:
    image: alpine:3.20
    command: *cmd
`)
	p, err := Load(Options{WorkDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "my_appv2" {
		t.Errorf("name %q", p.Name)
	}
	want := []Service{
		{Name: "web", Image: "nginx:1.27"},
		{Name: "worker", Image: "alpine:3.20", Command: []string{"sleep", "infinity"}},
	}
	if !reflect.DeepEqual(p.Services, want) {
		t.Errorf("services %+v", p.Services)
	}
	canonical, _ := filepath.EvalSymlinks(dir)
	if p.Dir != canonical {
		t.Errorf("dir %q, want %q", p.Dir, canonical)
	}
}

func TestProjectNameSequence(t *testing.T) {
	dir := writeCompose(t, "dir", "name: fromfile\nservices: {a: {image: alpine}}\n")
	env := map[string]string{}
	opts := Options{WorkDir: dir, Getenv: func(k string) string { return env[k] }}
	check := func(want string) {
		t.Helper()
		p, err := Load(opts)
		if err != nil || p.Name != want {
			t.Errorf("got %v, %v; want %q", p, err, want)
		}
	}
	check("fromfile")
	env["COMPOSE_PROJECT_NAME"] = "fromenv"
	check("fromenv")
	opts.ProjectName = "fromflag"
	check("fromflag")
	opts.ProjectName = "Bad/Name"
	if _, err := Load(opts); err == nil {
		t.Error("accepted an invalid -p")
	}
}

func TestLoadRejects(t *testing.T) {
	cases := map[string]string{
		"unknown service key":  "services: {a: {image: alpine, ports: ['80:80']}}",
		"build":                "services: {a: {build: .}}",
		"no image":             "services: {a: {command: [x]}}",
		"string command":       "services: {a: {image: alpine, command: sleep 1}}",
		"interpolation image":  "services: {a: {image: 'alpine:${TAG}'}}",
		"interpolation arg":    "services: {a: {image: alpine, command: [echo, $HOME]}}",
		"unknown top key":      "services: {a: {image: alpine}}\nnetworks: {}",
		"our extension":        "services: {a: {image: alpine}}\nx-container-compose: {discovery: dns}",
		"service traversal":    "services: {'../x': {image: alpine}}",
		"service dot":          "services: {a.b: {image: alpine}}",
		"service option":       "services: {'-x': {image: alpine}}",
		"service newline":      "services: {\"a\\nb\": {image: alpine}}",
		"image option":         "services: {a: {image: '--privileged'}}",
		"image shell":          "services: {a: {image: 'alpine;id'}}",
		"image list":           "services: {a: {image: [a]}}",
		"no services":          "name: x",
		"empty":                "",
		"two documents":        "services: {a: {image: alpine}}\n---\nservices: {b: {image: alpine}}",
		"duplicate key":        "services: {a: {image: alpine}, a: {image: alpine}}",
		"bad file name":        "name: '../x'\nservices: {a: {image: alpine}}",
		"command NUL":          "services: {a: {image: alpine, command: [\"a\\0b\"]}}",
		"services not mapping": "services: [a]",
	}
	for name, content := range cases {
		dir := writeCompose(t, "p", content)
		_, err := Load(Options{WorkDir: dir})
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		t.Logf("%s: %v", name, err)
	}
}

func TestLoadLimits(t *testing.T) {
	dir := writeCompose(t, "p", "services: {a: {image: alpine}}\nx-pad: '"+strings.Repeat("a", MaxFileSize)+"'\n")
	if _, err := Load(Options{WorkDir: dir}); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("got %v", err)
	}
	var b strings.Builder
	b.WriteString("services:\n")
	for i := range MaxServices + 1 {
		fmt.Fprintf(&b, "  s%d: {image: alpine}\n", i)
	}
	dir = writeCompose(t, "q", b.String())
	if _, err := Load(Options{WorkDir: dir}); err == nil {
		t.Error("accepted too many services")
	}
}

func TestLoadUnsupportedEnv(t *testing.T) {
	dir := writeCompose(t, "p", "services: {a: {image: alpine}}")
	_, err := Load(Options{WorkDir: dir, Getenv: func(k string) string {
		if k == "COMPOSE_PROFILES" {
			return "dev"
		}
		return ""
	}})
	var pe *Error
	if !errors.As(err, &pe) {
		t.Errorf("got %v, want a project.Error", err)
	}
}

func TestFileSearchAndFlags(t *testing.T) {
	dir := writeCompose(t, "p", "services: {a: {image: alpine}}")
	if _, err := Load(Options{WorkDir: t.TempDir()}); err == nil {
		t.Error("found a file in an empty directory")
	}
	if _, err := Load(Options{WorkDir: "/", Files: []string{filepath.Join(dir, "compose.yaml")}}); err != nil {
		t.Errorf("-f: %v", err)
	}
	if _, err := Load(Options{WorkDir: dir, Files: []string{"a.yaml", "b.yaml"}}); err == nil {
		t.Error("accepted two -f")
	}
	if _, err := Load(Options{WorkDir: dir, Files: []string{dir}}); err == nil {
		t.Error("accepted a directory as the file")
	}
}

func TestNormaliseName(t *testing.T) {
	for in, want := range map[string]string{"My App": "myapp", "__x-y": "x-y", "ÅÄÖ": "", "a.b_c": "ab_c"} {
		if got := NormaliseName(in); got != want {
			t.Errorf("NormaliseName(%q) = %q, want %q", in, got, want)
		}
	}
}
