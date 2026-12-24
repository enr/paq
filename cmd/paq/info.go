package main

import (
	"fmt"
	"strings"

	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/platform"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/enr/paq/internal/version"
	"github.com/spf13/cobra"
)

var infoCmd = &cobra.Command{
	Use:     "info <tool>",
	GroupID: groupDaily,
	Short:   "Show spec and install state for a tool",
	Long: "Show a tool's manifest entry (if it has one), its resolved registry spec (backend, asset, " +
		"verification), and every installed version found in the state, if any. " +
		"Template placeholders are resolved as far as possible offline; ones that " +
		"depend on \"latest\" (which needs a network call) are shown unresolved.",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeInstallableNames,
	RunE:              runInfo,
}

func init() {
	rootCmd.AddCommand(infoCmd)
}

func runInfo(cmd *cobra.Command, args []string) error {
	appName := args[0]

	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	// A registry tool not in the manifest is shown as `paq install` would
	// add it.
	app, inManifest := cfg.Apps[appName]
	if !inManifest {
		if err := validateAppName(cfg, appName); err != nil {
			return err
		}
		app.Use = appName
	}

	specName := app.Use
	if specName == "" {
		specName = appName
	}
	spec, ok := cfg.Specs[specName]
	if !ok {
		return fmt.Errorf("spec %q not found in registry", specName)
	}

	// Load the installed versions (there may be more than one).
	var installed []state.InstalledApp
	if st, err := state.Load(); err == nil {
		installed = st.ByName(appName)
	}

	// A "latest"-tracking app pinned in paq.lock.toml has a known concrete
	// version without any network call — offered below both as a visible
	// field and, when nothing more specific pins one, to resolve
	// {{version}}-derived placeholders.
	var lockedVersion string
	if cfg.Lock != nil {
		if entry, ok := cfg.Lock.Apps[appName]; ok {
			lockedVersion = entry.Version
		}
	}

	// Resolve the placeholders (e.g. {{rust_target}}) purely offline: platform
	// detection, arch/os/env overrides and meta-templates don't need network
	// access. The version is only filled in when it's pinned (explicitly, via
	// default_version, or via the lockfile); a "latest"-tracking app with no
	// lock entry would require a network call, which `info` doesn't make, so
	// its {{version}}-derived placeholders are left unresolved.
	plat := platform.Detect()
	resolvedSpec, vars, err := install.ResolveVars(cfg, plat, spec, app)
	if err != nil {
		ui.Warn("placeholder resolution failed (%v): showing the raw spec", err)
	} else {
		spec = resolvedSpec
	}
	switch {
	case app.Version != "" && !strings.EqualFold(app.Version, "latest"):
		vars.Version = app.Version
	case spec.DefaultVersion != "":
		vars.Version = spec.DefaultVersion
	case lockedVersion != "":
		vars.Version = lockedVersion
	}
	if vars.Version != "" {
		vars.VersionMajor, vars.VersionMinor, vars.VersionPatch = version.Parse(vars.Version)
	}

	if err := ui.PrintInfoDetail(appName, spec, app, inManifest, installed, lockedVersion, vars); err != nil {
		return err
	}
	if !inManifest && len(installed) == 0 && !ui.Global.JSON {
		ui.Hint("install it with `paq install %s`", appName)
	}
	return nil
}
