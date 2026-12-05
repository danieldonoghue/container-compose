package orchestrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

const DefaultStopTimeout = 10 * time.Second // the Compose default

// SecretWriter writes the value of a secret or a config to a file and gives its path.
type SecretWriter interface {
	WriteSecretFile(content []byte) (string, error)
	// RemoveSecretFiles keeps each file that is in inUse (mount sources). nil removes all.
	RemoveSecretFiles(inUse []string) error
}

// EnvWriter writes the environment values of one container to a file that only the user can read.
type EnvWriter interface {
	WriteEnvFile(data []byte) (path string, remove func() error, err error)
}

type Orchestrator struct {
	RT      runtime.Runtime
	Env     EnvWriter   // needed only for services with environment values
	Hosts   HostsWriter // nil: no generated hosts files
	DNS     DNSWriter   // needed only for discovery: dns
	Secrets SecretWriter
	// Keychain gives the value of an external secret (DESIGN.md D20).
	Keychain func(ctx context.Context, name string) (string, error)
	// ImageHealth gives the HEALTHCHECK of an image, or nil. up uses it only for a service_healthy
	// dependency without a check in the Compose file.
	ImageHealth func(ctx context.Context, image, platform string) (*project.HealthCheck, error)
	// PruneImageChecks removes the image check cache of images that are not local any more.
	PruneImageChecks func(ctx context.Context) error
	Progress         io.Writer // lines such as "Container web-app-1  Started"
	Version          string
	// ProjectID is state.ProjectID of the loaded Compose file, or "" when only -p names the project.
	ProjectID string
	// AllowShared permits an external network or volume that the tool made for another project.
	AllowShared bool
	StopTimeout time.Duration

	mu sync.Mutex // for Progress: up does work in parallel
}

// removeFile calls remove and warns if a file with a secret value stays. The stale cleanup of the
// state directory removes it later (SECURITY.md §3).
func (o *Orchestrator) removeFile(remove func() error, what string) {
	if err := remove(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.say("Warning:", what, "the temporary file stays: "+err.Error())
	}
}

func (o *Orchestrator) say(kind, name, what string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.Progress != nil {
		fmt.Fprintf(o.Progress, "%s %s  %s\n", kind, name, what)
	}
}

// stopContainer uses the stop_signal and stop_grace_period of the container (from its labels). A
// timeout more than 0 replaces the time limit (stop -t).
func (o *Orchestrator) stopContainer(ctx context.Context, c runtime.Container, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = o.stopTimeout()
		if secs, err := strconv.Atoi(c.Labels[LabelStopTimeout]); err == nil && secs >= 0 && secs <= 3600 {
			timeout = time.Duration(secs) * time.Second
		}
	}
	if sig := c.Labels[LabelStopSignal]; sig != "" {
		return o.RT.StopSignal(ctx, c.ID, timeout, sig)
	}
	return o.RT.Stop(ctx, c.ID, timeout)
}

func (o *Orchestrator) stopTimeout() time.Duration {
	if o.StopTimeout > 0 {
		return o.StopTimeout
	}
	return DefaultStopTimeout
}

// Down stops and deletes all containers and networks that the project owns. It deletes nothing that
// has a correct label but a wrong name, and it tells the user about such resources.
type DownOptions struct {
	Volumes bool // also delete the volumes of the project; never external volumes
	// Order is the sequence of the services (dependents first) for the starts of the stops, the messages
	// and the deletes. Other containers follow, by name.
	Order []string
}

// sortForStop sorts the containers by order (dependents first), then by name, with the DNS container
// first. The stops run at the same time (stopAll); the order is the order of the starts and messages.
func sortForStop(cs []runtime.Container, order []string) {
	pos := map[string]int{}
	for i, s := range order {
		pos[s] = i
	}
	rank := func(c runtime.Container) int {
		if c.Labels[LabelRole] == roleDNS {
			return -1
		}
		if i, ok := pos[c.Labels[LabelService]]; ok {
			return i
		}
		return len(order)
	}
	sort.SliceStable(cs, func(i, k int) bool {
		if ri, rk := rank(cs[i]), rank(cs[k]); ri != rk {
			return ri < rk
		}
		return cs[i].ID > cs[k].ID
	})
}

// Stop stops the running containers of the selected services (all if none), in the order sequence.
func (o *Orchestrator) Stop(ctx context.Context, proj string, services, order []string, timeout time.Duration) error {
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	var run []runtime.Container
	for _, c := range cs {
		svc := c.Labels[LabelService]
		if ownsContainer(c, proj, o.ProjectID) && c.State == runtime.StateRunning && (len(services) == 0 || contains(services, svc)) {
			run = append(run, c)
		}
	}
	sortForStop(run, order)
	var errs []error
	for i, err := range o.stopAll(ctx, run, timeout) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		o.say("Container", run[i].ID, "Stopped")
	}
	return errors.Join(errs...)
}

// stopAll stops the containers at the same time, so each stop begins while the other containers still
// run. A restarted container on two networks failed to stop after the other containers on its
// networks had stopped, and vmnet broke (APPLE_CONTAINER.md §4). It gives one error for each container.
func (o *Orchestrator) stopAll(ctx context.Context, cs []runtime.Container, timeout time.Duration) []error {
	errs := make([]error, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = o.stopContainer(ctx, c, timeout)
		}()
	}
	wg.Wait()
	return errs
}

func (o *Orchestrator) Down(ctx context.Context, proj string, opts DownOptions) error {
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	var owned []runtime.Container
	for _, c := range containers {
		switch {
		case ownsContainer(c, proj, o.ProjectID):
			owned = append(owned, c)
		case c.Labels[LabelProject] == proj:
			o.say("Container", strconv.Quote(c.ID), "Skipped (project label, but the name does not agree)")
		}
	}
	sortForStop(owned, opts.Order)

	// Two passes: all stops (at the same time) come before the first delete (APPLE_CONTAINER.md §4).
	var running []runtime.Container
	for _, c := range owned {
		if c.State == runtime.StateRunning || c.State == runtime.StateStopping {
			running = append(running, c)
		}
	}
	for i, err := range o.stopAll(ctx, running, 0) {
		// If the stop fails, the forced delete below stops the container.
		if err != nil {
			o.say("Container", running[i].ID, "Stop failed: "+strconv.Quote(err.Error()))
		} else {
			o.say("Container", running[i].ID, "Stopped")
		}
	}
	var errs []error
	for _, c := range owned {
		if err := o.RT.Delete(ctx, c.ID, true); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		o.say("Container", c.ID, "Removed")
	}

	nets, err := o.RT.ListNetworks(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, n := range nets {
		switch {
		case ownsNetwork(n, proj, o.ProjectID):
			if err := o.RT.DeleteNetwork(ctx, n.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			o.say("Network", n.ID, "Removed")
		case n.Labels[LabelProject] == proj:
			o.say("Network", strconv.Quote(n.ID), "Skipped (project label, but the name does not agree)")
		}
	}
	if o.Hosts != nil && len(errs) == 0 {
		if err := o.Hosts.RemoveHostsFiles(nil); err != nil {
			errs = append(errs, err)
		}
	}
	if o.DNS != nil && len(errs) == 0 {
		if err := o.DNS.RemoveDNSFiles(); err != nil {
			errs = append(errs, err)
		}
	}
	if o.Secrets != nil && len(errs) == 0 {
		if err := o.Secrets.RemoveSecretFiles(nil); err != nil {
			errs = append(errs, err)
		}
	}
	if !opts.Volumes {
		return errors.Join(errs...)
	}
	vols, err := o.RT.ListVolumes(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, v := range vols {
		switch {
		case ownsVolume(v, proj, o.ProjectID):
			if err := o.RT.DeleteVolume(ctx, v.Name); err != nil {
				errs = append(errs, err)
				continue
			}
			o.say("Volume", v.Name, "Removed")
		case v.Labels[LabelProject] == proj:
			o.say("Volume", strconv.Quote(v.Name), "Skipped (project label, but the name does not agree)")
		}
	}
	return errors.Join(errs...)
}

type Row struct {
	Name    string         `json:"name"`
	Service string         `json:"service"`
	State   runtime.State  `json:"state"`
	Image   string         `json:"image"`
	Ports   []runtime.Port `json:"ports"`
	IPs     []string       `json:"ips"`
	// HostsStale: a dependency has a new address since the hosts file was made. up or restart makes it again.
	HostsStale bool `json:"hosts_stale,omitempty"`
}

// PS lists the containers that the project owns, sorted by name. Without all, it lists only running
// containers.
// PS lists the containers of the project. With the project of the Compose file (p not nil), it also
// finds stale hosts files.
func (o *Orchestrator) PS(ctx context.Context, proj string, services []string, all bool, p *project.Project) ([]Row, error) {
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	var inputs map[string]container
	if p != nil {
		if inputs, err = hostsInputs(p); err != nil {
			return nil, err
		}
	}
	rows := []Row{}
	for _, c := range containers {
		if !ownsContainer(c, proj, o.ProjectID) || (!all && c.State != runtime.StateRunning) {
			continue
		}
		svc := c.Labels[LabelService]
		if !selected(c, services, containers) {
			continue
		}
		r := Row{Name: c.ID, Service: displayService(c), State: c.State, Image: c.Image, Ports: c.Ports, IPs: []string{}}
		if r.Ports == nil {
			r.Ports = []runtime.Port{} // JSON output gives [] and not null
		}
		for _, a := range c.Networks {
			if a.IPv4.IsValid() {
				r.IPs = append(r.IPs, a.IPv4.Addr().String())
			}
		}
		if want, ok := inputs[svc]; ok && want.spec.Name == c.ID && c.State == runtime.StateRunning && c.Labels[LabelHostsHash] != "" {
			content, err := o.hostsContent(ctx, want, inputs)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(content)
			r.HostsStale = hex.EncodeToString(sum[:]) != c.Labels[LabelHostsHash]
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, k int) bool { return rows[i].Name < rows[k].Name })
	return rows, nil
}

// ProjectIDs gives the project-id labels of the containers, networks and volumes of the project. With
// only -p, down uses them to find the state directories.
func (o *Orchestrator) ProjectIDs(ctx context.Context, proj string) ([]string, error) {
	ids := map[string]bool{}
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	for _, c := range containers {
		if ownsContainer(c, proj, o.ProjectID) {
			ids[c.Labels[LabelProjectID]] = true
		}
	}
	nets, err := o.RT.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range nets {
		if ownsNetwork(n, proj, o.ProjectID) {
			ids[n.Labels[LabelProjectID]] = true
		}
	}
	delete(ids, "")
	return slices.Sorted(maps.Keys(ids)), nil
}
