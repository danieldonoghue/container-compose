package fake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/danieldonoghue/container-compose/internal/runtime"
)

func TestLifecycleAndNewIPAtRestart(t *testing.T) {
	ctx := context.Background()
	f := New()
	if err := f.CreateNetwork(ctx, runtime.NetworkSpec{Name: "p_default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Create(ctx, runtime.ContainerSpec{Name: "p-a-1", Image: "alpine", Networks: []string{"p_default"}}); err != nil {
		t.Fatal(err)
	}
	c, _ := f.Inspect(ctx, "p-a-1")
	if c.State != runtime.StateStopped || len(c.Networks) != 0 {
		t.Fatalf("a created container must be stopped, with no address: %+v", c)
	}
	_ = f.Start(ctx, "p-a-1")
	first, _ := f.Inspect(ctx, "p-a-1")
	_ = f.Stop(ctx, "p-a-1", time.Second)
	_ = f.Start(ctx, "p-a-1")
	second, _ := f.Inspect(ctx, "p-a-1")
	if first.Networks[0].IPv4 == second.Networks[0].IPv4 {
		t.Errorf("the address did not change at the restart: %v", first.Networks[0].IPv4)
	}
	if err := f.Delete(ctx, "p-a-1", false); err == nil {
		t.Error("deleted a running container without force")
	}
	if err := f.Stop(ctx, "p-a-1", 0); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteNetwork(ctx, "p_default"); err == nil {
		t.Error("deleted a network that a stopped container refers to")
	}
	if err := f.Delete(ctx, "p-a-1", false); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteNetwork(ctx, "p_default"); err != nil {
		t.Fatal(err)
	}
}

func TestErrors(t *testing.T) {
	ctx := context.Background()
	f := New()
	if err := f.Start(ctx, "nothere"); !errors.Is(err, runtime.ErrNotFound) {
		t.Errorf("got %v", err)
	}
	if _, err := f.Create(ctx, runtime.ContainerSpec{Name: "p-a-1", Image: "alpine", Networks: []string{"nonet"}}); !errors.Is(err, runtime.ErrNotFound) {
		t.Errorf("got %v", err)
	}
	if _, err := f.Create(ctx, runtime.ContainerSpec{Name: "-x", Image: "alpine"}); err == nil {
		t.Error("accepted a name that the argv builder rejects")
	}
	boom := errors.New("boom")
	f.FailOn("start", "p-a-1", boom)
	_, _ = f.Create(ctx, runtime.ContainerSpec{Name: "p-a-1", Image: "alpine"})
	if err := f.Start(ctx, "p-a-1"); !errors.Is(err, boom) {
		t.Errorf("got %v", err)
	}
	if err := f.Start(ctx, "p-a-1"); err != nil {
		t.Errorf("the failure must occur one time only: %v", err)
	}
}
