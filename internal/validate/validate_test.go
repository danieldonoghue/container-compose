package validate

import (
	"strings"
	"testing"
)

var hostile = []string{
	"",
	"../etc",
	"../../.ssh/authorized_keys",
	"/abs/path",
	"a/b",
	`a\b`,
	"..",
	".",
	"name\nsecond line",
	"name\r",
	"tab\tname",
	"nul\x00byte",
	"\x1b[31mred",
	"-rm",
	"--mount=type=bind",
	"a;rm -rf ~",
	"a|b",
	"a`id`",
	"$(id)",
	"a b",
	"a=b",
	"é",
}

func TestIdentifiersRejectHostileInput(t *testing.T) {
	checks := map[string]func(string) error{
		"ProjectName":   ProjectName,
		"ServiceName":   ServiceName,
		"ContainerName": ContainerName,
		"NetworkName":   NetworkName,
		"VolumeName":    VolumeName,
		"Hostname":      Hostname,
		"EnvName":       EnvName,
		"LabelKey":      LabelKey,
	}
	for name, check := range checks {
		for _, in := range hostile {
			if err := check(in); err == nil {
				t.Errorf("%s(%q) = nil, want error", name, in)
			}
		}
	}
}

func TestValidNames(t *testing.T) {
	cases := []struct {
		check func(string) error
		in    string
	}{
		{ProjectName, "myapp"},
		{ProjectName, "my_app-2"},
		{ServiceName, "db"},
		{ServiceName, "Web_App-1"},
		{ContainerName, "myapp-db-1"},
		{NetworkName, "myapp_default"},
		{NetworkName, "a"},
		{VolumeName, "myapp_pgdata"},
		{Hostname, "db"},
		{Hostname, "api.example.test"},
		{EnvName, "POSTGRES_PASSWORD"},
		{EnvName, "_x"},
		{LabelKey, "dev.container-compose.project"},
	}
	for _, c := range cases {
		if err := c.check(c.in); err != nil {
			t.Errorf("unexpected error for %q: %v", c.in, err)
		}
	}
}

func TestSpecificRules(t *testing.T) {
	bad := []struct {
		name  string
		check func(string) error
		in    string
	}{
		{"project uppercase", ProjectName, "MyApp"},
		{"project too long", ProjectName, strings.Repeat("a", MaxProjectName+1)},
		{"service with dot", ServiceName, "web.api"},
		{"container with dot", ContainerName, "app-web.1"},
		{"container one char", ContainerName, "a"},
		{"container too long", ContainerName, strings.Repeat("a", 64)},
		{"network uppercase", NetworkName, "App_default"},
		{"network trailing dash", NetworkName, "app-"},
		{"hostname empty label", Hostname, "a..b"},
		{"hostname label too long", Hostname, strings.Repeat("a", 64)},
		{"hostname leading dash", Hostname, "-a.b"},
		{"env starts with digit", EnvName, "1A"},
		{"label key underscore", LabelKey, "dev.container_compose"},
		{"label key uppercase", LabelKey, "Dev.x"},
	}
	for _, c := range bad {
		if err := c.check(c.in); err == nil {
			t.Errorf("%s: %q accepted", c.name, c.in)
		}
	}
}

func TestIP(t *testing.T) {
	for _, in := range []string{"192.168.65.3", "::1", "fd88:a1eb::1"} {
		a, err := IP(in)
		if err != nil {
			t.Errorf("IP(%q): %v", in, err)
		}
		if a.String() == "" {
			t.Errorf("IP(%q): empty result", in)
		}
	}
	for _, in := range []string{"", "1.2.3.4\n5.6.7.8 evil", "1.2.3", "999.1.1.1", "fe80::1%en0", "1.2.3.4 ", "host"} {
		if _, err := IP(in); err == nil {
			t.Errorf("IP(%q) accepted", in)
		}
	}
}

func TestLabelValue(t *testing.T) {
	if err := LabelValue("myapp"); err != nil {
		t.Error(err)
	}
	for _, in := range []string{"a=b", "line\nbreak", "\x1b[0m", strings.Repeat("x", MaxLabelValue+1)} {
		if err := LabelValue(in); err == nil {
			t.Errorf("LabelValue(%q) accepted", in)
		}
	}
}

func TestEnvValue(t *testing.T) {
	// Values go through the process environment, not argv. Thus newlines and metacharacters are safe.
	for _, ok := range []string{"", "p@ss;w0rd$(id)", "multi\nline", "--flag"} {
		if err := EnvValue("X", ok); err != nil {
			t.Errorf("EnvValue(%q): %v", ok, err)
		}
	}
	if err := EnvValue("SECRET", "a\x00b"); err == nil {
		t.Error("NUL accepted")
	} else if strings.Contains(err.Error(), "a\x00b") {
		t.Error("error message leaks the value")
	}
}

func TestPortAndProtocol(t *testing.T) {
	for _, p := range []int{0, -1, 65536} {
		if Port(p) == nil {
			t.Errorf("Port(%d) accepted", p)
		}
	}
	if Port(5432) != nil || Protocol("udp") != nil {
		t.Error("valid port/protocol rejected")
	}
	if Protocol("sctp") == nil || Protocol("TCP") == nil {
		t.Error("invalid protocol accepted")
	}
}

func TestContainerPath(t *testing.T) {
	for _, ok := range []string{"/", "/data", "/var/lib/postgresql/data"} {
		if err := ContainerPath(ok); err != nil {
			t.Errorf("ContainerPath(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "data", "/a/../b", "/a/", "//a", "/a/./b", "/a\nb"} {
		if ContainerPath(bad) == nil {
			t.Errorf("ContainerPath(%q) accepted", bad)
		}
	}
}

func TestImageRef(t *testing.T) {
	for _, ok := range []string{"postgres:17", "docker.io/library/alpine:3.20", "ghcr.io/o/r@sha256:abc"} {
		if err := ImageRef(ok); err != nil {
			t.Errorf("ImageRef(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "--privileged", "a b", "a;b", "img\n", "$(id)"} {
		if ImageRef(bad) == nil {
			t.Errorf("ImageRef(%q) accepted", bad)
		}
	}
}

func TestErrorQuotesValue(t *testing.T) {
	err := ServiceName("bad\nname\x1b[31m")
	if err == nil {
		t.Fatal("accepted")
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "\n\x1b") {
		t.Errorf("error message contains raw control characters: %q", msg)
	}
}

func FuzzServiceName(f *testing.F) {
	for _, s := range append(hostile, "db", "web-1") {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ServiceName(s) != nil {
			return
		}
		// An accepted name must be safe as one path component and as one argv word.
		if strings.ContainsAny(s, "/\\.\x00\n\r\t =;|&$`'\"") || strings.HasPrefix(s, "-") {
			t.Fatalf("unsafe service name accepted: %q", s)
		}
	})
}

func TestContainerID(t *testing.T) {
	for _, ok := range []string{"web.shop-web-1", "shop-web-1", "a1"} {
		if err := ContainerID(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a", "-x", ".x", "a/b", "a b", "a\nb", strings.Repeat("a", 64)} {
		if err := ContainerID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestBuildNames(t *testing.T) {
	for _, f := range []func(string) error{BuildTarget, BuildSecretID} {
		for _, ok := range []string{"a", "npm_token", "Stage.1-x", strings.Repeat("a", MaxBuildName)} {
			if err := f(ok); err != nil {
				t.Errorf("%q: %v", ok, err)
			}
		}
		for _, bad := range []string{"", "-a", ".a", "../x", "a,b", "a=b", "a b", "a\"b", "a\n", strings.Repeat("a", MaxBuildName+1)} {
			if f(bad) == nil {
				t.Errorf("accepted %q", bad)
			}
		}
	}
}
