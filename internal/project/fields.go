package project

import (
	"reflect"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// Group says what the tool does with a Compose setting (DESIGN.md §5, CLAUDE.md rule 5).
type Group int

const (
	Supported       Group = iota // changed into a runtime option
	Orchestrator                 // done by the tool itself
	IgnoredHarmless              // no effect on a local stack
	Unsupported                  // gives a finding
)

type rule struct {
	group Group
	// For Unsupported: true if the setting changes behavior. Then the finding is an error.
	err bool
	// When the tool can support it, if known.
	later string
}

func sup() rule                { return rule{group: Supported} }
func orch() rule               { return rule{group: Orchestrator} }
func harmless() rule           { return rule{group: IgnoredHarmless} }
func errorUntil(m string) rule { return rule{group: Unsupported, err: true, later: m} }
func warnUntil(m string) rule  { return rule{group: Unsupported, later: m} }
func errorNever() rule         { return rule{group: Unsupported, err: true} }
func warnNever() rule          { return rule{group: Unsupported} }

// serviceFields has one entry for each field of types.ServiceConfig, with the fields of the embedded
// ContainerSpec and WorkloadSpec. A test makes sure that a new compose-go field gets an entry.
var serviceFields = map[string]rule{
	// ServiceConfig
	"Name":          sup(),
	"Profiles":      orch(),     // the loader selects services
	"Deploy":        orch(),     // only resources.limits (resources.go)
	"Develop":       harmless(), // only for `compose watch`
	"Restart":       orch(),     // a value other than "no" gives a warning (D12)
	"Scale":         orch(),     // only 1
	"Attach":        harmless(), // only for attached up
	"ContainerName": sup(),
	"Provider":      errorNever(),
	"Extends":       orch(), // the loader merges it
	"ExternalLinks": errorNever(),
	"Links":         errorNever(),
	"Net":           errorNever(),
	"PreStart":      errorNever(),
	"PostStart":     errorNever(),
	"PreStop":       errorNever(),
	"Extensions":    harmless(),

	// ContainerSpec
	"Annotations":       warnNever(),
	"BlkioConfig":       warnNever(),
	"CapAdd":            errorUntil("Milestone 5"),
	"CapDrop":           errorUntil("Milestone 5"),
	"CgroupParent":      warnNever(),
	"Cgroup":            warnNever(),
	"CPUCount":          warnNever(),
	"CPUPercent":        warnNever(),
	"CPUPeriod":         warnNever(),
	"CPUQuota":          warnNever(),
	"CPURTPeriod":       warnNever(),
	"CPURTRuntime":      warnNever(),
	"CPUS":              sup(),
	"CPUSet":            warnNever(),
	"CPUShares":         warnNever(),
	"Command":           sup(),
	"Configs":           errorNever(),
	"CredentialSpec":    warnNever(),
	"DeviceCgroupRules": errorNever(),
	"Devices":           errorNever(),
	"DNS":               errorNever(),
	"DNSOpts":           errorNever(),
	"DNSSearch":         errorNever(),
	"DomainName":        orch(), // a warning in normaliseService
	"Entrypoint":        sup(),
	"Environment":       sup(),
	"EnvFiles":          sup(),  // read after the path check (SECURITY.md §4a)
	"ExtraHosts":        orch(), // goes into the generated hosts file
	"GroupAdd":          errorNever(),
	"Gpus":              errorNever(),
	"Hostname":          sup(), // through the container name
	"Image":             sup(),
	"Init":              warnUntil("Milestone 5"),
	"Ipc":               errorNever(),
	"Isolation":         warnNever(),
	"Labels":            warnUntil("Milestone 4"),
	"LabelFiles":        warnUntil("Milestone 4"),
	"CustomLabels":      harmless(), // internal to compose-go, not in the file
	"Logging":           warnNever(),
	"LogDriver":         warnNever(),
	"LogOpt":            warnNever(),
	"MemLimit":          sup(),
	"MemReservation":    warnNever(),
	"MemSwapLimit":      warnNever(),
	"MemSwappiness":     warnNever(),
	"MacAddress":        warnNever(),
	"Models":            errorNever(),
	"NetworkMode":       errorNever(),
	"Networks":          orch(), // Milestone 3: only the default network
	"OomKillDisable":    warnNever(),
	"OomScoreAdj":       warnNever(),
	"Pid":               errorNever(),
	"PidsLimit":         warnNever(),
	"Platform":          warnUntil("Milestone 5"),
	"Privileged":        errorNever(),
	"PullPolicy":        warnUntil("Milestone 5"),
	"PullRefreshAfter":  warnNever(),
	"ReadOnly":          errorUntil("Milestone 4"),
	"Runtime":           errorNever(),
	"Secrets":           errorNever(),
	"SecurityOpt":       errorNever(),
	"ShmSize":           warnNever(),
	"StopGracePeriod":   warnUntil("Milestone 5"),
	"StopSignal":        warnUntil("Milestone 5"),
	"StorageOpt":        warnNever(),
	"Sysctls":           errorNever(),
	"Tmpfs":             sup(),
	"Ulimits":           warnNever(),
	"Umask":             warnNever(),
	"UseAPISocket":      errorNever(),
	"User":              errorUntil("Milestone 4"),
	"UserNSMode":        errorNever(),
	"Uts":               errorNever(),
	"VolumeDriver":      warnNever(),
	"Volumes":           sup(),
	"VolumesFrom":       errorNever(),
	"WorkingDir":        sup(),

	// WorkloadSpec
	"Build":       sup(), // the build table in build.go
	"DependsOn":   orch(),
	"Dockerfile":  errorUntil("Milestone 5"),
	"Expose":      harmless(), // containers on one network can connect to all ports
	"HealthCheck": orch(),     // runs through container exec (D10)
	"Ports":       sup(),
	"StdinOpen":   warnNever(),
	"Tty":         warnNever(),
}

type setField struct {
	goName   string
	yamlName string
	value    reflect.Value
}

// setStructFields gives the fields of any struct that are not empty.
func setStructFields(v any) []setField {
	var out []setField
	walkFields(reflect.ValueOf(v), func(f reflect.StructField, fv reflect.Value) {
		if !isEmpty(fv) {
			out = append(out, setField{goName: f.Name, yamlName: yamlName(f), value: fv})
		}
	})
	return out
}

// setFields gives the fields of a service that are not zero, with the embedded structs flattened.
func setFields(s types.ServiceConfig) []setField {
	var out []setField
	walkFields(reflect.ValueOf(s), func(f reflect.StructField, v reflect.Value) {
		if !isEmpty(v) {
			out = append(out, setField{goName: f.Name, yamlName: yamlName(f), value: v})
		}
	})
	return out
}

// isEmpty: compose-go gives empty maps and lists that are not nil. They are not set in the file.
func isEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Map, reflect.Slice:
		return v.Len() == 0
	}
	return v.IsZero()
}

func walkFields(v reflect.Value, fn func(reflect.StructField, reflect.Value)) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			walkFields(v.Field(i), fn)
			continue
		}
		fn(f, v.Field(i))
	}
}

func yamlName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if name == "" || name == "-" {
		return f.Name
	}
	return name
}
