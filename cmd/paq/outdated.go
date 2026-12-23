package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/enr/paq/internal/version"
	"github.com/spf13/cobra"
)

var outdatedCmd = &cobra.Command{
	Use:     "outdated",
	GroupID: groupDaily,
	Short:   "List installed tools that have a newer upstream version",
	Long: "Check, for every installed app pinned to \"latest\", whether a newer upstream " +
		"version is available, without installing it. Apps pinned to a fixed version, not " +
		"installed, or whose backend cannot resolve \"latest\" are skipped (shown with --verbose). " +
		"A newer release held back by minimum_release_age is shown dimmed, with when it becomes " +
		"eligible; use --min-age to change the minimum age for this run.",
	Args: cobra.NoArgs,
	RunE: runOutdated,
}

var flagOutdatedMinAge string

func init() {
	outdatedCmd.Flags().StringVar(&flagOutdatedMinAge, "min-age", "", minAgeFlagUsage)
	rootCmd.AddCommand(outdatedCmd)
}

func runOutdated(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := applyMinAgeFlag(cfg, flagOutdatedMinAge); err != nil {
		return err
	}
	if len(cfg.Apps) == 0 {
		if !ui.Global.JSON {
			ui.Notice("No apps configured in manifest (%s).", manifestPath())
			return nil
		}
		return ui.PrintOutdatedTable([]ui.OutdatedEntry{})
	}

	st, err := state.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	if len(st.Packages) == 0 && !ui.Global.JSON {
		ui.Notice("No tools installed.")
		return nil
	}

	// A failure on one app (e.g. a spec missing from the registry) must not
	// hide the results for the others: errors are collected per app and
	// returned after the table is printed.
	ctx := cmd.Context()
	var g errgroup.Group
	g.SetLimit(maxParallel)

	var mu sync.Mutex
	results := []ui.OutdatedEntry{}
	var errs []error
	skip := func(format string, a ...any) {
		mu.Lock()
		ui.Info(format, a...)
		mu.Unlock()
	}

	for name := range cfg.Apps {
		name := name // capture for the goroutine
		g.Go(func() error {
			entry, checked, err := checkOutdated(ctx, cfg, st, name, skip)
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
				if ui.Global.JSON {
					msg, hint := messageAndHint(err)
					results = append(results, ui.OutdatedEntry{Name: name, Error: msg, Hint: hint})
				}
				mu.Unlock()
				return nil
			}
			if !checked {
				return nil
			}
			mu.Lock()
			results = append(results, entry)
			mu.Unlock()
			return nil
		})
	}

	_ = g.Wait()

	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	// With nothing outdated but a failed check, "up to date" would be a guess.
	if len(results) > 0 || len(errs) == 0 || ui.Global.JSON {
		if err := ui.PrintOutdatedTable(results); err != nil {
			return err
		}
	}
	sort.Slice(errs, func(i, j int) bool { return errs[i].Error() < errs[j].Error() })
	return errors.Join(errs...)
}

// checkOutdated resolves the latest upstream version for a single app and
// reports whether it differs from what's installed or a newer release is held
// back by minimum_release_age. checked is false when the app has nothing to
// report or was skipped (pinned, not installed, or no "latest" strategy) —
// skip reasons are reported through the skip callback, gated by --verbose
// the same way ui.Info always is.
func checkOutdated(ctx context.Context, cfg *config.Config, st *state.State, name string, skip func(string, ...any)) (entry ui.OutdatedEntry, checked bool, err error) {
	app := cfg.Apps[name]

	specName := app.Use
	if specName == "" {
		specName = name
	}
	spec, found := cfg.Specs[specName]
	if !found {
		return entry, false, fmt.Errorf("spec %q not found in registry", specName)
	}

	if !app.TracksLatest(spec) {
		pinned := app.Version
		if pinned == "" {
			pinned = spec.DefaultVersion
		}
		skip("%s: pinned to %s, skipping", name, pinned)
		return entry, false, nil
	}

	installed := st.ByName(name)
	if len(installed) == 0 {
		skip("%s: not installed, skipping", name)
		return entry, false, nil
	}

	latest, pending, resolveErr := resolveLatestVersion(ctx, cfg, app, spec, skip)
	if errors.Is(resolveErr, version.ErrLatestNotImplemented) {
		skip("%s: backend %q has no upstream version to resolve, skipping", name, spec.Backend)
		return entry, false, nil
	}
	if resolveErr != nil {
		return entry, false, fmt.Errorf("resolve latest version: %w", resolveErr)
	}

	entry, show := evaluateOutdated(name, installed, latest, pending)
	return entry, show, nil
}

// evaluateOutdated decides whether name has something to report given its
// installed records, the resolved latest version and the newest release held
// back by minimum_release_age (pending, may be nil): outdated means none of
// the installed versions is latest or newer; a pending release is reported (even
// when not outdated) unless it is itself installed, e.g. via --min-age. Kept
// separate from checkOutdated (which does the network I/O to resolve latest)
// so the selection logic itself is unit-testable without a real version
// provider.
func evaluateOutdated(name string, installed []state.InstalledApp, latest string, pending *version.PendingRelease) (entry ui.OutdatedEntry, show bool) {
	installedVersions := make([]string, len(installed))
	outdated := true
	for i, rec := range installed {
		installedVersions[i] = rec.Version
		if rec.Version == latest || version.Compare(rec.Version, latest) > 0 {
			outdated = false
		}
		if pending != nil && rec.Version == pending.Version {
			return ui.OutdatedEntry{}, false // already on the newest release
		}
	}
	if !outdated && pending == nil {
		return ui.OutdatedEntry{}, false // already up to date
	}
	return ui.OutdatedEntry{
		Name:      name,
		Installed: strings.Join(installedVersions, ", "),
		Latest:    latest,
		Outdated:  outdated,
		Pending:   pending,
	}, true
}
