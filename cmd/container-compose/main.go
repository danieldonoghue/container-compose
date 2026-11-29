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

// A plugin file that others can write to, or that a user other than root owns, lets that user run code
// as each user of `container`, also with sudo (SECURITY.md §6).
func warnPluginPermissions(argv0 string) {
	for _, w := range pluginWarnings(argv0) {
		fmt.Fprintln(os.Stderr, "Warning: "+w+" See SECURITY.md §6.")
	}
}

func pluginWarnings(argv0 string) []string {
	var out []string
	// Each directory above the binary counts: the owner of a parent can rename and replace its children.
	// Each symlink on the way counts too, one step at a time: its target can be a directory of a user,
	// also in the middle of a chain of links.
	starts := []string{filepath.Clean(argv0)}
	var paths []string
	seen := map[string]bool{}
	for i := 0; i < len(starts) && i < 64; i++ {
		for p := starts[i]; !seen[p]; p = filepath.Dir(p) {
			seen[p] = true
			paths = append(paths, p)
			if target, err := os.Readlink(p); err == nil {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(p), target)
				}
				starts = append(starts, filepath.Clean(target))
			}
		}
	}
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if fi.Mode().Perm()&0o022 != 0 {
			out = append(out, fmt.Sprintf("group or others can write to %s (mode %v).", strconv.Quote(p), fi.Mode().Perm()))
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 {
			out = append(out, fmt.Sprintf("root does not own %s (uid %d).", strconv.Quote(p), st.Uid))
		}
	}
	return out
}
