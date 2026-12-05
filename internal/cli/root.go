// Package cli changes flags into option structs and calls the orchestrator. Keep logic out of it.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/danieldonoghue/container-compose/internal/imagehealth"
	"github.com/danieldonoghue/container-compose/internal/orchestrate"
	"github.com/danieldonoghue/container-compose/internal/plan"
	"github.com/danieldonoghue/container-compose/internal/plugin"
	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/state"
	"github.com/danieldonoghue/container-compose/internal/validate"
	"github.com/danieldonoghue/container-compose/internal/version"
)

// The runtime starts <plugins>/compose/bin/compose with argv[0] set to that absolute path.
const PluginName = "compose"

// BinEnv can give the absolute path of the container binary (D16).
const BinEnv = "CONTAINER_COMPOSE_BIN"

type GlobalOptions struct {
	Files            []string
	ProjectName      string
	ProjectDirectory string
	EnvFiles         []string
	Profiles         []string
	Strict           bool
	AllowSensitive   bool
	AllowOutside     bool
	AllowSSHAgent    bool
	AllowShared      bool
	Debug            bool
	ContainerBin     string
}

// Deps holds what the commands get from outside. Tests replace it.
type Deps struct {
	NewRuntime func(bin string) (runtime.Runtime, error)
	Getenv     func(string) string
	Environ    func() []string // for interpolation in the Compose file
	StateDir   string          // empty: state.DefaultDir()
	Poll       time.Duration   // attached up checks the containers at this interval; 0: one second
	// The load of a hostile Compose file can use much memory and time (SECURITY.md T12). Zero values
	// mean the defaults; OnLoadLimit nil means: write the error and exit.
	LoadMemory  uint64
	LoadTime    time.Duration
	OnLoadLimit func(msg string)
	// Plugin registers the plugin. A zero value (no Executable) turns off the plugin check of version.
	Plugin plugin.Installer
}

const (
	DefaultLoadMemory = 1 << 30
	DefaultLoadTime   = time.Minute
)

// loadProject loads the Compose files under a watchdog. compose-go makes an entry for each port of a
// range, and extends can repeat a range, so a count before the load cannot see each case.
func (e *env) loadProject(ctx context.Context) (*project.Project, error) {
	stop := e.guardLoad(ctx)
	defer stop()
	return project.Load(ctx, e.projectOptions())
}

func (e *env) guardLoad(ctx context.Context) (stop func()) {
	mem, limit, onLimit := e.deps.LoadMemory, e.deps.LoadTime, e.deps.OnLoadLimit
	if mem == 0 {
		mem = DefaultLoadMemory
	}
	if limit == 0 {
		limit = DefaultLoadTime
	}
	if onLimit == nil {
		onLimit = func(msg string) {
			fmt.Fprintln(os.Stderr, "Error: "+msg)
			os.Exit(2)
		}
	}
	done := make(chan struct{})
	start := time.Now()
	go func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				// compose-go does not look at the context, so Ctrl-C must stop the load here.
				onLimit("the load of the Compose files was stopped")
				return
			case <-tick.C:
			}
			metrics.Read(sample)
			switch {
			case sample[0].Value.Kind() == metrics.KindUint64 && sample[0].Value.Uint64() > mem:
				onLimit(fmt.Sprintf("the Compose files need more than %d MiB of memory to load; the tool stops (large port ranges?)", mem>>20))
				return
			case time.Since(start) > limit:
				onLimit(fmt.Sprintf("the load of the Compose files takes more than %v; the tool stops (large port ranges?)", limit))
				return
			}
		}
	}()
	return func() { close(done) }
}

func defaultDeps() Deps {
	return Deps{
		NewRuntime: func(bin string) (runtime.Runtime, error) { return runtime.NewApple(bin) },
		Getenv:     os.Getenv,
		Environ:    os.Environ,
		Plugin:     plugin.Default(),
	}
}

func (d Deps) poll() time.Duration {
	if d.Poll > 0 {
		return d.Poll
	}
	return time.Second
}

// usageError gives exit code 2.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

// exitCodeError carries the exit code of a command in a container (exec).
type exitCodeError struct{ code int }

func (e exitCodeError) Error() string { return fmt.Sprintf("the command exited with code %d", e.code) }

// IsCommandExit is true for the exit code of a command in a container. main then prints no error.
func IsCommandExit(err error) bool {
	var ec exitCodeError
	return errors.As(err, &ec)
}

// ExitCode: 0 for success, 2 for a usage or validation error, 1 for all other errors (DESIGN.md §10).
func ExitCode(err error) int {
	var ue usageError
	var ve *validate.Error
	var pe *project.Error
	var ec exitCodeError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ec):
		return ec.code
	case errors.As(err, &ue), errors.As(err, &ve), errors.As(err, &pe):
		return 2
	}
	return 1
}

func UsageName(argv0 string) string {
	if filepath.Base(argv0) == PluginName {
		return "container " + PluginName
	}
	return "container-compose"
}

func NewRoot(argv0 string, stdout, stderr io.Writer) *cobra.Command {
	return newRoot(argv0, stdout, stderr, defaultDeps())
}

func newRoot(argv0 string, stdout, stderr io.Writer, deps Deps) *cobra.Command {
	opts := &GlobalOptions{}
	root := &cobra.Command{
		Use: UsageName(argv0),
		// Cobra uses only the first word of Use. Without this, help shows "container [command]".
		Annotations:   map[string]string{cobra.CommandDisplayNameAnnotation: UsageName(argv0)},
		Short:         "Run multi-container development stacks from a Compose file on Apple's container runtime",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })

	// Global options go before the command, as in Docker Compose (`-f x.yaml logs -f`). Thus a command
	// can use the same short option for its own meaning.
	root.TraverseChildren = true
	pf := root.Flags()
	pf.StringArrayVarP(&opts.Files, "file", "f", nil, "Compose file (repeatable)")
	pf.StringVarP(&opts.ProjectName, "project-name", "p", "", "Project name")
	pf.StringVar(&opts.ProjectDirectory, "project-directory", "", "Project directory (default: directory of the first Compose file)")
	pf.StringArrayVar(&opts.EnvFiles, "env-file", nil, "Environment file (repeatable)")
	pf.StringArrayVar(&opts.Profiles, "profile", nil, "Profile to enable (repeatable)")
	pf.BoolVar(&opts.Strict, "strict", false, "Treat each unsupported setting as an error")
	pf.BoolVar(&opts.AllowSensitive, "allow-sensitive-mounts", false, "Permit bind mounts of sensitive host paths, such as ~/.ssh or your home directory")
	pf.BoolVar(&opts.AllowOutside, "allow-outside-mounts", false, "Permit bind mounts and build inputs outside the project directory")
	pf.BoolVar(&opts.AllowSSHAgent, "allow-ssh-agent", false, "Permit build.ssh: default, which gives a build access to your SSH agent")
	pf.BoolVar(&opts.AllowShared, "allow-shared-resources", false, "Permit external volumes and networks that this tool made for another project")
	pf.BoolVar(&opts.Debug, "debug", false, "Show each call of the container CLI on stderr (secret values are hidden)")
	pf.StringVar(&opts.ContainerBin, "container-bin", "", "Absolute path of the container CLI (default /usr/local/bin/container)")

	e := &env{opts: opts, deps: deps}
	root.AddCommand(e.upCmd(), e.downCmd(), e.psCmd(), e.configCmd(), e.logsCmd(), e.execCmd(), e.pullCmd(), e.startCmd(), e.stopCmd(), e.restartCmd(), e.buildCmd(), e.secretCmd())
	root.AddCommand(e.versionCmd(), e.pluginCmd())
	return root
}

type env struct {
	opts *GlobalOptions
	deps Deps
	// loaded is the project of the Compose file, if the command loaded one. It gives the project ID.
	loaded *project.Project
}

// logger is the debug log on stderr (D5), or nil without --debug. The text handler quotes values,
// so they cannot hold terminal escapes (SECURITY.md T13).
func (e *env) logger(w io.Writer) *slog.Logger {
	if !e.opts.Debug {
		return nil
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (e *env) projectOptions() project.Options {
	return project.Options{
		Files:            e.opts.Files,
		ProjectName:      e.opts.ProjectName,
		ProjectDirectory: e.opts.ProjectDirectory,
		EnvFiles:         e.opts.EnvFiles,
		Profiles:         e.opts.Profiles,
		Environ:          e.deps.Environ(),
		Strict:           e.opts.Strict,

		AllowSensitiveMounts: e.opts.AllowSensitive,
		AllowOutsideMounts:   e.opts.AllowOutside,
		AllowSSHAgent:        e.opts.AllowSSHAgent,
	}
}

// load loads the project and writes the warnings. It gives an error if a finding stops the command.
func (e *env) load(ctx context.Context, w io.Writer) (*project.Project, error) {
	p, err := e.loadProject(ctx)
	if err != nil {
		return nil, err
	}
	e.loaded = p
	if l := e.logger(w); l != nil {
		l.Debug("project", "name", p.Name, "directory", p.Dir, "files", p.ComposeFiles, "services", len(p.Services))
	}
	if err := p.Err(); err != nil {
		return nil, err
	}
	for _, f := range p.Findings {
		fmt.Fprintln(w, Escape(f.String()))
	}
	return p, nil
}

// projectName needs no Compose file if -p or COMPOSE_PROJECT_NAME gives the name.
func (e *env) projectName(ctx context.Context) (string, error) {
	po := e.projectOptions()
	if name, ok, err := project.ResolveName(po); ok || err != nil {
		return name, err
	}
	p, err := e.loadProject(ctx)
	if err != nil {
		return "", err
	}
	e.loaded = p
	return p.Name, nil
}

func (e *env) orchestrator(ctx context.Context, progress io.Writer) (*orchestrate.Orchestrator, error) {
	bin := e.opts.ContainerBin
	if bin == "" {
		bin = e.deps.Getenv(BinEnv)
	}
	rt, err := e.deps.NewRuntime(bin)
	if err != nil {
		return nil, usageError{err}
	}
	if l := e.logger(progress); l != nil {
		if a, ok := rt.(interface{ SetLogger(*slog.Logger) }); ok {
			a.SetLogger(l)
		}
	}
	// Only the real adapter has a version. A failure here is not an error: the next call shows it.
	if a, ok := rt.(interface {
		Version(context.Context) (string, error)
	}); ok && ctx != nil {
		if v, err := a.Version(ctx); err == nil {
			if w := runtime.VersionWarning(v); w != "" {
				fmt.Fprintln(progress, "Warning: "+Escape(w))
			}
		}
	}
	o := &orchestrate.Orchestrator{RT: rt, Progress: progress, Version: version.Version, AllowShared: e.opts.AllowShared}
	if e.loaded != nil {
		o.ProjectID = state.ProjectID(e.loaded.Dir, e.loaded.Name)
	}
	return o, nil
}

func (e *env) upCmd() *cobra.Command {
	var detach, dryRun bool
	uo := orchestrate.UpOptions{}
	cmd := &cobra.Command{
		Use:   "up [SERVICE...]",
		Short: "Create and start the services",
		RunE: func(cmd *cobra.Command, args []string) error {
			if uo.Parallel < 1 {
				return usageError{fmt.Errorf("--parallel must be 1 or more")}
			}
			if uo.WaitTimeout <= 0 || uo.WaitTimeout > time.Hour {
				return usageError{fmt.Errorf("--wait-timeout must be more than 0 and 1h or less")}
			}
			p, err := e.load(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if dryRun {
				pl, err := plan.Build(p, args)
				if err != nil {
					return err
				}
				return pl.Write(cmd.OutOrStdout(), func(s string) string { return orchestrate.ContainerNameFor(p, s) })
			}
			o, _, closeState, err := e.upOrchestrator(cmd, p)
			if err != nil {
				return err
			}
			defer closeState()
			uo.Services = args
			if err := o.Up(cmd.Context(), p, uo); err != nil || detach {
				return err
			}
			return e.attach(cmd, o, p, args)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&detach, "detach", "d", false, "Start the containers in the background (without -d, show the logs until Ctrl-C)")
	f.BoolVar(&dryRun, "dry-run", false, "Show the plan and change nothing")
	f.BoolVar(&uo.Build, "build", false, "Build the images before the start, also if they exist")
	f.IntVar(&uo.Parallel, "parallel", orchestrate.DefaultParallel, "Maximum number of services that start at the same time")
	f.DurationVar(&uo.WaitTimeout, "wait-timeout", orchestrate.DefaultWaitTimeout, "Time limit for a one-shot service to complete, or for a service to become healthy")
	return cmd
}

// attach shows the logs after up until Ctrl-C or until all attached containers exit. At Ctrl-C it
// stops the containers at the same time: after up of all services, each container of the project (the
// same as stop); after up <service>, the services of that plan. A second Ctrl-C ends the tool at once.
func (e *env) attach(cmd *cobra.Command, o *orchestrate.Orchestrator, p *project.Project, args []string) error {
	interrupted, err := o.Attach(cmd.Context(), p.Name, args, isTerminal(cmd.OutOrStdout()), cmd.OutOrStdout(), e.deps.poll())
	if !interrupted {
		return err
	}
	signal.Reset(os.Interrupt)
	fmt.Fprintln(cmd.ErrOrStderr(), "Stopping the services (press Ctrl-C again to stop waiting)")
	ctx := context.WithoutCancel(cmd.Context())
	if len(args) == 0 {
		// Also the DNS container, in the same group: stopped alone after the others, it can break vmnet
		// (APPLE_CONTAINER.md §4).
		return o.Stop(ctx, p.Name, nil, stopOrder(p), 0)
	}
	pl, perr := plan.Build(p, args)
	if perr != nil {
		return perr
	}
	var started []string
	for _, st := range pl.Steps {
		started = append(started, st.Service)
	}
	return o.Stop(ctx, p.Name, started, stopOrder(p), 0)
}

// upOrchestrator opens the state directory of the project (SECURITY.md §3) and gives an orchestrator
// for up and start.
func (e *env) upOrchestrator(cmd *cobra.Command, p *project.Project) (*orchestrate.Orchestrator, *state.Dir, func(), error) {
	sr, err := state.Open(e.deps.StateDir)
	if err != nil {
		return nil, nil, nil, err
	}
	d, err := sr.Project(p.Dir, p.Name)
	if err != nil {
		sr.Close()
		return nil, nil, nil, err
	}
	closeAll := func() { d.Close(); sr.Close() }
	o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
	if err != nil {
		closeAll()
		return nil, nil, nil, err
	}
	o.Env = d
	o.Hosts = d
	o.DNS = d
	o.Secrets = d
	kc := runtime.NewKeychain()
	o.Keychain = func(ctx context.Context, name string) (string, error) {
		v, err := kc.Get(ctx, keychainService(p.Dir), name)
		if errors.Is(err, runtime.ErrNoSecret) {
			return "", fmt.Errorf("it is not in the keychain for this project; add it with: container-compose secret set %s", name)
		}
		return v, err
	}
	o.ImageHealth = func(ctx context.Context, image, platform string) (*project.HealthCheck, error) {
		return imagehealth.Lookup(ctx, o.RT, d, image, platform)
	}
	o.PruneImageChecks = func(ctx context.Context) error { return imagehealth.Prune(ctx, o.RT, d) }
	return o, d, closeAll, nil
}

func (e *env) downCmd() *cobra.Command {
	var do orchestrate.DownOptions
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Stop and remove the containers and networks of the project (volumes with -v)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, err := e.projectName(cmd.Context())
			if err != nil {
				return err
			}
			o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			sr, err := state.Open(e.deps.StateDir)
			if err != nil {
				return err
			}
			defer sr.Close()
			// With a Compose file, down knows the state directory. With only -p, the project-id labels
			// of the resources give the directories, so down removes the hosts and secret files too.
			// projectName already loaded the file if the name came from it. A second load costs time.
			p, err := e.loaded, error(nil)
			if p == nil {
				p, err = e.loadProject(cmd.Context())
			}
			if err != nil || p.Name != name {
				ids, err := o.ProjectIDs(cmd.Context(), name)
				if err != nil {
					return err
				}
				if err := o.Down(cmd.Context(), name, do); err != nil {
					return err
				}
				for _, id := range ids {
					d, err := sr.ExistingProject(id)
					if errors.Is(err, fs.ErrNotExist) {
						continue
					}
					if err != nil {
						return err
					}
					err = errors.Join(d.RemoveHostsFiles(nil), d.RemoveDNSFiles(), d.RemoveSecretFiles(nil))
					d.Close()
					if err != nil {
						return err
					}
				}
				return nil
			}
			o.ProjectID = state.ProjectID(p.Dir, p.Name)
			do.Order = stopOrder(p)
			d, err := sr.Project(p.Dir, p.Name)
			if err != nil {
				return err
			}
			defer d.Close()
			o.Hosts = d
			o.DNS = d
			o.Secrets = d
			return o.Down(cmd.Context(), name, do)
		},
	}
	cmd.Flags().BoolVarP(&do.Volumes, "volumes", "v", false, "Also remove the named volumes of the project (never external volumes)")
	return cmd
}

func (e *env) execCmd() *cobra.Command {
	var noTTY bool
	var envs []string
	spec := runtime.ExecSpec{}
	cmd := &cobra.Command{
		Use:   "exec [OPTIONS] SERVICE COMMAND [ARG...]",
		Short: "Run a command in the running container of a service",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := orchestrate.ExecOptions{Env: map[string]string{}, Stdin: cmd.InOrStdin(),
				Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr()}
			opts.ExecSpec = spec
			opts.Argv = args[1:]
			opts.Interactive = true
			opts.TTY = !noTTY && isTerminal(cmd.OutOrStdout()) && isTerminalReader(cmd.InOrStdin())
			for _, kv := range envs {
				k, v, hasValue := strings.Cut(kv, "=")
				if err := validate.EnvName(k); err != nil {
					return err
				}
				if hasValue {
					if err := validate.EnvValue(k, v); err != nil {
						return err
					}
					opts.Env[k] = v
				} else {
					opts.EnvNames = append(opts.EnvNames, k)
				}
			}
			pr, name, err := e.projectAndName(cmd.Context())
			if err != nil {
				return err
			}
			o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if len(opts.Env) > 0 {
				dir := ""
				if pr != nil {
					dir = pr.Dir
				}
				sr, err := state.Open(e.deps.StateDir)
				if err != nil {
					return err
				}
				defer sr.Close()
				d, err := sr.Project(dir, name)
				if err != nil {
					return err
				}
				defer d.Close()
				o.Env = d
			}
			code, err := o.Exec(cmd.Context(), name, args[0], opts)
			if err != nil {
				return err
			}
			if code != 0 {
				return exitCodeError{code}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false) // options after SERVICE belong to the command
	f.BoolVarP(&noTTY, "no-tty", "T", false, "Do not allocate a TTY")
	f.StringVarP(&spec.User, "user", "u", "", "Run the command as this user (name|uid[:group|gid])")
	f.StringVarP(&spec.WorkDir, "workdir", "w", "", "Working directory in the container")
	f.StringArrayVarP(&envs, "env", "e", nil, "Set an environment variable (KEY=VALUE, or KEY to take your value)")
	return cmd
}

func isTerminalReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// projectAndName gives the project if a Compose file loads, and the name in each case.
func (e *env) projectAndName(ctx context.Context) (*project.Project, string, error) {
	e.loaded = nil
	name, err := e.projectName(ctx)
	if err != nil {
		return nil, "", err
	}
	// The name came from the file: use that load. A second load could fail, and then the project
	// would have no ID, which agrees with each resource.
	if e.loaded != nil {
		return e.loaded, name, nil
	}
	if p, err := e.loadProject(ctx); err == nil && p.Name == name {
		e.loaded = p
		return p, name, nil
	}
	e.loaded = nil
	return nil, name, nil
}

// stopOrder gives the services with the dependents first: the reverse of the up sequence.
func stopOrder(p *project.Project) []string {
	pl, err := plan.Build(p, nil)
	if err != nil {
		return nil
	}
	var out []string
	for i := len(pl.Steps) - 1; i >= 0; i-- {
		out = append(out, pl.Steps[i].Service)
	}
	return out
}

func (e *env) stopCmd() *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "stop [SERVICE...]",
		Short: "Stop the running containers (at the same time)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return e.stop(cmd, args, timeout)
		},
	}
	cmd.Flags().DurationVarP(&timeout, "timeout", "t", 0, "Time to wait before the runtime kills the process (default: stop_grace_period of the service, else 10s)")
	return cmd
}

func (e *env) stop(cmd *cobra.Command, args []string, timeout time.Duration) error {
	if timeout < 0 || timeout > time.Hour {
		return usageError{fmt.Errorf("--timeout must be from 0 to 1h")}
	}
	p, name, err := e.projectAndName(cmd.Context())
	if err != nil {
		return err
	}
	var order []string
	if p != nil {
		order = stopOrder(p)
	}
	o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	return o.Stop(cmd.Context(), name, args, order, timeout)
}

func (e *env) startCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start [SERVICE...]",
		Short: "Start the existing containers in dependency sequence",
		RunE: func(cmd *cobra.Command, args []string) error {
			return e.start(cmd, args)
		},
	}
}

// start uses the up executor in OnlyExisting mode: dependencies, health checks and stale hosts files
// work the same as in up.
func (e *env) start(cmd *cobra.Command, args []string) error {
	p, err := e.load(cmd.Context(), cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	o, _, closeState, err := e.upOrchestrator(cmd, p)
	if err != nil {
		return err
	}
	defer closeState()
	return o.Up(cmd.Context(), p, orchestrate.UpOptions{Services: args, OnlyExisting: true})
}

func (e *env) restartCmd() *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "restart [SERVICE...]",
		Short: "Stop the containers (at the same time), then start them in dependency sequence",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := e.stop(cmd, args, timeout); err != nil {
				return err
			}
			return e.start(cmd, args)
		},
	}
	cmd.Flags().DurationVarP(&timeout, "timeout", "t", 0, "Time to wait before the runtime kills the process (default: stop_grace_period of the service, else 10s)")
	return cmd
}

func (e *env) buildCmd() *cobra.Command {
	var noCache, pull bool
	cmd := &cobra.Command{
		Use:   "build [SERVICE...]",
		Short: "Build the images of the services that have a build section",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := e.load(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			// The state directory and the keychain give the files of build secrets (DESIGN.md D25).
			o, _, closeAll, err := e.upOrchestrator(cmd, p)
			if err != nil {
				return err
			}
			defer closeAll()
			return o.Build(cmd.Context(), p, args, noCache, pull)
		},
	}
	cmd.Flags().BoolVar(&noCache, "no-cache", false, "Do not use the build cache")
	cmd.Flags().BoolVar(&pull, "pull", false, "Pull the newest base images")
	return cmd
}

// keychainService scopes the external secrets to the canonical project directory, as a Kubernetes
// namespace does. A Compose file cannot choose its own directory (DESIGN.md D20).
func keychainService(projectDir string) string { return "container-compose " + projectDir }

func (e *env) secretCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Manage the external secrets of the project in the macOS keychain",
	}
	project := func(cmd *cobra.Command) (string, error) {
		p, err := e.loadProject(cmd.Context())
		if err != nil {
			return "", err
		}
		return keychainService(p.Dir), nil
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "set NAME",
		Short: "Add or change a secret; the keychain tool asks for the value",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateSecretName(args[0]); err != nil {
				return err
			}
			svc, err := project(cmd)
			if err != nil {
				return err
			}
			if err := runtime.NewKeychain().Set(svc, args[0], cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()); err != nil {
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Secret %s  Stored in the keychain (%s)\n", args[0], Escape(svc))
			return nil
		},
	}, &cobra.Command{
		Use:   "rm NAME",
		Short: "Remove a secret from the keychain",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateSecretName(args[0]); err != nil {
				return err
			}
			svc, err := project(cmd)
			if err != nil {
				return err
			}
			if err := runtime.NewKeychain().Delete(svc, args[0], cmd.OutOrStdout(), io.Discard); err != nil {
				if errors.Is(err, runtime.ErrNoSecret) {
					return usageError{fmt.Errorf("secret %s is not in the keychain for this project", strconv.Quote(args[0]))}
				}
				return err
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Secret %s  Removed\n", args[0])
			return nil
		},
	})
	return cmd
}

var reSecretName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func validateSecretName(s string) error {
	if !reSecretName.MatchString(s) {
		return usageError{fmt.Errorf("invalid secret name %s: letters, digits, '_', '.' and '-'", strconv.Quote(s))}
	}
	return nil
}

func (e *env) pullCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pull [SERVICE...]",
		Short: "Pull the images of the services",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := e.load(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			return o.Pull(cmd.Context(), p, args)
		},
	}
}

func (e *env) logsCmd() *cobra.Command {
	lo := orchestrate.LogsOptions{}
	var noColor bool
	cmd := &cobra.Command{
		Use:   "logs [SERVICE...]",
		Short: "Show the output of the containers of the project",
		RunE: func(cmd *cobra.Command, args []string) error {
			if lo.Tail < 0 {
				return usageError{fmt.Errorf("-n must be 0 or more")}
			}
			name, err := e.projectName(cmd.Context())
			if err != nil {
				return err
			}
			o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			lo.Services = args
			lo.Color = !noColor && isTerminal(cmd.OutOrStdout())
			return o.Logs(cmd.Context(), name, lo, cmd.OutOrStdout())
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&lo.Follow, "follow", "f", false, "Follow the output until Ctrl-C")
	f.IntVarP(&lo.Tail, "tail", "n", 0, "Show only the last N lines of each container (0: all)")
	f.BoolVar(&noColor, "no-color", false, "Do not color the service names")
	return cmd
}

// isTerminal: a character device, for example a terminal. A pipe or a file gives false.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// configCmd shows the model and all findings. It gives exit code 2 if a finding stops `up`, so it can
// examine a file in a script.
func (e *env) configCmd() *cobra.Command {
	var showSecrets bool
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show the normalised project and the unsupported settings",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := e.loadProject(cmd.Context())
			if err != nil {
				return err
			}
			out := p.Redacted()
			if showSecrets {
				out = p
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			if err := enc.Encode(out); err != nil {
				return err
			}
			return p.Err()
		},
	}
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "Show the environment and build argument values (they are hidden by default)")
	return cmd
}

func (e *env) psCmd() *cobra.Command {
	var all bool
	var format string
	cmd := &cobra.Command{
		Use:   "ps [SERVICE...]",
		Short: "List the containers of the project",
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "table" && format != "json" {
				return usageError{fmt.Errorf("--format must be table or json, not %s", strconv.Quote(format))}
			}
			p, name, err := e.projectAndName(cmd.Context())
			if err != nil {
				return err
			}
			o, err := e.orchestrator(cmd.Context(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			rows, err := o.PS(cmd.Context(), name, args, all, p)
			if err != nil {
				return err
			}
			if format == "json" {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			return writeTable(cmd.OutOrStdout(), rows)
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "Also show stopped containers")
	cmd.Flags().StringVar(&format, "format", "table", "Output format: table or json")
	return cmd
}

func writeTable(w io.Writer, rows []orchestrate.Row) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSERVICE\tSTATE\tIMAGE\tIP\tPORTS")
	for _, r := range rows {
		var ports []string
		for _, p := range r.Ports {
			host := "0.0.0.0" // the default of the runtime when no host address is set
			if p.HostIP.IsValid() {
				host = p.HostIP.String()
			}
			if p.Count > 1 {
				ports = append(ports, fmt.Sprintf("%s:%d-%d->%d-%d/%s", host, p.HostPort, p.HostPort+p.Count-1,
					p.ContainerPort, p.ContainerPort+p.Count-1, p.Protocol))
				continue
			}
			ports = append(ports, fmt.Sprintf("%s:%d->%d/%s", host, p.HostPort, p.ContainerPort, p.Protocol))
		}
		state := safe(string(r.State))
		if r.HostsStale {
			state += " (stale hosts)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", safe(r.Name), safe(r.Service), state,
			safe(r.Image), strings.Join(r.IPs, ","), strings.Join(ports, ","))
	}
	if slices.ContainsFunc(rows, func(r orchestrate.Row) bool { return r.HostsStale }) {
		fmt.Fprintln(tw, "\nA dependency has a new address. Run up, or restart the service, to update its hosts file.")
	}
	return tw.Flush()
}

// Escape changes each character that cannot be printed, except newline and tab, into a Go escape. Error messages already quote
// the values from the file, so the quotes stay as they are (SECURITY.md T13).
func Escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		// A newline or a tab cannot start a terminal escape. Multi-line errors keep their lines.
		if unicode.IsPrint(r) || r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// safe quotes a runtime value that contains characters that cannot be printed (SECURITY.md T13).
func safe(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) || r == '\t' {
			return strconv.Quote(s)
		}
	}
	return s
}

func (e *env) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			goVersion := "unknown"
			if bi, ok := debug.ReadBuildInfo(); ok {
				goVersion = bi.GoVersion
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "container-compose %s (commit %s, %s)\n",
				version.Version, version.Commit, goVersion)
			// After an upgrade, the registered plugin is still the old binary.
			if pl := e.deps.Plugin; err == nil && pl.Executable != nil && pl.Differs() {
				fmt.Fprintf(cmd.ErrOrStderr(), "Note: the registered plugin %q is a different binary. To replace it with this one, do: %s\n",
					"container "+PluginName, pl.Command("install"))
			}
			return err
		},
	}
}

func (e *env) pluginCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plugin",
		Short: "Register or remove this binary as the plugin of the container CLI (needs sudo)",
		Long: "Register or remove this binary as the plugin \"compose\" of the container CLI, so that\n" +
			"\"container compose\" runs it. Root owns the plugin directory, so do these commands with sudo.\n" +
			"After an upgrade of this binary, do \"plugin install\" again.",
	}
	run := func(sub, short string, do func(pl plugin.Installer, out, errOut io.Writer) error) *cobra.Command {
		return &cobra.Command{
			Use:   sub,
			Args:  cobra.NoArgs,
			Short: short,
			RunE: func(cmd *cobra.Command, _ []string) error {
				pl := e.deps.Plugin
				err := do(pl, cmd.OutOrStdout(), cmd.ErrOrStderr())
				if errors.Is(err, plugin.ErrNotRoot) {
					return fmt.Errorf("%w. Do: %s", err, pl.Command(sub))
				}
				return err
			},
		}
	}
	cmd.AddCommand(
		run("install", "Copy this binary and the manifest into the plugin directory", func(pl plugin.Installer, out, errOut io.Writer) error {
			warnings, err := pl.Install()
			if err != nil {
				return err
			}
			if len(warnings) > 0 {
				usual := ""
				if exe, err := pl.Executable(); err == nil && strings.HasPrefix(exe, "/opt/homebrew/") {
					usual = " This is usual for Homebrew."
				}
				fmt.Fprintf(errOut, "Note: %s, on the path to this binary.%s On a Mac that other people use, "+
					"one of them could change the binary before the copy (SECURITY.md §6). To remove the plugin: %s\n",
					strings.Join(warnings, "; "), usual, pl.Command("uninstall"))
			}
			_, err = fmt.Fprintf(out, "Registered the plugin in %s. Try: container %s version\n", strconv.Quote(pl.PluginDir()), PluginName)
			return err
		}),
		run("uninstall", "Remove the plugin directory", func(pl plugin.Installer, out, _ io.Writer) error {
			removed, err := pl.Uninstall()
			if err != nil {
				return err
			}
			msg := "Removed the plugin directory " + strconv.Quote(pl.PluginDir())
			if !removed {
				msg = "The plugin is not registered; " + strconv.Quote(pl.PluginDir()) + " does not exist"
			}
			_, err = fmt.Fprintln(out, msg)
			return err
		}),
	)
	return cmd
}
