package project

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// Build is a validated build section. Context and Dockerfile are resolved absolute paths.
type Build struct {
	Context    string            `json:"context"`
	Dockerfile string            `json:"dockerfile"`
	Args       map[string]string `json:"args,omitempty"`
	Target     string            `json:"target,omitempty"`
	NoCache    bool              `json:"no_cache,omitempty"`
	Pull       bool              `json:"pull,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Tags       []string          `json:"tags,omitempty"` // more tags, after the image name
	SSH        bool              `json:"ssh,omitempty"`  // forward the SSH agent (only "default")
	// Platform is build.platforms (one entry) or the platform of the service; "" is linux/arm64.
	Platform string `json:"platform,omitempty"`
	// Secrets are top-level secrets that the build mounts at /run/secrets/<ID>.
	Secrets []BuildSecret `json:"secrets,omitempty"`
}

// BuildSecret: Key is the name of a top-level secret. ID is its target, or the key.
type BuildSecret struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// buildFields has one entry for each field of types.BuildConfig (rule 5). A test makes sure of it.
var buildFields = map[string]rule{
	"Context":            sup(),
	"Dockerfile":         sup(),
	"DockerfileInline":   errorNever(),
	"Entitlements":       errorNever(),
	"Args":               sup(), // the values are in argv (APPLE_CONTAINER.md §6, SECURITY.md T6)
	"Provenance":         warnNever(),
	"SBOM":               warnNever(),
	"SSH":                sup(), // only default, and only with --allow-ssh-agent (SECURITY.md T16)
	"Labels":             sup(),
	"CacheFrom":          warnNever(),
	"CacheTo":            warnNever(),
	"NoCache":            sup(),
	"NoCacheFilter":      warnNever(),
	"AdditionalContexts": errorNever(),
	"Pull":               sup(),
	"ExtraHosts":         errorNever(),
	"Isolation":          warnNever(),
	"Network":            warnNever(),
	"Target":             sup(),
	"Secrets":            sup(), // as --secret id=,src=; never env= (rule 6)
	"ShmSize":            warnNever(),
	"Tags":               sup(),
	"Ulimits":            warnNever(),
	"Platforms":          sup(), // one entry: linux/arm64 or linux/amd64 (Rosetta)
	"Privileged":         errorNever(),
	"Extensions":         harmless(),
}

var reTarget = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func normaliseBuild(b *types.BuildConfig, mc mountContext, find func(Severity, string, string)) (*Build, error) {
	for _, f := range setStructFields(*b) {
		r, ok := buildFields[f.goName]
		if !ok {
			find(Failure, "build."+f.yamlName, "unknown setting")
			continue
		}
		if r.group == Unsupported {
			sev, msg := Warning, "not supported"
			if r.err {
				sev = Failure
			}
			if r.later != "" {
				msg = "not supported yet (" + r.later + ")"
			}
			find(sev, "build."+f.yamlName, msg)
		}
	}
	var platform string
	switch {
	case len(b.Platforms) > 1:
		find(Failure, "build.platforms", "only one platform; an image for more than one platform is not supported")
	case len(b.Platforms) == 1 && !platforms[b.Platforms[0]]:
		find(Failure, "build.platforms", fmt.Sprintf("platform %s is not supported; linux/arm64 and linux/amd64 (Rosetta) are", strconv.Quote(b.Platforms[0])))
	case len(b.Platforms) == 1:
		platform = b.Platforms[0]
	}
	if !filepath.IsAbs(b.Context) {
		return nil, Errorf("build context %s: only a local directory is supported", strconv.Quote(b.Context))
	}
	ctxDir, err := mc.checkBuildPath(b.Context, "build context", true, find)
	if err != nil || ctxDir == "" {
		return nil, err
	}
	df := b.Dockerfile
	if df == "" {
		df = "Dockerfile"
	}
	if !filepath.IsAbs(df) {
		df = filepath.Join(b.Context, df)
	}
	dfPath, err := mc.checkBuildPath(df, "dockerfile", false, find)
	if err != nil || dfPath == "" {
		return nil, err
	}
	out := &Build{Context: ctxDir, Dockerfile: dfPath, NoCache: b.NoCache, Pull: b.Pull, Platform: platform}
	if b.Target != "" {
		if !reTarget.MatchString(b.Target) {
			return nil, Errorf("build target %s: letters, digits, '_', '.' and '-'", strconv.Quote(b.Target))
		}
		out.Target = b.Target
	}
	for _, k := range sortedKeys(b.Labels) {
		v := b.Labels[k]
		if msg := labelProblem(k, v); msg != "" {
			return nil, Errorf("build label %s: %s", strconv.Quote(k), msg)
		}
		if out.Labels == nil {
			out.Labels = map[string]string{}
		}
		out.Labels[k] = v
	}
	if len(b.Tags) > 16 {
		return nil, Errorf("build.tags: more than 16 tags")
	}
	for _, t := range b.Tags {
		if err := validate.ImageRef(t); err != nil {
			return nil, Errorf("build.tags: %v", err)
		}
		out.Tags = append(out.Tags, t)
	}
	for _, k := range b.SSH {
		switch {
		case k.ID != "default" || k.Path != "":
			find(Failure, "build.ssh", fmt.Sprintf("%s: the runtime supports only default (the SSH agent)", strconv.Quote(k.ID)))
		case !mc.allowSSHAgent:
			find(Failure, "build.ssh", "it gives the Dockerfile access to your SSH agent, and thus to your keys; use --allow-ssh-agent if you trust this file")
		default:
			out.SSH = true
		}
	}
	seen := map[string]bool{}
	for _, r := range b.Secrets {
		if r.UID != "" || r.GID != "" || r.Mode != nil {
			find(Warning, "build.secrets", fmt.Sprintf("%s: uid, gid and mode have no effect in a build", strconv.Quote(r.Source)))
		}
		id := r.Target
		if id == "" {
			id = r.Source
		}
		if !reTarget.MatchString(id) {
			return nil, Errorf("build.secrets: invalid ID %s", strconv.Quote(id))
		}
		if seen[id] {
			return nil, Errorf("build.secrets: the ID %s occurs two times", strconv.Quote(id))
		}
		seen[id] = true
		out.Secrets = append(out.Secrets, BuildSecret{ID: id, Key: r.Source})
	}
	for _, k := range sortedKeys(b.Args) {
		v := b.Args[k]
		if err := validate.EnvName(k); err != nil {
			return nil, Errorf("build arg: %v", err)
		}
		if v == nil {
			continue // no value in the file or the project environment
		}
		if err := validate.EnvValue(k, *v); err != nil {
			return nil, err
		}
		if strings.ContainsAny(*v, "\r\n") {
			find(Failure, "build.args", fmt.Sprintf("the value of %s has a line break", strconv.Quote(k)))
			continue
		}
		if reSecretName.MatchString(k) {
			find(Warning, "build.args", fmt.Sprintf("%s looks like a secret; build arguments are visible in the process list and in the image history", strconv.Quote(k)))
		}
		if out.Args == nil {
			out.Args = map[string]string{}
		}
		out.Args[k] = *v
	}
	return out, nil
}

// checkBuildPath applies the T8 rules to a build input: a hostile file must not build ~/.ssh into an
// image. It gives the resolved path, or "" after a finding.
func (mc mountContext) checkBuildPath(p, what string, dir bool, find func(Severity, string, string)) (string, error) {
	q := strconv.Quote(p)
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		find(Failure, "build", fmt.Sprintf("%s %s does not exist", what, q))
		return "", nil
	}
	fi, err := os.Stat(resolved)
	if err != nil || fi.IsDir() != dir {
		find(Failure, "build", fmt.Sprintf("%s %s has the wrong type", what, q))
		return "", nil
	}
	if err := mc.checkHostPath(what, q, resolved, "build", find); err != nil {
		return "", err
	}
	if strings.ContainsFunc(resolved, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", Errorf("%s %s contains control characters", what, q)
	}
	return resolved, nil
}

// DefaultImage is the image name of a service with build and without image.
func DefaultImage(project, service string) string {
	return strings.ToLower(project + "-" + service)
}
