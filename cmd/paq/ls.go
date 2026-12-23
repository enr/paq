package main

import (
	"fmt"
	"strings"

	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var lsCmd = &cobra.Command{
	Use:     "ls",
	GroupID: groupDaily,
	Aliases: []string{"list"},
	Short:   "List installed tools",
	Long: "List every tool paq has installed, with its version, kind and destination. " +
		"Reconciles the state record against the filesystem: a tool whose files are gone " +
		"is counted and flagged (per-entry in --json) rather than reported as installed.",
	Args: cobra.NoArgs,
	RunE: runLs,
}

func init() {
	rootCmd.AddCommand(lsCmd)
}

func runLs(cmd *cobra.Command, args []string) error {
	st, err := state.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}

	if len(st.Packages) == 0 && !ui.Global.JSON {
		fmt.Println("No tools installed.")
		if hint := localModeHint(); hint != "" {
			ui.Hint("%s", hint)
		}
		return nil
	}

	// Reconcile against the filesystem: a record whose files are gone would
	// otherwise be listed as installed, and nothing in paq would say otherwise.
	entries := make([]ui.LsEntry, len(st.Packages))
	var missing []string
	for i, rec := range st.Packages {
		entries[i] = ui.LsEntry{InstalledApp: rec, Missing: len(rec.MissingPaths()) > 0}
		if entries[i].Missing {
			missing = append(missing, rec.Name)
		}
	}

	if err := ui.PrintLsTable(entries); err != nil {
		return err
	}

	// The table keeps its shape; the drift is reported next to it. In --json
	// mode each entry already carries "missing", so the warning would be noise.
	if len(missing) > 0 && !ui.Global.JSON {
		ui.Warn("%d of %d tools are recorded but missing on disk: %s", len(missing), len(entries), strings.Join(missing, ", "))
		ui.Hint("run `paq doctor` for details, or reinstall them with `paq install <name>`")
	}
	return nil
}
