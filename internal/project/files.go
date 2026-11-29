package project

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// FileSource is a top-level secret or config. File is a resolved path in the project directory. A
// value from `environment` or `content` is in Content; it never goes into output (SECURITY.md T6).
type FileSource struct {
	Kind    string `json:"kind"` // "secret" or "config"
	Key     string `json:"key"`
	File    string `json:"file,omitempty"`
	Inline  bool   `json:"inline,omitempty"`
	Content string `json:"-"`
	// External is the name of an external secret in the macOS keychain. up reads the value.
	External string `json:"external,omitempty"`
}

var reExternalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// FileMount mounts a secret or a config read-only into a service.
type FileMount struct {
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Target string `json:"target"`
}

func fileSources(tp *types.Project, projectDir string) ([]FileSource, []Finding, error) {
	var out []FileSource
	var fs []Finding
	add := func(kind, key string, o types.FileObjectConfig) error {
		field := kind + "s." + key
		find := func(sev Severity, msg string) { fs = append(fs, Finding{Severity: sev, Field: field, Message: msg}) }
		if o.Driver != "" || o.TemplateDriver != "" || len(o.DriverOpts) > 0 || len(o.Labels) > 0 {
			find(Warning, "driver, template_driver and labels are not supported")
		}
		src := FileSource{Kind: kind, Key: key}
		switch {
		case bool(o.External) && kind == "secret":
			// The value is in the keychain, for the project directory (DESIGN.md D20).
			name := o.Name
			if name == "" {
				name = key
			}
			if !reExternalName.MatchString(name) {
				return Errorf("%s: invalid external name %s", field, strconv.Quote(name))
			}
			src.External = name
		case bool(o.External):
			find(Failure, "external configs are not supported")
			return nil
		case o.File != "":
			if err := insideDir(projectDir, o.File); err != nil {
				return Errorf("%s: %v", field, err)
			}
			resolved, err := evalExisting(o.File)
			if err != nil {
				find(Failure, fmt.Sprintf("file %s does not exist", strconv.Quote(o.File)))
				return nil
			}
			if strings.ContainsAny(resolved, ":") {
				find(Failure, fmt.Sprintf("file %s contains ':', which the runtime cannot mount", strconv.Quote(resolved)))
				return nil
			}
			src.File = resolved
		case o.Environment != "":
			v, ok := tp.Environment[o.Environment]
			if !ok {
				find(Failure, fmt.Sprintf("the variable %s is not set", strconv.Quote(o.Environment)))
				return nil
			}
			src.Inline, src.Content = true, v
		case o.Content != "":
			src.Inline, src.Content = true, o.Content
		default:
			find(Failure, "a source (file, environment or content) is necessary")
			return nil
		}
		out = append(out, src)
		return nil
	}
	for _, k := range sortedKeys(tp.Secrets) {
		if err := add("secret", k, types.FileObjectConfig(tp.Secrets[k])); err != nil {
			return nil, nil, err
		}
	}
	for _, k := range sortedKeys(tp.Configs) {
		if err := add("config", k, types.FileObjectConfig(tp.Configs[k])); err != nil {
			return nil, nil, err
		}
	}
	return out, fs, nil
}

func evalExisting(p string) (string, error) {
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return evalSymlinks(p)
}

// fileMounts reads the secrets and configs of a service. A secret goes to /run/secrets/<name> and a
// config to /<name>, unless the file gives a target.
func fileMounts(s types.ServiceConfig, find func(Severity, string, string)) ([]FileMount, error) {
	var out []FileMount
	add := func(kind string, r types.FileReferenceConfig) error {
		if r.UID != "" || r.GID != "" || r.Mode != nil {
			find(Warning, kind+"s", fmt.Sprintf("%s: uid, gid and mode are not supported", strconv.Quote(r.Source)))
		}
		target := r.Target
		switch {
		case target == "" && kind == "secret":
			target = "/run/secrets/" + r.Source
		case target == "":
			target = "/" + r.Source
		case !strings.HasPrefix(target, "/") && kind == "secret":
			target = path.Join("/run/secrets", target)
		}
		if err := validate.ContainerPath(target); err != nil || strings.ContainsRune(target, ':') {
			return Errorf("%s %s: invalid target %s", kind, strconv.Quote(r.Source), strconv.Quote(target))
		}
		out = append(out, FileMount{Kind: kind, Key: r.Source, Target: target})
		return nil
	}
	for _, r := range s.Secrets {
		if err := add("secret", types.FileReferenceConfig(r)); err != nil {
			return nil, err
		}
	}
	for _, r := range s.Configs {
		if err := add("config", types.FileReferenceConfig(r)); err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target < out[j].Target })
	return out, nil
}
