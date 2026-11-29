package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPluginWarnings(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "compose", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "compose")
	if err := os.WriteFile(bin, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	w := strings.Join(pluginWarnings(bin), "\n")
	if os.Getuid() != 0 && !strings.Contains(w, "root does not own") {
		t.Errorf("no owner warning: %q", w)
	}
	// The directories above the plugin directory count too (second review, finding 13).
	if top := filepath.Dir(filepath.Dir(dir)); os.Getuid() != 0 && !strings.Contains(w, strconv.Quote(top)) {
		t.Errorf("no warning for %s: %q", top, w)
	}
	os.Chmod(bin, 0o775)
	if w := strings.Join(pluginWarnings(bin), "\n"); !strings.Contains(w, "can write to") {
		t.Errorf("no mode warning: %q", w)
	}
}

// A symlinked plugin directory: the walk must also examine its target (third review, finding 4).
func TestPluginWarningsFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(real, "bin", "compose"), nil, 0o755)
	os.Chmod(real, 0o777)
	link := filepath.Join(base, "plugins", "compose")
	os.MkdirAll(filepath.Dir(link), 0o755)
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	w := strings.Join(pluginWarnings(filepath.Join(link, "bin", "compose")), "\n")
	if !strings.Contains(w, string(filepath.Separator)+"real\" (mode -rwxrwxrwx)") {
		t.Errorf("no warning for the target of the link: %q", w)
	}
}

func mustReal(t *testing.T, p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A chain of links: the directory in the middle must be examined too (fourth review, F2).
func TestPluginWarningsLinkChain(t *testing.T) {
	base := mustReal(t, t.TempDir())
	real := filepath.Join(base, "real")
	os.MkdirAll(filepath.Join(real, "bin"), 0o755)
	os.WriteFile(filepath.Join(real, "bin", "compose"), nil, 0o755)
	mid := filepath.Join(base, "mid")
	os.MkdirAll(mid, 0o755)
	os.Chmod(mid, 0o777)
	os.Symlink(real, filepath.Join(mid, "hop"))
	os.MkdirAll(filepath.Join(base, "plug"), 0o755)
	os.Symlink(filepath.Join(mid, "hop"), filepath.Join(base, "plug", "compose"))
	w := strings.Join(pluginWarnings(filepath.Join(base, "plug", "compose", "bin", "compose")), "\n")
	if !strings.Contains(w, "can write to "+strconv.Quote(mid)) {
		t.Errorf("no warning for the middle of the chain: %q", w)
	}
	// A loop of links must stop.
	os.Symlink("loop2", filepath.Join(base, "loop1"))
	os.Symlink("loop1", filepath.Join(base, "loop2"))
	pluginWarnings(filepath.Join(base, "loop1", "compose"))
}
