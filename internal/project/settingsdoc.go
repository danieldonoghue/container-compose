package project

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// settingNotes add facts to the generated table that the group does not tell. Keys are Go field
// names; "build." is the prefix for the build table.
var settingNotes = map[string]string{
	"Build":            "See the build settings below",
	"build.Labels":     "The same rules as the labels of a service",
	"build.SSH":        "Only `default` (your SSH agent), and only with `--allow-ssh-agent`: it gives the build access to your keys",
	"build.Secrets":    "Top-level secrets, mounted at `/run/secrets/<id>` during the build. `target` sets the ID. A value from `environment` or the keychain (`external: true`, which Docker Compose does not support for builds) goes into a temporary file (mode 0600) that the tool deletes after the build. `uid`, `gid` and `mode` give a warning",
	"build.Tags":       "More tags for the built image",
	"build.Platforms":  "One platform: `linux/arm64`, or `linux/amd64` through Rosetta. It must agree with `platform` of the service. Without it, the build uses `platform` of the service",
	"Configs":          "Read-only file mounts. `file:` must be in the project directory",
	"ContainerName":    "Letters, digits, `_` and `-` only (no `.`)",
	"CPUS":             "The runtime gives whole CPUs: a fraction is rounded up, with a warning. Also `deploy.resources.limits.cpus`",
	"Deploy":           "Only `resources.limits` (CPUs and memory)",
	"DNS":              "IP addresses. Not with `discovery: dns`, which gives the resolv.conf itself (NAME_RESOLUTION.md)",
	"DNSOpts":          "Options such as `ndots:2` or `rotate`. Not with `discovery: dns`",
	"DNSSearch":        "Domain names. Not with `discovery: dns`",
	"Dockerfile":       "The Compose schema does not permit it for a service, so the load stops. Use `build.dockerfile`",
	"DependsOn":        "`service_started`, `service_healthy` and `service_completed_successfully`",
	"Name":             "The key of the service in `services`. Letters, digits, `_` and `-` only (no `.`)",
	"EnvFiles":         "Each file must be in the project directory",
	"Environment":      "The values go to the runtime in an env file, never in argv",
	"Extends":          "`file:` must be in the project directory",
	"ExtraHosts":       "Goes into the generated hosts file. `host-gateway` is the Mac",
	"HealthCheck":      "Runs with `container exec`. Also from the image",
	"Hostname":         "Through the container name (the runtime uses its first label)",
	"LabelFiles":       "Each file must be in the project directory",
	"Labels":           "The prefix `dev.container-compose.` is for the tool only",
	"MemLimit":         "Less than 200 MiB becomes 200 MiB, with a warning. Also `deploy.resources.limits.memory`",
	"MacAddress":       "For the first network. A unicast address, unique on each network",
	"Networks":         "Aliases go into the generated hosts files or the DNS answers. `mac_address` of a network is supported (unicast, unique); `interface_name`, `driver_opts` and fixed addresses are not",
	"Platform":         "`linux/arm64`, or `linux/amd64` through Rosetta. `pull`, the build and the image check use it too",
	"Ports":            "The host IP is 127.0.0.1 if the file does not give one. A host port is necessary. The tool combines a range into one value; the runtime permits 64 for each container",
	"PullPolicy":       "`missing` or `if_not_present` (the default): pull or build a missing image. `always`: pull at each `up` (not at `start` or `restart`); a new image replaces the container, and `up` stops if the pull fails, also offline. `never`: never pull; `up` stops if the image is not on this Mac, but a service with `build` builds a missing image; `pull` skips the service. `build`: build at each `up`. `always` with `build` acts as `build`, with a warning. An image that a service with `build` makes is local: `always`, `never` and the `pull` command do not pull it or check it before the build. The refresh values (`refresh`, `daily`, `weekly`, `every_<time>`) give a warning and act as `missing`",
	"PullRefreshAfter": "The interval for `pull_policy: refresh`. The tool does not support the refresh values (see `pull_policy`)",
	"Restart":          "Only `no`. Other values give a warning: the runtime has no restart policies",
	"Scale":            "Only 1",
	"Secrets":          "Read-only file mounts. `file:` must be in the project directory; `external: true` uses the keychain",
	"StdinOpen":        "Use it with `tty`. Without `tty`, a warning: the runtime closes the standard input after a detached start",
	"StopGracePeriod":  "A label on the container, so `stop` and `down` use it also without the file",
	"StopSignal":       "A label on the container, so `stop` and `down` use it also without the file",
	"Tty":              "With `tty: true`, a shell such as `sh` stays running after `up -d`. Use `container-compose exec <service> sh` to use it; there is no `attach`",
	"Tmpfs":            "No size or mode",
	"Volumes":          "Bind sources must be in the project directory, unless you use `--allow-outside-mounts`",
	"build.Args":       "The values are in the process list while the build runs (SECURITY.md T6)",
	"build.Context":    "Must be in the project directory, unless you use `--allow-outside-mounts`",
}

func groupText(r rule) string {
	switch r.group {
	case Supported:
		return "Supported"
	case Orchestrator:
		return "Supported (the tool does it)"
	case IgnoredHarmless:
		return "Ignored (no effect on a local stack)"
	}
	s := "Not supported: warning"
	if r.err {
		s = "Not supported: error, `up` stops"
	}
	if r.later != "" {
		s += " (" + r.later + ")"
	}
	return s
}

func settingsRows(v any, rules map[string]rule, notePrefix string) []string {
	var rows []string
	walkFields(reflect.ValueOf(v), func(f reflect.StructField, _ reflect.Value) {
		name := yamlName(f)
		if name == f.Name {
			return // not a key of the file (internal to compose-go)
		}
		if strings.HasPrefix(name, "#") {
			name = "x-*"
		}
		r := rules[f.Name]
		row := fmt.Sprintf("| `%s` | %s |", name, groupText(r))
		if n := settingNotes[notePrefix+f.Name]; n != "" {
			row = fmt.Sprintf("| `%s` | %s. %s |", name, groupText(r), n)
		}
		rows = append(rows, row)
	})
	sort.Strings(rows)
	return rows
}

// SettingsDoc gives docs/SETTINGS.md. It comes from the field tables, so it agrees with the code.
func SettingsDoc() string {
	var b strings.Builder
	b.WriteString(`# Compose settings

This file is generated from the field tables in ` + "`internal/project`" + `. Do not change it by hand.
Do ` + "`make docs`" + ` after a change to the tables.

Each setting of a service is in one group (CLAUDE.md rule 5):

- **Supported**: the tool changes it into a runtime option, or does it itself.
- **Ignored**: it has no effect on a local stack.
- **Not supported**: it gives a finding. An error stops ` + "`up`" + `. A warning does not. With ` + "`--strict`" + `,
  each finding is an error.

## Service settings

| Setting | What the tool does |
|---|---|
`)
	for _, r := range settingsRows(types.ServiceConfig{}, serviceFields, "") {
		b.WriteString(r + "\n")
	}
	b.WriteString(`
## Build settings (` + "`build:`" + `)

| Setting | What the tool does |
|---|---|
`)
	for _, r := range settingsRows(types.BuildConfig{}, buildFields, "build.") {
		b.WriteString(r + "\n")
	}
	b.WriteString(topLevelDoc)
	return b.String()
}

// topLevelDoc describes the top-level keys. The rules are in projectFindings, extensionFindings,
// projectNetworks and projectVolumes; change this text with them.
const topLevelDoc = `
## Top-level settings

| Setting | What the tool does |
|---|---|
| ` + "`name`" + ` | Supported. The project name |
| ` + "`services`" + ` | Supported. See the service settings above |
| ` + "`networks`" + ` | Supported: ` + "`external`, `internal`, `name`" + `. Only the ` + "`bridge`" + ` driver. ` + "`driver_opts`, `ipam`" + ` and ` + "`enable_ipv4: false`" + ` give an error. ` + "`labels`" + ` and ` + "`enable_ipv6`" + ` give a warning |
| ` + "`volumes`" + ` | Supported: ` + "`external`, `name`" + `. Only the ` + "`local`" + ` driver. ` + "`driver_opts`" + ` gives an error, ` + "`labels`" + ` a warning |
| ` + "`secrets`, `configs`" + ` | Supported. See ` + "`secrets`" + ` and ` + "`configs`" + ` above |
| ` + "`include`" + ` | Supported. The files must be in the project directory |
| ` + "`models`, `jobs`" + ` | Not supported: error, ` + "`up`" + ` stops |
| ` + "`x-container-compose`" + ` | The settings of this tool: ` + "`discovery`" + ` (` + "`hosts`" + ` or ` + "`dns`" + `, docs/NAME_RESOLUTION.md) and ` + "`strict`" + ` (` + "`true`" + ` or ` + "`false`" + `). Another key gives an error |
| ` + "`x-*`" + ` (other) | Ignored. The ` + "`x-*`" + ` rows above are extensions in a service or a build |
`
