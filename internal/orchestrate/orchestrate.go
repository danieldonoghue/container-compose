package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

const (
	DefaultStopTimeout = 10 * time.Second // the Compose default
	rollbackTimeout    = 2 * time.Minute
)

type Orchestrator struct {
	RT          runtime.Runtime
	Progress    io.Writer // lines such as "Container web-app-1  Started"
	Version     string
	StopTimeout time.Duration
}

func (o *Orchestrator) say(kind, name, what string) {
	if o.Progress != nil {
		fmt.Fprintf(o.Progress, "%s %s  %s\n", kind, name, what)
	}
}

// journal holds what this `up` changed, so a failure can reverse it (D13).
type journal struct {
	network  string   // made by this up
	created  []string // containers made by this up
	started  []string // existing containers that this up only started
	replaced []string // containers that this up deleted to make again
}

// Up makes the default network and one container for each selected service, and starts them. Milestone 2
// has no dependencies, so the sequence is the sorted service names.
func (o *Orchestrator) Up(ctx context.Context, p *project.Project, services []string) (err error) {
	selected, err := selectServices(p, services)
	if err != nil {
		return err
	}
	for _, s := range selected {
		if len(s.DependsOn) > 0 {
			return project.Errorf("service %s: depends_on: not implemented yet", strconv.Quote(s.Name))
		}
	}
	netName, err := NetworkName(p.Name, defaultNetworkKey)
	if err != nil {
		return err
	}
	specs := make([]runtime.ContainerSpec, 0, len(selected))
	for _, s := range selected {
		spec, err := o.containerSpec(p.Name, s, netName)
		if err != nil {
			return err
		}
		specs = append(specs, spec)
	}

	j := &journal{}
	defer func() {
		if err != nil {
			if rbErr := o.rollback(ctx, j); rbErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
			}
		}
	}()

	if err := o.ensureNetwork(ctx, p.Name, netName, j); err != nil {
		return err
	}
	existing, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	byID := map[string]runtime.Container{}
	for _, c := range existing {
		byID[c.ID] = c
	}
	for _, spec := range specs {
		if err := o.upContainer(ctx, p.Name, spec, byID, j); err != nil {
			return err
		}
	}
	return nil
}

func selectServices(p *project.Project, names []string) ([]project.Service, error) {
	if len(names) == 0 {
		return p.Services, nil
	}
	var out []project.Service
	for _, n := range names {
		s, ok := p.Service(n)
		if !ok {
			return nil, project.Errorf("no such service: %s", strconv.Quote(n))
		}
		if !slices.ContainsFunc(out, func(x project.Service) bool { return x.Name == n }) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out, nil
}

func (o *Orchestrator) containerSpec(proj string, s project.Service, netName string) (runtime.ContainerSpec, error) {
	name, err := serviceContainerName(proj, s)
	if err != nil {
		return runtime.ContainerSpec{}, err
	}
	spec := runtime.ContainerSpec{
		Name:       name,
		Image:      s.Image,
		Command:    s.Command,
		WorkingDir: s.WorkingDir,
		Networks:   []string{netName},
	}
	// The runtime takes one executable. The other entrypoint words go before the command.
	if len(s.Entrypoint) > 0 {
		spec.Entrypoint = s.Entrypoint[0]
		spec.Command = append(append([]string{}, s.Entrypoint[1:]...), s.Command...)
	}
	spec.Labels = map[string]string{
		LabelProject:    proj,
		LabelService:    s.Name,
		LabelConfigHash: configHash(spec),
		LabelVersion:    o.Version,
	}
	if s.ContainerName != "" {
		spec.Labels[LabelContainerName] = s.ContainerName
	}
	return spec, nil
}

func (o *Orchestrator) ensureNetwork(ctx context.Context, proj, name string, j *journal) error {
	nets, err := o.RT.ListNetworks(ctx)
	if err != nil {
		return err
	}
	for _, n := range nets {
		if n.ID != name {
			continue
		}
		if !ownsNetwork(n, proj) {
			return fmt.Errorf("network %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(name), strconv.Quote(proj))
		}
		return nil
	}
	err = o.RT.CreateNetwork(ctx, runtime.NetworkSpec{Name: name, Labels: map[string]string{
		LabelProject: proj,
		LabelNetwork: defaultNetworkKey,
		LabelVersion: o.Version,
	}})
	if err != nil {
		return err
	}
	j.network = name
	o.say("Network", name, "Created")
	return nil
}

func (o *Orchestrator) upContainer(ctx context.Context, proj string, spec runtime.ContainerSpec, byID map[string]runtime.Container, j *journal) error {
	if c, ok := byID[spec.Name]; ok {
		if !ownsContainer(c, proj) {
			return fmt.Errorf("container %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(spec.Name), strconv.Quote(proj))
		}
		if c.Labels[LabelConfigHash] == spec.Labels[LabelConfigHash] {
			if c.State == runtime.StateRunning {
				o.say("Container", spec.Name, "Running")
				return nil
			}
			if err := o.RT.Start(ctx, spec.Name); err != nil {
				return err
			}
			j.started = append(j.started, spec.Name)
			o.say("Container", spec.Name, "Started")
			return nil
		}
		// The configuration changed. The runtime cannot change a container in place.
		if c.State == runtime.StateRunning {
			if err := o.RT.Stop(ctx, spec.Name, o.stopTimeout()); err != nil {
				return err
			}
		}
		if err := o.RT.Delete(ctx, spec.Name, true); err != nil {
			return err
		}
		j.replaced = append(j.replaced, spec.Name)
		o.say("Container", spec.Name, "Removed (configuration changed)")
	}
	if _, err := o.RT.Create(ctx, spec); err != nil {
		return err
	}
	j.created = append(j.created, spec.Name)
	o.say("Container", spec.Name, "Created")
	if err := o.RT.Start(ctx, spec.Name); err != nil {
		return err
	}
	o.say("Container", spec.Name, "Started")
	return nil
}

func (o *Orchestrator) stopTimeout() time.Duration {
	if o.StopTimeout > 0 {
		return o.StopTimeout
	}
	return DefaultStopTimeout
}

// rollback reverses the journal from the last item to the first. It also runs after Ctrl-C, so it
// uses a context that the cancel of ctx does not stop.
func (o *Orchestrator) rollback(ctx context.Context, j *journal) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	var errs []error
	for i := len(j.created) - 1; i >= 0; i-- {
		if err := o.RT.Delete(ctx, j.created[i], true); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		o.say("Container", j.created[i], "Removed (rollback)")
	}
	for i := len(j.started) - 1; i >= 0; i-- {
		if err := o.RT.Stop(ctx, j.started[i], o.stopTimeout()); err != nil {
			errs = append(errs, err)
			continue
		}
		o.say("Container", j.started[i], "Stopped (rollback)")
	}
	if j.network != "" {
		if err := o.RT.DeleteNetwork(ctx, j.network); err != nil {
			errs = append(errs, err)
		} else {
			o.say("Network", j.network, "Removed (rollback)")
		}
	}
	return errors.Join(errs...)
}

// Down stops and deletes all containers and networks that the project owns. It deletes nothing that
// has a correct label but a wrong name, and it tells the user about such resources.
func (o *Orchestrator) Down(ctx context.Context, proj string) error {
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	var owned []runtime.Container
	for _, c := range containers {
		switch {
		case ownsContainer(c, proj):
			owned = append(owned, c)
		case c.Labels[LabelProject] == proj:
			o.say("Container", strconv.Quote(c.ID), "Skipped (project label, but the name does not agree)")
		}
	}
	sort.Slice(owned, func(i, k int) bool { return owned[i].ID > owned[k].ID })

	var errs []error
	for _, c := range owned {
		if c.State == runtime.StateRunning || c.State == runtime.StateStopping {
			// If the stop fails, the forced delete below stops the container.
			if err := o.RT.Stop(ctx, c.ID, o.stopTimeout()); err != nil {
				o.say("Container", c.ID, "Stop failed: "+strconv.Quote(err.Error()))
			} else {
				o.say("Container", c.ID, "Stopped")
			}
		}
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
		case ownsNetwork(n, proj):
			if err := o.RT.DeleteNetwork(ctx, n.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			o.say("Network", n.ID, "Removed")
		case n.Labels[LabelProject] == proj:
			o.say("Network", strconv.Quote(n.ID), "Skipped (project label, but the name does not agree)")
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
}

// PS lists the containers that the project owns, sorted by name. Without all, it lists only running
// containers.
func (o *Orchestrator) PS(ctx context.Context, proj string, services []string, all bool) ([]Row, error) {
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	rows := []Row{}
	for _, c := range containers {
		if !ownsContainer(c, proj) || (!all && c.State != runtime.StateRunning) {
			continue
		}
		svc := c.Labels[LabelService]
		if len(services) > 0 && !slices.Contains(services, svc) {
			continue
		}
		r := Row{Name: c.ID, Service: svc, State: c.State, Image: c.Image, Ports: c.Ports, IPs: []string{}}
		if r.Ports == nil {
			r.Ports = []runtime.Port{} // JSON output gives [] and not null
		}
		for _, a := range c.Networks {
			if a.IPv4.IsValid() {
				r.IPs = append(r.IPs, a.IPv4.Addr().String())
			}
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, k int) bool { return rows[i].Name < rows[k].Name })
	return rows, nil
}
