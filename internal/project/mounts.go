package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

const (
	MountBind   = "bind"
	MountVolume = "volume"
	MountTmpfs  = "tmpfs"
)

// Mount: Source is the resolved host path (bind) or the final volume name (volume).
type Mount struct {
	Type     string `json:"type"`
	Source   string `json:"source,omitempty"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Volume is a named volume of the project. The tool never makes or deletes an external volume.
type Volume struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	External bool   `json:"external,omitempty"`
}

// sensitivePaths below the home directory (SECURITY.md T8). The home directory itself, each
// directory above it, "/" and /var/run are also sensitive.
var sensitiveInHome = []string{".ssh", ".gnupg", ".aws", ".config/gcloud", ".config/gh", ".kube", ".docker",
	".netrc", ".password-store", "Library/Keychains", "Library/Application Support/container-compose",
	"Library/Application Support/com.apple.container"} // the data of the runtime, with all volumes

type mountContext struct {
	project        string
	projectDir     string // canonical
	home           string // canonical
	allowSensitive bool
	allowOutside   bool
	allowSSHAgent  bool
	volumes        map[string]types.VolumeConfig
	networks       map[string]Network
}

func (mc mountContext) normalise(v types.ServiceVolumeConfig, find func(Severity, string, string)) (Mount, bool, error) {
	if err := validate.ContainerPath(v.Target); err != nil {
		return Mount{}, false, err
	}
	if strings.ContainsRune(v.Target, ':') {
		return Mount{}, false, Errorf("mount target %s contains ':'", strconv.Quote(v.Target))
	}
	m := Mount{Type: v.Type, Target: v.Target, ReadOnly: v.ReadOnly}
	switch v.Type {
	case types.VolumeTypeVolume:
		if v.Source == "" {
			find(Failure, "volumes", fmt.Sprintf("%s: an anonymous volume is not supported; give the volume a name", strconv.Quote(v.Target)))
			return Mount{}, false, nil
		}
		vc, ok := mc.volumes[v.Source]
		if !ok {
			return Mount{}, false, Errorf("volume %s is not in the top-level volumes", strconv.Quote(v.Source))
		}
		if err := validate.VolumeName(vc.Name); err != nil {
			return Mount{}, false, err
		}
		m.Source = vc.Name
		if v.Volume != nil {
			if v.Volume.NoCopy || v.Volume.Subpath != "" {
				find(Failure, "volumes", fmt.Sprintf("%s: nocopy and subpath are not supported", strconv.Quote(v.Target)))
				return Mount{}, false, nil
			}
			if len(v.Volume.Labels) > 0 {
				find(Warning, "volumes", fmt.Sprintf("%s: volume labels in a service are not supported", strconv.Quote(v.Target)))
			}
		}
	case types.VolumeTypeBind:
		src, err := mc.checkBind(v.Source, find)
		if err != nil || src == "" {
			return Mount{}, false, err
		}
		m.Source = src
		if v.Bind != nil && (v.Bind.Propagation != "" || v.Bind.Recursive != "") {
			find(Warning, "volumes", fmt.Sprintf("%s: propagation and recursive are not supported", strconv.Quote(v.Target)))
		}
	case types.VolumeTypeTmpfs:
		if v.ReadOnly {
			find(Failure, "volumes", fmt.Sprintf("%s: a read-only tmpfs is not supported", strconv.Quote(v.Target)))
			return Mount{}, false, nil
		}
		if v.Tmpfs != nil && (v.Tmpfs.Size != 0 || v.Tmpfs.Mode != 0) {
			find(Warning, "volumes", fmt.Sprintf("%s: tmpfs size and mode are not supported; the runtime uses its defaults", strconv.Quote(v.Target)))
		}
	default:
		find(Failure, "volumes", fmt.Sprintf("%s: mount type %s is not supported", strconv.Quote(v.Target), strconv.Quote(v.Type)))
		return Mount{}, false, nil
	}
	return m, true, nil
}

// checkBind gives the resolved source path, or "" after a finding. compose-go made the path
// absolute. The tool mounts the resolved path, so a later change of a symlink has no effect.
func (mc mountContext) checkBind(source string, find func(Severity, string, string)) (string, error) {
	q := strconv.Quote(source)
	resolved, err := filepath.EvalSymlinks(source)
	if errors.Is(err, fs.ErrNotExist) {
		// Docker makes a missing directory. The tool never makes host directories for a file that it
		// does not trust.
		find(Failure, "volumes", fmt.Sprintf("bind source %s does not exist; make it first", q))
		return "", nil
	}
	if err != nil {
		return "", Errorf("bind source %s: %s", q, quoteMsg(err.Error()))
	}
	if strings.ContainsRune(resolved, ':') {
		find(Failure, "volumes", fmt.Sprintf("bind source %s contains ':', which the runtime cannot mount", strconv.Quote(resolved)))
		return "", nil
	}
	if err := mc.checkHostPath("bind source", q, resolved, "volumes", find); err != nil {
		return "", err
	}
	return resolved, nil
}

// checkHostPath applies T8 to a resolved host path that goes into a container or an image: a path
// outside the project needs --allow-outside-mounts, a sensitive path needs --allow-sensitive-mounts.
func (mc mountContext) checkHostPath(what, q, resolved, area string, find func(Severity, string, string)) error {
	r := strconv.Quote(resolved)
	if why := mc.sensitive(resolved); why != "" {
		if !mc.allowSensitive {
			return Errorf("%s %s (%s) is %s; use --allow-sensitive-mounts if you trust this file", what, q, r, why)
		}
		find(Warning, area, fmt.Sprintf("%s %s is %s (allowed with --allow-sensitive-mounts)", what, r, why))
		return nil
	}
	if sameOrBelow(mc.projectDir, resolved) {
		return nil
	}
	if !mc.allowOutside {
		return Errorf("%s %s (%s) is outside the project directory; use --allow-outside-mounts if you trust this file", what, q, r)
	}
	find(Warning, area, fmt.Sprintf("%s %s is outside the project directory (allowed with --allow-outside-mounts)", what, r))
	return nil
}

func (mc mountContext) sensitive(p string) string {
	switch {
	case p == "/" || sameFile(p, "/"):
		return "the root directory"
	case contains(p, mc.home):
		return "your home directory or a directory above it"
	case sameOrBelow("/var/run", p) || sameOrBelow("/private/var/run", p):
		return "below /var/run"
	case contains(p, "/private/var/run"):
		return "a directory that contains /var/run"
	case within("/.vol", p):
		// /.vol/<device>/<inode> names each directory of a volume by its inode, past the checks above.
		return "below /.vol"
	}
	for _, d := range sensitiveInHome {
		if sameOrBelow(filepath.Join(mc.home, d), p) {
			return "below ~/" + d
		}
	}
	// A directory that contains a sensitive directory, for example ~/.config or ~/Library.
	for _, d := range sensitiveInHome {
		if contains(p, filepath.Join(mc.home, d)) {
			return "a directory that contains ~/" + d
		}
	}
	return ""
}

// dataVolume is the APFS firmlink root: /System/Volumes/Data/Users/x is /Users/x.
const dataVolume = "/System/Volumes/Data"

// contains reports whether dir is p or a directory above p, also through the firmlink root: the walk
// up from /Users/x never meets /System/Volumes/Data.
func contains(dir, p string) bool {
	if sameOrBelow(dir, p) {
		return true
	}
	alias := dataVolume + p
	if _, err := os.Lstat(alias); err == nil {
		return sameOrBelow(dir, alias)
	}
	return false
}

// sameOrBelow reports whether p is dir or below dir. It compares the strings and also the file
// identity of p and each directory above it: an APFS firmlink (/System/Volumes/Data/...) or other
// letter case gives a different string for the same directory.
func sameOrBelow(dir, p string) bool {
	if within(dir, p) {
		return true
	}
	di, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for q := p; ; q = filepath.Dir(q) {
		if fi, err := os.Stat(q); err == nil && os.SameFile(di, fi) {
			return true
		}
		if q == filepath.Dir(q) {
			return false
		}
	}
}

func sameFile(a, b string) bool {
	ai, err1 := os.Stat(a)
	bi, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(ai, bi)
}

// within reports whether p is dir or below dir. Both are clean absolute paths.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// tmpfsMounts changes the service setting `tmpfs` ("path[:options]") into mounts.
func tmpfsMounts(entries []string, find func(Severity, string, string)) ([]Mount, error) {
	var out []Mount
	for _, e := range entries {
		target, opts, _ := strings.Cut(e, ":")
		if err := validate.ContainerPath(target); err != nil {
			return nil, err
		}
		if opts != "" {
			find(Warning, "tmpfs", fmt.Sprintf("%s: options are not supported; the runtime uses its defaults", strconv.Quote(target)))
		}
		out = append(out, Mount{Type: MountTmpfs, Target: target})
	}
	return out, nil
}

// projectVolumes checks the top-level volumes.
func projectVolumes(tp *types.Project) ([]Volume, []Finding, error) {
	var vols []Volume
	var fs []Finding
	for _, key := range sortedKeys(tp.Volumes) {
		vc := tp.Volumes[key]
		if err := validate.VolumeName(vc.Name); err != nil {
			return nil, nil, Errorf("volume %s: %v", strconv.Quote(key), err)
		}
		field := "volumes." + key
		if vc.Driver != "" && vc.Driver != "local" {
			fs = append(fs, Finding{Severity: Failure, Field: field, Message: fmt.Sprintf("driver %s is not supported", strconv.Quote(vc.Driver))})
		}
		if len(vc.DriverOpts) > 0 {
			fs = append(fs, Finding{Severity: Failure, Field: field, Message: "driver_opts are not supported"})
		}
		if len(vc.Labels) > 0 {
			fs = append(fs, Finding{Severity: Warning, Field: field, Message: "labels are not supported"})
		}
		vols = append(vols, Volume{Key: key, Name: vc.Name, External: bool(vc.External)})
	}
	sort.Slice(vols, func(i, j int) bool { return vols[i].Key < vols[j].Key })
	return vols, fs, nil
}

func canonicalHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(home)
}
