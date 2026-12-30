package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/download"
	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/enr/paq/internal/version"
	"github.com/spf13/cobra"
)

var upgradeCmd = &cobra.Command{
	Use:     "upgrade [app...]",
	GroupID: groupDaily,
	Aliases: []string{"up", "u"},
	Short:   "Upgrade installed tools to a newer version",
	Long: "Upgrade a tool (or all tools tracked in the manifest) pinned to \"latest\" " +
		"to the most recent upstream release, replacing the old one. Tools pinned to a fixed version, " +
		"and versions installed elsewhere with --dest, are left untouched.",
	Example: `  paq upgrade         # upgrade every "latest"-pinned app in the manifest
  paq upgrade rg      # upgrade a single app
  paq upgrade rg bat  # upgrade multiple apps
  paq upgrade --dry-run  # show what would change, old files removed included
  paq upgrade gip --min-age 0h  # take a release younger than minimum_release_age`,
	Args:              cobra.ArbitraryArgs,
	ValidArgsFunction: completeManifestApps,
	RunE:              runUpgrade,
}

var (
	flagUpgradeMinAge string
	flagUpgradeDryRun bool
)

func init() {
	upgradeCmd.Flags().StringVar(&flagUpgradeMinAge, "min-age", "", minAgeFlagUsage)
	upgradeCmd.Flags().BoolVar(&flagUpgradeDryRun, "dry-run", false, dryRunFlagUsage)
	rootCmd.AddCommand(upgradeCmd)
}

// minAgeFlagUsage is the help text of the --min-age flag shared by upgrade
// and outdated.
const minAgeFlagUsage = `Minimum release age for this run, overriding minimum_release_age (e.g. "0h", "7d")`

// applyMinAgeFlag validates a --min-age value and, if set, makes it override
// every spec and [defaults] minimum_release_age in cfg.
func applyMinAgeFlag(cfg *config.Config, value string) error {
	if value == "" {
		return nil
	}
	if _, err := version.ParseAge(value); err != nil {
		return usageError{fmt.Sprintf("--min-age: %v", err)}
	}
	cfg.MinimumReleaseAgeOverride = value
	return nil
}

func runUpgrade(cmd *cobra.Command, args []string) error {
	return warnNewPathDirs(func() error { return upgradeTools(cmd, args) })
}

func upgradeTools(cmd *cobra.Command, args []string) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if err := applyMinAgeFlag(cfg, flagUpgradeMinAge); err != nil {
		return err
	}
	ctx := cmd.Context()

	// A single explicit app gets the friendlier single-app UX: no [name]
	// prefix on its output, and a progress bar for the download.
	if len(args) == 1 {
		name := args[0]
		if _, ok := cfg.Apps[name]; !ok {
			return fmt.Errorf("app %q not found in manifest (%s)", name, manifestPath())
		}
		hooks := appHooks(name, "")
		if ui.IsTTY() && !ui.Global.JSON {
			hooks.CosignMissing = cosignPrompt(cfg, name, os.Stdin)
		}
		res := ui.ActionResult{Name: name}
		return finishSingle(&res, upgradeApp(ctx, cfg, name, hooks, ui.NewProgressFn(name), &res))
	}

	var names []string
	if len(args) > 1 {
		// Validate every name before upgrading anything.
		for _, name := range args {
			if _, ok := cfg.Apps[name]; !ok {
				return fmt.Errorf("app %q not found in manifest (%s)", name, manifestPath())
			}
		}
		names = args
	} else {
		// No args: upgrade all apps from the manifest.
		if len(cfg.Apps) == 0 {
			if ui.Global.JSON {
				return printResults([]ui.ActionResult{})
			}
			ui.Notice("No apps configured in manifest (%s): nothing to upgrade.", manifestPath())
			return nil
		}
		for name := range cfg.Apps {
			names = append(names, name)
		}
	}

	return runParallel(ctx, names, batchVerb("upgraded", "to upgrade", flagUpgradeDryRun), func(ctx context.Context, name string, hooks *install.Hooks, res *ui.ActionResult) error {
		return upgradeApp(ctx, cfg, name, hooks, nil, res)
	})
}

// upgradeApp upgrades a single app: resolves the latest upstream version
// and, if different from the installed one, reinstalls and removes old versions.
// The outcome is recorded in res (may be nil) for --json output.
func upgradeApp(ctx context.Context, cfg *config.Config, name string, hooks *install.Hooks, progress download.ProgressFn, res *ui.ActionResult) error {
	if res == nil {
		res = &ui.ActionResult{}
	}
	skipped := func(reason string) {
		res.Status, res.Reason = "skipped", reason
	}
	// step shows a neutral message (in progress / skip); ok shows a positive
	// outcome. Both are visible by default (suppressed only by --quiet), so
	// the upgrade's outcome isn't silent without --verbose.
	step := func(format string, a ...any) {
		if hooks != nil && hooks.OnStep != nil {
			hooks.OnStep(fmt.Sprintf(format, a...))
		}
	}
	ok := func(format string, a ...any) {
		if hooks != nil && hooks.OnOK != nil {
			hooks.OnOK(fmt.Sprintf(format, a...))
		}
	}

	app := cfg.Apps[name]

	specName := app.Use
	if specName == "" {
		specName = name
	}
	spec, found := cfg.Specs[specName]
	if !found {
		return fmt.Errorf("spec %q not found in registry", specName)
	}

	// Apps pinned to a fixed version are not upgraded.
	if !app.TracksLatest(spec) {
		pinned := app.Version
		if pinned == "" {
			pinned = spec.DefaultVersion
		}
		step("pinned to %s, skipping", pinned)
		skipped("pinned to " + pinned)
		return nil
	}

	st, err := state.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	installed := st.ByName(name)
	if len(installed) == 0 {
		step("not installed, skipping (use 'paq install %s')", name)
		skipped("not installed")
		return nil
	}

	warn := func(format string, a ...any) {
		if hooks != nil && hooks.OnWarn != nil {
			hooks.OnWarn(fmt.Sprintf(format, a...))
		}
	}

	step("Resolving latest version...")
	latest, _, err := resolveLatestVersion(ctx, cfg, app, spec, warn)
	if errors.Is(err, version.ErrLatestNotImplemented) {
		step("backend %q has no upstream version to resolve, skipping", spec.Backend)
		skipped("no upstream version to resolve")
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve latest version: %w", err)
	}

	// If the latest version, or a newer one (e.g. installed with --min-age), is
	// already installed, nothing to do.
	for _, rec := range installed {
		if rec.Version == latest || version.Compare(rec.Version, latest) > 0 {
			ok("already up to date (%s)", rec.Version)
			res.Status, res.Version, res.Dest = "up_to_date", rec.Version, rec.Dest
			return nil
		}
	}

	replaced := replacedByUpgrade(cfg, name, installed)

	// Install the new version (the pipeline writes the new state record).
	// IgnoreLock: upgrade's entire job is installing the latest version just
	// resolved above; without it the pipeline would re-consult paq.lock.toml,
	// find the old pinned version still installed, and no-op.
	if hooks == nil {
		hooks = &install.Hooks{}
	}
	hooks.IgnoreLock = true
	hooks.DryRun = flagUpgradeDryRun
	hooks.OnResult = func(r install.Result) {
		if r.Plan != nil {
			res.Name, res.Status = name, "would_upgrade"
			reportPlan(res, r, plannedRemovals(st, oldVersions(replaced, latest), r.Plan), hooks)
			return
		}
		res.Status, res.Version, res.Dest = "upgraded", r.Version, r.Dest
	}
	if err := install.Run(ctx, cfg, name, progress, hooks); err != nil {
		return err
	}

	if hooks.DryRun {
		return nil
	}

	// Remove the old versions the new one replaces.
	return cleanupOldVersions(name, latest, replaced, ok)
}

// latestRequestFor builds the version.LatestRequest for a spec's "latest"
// resolution. Shared by every command that needs to resolve or check the
// resolvability of "latest" (upgrade, outdated, import).
func latestRequestFor(spec config.Spec) version.LatestRequest {
	return version.LatestRequest{
		Strategy: spec.LatestStrategy,
		Backend:  spec.Backend,
		Repo:     spec.Repo,
		Package:  spec.Package,
		Source:   spec.Source,
		ArchPkg:  spec.ArchPkg,
		URL:      spec.LatestURL,
		Selector: spec.LatestJSON,
	}
}

// resolveLatestVersion resolves the latest upstream version for a spec,
// selecting the provider from its backend/latest_strategy and enforcing
// minimum_release_age (--min-age > app > spec override > global [defaults] >
// built-in default) when the backend/strategy supports it (currently
// "github" and "npm", with no explicit latest_strategy). pending is the newest release
// skipped for being younger than that minimum age (nil if none). warn (may be
// nil) is called if the app/spec/defaults explicitly configure
// minimum_release_age for a backend that can't honor it.
// Returns version.ErrLatestNotImplemented if neither can resolve "latest".
// Shared by upgradeApp and the "outdated" command.
func resolveLatestVersion(ctx context.Context, cfg *config.Config, app config.AppEntry, spec config.Spec, warn func(string, ...any)) (latest string, pending *version.PendingRelease, err error) {
	req := latestRequestFor(spec)
	minAge, explicit, err := version.ResolveMinimumAge(cfg.MinimumReleaseAgeOverride, app.MinimumReleaseAge, spec.MinimumReleaseAge, cfg.Defaults.MinimumReleaseAge)
	if err != nil {
		return "", nil, fmt.Errorf("invalid minimum_release_age: %w", err)
	}
	if spec.LatestStrategy == "" && (spec.Backend == "github" || spec.Backend == "npm") {
		req.MinimumAge = minAge
	} else if explicit && warn != nil {
		warn("minimum_release_age is not supported for backend %q, ignoring", spec.Backend)
	}
	provider := version.LatestProvider(req)
	switch p := provider.(type) {
	case version.GitHubReleaseProvider:
		latest, _, pending, err = p.ResolveWithPending(ctx)
		return latest, pending, err
	case version.NpmReleaseProvider:
		latest, _, pending, err = p.ResolveWithPending(ctx)
		return latest, pending, err
	}
	latest, _, err = provider.Resolve(ctx)
	return latest, nil, err
}

// replacedByUpgrade returns the installed records an upgrade of name takes the
// place of: those at the destination its manifest entry gives their version. A
// version installed elsewhere, side by side with --dest, is left alone.
func replacedByUpgrade(cfg *config.Config, name string, installed []state.InstalledApp) []state.InstalledApp {
	var replaced []state.InstalledApp
	for _, rec := range installed {
		if dest, err := install.ManifestDest(cfg, name, rec.Version); err == nil && filepath.Clean(rec.Dest) == dest {
			replaced = append(replaced, rec)
		}
	}
	return replaced
}

// oldVersions returns the records of versions other than keepVersion: those
// an upgrade to keepVersion removes.
func oldVersions(installed []state.InstalledApp, keepVersion string) []state.InstalledApp {
	var old []state.InstalledApp
	for _, rec := range installed {
		if rec.Version != keepVersion {
			old = append(old, rec)
		}
	}
	return old
}

// plannedRemovals returns the paths on disk cleanupOldVersions would delete
// for the old records after an install following plan.
func plannedRemovals(st *state.State, old []state.InstalledApp, plan *install.Plan) []string {
	keep := survivingPaths(st, old)
	for _, p := range append(plan.Paths, plan.Links...) {
		keep[filepath.Clean(p)] = true
	}
	var remove []string
	for _, rec := range old {
		paths := rec.OwnedPaths()
		if rec.Kind == "dir" && !keep[filepath.Clean(rec.Dest)] {
			paths = append(paths, ownLinks(rec)...)
		}
		for _, p := range paths {
			if _, err := os.Lstat(p); err == nil && !keep[filepath.Clean(p)] {
				remove = append(remove, p)
			}
		}
	}
	return remove
}

// cleanupOldVersions removes the state entries (and their files) for versions
// other than keepVersion after an upgrade. Paths still owned by a surviving
// record (including the freshly installed keepVersion, e.g. when both versions
// share a version-independent destination the pipeline overwrote in-place) are
// left in place so the cleanup never wipes files the new install still needs.
func cleanupOldVersions(name, keepVersion string, old []state.InstalledApp, ok func(string, ...any)) error {
	toRemove := oldVersions(old, keepVersion)

	// Compute the paths still owned by records that survive this cleanup from
	// the current state (which already includes the new keepVersion record).
	st, err := state.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	keep := survivingPaths(st, toRemove)

	for _, rec := range toRemove {
		if err := removeRecordFiles(rec, keep); err != nil {
			return err
		}
	}

	if err := state.Update(func(st *state.State) error {
		for _, rec := range toRemove {
			st.Delete(rec.Name, rec.Version)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("save state: %w", err)
	}
	ok("upgraded to %s", keepVersion)
	return nil
}
