package plugin

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var machO = []byte{0xcf, 0xfa, 0xed, 0xfe, 'b', 'i', 'n'}

// newTest gives an installer that writes below a temporary libexec directory as the current user.
func newTest(t *testing.T) (Installer, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	libexec := filepath.Join(base, "libexec")
	exe := filepath.Join(base, "src", "container-compose")
	for _, d := range []string{libexec, filepath.Dir(exe)} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, machO, 0o755); err != nil {
		t.Fatal(err)
	}
	return Installer{
		Libexec:    libexec,
		UID:        os.Getuid(),
		GID:        os.Getgid(),
		Geteuid:    func() int { return 0 },
		Executable: func() (string, error) { return exe, nil },
		top:        base,
	}, exe
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

func TestInstall(t *testing.T) {
	in, exe := newTest(t)
	if err := in.Install(); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(in.PluginDir(), "bin", "compose")
	if got, _ := os.ReadFile(bin); !bytes.Equal(got, machO) {
		t.Errorf("binary = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(in.PluginDir(), "config.toml")); !bytes.Equal(got, manifest) {
		t.Errorf("manifest = %q", got)
	}
	for p, want := range map[string]os.FileMode{
		bin: 0o755, filepath.Join(in.PluginDir(), "config.toml"): 0o644,
		in.PluginDir(): os.ModeDir | 0o755, filepath.Dir(bin): os.ModeDir | 0o755,
		filepath.Join(in.Libexec, "container-plugins"): os.ModeDir | 0o755,
	} {
		if got := mode(t, p); got != want {
			t.Errorf("mode of %s = %v, want %v", p, got, want)
		}
	}
	if in.Differs() {
		t.Error("Differs after install")
	}

	// A second install replaces the binary and leaves no temporary file.
	if err := os.WriteFile(exe, append(machO, '2'), 0o755); err != nil {
		t.Fatal(err)
	}
	if !in.Differs() {
		t.Error("no Differs after a change of the binary")
	}
	if err := in.Install(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bin); !bytes.Equal(got, append(machO, '2')) {
		t.Errorf("binary after the second install = %q", got)
	}
	for _, d := range []string{in.PluginDir(), filepath.Dir(bin)} {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				t.Errorf("temporary file left: %s", filepath.Join(d, e.Name()))
			}
		}
	}
}

func TestNotRoot(t *testing.T) {
	in, _ := newTest(t)
	in.Geteuid = func() int { return 501 }
	if err := in.Install(); !errors.Is(err, ErrNotRoot) {
		t.Errorf("Install: %v", err)
	}
	if _, err := in.Uninstall(); !errors.Is(err, ErrNotRoot) {
		t.Errorf("Uninstall: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(in.Libexec, "container-plugins")); err == nil {
		t.Error("a directory was made without root")
	}
}

func TestRefusals(t *testing.T) {
	cases := map[string]func(t *testing.T, in *Installer, exe string){
		"plugins directory is a symlink": func(t *testing.T, in *Installer, _ string) {
			other := t.TempDir()
			if err := os.Symlink(other, filepath.Join(in.Libexec, "container-plugins")); err != nil {
				t.Fatal(err)
			}
		},
		"libexec writable by others": func(t *testing.T, in *Installer, _ string) {
			if err := os.Chmod(in.Libexec, 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"plugin directory writable by the group": func(t *testing.T, in *Installer, _ string) {
			d := filepath.Join(in.Libexec, "container-plugins", "compose")
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(d, 0o775); err != nil {
				t.Fatal(err)
			}
		},
		"another owner": func(t *testing.T, in *Installer, _ string) {
			in.UID++ // the directories belong to the test user, which is now neither root nor the owner
		},
		"libexec is not absolute": func(t *testing.T, in *Installer, _ string) {
			in.Libexec = "libexec"
		},
		"not a Mach-O file": func(t *testing.T, _ *Installer, exe string) {
			if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"not a regular file": func(t *testing.T, in *Installer, exe string) {
			in.Executable = func() (string, error) { return filepath.Dir(exe), nil }
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			in, exe := newTest(t)
			if os.Getuid() == 0 && name == "another owner" {
				t.Skip("root passes the owner check")
			}
			setup(t, &in, exe)
			if err := in.Install(); err == nil {
				t.Fatal("no error")
			}
			if _, err := os.Lstat(filepath.Join(in.Libexec, "container-plugins", "compose", "bin", "compose")); err == nil {
				t.Error("the binary was written")
			}
		})
	}
}

func TestUninstall(t *testing.T) {
	in, _ := newTest(t)
	if removed, err := in.Uninstall(); err != nil || removed {
		t.Fatalf("Uninstall before install = %v, %v", removed, err)
	}
	if err := in.Install(); err != nil {
		t.Fatal(err)
	}
	if removed, err := in.Uninstall(); err != nil || !removed {
		t.Fatalf("Uninstall = %v, %v", removed, err)
	}
	if _, err := os.Lstat(in.PluginDir()); err == nil {
		t.Error("the plugin directory still exists")
	}
	// Other plugins can be in the parent directory, so it stays.
	if _, err := os.Lstat(filepath.Join(in.Libexec, "container-plugins")); err != nil {
		t.Error(err)
	}
}

// A symlink in place of the plugin directory: uninstall must not remove its target.
func TestUninstallSymlink(t *testing.T) {
	in, _ := newTest(t)
	other := t.TempDir()
	keep := filepath.Join(other, "keep")
	if err := os.WriteFile(keep, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(in.Libexec, "container-plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, in.PluginDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Uninstall(); err == nil {
		t.Error("no error")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the target was changed: %v", err)
	}
}

func TestCommand(t *testing.T) {
	in := Installer{Executable: func() (string, error) { return "/opt/homebrew/bin/container-compose", nil }}
	if got, want := in.Command("install"), "sudo /opt/homebrew/bin/container-compose plugin install"; got != want {
		t.Errorf("Command = %q, want %q", got, want)
	}
	in.Executable = func() (string, error) { return "/Users/a b/container-compose", nil }
	if got := in.Command("uninstall"); got != `sudo "/Users/a b/container-compose" plugin uninstall` {
		t.Errorf("Command = %q", got)
	}
}
