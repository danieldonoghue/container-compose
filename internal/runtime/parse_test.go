package runtime

import (
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixtures come from `container` 1.7.1 (APPLE_CONTAINER.md). We kept only our probe containers.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseRunningContainers(t *testing.T) {
	cs, err := ParseContainers(readFixture(t, "list-1.7.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("got %d containers, want 2", len(cs))
	}
	byID := map[string]Container{}
	for _, c := range cs {
		byID[c.ID] = c
	}
	ok := byID["ccprobe-ok"]
	if ok.State != StateRunning || ok.Image != "docker.io/library/alpine:3.20" {
		t.Errorf("unexpected container %+v", ok)
	}
	if ok.Labels["dev.container-compose.project"] != "ccprobe" || ok.Labels["dev.container-compose.service"] != "ok" {
		t.Errorf("labels %v", ok.Labels)
	}
	wantPort := Port{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 18080, ContainerPort: 80, Protocol: "tcp"}
	if len(ok.Ports) != 1 || ok.Ports[0] != wantPort {
		t.Errorf("ports %+v", ok.Ports)
	}
	if len(ok.Networks) != 1 || ok.Networks[0].Network != "default" || ok.Networks[0].IPv4 != netip.MustParsePrefix("192.168.64.7/24") {
		t.Errorf("networks %+v", ok.Networks)
	}
	if ok.Started.IsZero() {
		t.Error("startedDate not parsed")
	}
}

func TestParseCreatedContainers(t *testing.T) {
	cs, err := ParseContainers(readFixture(t, "list-created-1.7.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.State != StateStopped || len(c.Networks) != 0 || !c.Started.IsZero() {
			t.Errorf("a created container must be stopped, with no address: %+v", c)
		}
	}
}

func TestParseInspect(t *testing.T) {
	cs, err := ParseContainers(readFixture(t, "inspect-1.7.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].ID != "ccprobe-ok" {
		t.Fatalf("got %+v", cs)
	}
}

func TestParseNetworks(t *testing.T) {
	ns, err := ParseNetworks(readFixture(t, "networks-1.7.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) != 2 {
		t.Fatalf("got %+v", ns)
	}
	probe, def := ns[0], ns[1]
	if probe.ID != "ccprobe-net" || probe.Labels["dev.container-compose.project"] != "ccprobe" ||
		probe.Labels["dev.container-compose.network"] != "net" || probe.Subnet != netip.MustParsePrefix("192.168.65.0/24") {
		t.Errorf("user network %+v", probe)
	}
	if def.ID != "default" || def.Labels["com.apple.container.resource.role"] != "builtin" || def.Subnet != netip.MustParsePrefix("192.168.64.0/24") ||
		def.Gateway != netip.MustParseAddr("192.168.64.1") {
		t.Errorf("default network %+v", def)
	}
}

func TestParseRejectsBadValues(t *testing.T) {
	bad := []string{
		`{}`,
		`[{"id":"a1","status":{"networks":[{"network":"n","ipv4Address":"1.2.3.4/24\n5.6.7.8 evil"}]}}]`,
		`[{"id":"a1","status":{"networks":[{"network":"n","ipv4Address":"fe80::1/64"}]}}]`,
		`[{"id":"a1","configuration":{"publishedPorts":[{"hostAddress":"1.2.3.4","hostPort":0,"containerPort":80}]}}]`,
		`[{"id":"a1","configuration":{"publishedPorts":[{"hostAddress":"evil","hostPort":1,"containerPort":80}]}}]`,
	}
	for _, in := range bad {
		if _, err := ParseContainers([]byte(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
	if _, err := ParseNetworks([]byte(`[{"id":"n","status":{"ipv4Subnet":"x"}}]`)); err == nil {
		t.Error("accepted a bad subnet")
	}
}

func TestParseUnknownStateAndFields(t *testing.T) {
	cs, err := ParseContainers([]byte(`[{"id":"a1","newField":1,"status":{"state":"paused"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if cs[0].State != StateUnknown || cs[0].Labels == nil {
		t.Errorf("got %+v", cs[0])
	}
}

func TestParseVolumes(t *testing.T) {
	vs, err := ParseVolumes(readFixture(t, "volumes-1.7.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Name != "ccprobe-vol" || vs[0].Labels["dev.container-compose.volume"] != "data" {
		t.Errorf("got %+v", vs)
	}
}

func TestParseImageDigest(t *testing.T) {
	d, err := ParseImageDigest([]byte(`[{"configuration":{"descriptor":{"digest":"sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"}}}]`))
	if err != nil || d != "sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc" {
		t.Errorf("got %q, %v", d, err)
	}
	for _, bad := range []string{`[]`, `[{"configuration":{"descriptor":{"digest":"sha256:../x"}}}]`, `[{},{}]`} {
		if _, err := ParseImageDigest([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseImageDigests(t *testing.T) {
	good := "sha256:" + strings.Repeat("a", 64)
	ds, err := ParseImageDigests([]byte(`[{"configuration":{"descriptor":{"digest":"` + good + `"}}},{"configuration":{"descriptor":{"digest":"sha256:../x"}}}]`))
	if err != nil || len(ds) != 1 || ds[0] != good {
		t.Errorf("got %q, %v", ds, err)
	}
}

// A range is one published port with a count ([run] 1.7.1: -p 127.0.0.1:10000-10099:10000-10099/udp).
func TestParsePortRange(t *testing.T) {
	one := `[{"configuration":{"id":"ccprobe-range","image":{"reference":"alpine"},"labels":{},"publishedPorts":[{"containerPort":10000,"count":100,"hostAddress":"127.0.0.1","hostPort":10000,"proto":"udp"},{"containerPort":8088,"count":1,"hostAddress":"127.0.0.1","hostPort":8088,"proto":"tcp"}]},"status":{"state":"stopped","networks":[]}}]`
	cs, err := ParseContainers([]byte(one))
	if err != nil || len(cs) != 1 || len(cs[0].Ports) != 2 {
		t.Fatalf("got %+v, %v", cs, err)
	}
	if p := cs[0].Ports; p[0].Count != 100 || p[1].Count != 0 {
		t.Errorf("counts %+v", p)
	}
	bad := strings.Replace(one, `"count":100`, `"count":60000`, 1)
	if _, err := ParseContainers([]byte(bad)); err == nil {
		t.Error("accepted a range past port 65535")
	}
	bad = strings.Replace(one, `"proto":"udp"`, `"proto":"udp\u001b[2J"`, 1)
	if _, err := ParseContainers([]byte(bad)); err == nil {
		t.Error("accepted a protocol with an escape")
	}
}

// The shape of a one-file mount in `list --format json` of 1.7.1 [run].
func TestParseMounts(t *testing.T) {
	cs, err := ParseContainers([]byte(`[
	{"id":"a","configuration":{"mounts":[{"destination":"/run/secrets/x","options":["ro"],"source":"/s/secret-ab","type":{"virtiofs":{}}}]}},
	{"id":"b","configuration":{"mounts":[]}},
	{"id":"c","configuration":{}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cs[0].Mounts, []string{"/s/secret-ab"}) {
		t.Errorf("mounts %q", cs[0].Mounts)
	}
	if cs[1].Mounts == nil || len(cs[1].Mounts) != 0 {
		t.Errorf("no mounts must be an empty list: %#v", cs[1].Mounts)
	}
	if cs[2].Mounts != nil {
		t.Errorf("unknown mounts must be nil: %#v", cs[2].Mounts)
	}
	if cs, _ := ParseContainers(readFixture(t, "list-1.7.1.json")); cs[0].Mounts == nil {
		t.Error("the fixture has mounts")
	}
}
