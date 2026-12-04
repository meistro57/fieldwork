package main

import (
	"fieldwork/config"
	"fieldwork/internal/version"

	"github.com/spf13/cobra"
)

func newRootCommand(cfg *config.Config) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:     "fieldwork",
		Short:   "FIELDWORK CLI",
		Long:    "FIELDWORK excavates and queries arXiv physics pre-prints.",
		Version: version.Version,
	}

	rootCmd.AddCommand(newDigCommand(cfg))
	rootCmd.AddCommand(newQueryCommand(cfg))
	rootCmd.AddCommand(newStatusCommand(cfg))
	rootCmd.AddCommand(newVerifyCommand(cfg))

	return rootCmd
}
