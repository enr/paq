package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

var (
	flagUninstallDryRun bool
	flagUninstallYes    bool
	flagUninstallNoSave bool
)

// uninstallIsTTY reports whether stdout is an interactive terminal. It is a
// package var so tests can stub the terminal check (mirrors stderrIsTTY in
// update_notify.go).
var uninstallIsTTY = ui.IsTTY

var uninstallCmd = &cobra.Command{
	Use:     "uninstall <app[@version]>...",
	GroupID: groupDaily,
	Aliases: []string{"rm", "remove"},
	Short:   "Uninstall one or more tools (use app@version to disambiguate multiple versions)",
	Long: "Remove one or more installed tools: deletes the files they own and drops their " +
		"state record. Prompts for confirmation unless --yes is given; a non-interactive " +
		"session (no TTY on stdout) must pass --yes instead. A path still owned by another " +
		"installed version is left in place. Use app@version to pick one when multiple " +
		"versions of the same tool are installed. " +
		"Once no version of a tool is left, its entries in the manifest and in paq.lock.toml " +
		"are removed too, unless --no-save is given.",
	Example: `  paq uninstall rg
  paq uninstall rg bat      # uninstall multiple tools
  paq uninstall rg --no-save  # keep it in the manifest
  paq uninstall rg@14.0.0   # disambiguate when multiple versions are installed
  paq uninstall rg --dry-run`,
	Args:              cobra.MinimumNArgs(1),
	ValidArgsFunction: completeInstalledApps,
	RunE:              runUninstall,
}

func init() {
	uninstallCmd.Flags().BoolVar(&flagUninstallDryRun, "dry-run", false, "Show what would be removed without removing anything")
	uninstallCmd.Flags().BoolVarP(&flagUninstallYes, "yes", "y", false, "Skip confirmation prompt (required in non-interactive sessions)")
	uninstallCmd.Flags().BoolVar(&flagUninstallNoSave, "no-save", false, "Keep the tool's entry in the manifest (a later 'paq install' reinstalls it)")
	rootCmd.AddCommand(uninstallCmd)
}

func runUninstall(cmd *cobra.Command, args []string) error {
	st, err := state.Load()
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}

	// Resolve every argument to its target state entries before removing
	// anything or prompting, so an invalid name later in the list fails
	// without touching apps that came before it.
	var targets []state.InstalledApp
	for _, arg := range args {
		appTargets, err := resolveUninstallTargets(st, arg)
		if err != nil {
			if metaErr := metaUninstallError(st, arg); metaErr != nil {
				return metaErr
			}
			return err
		}
		targets = append(targets, appTargets...)
	}

	// Loaded before removing anything: a manifest that can't be read couldn't
	// be updated afterwards either.
	manifestApps := map[string]config.AppEntry{}
	if !flagUninstallNoSave {
		userCfg, err := config.LoadUserConfig()
		if err != nil {
			return hintError{
				msg:  err.Error(),
				hint: "fix the manifest, or pass --no-save to uninstall without updating it",
			}
		}
		manifestApps = userCfg.Apps
	}

	if flagUninstallDryRun {
		printUninstallTargets("dry-run: would remove:", targets)
		printManifestRemovals(manifestRemovals(st, targets, manifestApps))
		results := uninstallResults(targets, "would_uninstall")
		reportExternalDirs(st, targets, results)
		return printResults(results)
	}

	// Ask for confirmation unless --yes was passed. A non-interactive session
	// (no TTY on stdout, or --json, whose stdout belongs to the result) can't
	// be prompted, so it must pass --yes explicitly instead of proceeding
	// unconfirmed.
	if !flagUninstallYes {
		if !uninstallIsTTY() || ui.Global.JSON {
			return usageError{"refusing to uninstall without confirmation in a non-interactive session: pass --yes"}
		}
		printUninstallTargets("This will remove:", targets)
		printManifestRemovals(manifestRemovals(st, targets, manifestApps))
		if !confirmYesNo(os.Stdin, "Continue?") {
			ui.Step("aborted")
			return nil
		}
	}

	// The confirmation prompt above can block for an arbitrary time, so the
	// state loaded at the top may be stale by now.
	if st, err = state.Load(); err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	results := uninstallResults(targets, "uninstalled")
	reportExternalDirs(st, targets, results)

	// Each removal is recorded before the next one starts, so a failing tool
	// neither stops the others nor leaves the state claiming tools already
	// deleted.
	var removed []state.InstalledApp
	var removedNames []string
	var errs []error
	for i, rec := range targets {
		if err := uninstallRecord(rec, targets); err != nil {
			errs = append(errs, fmt.Errorf("uninstall %s %s: %w", rec.Name, rec.Version, err))
			results[i].Status, results[i].ExternalDirs = "failed", nil
			results[i].Error, results[i].Hint = messageAndHint(err)
			continue
		}
		removed = append(removed, rec)
		if !slices.Contains(removedNames, rec.Name) {
			removedNames = append(removedNames, rec.Name)
		}
	}
	if len(removed) > 0 {
		ui.OK("%s uninstalled", strings.Join(removedNames, ", "))
	}
	for _, r := range results {
		for _, d := range r.ExternalDirs {
			ui.Warn("%s left data outside its install dir: %s (%s); paq does not remove it, delete it by hand if no longer needed", r.Name, d, dirSize(d))
		}
	}
	if st, err = state.Load(); err != nil {
		errs = append(errs, fmt.Errorf("load state: %w", err))
	} else if err := removeFromManifest(manifestRemovals(st, removed, manifestApps)); err != nil {
		errs = append(errs, err)
	}
	if err := printResults(results); err != nil {
		return err
	}
	return errors.Join(errs...)
}

// uninstallRecord deletes the files of rec, one of targets, and its state
// record, under the cross-process state lock (state.Update).
//
// Paths still owned by records that survive this uninstall must not be
// deleted, even if rec points at them too. This guards the case where two
// records share a destination (e.g. two versions of a dir app left pointing at
// the same folder): removing one must not wipe the files the other still owns.
func uninstallRecord(rec state.InstalledApp, targets []state.InstalledApp) error {
	return state.Update(func(st *state.State) error {
		ui.Step("Uninstalling %s %s from %s...", rec.Name, rec.Version, rec.Dest)
		if err := removeRecordFiles(rec, survivingPaths(st, targets)); err != nil {
			return err
		}
		st.Delete(rec.Name, rec.Version)
		return nil
	})
}

// manifestRemovals returns, in order and without duplicates, the apps among
// targets that are in the manifest and of which no version stays installed
// once targets are gone: while another one is left, the entry stays.
func manifestRemovals(st *state.State, targets []state.InstalledApp, apps map[string]config.AppEntry) []string {
	kept := make(map[string]bool)
	for _, rec := range st.Packages {
		if !slices.ContainsFunc(targets, func(t state.InstalledApp) bool {
			return t.Name == rec.Name && t.Version == rec.Version
		}) {
			kept[rec.Name] = true
		}
	}
	var names []string
	for _, t := range targets {
		if _, ok := apps[t.Name]; ok && !kept[t.Name] && !slices.Contains(names, t.Name) {
			names = append(names, t.Name)
		}
	}
	return names
}

// printManifestRemovals lists the manifest entries an uninstall is going to
// remove. Shared by --dry-run and the confirmation prompt.
func printManifestRemovals(names []string) {
	path, err := config.UserManifestPath()
	if err != nil {
		return
	}
	for _, name := range names {
		ui.Step("  [apps.%s] from %s", name, path)
	}
}

// removeFromManifest drops the manifest and lockfile entries of the
// uninstalled apps. The tools are already gone at this point, so a failure on
// one doesn't stop the others.
func removeFromManifest(names []string) error {
	var errs []error
	for _, name := range names {
		path, err := config.RemoveManifestEntry(name)
		if err == nil {
			ui.OK("removed %s from %s", name, path)
			_, err = config.DeleteLockEntry(name)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s is uninstalled, but updating the manifest failed: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// reportExternalDirs fills each result with the external dirs of its target
// that are still on disk and that no surviving record declares too: a dir
// another installed version still uses is not a leftover. In dry-run mode
// it also prints them. results is parallel to targets.
func reportExternalDirs(st *state.State, targets []state.InstalledApp, results []ui.ActionResult) {
	doomed := make(map[string]bool, len(targets))
	for _, t := range targets {
		doomed[t.Name+"@"+t.Version] = true
	}
	inUse := make(map[string]bool)
	for _, rec := range st.Packages {
		if doomed[rec.Name+"@"+rec.Version] {
			continue
		}
		for _, d := range rec.ExternalDirs {
			inUse[filepath.Clean(d)] = true
		}
	}
	for i, t := range targets {
		for _, d := range t.ExternalDirs {
			if inUse[filepath.Clean(d)] {
				continue
			}
			if info, err := os.Stat(d); err != nil || !info.IsDir() {
				continue
			}
			results[i].ExternalDirs = append(results[i].ExternalDirs, d)
			if flagUninstallDryRun {
				ui.Step("  %s left in place: %s (created by the tool, not removed by paq)", t.Name, d)
			}
		}
	}
}

// dirSize returns the total size of the files under dir, human-readable.
// Unreadable entries are skipped: the figure is only informational.
func dirSize(dir string) string {
	var total int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	const unit = 1024
	if total < unit {
		return fmt.Sprintf("%d B", total)
	}
	div, exp := int64(unit), 0
	for n := total / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(total)/float64(div), "KMGTPE"[exp])
}

// uninstallResults builds the --json outcome of each removed state entry.
func uninstallResults(targets []state.InstalledApp, status string) []ui.ActionResult {
	results := make([]ui.ActionResult, len(targets))
	for i, rec := range targets {
		results[i] = ui.ActionResult{Name: rec.Name, Status: status, Version: rec.Version, Dest: rec.Dest}
	}
	return results
}

// metaUninstallError returns a hintError when arg names a meta-package, which
// is never installed itself: its installed members are removed one by one.
// Returns nil otherwise, including when the config can't be loaded.
func metaUninstallError(st *state.State, arg string) error {
	name, _ := parseAppRef(arg)
	cfg, err := loadConfig()
	if err != nil {
		return nil
	}
	spec, ok := cfg.Specs[name]
	if !ok || !spec.IsMeta() {
		return nil
	}
	var installed []string
	for _, m := range spec.Depends {
		if len(st.ByName(m)) > 0 {
			installed = append(installed, m)
		}
	}
	hint := fmt.Sprintf("none of its members (%s) is installed", strings.Join(spec.Depends, ", "))
	if len(installed) > 0 {
		hint = fmt.Sprintf("remove its members one by one, e.g. `paq uninstall %s`", strings.Join(installed, " "))
	}
	return hintError{
		msg:  fmt.Sprintf("%s is a meta-package: uninstalling it is not supported", name),
		hint: hint,
	}
}

// resolveUninstallTargets resolves a single "name" or "name@version" argument
// to the state entries it refers to, without removing anything. Returns a
// hintError if the app isn't installed, the requested version isn't
// installed, or the app has multiple versions installed and none was
// specified (ambiguous).
func resolveUninstallTargets(st *state.State, arg string) ([]state.InstalledApp, error) {
	name, version := parseAppRef(arg)

	matches := st.ByName(name)
	if len(matches) == 0 {
		return nil, hintError{
			msg:          fmt.Sprintf("%q is not installed", name),
			hint:         "list installed tools with `paq ls`",
			suggestLocal: true,
		}
	}

	if version != "" {
		rec, ok := st.Get(name, version)
		if !ok {
			return nil, hintError{
				msg:          fmt.Sprintf("%s@%s is not installed", name, version),
				hint:         "list installed versions with `paq ls`",
				suggestLocal: true,
			}
		}
		return []state.InstalledApp{rec}, nil
	}

	if len(matches) == 1 {
		return matches, nil
	}

	// Multiple versions installed: require disambiguation.
	var versions []string
	for _, m := range matches {
		versions = append(versions, m.Version)
	}
	return nil, hintError{
		msg:  fmt.Sprintf("multiple versions of %q installed: %s", name, strings.Join(versions, ", ")),
		hint: fmt.Sprintf("specify one with %s@<version>", name),
	}
}

// printUninstallTargets prints the list of state entries that will be
// removed, under the given header. Shared by --dry-run and the confirmation prompt.
func printUninstallTargets(header string, targets []state.InstalledApp) {
	ui.Step("%s", header)
	for _, rec := range targets {
		ui.Step("  %s %s → %s", rec.Name, rec.Version, rec.Dest)
		if rec.Kind == "binaries" {
			for _, f := range rec.Files {
				ui.Step("    %s", f)
			}
		}
		for _, l := range rec.Links {
			ui.Step("    %s (link)", l)
		}
	}
}

// confirmYesNo prints prompt and reads a y/n answer from r. Returns true only
// for "y" or "yes" (case-insensitive); any other input (including empty)
// is treated as a refusal.
func confirmYesNo(r io.Reader, prompt string) bool {
	fmt.Printf("%s [y/N] ", prompt)
	line, _ := bufio.NewReader(r).ReadString('\n')
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "y" || line == "yes"
}

// survivingPaths returns the set of on-disk paths (cleaned) still owned by the
// records that remain after the given targets are removed. Used so uninstall
// never deletes files another installed record shares.
func survivingPaths(st *state.State, targets []state.InstalledApp) map[string]bool {
	doomed := make(map[string]bool, len(targets))
	for _, t := range targets {
		doomed[t.Name+"@"+t.Version] = true
	}
	paths := make(map[string]bool)
	for _, rec := range st.Packages {
		if doomed[rec.Name+"@"+rec.Version] {
			continue
		}
		for _, p := range rec.OwnedPaths() {
			paths[filepath.Clean(p)] = true
		}
	}
	return paths
}

// removeRecordFiles removes from the filesystem the files or directories
// installed for a state entry, based on its Kind. Paths present in keep are
// left in place (another installed record still owns them).
func removeRecordFiles(rec state.InstalledApp, keep map[string]bool) error {
	switch rec.Kind {
	case "file":
		if keep[filepath.Clean(rec.Dest)] {
			ui.Step("keeping %s (still used by another installed version)", rec.Dest)
			return nil
		}
		if err := os.Remove(rec.Dest); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", rec.Dest, err)
		}
	case "dir":
		if keep[filepath.Clean(rec.Dest)] {
			ui.Step("keeping %s (still used by another installed version)", rec.Dest)
			return nil
		}
		if err := removeLinks(rec); err != nil {
			return err
		}
		info, statErr := os.Stat(rec.Dest)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return nil
			}
			return fmt.Errorf("stat %s: %w", rec.Dest, statErr)
		}
		if !info.IsDir() {
			if err := os.Remove(rec.Dest); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", rec.Dest, err)
			}
			return nil
		}
		if err := checkRemovableDir(rec.Dest); err != nil {
			return err
		}
		if err := os.RemoveAll(rec.Dest); err != nil {
			return fmt.Errorf("remove %s: %w", rec.Dest, err)
		}
	case "binaries":
		// Only remove the installed files, not the shared bin dir (e.g. ~/.local/bin).
		for _, p := range rec.Files {
			if keep[filepath.Clean(p)] {
				ui.Step("keeping %s (still used by another installed version)", p)
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", p, err)
			}
		}
	default:
		return fmt.Errorf("unknown kind %q for %s", rec.Kind, rec.Name)
	}
	return nil
}

// checkRemovableDir refuses to recursively remove a directory that cannot be a
// paq destination: a filesystem root, or the user's home directory. The two
// checks are independent — the root check must run even when the home
// directory is unknown — and an unresolvable home is itself a refusal: on the
// destructive path an unknown environment fails closed.
func checkRemovableDir(dest string) error {
	clean := filepath.Clean(dest)
	if clean == filepath.Dir(clean) {
		return fmt.Errorf("refusing to remove %s: not a paq-managed directory", dest)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("refusing to remove %s: cannot resolve the home directory to validate it: %w", dest, err)
	}
	if clean == filepath.Clean(home) {
		return fmt.Errorf("refusing to remove %s: not a paq-managed directory", dest)
	}
	return nil
}

// parseAppRef splits a "name" or "name@version" reference.
func parseAppRef(ref string) (name, version string) {
	if i := strings.LastIndex(ref, "@"); i > 0 {
		return ref[:i], ref[i+1:]
	}
	return ref, ""
}

// removeLinks removes the bin-dir symlinks of a directory install that still
// point inside its dest. A link re-pointed since (e.g. to a newer version
// installed elsewhere) belongs to that installation and is left alone.
func removeLinks(rec state.InstalledApp) error {
	for _, l := range ownLinks(rec) {
		if err := os.Remove(l); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove link %s: %w", l, err)
		}
	}
	return nil
}

// ownLinks returns rec's symlinks that still point inside its dest.
func ownLinks(rec state.InstalledApp) []string {
	dest := filepath.Clean(rec.Dest)
	var links []string
	for _, l := range rec.Links {
		target, err := os.Readlink(l)
		if err != nil {
			continue // gone, or no longer a symlink
		}
		if rel, err := filepath.Rel(dest, filepath.Clean(target)); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		links = append(links, l)
	}
	return links
}
