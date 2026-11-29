// Package validate holds the allow-list checks for every identifier, address and path that comes from
// a Compose file (untrusted input) before it is used in a runtime command or in generated output.
//
// The rules are documented in SECURITY.md §4. All functions are pure and have no side effects.
package validate

import (
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Error is a validation failure. Value is the rejected input, already quoted, so that it can be
// printed safely (no raw control characters or terminal escapes reach the user's terminal).
type Error struct {
	Kind   string // what was being checked, e.g. "service name"
	Value  string // strconv.Quote of the rejected value
	Reason string
}

func (e *Error) Error() string {
	return fmt.Sprintf("invalid %s %s: %s", e.Kind, e.Value, e.Reason)
}

func fail(kind, value, reason string) error {
	return &Error{Kind: kind, Value: strconv.Quote(value), Reason: reason}
}

// Limits from SECURITY.md §4 and the runtime's own rules (APPLE_CONTAINER.md §3).
const (
	MaxProjectName   = 40
	MaxServiceName   = 63
	MaxContainerName = 63
	MaxNetworkName   = 63
	MaxVolumeName    = 128
	MaxHostname      = 253
	MaxImageRef      = 255
	MaxLabelValue    = 1024
	MaxLabelKey      = 128
)

var (
	reProject   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	reService   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	reContainer = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]+$`) // runtime rule minus '.'
	reNetwork   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$`)
	reVolume    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	reHostLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	reEnvName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	reLabelKey  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)
)

func checkName(kind, s string, re *regexp.Regexp, maxLen int, rule string) error {
	switch {
	case s == "":
		return fail(kind, s, "must not be empty")
	case len(s) > maxLen:
		return fail(kind, s, fmt.Sprintf("longer than %d characters", maxLen))
	case !re.MatchString(s):
		return fail(kind, s, "must match "+rule)
	}
	return nil
}

// ProjectName checks a Compose project name.
func ProjectName(s string) error {
	return checkName("project name", s, reProject, MaxProjectName,
		"lowercase letters, digits, '_' and '-', starting with a letter or digit")
}

// ServiceName checks a Compose service name. Compose allows '.', but we reject it because a dot in a
// container name changes how the runtime builds its DNS name.
func ServiceName(s string) error {
	return checkName("service name", s, reService, MaxServiceName,
		"letters, digits, '_' and '-', starting with a letter or digit (no '.')")
}

// ContainerName checks a final container name (derived, or from container_name).
func ContainerName(s string) error {
	if len(s) < 2 {
		return fail("container name", s, "must be at least 2 characters")
	}
	return checkName("container name", s, reContainer, MaxContainerName,
		"letters, digits, '_' and '-', starting with a letter or digit (no '.')")
}

// NetworkName checks a final runtime network name.
func NetworkName(s string) error {
	return checkName("network name", s, reNetwork, MaxNetworkName,
		"lowercase letters, digits, '.', '_' and '-', starting and ending with a letter or digit")
}

// VolumeName checks a final runtime volume name.
func VolumeName(s string) error {
	return checkName("volume name", s, reVolume, MaxVolumeName,
		"letters, digits, '.', '_' and '-', starting with a letter or digit")
}

// Hostname checks an RFC 1123 host name (for extra_hosts and aliases).
func Hostname(s string) error {
	if s == "" {
		return fail("hostname", s, "must not be empty")
	}
	if len(s) > MaxHostname {
		return fail("hostname", s, fmt.Sprintf("longer than %d characters", MaxHostname))
	}
	for _, label := range strings.Split(s, ".") {
		if !reHostLabel.MatchString(label) {
			return fail("hostname", s, "each dot-separated label must be 1-63 letters, digits or '-', not starting or ending with '-'")
		}
	}
	return nil
}

// IP parses an IP address. The returned value, not the input string, must be used in output.
func IP(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fail("IP address", s, "not an IPv4 or IPv6 address")
	}
	if a.Zone() != "" {
		return netip.Addr{}, fail("IP address", s, "zones are not allowed")
	}
	return a, nil
}

// EnvName checks an environment variable name.
func EnvName(s string) error {
	return checkName("environment variable name", s, reEnvName, 1024,
		"letters, digits and '_', not starting with a digit")
}

// EnvValue checks an environment variable value. Any byte is allowed except NUL, which can't be
// passed through a process environment.
func EnvValue(name, v string) error {
	if strings.IndexByte(v, 0) >= 0 {
		return &Error{Kind: "environment value", Value: strconv.Quote(name), Reason: "contains a NUL byte"}
	}
	return nil
}

// LabelKey checks a label key that we set. It uses the runtime's strict network-label rule so the
// same keys work on containers, networks and volumes.
func LabelKey(s string) error {
	return checkName("label key", s, reLabelKey, MaxLabelKey,
		"lowercase letters, digits, '.' and '-'")
}

// LabelValue checks a label value: printable, no '=' (the runtime splits on it), bounded length.
func LabelValue(s string) error {
	if len(s) > MaxLabelValue {
		return fail("label value", s, fmt.Sprintf("longer than %d characters", MaxLabelValue))
	}
	if strings.ContainsRune(s, '=') {
		return fail("label value", s, "must not contain '='")
	}
	if !printable(s) {
		return fail("label value", s, "contains control characters")
	}
	return nil
}

// Port checks a port number.
func Port(p int) error {
	if p < 1 || p > 65535 {
		return &Error{Kind: "port", Value: strconv.Itoa(p), Reason: "must be 1-65535"}
	}
	return nil
}

// Protocol checks a port protocol.
func Protocol(s string) error {
	if s != "tcp" && s != "udp" {
		return fail("protocol", s, "must be tcp or udp")
	}
	return nil
}

// ContainerPath checks a path inside a container (mount target, working_dir): absolute, clean,
// printable.
func ContainerPath(s string) error {
	switch {
	case s == "":
		return fail("container path", s, "must not be empty")
	case !printable(s):
		return fail("container path", s, "contains control characters")
	case !strings.HasPrefix(s, "/"):
		return fail("container path", s, "must be absolute")
	case path.Clean(s) != s:
		return fail("container path", s, "must be clean (no '..', '.', '//' or trailing '/')")
	}
	return nil
}

// ErrLeadingDash is returned for values that would be read as a command-line option.
var ErrLeadingDash = errors.New("must not start with '-'")

// ImageRef does the basic safety checks on an image reference. Full grammar parsing happens in
// the project loader; this guards the runtime argv.
func ImageRef(s string) error {
	switch {
	case s == "":
		return fail("image reference", s, "must not be empty")
	case len(s) > MaxImageRef:
		return fail("image reference", s, fmt.Sprintf("longer than %d characters", MaxImageRef))
	case strings.HasPrefix(s, "-"):
		return fail("image reference", s, ErrLeadingDash.Error())
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-/:@", r)) {
			return fail("image reference", s, "contains a character not allowed in an image reference")
		}
	}
	return nil
}

func printable(s string) bool {
	for _, r := range s {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
