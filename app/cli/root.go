// Package cli holds the cobra commands and wires the application together: it is the only package
// that knows every concrete type.
package cli

import (
	"context"

	"github.com/spf13/cobra"
)

// Execute runs the command line and returns the process exit code.
func Execute() int {
	if err := newRootCommand().ExecuteContext(context.Background()); err != nil {
		return 1
	}
	return 0
}

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:          "td-alerts",
		Short:        "Alert engine for traders on Twelve Data",
		SilenceUsage: true,
	}
	root.AddCommand(newServeCommand())
	return root
}
