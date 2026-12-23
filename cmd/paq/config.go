package main

import (
	"github.com/spf13/cobra"
)

var configCmd = &cobra.Command{
	Use:     "config",
	GroupID: groupManifest,
	Short:   "Inspect paq's evaluated configuration",
	Long:    "Inspect the user configuration (~/.config/paq/config.toml) as paq evaluates it.",
	// With no subcommand, show the help; an unknown one is a usage error.
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Help()
	},
}

func init() {
	configCmd.AddCommand(configShowCmd)
	rootCmd.AddCommand(configCmd)
}
