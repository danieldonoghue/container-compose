package orchestrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danieldonoghue/container-compose/internal/plan"
	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

const (
	DefaultParallel    = 4
	DefaultWaitTimeout = 120 * time.Second
	rollbackTimeout    = 2 * time.Minute
	tailLines          = 20
)

type UpOptions struct {
	Services    []string // empty: all services
	Parallel    int      // the maximum number of services that do runtime work at the same time
	WaitTimeout time.Duration
	// Build builds each image with a build section before the start, also if the image exists.
	Build bool
	// OnlyExisting is for start and restart: a service without a container is an error, and a changed
	// configuration is not applied. A stale hosts file still makes the container again.
	OnlyExisting bool
}

// ContainerNameFor gives the container name of a service, for messages and --dry-run.
func ContainerNameFor(p *project.Project, service string) string {
	s, _ := p.Service(service)
	name, _ := serviceContainerName(p.Name, s)
	return name
}

// container is what up needs to make one container. env goes into an env file at create.
type container struct {
	spec     runtime.ContainerSpec
	env      map[string]string
	health   *project.HealthCheck
	svc      project.Service
	deps     []string  // all services that this service depends on, for the hosts file
	obsolete []string  // containers of this service with an earlier name
	resolv   string    // dns mode: the resolv file of the first network
	dns      *dnsState // dns mode: shared by the steps
	// start and restart: the image of a pull_policy always service is gone, so the hash is unknown.
	imageGone bool
}

func (o *Orchestrator) containerSpec(ctx context.Context, p *project.Project, s project.Service) (container, error) {
	proj := p.Name
	name, err := serviceContainerName(proj, s)
	if err != nil {
		return container{}, err
	}
	spec := runtime.ContainerSpec{
		Name:        name,
		Image:       s.Image,
		Command:     s.Command,
		WorkingDir:  s.WorkingDir,
		Networks:    s.Networks,
		CPUs:        s.CPUs,
		MemoryMiB:   s.MemoryMiB,
		UserLabels:  s.Process.Labels,
		User:        s.Process.User,
		CapAdd:      s.Process.CapAdd,
		CapDrop:     s.Process.CapDrop,
		Init:        s.Process.Init,
		ReadOnly:    s.Process.ReadOnly,
		TTY:         s.Process.TTY,
		Interactive: s.Process.StdinOpen,
		Platform:    s.Process.Platform,
		ShmSizeMiB:  s.Process.ShmSizeMiB,
		DNS:         s.Process.DNS,
		DNSSearch:   s.Process.DNSSearch,
		DNSOptions:  s.Process.DNSOptions,
	}
	for _, u := range s.Process.Ulimits {
		spec.Ulimits = append(spec.Ulimits, runtime.Ulimit{Name: u.Name, Soft: u.Soft, Hard: u.Hard})
	}
	if len(spec.Networks) == 0 {
		name, err := NetworkName(proj, defaultNetworkKey)
		if err != nil {
			return container{}, err
		}
		spec.Networks = []string{name}
	}
	if len(s.NetworkMACs) > 0 || s.MAC != "" {
		spec.NetworkMACs = maps.Clone(s.NetworkMACs)
		if spec.NetworkMACs == nil {
			spec.NetworkMACs = map[string]string{}
		}
		if s.MAC != "" {
			spec.NetworkMACs[spec.Networks[0]] = s.MAC
		}
	}
	for _, m := range s.Mounts {
		spec.Mounts = append(spec.Mounts, runtime.Mount{Type: runtime.MountType(m.Type), Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	for _, f := range s.Files {
		src, err := o.fileSource(ctx, p, f)
		if err != nil {
			return container{}, err
		}
		spec.Mounts = append(spec.Mounts, runtime.Mount{Type: runtime.MountBind, Source: src, Target: f.Target, ReadOnly: true})
	}
	for _, p := range s.Ports {
		spec.Ports = append(spec.Ports, runtime.Port{HostIP: p.HostIP, HostPort: p.HostPort, ContainerPort: p.ContainerPort, Protocol: p.Protocol, Count: p.Count})
	}
	// The runtime takes one executable. The other entrypoint words go before the command.
	if len(s.Entrypoint) > 0 {
		spec.Entrypoint = s.Entrypoint[0]
		spec.Command = append(append([]string{}, s.Entrypoint[1:]...), s.Command...)
	}
	hash := configHash(spec, s.Environment)
	if s.StopSignal != "" || s.StopTimeout > 0 {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00stop:%s:%v", hash, s.StopSignal, s.StopTimeout)))
		hash = hex.EncodeToString(sum[:])
	}
	spec.Labels = map[string]string{
		LabelProject:    proj,
		LabelService:    s.Name,
		LabelConfigHash: hash,
		LabelVersion:    o.Version,
	}
	if o.ProjectID != "" {
		spec.Labels[LabelProjectID] = o.ProjectID
	}
	if s.ContainerName != "" || s.Hostname != "" {
		spec.Labels[LabelContainerName] = name
	}
	if s.StopSignal != "" {
		spec.Labels[LabelStopSignal] = s.StopSignal
	}
	if s.StopTimeout > 0 {
		spec.Labels[LabelStopTimeout] = strconv.Itoa(int((s.StopTimeout + time.Second - 1) / time.Second))
	}
	return container{spec: spec, env: s.Environment, health: s.Health, svc: s}, nil
}

// fileSource gives the host path of a secret or a config: the file in the project, or a written file
// for a value from environment or content.
func (o *Orchestrator) fileSource(ctx context.Context, p *project.Project, f project.FileMount) (string, error) {
	for _, src := range p.Files {
		if src.Kind != f.Kind || src.Key != f.Key {
			continue
		}
		content := src.Content
		switch {
		case src.External != "":
			if o.Keychain == nil {
				return "", errors.New("internal error: no keychain")
			}
			v, err := o.Keychain(ctx, src.External)
			if err != nil {
				return "", fmt.Errorf("secret %s: %w", strconv.Quote(src.External), err)
			}
			content = v
		case !src.Inline:
			return src.File, nil
		}
		if o.Secrets == nil {
			return "", errors.New("internal error: no writer for secrets")
		}
		return o.Secrets.WriteSecretFile([]byte(content))
	}
	return "", fmt.Errorf("%s %s is not in the project", f.Kind, strconv.Quote(f.Key))
}

// journal holds what this `up` changed, so a failure can reverse it (D13).
type journal struct {
	mu       sync.Mutex
	networks []string // made by this up
	created  []string // containers made by this up
	started  []string // existing containers that this up only started
	replaced []string // containers that this up deleted to make again; they cannot come back
	dns      string   // a new DNS container that the rollback removes first (APPLE_CONTAINER.md §4)
}

func (j *journal) add(list *[]string, id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	*list = append(*list, id)
}

// Up runs the plan: the default network, then each service when its dependencies meet their
// conditions (DESIGN.md §7).
func (o *Orchestrator) Up(ctx context.Context, p *project.Project, opts UpOptions) (err error) {
	if opts.Parallel <= 0 {
		opts.Parallel = DefaultParallel
	}
	if opts.WaitTimeout <= 0 {
		opts.WaitTimeout = DefaultWaitTimeout
	}
	if opts.OnlyExisting && len(opts.Services) > 0 && p.Discovery != project.DiscoveryDNS {
		// A started service can have a new address. Its running dependents then have a stale hosts
		// file, so they are part of this start (DESIGN.md §8). The DNS container needs no restart.
		more, err := o.runningDependents(ctx, p, opts.Services)
		if err != nil {
			return err
		}
		opts.Services = append(slices.Clone(opts.Services), more...)
	}
	pl, err := plan.Build(p, opts.Services)
	if err != nil {
		return err
	}
	specs := map[string]container{}
	for _, st := range pl.Steps {
		s, _ := p.Service(st.Service)
		c, err := o.containerSpec(ctx, p, s)
		if err != nil {
			return err
		}
		if p.Discovery != project.DiscoveryDNS {
			c.deps = dependencies(p, st.Service) // the DNS container resolves the other services
		}
		if len(c.env) > 0 && o.Env == nil {
			return errors.New("internal error: no writer for environment values")
		}
		specs[st.Service] = c
	}

	if err := o.pullImages(ctx, p, pl, specs, opts); err != nil {
		return err
	}
	if err := o.buildImages(ctx, p, pl, specs, opts); err != nil {
		return err
	}
	if err := o.alwaysDigests(ctx, pl, specs, opts); err != nil {
		return err
	}
	if err := o.imageChecks(ctx, pl, specs); err != nil {
		return err
	}

	// The same MAC address twice on one network does not operate (APPLE_CONTAINER.md §4).
	macs := map[string]string{}
	for _, svc := range slices.Sorted(maps.Keys(specs)) {
		for n, m := range specs[svc].spec.NetworkMACs {
			if other, ok := macs[n+" "+m]; ok {
				return fmt.Errorf("services %s and %s have the same MAC address %s on network %s", strconv.Quote(other), strconv.Quote(svc), m, strconv.Quote(n))
			}
			macs[n+" "+m] = svc
		}
	}
	var dns *dnsState
	netSpecs := specs
	if p.Discovery == project.DiscoveryDNS {
		inputs, err := hostsInputs(p)
		if err != nil {
			return err
		}
		dns = &dnsState{proj: p.Name, inputs: inputs, networks: dnsNetworks(inputs)}
		dnsName, err := DNSContainerName(p.Name)
		if err != nil {
			return err
		}
		for _, c := range inputs {
			if c.spec.Name == dnsName {
				return fmt.Errorf("container name %s is the name of the DNS container", strconv.Quote(dnsName))
			}
		}
		// The DNS container is on each network of the project, so up makes them all. The key "" is
		// not a service name.
		netSpecs = maps.Clone(specs)
		netSpecs[""] = container{spec: runtime.ContainerSpec{Networks: dns.networks}}
	}

	// Find conflicts before the first change.
	createNetworks, err := o.checkNetworks(ctx, p, netSpecs)
	if err != nil {
		return err
	}
	containers, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	existing := map[string]*runtime.Container{}
	for i, c := range containers {
		for svc, want := range specs {
			if c.ID != want.spec.Name {
				continue
			}
			if !ownsContainer(c, p.Name, o.ProjectID) || c.Labels[LabelService] != svc {
				return fmt.Errorf("container %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(c.ID), strconv.Quote(p.Name))
			}
			existing[svc] = &containers[i]
		}
	}
	// A container of the project with another name for the same service is from an earlier
	// container_name or hostname. It must go before the new one starts (ports, name resolution).
	for _, c := range containers {
		svc := c.Labels[LabelService]
		if want, ok := specs[svc]; ok && ownsContainer(c, p.Name, o.ProjectID) && c.ID != want.spec.Name {
			want.obsolete = append(want.obsolete, c.ID)
			specs[svc] = want
		}
	}
	createVolumes, err := o.checkVolumes(ctx, p, specs)
	if err != nil {
		return err
	}

	j := &journal{}
	// After execute, the services run. A later error (cleanup) must not remove them.
	committed := false
	defer func() {
		if err != nil && !committed {
			if rbErr := o.rollback(ctx, j); rbErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
			}
		}
	}()
	for _, n := range createNetworks {
		labels := map[string]string{LabelProject: p.Name, LabelNetwork: n.Key, LabelVersion: o.Version}
		if o.ProjectID != "" {
			labels[LabelProjectID] = o.ProjectID
		}
		if n.Name != p.Name+"_"+n.Key {
			labels[LabelNetworkName] = n.Name
		}
		if err := o.RT.CreateNetwork(ctx, runtime.NetworkSpec{Name: n.Name, Labels: labels, Internal: n.Internal}); err != nil {
			return err
		}
		j.add(&j.networks, n.Name)
		o.say("Network", n.Name, "Created")
	}
	// A rollback never deletes a volume, also one that this up made (D13).
	for _, v := range createVolumes {
		labels := map[string]string{LabelProject: p.Name, LabelVolume: v.Key, LabelVersion: o.Version}
		if o.ProjectID != "" {
			labels[LabelProjectID] = o.ProjectID
		}
		if v.Name != p.Name+"_"+v.Key {
			labels[LabelVolumeName] = v.Name
		}
		if err := o.RT.CreateVolume(ctx, runtime.VolumeSpec{Name: v.Name, Labels: labels}); err != nil {
			return err
		}
		o.say("Volume", v.Name, "Created")
	}
	if dns != nil {
		paths, err := o.ensureDNS(ctx, p, dns, containers, j)
		if err != nil {
			return err
		}
		for svc, c := range specs {
			c.resolv, c.dns = paths[c.spec.Networks[0]], dns
			specs[svc] = c
		}
	}
	if err := o.execute(ctx, pl, specs, existing, j, opts); err != nil {
		return err
	}
	committed = true
	if dns == nil {
		// After a change to hosts mode, the services do not use the DNS container any more.
		if err := o.removeDNS(ctx, p.Name); err != nil {
			return err
		}
	}
	if err := o.removeUnusedFiles(ctx, p.Name); err != nil {
		return err
	}
	if o.PruneImageChecks != nil {
		return o.PruneImageChecks(ctx)
	}
	return nil
}

// removeUnusedFiles removes the hosts files that no container of the project uses, and the secret
// files that no container mounts (an old value stays until it is not in use).
func (o *Orchestrator) removeUnusedFiles(ctx context.Context, proj string) error {
	if o.Hosts == nil && o.Secrets == nil && o.DNS == nil {
		return nil
	}
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	var mounted []string
	mountsKnown := true
	for _, c := range cs {
		if ownsContainer(c, proj, o.ProjectID) && c.Labels[LabelHostsHash] != "" {
			keep[c.Labels[LabelHostsHash]] = true
		}
		// All containers: a file in use must stay, also if the labels of its container changed.
		mountsKnown = mountsKnown && c.Mounts != nil
		mounted = append(mounted, c.Mounts...)
	}
	var errs []error
	if o.Hosts != nil {
		errs = append(errs, o.Hosts.RemoveHostsFiles(keep))
	}
	if o.Secrets != nil && mountsKnown {
		errs = append(errs, o.Secrets.RemoveSecretFiles(mounted))
	}
	if o.DNS != nil && mountsKnown {
		errs = append(errs, o.DNS.PruneResolvFiles(mounted))
	}
	return errors.Join(errs...)
}

// runningDependents gives the services that depend on one of names (also through other services)
// and whose container runs.
func (o *Orchestrator) runningDependents(ctx context.Context, p *project.Project, names []string) ([]string, error) {
	cs, err := o.RT.ListContainers(ctx, false)
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, c := range cs {
		if ownsContainer(c, p.Name, o.ProjectID) && c.State == runtime.StateRunning {
			running[c.Labels[LabelService]] = true
		}
	}
	var out []string
	for _, s := range p.Services {
		if contains(names, s.Name) || !running[s.Name] {
			continue
		}
		for _, d := range dependencies(p, s.Name) {
			if contains(names, d) {
				out = append(out, s.Name)
				break
			}
		}
	}
	return out, nil
}

// buildImages builds a missing image (or each image with opts.Build), one at a time. The image digest
// goes into the config hash, so a new build makes the container again.
func (o *Orchestrator) buildImages(ctx context.Context, p *project.Project, pl *plan.Plan, specs map[string]container, opts UpOptions) error {
	for _, st := range pl.Steps {
		c := specs[st.Service]
		if c.svc.Build == nil {
			continue
		}
		digest, err := o.RT.ImageDigest(ctx, c.spec.Image)
		rebuild := opts.Build || (c.svc.PullPolicy == project.PullBuild && !opts.OnlyExisting)
		if rebuild || errors.Is(err, runtime.ErrNotFound) {
			if opts.OnlyExisting {
				return fmt.Errorf("service %s: image %s does not exist; use up or build", strconv.Quote(st.Service), strconv.Quote(c.spec.Image))
			}
			if err := o.build(ctx, p, c.svc, false, false); err != nil {
				return fmt.Errorf("service %s: %w", strconv.Quote(st.Service), err)
			}
			digest, err = o.RT.ImageDigest(ctx, c.spec.Image)
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(c.spec.Labels[LabelConfigHash] + "\x00" + digest))
		c.spec.Labels[LabelConfigHash] = hex.EncodeToString(sum[:])
		specs[st.Service] = c
	}
	return nil
}

// builtImages gives each image that a service with a build section makes. Such an image is local:
// pull_policy never and always do not apply to it (no pull, no check before the build).
func builtImages(services []project.Service) map[string]string {
	out := map[string]string{}
	for _, s := range services {
		if s.Build != nil && s.Image != "" {
			if _, ok := out[s.Image]; !ok {
				out[s.Image] = s.Name
			}
		}
	}
	return out
}

// pullImages applies pull_policy always and never before the builds. start and restart never pull.
func (o *Orchestrator) pullImages(ctx context.Context, p *project.Project, pl *plan.Plan, specs map[string]container, opts UpOptions) error {
	if opts.OnlyExisting {
		return nil
	}
	var steps []project.Service
	for _, st := range pl.Steps {
		steps = append(steps, specs[st.Service].svc)
	}
	builtHere := builtImages(steps)     // the builds of this run
	builtAll := builtImages(p.Services) // also services that this run does not start
	pulled := map[string]bool{}         // "<platform> <image>": each image one time
	for _, st := range pl.Steps {
		c := specs[st.Service]
		if c.svc.Build != nil {
			continue // always becomes build at load; never: a missing image is built
		}
		switch c.svc.PullPolicy {
		case project.PullNever:
			if _, ok := builtHere[c.spec.Image]; ok {
				continue
			}
			if _, err := o.RT.ImageDigest(ctx, c.spec.Image); errors.Is(err, runtime.ErrNotFound) {
				return fmt.Errorf("service %s: image %s is not on this Mac, and pull_policy is never; pull it with container image pull %s, or remove pull_policy",
					strconv.Quote(st.Service), strconv.Quote(c.spec.Image), c.spec.Image)
			} else if err != nil {
				return err
			}
		case project.PullAlways:
			platform := c.spec.Platform
			if platform != "linux/amd64" {
				platform = "" // arm64 in all its forms: one pull
			}
			key := platform + " " + c.spec.Image
			if pulled[key] {
				continue
			}
			pulled[key] = true
			if builder, ok := builtAll[c.spec.Image]; ok {
				o.say("Image", strconv.Quote(c.spec.Image), "Not pulled (service "+strconv.Quote(builder)+" builds it)")
				continue
			}
			o.say("Image", strconv.Quote(c.spec.Image), "Pulling")
			if err := o.RT.ImagePull(ctx, c.spec.Image, platform); err != nil {
				return fmt.Errorf("service %s: %w", strconv.Quote(st.Service), err)
			}
			o.say("Image", strconv.Quote(c.spec.Image), "Pulled")
		}
	}
	return nil
}

// alwaysDigests puts the local image digest into the configuration hash of each service with
// pull_policy always, after the pulls and the builds. So a new image replaces the container, and the
// hash of start agrees with the hash of up.
func (o *Orchestrator) alwaysDigests(ctx context.Context, pl *plan.Plan, specs map[string]container, opts UpOptions) error {
	for _, st := range pl.Steps {
		c := specs[st.Service]
		if c.svc.PullPolicy != project.PullAlways || c.svc.Build != nil {
			continue
		}
		digest, err := o.RT.ImageDigest(ctx, c.spec.Image)
		if errors.Is(err, runtime.ErrNotFound) && opts.OnlyExisting {
			c.imageGone = true // the existing container keeps its configuration
			specs[st.Service] = c
			continue
		} else if err != nil {
			return fmt.Errorf("service %s: %w", strconv.Quote(st.Service), err)
		}
		sum := sha256.Sum256([]byte(c.spec.Labels[LabelConfigHash] + "\x00" + digest))
		c.spec.Labels[LabelConfigHash] = hex.EncodeToString(sum[:])
		specs[st.Service] = c
	}
	return nil
}

// imageChecks gives a check from the image to each service that a dependent waits for with
// service_healthy and that has no check in the Compose file.
func (o *Orchestrator) imageChecks(ctx context.Context, pl *plan.Plan, specs map[string]container) error {
	for _, st := range pl.Steps {
		c := specs[st.Service]
		if !st.NeedsHealth || c.health != nil {
			continue
		}
		var hc *project.HealthCheck
		if o.ImageHealth != nil {
			var err error
			if hc, err = o.ImageHealth(ctx, c.spec.Image, c.spec.Platform); err != nil {
				return fmt.Errorf("service %s: %w", strconv.Quote(st.Service), err)
			}
		}
		if hc == nil {
			return project.Errorf("service %s: a dependent waits with service_healthy, but neither the Compose file nor the image %s has a healthcheck", strconv.Quote(st.Service), strconv.Quote(c.spec.Image))
		}
		c.health = hc
		specs[st.Service] = c
		o.say("Container", c.spec.Name, "Health check from the image")
	}
	return nil
}

// checkNetworks finds the networks that the selected services use, and gives the networks to make.
// A service without networks uses the default network of the project.
func (o *Orchestrator) checkNetworks(ctx context.Context, p *project.Project, specs map[string]container) ([]project.Network, error) {
	byName := map[string]project.Network{}
	for _, n := range p.Networks {
		byName[n.Name] = n
	}
	needed := map[string]bool{}
	for _, c := range specs {
		for _, n := range c.spec.Networks {
			needed[n] = true
			if _, ok := byName[n]; !ok {
				// Only the default network can be missing from p.Networks (a project without networks).
				byName[n] = project.Network{Key: defaultNetworkKey, Name: n}
			}
		}
	}
	nets, err := o.RT.ListNetworks(ctx)
	if err != nil {
		return nil, err
	}
	have := map[string]runtime.Network{}
	for _, n := range nets {
		have[n.ID] = n
	}
	var create []project.Network
	for _, name := range slices.Sorted(maps.Keys(needed)) {
		n := byName[name]
		rn, exists := have[name]
		switch {
		case n.External && !exists:
			return nil, fmt.Errorf("external network %s does not exist; make it first", strconv.Quote(name))
		case n.External:
			if err := o.checkShared("network", name, rn.Labels, p.Name); err != nil {
				return nil, err
			}
		case !exists:
			create = append(create, n)
		case !ownsNetwork(rn, p.Name, o.ProjectID) || rn.Labels[LabelNetwork] != n.Key:
			return nil, fmt.Errorf("network %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(name), strconv.Quote(p.Name))
		}
	}
	return create, nil
}

// checkVolumes finds the volumes that the selected services use. It gives the volumes to make. An
// external volume must exist. A volume that exists must belong to the project.
func (o *Orchestrator) checkVolumes(ctx context.Context, p *project.Project, specs map[string]container) ([]project.Volume, error) {
	needed := map[string]bool{}
	for _, c := range specs {
		for _, m := range c.spec.Mounts {
			if m.Type == runtime.MountVolume {
				needed[m.Source] = true
			}
		}
	}
	if len(needed) == 0 {
		return nil, nil
	}
	vols, err := o.RT.ListVolumes(ctx)
	if err != nil {
		return nil, err
	}
	have := map[string]runtime.Volume{}
	for _, v := range vols {
		have[v.Name] = v
	}
	var create []project.Volume
	for _, v := range p.Volumes {
		if !needed[v.Name] {
			continue
		}
		rv, exists := have[v.Name]
		switch {
		case v.External && !exists:
			return nil, fmt.Errorf("external volume %s does not exist; make it first", strconv.Quote(v.Name))
		case v.External:
			if err := o.checkShared("volume", v.Name, rv.Labels, p.Name); err != nil {
				return nil, err
			}
		case !exists:
			create = append(create, v)
		case !ownsVolume(rv, p.Name, o.ProjectID) || rv.Labels[LabelVolume] != v.Key:
			return nil, fmt.Errorf("volume %s exists, but project %s does not own it (labels do not agree)", strconv.Quote(v.Name), strconv.Quote(p.Name))
		}
	}
	return create, nil
}

// outcome has two signals. started: a service_started dependent can start. done: all work for the
// service has finished (completion of a one-shot service, a healthy check, or a failure).
type outcome struct {
	started, done chan struct{}
	once          sync.Once
	startErr      error // set before started is closed
	err           error // set before done is closed
}

func (o *outcome) markStarted(err error) {
	o.once.Do(func() {
		o.startErr = err
		close(o.started)
	})
}

func (o *outcome) finish(err error) {
	o.markStarted(err)
	o.err = err
	close(o.done)
}

// errSkipped marks a service that did not start because of an earlier failure. It is not a cause.
var errSkipped = errors.New("skipped")

func (o *Orchestrator) execute(ctx context.Context, pl *plan.Plan, specs map[string]container,
	existing map[string]*runtime.Container, j *journal, opts UpOptions) error {
	// After the first failure, no new work starts. Work in progress uses ctx, so it can complete.
	failCtx, fail := context.WithCancel(ctx)
	defer fail()
	sem := make(chan struct{}, opts.Parallel)
	outcomes := map[string]*outcome{}
	steps := map[string]plan.Step{}
	for _, st := range pl.Steps {
		outcomes[st.Service] = &outcome{started: make(chan struct{}), done: make(chan struct{})}
		steps[st.Service] = st
	}

	var wg sync.WaitGroup
	for _, st := range pl.Steps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := outcomes[st.Service]
			err := o.runStep(ctx, failCtx, st, specs, existing[st.Service], outcomes, steps, sem, j, opts)
			if err != nil && !errors.Is(err, errSkipped) && !st.OneShot {
				err = o.withLastLogs(ctx, specs[st.Service].spec.Name, err)
			}
			out.finish(err)
			if err != nil && !errors.Is(err, errSkipped) {
				fail()
			}
		}()
	}
	wg.Wait()

	var errs []error
	for _, st := range pl.Steps {
		if err := outcomes[st.Service].err; err != nil && !errors.Is(err, errSkipped) {
			errs = append(errs, fmt.Errorf("service %s: %w", strconv.Quote(st.Service), err))
		}
	}
	if len(errs) == 0 && ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Join(errs...)
}

// waitFor waits until the dependency meets the condition. A one-shot service signals started only
// when it completes, so its service_started dependents wait for the completion.
func waitFor(failCtx context.Context, w plan.Wait, dep *outcome) error {
	ch, errp := dep.done, &dep.err
	if w.Condition == project.ConditionStarted {
		ch, errp = dep.started, &dep.startErr
	}
	select {
	case <-ch:
	case <-failCtx.Done():
		return errSkipped
	}
	if *errp != nil {
		return errSkipped
	}
	return nil
}

func (o *Orchestrator) runStep(ctx, failCtx context.Context, st plan.Step, specs map[string]container, c *runtime.Container,
	outcomes map[string]*outcome, steps map[string]plan.Step, sem chan struct{}, j *journal, opts UpOptions) error {
	want := specs[st.Service]
	for _, w := range st.Waits {
		if err := waitFor(failCtx, w, outcomes[w.Service]); err != nil {
			return err
		}
	}
	select {
	case sem <- struct{}{}:
	case <-failCtx.Done():
		return errSkipped
	}
	err := func() error {
		defer func() { <-sem }()
		if failCtx.Err() != nil {
			return errSkipped
		}
		return o.bringUp(ctx, st, want, specs, c, j, opts)
	}()
	if err != nil || st.OneShot {
		return err
	}
	outcomes[st.Service].markStarted(nil)
	if st.NeedsHealth {
		return o.waitHealthy(ctx, want.spec.Name, want.health, opts.WaitTimeout)
	}
	return nil
}

// bringUp makes the container (or uses the existing one) and starts it. A one-shot service runs to
// completion.
func (o *Orchestrator) bringUp(ctx context.Context, st plan.Step, want container, specs map[string]container,
	c *runtime.Container, j *journal, opts UpOptions) error {
	spec := want.spec
	if o.Hosts != nil {
		path, hash, err := o.hostsFile(ctx, want, specs)
		if err != nil {
			return err
		}
		spec.Mounts = append(slices.Clone(spec.Mounts), runtime.Mount{Type: runtime.MountBind, Source: path, Target: "/etc/hosts", ReadOnly: true})
		spec.Labels = maps.Clone(spec.Labels)
		spec.Labels[LabelHostsHash] = hash
	}
	if want.resolv != "" {
		// The path is part of the configuration: a change of the mode makes the container again.
		spec.Mounts = append(slices.Clone(spec.Mounts), runtime.Mount{Type: runtime.MountBind, Source: want.resolv, Target: "/etc/resolv.conf", ReadOnly: true})
		spec.Labels = maps.Clone(spec.Labels)
		sum := sha256.Sum256([]byte(spec.Labels[LabelConfigHash] + "\x00resolv:" + want.resolv))
		spec.Labels[LabelConfigHash] = hex.EncodeToString(sum[:])
	}
	if c == nil && opts.OnlyExisting {
		return fmt.Errorf("there is no container; use up")
	}
	for _, id := range want.obsolete {
		if err := o.RT.Delete(ctx, id, true); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			return err
		}
		j.add(&j.replaced, id)
		o.say("Container", id, "Removed (name changed)")
	}
	if c != nil {
		// A container from a version before the project ID gets the label now.
		sameConfig := c.Labels[LabelConfigHash] == spec.Labels[LabelConfigHash] && c.Labels[LabelProjectID] == spec.Labels[LabelProjectID]
		if !sameConfig && opts.OnlyExisting {
			if !want.imageGone {
				o.say("Container", spec.Name, "Configuration changed; run up to apply it")
			}
			sameConfig = true
		}
		// A dependency got a new address, so the mounted hosts file is stale (DESIGN.md §8).
		stale := o.Hosts != nil && c.Labels[LabelHostsHash] != spec.Labels[LabelHostsHash]
		if sameConfig && !stale {
			switch {
			case st.OneShot && c.State == runtime.StateRunning:
				return errors.New("the container runs, so the tool cannot wait for it to complete; stop it first")
			case st.OneShot:
				return o.runOneShot(ctx, spec.Name, opts.WaitTimeout)
			case c.State == runtime.StateRunning:
				o.say("Container", spec.Name, "Running")
				return nil
			}
			if err := o.RT.Start(ctx, spec.Name); err != nil {
				return err
			}
			j.add(&j.started, spec.Name)
			o.say("Container", spec.Name, "Started")
			return o.afterStart(ctx, want.dns)
		}
		// The configuration changed. The runtime cannot change a container in place.
		if c.State == runtime.StateRunning {
			if err := o.stopContainer(ctx, *c, 0); err != nil {
				return err
			}
		}
		if err := o.RT.Delete(ctx, spec.Name, true); err != nil {
			return err
		}
		j.add(&j.replaced, spec.Name)
		reason := "configuration changed"
		if sameConfig {
			reason = "name resolution changed"
		}
		o.say("Container", spec.Name, "Removed ("+reason+")")
	}
	if err := o.create(ctx, spec, want.env); err != nil {
		return err
	}
	j.add(&j.created, spec.Name)
	o.say("Container", spec.Name, "Created")
	if st.OneShot {
		return o.runOneShot(ctx, spec.Name, opts.WaitTimeout)
	}
	if err := o.RT.Start(ctx, spec.Name); err != nil {
		return err
	}
	o.say("Container", spec.Name, "Started")
	return o.afterStart(ctx, want.dns)
}

// waitHealthy runs the check with the Docker timing rules: the first check after one interval; in
// the start period, the start interval and no count of failures; healthy at the first success;
// unhealthy after Retries failures in a row. limit is the time limit for the full wait.
func (o *Orchestrator) waitHealthy(ctx context.Context, id string, hc *project.HealthCheck, limit time.Duration) error {
	if hc == nil {
		return errors.New("internal error: no healthcheck")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	o.say("Container", id, "Waiting until healthy")
	start := time.Now()
	failures := 0
	var last *tailBuffer
	for {
		inStart := time.Since(start) < hc.StartPeriod
		next := hc.Interval
		if inStart {
			next = hc.StartInterval
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("did not become healthy in %v%s", limit, last.lines(tailLines))
			}
			return ctx.Err()
		case <-time.After(next):
		}
		last = &tailBuffer{max: 16 << 10}
		checkCtx, checkCancel := context.WithTimeout(ctx, hc.Timeout)
		code, err := o.RT.Exec(checkCtx, id, hc.Test, last)
		timedOut := errors.Is(checkCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		checkCancel()
		switch {
		case err == nil && code == 0:
			o.say("Container", id, "Healthy")
			return nil
		case err != nil && !timedOut && ctx.Err() == nil:
			return err
		}
		if !inStart {
			failures++
		}
		if failures >= hc.Retries {
			return fmt.Errorf("unhealthy after %d failed checks%s", failures, last.lines(tailLines))
		}
	}
}

// create writes the environment to a file only for the time of the create. The runtime stores the
// values (APPLE_CONTAINER.md §8).
func (o *Orchestrator) create(ctx context.Context, spec runtime.ContainerSpec, env map[string]string) error {
	if len(env) > 0 {
		path, remove, err := o.Env.WriteEnvFile(envFileContent(env))
		if err != nil {
			return err
		}
		defer o.removeFile(remove, "env file of "+spec.Name)
		spec.EnvFile = path
	}
	_, err := o.RT.Create(ctx, spec)
	return err
}

// withLastLogs adds the last log lines of the container to err. It runs before the rollback, which
// deletes the container. The runtime gives stderr after stdout (APPLE_CONTAINER.md §2).
func (o *Orchestrator) withLastLogs(ctx context.Context, id string, err error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tail := &tailBuffer{max: 64 << 10}
	if o.RT.Logs(ctx, id, runtime.LogOptions{Tail: tailLines / 2}, tail) != nil {
		return err
	}
	lines := tail.lines(tailLines / 2)
	if lines == "" {
		return err
	}
	return fmt.Errorf("%w%s", err, strings.Replace(lines, "last output", "last log lines", 1))
}

// runOneShot runs the container attached and waits for its exit code (D11).
func (o *Orchestrator) runOneShot(ctx context.Context, id string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	o.say("Container", id, "Running to completion")
	tail := &tailBuffer{max: 64 << 10}
	code, err := o.RT.RunAttached(ctx, id, tail)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("did not complete in %v%s", timeout, tail.lines(tailLines))
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("exited with code %d%s", code, tail.lines(tailLines))
	}
	o.say("Container", id, "Completed")
	return nil
}

// rollback reverses the journal from the last item to the first. It also runs after Ctrl-C, so it
// uses a context that the cancel of ctx does not stop.
func (o *Orchestrator) rollback(ctx context.Context, j *journal) error {
	base := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(base, rollbackTimeout)
	defer cancel()
	var errs []error
	// Stop each running container of the journal (also the new ones) at the same time, before the
	// first delete (APPLE_CONTAINER.md §4). A new container that does not stop is deleted with force.
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		errs = append(errs, err)
	}
	running := map[string]bool{}
	for _, c := range cs {
		running[c.ID] = c.State == runtime.StateRunning
	}
	var stops []string
	for _, id := range append(slices.Clone(j.started), j.created...) {
		if running[id] {
			stops = append(stops, id)
		}
	}
	stopErrs := make([]error, len(stops))
	var wg sync.WaitGroup
	for i, id := range stops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stopErrs[i] = o.RT.Stop(ctx, id, o.stopTimeout())
		}()
	}
	wg.Wait()
	for i, err := range stopErrs {
		switch {
		case err == nil:
			o.say("Container", stops[i], "Stopped (rollback)")
		case slices.Contains(j.started, stops[i]):
			errs = append(errs, err)
		}
	}
	// The deletes get their own time limit: slow stops must not leave new containers.
	ctx, cancel2 := context.WithTimeout(base, rollbackTimeout)
	defer cancel2()
	created := j.created
	if j.dns != "" {
		created = append(slices.DeleteFunc(slices.Clone(created), func(id string) bool { return id == j.dns }), j.dns)
	}
	for i := len(created) - 1; i >= 0; i-- {
		if err := o.RT.Delete(ctx, created[i], true); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		o.say("Container", created[i], "Removed (rollback)")
	}
	for i := len(j.networks) - 1; i >= 0; i-- {
		if err := o.RT.DeleteNetwork(ctx, j.networks[i]); err != nil {
			errs = append(errs, err)
			continue
		}
		o.say("Network", j.networks[i], "Removed (rollback)")
	}
	return errors.Join(errs...)
}

// tailBuffer keeps the last max bytes of the output of a one-shot service.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *tailBuffer) lines(n int) string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ls := strings.Split(strings.TrimRight(string(bytes.ToValidUTF8(t.buf, []byte("?"))), "\n"), "\n")
	if len(ls) == 1 && ls[0] == "" {
		return ""
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return "; last output:\n    " + strings.Join(ls, "\n    ")
}

// checkShared refuses an external network or volume that this tool made for another project, unless
// the user permits it: a cloned file must not mount the data of a project or join its network (T9).
func (o *Orchestrator) checkShared(kind, name string, labels map[string]string, proj string) error {
	owner := labels[LabelProject]
	if owner == "" || o.AllowShared || (owner == proj && sameProjectID(labels, o.ProjectID)) {
		return nil
	}
	return fmt.Errorf("external %s %s belongs to the project %s; use --allow-shared-resources if you trust this file",
		kind, strconv.Quote(name), strconv.Quote(owner))
}
