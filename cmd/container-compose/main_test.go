package main

import (
	"os"
	"path/filepath"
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
	os.Chmod(bin, 0o775)
	if w := strings.Join(pluginWarnings(bin), "\n"); !strings.Contains(w, "can write to") {
		t.Errorf("no mode warning: %q", w)
	}
}
