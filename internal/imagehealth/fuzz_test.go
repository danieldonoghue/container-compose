package imagehealth

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"testing"
)

func smallTar(entries []entry) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.data)), Typeflag: tar.TypeReg})
		tw.Write(e.data)
	}
	tw.Close()
	return buf.Bytes()
}

// healthTar is a minimal image tar: index.json -> manifest -> config with the given Healthcheck JSON.
func healthTar(health []byte) []byte {
	cfg := entry{data: append(append([]byte(`{"config":{"Healthcheck":`), health...), '}', '}')}
	cfg.name = "blobs/sha256/" + digestOf(cfg.data)
	man, manD := blobEntry(map[string]any{"config": map[string]any{"digest": "sha256:" + digestOf(cfg.data)}})
	top, _ := json.Marshal(map[string]any{"manifests": []any{map[string]any{"digest": manD, "platform": map[string]any{"os": "linux", "architecture": "arm64"}}}})
	return smallTar([]entry{cfg, man, {"index.json", top}})
}

// FuzzParse checks that a hostile image tar cannot crash the tool or use much memory.
func FuzzParse(f *testing.F) {
	f.Add(healthTar([]byte(`{"Test":["CMD","true"],"Interval":1000000000}`)))
	f.Add(smallTar([]entry{{"index.json", []byte(`{"manifests":[{"digest":"sha256:00"}]}`)}}))
	f.Add([]byte("not a tar"))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := Parse(bytes.NewReader(data))
		if err == nil {
			convert("img", c)
		}
	})
}

// FuzzHealthConfig puts each input into a valid tar, so the fuzzer reaches the conversion of the check.
func FuzzHealthConfig(f *testing.F) {
	for _, s := range []string{`{"Test":["CMD","true"]}`, `{"Test":["CMD-SHELL","x"],"Retries":-1}`, `{"Test":["NONE"]}`, `{"Test":[],"Interval":-5}`, `null`, `{"Test":["CMD"],"Timeout":9223372036854775807}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, health []byte) {
		c, err := Parse(bytes.NewReader(healthTar(health)))
		if err != nil || c == nil {
			return
		}
		hc, err := convert("img", c)
		if err != nil || hc == nil {
			return
		}
		if hc.Retries < 0 || hc.Interval < 0 || hc.Timeout < 0 || hc.StartPeriod < 0 {
			t.Errorf("negative values accepted: %+v", hc)
		}
	})
}
