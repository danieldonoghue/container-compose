// Package cli defines the command-line interface. It only turns flags into option structs and calls
// the orchestrator; it holds no business logic.
package cli

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"

	"github.com/spf13/cobra"

	"container-compose/internal/version"
)

// ErrNotImplemented is returned by commands that are registered but not built yet (see ROADMAP.md).
var ErrNotImplemented = errors.New("not implemented yet (see ROADMAP.md)")

// PluginName is the name under which the binary is registered as a `container` CLI plugin. The
// runtime execs <plugins>/compose/bin/compose with argv[0] set to that absolute path.
const PluginName = "compose"

// GlobalOptions are the flags shared by every command.
type GlobalOptions struct {
	Files            []string
	ProjectName      string
	ProjectDirectory string
	EnvFiles         []string
	Profiles         []string
	Debug            bool
	ContainerBin     string
}

// UsageName returns how the user called us, for help text: "container compose" when started as the
// plugin, otherwise the binary's base name.
func UsageName(argv0 string) string {
	if filepath.Base(argv0) == PluginName {
		return "container " + PluginName
	}
	return "container-compose"
}

// NewRoot builds the command tree.
func NewRoot(argv0 string, stdout, stderr io.Writer) *cobra.Command {
	opts := &GlobalOptions{}
	root := &cobra.Command{
		Use:           UsageName(argv0),
		Short:         "Run multi-container development stacks from a Compose file on Apple's container runtime",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(stdout)
	root.SetErr(stderr)

	pf := root.PersistentFlags()
	pf.StringArrayVarP(&opts.Files, "file", "f", nil, "Compose file (repeatable)")
	pf.StringVarP(&opts.ProjectName, "project-name", "p", "", "Project name")
	pf.StringVar(&opts.ProjectDirectory, "project-directory", "", "Project directory (default: directory of the first Compose file)")
	pf.StringArrayVar(&opts.EnvFiles, "env-file", nil, "Environment file (repeatable)")
	pf.StringArrayVar(&opts.Profiles, "profile", nil, "Profile to enable (repeatable)")
	pf.BoolVar(&opts.Debug, "debug", false, "Print debug output (secrets are redacted)")
	pf.StringVar(&opts.ContainerBin, "container-bin", "", "Absolute path of the container CLI (default /usr/local/bin/container)")

	for _, c := range []struct{ use, short string }{
		{"up [SERVICE...]", "Create and start the services"},
		{"down", "Stop and remove containers and networks (volumes with -v)"},
		{"start [SERVICE...]", "Start existing containers"},
		{"stop [SERVICE...]", "Stop running containers"},
		{"restart [SERVICE...]", "Restart containers"},
		{"ps [SERVICE...]", "List the project's containers"},
		{"logs [SERVICE...]", "Show container output"},
		{"exec SERVICE COMMAND [ARG...]", "Run a command in a running service container"},
		{"build [SERVICE...]", "Build service images"},
		{"pull [SERVICE...]", "Pull service images"},
		{"config", "Show the normalised project and unsupported settings"},
	} {
		root.AddCommand(&cobra.Command{
			Use:   c.use,
			Short: c.short,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return fmt.Errorf("%s: %w", cmd.Name(), ErrNotImplemented)
			},
		})
	}
	root.AddCommand(newVersionCmd())
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show version information",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			goVersion := "unknown"
			if bi, ok := debug.ReadBuildInfo(); ok {
				goVersion = bi.GoVersion
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "container-compose %s (commit %s, %s)\n",
				version.Version, version.Commit, goVersion)
			return err
		},
	}
}
