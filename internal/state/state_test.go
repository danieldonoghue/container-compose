package state

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newRoot(t *testing.T) (*Root, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, dir
}

func TestOpenMakesPrivateDir(t *testing.T) {
	_, dir := newRoot(t)
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, want 0700", fi.Mode().Perm())
	}
}

func TestOpenRejectsSymlink(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "state")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("got %v, want a symlink error", err)
	}
}

func TestOpenRejectsWritableByOthers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("accepted a directory that the group can write to")
	}
}

func TestOpenRejectsFileAndRelativePath(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(f); err == nil {
		t.Error("accepted a file")
	}
	if _, err := Open("relative/state"); err == nil {
		t.Error("accepted a relative path")
	}
}

func TestProjectID(t *testing.T) {
	a := ProjectID("/src/app", "app")
	if len(a) != 32 || a != ProjectID("/src/app", "app") {
		t.Errorf("unstable or wrong length: %q", a)
	}
	if ProjectID("/src/app", "other") == a || ProjectID("/src/ap", "papp") == a {
		t.Error("different inputs gave the same ID")
	}
}

func TestWriteFileAndModes(t *testing.T) {
	r, dir := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.WriteFile("hosts-abc", []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFile("hosts-abc", []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "projects", ProjectID("/src/app", "app"), "hosts-abc")
	b, err := os.ReadFile(p)
	if err != nil || string(b) != "new\n" {
		t.Fatalf("got %q, %v", b, err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, want 0644", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("temporary files stay: %v", entries)
	}
}

func TestWriteFileRejectsTraversalNames(t *testing.T) {
	r, _ := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, name := range []string{"", "..", "../x", "../../.ssh/authorized_keys", "/etc/hosts", "a/b", "A", ".hidden", "x\n", "x\x00"} {
		if err := d.WriteFile(name, []byte("x"), 0o600); err == nil {
			t.Errorf("WriteFile(%q) accepted", name)
		}
		if err := d.Remove(name); err == nil {
			t.Errorf("Remove(%q) accepted", name)
		}
	}
}

// A symlink in the project directory must not send a write to its target.
func TestWriteFileReplacesSymlinkNotTarget(t *testing.T) {
	r, dir := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	victim := filepath.Join(t.TempDir(), "zshrc")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "projects", ProjectID("/src/app", "app"), "hosts-abc")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteFile("hosts-abc", []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "original" {
		t.Errorf("the target of the symlink changed: %q", b)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink != 0 {
		t.Error("the symlink is still there")
	}
}

func TestProjectRejectsSymlinkedProjectsDir(t *testing.T) {
	r, dir := newRoot(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "projects")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Project("/src/app", "app"); err == nil {
		t.Error("accepted a projects directory that is a symlink")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("wrote outside the state root: %v", entries)
	}
}

// os.Root must refuse a symlink that points out of the root, also for reads.
func TestReadFileDoesNotEscape(t *testing.T) {
	r, dir := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "projects", ProjectID("/src/app", "app"), "hosts-x")); err != nil {
		t.Fatal(err)
	}
	if b, err := d.ReadFile("hosts-x"); err == nil {
		t.Errorf("read through a symlink out of the root: %q", b)
	}
}

func TestWriteEnvFile(t *testing.T) {
	r, _ := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	path, remove, err := d.WriteEnvFile([]byte("A=1\n"))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Fatalf("got %v, %v", fi, err)
	}
	if !strings.HasPrefix(path, r.Path()) {
		t.Errorf("path %q is not in the state root %q", path, r.Path())
	}
	other, remove2, _ := d.WriteEnvFile([]byte("A=1\n"))
	if other == path {
		t.Error("the same content gave the same name")
	}
	remove()
	remove2()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("remove did not delete the file: %v", err)
	}
}

func TestHostsFiles(t *testing.T) {
	r, _ := newRoot(t)
	d, err := r.Project("/src/app", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	p1, h1, err := d.WriteHostsFile([]byte("127.0.0.1\tlocalhost\n"))
	if err != nil {
		t.Fatal(err)
	}
	fi1, _ := os.Stat(p1)
	if fi1.Mode().Perm() != 0o644 || !strings.HasSuffix(p1, "hosts-"+h1) {
		t.Errorf("path %q, mode %v", p1, fi1.Mode())
	}
	// The same content gives the same file, and the file is not written again (same inode).
	p2, h2, _ := d.WriteHostsFile([]byte("127.0.0.1\tlocalhost\n"))
	fi2, _ := os.Stat(p2)
	if p2 != p1 || h2 != h1 || !os.SameFile(fi1, fi2) {
		t.Error("the same content was written again")
	}
	p3, h3, _ := d.WriteHostsFile([]byte("other\n"))
	if err := d.RemoveHostsFiles(map[string]bool{h3: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Error("an unused hosts file stays")
	}
	if _, err := os.Stat(p3); err != nil {
		t.Error("a used hosts file was removed")
	}
}

func TestSecretFiles(t *testing.T) {
	r, _ := newRoot(t)
	d, _ := r.Project("/src/app", "app")
	defer d.Close()
	p1, err := d.WriteSecretFile([]byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := d.WriteSecretFile([]byte("hunter2"))
	p3, _ := d.WriteSecretFile([]byte("other"))
	if p1 != p2 || p1 == p3 {
		t.Errorf("names: %s %s %s", p1, p2, p3)
	}
	if fi, err := os.Stat(p1); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode().Perm(), err)
	}
	sum := sha256.Sum256([]byte("hunter2"))
	if strings.Contains(p1, hex.EncodeToString(sum[:])) {
		t.Error("the name is a plain hash of the value")
	}
	// Another project has another key, so the same value gives another name.
	d2, _ := r.Project("/src/other", "other")
	defer d2.Close()
	if q, _ := d2.WriteSecretFile([]byte("hunter2")); filepath.Base(q) == filepath.Base(p1) {
		t.Error("two projects share an HMAC key")
	}
	if err := d.RemoveSecretFiles([]string{"/other/form/" + filepath.Base(p3)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Error("an unused secret file stays")
	}
	if _, err := os.Stat(p3); err != nil {
		t.Error("a secret file in use was removed")
	}
	if err := d.RemoveSecretFiles(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p3); !os.IsNotExist(err) {
		t.Error("a secret file stays")
	}
	key := filepath.Join(filepath.Dir(p1), "hmac-key")
	if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("hmac key: %v %v", fi, err)
	}
}

func TestOpenRemovesStaleFiles(t *testing.T) {
	r, _ := newRoot(t)
	d, err := r.Project("/src/a", "a")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * StaleAge)
	for _, n := range []string{"env-old", "image-old", ".tmp-old", "env-new", "secret-old", "hosts-old"} {
		if err := d.root.WriteFile(n, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(n, "-old") {
			d.root.Chtimes(n, old, old)
		}
	}
	d.Close()
	d, err = r.ExistingProject(ProjectID("/src/a", "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for n, want := range map[string]bool{"env-old": false, "image-old": false, ".tmp-old": false, "env-new": true, "secret-old": true, "hosts-old": true} {
		if _, err := d.root.Lstat(n); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", n, err == nil, want)
		}
	}
}

func TestExistingProject(t *testing.T) {
	r, _ := newRoot(t)
	for _, id := range []string{"../x", "ABCDEF0123456789abcdef0123456789", "", "abc"} {
		if _, err := r.ExistingProject(id); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	if _, err := r.ExistingProject(ProjectID("/src/none", "none")); !os.IsNotExist(err) {
		t.Errorf("missing project: %v", err)
	}
}

func TestDNSFiles(t *testing.T) {
	r, _ := newRoot(t)
	d, _ := r.Project("/src/app", "app")
	defer d.Close()
	dir, err := d.DNSDir()
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dns dir: %v %v", fi, err)
	}
	if changed, err := d.WriteDNSFile("corefile", []byte("a")); err != nil || !changed {
		t.Errorf("first write: %v %v", changed, err)
	}
	if changed, _ := d.WriteDNSFile("corefile", []byte("a")); changed {
		t.Error("the same content is a change")
	}
	if changed, _ := d.WriteDNSFile("corefile", []byte("b")); !changed {
		t.Error("new content is not a change")
	}
	for _, bad := range []string{"../x", "Corefile", ".hidden"} {
		if _, err := d.WriteDNSFile(bad, nil); err == nil {
			t.Errorf("accepted name %q", bad)
		}
	}
	d.WriteDNSFile("hosts-1", []byte("x"))
	if err := d.PruneDNSFiles([]string{"corefile"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hosts-1")); !os.IsNotExist(err) {
		t.Error("prune left hosts-1")
	}

	// In place: the inode stays, and shorter content leaves no tail.
	p, err := d.WriteResolvFile("resolv-1", []byte("nameserver 192.168.65.10\n"))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(p)
	if _, err := d.WriteResolvFile("resolv-1", []byte("nameserver 192.168.65.4\n")); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if b, _ := os.ReadFile(p); string(b) != "nameserver 192.168.65.4\n" || !os.SameFile(before, after) {
		t.Errorf("in place: %q same=%v", b, os.SameFile(before, after))
	}
	if _, err := d.WriteResolvFile("hosts-1", nil); err == nil {
		t.Error("WriteResolvFile accepted another prefix")
	}
	os.Symlink("/etc/passwd", filepath.Join(filepath.Dir(p), "resolv-2"))
	if _, err := d.WriteResolvFile("resolv-2", []byte("x")); err == nil {
		t.Error("WriteResolvFile followed a symlink")
	}

	os.WriteFile(filepath.Join(dir, ".tmp-0123"), nil, 0o600) // a write that did not complete
	if err := d.RemoveDNSFiles(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the dns dir stays")
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Error("a resolv file stays")
	}
	if err := d.RemoveDNSFiles(); err != nil {
		t.Errorf("second remove: %v", err)
	}
}

func TestDNSDirSymlink(t *testing.T) {
	r, _ := newRoot(t)
	d, _ := r.Project("/src/app", "app")
	defer d.Close()
	dir, _ := d.DNSDir()
	os.Remove(dir)
	os.Symlink(t.TempDir(), dir)
	if _, err := d.WriteDNSFile("corefile", []byte("a")); err == nil {
		t.Error("wrote through a symlinked dns dir")
	}
}

func TestPruneResolvFiles(t *testing.T) {
	r, _ := newRoot(t)
	d, _ := r.Project("/src/app", "app")
	defer d.Close()
	a, _ := d.WriteResolvFile("resolv-a", []byte("nameserver 192.168.64.2\n"))
	b, _ := d.WriteResolvFile("resolv-b", []byte("nameserver 192.168.65.2\n"))
	if err := d.PruneResolvFiles([]string{"/other/form/" + filepath.Base(a)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a); err != nil {
		t.Error("a mounted resolv file was removed")
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Error("an unused resolv file stays")
	}
}

// Open removes stale files of all projects, not only of the project that opens (SECURITY.md §3).
func TestOpenRemovesStaleFilesOfAllProjects(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.Project("/src/other", "other")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * StaleAge)
	for _, n := range []string{"env-old", "env-new"} {
		d.root.WriteFile(n, []byte("x"), 0o600)
	}
	d.root.Chtimes("env-old", old, old)
	d.Close()
	r.Close()
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	p := filepath.Join(dir, "projects", ProjectID("/src/other", "other"))
	if _, err := os.Lstat(filepath.Join(p, "env-old")); err == nil {
		t.Error("env-old of another project stays")
	}
	if _, err := os.Lstat(filepath.Join(p, "env-new")); err != nil {
		t.Errorf("env-new was removed: %v", err)
	}
}

// The sweep at Open touches only real project directories: not a symlink to another directory, not
// a directory with another name, and not a file.
func TestOpenStaleSweepSkips(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	old := time.Now().Add(-2 * StaleAge)
	outside := t.TempDir()
	other := filepath.Join(dir, "projects", "not-a-project")
	for _, d := range []string{outside, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(d, "env-old")
		os.WriteFile(f, []byte("x"), 0o600)
		os.Chtimes(f, old, old)
	}
	link := filepath.Join(dir, "projects", ProjectID("/src/l", "l"))
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "projects", ProjectID("/src/f", "f"))
	os.WriteFile(file, []byte("x"), 0o600)
	os.Chtimes(file, old, old)
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	for _, f := range []string{filepath.Join(outside, "env-old"), filepath.Join(other, "env-old"), file} {
		if _, err := os.Lstat(f); err != nil {
			t.Errorf("%s was removed: %v", f, err)
		}
	}
}
