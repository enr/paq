package main

import (
	"os"
	"slices"
	"strings"

	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/ui"
)

// dryRunFlagUsage is the help text of the --dry-run flag shared by install
// and upgrade.
const dryRunFlagUsage = "Resolve versions and show what would be downloaded, written and removed, without doing it"

// batchVerb returns the words a parallel run's summary counts the apps it
// installed or upgraded with: verb, or planned in a dry run.
func batchVerb(verb, planned string, dryRun bool) string {
	if dryRun {
		return planned
	}
	return verb
}

// reportPlan completes res with the plan of a dry run and shows it. remove
// lists the paths of old versions that would be deleted.
func reportPlan(res *ui.ActionResult, r install.Result, remove []string, hooks *install.Hooks) {
	res.Version, res.Dest = r.Version, r.Dest
	res.URL, res.Verify, res.Remove = r.Plan.URL, r.Plan.Checks, remove
	for _, p := range r.Plan.Paths {
		if _, err := os.Lstat(p); err == nil {
			res.Replace = append(res.Replace, p)
		}
	}
	if hooks == nil || hooks.OnStep == nil {
		return
	}
	what := "install " + res.Name + " "
	if res.Status == "would_upgrade" {
		what = "upgrade " + res.Name + " to "
	}
	hooks.OnStep("dry-run: would " + what + r.Version)
	hooks.OnStep("  download: " + res.URL)
	for _, p := range append(r.Plan.Paths, r.Plan.Links...) {
		label := "write:   "
		if slices.Contains(res.Replace, p) {
			label = "replace: "
		}
		hooks.OnStep("  " + label + " " + p)
	}
	checks := "nothing"
	if len(res.Verify) > 0 {
		checks = strings.Join(res.Verify, ", ")
	}
	hooks.OnStep("  verify:   " + checks)
	for _, p := range remove {
		hooks.OnStep("  remove:   " + p)
	}
}
