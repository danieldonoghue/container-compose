package cli

import (
	"strings"
	"testing"
	"unicode"
)

// FuzzEscape checks that text from a file or a container cannot send a terminal escape (SECURITY.md T13).
func FuzzEscape(f *testing.F) {
	for _, s := range []string{"plain", "\x1b[31mred", "a\nb\tc", "\x9b2J", "\u202ertl", "bad\xffutf8", "\r"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		bad := func(r rune) bool { return !unicode.IsPrint(r) && r != '\n' && r != '\t' }
		if e := Escape(s); strings.ContainsFunc(e, bad) {
			t.Errorf("Escape(%q) = %q", s, e)
		}
		if q := safe(s); strings.ContainsFunc(q, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("safe(%q) = %q", s, q)
		}
	})
}
