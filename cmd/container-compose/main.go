// Command container-compose runs Compose development stacks on Apple's container runtime.
//
// The same binary works standalone (container-compose <command>) and as the `container` CLI plugin
// "compose" (container compose <command>); see APPLE_CONTAINER.md §1.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"container-compose/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root := cli.NewRoot(os.Args[0], os.Stdout, os.Stderr)
	root.SetArgs(os.Args[1:])
	if err := root.ExecuteContext(ctx); err != nil {
		// Quote the message so values from untrusted input can't inject terminal escapes.
		msg := strconv.Quote(err.Error())
		fmt.Fprintf(os.Stderr, "Error: %s\n", msg[1:len(msg)-1])
		if errors.Is(err, cli.ErrNotImplemented) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
