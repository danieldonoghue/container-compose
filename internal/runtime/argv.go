package runtime

import (
	"fmt"
	"math"
	"net/netip"
	"path/filepath"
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
	if err := validate.ContainerName(id); err != nil {
		return nil, err
	}
	return []string{"inspect", id}, nil
}

func CreateArgs(s ContainerSpec) ([]string, error) {
	if err := validate.ContainerName(s.Name); err != nil {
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
	for _, n := range s.Networks {
		if err := validate.NetworkName(n); err != nil {
			return nil, err
		}
		args = append(args, "--network", n)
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

func StopArgs(id string, timeout time.Duration) ([]string, error) {
	if err := validate.ContainerName(id); err != nil {
		return nil, err
	}
	if timeout < 0 {
		timeout = 0
	}
	secs := int(math.Ceil(timeout.Seconds()))
	return []string{"stop", "--time", strconv.Itoa(secs), id}, nil
}

func DeleteArgs(id string, force bool) ([]string, error) {
	if err := validate.ContainerName(id); err != nil {
		return nil, err
	}
	if force {
		return []string{"delete", "--force", id}, nil
	}
	return []string{"delete", id}, nil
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
	return append(args, s.Name), nil
}

func NetworkDeleteArgs(name string) ([]string, error) {
	if err := validate.NetworkName(name); err != nil {
		return nil, err
	}
	return []string{"network", "delete", name}, nil
}

func idArgs(verb, id string) ([]string, error) {
	if err := validate.ContainerName(id); err != nil {
		return nil, err
	}
	return []string{verb, id}, nil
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
	return fmt.Sprintf("%s:%d:%d/%s", host, p.HostPort, p.ContainerPort, proto), nil
}
