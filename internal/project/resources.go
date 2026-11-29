package project

import (
	"fmt"
	"math"
	"strconv"

	"github.com/compose-spec/compose-go/v2/types"
)

const (
	minMemoryMiB = 200 // the runtime refuses less (APPLE_CONTAINER.md §8)
	maxCPUs      = 64
	maxMemoryMiB = 1 << 20 // 1 TiB
)

// normaliseResources reads cpus, mem_limit and deploy.resources.limits. Each container is a VM, so
// the values set the size of the VM. The runtime takes only whole CPUs.
func normaliseResources(s types.ServiceConfig, out *Service, find func(Severity, string, string)) {
	cpus := float64(s.CPUS)
	mem := int64(s.MemLimit)
	if d := s.Deploy; d != nil {
		if d.Resources.Limits != nil {
			if c := float64(d.Resources.Limits.NanoCPUs); c > 0 {
				cpus = c
			}
			if m := int64(d.Resources.Limits.MemoryBytes); m > 0 {
				mem = m
			}
			if d.Resources.Limits.Pids != 0 || len(d.Resources.Limits.Devices) > 0 || len(d.Resources.Limits.GenericResources) > 0 {
				find(Warning, "deploy", "resources.limits: only cpus and memory are supported")
			}
		}
		if d.Resources.Reservations != nil {
			find(Warning, "deploy", "resources.reservations is not supported; a container gets its full limits")
		}
		if d.Replicas != nil && *d.Replicas != 1 {
			find(Failure, "deploy", "replicas: only one container for each service is supported")
		}
		if d.Mode != "" || d.UpdateConfig != nil || d.RollbackConfig != nil || d.RestartPolicy != nil ||
			len(d.Placement.Constraints) > 0 || len(d.Placement.Preferences) > 0 || d.EndpointMode != "" || len(d.Labels) > 0 {
			find(Warning, "deploy", "only resources.limits is supported; the other deploy settings have no effect")
		}
	}
	if cpus > 0 {
		n := int(math.Ceil(cpus))
		if float64(n) != cpus {
			find(Warning, "cpus", fmt.Sprintf("%s CPUs: the runtime gives whole CPUs to the VM, so it gets %d", strconv.FormatFloat(cpus, 'f', -1, 64), n))
		}
		if n > maxCPUs {
			find(Failure, "cpus", fmt.Sprintf("%d CPUs is more than %d", n, maxCPUs))
		} else {
			out.CPUs = n
		}
	}
	if mem > 0 {
		mib := (mem + (1<<20 - 1)) >> 20
		if mib < minMemoryMiB {
			find(Warning, "mem_limit", fmt.Sprintf("%d MiB is less than the minimum of the runtime; the VM gets %d MiB", mib, minMemoryMiB))
			mib = minMemoryMiB
		}
		if mib > maxMemoryMiB {
			find(Failure, "mem_limit", "the memory is more than 1 TiB")
		} else {
			out.MemoryMiB = int(mib)
		}
	}
}
