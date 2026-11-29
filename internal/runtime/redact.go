package runtime

import (
	"regexp"
	"strings"
)

var reSecretKey = regexp.MustCompile(`(?i)(secret|passw|token|api_?key|private_?key|credential|access_?key|auth)`)

// Redact gives argv for the debug log, with secret values replaced by *** (SECURITY.md T6).
// Environment values are never in argv; they are in the env file (D15).
func Redact(argv []string) []string {
	out := make([]string, len(argv))
	hideNext := false
	for i, a := range argv {
		switch {
		case hideNext:
			out[i] = "***"
			hideNext = false
			continue
		case strings.HasPrefix(a, "--build-arg="):
			k, _, _ := strings.Cut(strings.TrimPrefix(a, "--build-arg="), "=")
			out[i] = "--build-arg=" + k + "=***"
			continue
		case a == "--password" || a == "--token":
			hideNext = true
		}
		out[i] = redactPair(a)
	}
	return out
}

// redactPair hides the value of NAME=VALUE (also --opt=NAME=VALUE) when NAME looks like a secret.
func redactPair(a string) string {
	body := a
	prefix := ""
	if strings.HasPrefix(a, "--") {
		if opt, rest, ok := strings.Cut(a, "="); ok {
			prefix, body = opt+"=", rest
		}
	}
	k, _, ok := strings.Cut(body, "=")
	if !ok || !reSecretKey.MatchString(k) {
		if prefix != "" && reSecretKey.MatchString(prefix) {
			return prefix + "***"
		}
		return a
	}
	return prefix + k + "=***"
}
