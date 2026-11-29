package runtime

import (
	"slices"
	"testing"
)

func TestRedact(t *testing.T) {
	in := []string{"build", "--build-arg=VERSION=1.2", "--build-arg=API_TOKEN=abc", "--label", "dev.container-compose.config-hash=ff",
		"sh", "-c", "echo hi", "DB_PASSWORD=hunter2", "--password", "p4ss", "--token=xyz", "--env-file=/s/env-1", "plain=value"}
	want := []string{"build", "--build-arg=VERSION=***", "--build-arg=API_TOKEN=***", "--label", "dev.container-compose.config-hash=ff",
		"sh", "-c", "echo hi", "DB_PASSWORD=***", "--password", "***", "--token=***", "--env-file=/s/env-1", "plain=value"}
	if got := Redact(in); !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if in[2] != "--build-arg=API_TOKEN=abc" {
		t.Error("Redact changed its input")
	}
}
