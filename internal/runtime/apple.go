package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultBin is fixed. We never search $PATH (D16, SECURITY.md T10).
const DefaultBin = "/usr/local/bin/container"

const (
	maxStdout   = 16 << 20
	maxStderr   = 64 << 10
	callTimeout = 5 * time.Minute // the first start of an image can take tens of seconds
	waitDelay   = 10 * time.Second
)

type Apple struct {
	bin string
	log *slog.Logger // nil: no debug log
}

// SetLogger turns on the debug log of each call (--debug). The log has argv with secrets hidden.
func (a *Apple) SetLogger(l *slog.Logger) { a.log = l }

func (a *Apple) trace(args []string, start time.Time, code int, err error) {
	if a.log == nil {
		return
	}
	attrs := []any{"argv", Redact(args), "duration", time.Since(start).Round(time.Millisecond), "exit", code}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	a.log.Debug("container", attrs...)
}

var _ Runtime = (*Apple)(nil)

func NewApple(bin string) (*Apple, error) {
	if bin == "" {
		bin = DefaultBin
	}
	if !filepath.IsAbs(bin) || filepath.Clean(bin) != bin {
		return nil, fmt.Errorf("container binary %q must be a clean absolute path", bin)
	}
	return &Apple{bin: bin}, nil
}

// RunError keeps the stderr of `container` for the error message. No environment value is in argv or
// in the environment of the process, so stderr has none; build arguments are the exception (SECURITY.md §5).
type RunError struct {
	Verb     string
	ExitCode int
	Stderr   string
	Err      error
}

func (e *RunError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	msg = strings.TrimPrefix(msg, "Error: ")
	if msg == "" && e.Err != nil {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("container %s: %s", e.Verb, msg)
}

func (e *RunError) Unwrap() error {
	if strings.Contains(e.Stderr, "not found") {
		return ErrNotFound
	}
	return e.Err
}

func (a *Apple) run(ctx context.Context, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Env = os.Environ()
	cmd.Stdin = nil // /dev/null
	stdout := &limitedBuffer{max: maxStdout}
	stderr := &limitedBuffer{max: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay

	start := time.Now()
	err := cmd.Run()
	defer func() { a.trace(args, start, cmd.ProcessState.ExitCode(), err) }()
	if err == nil && stdout.overflow {
		err = fmt.Errorf("output is larger than %d bytes", maxStdout)
	}
	if err != nil {
		re := &RunError{Verb: verb(args), ExitCode: -1, Stderr: stderr.String(), Err: err}
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			re.ExitCode = ee.ExitCode()
		}
		if ctx.Err() != nil {
			re.Err = ctx.Err()
		}
		return nil, re
	}
	return stdout.Bytes(), nil
}

func verb(args []string) string {
	if len(args) > 1 && (args[0] == "network" || args[0] == "volume") {
		return args[0] + " " + args[1]
	}
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// TestedVersion is the runtime version of the tests (APPLE_CONTAINER.md).
const TestedVersion = "1.7.1"

var reVersion = regexp.MustCompile(`version (\d+)\.(\d+)\.(\d+)`)

// Version gives the version of the container CLI, for example "1.7.1".
func (a *Apple) Version(ctx context.Context) (string, error) {
	out, err := a.run(ctx, []string{"--version"})
	if err != nil {
		return "", err
	}
	m := reVersion.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("cannot read the version from %q", strings.TrimSpace(string(out)))
	}
	return m[1] + "." + m[2] + "." + m[3], nil
}

// VersionWarning gives a warning if the version is not 1.7.x, or "".
func VersionWarning(v string) string {
	if strings.HasPrefix(v, "1.7.") {
		return ""
	}
	return fmt.Sprintf("container %s is not the tested version %s; some functions can be different", v, TestedVersion)
}

func (a *Apple) ListContainers(ctx context.Context, all bool) ([]Container, error) {
	out, err := a.run(ctx, ListArgs(all))
	if err != nil {
		return nil, err
	}
	return ParseContainers(out)
}

func (a *Apple) Inspect(ctx context.Context, id string) (Container, error) {
	args, err := InspectArgs(id)
	if err != nil {
		return Container{}, err
	}
	out, err := a.run(ctx, args)
	if err != nil {
		return Container{}, err
	}
	cs, err := ParseContainers(out)
	if err != nil {
		return Container{}, err
	}
	if len(cs) != 1 || cs[0].ID != id {
		return Container{}, fmt.Errorf("inspect %q: %w", id, ErrNotFound)
	}
	return cs[0], nil
}

func (a *Apple) Create(ctx context.Context, spec ContainerSpec) (string, error) {
	args, err := CreateArgs(spec)
	if err != nil {
		return "", err
	}
	out, err := a.run(ctx, args)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(out))
	if id != spec.Name {
		return "", fmt.Errorf("container create: unexpected ID %q, want %q", id, spec.Name)
	}
	return id, nil
}

func (a *Apple) Start(ctx context.Context, id string) error {
	return a.simple(ctx, StartArgs, id)
}

// RunAttached has no call time limit: a one-shot service can run for a long time. The caller sets the
// limit with ctx.
func (a *Apple) RunAttached(ctx context.Context, id string, out io.Writer) (int, error) {
	args, err := StartAttachedArgs(id)
	if err != nil {
		return -1, err
	}
	return a.runStreaming(ctx, args, out, "start --attach")
}

// runStreaming sends the output to out and gives the exit code of the process in the container.
func (a *Apple) runStreaming(ctx context.Context, args []string, out io.Writer, verb string) (int, error) {
	w := &syncWriter{w: out}
	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = waitDelay
	start := time.Now()
	err := cmd.Run()
	a.trace(args, start, cmd.ProcessState.ExitCode(), err)
	if err == nil {
		return 0, nil
	}
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	// The client gives the exit code of the process. It also exits with 1 if it fails itself; then
	// its "Error:" line is in the output.
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() >= 0 {
		return ee.ExitCode(), nil
	}
	return -1, &RunError{Verb: verb, ExitCode: -1, Err: err}
}

// Exec has no call time limit of its own. The caller sets the limit with ctx (the health check timeout).
func (a *Apple) Exec(ctx context.Context, id string, argv []string, out io.Writer) (int, error) {
	args, err := ExecArgs(id, argv)
	if err != nil {
		return -1, err
	}
	return a.runStreaming(ctx, args, out, "exec")
}

// ExecInteractive gives the streams of the tool to the client. With a TTY, the terminal sends Ctrl-C to
// the client directly, so a cancel of ctx does not kill it: the user stops the command.
func (a *Apple) ExecInteractive(ctx context.Context, id string, spec ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	args, err := ExecInteractiveArgs(id, spec)
	if err != nil {
		return -1, err
	}
	cmd := exec.Command(a.bin, args...)
	cmd.Env = os.Environ()
	if spec.Interactive {
		cmd.Stdin = stdin
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	start := time.Now()
	err = cmd.Run()
	a.trace(args, start, cmd.ProcessState.ExitCode(), err)
	if err == nil {
		return 0, nil
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() >= 0 {
		return ee.ExitCode(), nil
	}
	return -1, &RunError{Verb: "exec", ExitCode: -1, Err: err}
}

// Logs has no call time limit, because -f runs until the user stops it.
func (a *Apple) Logs(ctx context.Context, id string, opts LogOptions, out io.Writer) error {
	args, err := LogsArgs(id, opts)
	if err != nil {
		return err
	}
	code, err := a.runStreaming(ctx, args, out, "logs")
	if err != nil {
		return err
	}
	if code != 0 {
		return &RunError{Verb: "logs", ExitCode: code, Err: fmt.Errorf("exit code %d", code)}
	}
	return nil
}

func (a *Apple) Stop(ctx context.Context, id string, timeout time.Duration) error {
	args, err := StopArgs(id, timeout)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) StopSignal(ctx context.Context, id string, timeout time.Duration, signal string) error {
	args, err := StopSignalArgs(id, timeout, signal)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) Delete(ctx context.Context, id string, force bool) error {
	args, err := DeleteArgs(id, force)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) ListNetworks(ctx context.Context) ([]Network, error) {
	out, err := a.run(ctx, NetworkListArgs())
	if err != nil {
		return nil, err
	}
	return ParseNetworks(out)
}

func (a *Apple) CreateNetwork(ctx context.Context, spec NetworkSpec) error {
	args, err := NetworkCreateArgs(spec)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) DeleteNetwork(ctx context.Context, name string) error {
	return a.simple(ctx, NetworkDeleteArgs, name)
}

func (a *Apple) ImageDigest(ctx context.Context, ref string) (string, error) {
	args, err := ImageInspectArgs(ref)
	if err != nil {
		return "", err
	}
	out, err := a.run(ctx, args)
	if err != nil {
		return "", err
	}
	return ParseImageDigest(out)
}

func (a *Apple) ImageDigests(ctx context.Context) ([]string, error) {
	out, err := a.run(ctx, ImageListArgs())
	if err != nil {
		return nil, err
	}
	return ParseImageDigests(out)
}

// Build has no call time limit: a build can take a long time. The caller sets the limit with ctx.
func (a *Apple) Build(ctx context.Context, spec BuildSpec, out io.Writer) error {
	args, err := BuildArgs(spec)
	if err != nil {
		return err
	}
	code, err := a.runStreaming(ctx, args, out, "build")
	if err != nil {
		return err
	}
	if code != 0 {
		return &RunError{Verb: "build", ExitCode: code, Err: fmt.Errorf("exit code %d", code)}
	}
	return nil
}

func (a *Apple) ImagePull(ctx context.Context, ref, platform string) error {
	args, err := ImagePullArgs(ref, platform)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) ImageSave(ctx context.Context, ref, path, platform string) error {
	args, err := ImageSaveArgs(ref, path, platform)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) ListVolumes(ctx context.Context) ([]Volume, error) {
	out, err := a.run(ctx, VolumeListArgs())
	if err != nil {
		return nil, err
	}
	return ParseVolumes(out)
}

func (a *Apple) CreateVolume(ctx context.Context, spec VolumeSpec) error {
	args, err := VolumeCreateArgs(spec)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

func (a *Apple) DeleteVolume(ctx context.Context, name string) error {
	return a.simple(ctx, VolumeDeleteArgs, name)
}

func (a *Apple) simple(ctx context.Context, build func(string) ([]string, error), id string) error {
	args, err := build(id)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, args)
	return err
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// limitedBuffer keeps the first max bytes. A runtime that writes too much cannot use all memory.
type limitedBuffer struct {
	bytes.Buffer
	max      int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room < len(p) {
		b.overflow = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}
