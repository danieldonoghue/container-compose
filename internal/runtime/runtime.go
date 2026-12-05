// Package runtime is the only package that starts processes. It has the Runtime interface, the pure
// argv builder and the adapter for the Apple `container` CLI (DESIGN.md §9, SECURITY.md §5).
package runtime

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"time"
)

var ErrNotFound = errors.New("not found")

type State string

const (
	StateUnknown  State = "unknown"
	StateStopped  State = "stopped"
	StateRunning  State = "running"
	StateStopping State = "stopping"
)

type Container struct {
	ID       string
	Image    string
	Labels   map[string]string
	State    State
	Ports    []Port
	Networks []Attachment
	Started  time.Time
	// Mounts has the source of each mount. It is nil if the runtime did not give the mounts.
	Mounts []string
}

// An Attachment exists only while the container runs. The runtime gives a new IP at each start.
type Attachment struct {
	Network string
	IPv4    netip.Prefix
}

type Port struct {
	HostIP        netip.Addr // the zero value means 127.0.0.1 (SECURITY.md T7)
	HostPort      int
	ContainerPort int
	Protocol      string // "tcp" or "udp"; empty means tcp
	// Count is the number of ports in a range; 0 means 1. The runtime takes a range as one --publish.
	Count int `json:",omitempty"`
}

type Network struct {
	ID      string
	Labels  map[string]string
	Subnet  netip.Prefix
	Gateway netip.Addr // the address of the Mac on this network (APPLE_CONTAINER.md §4)
}

type ContainerSpec struct {
	Name  string
	Image string
	// Entrypoint replaces the entrypoint of the image and removes its CMD (APPLE_CONTAINER.md §2).
	Entrypoint string
	Command    []string // arguments of the init process, after the image
	WorkingDir string
	// EnvFile is an absolute path. The values stay out of argv and out of the environment of the
	// container CLI. The runtime reads each line raw: KEY=VALUE, no quotes (APPLE_CONTAINER.md §8).
	EnvFile string
	Labels  map[string]string
	Mounts  []Mount
	// UserLabels come from the Compose file. Labels are the labels of the tool (DESIGN.md §6).
	UserLabels map[string]string
	User       string
	CapAdd     []string
	CapDrop    []string
	Init       bool
	ReadOnly   bool
	TTY        bool
	// Interactive keeps the standard input open (stdin_open).
	Interactive bool
	Ulimits     []Ulimit
	Platform    string
	ShmSizeMiB  int
	CPUs        int // 0: the runtime default
	MemoryMiB   int // 0: the runtime default; at least 200
	Networks    []string
	Ports       []Port
	// NetworkMACs gives a MAC address for some networks, by network name (--network <name>,mac=).
	NetworkMACs map[string]string
	DNS         []string // nameserver addresses
	DNSSearch   []string
	DNSOptions  []string
}

// ExecSpec is for an interactive exec of the user. Values for EnvFile come from an env file (rule 6).
type ExecSpec struct {
	Argv        []string
	Interactive bool // attach stdin
	TTY         bool
	User        string
	WorkDir     string
	EnvFile     string
	EnvNames    []string // -e KEY: the value comes from the environment of the tool
}

// BuildSpec: Context and Dockerfile are absolute paths. Args values are in argv (APPLE_CONTAINER.md §6).
type BuildSpec struct {
	Tag        string
	Context    string
	Dockerfile string
	Args       map[string]string
	Target     string
	NoCache    bool
	Pull       bool
	Labels     map[string]string
	Tags       []string // more tags
	SSH        bool     // --ssh default
	Platform   string   // "": linux/arm64
	// Secrets go as --secret id=<ID>,src=<Src>. Src is a file; the value is never in argv (rule 6).
	Secrets []BuildSecret
}

type BuildSecret struct {
	ID, Src string
}

type LogOptions struct {
	Follow bool
	Tail   int // the last Tail lines; 0 or less means all
}

type Ulimit struct {
	Name       string
	Soft, Hard int
}

type MountType string

const (
	MountBind   MountType = "bind"
	MountVolume MountType = "volume"
	MountTmpfs  MountType = "tmpfs"
)

// Mount: Source is an absolute host path (bind) or a volume name (volume). tmpfs has no Source.
type Mount struct {
	Type     MountType
	Source   string
	Target   string
	ReadOnly bool
}

type Volume struct {
	Name   string
	Labels map[string]string
}

type VolumeSpec struct {
	Name   string
	Labels map[string]string
}

type NetworkSpec struct {
	Name     string
	Labels   map[string]string
	Internal bool // host only: no access to external networks
}

// Runtime is the subset of DESIGN.md §9 that the tool uses now. Later milestones add methods.
type Runtime interface {
	ListContainers(ctx context.Context, all bool) ([]Container, error)
	Inspect(ctx context.Context, id string) (Container, error)
	Create(ctx context.Context, spec ContainerSpec) (id string, err error)
	Start(ctx context.Context, id string) error
	// RunAttached starts a stopped container attached and waits for its process. The output goes to
	// out. If the context is cancelled, the client sends SIGTERM to the process (APPLE_CONTAINER.md §2).
	RunAttached(ctx context.Context, id string, out io.Writer) (exitCode int, err error)
	Stop(ctx context.Context, id string, timeout time.Duration) error
	// StopSignal is Stop with another signal than SIGTERM (stop_signal).
	StopSignal(ctx context.Context, id string, timeout time.Duration, signal string) error
	// Logs writes the output of the container to out. The runtime gives stderr after stdout, not in
	// time sequence (APPLE_CONTAINER.md §2). With Follow, it returns when ctx ends.
	Logs(ctx context.Context, id string, opts LogOptions, out io.Writer) error
	// ExecInteractive runs a command of the user with the streams of the tool and gives its exit code.
	ExecInteractive(ctx context.Context, id string, spec ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// Exec runs a command in a running container and gives its exit code. The output goes to out. A
	// command that cannot start gives exit code 1 (APPLE_CONTAINER.md §2).
	Exec(ctx context.Context, id string, argv []string, out io.Writer) (exitCode int, err error)
	Delete(ctx context.Context, id string, force bool) error
	ListNetworks(ctx context.Context) ([]Network, error)
	CreateNetwork(ctx context.Context, spec NetworkSpec) error
	DeleteNetwork(ctx context.Context, name string) error
	// ImageDigest gives the digest of a local image (sha256:<hex>), or ErrNotFound.
	ImageDigest(ctx context.Context, ref string) (string, error)
	ImagePull(ctx context.Context, ref, platform string) error // platform "": linux/arm64
	// Build builds an image for BuildSpec.Platform ("" is linux/arm64). The build output goes to out.
	Build(ctx context.Context, spec BuildSpec, out io.Writer) error
	// ImageDigests gives the digests of all local images.
	ImageDigests(ctx context.Context) ([]string, error)
	// ImageSave writes the image for the platform ("" is linux/arm64) as an OCI tar to the absolute path.
	ImageSave(ctx context.Context, ref, path, platform string) error
	ListVolumes(ctx context.Context) ([]Volume, error)
	CreateVolume(ctx context.Context, spec VolumeSpec) error
	DeleteVolume(ctx context.Context, name string) error
}
