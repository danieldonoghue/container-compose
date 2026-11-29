// Package orchestrate does up, down and ps with a Runtime. It finds the resources of a project by
// labels and names (DESIGN.md §6).
package orchestrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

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

// ownsContainer: the project owns a container only if the label and the name agree (SECURITY.md T9).
func ownsContainer(c runtime.Container, project string) bool {
	if c.Labels[LabelProject] != project {
		return false
	}
	svc := c.Labels[LabelService]
	if validate.ServiceName(svc) != nil {
		return false
	}
	name, err := ContainerName(project, svc)
	return err == nil && c.ID == name
}

func ownsNetwork(n runtime.Network, project string) bool {
	if n.Labels[LabelProject] != project {
		return false
	}
	name, err := NetworkName(project, n.Labels[LabelNetwork])
	return err == nil && n.ID == name
}

// configHash changes when a setting that the runtime cannot change in place changes. The "v1" prefix
// lets a later version change the input without a false match.
func configHash(spec runtime.ContainerSpec) string {
	b, _ := json.Marshal(struct {
		Image    string
		Command  []string
		Networks []string
		Ports    []runtime.Port
	}{spec.Image, spec.Command, spec.Networks, spec.Ports})
	sum := sha256.Sum256(append([]byte("v1\x00"), b...))
	return hex.EncodeToString(sum[:])
}
