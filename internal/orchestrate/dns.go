package orchestrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/validate"
)

// DNSImage is the tested CoreDNS image, pinned by its digest (DESIGN.md D8).
const DNSImage = "docker.io/coredns/coredns:1.15.0@sha256:0a9d8c8ddf34347eb59aad9a8784f0710de88d6d112726d11d271f9bc6daca26"

const (
	// LabelRole marks a container of the tool that is not a service. "dns" is the only role.
	LabelRole = LabelPrefix + "role"
	roleDNS   = "dns"

	dnsMount    = "/etc/ccdns"
	dnsCorefile = "corefile"
	// CoreDNS reads a changed hosts file within dnsReload; dnsSettle is a safe wait for that.
	dnsReload = 500 * time.Millisecond
	dnsSettle = time.Second
)

// DNSWriter keeps the files of the DNS container (DESIGN.md §8).
type DNSWriter interface {
	DNSDir() (string, error)
	WriteDNSFile(name string, content []byte) (changed bool, err error)
	PruneDNSFiles(keep []string) error
	WriteResolvFile(name string, content []byte) (path string, err error)
	// PruneResolvFiles keeps each resolv file that is in inUse (mount sources).
	PruneResolvFiles(inUse []string) error
	RemoveDNSFiles() error
}

// DNSContainerName gives the name of the DNS container. A service container name always ends with a
// number or comes from container_name, which up compares with this name.
func DNSContainerName(proj string) (string, error) {
	name := proj + "-dns"
	return name, validate.ContainerName(name)
}

// fileKey gives the part of a file name for a network. No network name becomes a path (rule 3).
func fileKey(network string) string {
	sum := sha256.Sum256([]byte("v1\x00" + network))
	return hex.EncodeToString(sum[:8])
}

// dnsState is shared by the parallel steps of one up.
type dnsState struct {
	mu       sync.Mutex
	proj     string
	inputs   map[string]container // service -> name and networks
	networks []string             // sorted
	loaded   time.Time            // CoreDNS has the last change of a hosts file at this time
}

// dnsNetworks gives each network of each service, sorted.
func dnsNetworks(inputs map[string]container) []string {
	set := map[string]bool{}
	for _, c := range inputs {
		for _, n := range c.spec.Networks {
			set[n] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// renderCorefile gives one server block with a view for each network, then a block that only
// forwards. Each subnet is a parsed prefix and each file name is a hash, so no value adds syntax.
func renderCorefile(networks []string, subnets map[string]netip.Prefix) []byte {
	var b strings.Builder
	for i, n := range networks {
		fmt.Fprintf(&b, ".:53 {\n\tview n%d {\n\t\texpr incidr(client_ip(), '%s')\n\t}\n", i, subnets[n].Masked())
		fmt.Fprintf(&b, "\thosts %s/hosts-%s {\n\t\tttl 5\n\t\treload %s\n\t\tfallthrough\n\t}\n", dnsMount, fileKey(n), dnsReload)
		b.WriteString("\tforward . /etc/resolv.conf\n\terrors\n}\n")
	}
	b.WriteString(".:53 {\n\tforward . /etc/resolv.conf\n\terrors\n}\n")
	return []byte(b.String())
}

// renderNetworkHosts gives the hosts file of network n: the services on n, then the services on the
// other networks of the services whose first network is n (DESIGN.md §8). A name is used one time.
func renderNetworkHosts(n string, inputs map[string]container, running map[string]runtime.Container) []byte {
	sources := []string{n}
	more := map[string]bool{}
	for _, c := range inputs {
		if len(c.spec.Networks) > 0 && c.spec.Networks[0] == n {
			for _, m := range c.spec.Networks[1:] {
				more[m] = true
			}
		}
	}
	delete(more, n)
	sources = append(sources, slices.Sorted(maps.Keys(more))...)
	services := slices.Sorted(maps.Keys(inputs))
	used := map[string]bool{}
	var b strings.Builder
	for _, net := range sources {
		for _, svc := range services {
			want := inputs[svc]
			c, ok := running[svc]
			if !ok || !slices.Contains(want.spec.Networks, net) {
				continue
			}
			i := slices.IndexFunc(c.Networks, func(a runtime.Attachment) bool { return a.Network == net && a.IPv4.IsValid() })
			if i < 0 {
				continue
			}
			var names []string
			for _, name := range append(uniq(svc, c.ID), want.svc.Aliases[net]...) {
				if !used[name] {
					used[name] = true
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				fmt.Fprintf(&b, "%s\t%s\n", c.Networks[i].IPv4.Addr(), strings.Join(names, " "))
			}
		}
	}
	return []byte(b.String())
}

// syncDNS writes the hosts file of each network from the running containers. It tells if a file
// changed.
func (o *Orchestrator) syncDNS(ctx context.Context, st *dnsState) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return false, err
	}
	running := map[string]runtime.Container{}
	for _, c := range cs {
		svc := c.Labels[LabelService]
		if want, ok := st.inputs[svc]; ok && c.ID == want.spec.Name && c.State == runtime.StateRunning && ownsContainer(c, st.proj, o.ProjectID) {
			running[svc] = c
		}
	}
	changed := false
	for _, n := range st.networks {
		ch, err := o.DNS.WriteDNSFile("hosts-"+fileKey(n), renderNetworkHosts(n, st.inputs, running))
		if err != nil {
			return false, err
		}
		changed = changed || ch
	}
	if changed {
		st.loaded = time.Now().Add(dnsSettle)
	}
	return changed, nil
}

// afterStart updates the names after a service started, and waits for the reload of CoreDNS, so a
// dependent that starts next can resolve the service.
func (o *Orchestrator) afterStart(ctx context.Context, st *dnsState) error {
	if st == nil {
		return nil
	}
	if _, err := o.syncDNS(ctx, st); err != nil {
		return err
	}
	return settle(ctx, st)
}

// settle waits until CoreDNS has the last change, also a change that a parallel step wrote.
func settle(ctx context.Context, st *dnsState) error {
	st.mu.Lock()
	wait := time.Until(st.loaded)
	st.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ensureDNS makes or starts the DNS container, and writes its files and the resolv files. It gives
// the path of the resolv file of each network.
func (o *Orchestrator) ensureDNS(ctx context.Context, p *project.Project, st *dnsState, existing []runtime.Container, j *journal) (map[string]string, error) {
	if o.DNS == nil {
		return nil, errors.New("internal error: no writer for DNS files")
	}
	name, err := DNSContainerName(p.Name)
	if err != nil {
		return nil, err
	}
	nets, err := o.RT.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	subnets := map[string]netip.Prefix{}
	for _, n := range nets {
		subnets[n.ID] = n.Subnet
	}
	for _, n := range st.networks {
		if !subnets[n].IsValid() || !subnets[n].Addr().Is4() {
			return nil, fmt.Errorf("network %s has no IPv4 subnet", strconv.Quote(n))
		}
	}
	corefile := renderCorefile(st.networks, subnets)
	if _, err := o.DNS.WriteDNSFile(dnsCorefile, corefile); err != nil {
		return nil, err
	}
	// A service that started outside the tool can have a new address.
	if _, err := o.syncDNS(ctx, st); err != nil {
		return nil, err
	}
	keep := []string{dnsCorefile}
	for _, n := range st.networks {
		keep = append(keep, "hosts-"+fileKey(n))
	}
	if err := o.DNS.PruneDNSFiles(keep); err != nil {
		return nil, err
	}
	dir, err := o.DNS.DNSDir()
	if err != nil {
		return nil, err
	}
	spec := runtime.ContainerSpec{
		Name:      name,
		Image:     DNSImage,
		Command:   []string{"-conf", dnsMount + "/" + dnsCorefile},
		Networks:  st.networks,
		CPUs:      1,
		MemoryMiB: 256,
		Mounts:    []runtime.Mount{{Type: runtime.MountBind, Source: dir, Target: dnsMount, ReadOnly: true}},
	}
	// CoreDNS reads the Corefile only at its start, so a new Corefile makes the container again.
	sum := sha256.Sum256(append([]byte(configHash(spec, nil)+"\x00"), corefile...))
	spec.Labels = map[string]string{LabelProject: p.Name, LabelRole: roleDNS, LabelVersion: o.Version,
		LabelConfigHash: hex.EncodeToString(sum[:])}
	if o.ProjectID != "" {
		spec.Labels[LabelProjectID] = o.ProjectID
	}
	if err := o.bringUpDNS(ctx, spec, existing, j); err != nil {
		return nil, err
	}
	c, err := o.RT.Inspect(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := settle(ctx, st); err != nil {
		return nil, err
	}
	// Only the first network of a service needs a resolv file (item 4 of DESIGN.md §8). A file that a
	// container still mounts (a service that this up did not make again) also gets the new address.
	first := map[string]bool{}
	for _, c := range st.inputs {
		if len(c.spec.Networks) > 0 {
			first[c.spec.Networks[0]] = true
		}
	}
	for _, c := range existing {
		for _, m := range c.Mounts {
			for _, n := range st.networks {
				if filepath.Base(m) == "resolv-"+fileKey(n) {
					first[n] = true
				}
			}
		}
	}
	paths := map[string]string{}
	for _, n := range st.networks {
		if !first[n] {
			continue
		}
		i := slices.IndexFunc(c.Networks, func(a runtime.Attachment) bool { return a.Network == n && a.IPv4.IsValid() })
		if i < 0 {
			return nil, fmt.Errorf("the DNS container has no address on network %s", strconv.Quote(n))
		}
		path, err := o.DNS.WriteResolvFile("resolv-"+fileKey(n), fmt.Appendf(nil, "nameserver %s\n", c.Networks[i].IPv4.Addr()))
		if err != nil {
			return nil, err
		}
		paths[n] = path
	}
	return paths, nil
}

func (o *Orchestrator) bringUpDNS(ctx context.Context, spec runtime.ContainerSpec, existing []runtime.Container, j *journal) error {
	i := slices.IndexFunc(existing, func(c runtime.Container) bool { return c.ID == spec.Name })
	if i >= 0 {
		c := existing[i]
		if !ownsContainer(c, spec.Labels[LabelProject], o.ProjectID) || c.Labels[LabelRole] != roleDNS {
			return fmt.Errorf("container %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(c.ID), strconv.Quote(spec.Labels[LabelProject]))
		}
		same := c.Labels[LabelConfigHash] == spec.Labels[LabelConfigHash] && c.Labels[LabelProjectID] == spec.Labels[LabelProjectID]
		switch {
		case same && c.State == runtime.StateRunning:
			return nil
		case same:
			if err := o.RT.Start(ctx, spec.Name); err != nil {
				return err
			}
			j.add(&j.started, spec.Name)
			o.say("Container", spec.Name, "Started")
			return nil
		}
		if c.State == runtime.StateRunning {
			if err := o.stopContainer(ctx, c, 0); err != nil {
				return err
			}
		}
		if err := o.RT.Delete(ctx, spec.Name, true); err != nil {
			return err
		}
		j.add(&j.replaced, spec.Name)
		o.say("Container", spec.Name, "Removed (configuration changed)")
	}
	if err := o.create(ctx, spec, nil); err != nil {
		return err
	}
	// A new DNS container that replaced one stays after a rollback: running services can use its
	// address already.
	if i < 0 {
		j.add(&j.created, spec.Name)
		j.dns = spec.Name
	}
	o.say("Container", spec.Name, "Created")
	if err := o.RT.Start(ctx, spec.Name); err != nil {
		return err
	}
	o.say("Container", spec.Name, "Started")
	return nil
}

// removeDNS removes the DNS container of the project and its files, if no service uses them. A
// service that this up did not make again (up <service>) can still mount a resolv file.
func (o *Orchestrator) removeDNS(ctx context.Context, proj string) error {
	name, err := DNSContainerName(proj)
	if err != nil {
		return err
	}
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	exists, inUse := false, false
	for _, c := range cs {
		switch {
		case !ownsContainer(c, proj, o.ProjectID):
		case c.Labels[LabelRole] == roleDNS:
			exists = c.ID == name
		case c.Mounts == nil || slices.ContainsFunc(c.Mounts, func(m string) bool { return strings.HasPrefix(filepath.Base(m), "resolv-") }):
			inUse = true
		}
	}
	if inUse {
		if exists {
			o.say("Container", name, "Kept (a service still uses it; run up for all services)")
		}
		return nil
	}
	if exists {
		if err := o.RT.Delete(ctx, name, true); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			return err
		}
		o.say("Container", name, "Removed (discovery is hosts)")
	}
	if o.DNS == nil {
		return nil
	}
	return o.DNS.RemoveDNSFiles()
}

// displayService gives the service of a container for ps and logs. The DNS container has no service,
// and a service name cannot contain parentheses.
func displayService(c runtime.Container) string {
	if c.Labels[LabelRole] == roleDNS {
		return "(" + roleDNS + ")"
	}
	return c.Labels[LabelService]
}

// selected tells if a command for these service names (all if none) includes the container. The DNS
// container has the name "(dns)", and also "dns" if no container of the project is for a service dns.
func selected(c runtime.Container, services []string, all []runtime.Container) bool {
	if len(services) == 0 {
		return true
	}
	if c.Labels[LabelRole] != roleDNS {
		return slices.Contains(services, c.Labels[LabelService])
	}
	if slices.Contains(services, displayService(c)) {
		return true
	}
	return slices.Contains(services, roleDNS) && !slices.ContainsFunc(all, func(o runtime.Container) bool {
		return o.Labels[LabelService] == roleDNS && o.Labels[LabelProject] == c.Labels[LabelProject]
	})
}
