package imagehealth

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/runtime/fake"
	"github.com/danieldonoghue/container-compose/internal/state"
)

type entry struct {
	name string
	data []byte
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func blobEntry(v any) (entry, string) {
	b, _ := json.Marshal(v)
	d := digestOf(b)
	return entry{"blobs/sha256/" + d, b}, "sha256:" + d
}

func makeTar(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(e.data)
	}
	tw.Close()
	return buf.Bytes()
}

// imageTar has the layout of `container image save`: index.json (last) -> index -> manifest for each
// platform (and an attestation manifest) -> config.
func imageTar(t *testing.T, health any) []byte {
	t.Helper()
	layer := entry{"blobs/sha256/" + digestOf(bytes.Repeat([]byte("x"), maxBlob+1)), bytes.Repeat([]byte("x"), maxBlob+1)}
	cfg := map[string]any{"config": map[string]any{"Cmd": []string{"sh"}}}
	if health != nil {
		cfg["config"].(map[string]any)["Healthcheck"] = health
	}
	cfgE, cfgD := blobEntry(cfg)
	amdCfgE, amdCfgD := blobEntry(map[string]any{"config": map[string]any{"Healthcheck": map[string]any{"Test": []string{"CMD", "wrong-platform"}}}})
	manE, manD := blobEntry(map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": map[string]any{"digest": cfgD}})
	amdManE, amdManD := blobEntry(map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": map[string]any{"digest": amdCfgD}})
	idxE, idxD := blobEntry(map[string]any{"manifests": []any{
		map[string]any{"digest": amdManD, "platform": map[string]any{"os": "linux", "architecture": "amd64"}},
		map[string]any{"digest": "sha256:" + strings.Repeat("0", 64), "platform": map[string]any{"os": "unknown", "architecture": "unknown"}},
		map[string]any{"digest": manD, "platform": map[string]any{"os": "linux", "architecture": "arm64"}},
	}})
	top, _ := json.Marshal(map[string]any{"manifests": []any{map[string]any{"digest": idxD}}})
	return makeTar(t, []entry{{"oci-layout", []byte(`{}`)}, layer, cfgE, amdCfgE, manE, amdManE, idxE, {"index.json", top}})
}

func TestParse(t *testing.T) {
	hc := map[string]any{"Test": []string{"CMD-SHELL", "test -f /tmp/ready"}, "Interval": 3000000000, "Retries": 4}
	got, err := Parse(bytes.NewReader(imageTar(t, hc)))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !slices.Equal(got.Test, []string{"CMD-SHELL", "test -f /tmp/ready"}) || got.Interval != 3e9 || got.Retries != 4 {
		t.Errorf("got %+v", got)
	}
	got, err = Parse(bytes.NewReader(imageTar(t, nil)))
	if err != nil || got != nil {
		t.Errorf("image without a check: %+v, %v", got, err)
	}
}

func TestParseRejects(t *testing.T) {
	good, _ := blobEntry(map[string]any{"config": map[string]any{}})
	bad := entry{good.name, []byte(`{"config":{"Healthcheck":{"Test":["CMD","evil"]}}}`)} // name does not agree
	top := func(d string) entry {
		b, _ := json.Marshal(map[string]any{"config": map[string]any{"digest": d}})
		return entry{"index.json", b}
	}
	loop, loopD := blobEntry(map[string]any{"manifests": []any{}})
	cases := map[string][]byte{
		"no index":        makeTar(t, []entry{good}),
		"digest mismatch": makeTar(t, []entry{bad, top("sha256:" + strings.TrimPrefix(bad.name, "blobs/sha256/"))}),
		"missing blob":    makeTar(t, []entry{top("sha256:" + strings.Repeat("1", 64))}),
		"no arm64":        makeTar(t, []entry{loop, {"index.json", []byte(`{"manifests":[{"digest":"` + loopD + `","platform":{"os":"linux","architecture":"amd64"}}]}`)}}),
		"not a tar":       []byte("not a tar"),
	}
	for name, data := range cases {
		if hc, err := Parse(bytes.NewReader(data)); err == nil {
			t.Errorf("%s: accepted, %+v", name, hc)
		}
	}
}

// Indexes nested deeper than the limit stop with an error, so a hostile tar cannot loop.
func TestParseDepthLimit(t *testing.T) {
	inner, innerD := blobEntry(map[string]any{"manifests": []any{}})
	entries := []entry{inner}
	d := innerD
	for range maxDepth + 2 {
		e, ed := blobEntry(map[string]any{"manifests": []any{map[string]any{"digest": d}}})
		entries = append(entries, e)
		d = ed
	}
	top, _ := json.Marshal(map[string]any{"manifests": []any{map[string]any{"digest": d}}})
	entries = append(entries, entry{"index.json", top})
	if _, err := Parse(bytes.NewReader(makeTar(t, entries))); err == nil || !strings.Contains(err.Error(), "too deep") {
		t.Errorf("got %v", err)
	}
}

func TestLookupPullsAndCaches(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	digest := "sha256:" + strings.Repeat("a", 64)
	rt.SetImage("db:1", digest, imageTar(t, map[string]any{"Test": []string{"CMD", "pg_isready"}, "Interval": int64(2 * time.Second)}), true)
	r, err := state.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.Project("/src/x", "x")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	hc, err := Lookup(ctx, rt, d, "db:1", "")
	if err != nil {
		t.Fatal(err)
	}
	if hc == nil || !slices.Equal(hc.Test, []string{"pg_isready"}) || hc.Interval != 2*time.Second {
		t.Errorf("got %+v", hc)
	}
	if !slices.Contains(rt.Calls(), "image pull db:1") {
		t.Error("the image was not pulled")
	}
	before := len(rt.Calls())
	if _, err := Lookup(ctx, rt, d, "db:1", ""); err != nil {
		t.Fatal(err)
	}
	for _, c := range rt.Calls()[before:] {
		if strings.HasPrefix(c, "image save") {
			t.Error("the image was saved again; the cache was not used")
		}
	}
	// The temporary tar is gone; the cache file stays.
	entries, _ := filepath.Glob(filepath.Join(r.Path(), "projects", "*", "image-*"))
	if len(entries) != 0 {
		t.Errorf("temporary files stay: %v", entries)
	}
	if c, _ := filepath.Glob(filepath.Join(r.Path(), "projects", "*", "imagehc-"+strings.Repeat("a", 64))); len(c) != 1 {
		t.Error("no cache file")
	}
}

func TestLookupRejectsBadImageCheck(t *testing.T) {
	rt := fake.New()
	rt.SetImage("evil:1", "sha256:"+strings.Repeat("b", 64), imageTar(t, map[string]any{"Test": []string{"CMD", "--privileged"}}), false)
	r, _ := state.Open(filepath.Join(t.TempDir(), "state"))
	defer r.Close()
	d, _ := r.Project("/src/x", "x")
	defer d.Close()
	if _, err := Lookup(context.Background(), rt, d, "evil:1", ""); err == nil {
		t.Error("accepted a check that starts with '-'")
	}
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	a, b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	rt.SetImage("a:1", a, imageTar(t, nil), false)
	rt.SetImage("b:1", b, imageTar(t, nil), false)
	r, _ := state.Open(filepath.Join(t.TempDir(), "state"))
	defer r.Close()
	d, _ := r.Project("/src/x", "x")
	defer d.Close()
	for _, img := range []string{"a:1", "b:1"} {
		if _, err := Lookup(ctx, rt, d, img, ""); err != nil {
			t.Fatal(err)
		}
	}
	rt.DeleteImage("b:1")
	if err := Prune(ctx, rt, d); err != nil {
		t.Fatal(err)
	}
	glob := func(h string) int {
		m, _ := filepath.Glob(filepath.Join(r.Path(), "projects", "*", "imagehc-"+strings.Repeat(h, 64)))
		return len(m)
	}
	if glob("a") != 1 || glob("b") != 0 {
		t.Errorf("after prune: a %d, b %d; want 1, 0", glob("a"), glob("b"))
	}
}

// One digest can name the image of two platforms, so the cache name has the platform; Prune keeps both.
func TestCachePerPlatform(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	a := "sha256:" + strings.Repeat("a", 64)
	rt.SetImage("a:1", a, imageTar(t, nil), false)
	r, _ := state.Open(filepath.Join(t.TempDir(), "state"))
	defer r.Close()
	d, _ := r.Project("/src/x", "x")
	defer d.Close()
	for _, p := range []string{"", "linux/amd64"} {
		if _, err := Lookup(ctx, rt, d, "a:1", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := Prune(ctx, rt, d); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"imagehc-" + strings.Repeat("a", 64), "imagehc-" + strings.Repeat("a", 64) + "-amd64"} {
		if m, _ := filepath.Glob(filepath.Join(r.Path(), "projects", "*", name)); len(m) != 1 {
			t.Errorf("%s: %v", name, m)
		}
	}
	saves := 0
	for _, c := range rt.Calls() {
		if strings.HasPrefix(c, "image save") {
			saves++
		}
	}
	if saves != 2 {
		t.Errorf("image save %d times, want 2 (one for each platform)", saves)
	}
}

// ParseFor takes the image of the asked platform from an index with several platforms.
func TestParseForAmd64(t *testing.T) {
	got, err := ParseFor(bytes.NewReader(imageTar(t, &Config{Test: []string{"CMD", "true"}})), "linux/amd64")
	if err != nil || got == nil || !slices.Equal(got.Test, []string{"CMD", "wrong-platform"}) {
		t.Errorf("amd64: %+v %v", got, err)
	}
	got, err = ParseFor(bytes.NewReader(imageTar(t, &Config{Test: []string{"CMD", "true"}})), "")
	if err != nil || got == nil || !slices.Equal(got.Test, []string{"CMD", "true"}) {
		t.Errorf("arm64: %+v %v", got, err)
	}
}

// Review: Lookup saves (and pulls) the image of the asked platform.
func TestLookupPassesPlatform(t *testing.T) {
	ctx := context.Background()
	rt := fake.New()
	rt.SetImage("x:1", "sha256:"+strings.Repeat("e", 64), imageTar(t, nil), true)
	r, _ := state.Open(filepath.Join(t.TempDir(), "state"))
	defer r.Close()
	d, _ := r.Project("/src/x", "x")
	defer d.Close()
	if _, err := Lookup(ctx, rt, d, "x:1", "linux/amd64"); err != nil {
		t.Fatal(err)
	}
	if rt.SavePlatform("x:1") != "linux/amd64" || rt.PullPlatform("x:1") != "linux/amd64" {
		t.Errorf("save %q, pull %q", rt.SavePlatform("x:1"), rt.PullPlatform("x:1"))
	}
}
