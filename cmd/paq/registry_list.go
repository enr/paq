package main

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var registryListCmd = &cobra.Command{
	Use:     "list [query]",
	Aliases: []string{"ls"},
	Short:   "List tool definitions in the registry",
	Long:    "List the tool specs available in the registry, optionally filtered by a query matched against the name, the executables it installs and the description.",
	Example: `  paq registry list
  paq registry list jdk   # filter by name, executable or description`,
	Args:              cobra.MaximumNArgs(1),
	ValidArgsFunction: completeRegistrySpecs,
	RunE:              runRegistryList,
}

func runRegistryList(cmd *cobra.Command, args []string) error {
	var query string
	if len(args) == 1 {
		query = args[0]
	}
	return listDefinitions(query)
}

// describedBy reports whether every word of query starts a word of the spec's
// description. Whole-substring matching would be too loose there: "rg" is
// inside "large" and "merge".
func describedBy(spec config.Spec, query string) bool {
	words := strings.FieldsFunc(strings.ToLower(spec.Description), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, q := range strings.Fields(query) {
		if !slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, q) }) {
			return false
		}
	}
	return true
}

// listDefinitions prints the registry definitions, filtered by query, if not
// empty: a substring of the name, an executable or words of the description. Shared by "registry list" and "search".
func listDefinitions(query string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	q := strings.ToLower(query)

	rows := make([]ui.RegistryEntry, 0, len(cfg.Specs))
	for name, spec := range cfg.Specs {
		if q != "" && !strings.Contains(strings.ToLower(name), q) && !installsExecutable(spec, q) && !describedBy(spec, q) {
			continue
		}
		rows = append(rows, ui.RegistryEntry{
			Name:    name,
			Backend: spec.Backend,
			Repo:    spec.Repo,
			Source:  spec.Origin,

			Description: spec.Description,
			Homepage:    spec.Homepage,
		})
	}

	if len(rows) == 0 && !ui.Global.JSON {
		if query != "" {
			fmt.Printf("No tool definitions matching %q in the registry.\n", query)
		} else {
			fmt.Println("No tool definitions in the registry.")
		}
		return nil
	}

	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Name < rows[j].Name
	})

	return ui.PrintAvailableTable(rows)
}
