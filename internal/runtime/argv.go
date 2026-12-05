package runtime

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// The argv builders are pure. They validate each value again, because they are the last step before
// a value goes to `container` (SECURITY.md T4).

var defaultHostIP = netip.AddrFrom4([4]byte{127, 0, 0, 1})

func ListArgs(all bool) []string {
	if all {
		return []string{"list", "--all", "--format", "json"}
	}
	return []string{"list", "--format", "json"}
}

func InspectArgs(id string) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	return []string{"inspect", id}, nil
}

func CreateArgs(s ContainerSpec) ([]string, error) {
	if err := validate.ContainerID(s.Name); err != nil {
		return nil, err
	}
	if err := validate.ImageRef(s.Image); err != nil {
		return nil, err
	}
	args := []string{"create", "--name", s.Name}

	labels, err := labelArgs(s.Labels)
	if err != nil {
		return nil, err
	}
	args = append(args, labels...)

	if s.Entrypoint != "" {
		if strings.IndexByte(s.Entrypoint, 0) >= 0 {
			return nil, fmt.Errorf("invalid entrypoint %s: contains a NUL byte", strconv.Quote(s.Entrypoint))
		}
		// The '=' form keeps a value that starts with '-' a value.
		args = append(args, "--entrypoint="+s.Entrypoint)
	}
	if s.WorkingDir != "" {
		if err := validate.ContainerPath(s.WorkingDir); err != nil {
			return nil, err
		}
		args = append(args, "--workdir="+s.WorkingDir)
	}
	if s.EnvFile != "" {
		if !filepath.IsAbs(s.EnvFile) || filepath.Clean(s.EnvFile) != s.EnvFile || strings.ContainsFunc(s.EnvFile, unicode.IsControl) {
			return nil, fmt.Errorf("invalid env file path %s", strconv.Quote(s.EnvFile))
		}
		args = append(args, "--env-file="+s.EnvFile)
	}
	user, err := userLabelArgs(s.UserLabels)
	if err != nil {
		return nil, err
	}
	args = append(args, user...)
	if s.User != "" {
		if !reUser.MatchString(s.User) {
			return nil, fmt.Errorf("invalid user %s", strconv.Quote(s.User))
		}
		args = append(args, "--user="+s.User)
	}
	for _, c := range s.CapAdd {
		if !reCap.MatchString(c) {
			return nil, fmt.Errorf("invalid capability %s", strconv.Quote(c))
		}
		args = append(args, "--cap-add="+c)
	}
	for _, c := range s.CapDrop {
		if !reCap.MatchString(c) {
			return nil, fmt.Errorf("invalid capability %s", strconv.Quote(c))
		}
		args = append(args, "--cap-drop="+c)
	}
	if s.Init {
		args = append(args, "--init")
	}
	if s.ReadOnly {
		args = append(args, "--read-only")
	}
	if s.TTY {
		args = append(args, "--tty")
	}
	if s.Interactive {
		args = append(args, "--interactive")
	}
	for _, u := range s.Ulimits {
		if !reUlimit.MatchString(u.Name) || u.Soft < 0 || u.Hard < u.Soft {
			return nil, fmt.Errorf("invalid ulimit %s", strconv.Quote(u.Name))
		}
		args = append(args, fmt.Sprintf("--ulimit=%s=%d:%d", u.Name, u.Soft, u.Hard))
	}
	if s.Platform != "" {
		if s.Platform != "linux/arm64" && s.Platform != "linux/arm64/v8" && s.Platform != "linux/amd64" {
			return nil, fmt.Errorf("invalid platform %s", strconv.Quote(s.Platform))
		}
		args = append(args, "--platform="+s.Platform)
	}
	if s.ShmSizeMiB < 0 || s.ShmSizeMiB > 1<<16 {
		return nil, fmt.Errorf("invalid shm size %d MiB", s.ShmSizeMiB)
	}
	if s.ShmSizeMiB > 0 {
		args = append(args, "--shm-size="+strconv.Itoa(s.ShmSizeMiB)+"M")
	}
	if s.CPUs < 0 || s.CPUs > 64 || s.MemoryMiB < 0 || (s.MemoryMiB > 0 && s.MemoryMiB < 200) {
		return nil, fmt.Errorf("invalid resources: %d CPUs, %d MiB", s.CPUs, s.MemoryMiB)
	}
	if s.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(s.CPUs))
	}
	if s.MemoryMiB > 0 {
		args = append(args, "--memory", strconv.Itoa(s.MemoryMiB)+"M")
	}
	for _, v := range s.DNS {
		ip, err := validate.IP(v)
		if err != nil {
			return nil, err
		}
		args = append(args, "--dns="+ip.String())
	}
	for _, v := range s.DNSSearch {
		if err := validate.Hostname(v); err != nil {
			return nil, err
		}
		args = append(args, "--dns-search="+v)
	}
	for _, v := range s.DNSOptions {
		if !reDNSOption.MatchString(v) {
			return nil, fmt.Errorf("invalid DNS option %s", strconv.Quote(v))
		}
		args = append(args, "--dns-option="+v)
	}
	for _, m := range s.Mounts {
		a, err := mountArgs(m)
		if err != nil {
			return nil, err
		}
		args = append(args, a...)
	}
	for n := range s.NetworkMACs {
		if !slices.Contains(s.Networks, n) {
			return nil, fmt.Errorf("MAC address for network %s, which the container is not on", strconv.Quote(n))
		}
	}
	for _, n := range s.Networks {
		if err := validate.NetworkName(n); err != nil {
			return nil, err
		}
		arg := n
		if m, ok := s.NetworkMACs[n]; ok {
			mac, err := validate.MAC(m)
			if err != nil {
				return nil, err
			}
			arg += ",mac=" + mac
		}
		args = append(args, "--network", arg)
	}
	if len(s.Ports) > MaxPublish {
		return nil, fmt.Errorf("%d port publications; the runtime permits %d", len(s.Ports), MaxPublish)
	}
	for _, p := range s.Ports {
		v, err := portArg(p)
		if err != nil {
			return nil, err
		}
		args = append(args, "--publish", v)
	}

	// The image is the first positional argument. The runtime gives all later words to the init
	// process, also words that start with '-'.
	args = append(args, s.Image)
	for _, c := range s.Command {
		if strings.IndexByte(c, 0) >= 0 {
			return nil, fmt.Errorf("invalid command argument %s: contains a NUL byte", strconv.Quote(c))
		}
	}
	return append(args, s.Command...), nil
}

func StartArgs(id string) ([]string, error) { return idArgs("start", id) }

func StartAttachedArgs(id string) ([]string, error) {
	args, err := idArgs("start", id)
	if err != nil {
		return nil, err
	}
	return []string{"start", "--attach", args[1]}, nil
}

// ExecArgs: the first word of the command must not start with '-', because the runtime would read it
// as an option of exec.
func ExecArgs(id string, argv []string) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("exec: the command is empty")
	}
	if strings.HasPrefix(argv[0], "-") {
		return nil, fmt.Errorf("exec: command %s: %w", strconv.Quote(argv[0]), validate.ErrLeadingDash)
	}
	for _, a := range argv {
		if strings.IndexByte(a, 0) >= 0 {
			return nil, fmt.Errorf("exec: argument %s contains a NUL byte", strconv.Quote(a))
		}
	}
	return append([]string{"exec", id}, argv...), nil
}

func LogsArgs(id string, opts LogOptions) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	args := []string{"logs"}
	if opts.Follow {
		args = append(args, "--follow")
	}
	if opts.Tail > 0 {
		args = append(args, "-n", strconv.Itoa(opts.Tail))
	}
	return append(args, id), nil
}

var reUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,31}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,31})?$`)

func ExecInteractiveArgs(id string, s ExecSpec) ([]string, error) {
	base, err := ExecArgs(id, s.Argv)
	if err != nil {
		return nil, err
	}
	args := []string{"exec"}
	if s.Interactive {
		args = append(args, "--interactive")
	}
	if s.TTY {
		args = append(args, "--tty")
	}
	if s.User != "" {
		if !reUser.MatchString(s.User) {
			return nil, fmt.Errorf("invalid user %s: must be name|uid[:group|gid]", strconv.Quote(s.User))
		}
		args = append(args, "--user="+s.User)
	}
	if s.WorkDir != "" {
		if err := validate.ContainerPath(s.WorkDir); err != nil {
			return nil, err
		}
		args = append(args, "--workdir="+s.WorkDir)
	}
	if s.EnvFile != "" {
		if !filepath.IsAbs(s.EnvFile) || filepath.Clean(s.EnvFile) != s.EnvFile || strings.ContainsFunc(s.EnvFile, unicode.IsControl) {
			return nil, fmt.Errorf("invalid env file path %s", strconv.Quote(s.EnvFile))
		}
		args = append(args, "--env-file="+s.EnvFile)
	}
	for _, n := range s.EnvNames {
		if err := validate.EnvName(n); err != nil {
			return nil, err
		}
		args = append(args, "--env="+n)
	}
	return append(args, base[1:]...), nil
}

func StopArgs(id string, timeout time.Duration) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	if timeout < 0 {
		timeout = 0
	}
	secs := int(math.Ceil(timeout.Seconds()))
	return []string{"stop", "--time", strconv.Itoa(secs), id}, nil
}

func StopSignalArgs(id string, timeout time.Duration, signal string) ([]string, error) {
	args, err := StopArgs(id, timeout)
	if err != nil {
		return nil, err
	}
	if err := validate.Signal(signal); err != nil {
		return nil, err
	}
	return append([]string{"stop", "--signal=" + signal}, args[1:]...), nil
}

func DeleteArgs(id string, force bool) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	if force {
		return []string{"delete", "--force", id}, nil
	}
	return []string{"delete", id}, nil
}

// mountArgs uses -v for bind mounts and volumes. -v separates its fields with ':', and the runtime
// takes a source with a '/' as a bind mount (APPLE_CONTAINER.md §5).
func mountArgs(m Mount) ([]string, error) {
	if err := validate.ContainerPath(m.Target); err != nil {
		return nil, err
	}
	if strings.ContainsRune(m.Target, ':') {
		return nil, fmt.Errorf("invalid mount target %s: contains ':'", strconv.Quote(m.Target))
	}
	switch m.Type {
	case MountTmpfs:
		if m.ReadOnly {
			return nil, fmt.Errorf("mount %s: a read-only tmpfs is not supported", strconv.Quote(m.Target))
		}
		return []string{"--tmpfs", m.Target}, nil
	case MountBind:
		if !filepath.IsAbs(m.Source) || filepath.Clean(m.Source) != m.Source ||
			strings.ContainsRune(m.Source, ':') || strings.ContainsFunc(m.Source, unicode.IsControl) {
			return nil, fmt.Errorf("invalid bind source %s: must be a clean absolute path without ':'", strconv.Quote(m.Source))
		}
	case MountVolume:
		if err := validate.VolumeName(m.Source); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown mount type %s", strconv.Quote(string(m.Type)))
	}
	v := m.Source + ":" + m.Target
	if m.ReadOnly {
		v += ":ro"
	}
	return []string{"--volume", v}, nil
}

// Platform is the default platform (D1). linux/amd64 runs through Rosetta when a service asks for it.
const Platform = "linux/arm64"

func ImageInspectArgs(ref string) ([]string, error) {
	if err := validate.ImageRef(ref); err != nil {
		return nil, err
	}
	return []string{"image", "inspect", ref}, nil
}

func ImageListArgs() []string { return []string{"image", "list", "--format", "json"} }

// imagePlatform gives the platform for pull, save and build: "" is the default (linux/arm64). The runtime
// runs linux/amd64 with Rosetta (APPLE_CONTAINER.md §6).
func imagePlatform(p string) (string, error) {
	switch p {
	case "", "linux/arm64", "linux/arm64/v8":
		return Platform, nil // the same image; the runtime knows the short form best
	case "linux/amd64":
		return p, nil
	}
	return "", fmt.Errorf("invalid platform %s", strconv.Quote(p))
}

func ImagePullArgs(ref, platform string) ([]string, error) {
	if err := validate.ImageRef(ref); err != nil {
		return nil, err
	}
	p, err := imagePlatform(platform)
	if err != nil {
		return nil, err
	}
	return []string{"image", "pull", "--progress", "none", "--platform", p, ref}, nil
}

func ImageSaveArgs(ref, path, platform string) ([]string, error) {
	if err := validate.ImageRef(ref); err != nil {
		return nil, err
	}
	p, err := imagePlatform(platform)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsFunc(path, unicode.IsControl) {
		return nil, fmt.Errorf("invalid output path %s", strconv.Quote(path))
	}
	return []string{"image", "save", "--platform", p, "--output=" + path, ref}, nil
}

var reTarget = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func BuildArgs(s BuildSpec) ([]string, error) {
	if err := validate.ImageRef(s.Tag); err != nil {
		return nil, err
	}
	for _, p := range []string{s.Context, s.Dockerfile} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsFunc(p, unicode.IsControl) {
			return nil, fmt.Errorf("invalid build path %s", strconv.Quote(p))
		}
	}
	platform, err := imagePlatform(s.Platform)
	if err != nil {
		return nil, err
	}
	args := []string{"build", "--progress", "plain", "--platform", platform, "--tag=" + s.Tag, "--file=" + s.Dockerfile}
	keys := make([]string, 0, len(s.Args))
	for k := range s.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := validate.EnvName(k); err != nil {
			return nil, err
		}
		if strings.ContainsAny(s.Args[k], "\x00\r\n") {
			return nil, fmt.Errorf("build arg %s: the value has a NUL byte or a line break", strconv.Quote(k))
		}
		args = append(args, "--build-arg="+k+"="+s.Args[k])
	}
	if s.Target != "" {
		if !reTarget.MatchString(s.Target) {
			return nil, fmt.Errorf("invalid build target %s", strconv.Quote(s.Target))
		}
		args = append(args, "--target="+s.Target)
	}
	if s.NoCache {
		args = append(args, "--no-cache")
	}
	if s.Pull {
		args = append(args, "--pull")
	}
	for _, t := range s.Tags {
		if err := validate.ImageRef(t); err != nil {
			return nil, err
		}
		args = append(args, "--tag="+t)
	}
	labels, err := userLabelArgs(s.Labels)
	if err != nil {
		return nil, err
	}
	args = append(args, labels...)
	if s.SSH {
		args = append(args, "--ssh", "default")
	}
	for _, sec := range s.Secrets {
		if !reTarget.MatchString(sec.ID) {
			return nil, fmt.Errorf("invalid build secret ID %s", strconv.Quote(sec.ID))
		}
		// A comma separates the fields of the value (APPLE_CONTAINER.md §6). A quote could start a
		// quoted field if the runtime reads the value as CSV, as Docker does.
		if !filepath.IsAbs(sec.Src) || filepath.Clean(sec.Src) != sec.Src || strings.ContainsFunc(sec.Src, unicode.IsControl) || strings.ContainsAny(sec.Src, ",\"") {
			return nil, fmt.Errorf("invalid build secret file %s", strconv.Quote(sec.Src))
		}
		args = append(args, "--secret=id="+sec.ID+",src="+sec.Src)
	}
	// The context is the only positional argument. It is absolute, so it starts with '/'.
	return append(args, s.Context), nil
}

func VolumeListArgs() []string { return []string{"volume", "list", "--format", "json"} }

func VolumeCreateArgs(s VolumeSpec) ([]string, error) {
	if err := validate.VolumeName(s.Name); err != nil {
		return nil, err
	}
	labels, err := labelArgs(s.Labels)
	if err != nil {
		return nil, err
	}
	args := append([]string{"volume", "create"}, labels...)
	return append(args, s.Name), nil
}

func VolumeDeleteArgs(name string) ([]string, error) {
	if err := validate.VolumeName(name); err != nil {
		return nil, err
	}
	return []string{"volume", "delete", name}, nil
}

func NetworkListArgs() []string { return []string{"network", "list", "--format", "json"} }

func NetworkCreateArgs(s NetworkSpec) ([]string, error) {
	if err := validate.NetworkName(s.Name); err != nil {
		return nil, err
	}
	labels, err := labelArgs(s.Labels)
	if err != nil {
		return nil, err
	}
	args := append([]string{"network", "create"}, labels...)
	if s.Internal {
		args = append(args, "--internal")
	}
	return append(args, s.Name), nil
}

func NetworkDeleteArgs(name string) ([]string, error) {
	if err := validate.NetworkName(name); err != nil {
		return nil, err
	}
	return []string{"network", "delete", name}, nil
}

func idArgs(verb, id string) ([]string, error) {
	if err := validate.ContainerID(id); err != nil {
		return nil, err
	}
	return []string{verb, id}, nil
}

var (
	reCap    = regexp.MustCompile(`^(ALL|(CAP_)?[A-Z_]{2,32})$`)
	reUlimit = regexp.MustCompile(`^[a-z]{2,16}$`)
	// A resolv.conf option such as ndots:2 or rotate (the same rule as internal/project).
	reDNSOption = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}(:[0-9]{1,4})?$`)
)

// userLabelArgs: labels from the file have a looser key rule than ours, but never our prefix and
// never '=' in the value (the runtime splits there).
func userLabelArgs(labels map[string]string) ([]string, error) {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var args []string
	for _, k := range keys {
		v := labels[k]
		// The value follows --label as a separate word, so a leading '-' would make it an option.
		if k == "" || len(k) > 128 || k[0] == '-' || strings.HasPrefix(strings.ToLower(k), "dev.container-compose.") ||
			strings.ContainsFunc(k, func(r rune) bool { return r <= ' ' || r == '=' || r > '~' }) {
			return nil, fmt.Errorf("invalid label key %s", strconv.Quote(k))
		}
		if err := validate.LabelValue(v); err != nil {
			return nil, err
		}
		args = append(args, "--label", k+"="+v)
	}
	return args, nil
}

func labelArgs(labels map[string]string) ([]string, error) {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		if err := validate.LabelKey(k); err != nil {
			return nil, err
		}
		if err := validate.LabelValue(labels[k]); err != nil {
			return nil, err
		}
		args = append(args, "--label", k+"="+labels[k])
	}
	return args, nil
}

// MaxPublish is the limit of the runtime for --publish values in one container (APPLE_CONTAINER.md §4).
const MaxPublish = 64

func portArg(p Port) (string, error) {
	if err := validate.Port(p.HostPort); err != nil {
		return "", err
	}
	if err := validate.Port(p.ContainerPort); err != nil {
		return "", err
	}
	proto := p.Protocol
	if proto == "" {
		proto = "tcp"
	}
	if err := validate.Protocol(proto); err != nil {
		return "", err
	}
	ip := p.HostIP
	if !ip.IsValid() {
		ip = defaultHostIP
	}
	host := ip.String()
	if ip.Is6() {
		host = "[" + host + "]"
	}
	if p.Count < 0 {
		return "", fmt.Errorf("invalid port count %d", p.Count)
	}
	if p.Count <= 1 {
		return fmt.Sprintf("%s:%d:%d/%s", host, p.HostPort, p.ContainerPort, proto), nil
	}
	hostEnd, containerEnd := p.HostPort+p.Count-1, p.ContainerPort+p.Count-1
	if validate.Port(hostEnd) != nil || validate.Port(containerEnd) != nil {
		return "", fmt.Errorf("invalid port range: %d ports from %d and %d", p.Count, p.HostPort, p.ContainerPort)
	}
	return fmt.Sprintf("%s:%d-%d:%d-%d/%s", host, p.HostPort, hostEnd, p.ContainerPort, containerEnd, proto), nil
}
