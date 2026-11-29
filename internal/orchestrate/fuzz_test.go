package orchestrate

import (
	"bytes"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/validate"
)

// FuzzRenderHosts checks that values which pass the loader checks cannot add a line to a hosts file
// (SECURITY.md T3).
func FuzzRenderHosts(f *testing.F) {
	f.Add("web", "db.local", "api", "10.0.0.5", "extra.test", true)
	f.Add("a\nb", "x y", "1.2.3.4 evil", "::1", "h", false)
	f.Fuzz(func(t *testing.T, hostname, alias, extra, ip, peerSvc string, gateway bool) {
		keep := func(s string) []string {
			if validate.Hostname(s) == nil {
				return []string{s}
			}
			return nil
		}
		self := project.Service{Name: "app"}
		if validate.Hostname(hostname) == nil {
			self.Hostname = hostname
		}
		addr, err := validate.IP(ip)
		if err != nil {
			addr = netip.MustParseAddr("10.0.0.9")
		}
		if hs := keep(extra); hs != nil {
			self.ExtraHosts = []project.HostEntry{{IP: addr, Hosts: hs}, {Gateway: true, Hosts: hs}}
		}
		var peers []peer
		if validate.ServiceName(peerSvc) == nil {
			peers = append(peers, peer{service: peerSvc, container: "p-" + peerSvc + "-1", ip: addr, aliases: keep(alias)})
		}
		gw := netip.Addr{}
		if gateway {
			gw = netip.MustParseAddr("192.168.64.1")
		}
		out := string(renderHosts(self, "p-app-1", peers, gw))
		want := 3 + len(peers) + len(self.ExtraHosts)
		if gateway {
			want++
		} else if len(self.ExtraHosts) > 0 {
			want-- // host-gateway needs a gateway
		}
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(lines) != want || strings.ContainsAny(out, "\r\x00") {
			t.Fatalf("%d lines, want %d:\n%s", len(lines), want, out)
		}
		for _, l := range lines {
			ipPart, names, ok := strings.Cut(l, "\t")
			if _, err := netip.ParseAddr(ipPart); !ok || err != nil || names == "" || strings.Contains(names, "#") {
				t.Errorf("bad line %q", l)
			}
		}
	})
}

// FuzzPrefixWriter checks that each output line has the prefix and that no input byte is lost.
func FuzzPrefixWriter(f *testing.F) {
	f.Add([]byte("a\nb\n"), uint8(1))
	f.Add([]byte("no newline"), uint8(3))
	f.Add([]byte("\n\n\x1b[2J\n"), uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		var out bytes.Buffer
		var mu sync.Mutex
		w := &prefixWriter{out: &out, mu: &mu, prefix: []byte("s | ")}
		n := int(step) + 1
		for i := 0; i < len(data); i += n {
			w.Write(data[i:min(i+n, len(data))])
		}
		w.Flush()
		if len(data) == 0 {
			if out.Len() != 0 {
				t.Errorf("output for no input: %q", out.String())
			}
			return
		}
		var got []byte
		for _, l := range strings.SplitAfter(out.String(), "\n") {
			if l == "" {
				continue
			}
			rest, ok := strings.CutPrefix(l, "s | ")
			if !ok {
				t.Fatalf("line without prefix: %q", l)
			}
			got = append(got, rest...)
		}
		want := data
		if data[len(data)-1] != '\n' {
			want = append(append([]byte{}, data...), '\n')
		}
		// Lines longer than maxLine get an extra newline; the fuzzer inputs are shorter.
		if !bytes.Equal(got, want) && len(data) < maxLine {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}
