// Package plugin registers this binary as the `container` CLI plugin "compose", and removes it
// (SECURITY.md §6). It needs root. It writes only below <libexec>/container-plugins/compose.
package plugin

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

//go:embed config.toml
var manifest []byte

const (
	// LibexecDir is the parent of the plugin directory of the runtime (APPLE_CONTAINER.md §1).
	LibexecDir = "/usr/local/libexec"
	pluginsDir = "container-plugins"
	dir        = pluginsDir + "/compose"
	binDir     = dir + "/bin"
	binName    = "compose"
	// The binary is about 7 MiB. The limit stops a read of a very large file into memory.
	maxBinary = 256 << 20
)

// ErrNotRoot tells that the command must run as root.
var ErrNotRoot = errors.New("this command changes a directory that root owns, so it needs an administrator")

// Installer holds what the commands get from outside. Tests replace it.
type Installer struct {
	Libexec    string // LibexecDir
	UID, GID   int    // the owner of the files: root and wheel
	Geteuid    func() int
	Executable func() (string, error)
	SudoUID    int // the user that started sudo (SUDO_UID), or -1
	// top ends the check of the directories above Libexec. Empty means "/". Only tests set it: the
	// temporary directory of a test is below a directory that all users can write to.
	top string
}

func Default() Installer {
	sudoUID, err := strconv.Atoi(os.Getenv("SUDO_UID"))
	if err != nil {
		sudoUID = -1
	}
	return Installer{Libexec: LibexecDir, Geteuid: os.Geteuid, Executable: os.Executable, SudoUID: sudoUID}
}

// PluginDir is the directory of the plugin, for messages.
func (in Installer) PluginDir() string { return filepath.Join(in.Libexec, dir) }

func (in Installer) pluginBinary() string { return filepath.Join(in.Libexec, binDir, binName) }

// Install copies this binary and the manifest into the plugin directory. Root owns them. The warnings
// tell when another user could have changed this binary before the copy.
func (in Installer) Install() (warnings []string, err error) {
	if in.Geteuid() != 0 {
		return nil, ErrNotRoot
	}
	src, warnings, err := in.readSelf()
	if err != nil {
		return nil, err
	}
	r, err := in.openLibexec()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	for _, d := range []string{pluginsDir, dir, binDir} {
		if err := in.ensureDir(r, d); err != nil {
			return nil, err
		}
	}
	// A kill (SIGKILL, SIGHUP) during an earlier install can leave temporary files.
	for _, d := range []string{dir, binDir} {
		if err := removeTemp(r, d); err != nil {
			return nil, err
		}
	}
	// The binary first: an upgrade never gives a new manifest with an old binary.
	if err := in.writeFile(r, path.Join(binDir, binName), src, 0o755); err != nil {
		return nil, err
	}
	return warnings, in.writeFile(r, path.Join(dir, "config.toml"), manifest, 0o644)
}

var tempName = regexp.MustCompile(`^\.tmp-[0-9a-f]{16}$`)

func removeTemp(r *os.Root, d string) error {
	f, err := r.Open(d)
	if err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return err
	}
	for _, n := range names {
		if !tempName.MatchString(n) {
			continue
		}
		// Remove only a regular file: Root.Remove also removes an empty directory.
		if fi, err := r.Lstat(path.Join(d, n)); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if err := r.Remove(path.Join(d, n)); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall removes the plugin directory. It tells false if the plugin was not registered.
func (in Installer) Uninstall() (bool, error) {
	if in.Geteuid() != 0 {
		return false, ErrNotRoot
	}
	r, err := in.openLibexec()
	if err != nil {
		return false, err
	}
	defer r.Close()
	if fi, err := r.Lstat(pluginsDir); err == nil {
		if err := in.checkDir(filepath.Join(in.Libexec, pluginsDir), fi); err != nil {
			return false, err
		}
	}
	fi, err := r.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A symlink here could point to another directory. Remove only a real directory.
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a directory; remove it yourself", strconv.Quote(in.PluginDir()))
	}
	return true, r.RemoveAll(dir)
}

// Differs tells whether a registered plugin is a different binary from this one. It tells false if
// no plugin is registered or a file cannot be read.
func (in Installer) Differs() bool {
	self, err := in.Executable()
	if err != nil {
		return false
	}
	a, errA := fileHash(self)
	b, errB := fileHash(in.pluginBinary())
	return errA == nil && errB == nil && !bytes.Equal(a, b)
}

// Command is the command line that does sub ("install" or "uninstall") as root. The path is quoted for
// a POSIX shell, because the user can paste the line.
func (in Installer) Command(sub string) string {
	exe, err := in.Executable()
	switch {
	case err != nil || !printable.MatchString(exe):
		exe = "container-compose"
	case !safeWord.MatchString(exe):
		exe = "'" + strings.ReplaceAll(exe, "'", `'\''`) + "'"
	}
	return "sudo " + exe + " plugin " + sub
}

var (
	safeWord  = regexp.MustCompile(`^[A-Za-z0-9/._+-]+$`)
	printable = regexp.MustCompile(`^[\x20-\x7e]+$`)
)

// readSelf reads this binary. Each user that can write to the file or to a directory above it can
// change the file before the read; root then owns the copy. Thus it gives warnings (SECURITY.md §6).
func (in Installer) readSelf() ([]byte, []string, error) {
	exe, err := in.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("cannot find this binary: %w", err)
	}
	warnings := in.sourceWarnings(exe)
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, nil, fmt.Errorf("cannot find this binary: %w", err)
	}
	data, err := readMachO(exe)
	return data, warnings, err
}

// Chain gives p, each directory above it, and the same for the target of each symlink on the way, one
// step at a time. The owner of each of them can change what p names.
func Chain(p string) []string {
	starts := []string{filepath.Clean(p)}
	var paths []string
	seen := map[string]bool{}
	for i := 0; i < len(starts) && i < 64; i++ {
		for q := starts[i]; !seen[q]; q = filepath.Dir(q) {
			seen[q] = true
			paths = append(paths, q)
			if target, err := os.Readlink(q); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(q), target)
				}
				starts = append(starts, filepath.Clean(target))
			}
		}
	}
	return paths
}

// sourceWarnings gives one phrase for each reason, with all paths of that reason. A user that can
// write to a directory above the binary can rename a directory below it and put another in its place.
func (in Installer) sourceWarnings(exe string) []string {
	var order []string
	paths := map[string][]string{}
	add := func(reason, p string) {
		if paths[reason] == nil {
			order = append(order, reason)
		}
		paths[reason] = append(paths[reason], strconv.Quote(p))
	}
	for _, p := range Chain(exe) {
		if in.top != "" && p != in.top && !strings.HasPrefix(p, in.top+string(filepath.Separator)) {
			continue
		}
		fi, err := os.Lstat(p)
		if err != nil {
			add("the tool cannot examine", p)
			continue
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			continue // Chain gives the directory that holds the link and the target of the link
		}
		perm := fi.Mode().Perm()
		if fi.IsDir() && fi.Mode()&fs.ModeSticky != 0 {
			perm &^= 0o022 // in a sticky directory, only the owner of a file can rename or remove it
		}
		switch {
		case perm&0o002 != 0:
			add("all users can write to", p)
		case perm&0o020 != 0:
			add("users in the group can write to", p)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != in.SudoUID && int(st.Uid) != in.UID {
			add(fmt.Sprintf("the user with uid %d owns", st.Uid), p)
		}
	}
	out := make([]string, 0, len(order))
	for _, r := range order {
		out = append(out, r+" "+joinAnd(paths[r]))
	}
	return out
}

func joinAnd(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func readMachO(exe string) ([]byte, error) {
	f, err := openRegular(exe)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || fi.Size() > maxBinary {
		return nil, fmt.Errorf("%s is not a file of a usual size", strconv.Quote(exe))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBinary+1))
	if err != nil {
		return nil, err
	}
	// MH_MAGIC_64, little-endian: a 64-bit Mach-O executable.
	if len(data) > maxBinary || !bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe}) {
		return nil, fmt.Errorf("%s is not a 64-bit Mach-O executable", strconv.Quote(exe))
	}
	return data, nil
}

// openLibexec opens the libexec directory after a check of it and each directory above it. Only
// root (or the test owner) can then change the directories that the command uses.
func (in Installer) openLibexec() (*os.Root, error) {
	if !filepath.IsAbs(in.Libexec) {
		return nil, fmt.Errorf("%s is not an absolute path", strconv.Quote(in.Libexec))
	}
	var checked fs.FileInfo
	for p := filepath.Clean(in.Libexec); ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if err := in.checkDir(p, fi); err != nil {
			return nil, err
		}
		if checked == nil {
			checked = fi
		}
		if p == filepath.Dir(p) || p == in.top {
			break
		}
	}
	r, err := os.OpenRoot(in.Libexec)
	if err != nil {
		return nil, err
	}
	// Only root can change these directories, so this cannot fail; it is defence in depth.
	if fi, err := r.Stat("."); err != nil || !os.SameFile(fi, checked) {
		r.Close()
		return nil, fmt.Errorf("%s changed while the command examined it", strconv.Quote(in.Libexec))
	} else if err := in.checkDir(in.Libexec, fi); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// checkDir accepts a real directory that root (or the test owner) owns and that only its owner can
// change.
func (in Installer) checkDir(p string, fi fs.FileInfo) error {
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (a symlink is not permitted); the plugin is not safe there", strconv.Quote(p))
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("group or others can write to %s (mode %v); the plugin is not safe there", strconv.Quote(p), fi.Mode().Perm())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || (st.Uid != 0 && int(st.Uid) != in.UID) {
		return fmt.Errorf("root does not own %s; the plugin is not safe there", strconv.Quote(p))
	}
	return nil
}

func (in Installer) ensureDir(r *os.Root, name string) error {
	if _, err := r.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		if err := r.Mkdir(name, 0o755); err != nil {
			return err
		}
		// Mkdir applies the umask, and root makes the directory as root:wheel only if UID is 0.
		if err := r.Lchown(name, in.UID, in.GID); err != nil {
			return err
		}
		if err := r.Chmod(name, 0o755); err != nil {
			return err
		}
	}
	fi, err := r.Lstat(name)
	if err != nil {
		return err
	}
	return in.checkDir(filepath.Join(in.Libexec, name), fi)
}

// writeFile writes a new file and renames it over the old one, so the runtime never sees half a file.
func (in Installer) writeFile(r *os.Root, name string, data []byte, mode fs.FileMode) (err error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), ".tmp-"+hex.EncodeToString(b[:]))
	f, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			r.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Chown(in.UID, in.GID); err != nil {
		return err
	}
	if err = f.Chmod(mode); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = r.Rename(tmp, name); err != nil {
		return err
	}
	// fsync of the directory makes the rename durable.
	d, err := r.Open(path.Dir(name))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// openRegular opens a regular file. O_NONBLOCK makes sure that the open of a FIFO does not wait for a
// writer; the type check is on the open file, so a change of the path after the check has no effect.
func openRegular(p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", strconv.Quote(p))
	}
	return f, nil
}

func fileHash(p string) ([]byte, error) {
	f, err := openRegular(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, maxBinary)); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}
