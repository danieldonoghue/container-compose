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
