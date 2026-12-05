package project

import (
	"fmt"
	"github.com/danieldonoghue/container-compose/internal/validate"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/compose-spec/compose-go/v2/types"
)

// Process holds the settings that go to the runtime as options of the container process and VM.
type Process struct {
	User       string            `json:"user,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	CapAdd     []string          `json:"cap_add,omitempty"`
	CapDrop    []string          `json:"cap_drop,omitempty"`
	Init       bool              `json:"init,omitempty"`
	ReadOnly   bool              `json:"read_only,omitempty"`
	Ulimits    []Ulimit          `json:"ulimits,omitempty"`
	Platform   string            `json:"platform,omitempty"`
	ShmSizeMiB int               `json:"shm_size_mib,omitempty"`
	// dns, dns_search and dns_opt, in the sequence of the file (the sequence of resolv.conf).
	DNS        []string `json:"dns,omitempty"`
	DNSSearch  []string `json:"dns_search,omitempty"`
	DNSOptions []string `json:"dns_opt,omitempty"`
	TTY        bool     `json:"tty,omitempty"`
	StdinOpen  bool     `json:"stdin_open,omitempty"`
}

type Ulimit struct {
	Name string `json:"name"`
	Soft int    `json:"soft"`
	Hard int    `json:"hard"`
}

var (
	reUser   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,31}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,31})?$`)
	reCap    = regexp.MustCompile(`^(ALL|(CAP_)?[A-Z_]{2,32})$`)
	reUlimit = regexp.MustCompile(`^[a-z]{2,16}$`)
	// A resolv.conf option such as ndots:2, timeout:3, rotate or edns0.
	reDNSOption = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}(:[0-9]{1,4})?$`)
	// The runtime has Rosetta, so linux/amd64 images run too (APPLE_CONTAINER.md §8).
	platforms = map[string]bool{"linux/arm64": true, "linux/arm64/v8": true, "linux/amd64": true}
)

// ourLabels is the prefix of the labels that show ownership (DESIGN.md §6). A label from the file
// with this prefix could fake it.
const ourLabels = "dev.container-compose."

func normaliseProcess(s types.ServiceConfig, find func(Severity, string, string)) (Process, error) {
	var p Process
	if s.User != "" {
		if !reUser.MatchString(s.User) {
			return p, Errorf("user %s: must be name|uid[:group|gid]", strconv.Quote(s.User))
		}
		p.User = s.User
	}
	for _, k := range sortedKeys(s.Labels) {
		v := s.Labels[k]
		switch {
		case strings.HasPrefix(strings.ToLower(k), ourLabels):
			return p, Errorf("label %s: the prefix %s is for the tool only", strconv.Quote(k), ourLabels)
		case labelKeyProblem(k):
			return p, Errorf("label key %s: 1 to 128 printable characters, without '=' or space, not starting with '-'", strconv.Quote(k))
		case strings.ContainsRune(v, '=') || len(v) > 1024 || !printableText(v):
			// The runtime splits a label at '=' (APPLE_CONTAINER.md §3).
			find(Failure, "labels", fmt.Sprintf("the value of %s: the runtime does not accept '=', control characters or more than 1024 characters", strconv.Quote(k)))
			continue
		}
		if p.Labels == nil {
			p.Labels = map[string]string{}
		}
		p.Labels[k] = v
	}
	for _, c := range append(append([]string{}, s.CapAdd...), s.CapDrop...) {
		if !reCap.MatchString(c) {
			return p, Errorf("capability %s: for example CAP_NET_ADMIN or ALL", strconv.Quote(c))
		}
	}
	p.CapAdd, p.CapDrop = sorted(s.CapAdd), sorted(s.CapDrop)
	p.Init = s.Init != nil && *s.Init
	p.ReadOnly = s.ReadOnly
	p.TTY, p.StdinOpen = s.Tty, s.StdinOpen
	if s.StdinOpen && !s.Tty {
		// APPLE_CONTAINER.md §8: only --tty keeps the input of a detached container open.
		find(Warning, "stdin_open", "without tty, the runtime closes the standard input after a detached start; add tty: true to keep a shell running")
	}
	for _, name := range sortedKeys(s.Ulimits) {
		u := s.Ulimits[name]
		if !reUlimit.MatchString(name) || u == nil {
			return p, Errorf("ulimit %s: a name such as nofile or nproc", strconv.Quote(name))
		}
		soft, hard := u.Soft, u.Hard
		if u.Single != 0 {
			soft, hard = u.Single, u.Single
		}
		if soft < 0 || hard < soft {
			return p, Errorf("ulimit %s: soft %d and hard %d are not valid", name, soft, hard)
		}
		p.Ulimits = append(p.Ulimits, Ulimit{Name: name, Soft: soft, Hard: hard})
	}
	if s.Platform != "" {
		if !platforms[s.Platform] {
			find(Failure, "platform", fmt.Sprintf("platform %s is not supported; linux/arm64 and linux/amd64 (Rosetta) are", strconv.Quote(s.Platform)))
		} else {
			p.Platform = s.Platform
		}
	}
	if len(s.DNS) > 8 || len(s.DNSSearch) > 6 || len(s.DNSOpts) > 16 {
		return p, Errorf("dns, dns_search or dns_opt: too many values (a maximum of 8, 6 and 16)")
	}
	for _, v := range s.DNS {
		ip, err := validate.IP(v)
		if err != nil {
			return p, Errorf("dns: %s", err)
		}
		p.DNS = append(p.DNS, ip.String())
	}
	for _, v := range s.DNSSearch {
		if err := validate.Hostname(v); err != nil {
			return p, Errorf("dns_search: %s", err)
		}
		p.DNSSearch = append(p.DNSSearch, v)
	}
	for _, v := range s.DNSOpts {
		if !reDNSOption.MatchString(v) {
			return p, Errorf("dns_opt %s: an option such as ndots:2 or rotate", strconv.Quote(v))
		}
		p.DNSOptions = append(p.DNSOptions, v)
	}
	if s.ShmSize > 0 {
		mib := (int64(s.ShmSize) + (1<<20 - 1)) >> 20
		if mib > 1<<16 {
			return p, Errorf("shm_size: more than 64 GiB")
		}
		p.ShmSizeMiB = int(mib)
	}
	return p, nil
}

func sorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func printableASCII(s string) bool {
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func printableText(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func labelKeyProblem(k string) bool {
	return k == "" || len(k) > 128 || strings.ContainsAny(k, "= ") || strings.HasPrefix(k, "-") || !printableASCII(k)
}

// labelProblem gives the problem of a label, or "". The rules are the same as for the labels of a
// service (normaliseProcess).
func labelProblem(k, v string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(k), ourLabels):
		return "the prefix " + ourLabels + " is for the tool only"
	case labelKeyProblem(k):
		return "the key must have 1 to 128 printable characters, without '=' or space, not starting with '-'"
	case strings.ContainsRune(v, '=') || len(v) > 1024 || !printableText(v):
		return "the value must not have '=', control characters or more than 1024 characters"
	}
	return ""
}
