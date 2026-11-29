//go:build !windows

package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

func addServeServiceCommands(parent *cobra.Command) {
	parent.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Install a background HTTP API service",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return fmt.Errorf("background service installation is currently supported on Windows only; use your platform's service manager to run `gflow serve`")
		},
	})
}
