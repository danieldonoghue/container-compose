// Package orchestrate does up, down and ps with a Runtime. It finds the resources of a project by
// labels and names (DESIGN.md §6).
package orchestrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
	"github.com/danieldonoghue/container-compose/internal/validate"
)

const (
	LabelPrefix     = "dev.container-compose."
	LabelProject    = LabelPrefix + "project"
	LabelService    = LabelPrefix + "service"
	LabelNetwork    = LabelPrefix + "network"
	LabelConfigHash = LabelPrefix + "config-hash"
	LabelVersion    = LabelPrefix + "version"
	LabelHostsHash  = LabelPrefix + "hosts-hash"
	// stop_signal and stop_grace_period (seconds), so stop and down know them without the file.
	LabelStopSignal  = LabelPrefix + "stop-signal"
	LabelStopTimeout = LabelPrefix + "stop-timeout"
	// LabelContainerName is set only for a container_name from the file.
	LabelContainerName = LabelPrefix + "container-name"
	LabelVolume        = LabelPrefix + "volume"
	// LabelNetworkName is set only for a network with a `name:` from the file.
	LabelNetworkName = LabelPrefix + "network-name"
	// LabelVolumeName is set only for a volume with a `name:` from the file.
	LabelVolumeName = LabelPrefix + "volume-name"
	// LabelProjectID is a hash of the canonical project directory and the name (state.ProjectID). A file
	// in another directory with the same project name does not own the resources (SECURITY.md T9).
	LabelProjectID = LabelPrefix + "project-id"

	defaultNetworkKey = "default"
)

func ContainerName(project, service string) (string, error) {
	name := project + "-" + service + "-1"
	return name, validate.ContainerName(name)
}

func NetworkName(project, key string) (string, error) {
	name := project + "_" + key
	return name, validate.NetworkName(name)
}

// sameProjectID: an empty id (no Compose file, only -p from the user) agrees with each resource. A
// resource without the label is from a version before the label.
func sameProjectID(labels map[string]string, id string) bool {
	have := labels[LabelProjectID]
	return id == "" || have == "" || have == id
}

// ownsContainer: the project owns a container only if the label and the name agree (SECURITY.md T9).
func ownsContainer(c runtime.Container, project, id string) bool {
	if c.Labels[LabelProject] != project || !sameProjectID(c.Labels, id) {
		return false
	}
	if c.Labels[LabelRole] != "" {
		name, err := DNSContainerName(project)
		return err == nil && c.Labels[LabelRole] == roleDNS && c.Labels[LabelService] == "" && c.ID == name
	}
	svc := c.Labels[LabelService]
	if validate.ServiceName(svc) != nil {
		return false
	}
	if custom := c.Labels[LabelContainerName]; custom != "" {
		return c.ID == custom
	}
	name, err := ContainerName(project, svc)
	return err == nil && c.ID == name
}

// serviceContainerName: with a hostname, the name is <first label>.<name>, because the runtime uses
// the first label of the container name as the hostname (APPLE_CONTAINER.md §3).
func serviceContainerName(project string, s project.Service) (string, error) {
	base, err := ContainerName(project, s.Name)
	if s.ContainerName != "" {
		base, err = s.ContainerName, validate.ContainerName(s.ContainerName)
	}
	if err != nil || s.Hostname == "" {
		return base, err
	}
	label, _, _ := strings.Cut(s.Hostname, ".")
	if err := validate.Hostname(label); err != nil {
		return "", err
	}
	name := label + "." + base
	if len(name) > validate.MaxContainerName {
		return "", fmt.Errorf("container name %s for hostname %s is longer than %d characters", strconv.Quote(name), strconv.Quote(s.Hostname), validate.MaxContainerName)
	}
	return name, nil
}

// ownsVolume: the label and the name must agree, the same as for containers (SECURITY.md T9).
// An external volume has no labels, so the project never owns it.
func ownsVolume(v runtime.Volume, project, id string) bool {
	key := v.Labels[LabelVolume]
	if v.Labels[LabelProject] != project || key == "" || !sameProjectID(v.Labels, id) {
		return false
	}
	if custom := v.Labels[LabelVolumeName]; custom != "" {
		return v.Name == custom
	}
	return v.Name == project+"_"+key
}

func ownsNetwork(n runtime.Network, project, id string) bool {
	key := n.Labels[LabelNetwork]
	if n.Labels[LabelProject] != project || key == "" || !sameProjectID(n.Labels, id) {
		return false
	}
	if custom := n.Labels[LabelNetworkName]; custom != "" {
		return n.ID == custom
	}
	name, err := NetworkName(project, key)
	return err == nil && n.ID == name
}

// configHash changes when a setting that the runtime cannot change in place changes. The "v1" prefix
// lets a later version change the input without a false match. The environment values are part of
// the input, so the label is a hash of them too; the runtime shows the values themselves anyway.
func configHash(spec runtime.ContainerSpec, env map[string]string) string {
	b, _ := json.Marshal(struct {
		Image      string
		Entrypoint string
		Command    []string
		WorkingDir string
		Env        map[string]string // json sorts the keys
		Mounts     []runtime.Mount
		Networks   []string
		Ports      []runtime.Port
		CPUs       int `json:",omitempty"`
		MemoryMiB  int `json:",omitempty"`
		// The settings of the process; nil when none is set, so older hashes stay the same.
		Process *processHash `json:",omitempty"`
	}{spec.Image, spec.Entrypoint, spec.Command, spec.WorkingDir, env, spec.Mounts, spec.Networks, spec.Ports, spec.CPUs, spec.MemoryMiB, newProcessHash(spec)})
	sum := sha256.Sum256(append([]byte("v1\x00"), b...))
	return hex.EncodeToString(sum[:])
}

// envFileContent gives the --env-file lines, sorted. The project loader refused line breaks.
func envFileContent(env map[string]string) []byte {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(k + "=" + env[k] + "\n")
	}
	return []byte(b.String())
}

type processHash struct {
	UserLabels map[string]string
	User       string
	CapAdd     []string
	CapDrop    []string
	Init       bool
	ReadOnly   bool
	Ulimits    []runtime.Ulimit
	Platform   string
	ShmSizeMiB int
	// omitempty: a container without these settings keeps its earlier hash.
	DNS         []string          `json:",omitempty"`
	DNSSearch   []string          `json:",omitempty"`
	DNSOptions  []string          `json:",omitempty"`
	NetworkMACs map[string]string `json:",omitempty"`
	TTY         bool              `json:",omitempty"`
	Interactive bool              `json:",omitempty"`
}

func newProcessHash(s runtime.ContainerSpec) *processHash {
	p := processHash{s.UserLabels, s.User, s.CapAdd, s.CapDrop, s.Init, s.ReadOnly, s.Ulimits, s.Platform, s.ShmSizeMiB,
		s.DNS, s.DNSSearch, s.DNSOptions, s.NetworkMACs, s.TTY, s.Interactive}
	if len(p.UserLabels) == 0 && p.User == "" && len(p.CapAdd) == 0 && len(p.CapDrop) == 0 && !p.Init && !p.ReadOnly &&
		len(p.Ulimits) == 0 && p.Platform == "" && p.ShmSizeMiB == 0 && len(p.DNS)+len(p.DNSSearch)+len(p.DNSOptions)+len(p.NetworkMACs) == 0 &&
		!p.TTY && !p.Interactive {
		return nil
	}
	return &p
}
