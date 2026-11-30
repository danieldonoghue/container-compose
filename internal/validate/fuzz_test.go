package validate

import (
	"path"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// noControl is true when s has no byte that can end a line or start a terminal escape.
// noControl: valid UTF-8 (strconv.Quote escapes invalid bytes) and no control characters. A real U+FFFD
// in the input is a printable character, so it is safe (fuzz input 3ac7858b38dd0365).
func noControl(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// FuzzNames checks the properties that the callers depend on: an accepted value cannot be an option,
// cannot add a line, and an error message is safe to print.
func FuzzNames(f *testing.F) {
	for _, s := range []string{"web", "a-b_c", "-rm", "a\nb", "a b", "..", "a.b", "x=y", "\x1b[31m", "é", "a\x00", strings.Repeat("a", 300), "/a/../b", "/a/b", "sha256:abc", "registry:5000/a/b@sha256:00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		names := map[string]func(string) error{
			"project": ProjectName, "service": ServiceName, "container": ContainerName,
			"container ID": ContainerID, "network": NetworkName, "volume": VolumeName,
			"hostname": Hostname, "env name": EnvName, "label key": LabelKey, "signal": Signal,
		}
		for kind, check := range names {
			err := check(s)
			if err != nil {
				if !noControl(err.Error()) {
					t.Errorf("%s: error %q is not safe to print", kind, err)
				}
				continue
			}
			if s == "" || strings.HasPrefix(s, "-") || !noControl(s) ||
				strings.ContainsAny(s, " /\\:=@\"'`$;&|<>()*?[]{}#~!%,+") && kind != "signal" {
				t.Errorf("%s accepted %q", kind, s)
			}
		}
		if ContainerName(s) == nil && strings.Contains(s, ".") {
			t.Errorf("container name accepted %q with a dot", s)
		}
		if ImageRef(s) == nil && (strings.HasPrefix(s, "-") || !noControl(s) || strings.ContainsAny(s, " \t=")) {
			t.Errorf("image reference accepted %q", s)
		}
		if LabelValue(s) == nil && (strings.Contains(s, "=") || !noControl(s)) {
			t.Errorf("label value accepted %q", s)
		}
		if ContainerPath(s) == nil && (!strings.HasPrefix(s, "/") || path.Clean(s) != s || !noControl(s)) {
			t.Errorf("container path accepted %q", s)
		}
		if a, err := IP(s); err == nil && (!a.IsValid() || a.Zone() != "" || !noControl(a.String())) {
			t.Errorf("IP accepted %q", s)
		}
		if err := EnvValue("X", s); err == nil && strings.ContainsRune(s, 0) {
			t.Errorf("env value accepted %q", s)
		}
	})
}
