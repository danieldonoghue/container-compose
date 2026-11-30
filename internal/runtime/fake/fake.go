// Package fake is an in-memory Runtime for unit tests. It copies the behavior of `container` 1.7.1
// that the orchestrator depends on (APPLE_CONTAINER.md §2 and §4).
package fake

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/danieldonoghue/container-compose/internal/runtime"
)

type Runtime struct {
	mu         sync.Mutex
	pulled     map[string]string            // ref -> platform of the last ImagePull
	saved      map[string]string            // ref -> platform of the last ImageSave
	built      map[string]runtime.BuildSpec // tag -> the last BuildSpec
	containers map[string]*entry
	networks   map[string]runtime.Network
	volumes    map[string]runtime.Volume
	nextIP     uint32
	calls      []string
	failures   map[string]error
	exits      map[string]attachedResult
	images     map[string]fakeImage
	builds     int
	signals    []string
	execs      map[string][]attachedResult
	logs       map[string]string
	now        time.Time
}

type entry struct {
	env   map[string]string // read from spec.EnvFile at create, as the runtime does
	spec  runtime.ContainerSpec
	state runtime.State
	nets  []runtime.Attachment
	start time.Time
}

var _ runtime.Runtime = (*Runtime)(nil)

func New() *Runtime {
	return &Runtime{
		containers: map[string]*entry{},
		networks: map[string]runtime.Network{
			"default": {ID: "default", Labels: map[string]string{"com.apple.container.resource.role": "builtin"},
				Subnet: netip.MustParsePrefix("192.168.64.0/24"), Gateway: netip.MustParseAddr("192.168.64.1")},
		},
		volumes:  map[string]runtime.Volume{},
		nextIP:   2,
		failures: map[string]error{},
		exits:    map[string]attachedResult{},
		images:   map[string]fakeImage{},
		execs:    map[string][]attachedResult{},
		logs:     map[string]string{},
		now:      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

// FailOn makes the next call of op ("create", "start", "stop", "delete", "network create" and so on)
// on id return err. Use id "" for calls without an ID.
func (f *Runtime) FailOn(op, id string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[op+" "+id] = err
}

// Calls returns the calls in sequence, for example "start p-s-1".
func (f *Runtime) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// AddContainer puts a container in place without a recorded call, for example one that another
// tool made.
func (f *Runtime) AddContainer(spec runtime.ContainerSpec, running bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := &entry{spec: spec, state: runtime.StateStopped}
	f.containers[spec.Name] = e
	if running {
		f.startLocked(e)
	}
}

// Env gives the environment that the container got from its env file.
func (f *Runtime) Env(id string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.containers[id]; ok {
		return maps.Clone(e.env)
	}
	return nil
}

// Spec gives the spec of a container, so a test can examine the argv.
func (f *Runtime) Spec(id string) runtime.ContainerSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.containers[id]; ok {
		return e.spec
	}
	return runtime.ContainerSpec{}
}

func (f *Runtime) AddNetwork(n runtime.Network) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks[n.ID] = n
}

func (f *Runtime) record(op, id string) error {
	f.calls = append(f.calls, op+" "+id)
	key := op + " " + id
	if err, ok := f.failures[key]; ok {
		delete(f.failures, key)
		return err
	}
	return nil
}

func (f *Runtime) ListContainers(ctx context.Context, all bool) ([]runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("list", ""); err != nil {
		return nil, err
	}
	out := []runtime.Container{}
	for _, e := range f.containers {
		if all || e.state == runtime.StateRunning {
			out = append(out, e.view())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *Runtime) Inspect(ctx context.Context, id string) (runtime.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("inspect", id); err != nil {
		return runtime.Container{}, err
	}
	e, ok := f.containers[id]
	if !ok {
		return runtime.Container{}, notFound("container", id)
	}
	return e.view(), nil
}

func (f *Runtime) Create(ctx context.Context, spec runtime.ContainerSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("create", spec.Name); err != nil {
		return "", err
	}
	// The fake uses the real argv builder, so it rejects the same values as the adapter.
	if _, err := runtime.CreateArgs(spec); err != nil {
		return "", err
	}
	if _, ok := f.containers[spec.Name]; ok {
		return "", fmt.Errorf("container %s already exists", spec.Name)
	}
	for _, n := range spec.Networks {
		if _, ok := f.networks[n]; !ok {
			return "", notFound("network", n)
		}
	}
	// The runtime makes a missing named volume, without labels (APPLE_CONTAINER.md §5).
	for _, m := range spec.Mounts {
		if _, ok := f.volumes[m.Source]; m.Type == runtime.MountVolume && !ok {
			f.volumes[m.Source] = runtime.Volume{Name: m.Source, Labels: map[string]string{}}
		}
	}
	env := map[string]string{}
	if spec.EnvFile != "" {
		b, err := os.ReadFile(spec.EnvFile)
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				return "", fmt.Errorf("env file line %q has no '='", line)
			}
			env[k] = v
		}
	}
	spec.Labels = maps.Clone(spec.Labels)
	spec.Command = slices.Clone(spec.Command)
	spec.Networks = slices.Clone(spec.Networks)
	spec.Ports = slices.Clone(spec.Ports)
	spec.Mounts = slices.Clone(spec.Mounts)
	f.containers[spec.Name] = &entry{spec: spec, env: env, state: runtime.StateStopped}
	return spec.Name, nil
}

func (f *Runtime) Start(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("start", id); err != nil {
		return err
	}
	e, ok := f.containers[id]
	if !ok {
		return notFound("container", id)
	}
	if e.state != runtime.StateRunning {
		f.startLocked(e)
	}
	return nil
}

// startLocked gives a new address at each start, the same as the real runtime.
func (f *Runtime) startLocked(e *entry) {
	e.state = runtime.StateRunning
	f.now = f.now.Add(time.Second)
	e.start = f.now
	e.nets = nil
	nets := e.spec.Networks
	if len(nets) == 0 {
		nets = []string{"default"}
	}
	for _, n := range nets {
		ip := netip.AddrFrom4([4]byte{192, 168, 64 + byte(f.nextIP/250), byte(2 + f.nextIP%250)})
		f.nextIP++
		e.nets = append(e.nets, runtime.Attachment{Network: n, IPv4: netip.PrefixFrom(ip, 24)})
	}
}

type attachedResult struct {
	code   int
	output string
}

// SetExit sets the exit code and the output of the process of id for RunAttached. The default is 0.
func (f *Runtime) SetExit(id string, code int, output string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exits[id] = attachedResult{code, output}
}

// RunAttached starts the container, gives the output and the exit code, and stops the container.
func (f *Runtime) RunAttached(ctx context.Context, id string, out io.Writer) (int, error) {
	f.mu.Lock()
	if err := f.record("start --attach", id); err != nil {
		f.mu.Unlock()
		return -1, err
	}
	e, ok := f.containers[id]
	if !ok {
		f.mu.Unlock()
		return -1, notFound("container", id)
	}
	f.startLocked(e)
	r := f.exits[id]
	e.state = runtime.StateStopped
	e.nets = nil
	f.mu.Unlock()
	if r.output != "" {
		io.WriteString(out, r.output)
	}
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	return r.code, nil
}

// SetExecResults gives the results of the next Exec calls on id, one for each call. After the last
// one, Exec gives exit code 0.
func (f *Runtime) SetExecResults(id string, codes ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range codes {
		f.execs[id] = append(f.execs[id], attachedResult{code: c, output: fmt.Sprintf("check gave %d\n", c)})
	}
}

func (f *Runtime) Exec(ctx context.Context, id string, argv []string, out io.Writer) (int, error) {
	f.mu.Lock()
	if err := f.record("exec", id); err != nil {
		f.mu.Unlock()
		return -1, err
	}
	if _, err := runtime.ExecArgs(id, argv); err != nil {
		f.mu.Unlock()
		return -1, err
	}
	e, ok := f.containers[id]
	if !ok || e.state != runtime.StateRunning {
		f.mu.Unlock()
		return -1, fmt.Errorf("container %s is not running", id)
	}
	var r attachedResult
	if q := f.execs[id]; len(q) > 0 {
		r, f.execs[id] = q[0], q[1:]
	}
	f.mu.Unlock()
	io.WriteString(out, r.output)
	return r.code, ctx.Err()
}

// ExecInteractive runs like Exec. It copies stdin to stdout when the command is "cat".
func (f *Runtime) ExecInteractive(ctx context.Context, id string, spec runtime.ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if _, err := runtime.ExecInteractiveArgs(id, spec); err != nil {
		return -1, err
	}
	if spec.Interactive && len(spec.Argv) == 1 && spec.Argv[0] == "cat" && stdin != nil {
		io.Copy(stdout, stdin)
	}
	return f.Exec(ctx, id, spec.Argv, stdout)
}

// SetLogs sets the log output of a container.
func (f *Runtime) SetLogs(id, output string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs[id] = output
}

// Logs writes the log output. With Follow, it then waits until ctx ends, as the runtime does.
func (f *Runtime) Logs(ctx context.Context, id string, opts runtime.LogOptions, out io.Writer) error {
	f.mu.Lock()
	if err := f.record("logs", id); err != nil {
		f.mu.Unlock()
		return err
	}
	if _, ok := f.containers[id]; !ok {
		f.mu.Unlock()
		return notFound("container", id)
	}
	text := f.logs[id]
	f.mu.Unlock()
	if opts.Tail > 0 {
		lines := strings.SplitAfter(text, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > opts.Tail {
			lines = lines[len(lines)-opts.Tail:]
		}
		text = strings.Join(lines, "")
	}
	io.WriteString(out, text)
	if opts.Follow {
		<-ctx.Done()
	}
	return nil
}

// StopSignal records the call as "stop <id>" and keeps the signal and the time limit for tests.
func (f *Runtime) StopSignal(ctx context.Context, id string, timeout time.Duration, signal string) error {
	if _, err := runtime.StopSignalArgs(id, timeout, signal); err != nil {
		return err
	}
	f.mu.Lock()
	f.signals = append(f.signals, fmt.Sprintf("%s %s %v", id, signal, timeout))
	f.mu.Unlock()
	return f.Stop(ctx, id, timeout)
}

// Signals gives "<id> <signal> <timeout>" for each StopSignal call.
func (f *Runtime) Signals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.signals)
}

func (f *Runtime) Stop(ctx context.Context, id string, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("stop", id); err != nil {
		return err
	}
	e, ok := f.containers[id]
	if !ok {
		return notFound("container", id)
	}
	e.state = runtime.StateStopped
	e.nets = nil
	return nil
}

func (f *Runtime) Delete(ctx context.Context, id string, force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("delete", id); err != nil {
		return err
	}
	e, ok := f.containers[id]
	if !ok {
		return notFound("container", id)
	}
	if e.state == runtime.StateRunning && !force {
		return fmt.Errorf("container %s is running", id)
	}
	delete(f.containers, id)
	return nil
}

func (f *Runtime) ListNetworks(ctx context.Context) ([]runtime.Network, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("network list", ""); err != nil {
		return nil, err
	}
	out := []runtime.Network{}
	for _, n := range f.networks {
		n.Labels = maps.Clone(n.Labels)
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *Runtime) CreateNetwork(ctx context.Context, spec runtime.NetworkSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("network create", spec.Name); err != nil {
		return err
	}
	if _, err := runtime.NetworkCreateArgs(spec); err != nil {
		return err
	}
	if _, ok := f.networks[spec.Name]; ok {
		return fmt.Errorf("network %s already exists", spec.Name)
	}
	third := byte(65 + len(f.networks))
	f.networks[spec.Name] = runtime.Network{ID: spec.Name, Labels: maps.Clone(spec.Labels),
		Subnet: netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, third, 0}), 24), Gateway: netip.AddrFrom4([4]byte{192, 168, third, 1})}
	return nil
}

// DeleteNetwork fails while a container refers to the network, also a stopped container.
func (f *Runtime) DeleteNetwork(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("network delete", name); err != nil {
		return err
	}
	if _, ok := f.networks[name]; !ok {
		return notFound("network", name)
	}
	for id, e := range f.containers {
		if slices.Contains(e.spec.Networks, name) {
			return fmt.Errorf("cannot delete network %s with referring container %s", name, id)
		}
	}
	delete(f.networks, name)
	return nil
}

type fakeImage struct {
	digest string
	tar    []byte
	remote bool // true: ImagePull must run first
}

// SetImage makes an image with this digest and saved tar. With remote, the image is in a registry only.
func (f *Runtime) SetImage(ref, digest string, tar []byte, remote bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[ref] = fakeImage{digest: digest, tar: tar, remote: remote}
}

func (f *Runtime) ImageDigest(ctx context.Context, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("image inspect", ref); err != nil {
		return "", err
	}
	img, ok := f.images[ref]
	if !ok || img.remote {
		return "", notFound("image", ref)
	}
	return img.digest, nil
}

func (f *Runtime) ImageDigests(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("image list", ""); err != nil {
		return nil, err
	}
	out := []string{}
	for _, img := range f.images {
		if !img.remote {
			out = append(out, img.digest)
		}
	}
	sort.Strings(out)
	return out, nil
}

// DeleteImage removes an image, as `container image delete` does.
func (f *Runtime) DeleteImage(ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.images, ref)
}

// Build makes a local image with a new digest at each build.
func (f *Runtime) Build(ctx context.Context, spec runtime.BuildSpec, out io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("build", spec.Tag); err != nil {
		return err
	}
	if _, err := runtime.BuildArgs(spec); err != nil {
		return err
	}
	if f.built == nil {
		f.built = map[string]runtime.BuildSpec{}
	}
	f.built[spec.Tag] = spec
	f.builds++
	f.images[spec.Tag] = fakeImage{digest: fmt.Sprintf("sha256:%064x", f.builds)}
	io.WriteString(out, "built "+spec.Tag+"\n")
	return nil
}

func (f *Runtime) ImagePull(ctx context.Context, ref, platform string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pulled == nil {
		f.pulled = map[string]string{}
	}
	f.pulled[ref] = platform
	if err := f.record("image pull", ref); err != nil {
		return err
	}
	img, ok := f.images[ref]
	if !ok {
		return notFound("image", ref)
	}
	img.remote = false
	f.images[ref] = img
	return nil
}

func (f *Runtime) ImageSave(ctx context.Context, ref, path, platform string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("image save", ref); err != nil {
		return err
	}
	if _, err := runtime.ImageSaveArgs(ref, path, platform); err != nil {
		return err
	}
	if f.saved == nil {
		f.saved = map[string]string{}
	}
	f.saved[ref] = platform
	img, ok := f.images[ref]
	if !ok || img.remote {
		return notFound("image", ref)
	}
	return os.WriteFile(path, img.tar, 0o600)
}

func (f *Runtime) ListVolumes(ctx context.Context) ([]runtime.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("volume list", ""); err != nil {
		return nil, err
	}
	out := []runtime.Volume{}
	for _, v := range f.volumes {
		v.Labels = maps.Clone(v.Labels)
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *Runtime) CreateVolume(ctx context.Context, spec runtime.VolumeSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("volume create", spec.Name); err != nil {
		return err
	}
	if _, err := runtime.VolumeCreateArgs(spec); err != nil {
		return err
	}
	if _, ok := f.volumes[spec.Name]; ok {
		return fmt.Errorf("volume %s already exists", spec.Name)
	}
	f.volumes[spec.Name] = runtime.Volume{Name: spec.Name, Labels: maps.Clone(spec.Labels)}
	return nil
}

// DeleteVolume fails while a container uses the volume, also a stopped container.
func (f *Runtime) DeleteVolume(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.record("volume delete", name); err != nil {
		return err
	}
	if _, ok := f.volumes[name]; !ok {
		return notFound("volume", name)
	}
	for id, e := range f.containers {
		for _, m := range e.spec.Mounts {
			if m.Type == runtime.MountVolume && m.Source == name {
				return fmt.Errorf("volume %s is in use by container %s", name, id)
			}
		}
	}
	delete(f.volumes, name)
	return nil
}

// AddVolume puts a volume in place without a recorded call, for example an external volume.
func (f *Runtime) AddVolume(v runtime.Volume) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes[v.Name] = v
}

func (e *entry) view() runtime.Container {
	mounts := []string{}
	for _, m := range e.spec.Mounts {
		if m.Source != "" {
			mounts = append(mounts, m.Source)
		}
	}
	return runtime.Container{
		Mounts:   mounts,
		ID:       e.spec.Name,
		Image:    e.spec.Image,
		Labels:   maps.Clone(e.spec.Labels),
		State:    e.state,
		Ports:    slices.Clone(e.spec.Ports),
		Networks: slices.Clone(e.nets),
		Started:  e.start,
	}
}

func notFound(kind, id string) error {
	return fmt.Errorf("%s %s: %w", kind, id, runtime.ErrNotFound)
}

// PullPlatform gives the platform of the last ImagePull of ref ("" is the default).
func (f *Runtime) PullPlatform(ref string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pulled[ref]
}

// BuildSpecOf gives the last BuildSpec of a tag.
func (f *Runtime) BuildSpecOf(tag string) runtime.BuildSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.built[tag]
}

// SavePlatform gives the platform of the last ImageSave of ref.
func (f *Runtime) SavePlatform(ref string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saved[ref]
}
