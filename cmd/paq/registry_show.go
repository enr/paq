package main

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var registryShowCmd = &cobra.Command{
	Use:               "show <name>",
	Short:             "Show details of a single tool spec in the registry",
	Long:              "Show the full spec for a tool in the registry, regardless of whether it is in the user manifest.",
	Example:           `  paq registry show ripgrep`,
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeRegistrySpecs,
	RunE:              runRegistryShow,
}

func runRegistryShow(cmd *cobra.Command, args []string) error {
	name := args[0]

	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	spec, ok := cfg.Specs[name]
	if !ok {
		return hintError{msg: fmt.Sprintf("spec %q not found in registry", name), hint: specNotFoundHint(cfg.Specs, name)}
	}

	return ui.PrintSpecDetail(name, spec)
}

// specNotFoundHint suggests the definitions the user may have meant by name,
// or how to browse the registry when nothing is close.
func specNotFoundHint(specs map[string]config.Spec, name string) string {
	if s := similarSpecs(specs, name); len(s) > 0 {
		return fmt.Sprintf("did you mean: %s?", strings.Join(s, ", "))
	}
	return "search the registry with `paq search <name>`, or see your manifest's apps with `paq config show`"
}

// similarSpecs returns the definition names that contain the query as a
// substring, or whose recipe installs an executable named query (so "rg"
// finds "ripgrep"). When there are none, it returns those the query is a likely
// typo of.
func similarSpecs(specs map[string]config.Spec, query string) []string {
	q := strings.ToLower(query)
	var out []string
	for name, spec := range specs {
		if strings.Contains(strings.ToLower(name), q) || installsExecutable(spec, q) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		out = typoSpecs(specs, q)
	}
	sort.Strings(out)
	return out
}

// typoSpecs returns the definition names closest to query, if within two edits
// (one for a short query, which is close to too many names).
func typoSpecs(specs map[string]config.Spec, query string) []string {
	best := 2
	if len(query) < 5 {
		best = 1
	}
	if len(query) < 3 {
		return nil
	}
	var out []string
	for name := range specs {
		switch d := editDistance(query, strings.ToLower(name)); {
		case d < best:
			best, out = d, []string{name}
		case d == best:
			out = append(out, name)
		}
	}
	return out
}

// editDistance is the Levenshtein distance between a and b, in bytes.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diag := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}
			diag, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diag+cost)
		}
	}
	return row[len(b)]
}

// installsExecutable reports whether spec extracts an executable whose name
// (without the {{ext}} suffix) is name.
func installsExecutable(spec config.Spec, name string) bool {
	files := []string{spec.Extract}
	for _, b := range spec.Binaries {
		files = append(files, b.From, b.To)
	}
	for _, f := range files {
		if f != "" && strings.ToLower(strings.TrimSuffix(path.Base(f), "{{ext}}")) == name {
			return true
		}
	}
	return false
}
