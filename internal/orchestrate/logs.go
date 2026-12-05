package orchestrate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

type LogsOptions struct {
	Services []string // empty: all services
	Follow   bool
	Tail     int
	Color    bool // color the prefix; the lines of the container stay as they are (SECURITY.md T13)
}

var prefixColors = []string{"36", "33", "32", "35", "34", "91", "92", "93", "94", "95", "96"}

// Logs writes the lines of each container of the project with the service name in front. Without
// Follow, the containers come one after another, sorted by name. With Follow, all at the same time,
// until ctx ends.
func (o *Orchestrator) Logs(ctx context.Context, proj string, opts LogsOptions, out io.Writer) error {
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	var owned []runtime.Container
	for _, c := range cs {
		if ownsContainer(c, proj, o.ProjectID) && selected(c, opts.Services, cs) {
			owned = append(owned, c)
		}
	}
	if len(owned) == 0 {
		return fmt.Errorf("project %s has no containers", strconv.Quote(proj))
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].ID < owned[j].ID })
	width := 0
	for _, c := range owned {
		width = max(width, len(displayService(c)))
	}

	var mu sync.Mutex // one line at a time
	writer := func(i int, svc string) *prefixWriter {
		prefix := fmt.Sprintf("%-*s | ", width, svc)
		if opts.Color {
			prefix = "\x1b[" + prefixColors[i%len(prefixColors)] + "m" + prefix + "\x1b[0m"
		}
		return &prefixWriter{out: out, mu: &mu, prefix: []byte(prefix)}
	}
	ro := runtime.LogOptions{Follow: opts.Follow, Tail: opts.Tail}
	if !opts.Follow {
		var errs []error
		for i, c := range owned {
			w := writer(i, displayService(c))
			errs = append(errs, o.RT.Logs(ctx, c.ID, ro, w), w.Flush())
		}
		return errors.Join(errs...)
	}
	var wg sync.WaitGroup
	errs := make([]error, len(owned))
	for i, c := range owned {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := writer(i, displayService(c))
			errs[i] = errors.Join(o.RT.Logs(ctx, c.ID, ro, w), w.Flush())
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil // Ctrl-C ends -f normally
	}
	return errors.Join(errs...)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// prefixWriter writes each complete line with the prefix. It keeps a partial line until its end.
type prefixWriter struct {
	out    io.Writer
	mu     *sync.Mutex
	prefix []byte
	buf    []byte
}

const maxLine = 64 << 10 // a longer line without a newline is written in parts

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			if len(w.buf) < maxLine {
				return len(p), nil
			}
			i = maxLine - 1
		}
		if err := w.emit(w.buf[:i+1]); err != nil {
			return 0, err
		}
		w.buf = w.buf[i+1:]
	}
}

func (w *prefixWriter) emit(line []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.out.Write(w.prefix); err != nil {
		return err
	}
	if _, err := w.out.Write(line); err != nil {
		return err
	}
	// line is part of buf, so an append to it could change the next bytes.
	if line[len(line)-1] != '\n' {
		_, err := w.out.Write([]byte{'\n'})
		return err
	}
	return nil
}

// Flush writes a last line without a newline.
func (w *prefixWriter) Flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	err := w.emit(w.buf)
	w.buf = nil
	return err
}

// ExecOptions is the exec of the user. Env values go into an env file (rule 6).
type ExecOptions struct {
	runtime.ExecSpec
	Env    map[string]string // -e KEY=VALUE
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Exec runs a command in the running container of a service and gives its exit code.
func (o *Orchestrator) Exec(ctx context.Context, proj, service string, opts ExecOptions) (int, error) {
	cs, err := o.RT.ListContainers(ctx, true)
	if err != nil {
		return -1, err
	}
	for _, c := range cs {
		if !ownsContainer(c, proj, o.ProjectID) || c.Labels[LabelService] != service {
			continue
		}
		if c.State != runtime.StateRunning {
			return -1, fmt.Errorf("service %s: container %s does not run", strconv.Quote(service), c.ID)
		}
		spec := opts.ExecSpec
		if len(opts.Env) > 0 {
			if o.Env == nil {
				return -1, errors.New("internal error: no writer for environment values")
			}
			path, remove, err := o.Env.WriteEnvFile(envFileContent(opts.Env))
			if err != nil {
				return -1, err
			}
			// exec reads the file at its start; the file must stay until then.
			defer o.removeFile(remove, "env file of "+c.ID)
			spec.EnvFile = path
		}
		return o.RT.ExecInteractive(ctx, c.ID, spec, opts.Stdin, opts.Stdout, opts.Stderr)
	}
	return -1, fmt.Errorf("service %s of project %s has no container", strconv.Quote(service), strconv.Quote(proj))
}

// Pull pulls the image of each selected service, each image one time, sorted. An image that a
// service with a build section makes is local, so pull skips it. pull_policy never also skips.
func (o *Orchestrator) Pull(ctx context.Context, p *project.Project, services []string) error {
	for _, n := range services {
		if _, ok := p.Service(n); !ok {
			return project.Errorf("no such service: %s", strconv.Quote(n))
		}
	}
	built := builtImages(p.Services)
	// The key is "<platform> <image>": a service with platform linux/amd64 needs that variant.
	images := map[string]bool{}
	skipped := map[string]bool{}
	for _, s := range p.Services {
		if (len(services) > 0 && !contains(services, s.Name)) || s.Image == "" || s.Build != nil {
			continue
		}
		if builder, ok := built[s.Image]; ok {
			if !skipped[s.Image] {
				o.say("Image", strconv.Quote(s.Image), "Skipped (service "+strconv.Quote(builder)+" builds it)")
			}
			skipped[s.Image] = true
			continue
		}
		if s.PullPolicy == project.PullNever {
			if !skipped[s.Image] {
				o.say("Image", strconv.Quote(s.Image), "Skipped (pull_policy never)")
			}
			skipped[s.Image] = true
			continue
		}
		platform := s.Process.Platform
		if platform != "linux/amd64" {
			platform = "" // arm64 in all its forms: one pull
		}
		images[platform+" "+s.Image] = true
	}
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(images)) {
		platform, img, _ := strings.Cut(key, " ")
		o.say("Image", strconv.Quote(img), "Pulling")
		if err := o.RT.ImagePull(ctx, img, platform); err != nil {
			errs = append(errs, err)
			continue
		}
		o.say("Image", strconv.Quote(img), "Pulled")
	}
	return errors.Join(errs...)
}

// Build builds the images of the selected services that have a build section, one at a time: one
// builder VM does all builds (DESIGN.md §7).
func (o *Orchestrator) Build(ctx context.Context, p *project.Project, services []string, noCache, pull bool) error {
	for _, n := range services {
		if _, ok := p.Service(n); !ok {
			return project.Errorf("no such service: %s", strconv.Quote(n))
		}
	}
	for _, s := range p.Services {
		if s.Build == nil || (len(services) > 0 && !contains(services, s.Name)) {
			continue
		}
		if err := o.build(ctx, p, s, noCache, pull); err != nil {
			return fmt.Errorf("service %s: %w", strconv.Quote(s.Name), err)
		}
	}
	return nil
}

func (o *Orchestrator) build(ctx context.Context, p *project.Project, s project.Service, noCache, pull bool) error {
	var secrets []runtime.BuildSecret
	for _, bs := range s.Build.Secrets {
		src, remove, err := o.buildSecretFile(ctx, p, bs.Key)
		if err != nil {
			return err
		}
		if remove != nil {
			// Also after a failed or stopped build. The runtime reads the file when the build
			// starts (APPLE_CONTAINER.md §6).
			defer o.removeFile(remove, "build secret "+strconv.Quote(bs.ID))
		}
		secrets = append(secrets, runtime.BuildSecret{ID: bs.ID, Src: src})
	}
	o.say("Image", strconv.Quote(s.Image), "Building")
	var mu sync.Mutex
	w := &prefixWriter{out: o.progressWriter(), mu: &mu, prefix: []byte(s.Name + " | ")}
	spec := runtime.BuildSpec{Tag: s.Image, Context: s.Build.Context, Dockerfile: s.Build.Dockerfile,
		Args: s.Build.Args, Target: s.Build.Target, NoCache: s.Build.NoCache || noCache, Pull: s.Build.Pull || pull,
		Labels: s.Build.Labels, Tags: s.Build.Tags, SSH: s.Build.SSH, Platform: s.Build.Platform, Secrets: secrets}
	err := errors.Join(o.RT.Build(ctx, spec, w), w.Flush())
	if err != nil {
		return err
	}
	o.say("Image", strconv.Quote(s.Image), "Built")
	return nil
}

// buildSecretFile gives the file of a build secret. A value from the environment or the
// keychain goes into a file with mode 0600 and a random name; remove deletes it. The state directory
// removes such a file after an hour if the tool stopped before remove (state.StaleAge).
func (o *Orchestrator) buildSecretFile(ctx context.Context, p *project.Project, key string) (string, func() error, error) {
	for _, src := range p.Files {
		if src.Kind != "secret" || src.Key != key {
			continue
		}
		content := src.Content
		switch {
		case src.External != "":
			if o.Keychain == nil {
				return "", nil, errors.New("internal error: no keychain")
			}
			v, err := o.Keychain(ctx, src.External)
			if err != nil {
				return "", nil, fmt.Errorf("secret %s: %w", strconv.Quote(src.External), err)
			}
			content = v
		case !src.Inline:
			return src.File, nil, nil
		}
		if o.Env == nil {
			return "", nil, errors.New("internal error: no writer for build secrets")
		}
		return o.Env.WriteEnvFile([]byte(content))
	}
	return "", nil, fmt.Errorf("build secret %s is not a top-level secret", strconv.Quote(key))
}

func (o *Orchestrator) progressWriter() io.Writer {
	if o.Progress == nil {
		return io.Discard
	}
	return o.Progress
}

// Attach follows the logs of the services until ctx ends (Ctrl-C) or no container of them runs any
// more. `container logs -f` does not end when a container exits (APPLE_CONTAINER.md §2), so a poll
// finds that. interrupted is true after Ctrl-C.
func (o *Orchestrator) Attach(ctx context.Context, proj string, services []string, color bool, out io.Writer, poll time.Duration) (interrupted bool, err error) {
	followCtx, stopFollow := context.WithCancel(ctx)
	defer stopFollow()
	done := make(chan error, 1)
	go func() {
		done <- o.Logs(followCtx, proj, LogsOptions{Services: services, Follow: true, Color: color}, out)
	}()
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return ctx.Err() != nil, err
		case <-ctx.Done():
			return true, <-done
		case <-tick.C:
			running, err := o.anyRunning(ctx, proj, services)
			if err != nil && ctx.Err() == nil {
				stopFollow()
				<-done
				return false, err
			}
			if !running && ctx.Err() == nil {
				stopFollow()
				return false, <-done
			}
		}
	}
}

func (o *Orchestrator) anyRunning(ctx context.Context, proj string, services []string) (bool, error) {
	cs, err := o.RT.ListContainers(ctx, false)
	if err != nil {
		return false, err
	}
	for _, c := range cs {
		// The DNS container has no service: an attached up ends when all services stop.
		svc := c.Labels[LabelService]
		if ownsContainer(c, proj, o.ProjectID) && svc != "" && c.State == runtime.StateRunning && (len(services) == 0 || contains(services, svc)) {
			return true, nil
		}
	}
	return false, nil
}
