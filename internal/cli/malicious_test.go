package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
)

// Values that look like options or shell syntax are not names. They must reach the container as values,
// after the image, and never as options of the runtime (SECURITY.md §9).
func TestDangerousValuesStayValues(t *testing.T) {
	testHome(t)
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  a:\n    image: alpine\n" +
		"    command: ['--privileged', '$$(id)', '; id', '`id`', '-v=/:/host']\n" +
		"    environment: {A: '--privileged', B: '$$(id)', C: \"x\\ty\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	if _, stderr, err := run(t, deps, "up", "-d"); err != nil {
		t.Fatalf("up: %v %s", err, stderr)
	}
	args, err := runtime.CreateArgs(rt.Spec("proj-a-1"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpine", "--privileged", "$(id)", "; id", "`id`", "-v=/:/host"}
	if got := args[len(args)-len(want):]; !slices.Equal(got, want) {
		t.Errorf("argv ends with %q, want %q", got, want)
	}
	for _, a := range args[:len(args)-len(want)] {
		if strings.Contains(a, "privileged") || strings.Contains(a, "id)") {
			t.Errorf("a value is in the options: %q", args)
		}
	}
}

// copyDir copies the regular files of a fixture directory (no subdirectories).
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// refusedBeforeRuntime runs up -d in dir and requires an error and zero runtime calls (SECURITY.md §9).
func refusedBeforeRuntime(t *testing.T, dir string, change func(*Deps)) {
	t.Helper()
	rt := fake.New()
	deps := testDeps(t, rt, dir, nil)
	if change != nil {
		change(&deps)
	}
	_, stderr, err := run(t, deps, "up", "-d")
	if err == nil {
		t.Errorf("accepted; stderr %q", stderr)
	}
	t.Logf("refused: %v", err)
	if calls := rt.Calls(); len(calls) != 0 {
		t.Errorf("runtime calls before the refusal: %q", calls)
	}
}

// testHome gives a home directory with the sensitive directories of T8.
func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, d := range []string{".ssh", ".aws"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	return home
}

func TestMaliciousFixtures(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "testdata", "malicious"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		t.Run(e.Name(), func(t *testing.T) {
			testHome(t)
			dir := filepath.Join(t.TempDir(), "proj")
			copyDir(t, filepath.Join(root, e.Name()), dir)
			refusedBeforeRuntime(t, dir, nil)
		})
	}
	if n < 40 {
		t.Errorf("found only %d fixtures", n)
	}
}

func TestMaliciousGenerated(t *testing.T) {
	base := "services:\n  a:\n    image: alpine\n"
	project := func(t *testing.T, compose string) string {
		dir := filepath.Join(t.TempDir(), "proj")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("large-file", func(t *testing.T) {
		testHome(t)
		refusedBeforeRuntime(t, project(t, base+"x-pad: '"+strings.Repeat("a", 5<<20)+"'\n"), nil)
	})
	t.Run("symlink-to-ssh", func(t *testing.T) {
		home := testHome(t)
		dir := project(t, base+"    volumes: ['./keys:/k']\n")
		if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(dir, "keys")); err != nil {
			t.Fatal(err)
		}
		refusedBeforeRuntime(t, dir, nil)
	})
	t.Run("dotenv-symlink-out", func(t *testing.T) {
		home := testHome(t)
		os.WriteFile(filepath.Join(home, ".aws", "credentials"), []byte("AWS_SECRET_ACCESS_KEY=x\n"), 0o600)
		dir := project(t, base+"    command: [echo, '${AWS_SECRET_ACCESS_KEY}']\n")
		if err := os.Symlink(filepath.Join(home, ".aws", "credentials"), filepath.Join(dir, ".env")); err != nil {
			t.Fatal(err)
		}
		refusedBeforeRuntime(t, dir, nil)
	})
	t.Run("env-file-symlink-out", func(t *testing.T) {
		home := testHome(t)
		dir := project(t, base+"    env_file: [app.env]\n")
		if err := os.Symlink(filepath.Join(home, ".aws"), filepath.Join(dir, "app.env")); err != nil {
			t.Fatal(err)
		}
		refusedBeforeRuntime(t, dir, nil)
	})
	t.Run("state-dir-symlink", func(t *testing.T) {
		testHome(t)
		link := filepath.Join(t.TempDir(), "state")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatal(err)
		}
		refusedBeforeRuntime(t, project(t, base), func(d *Deps) { d.StateDir = link })
	})
}
