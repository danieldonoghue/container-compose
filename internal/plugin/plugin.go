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
	// The binary first: if the manifest write then fails, the plugin is still complete.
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
		if tempName.MatchString(n) {
			if err := r.Remove(path.Join(d, n)); err != nil {
				return err
			}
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
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, nil, fmt.Errorf("cannot find this binary: %w", err)
	}
	warnings := in.sourceWarnings(exe)
	data, err := readMachO(exe)
	return data, warnings, err
}

func (in Installer) sourceWarnings(exe string) []string {
	var out []string
	for p := exe; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			break
		}
		perm := fi.Mode().Perm()
		if fi.IsDir() && fi.Mode()&fs.ModeSticky != 0 {
			perm &^= 0o002 // others can add files to a sticky directory, but not rename files of others
		}
		who := ""
		switch {
		case perm&0o002 != 0:
			who = "all users"
		case perm&0o020 != 0:
			who = "the group"
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != in.SudoUID && int(st.Uid) != in.UID {
			who = fmt.Sprintf("the user with uid %d", st.Uid)
		}
		if who != "" {
			out = append(out, fmt.Sprintf("%s can write to %s, so another user could have changed this binary before the copy", who, strconv.Quote(p)))
		}
		if p == filepath.Dir(p) || p == in.top {
			break
		}
	}
	return out
}

func readMachO(exe string) ([]byte, error) {
	// An open of a FIFO waits for a writer, so examine the type first.
	if fi, err := os.Stat(exe); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", strconv.Quote(exe))
	}
	f, err := os.Open(exe)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxBinary {
		return nil, fmt.Errorf("%s is not a regular file of a usual size", strconv.Quote(exe))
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

func fileHash(p string) ([]byte, error) {
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", strconv.Quote(p))
	}
	f, err := os.Open(p)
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
