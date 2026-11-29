// Command container-compose runs Compose development stacks on Apple's container runtime.
// The same binary is also the `container` CLI plugin "compose" (APPLE_CONTAINER.md §1).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/danieldonoghue/container-compose/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cli.UsageName(os.Args[0]) != "container-compose" {
		warnPluginPermissions(os.Args[0])
	}

	root := cli.NewRoot(os.Args[0], os.Stdout, os.Stderr)
	root.SetArgs(os.Args[1:])
	if err := root.ExecuteContext(ctx); err != nil {
		if !cli.IsCommandExit(err) {
			fmt.Fprintf(os.Stderr, "Error: %s\n", cli.Escape(err.Error()))
		}
		os.Exit(cli.ExitCode(err))
	}
}

// A plugin file that others can write to lets them run code as each user of `container`, also with
// sudo (SECURITY.md §6).
func warnPluginPermissions(argv0 string) {
	bin := filepath.Clean(argv0)
	for _, p := range []string{bin, filepath.Dir(bin), filepath.Dir(filepath.Dir(bin))} {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if fi.Mode().Perm()&0o022 != 0 {
			fmt.Fprintf(os.Stderr, "Warning: group or others can write to %s (mode %v). See SECURITY.md §6.\n",
				strconv.Quote(p), fi.Mode().Perm())
		}
	}
}
