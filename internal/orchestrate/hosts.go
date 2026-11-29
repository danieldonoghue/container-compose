package orchestrate

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

// HostsWriter writes a generated hosts file and gives its path and its sha256 (DESIGN.md §8).
type HostsWriter interface {
	WriteHostsFile(content []byte) (path, hash string, err error)
	RemoveHostsFiles(keep map[string]bool) error
}

type peer struct {
	service   string
	container string
	ip        netip.Addr
	aliases   []string
}

// renderHosts gives the same content for the same input. Each value is a validated type or name, so no
// value can add a line (SECURITY.md T3).
func renderHosts(self project.Service, selfContainer string, peers []peer, gateway netip.Addr) []byte {
	var b strings.Builder
	b.WriteString("127.0.0.1\tlocalhost\n")
	b.WriteString("::1\tlocalhost ip6-localhost ip6-loopback\n")
	self127 := uniq(selfContainer, self.Name)
	if self.Hostname != "" && !slices.Contains(self127, self.Hostname) {
		self127 = append(self127, self.Hostname)
	}
	fmt.Fprintf(&b, "127.0.1.1\t%s\n", strings.Join(self127, " "))
	sort.Slice(peers, func(i, j int) bool { return peers[i].service < peers[j].service })
	for _, p := range peers {
		names := append(uniq(p.service, p.container), p.aliases...)
		fmt.Fprintf(&b, "%s\t%s\n", p.ip, strings.Join(names, " "))
	}
	for _, e := range self.ExtraHosts {
		ip := e.IP
		if e.Gateway {
			if !gateway.IsValid() {
				continue
			}
			ip = gateway
		}
		fmt.Fprintf(&b, "%s\t%s\n", ip, strings.Join(e.Hosts, " "))
	}
	// The Mac, as in Docker. Only services that listen on the gateway address are reachable
	// (APPLE_CONTAINER.md §4).
	if gateway.IsValid() {
		fmt.Fprintf(&b, "%s\thost.docker.internal host.containers.internal\n", gateway)
	}
	return []byte(b.String())
}

func uniq(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// dependencies gives the services that s depends on, also through other services, sorted.
func dependencies(p *project.Project, s string) []string {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(n string) {
		svc, ok := p.Service(n)
		if !ok {
			return
		}
		for _, d := range svc.DependsOn {
			if !seen[d.Service] {
				seen[d.Service] = true
				walk(d.Service)
			}
		}
	}
	walk(s)
	delete(seen, s)
	return slices.Sorted(func(yield func(string) bool) {
		for k := range seen {
			if !yield(k) {
				return
			}
		}
	})
}

// hostsFile writes the hosts file of want from the current addresses of its dependencies. A
// dependency that does not run (for example a one-shot service) has no address and no line.
func (o *Orchestrator) hostsFile(ctx context.Context, want container, all map[string]container) (path, hash string, err error) {
	content, err := o.hostsContent(ctx, want, all)
	if err != nil {
		return "", "", err
	}
	return o.Hosts.WriteHostsFile(content)
}

// hostsContent gives the hosts file that the container needs now, from the addresses of its running
// dependencies. It changes nothing, so ps can use it too.
func (o *Orchestrator) hostsContent(ctx context.Context, want container, all map[string]container) ([]byte, error) {
	var peers []peer
	for _, d := range want.deps {
		dc, ok := all[d]
		if !ok {
			continue
		}
		c, err := o.RT.Inspect(ctx, dc.spec.Name)
		if err != nil || c.State != runtime.StateRunning {
			continue
		}
		// Use the first network of this container that the dependency is also on.
		for _, net := range want.spec.Networks {
			i := slices.IndexFunc(c.Networks, func(a runtime.Attachment) bool { return a.Network == net && a.IPv4.IsValid() })
			if i < 0 {
				continue
			}
			peers = append(peers, peer{service: d, container: dc.spec.Name, ip: c.Networks[i].IPv4.Addr(), aliases: dc.svc.Aliases[net]})
			break
		}
	}
	var gateway netip.Addr
	if len(want.spec.Networks) > 0 {
		nets, err := o.RT.ListNetworks(ctx)
		if err != nil {
			return nil, err
		}
		for _, n := range nets {
			if n.ID == want.spec.Networks[0] {
				gateway = n.Gateway
			}
		}
	}
	return renderHosts(want.svc, want.spec.Name, peers, gateway), nil
}

// hostsInputs gives the parts of a container that the hosts file needs, without the side effects of
// containerSpec (secret files, keychain).
func hostsInputs(p *project.Project) (map[string]container, error) {
	all := map[string]container{}
	for _, s := range p.Services {
		name, err := serviceContainerName(p.Name, s)
		if err != nil {
			return nil, err
		}
		nets := s.Networks
		if len(nets) == 0 {
			def, err := NetworkName(p.Name, defaultNetworkKey)
			if err != nil {
				return nil, err
			}
			nets = []string{def}
		}
		all[s.Name] = container{spec: runtime.ContainerSpec{Name: name, Networks: nets}, svc: s, deps: dependencies(p, s.Name)}
	}
	return all, nil
}
