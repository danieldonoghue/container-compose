package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary also acts as a stand-in for `container` when this variable is set. Then the
// adapter tests need no runtime.
const helperEnv = "CC_RUNTIME_TEST_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(helper(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func helper(mode string, args []string) int {
	switch mode {
	case "echo":
		// Show argv and stdin, so the test can examine them.
		in, _ := io.ReadAll(os.Stdin)
		fmt.Printf("%q stdin=%q", args, in)
		return 0
	case "create":
		fmt.Println(args[len(args)-1])
		return 0
	case "notfound":
		fmt.Fprintln(os.Stderr, `Error: notFound: "container with ID x not found"`)
		return 1
	case "flood":
		chunk := strings.Repeat("x", 1<<20)
		for range 20 {
			fmt.Print(chunk)
		}
		return 0
	case "list":
		b, _ := os.ReadFile("testdata/list-1.7.1.json")
		os.Stdout.Write(b)
		return 0
	case "attached":
		fmt.Println("line from the process")
		fmt.Fprintln(os.Stderr, "error line")
		return 7
	case "keychain-found":
		fmt.Println("value = with spaces")
		return 0
	case "keychain-missing":
		fmt.Fprintln(os.Stderr, "security: The specified item could not be found in the keychain.")
		return 44
	case "version":
		fmt.Println("container CLI version 1.8.0 (build: release, commit: 0000000)")
		return 0
	case "sleep":
		time.Sleep(time.Minute)
		return 0
	}
	return 3
}

func helperRuntime(t *testing.T, mode string) *Apple {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(helperEnv, mode)
	a, err := NewApple(exe)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestNewAppleNeedsAbsolutePath(t *testing.T) {
	for _, bin := range []string{"container", "./container", "bin/../container", "/usr/local/bin/../bin/container"} {
		if _, err := NewApple(bin); err == nil {
			t.Errorf("NewApple(%q) accepted", bin)
		}
	}
	a, err := NewApple("")
	if err != nil || a.bin != DefaultBin {
		t.Errorf("default binary: %v %v", a, err)
	}
}

func TestAppleRunUsesArgvAndNullStdin(t *testing.T) {
	a := helperRuntime(t, "echo")
	out, err := a.run(context.Background(), []string{"start", "a; rm -rf /"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `["start" "a; rm -rf /"] stdin=""`; string(out) != want {
		t.Errorf("got %s, want %s", out, want)
	}
}

func TestAppleCreateReturnsID(t *testing.T) {
	a := helperRuntime(t, "create")
	_, err := a.Create(context.Background(), ContainerSpec{Name: "p-s-1", Image: "alpine", Command: []string{"other"}})
	if err == nil {
		t.Error("accepted an ID that is not the requested name")
	}
	id, err := a.Create(context.Background(), ContainerSpec{Name: "p-s-1", Image: "alpine", Command: []string{"p-s-1"}})
	if err != nil || id != "p-s-1" {
		t.Errorf("got %q, %v", id, err)
	}
}

func TestAppleNotFound(t *testing.T) {
	a := helperRuntime(t, "notfound")
	err := a.Stop(context.Background(), "p-s-1", time.Second)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	var re *RunError
	if !errors.As(err, &re) || re.ExitCode != 1 || !strings.HasPrefix(err.Error(), "container stop: notFound") {
		t.Errorf("unexpected error %#v", err)
	}
}

func TestAppleLimitsOutput(t *testing.T) {
	a := helperRuntime(t, "flood")
	if _, err := a.ListContainers(context.Background(), true); err == nil {
		t.Error("accepted output larger than the limit")
	}
}

func TestAppleList(t *testing.T) {
	a := helperRuntime(t, "list")
	cs, err := a.ListContainers(context.Background(), true)
	if err != nil || len(cs) != 2 {
		t.Fatalf("got %d, %v", len(cs), err)
	}
}

func TestAppleCancel(t *testing.T) {
	a := helperRuntime(t, "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := a.Start(ctx, "p-s-1")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want DeadlineExceeded", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancel did not stop the child process")
	}
}

func TestAppleRunAttached(t *testing.T) {
	a := helperRuntime(t, "attached")
	var out strings.Builder
	code, err := a.RunAttached(context.Background(), "p-s-1", &out)
	if err != nil || code != 7 {
		t.Fatalf("got %d, %v", code, err)
	}
	if !strings.Contains(out.String(), "line from the process") || !strings.Contains(out.String(), "error line") {
		t.Errorf("output %q", out.String())
	}
	a = helperRuntime(t, "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := a.RunAttached(ctx, "p-s-1", &out); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want DeadlineExceeded", err)
	}
}

func TestVersion(t *testing.T) {
	a := helperRuntime(t, "version")
	v, err := a.Version(context.Background())
	if err != nil || v != "1.8.0" {
		t.Fatalf("got %q, %v", v, err)
	}
	if VersionWarning(v) == "" || VersionWarning("1.7.1") != "" || VersionWarning("1.7.4") != "" {
		t.Error("wrong warnings")
	}
}
