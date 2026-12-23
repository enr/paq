package main

import (
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var searchCmd = &cobra.Command{
	Use:               "search [query]",
	GroupID:           groupRegistry,
	Aliases:           []string{"s"},
	Short:             "Search the registry for tool definitions",
	Long:              "Search the registry for tool definitions by name, by the executable they install or by the words of their description; with no query, list them all. Shortcut for \"paq registry list [query]\".",
	Args:              cobra.MaximumNArgs(1),
	ValidArgsFunction: completeRegistrySpecs,
	RunE: func(cmd *cobra.Command, args []string) error {
		query := ""
		if len(args) == 1 {
			query = args[0]
		}
		found, err := listDefinitions(query)
		if err == nil && found > 0 && !ui.Global.JSON {
			ui.Hint("install a tool with `paq install <name>`, or see its details with `paq info <name>`")
		}
		return err
	},
}

func init() {
	rootCmd.AddCommand(searchCmd)
}
