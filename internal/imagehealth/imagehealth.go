// Package imagehealth reads the HEALTHCHECK of an image. `container image inspect` drops it, but the
// OCI tar of `container image save` keeps it (APPLE_CONTAINER.md §7). The tar is untrusted input.
package imagehealth

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danieldonoghue/container-compose/internal/project"
	"github.com/danieldonoghue/container-compose/internal/runtime"
)

const (
	maxBlob    = 4 << 20  // index, manifest and config blobs; layers are larger and are skipped
	maxKept    = 32 << 20 // all kept blobs together
	maxEntries = 100000
	maxDepth   = 4 // nested indexes
)

// Config is the Healthcheck of a Docker image config. The durations are in nanoseconds; 0 means the
// default.
type Config struct {
	Test          []string `json:"Test"`
	Interval      int64    `json:"Interval"`
	Timeout       int64    `json:"Timeout"`
	StartPeriod   int64    `json:"StartPeriod"`
	StartInterval int64    `json:"StartInterval"`
	Retries       int      `json:"Retries"`
}

var reBlob = regexp.MustCompile(`^blobs/sha256/([0-9a-f]{64})$`)

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

type index struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
	Config    *descriptor  `json:"config"` // set for a manifest
}

// Parse reads an OCI image tar and gives the Healthcheck of the linux/arm64 image, or nil.
func Parse(r io.Reader) (*Config, error) { return ParseFor(r, "") }

// ParseFor is Parse for a platform: "linux/amd64", or "" (and the other values) for linux/arm64.
func ParseFor(r io.Reader, platform string) (*Config, error) {
	arch := "arm64"
	if platform == "linux/amd64" {
		arch = "amd64"
	}
	blobs := map[string][]byte{}
	var top []byte
	kept := 0
	tr := tar.NewReader(r)
	for n := 0; ; n++ {
		if n > maxEntries {
			return nil, errors.New("image tar: too many entries")
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("image tar: %w", err)
		}
		if h.Typeflag != tar.TypeReg || h.Size > maxBlob {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		m := reBlob.FindStringSubmatch(name)
		if name != "index.json" && m == nil {
			continue
		}
		if kept += int(h.Size); kept > maxKept {
			return nil, errors.New("image tar: the index and config blobs are too large")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBlob+1))
		if err != nil {
			return nil, fmt.Errorf("image tar: %w", err)
		}
		if name == "index.json" {
			top = data
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != m[1] {
			return nil, fmt.Errorf("image tar: blob %s does not agree with its digest", m[1])
		}
		blobs["sha256:"+m[1]] = data
	}
	if top == nil {
		return nil, errors.New("image tar: no index.json")
	}
	cfg, err := resolve(top, blobs, arch, 0)
	if err != nil {
		return nil, fmt.Errorf("image tar: %w", err)
	}
	var config struct {
		Config struct {
			Healthcheck *Config `json:"Healthcheck"`
		} `json:"config"`
	}
	if err := json.Unmarshal(cfg, &config); err != nil {
		return nil, fmt.Errorf("image config: %w", err)
	}
	return config.Config.Healthcheck, nil
}

// resolve goes from an index (or a manifest) to the config blob of linux/<arch>.
func resolve(data []byte, blobs map[string][]byte, arch string, depth int) ([]byte, error) {
	if depth > maxDepth {
		return nil, errors.New("indexes are nested too deep")
	}
	var idx index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	if idx.Config != nil {
		return blob(blobs, idx.Config.Digest)
	}
	var match []descriptor
	for _, d := range idx.Manifests {
		p := d.Platform
		if p == nil || (p.OS == "linux" && p.Architecture == arch) {
			match = append(match, d)
		}
	}
	// A saved index has one entry without a platform. An image index has one entry for each platform.
	if len(match) == 0 {
		return nil, errors.New("no image for linux/" + arch)
	}
	next, err := blob(blobs, match[0].Digest)
	if err != nil {
		return nil, err
	}
	return resolve(next, blobs, arch, depth+1)
}

func blob(blobs map[string][]byte, digest string) ([]byte, error) {
	b, ok := blobs[digest]
	if !ok {
		return nil, fmt.Errorf("blob %s is not in the tar", strconv.Quote(digest))
	}
	return b, nil
}

// Store keeps the cache and the temporary tar. *state.Dir has these methods.
type Store interface {
	ReadFile(name string) ([]byte, error)
	WriteFile(name string, data []byte, perm fs.FileMode) error
	TempFile() (path string, open func() (io.ReadCloser, error), remove func(), err error)
}

// Lookup gives the check of the image, or nil if it has none. It pulls the image if it is not
// local; `container create` would pull it anyway. The result is in a cache for each image digest, so
// each image is saved one time only.
func Lookup(ctx context.Context, rt runtime.Runtime, store Store, image, platform string) (*project.HealthCheck, error) {
	digest, err := rt.ImageDigest(ctx, image)
	if errors.Is(err, runtime.ErrNotFound) {
		if err := rt.ImagePull(ctx, image, platform); err != nil {
			return nil, err
		}
		digest, err = rt.ImageDigest(ctx, image)
	}
	if err != nil {
		return nil, err
	}
	// One digest can name an image for more than one platform, so the name has the platform. The arm64
	// name has no suffix, as in the versions before.
	cacheName := "imagehc-" + strings.TrimPrefix(digest, "sha256:") + platformSuffix(platform)
	var cached struct {
		Health *Config `json:"health"`
	}
	if b, err := store.ReadFile(cacheName); err == nil && json.Unmarshal(b, &cached) == nil {
		return convert(image, cached.Health)
	}

	path, open, remove, err := store.TempFile()
	if err != nil {
		return nil, err
	}
	defer remove()
	if err := rt.ImageSave(ctx, image, path, platform); err != nil {
		return nil, err
	}
	f, err := open()
	if err != nil {
		return nil, err
	}
	hc, err := ParseFor(f, platform)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("image %s: %w", strconv.Quote(image), err)
	}
	cached.Health = hc
	b, _ := json.Marshal(cached)
	if err := store.WriteFile(cacheName, b, 0o600); err != nil {
		return nil, err
	}
	return convert(image, hc)
}

// Pruner removes cache files. *state.Dir has this method.
type Pruner interface {
	RemoveImageChecks(keep map[string]bool) error
}

// Prune removes the cache files of images that are not local any more. The runtime has no event or
// hook for a deleted image, so up calls this at its end.
func Prune(ctx context.Context, rt runtime.Runtime, p Pruner) error {
	digests, err := rt.ImageDigests(ctx)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, d := range digests {
		keep[strings.TrimPrefix(d, "sha256:")] = true
		keep[strings.TrimPrefix(d, "sha256:")+platformSuffix("linux/amd64")] = true
	}
	return p.RemoveImageChecks(keep)
}

func convert(image string, c *Config) (*project.HealthCheck, error) {
	if c == nil {
		return nil, nil
	}
	hc, err := project.HealthFromImage(c.Test, time.Duration(c.Interval), time.Duration(c.Timeout),
		time.Duration(c.StartPeriod), time.Duration(c.StartInterval), c.Retries)
	if err != nil {
		return nil, fmt.Errorf("image %s: %w", strconv.Quote(image), err)
	}
	return hc, nil
}

func platformSuffix(platform string) string {
	if platform == "linux/amd64" {
		return "-amd64"
	}
	return ""
}
