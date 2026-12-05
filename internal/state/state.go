// Package state holds the state directory of the user and writes files in it safely (SECURITY.md §3).
// All file operations below the root go through os.Root.
package state

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const dirName = "container-compose"

func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, dirName), nil
}

type Root struct {
	root *os.Root
	path string
}

// Open makes the state root if it does not exist, then examines it. It must be a directory that the
// current user owns, not a symlink, and the group and others must not have write permission.
func Open(dir string) (*Root, error) {
	if dir == "" {
		d, err := DefaultDir()
		if err != nil {
			return nil, err
		}
		dir = d
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("state directory %s must be an absolute path", strconv.Quote(dir))
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	before, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if err := checkDir(dir, before); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// The directory can change between Lstat and OpenRoot. Examine the directory that we opened.
	after, err := r.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		r.Close()
		return nil, fmt.Errorf("state directory %s changed while it was opened", strconv.Quote(dir))
	}
	root := &Root{root: r, path: dir}
	root.removeStaleAll()
	return root, nil
}

// removeStaleAll applies removeStale to each project directory, so a file that a stopped process left
// does not wait for the next use of its project (SECURITY.md §3).
func (r *Root) removeStaleAll() {
	f, err := r.root.Open("projects")
	if err != nil {
		return
	}
	names, _ := f.Readdirnames(-1)
	f.Close()
	for _, n := range names {
		p := filepath.Join("projects", n)
		if fi, err := r.root.Lstat(p); err != nil || !reProjectID.MatchString(n) || !fi.IsDir() {
			continue
		}
		if sub, err := r.root.OpenRoot(p); err == nil {
			(&Dir{root: sub}).removeStale()
			sub.Close()
		}
	}
}

func checkDir(name string, fi fs.FileInfo) error {
	q := strconv.Quote(name)
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("state directory %s is a symlink", q)
	case !fi.IsDir():
		return fmt.Errorf("state directory %s is not a directory", q)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("state directory %s: group or others can write to it (mode %v)", q, fi.Mode().Perm())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("state directory %s: the current user does not own it", q)
	}
	return nil
}

func (r *Root) Path() string { return r.path }

func (r *Root) Close() error { return r.root.Close() }

// ProjectID gives the directory name of a project. No string from a Compose file becomes a path.
func ProjectID(canonicalDir, project string) string {
	sum := sha256.Sum256([]byte("v1\x00" + canonicalDir + "\x00" + project))
	return hex.EncodeToString(sum[:])[:32]
}

type Dir struct {
	root *os.Root
	path string
}

// Project opens projects/<id>/ and makes it if it does not exist.
func (r *Root) Project(canonicalDir, project string) (*Dir, error) {
	return r.open(ProjectID(canonicalDir, project), true)
}

var reProjectID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ExistingProject opens the directory of a project ID from a label (down -p without a Compose file). It
// gives fs.ErrNotExist if the directory does not exist.
func (r *Root) ExistingProject(id string) (*Dir, error) {
	if !reProjectID.MatchString(id) {
		return nil, fmt.Errorf("invalid project ID %s", strconv.Quote(id))
	}
	return r.open(id, false)
}

func (r *Root) open(id string, create bool) (*Dir, error) {
	for _, p := range []string{"projects", filepath.Join("projects", id)} {
		if create {
			if err := r.root.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
		}
		fi, err := r.root.Lstat(p)
		if err != nil {
			return nil, err
		}
		if err := checkDir(filepath.Join(r.path, p), fi); err != nil {
			return nil, err
		}
	}
	sub, err := r.root.OpenRoot(filepath.Join("projects", id))
	if err != nil {
		return nil, err
	}
	d := &Dir{root: sub, path: filepath.Join(r.path, "projects", id)}
	d.removeStale()
	return d, nil
}

// StaleAge: an env file, an image tar or a temporary file of this age is from a process that stopped
// before it removed the file. The normal use of each is a few seconds or minutes.
const StaleAge = time.Hour

// removeStale removes such files. A failure is not an error: the next open tries again.
func (d *Dir) removeStale() {
	f, err := d.root.Open(".")
	if err != nil {
		return
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	for _, n := range names {
		if !strings.HasPrefix(n, "env-") && !strings.HasPrefix(n, "image-") && !strings.HasPrefix(n, ".tmp-") {
			continue
		}
		if fi, err := d.root.Lstat(n); err == nil && time.Since(fi.ModTime()) > StaleAge {
			d.root.Remove(n)
		}
	}
}

func (d *Dir) Close() error { return d.root.Close() }

// Our file names: lowercase letters, digits and '-', for example "hosts-<sha256>".
var reFileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

func checkName(name string) error {
	if !reFileName.MatchString(name) {
		return fmt.Errorf("invalid state file name %s", strconv.Quote(name))
	}
	return nil
}

// WriteFile writes a new temporary file with O_EXCL|O_NOFOLLOW, syncs it, and renames it over name.
// If name is a symlink, the rename replaces the link and not its target.
func (d *Dir) WriteFile(name string, data []byte, perm fs.FileMode) error {
	return writeFile(d.root, name, data, perm)
}

func writeFile(root *os.Root, name string, data []byte, perm fs.FileMode) error {
	if err := checkName(name); err != nil {
		return err
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := ".tmp-" + hex.EncodeToString(rnd[:])
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			root.Remove(tmp)
		}
	}()
	// Chmod after the create, because the umask changes the mode of OpenFile.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		return err
	}
	ok = true
	return nil
}

// WriteEnvFile writes environment values for one `container create`, with mode 0600 and a random
// name. A name from a hash of the content could help to guess a weak secret. The caller calls remove
// after the create.
func (d *Dir) WriteEnvFile(data []byte) (path string, remove func() error, err error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", nil, err
	}
	name := "env-" + hex.EncodeToString(rnd[:])
	if err := d.WriteFile(name, data, 0o600); err != nil {
		return "", nil, err
	}
	return filepath.Join(d.path, name), func() error { return d.root.Remove(name) }, nil
}

// WriteHostsFile writes a hosts file with mode 0644 (the container reads it) and a name from the
// sha256 of its content. It never writes a file again that exists: a container can mount it, and a
// rename would break that mount (APPLE_CONTAINER.md §4).
func (d *Dir) WriteHostsFile(content []byte) (path, hash string, err error) {
	sum := sha256.Sum256(content)
	hash = hex.EncodeToString(sum[:])
	name := "hosts-" + hash
	fi, err := d.root.Lstat(name)
	switch {
	case err == nil && fi.Mode().IsRegular():
	case err == nil:
		return "", "", fmt.Errorf("state file %s is not a regular file", strconv.Quote(name))
	case errors.Is(err, fs.ErrNotExist):
		if err := d.WriteFile(name, content, 0o644); err != nil {
			return "", "", err
		}
	default:
		return "", "", err
	}
	return filepath.Join(d.path, name), hash, nil
}

// RemoveHostsFiles removes each hosts file whose hash is not in keep.
func (d *Dir) RemoveHostsFiles(keep map[string]bool) error { return d.removeUnused("hosts-", keep) }

// RemoveImageChecks removes each image check cache file whose digest (hex) is not in keep.
func (d *Dir) RemoveImageChecks(keep map[string]bool) error { return d.removeUnused("imagehc-", keep) }

// removeUnused removes only names with our own pattern (SECURITY.md §3).
func (d *Dir) removeUnused(prefix string, keep map[string]bool) error {
	return removeUnused(d.root, prefix, keep)
}

func removeUnused(root *os.Root, prefix string, keep map[string]bool) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range names {
		key, ok := strings.CutPrefix(n, prefix)
		if !ok || keep[key] || checkName(n) != nil {
			continue
		}
		if err := root.Remove(n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// TempFile gives a path for a file that another process writes (container image save), a function
// that opens it through the root, and a function that removes it.
func (d *Dir) TempFile() (path string, open func() (io.ReadCloser, error), remove func(), err error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", nil, nil, err
	}
	name := "image-" + hex.EncodeToString(rnd[:])
	open = func() (io.ReadCloser, error) {
		// The file must be a regular file. A symlink must not send the read elsewhere.
		fi, err := d.root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("state file %s is not a regular file", strconv.Quote(name))
		}
		return d.root.Open(name)
	}
	return filepath.Join(d.path, name), open, func() { d.root.Remove(name) }, nil
}

// WriteSecretFile writes the value of a secret or a config (from environment or content). The name is
// an HMAC of the value with a random key of the project, so the same value gives the same file (no new
// container at each up), and the name does not help to guess a weak secret. Mode 0600: a file bind
// mount does not keep the host permissions, so each user in the container can read it anyway.
func (d *Dir) WriteSecretFile(content []byte) (string, error) {
	key, err := d.hmacKey()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(content)
	name := "secret-" + hex.EncodeToString(mac.Sum(nil))
	if fi, err := d.root.Lstat(name); err == nil {
		if !fi.Mode().IsRegular() {
			return "", fmt.Errorf("state file %s is not a regular file", strconv.Quote(name))
		}
	} else if err := d.WriteFile(name, content, 0o600); err != nil {
		return "", err
	}
	return filepath.Join(d.path, name), nil
}

// RemoveSecretFiles removes the written values of secrets and configs, but not a file whose name is
// the last element of a path in inUse (the mount sources of containers). The name is enough: the
// runtime can give another form of the path. down gives nil.
func (d *Dir) RemoveSecretFiles(inUse []string) error {
	keep := map[string]bool{}
	for _, p := range inUse {
		if k, ok := strings.CutPrefix(filepath.Base(p), "secret-"); ok {
			keep[k] = true
		}
	}
	return d.removeUnused("secret-", keep)
}

func (d *Dir) hmacKey() ([]byte, error) {
	key, err := d.root.ReadFile("hmac-key")
	if err == nil && len(key) == 32 {
		return key, nil
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := d.WriteFile("hmac-key", key, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func (d *Dir) ReadFile(name string) ([]byte, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	return d.root.ReadFile(name)
}

func (d *Dir) Remove(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return d.root.Remove(name)
}

// dnsDir is the directory that the DNS container mounts (DESIGN.md §8). It holds only generated files
// with names from our own pattern, and no secret.
const dnsDir = "dns"

// DNSDir makes the DNS directory if it does not exist and gives its path.
func (d *Dir) DNSDir() (string, error) {
	r, err := d.openDNS(true)
	if err != nil {
		return "", err
	}
	r.Close()
	return filepath.Join(d.path, dnsDir), nil
}

func (d *Dir) openDNS(create bool) (*os.Root, error) {
	if create {
		if err := d.root.Mkdir(dnsDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	before, err := d.root.Lstat(dnsDir)
	if err != nil {
		return nil, err
	}
	if err := checkDir(filepath.Join(d.path, dnsDir), before); err != nil {
		return nil, err
	}
	r, err := d.root.OpenRoot(dnsDir)
	if err != nil {
		return nil, err
	}
	if after, err := r.Stat("."); err != nil || !os.SameFile(before, after) {
		r.Close()
		return nil, fmt.Errorf("state directory %s changed while it was opened", strconv.Quote(dnsDir))
	}
	return r, nil
}

// WriteDNSFile writes a file in the DNS directory with an atomic rename, which the directory mount
// shows (APPLE_CONTAINER.md §4). It writes only if the content changed, and tells if it did.
func (d *Dir) WriteDNSFile(name string, content []byte) (bool, error) {
	r, err := d.openDNS(true)
	if err != nil {
		return false, err
	}
	defer r.Close()
	if err := checkName(name); err != nil {
		return false, err
	}
	if fi, err := r.Lstat(name); err == nil && fi.Mode().IsRegular() {
		if old, err := r.ReadFile(name); err == nil && bytes.Equal(old, content) {
			return false, nil
		}
	}
	return true, writeFile(r, name, content, 0o644)
}

// PruneDNSFiles removes the files of the DNS directory whose names are not in keep.
func (d *Dir) PruneDNSFiles(keep []string) error {
	r, err := d.openDNS(false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	k := map[string]bool{}
	for _, n := range keep {
		k[n] = true
	}
	// A temporary file of a write that did not complete would keep the directory from removal.
	f, err := r.Open(".")
	if err != nil {
		return err
	}
	names, _ := f.Readdirnames(-1)
	f.Close()
	for _, n := range names {
		if strings.HasPrefix(n, ".tmp-") {
			r.Remove(n)
		}
	}
	return removeUnused(r, "", k)
}

// WriteResolvFile writes a resolv-<hash> file in place, and gives its path. A container mounts it as
// one file, and a rename would break that mount (APPLE_CONTAINER.md §4). The write comes before the
// truncate, so a reader never sees an empty file.
func (d *Dir) WriteResolvFile(name string, content []byte) (string, error) {
	if err := checkName(name); err != nil || !strings.HasPrefix(name, "resolv-") {
		return "", fmt.Errorf("invalid resolv file name %s", strconv.Quote(name))
	}
	f, err := d.root.OpenFile(name, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("state file %s is not a regular file", strconv.Quote(name))
	}
	path := filepath.Join(d.path, name)
	if old, err := io.ReadAll(f); err == nil && bytes.Equal(old, content) {
		return path, nil
	}
	if _, err := f.WriteAt(content, 0); err != nil {
		return "", err
	}
	if err := f.Truncate(int64(len(content))); err != nil {
		return "", err
	}
	return path, f.Close()
}

// RemoveDNSFiles removes the DNS directory and the resolv files (down).
func (d *Dir) RemoveDNSFiles() error {
	err := d.PruneDNSFiles(nil)
	if err == nil {
		if err = d.root.Remove(dnsDir); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	return errors.Join(err, d.removeUnused("resolv-", nil))
}

// PruneResolvFiles removes each resolv file whose name is not the last element of a path in inUse
// (the mount sources of containers). A mounted file must stay: the container reads it.
func (d *Dir) PruneResolvFiles(inUse []string) error {
	keep := map[string]bool{}
	for _, p := range inUse {
		if k, ok := strings.CutPrefix(filepath.Base(p), "resolv-"); ok {
			keep[k] = true
		}
	}
	return d.removeUnused("resolv-", keep)
}
