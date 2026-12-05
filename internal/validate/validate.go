// Package validate has the allow-list checks for values from a Compose file (untrusted input).
// Use them before a value goes into a runtime command or a generated file. Rules: SECURITY.md §4.
package validate

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Value is quoted, so it is safe to print: it cannot contain control characters or terminal escapes.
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

// Limits from SECURITY.md §4 and the runtime rules (APPLE_CONTAINER.md §3).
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
	reProject     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	reService     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	reContainer   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]+$`)  // runtime rule minus '.'
	reContainerID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]+$`) // the runtime rule
	reNetwork     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$`)
	reVolume      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	reHostLabel   = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	reEnvName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	reLabelKey    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)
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

func ProjectName(s string) error {
	return checkName("project name", s, reProject, MaxProjectName,
		"lowercase letters, digits, '_' and '-', starting with a letter or digit")
}

// Compose permits '.' in a service name. We do not, because the runtime uses a container name
// that contains a dot as a DNS name.
func ServiceName(s string) error {
	return checkName("service name", s, reService, MaxServiceName,
		"letters, digits, '_' and '-', starting with a letter or digit (no '.')")
}

func ContainerName(s string) error {
	if len(s) < 2 {
		return fail("container name", s, "must be at least 2 characters")
	}
	return checkName("container name", s, reContainer, MaxContainerName,
		"letters, digits, '_' and '-', starting with a letter or digit (no '.')")
}

// ContainerID checks a container ID for argv with the runtime rule. It permits '.', which the tool uses
// only for a hostname (<hostname>.<name>). A value from the file uses ContainerName.
func ContainerID(s string) error {
	if len(s) < 2 {
		return fail("container ID", s, "must be at least 2 characters")
	}
	return checkName("container ID", s, reContainerID, MaxContainerName,
		"letters, digits, '_', '.' and '-', starting with a letter or digit")
}

var reSignal = regexp.MustCompile(`^((SIG)?[A-Z][A-Z0-9+-]{0,12}|[0-9]{1,2})$`)

// Signal checks a signal name such as SIGQUIT or QUIT, or a number.
func Signal(s string) error {
	if !reSignal.MatchString(s) {
		return fail("signal", s, "must be a name such as SIGQUIT, or a number")
	}
	return nil
}

// MaxBuildName limits a build target and a build secret ID.
const MaxBuildName = 128

var reBuildName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// BuildTarget checks the stage name of a multi-stage build (--target).
func BuildTarget(s string) error {
	return checkName("build target", s, reBuildName, MaxBuildName,
		"letters, digits, '_', '.' and '-', starting with a letter or digit")
}

// BuildSecretID checks the ID of a build secret. It goes into the value of --secret, where ',' and
// '=' separate the fields, so it permits neither.
func BuildSecretID(s string) error {
	return checkName("build secret ID", s, reBuildName, MaxBuildName,
		"letters, digits, '_', '.' and '-', starting with a letter or digit")
}

func NetworkName(s string) error {
	return checkName("network name", s, reNetwork, MaxNetworkName,
		"lowercase letters, digits, '.', '_' and '-', starting and ending with a letter or digit")
}

func VolumeName(s string) error {
	return checkName("volume name", s, reVolume, MaxVolumeName,
		"letters, digits, '.', '_' and '-', starting with a letter or digit")
}

// Hostname checks an RFC 1123 host name.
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

// Use the returned value in output, not the input string.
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

func EnvName(s string) error {
	return checkName("environment variable name", s, reEnvName, 1024,
		"letters, digits and '_', not starting with a digit")
}

// A process environment cannot hold a NUL byte. All other bytes are permitted.
func EnvValue(name, v string) error {
	if strings.IndexByte(v, 0) >= 0 {
		return &Error{Kind: "environment value", Value: strconv.Quote(name), Reason: "contains a NUL byte"}
	}
	return nil
}

// The runtime rule for network labels is the strictest. Keys that pass it are also correct on
// containers and volumes.
func LabelKey(s string) error {
	return checkName("label key", s, reLabelKey, MaxLabelKey,
		"lowercase letters, digits, '.' and '-'")
}

// The runtime rejects a label value that contains '='.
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

func Port(p int) error {
	if p < 1 || p > 65535 {
		return &Error{Kind: "port", Value: strconv.Itoa(p), Reason: "must be 1-65535"}
	}
	return nil
}

func Protocol(s string) error {
	if s != "tcp" && s != "udp" {
		return fail("protocol", s, "must be tcp or udp")
	}
	return nil
}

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

// The runtime reads a value that starts with '-' as an option.
var ErrLeadingDash = errors.New("must not start with '-'")

// ImageRef only makes the value safe in argv. The project loader checks the full grammar.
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

// MAC checks a MAC address for --network <name>,mac=. It must be a unicast address: the runtime takes a
// multicast address, but the start fails (APPLE_CONTAINER.md §4). It gives the lowercase form.
func MAC(s string) (string, error) {
	hw, err := net.ParseMAC(s)
	switch {
	case err != nil || len(hw) != 6 || strings.Count(s, ":") != 5:
		return "", fail("MAC address", s, "must be six hexadecimal pairs with ':', for example 02:42:ac:11:00:02")
	case hw[0]&1 != 0:
		return "", fail("MAC address", s, "must be a unicast address (the lowest bit of the first octet is 0)")
	case hw.String() == "00:00:00:00:00:00":
		return "", fail("MAC address", s, "must not be all zeros")
	}
	return hw.String(), nil
}
