package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestUsageName(t *testing.T) {
	cases := map[string]string{
		"/usr/local/libexec/container-plugins/compose/bin/compose": "container compose",
		"compose":                               "container compose",
		"/Users/x/.local/bin/container-compose": "container-compose",
		"container-compose":                     "container-compose",
	}
	for in, want := range cases {
		if got := UsageName(in); got != want {
			t.Errorf("UsageName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommandsRegistered(t *testing.T) {
	root := NewRoot("container-compose", &bytes.Buffer{}, &bytes.Buffer{})
	for _, name := range []string{"up", "down", "start", "stop", "restart", "ps", "logs", "exec", "build", "pull", "config", "version"} {
		if c, _, err := root.Find([]string{name}); err != nil || c.Name() != name {
			t.Errorf("command %q not registered", name)
		}
	}
}

func TestNotImplemented(t *testing.T) {
	root := NewRoot("container-compose", &bytes.Buffer{}, &bytes.Buffer{})
	root.SetArgs([]string{"up"})
	if err := root.Execute(); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("got %v, want ErrNotImplemented", err)
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	root := NewRoot("compose", &out, &bytes.Buffer{})
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "container-compose ") {
		t.Errorf("unexpected output %q", out.String())
	}
}
