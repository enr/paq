package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"fmt"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/pathenv"
	"github.com/enr/paq/internal/platform"
	"github.com/enr/paq/internal/registry"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/enr/paq/internal/updatecheck"
	"github.com/spf13/cobra"
)

// doctorCheck is one row of the report, in the shape "paq doctor --json"
// emits it. Human output renders the same data through ui.OKField/WarnField;
// see the report/reportOK/reportWarn helpers below.
type doctorCheck struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"` // "ok", "info" or "warn"
	Value   string   `json:"value,omitempty"`
	Note    string   `json:"note,omitempty"`
	Hint    string   `json:"hint,omitempty"`
	Details []string `json:"details,omitempty"`
	Problem bool     `json:"problem,omitempty"`
}

// doctorReport is the top-level JSON document for "paq doctor --json":
// problems mirrors the count that also drives the command's exit code, so a
// script can gate on it without counting checks itself.
type doctorReport struct {
	Checks   []doctorCheck `json:"checks"`
	Problems int           `json:"problems"`
	Warnings int           `json:"warnings"`
}

var doctorCmd = &cobra.Command{
	Use:     "doctor",
	GroupID: groupMaintenance,
	Short:   "Check paq environment and configuration",
	Long:    "Print diagnostic information about paq's environment: platform, config/state paths, install directories, and PATH.",
	Args:    cobra.NoArgs,
	RunE:    runDoctor,
}

var (
	doctorFix    bool
	doctorStrict bool
)

func init() {
	doctorCmd.Flags().BoolVar(&doctorFix, "fix", false, "add the bin dir to the user PATH if missing (Windows only)")
	doctorCmd.Flags().BoolVar(&doctorStrict, "strict", false, "exit non-zero on warnings too (e.g. bin dir not in PATH), for CI gates")
	rootCmd.AddCommand(doctorCmd)
}

func runDoctor(_ *cobra.Command, _ []string) error {
	// problems counts what paq cannot put right on its own and the user must
	// act on — a manifest it cannot parse, a path it cannot resolve, a state
	// record whose files are gone — and makes doctor exit non-zero so it can be
	// used as a health check.
	//
	// Anything paq handles by itself stays a warning at exit 0: a corrupt
	// registry cache (it falls back to the embedded recipes), a bin dir outside
	// PATH, an unset GITHUB_TOKEN. A manifest, a state file or a cosign that is
	// not there yet is plain information.
	//
	// --strict makes the warnings fail the command too.
	var checks []doctorCheck
	problems, warnings := 0, 0

	// reportOK/reportWarn record one row of the "label: value" shape: in
	// --json mode into checks (jsonName), otherwise through the same
	// ui.OKField/WarnField calls the human report always used (humanLabel).
	// Kept side by side (rather than one rendering pass over the collected
	// checks) so the human output is byte-for-byte what it was before --json
	// existed.
	reportOK := func(jsonName, humanLabel, value string) {
		if ui.Global.JSON {
			checks = append(checks, doctorCheck{Name: jsonName, Status: "ok", Value: value})
			return
		}
		ui.OKField(humanLabel, value)
	}
	// reportInfo is for what is merely absent, as on a fresh system: nothing to
	// fix, and nothing for --strict to fail on.
	reportInfo := func(jsonName, humanLabel, value, note string) {
		if ui.Global.JSON {
			checks = append(checks, doctorCheck{Name: jsonName, Status: "info", Value: value, Note: note})
			return
		}
		ui.InfoField(humanLabel, value, "("+note+")")
	}
	reportWarn := func(jsonName, humanLabel, value, note, hint string, isProblem bool, details ...string) {
		if isProblem {
			problems++
		} else {
			warnings++
		}
		if ui.Global.JSON {
			checks = append(checks, doctorCheck{
				Name: jsonName, Status: "warn", Value: value, Note: note, Hint: hint,
				Details: details, Problem: isProblem,
			})
			return
		}
		note2 := ""
		if note != "" {
			note2 = "(" + note + ")"
		}
		ui.WarnField(humanLabel, value, note2)
		for _, d := range details {
			ui.Warn("  %s", d)
		}
		if hint != "" {
			ui.Hint("%s", hint)
		}
	}

	plat := platform.Detect()
	platLabel := plat.OS + "/" + plat.Arch
	if plat.Env == "musl" {
		platLabel += " (musl)"
	}
	reportOK("platform", "Platform", platLabel)

	cfgPath, pathErr := config.UserManifestPath()
	switch {
	case pathErr != nil:
		reportWarn("config", "Config", "path unknown", pathErr.Error(), "", true)
	default:
		if _, statErr := os.Stat(cfgPath); statErr != nil {
			reportInfo("config", "Config", cfgPath, "not created yet, using the built-in defaults")
		} else if _, parseErr := config.LoadUserConfig(); parseErr != nil {
			// Stat alone would report a green row for a manifest paq cannot
			// parse — the one case doctor most needs to surface.
			reportWarn("config", "Config", cfgPath, "unusable", parseErr.Error(), true)
		} else {
			reportOK("config", "Config", cfgPath)
		}
	}

	if stPath, err := state.StatePath(); err != nil {
		reportWarn("state", "State", "path unknown", err.Error(), "", true)
	} else if _, err := os.Stat(stPath); err == nil {
		reportOK("state", "State", stPath)
	} else {
		reportInfo("state", "State", stPath, "not created yet, no apps installed")
	}

	// Reconcile the state DB against the filesystem. Counted as a problem:
	// unlike a corrupt registry cache, paq cannot recover from this on its own
	// — ls, which, upgrade and uninstall all trust the record — and until the
	// user acts, the state DB claims something that is not true.
	if st, stErr := state.Load(); stErr != nil {
		reportWarn("installed", "Installed", "unknown", "state DB unreadable", stErr.Error(), true)
	} else if len(st.Packages) > 0 {
		var drifted []string
		for _, rec := range st.Packages {
			if gone := rec.MissingPaths(); len(gone) > 0 {
				drifted = append(drifted, fmt.Sprintf("%s@%s → %s", rec.Name, rec.Version, strings.Join(gone, ", ")))
			}
		}
		if len(drifted) > 0 {
			sort.Strings(drifted)
			reportWarn("installed", "Installed",
				fmt.Sprintf("%d tool(s)", len(st.Packages)),
				fmt.Sprintf("%d missing on disk", len(drifted)),
				"reinstall them with `paq install <name>`, or drop the record with `paq uninstall <name>`",
				true, drifted...)
		} else {
			reportOK("installed", "Installed", fmt.Sprintf("%d tool(s), all present on disk", len(st.Packages)))
		}
	}

	if _, meta, rerr := registry.Open(); rerr != nil {
		// Not counted as a problem: paq falls back to the embedded registry,
		// so this is degraded, not broken (see TestOfflineDegradation).
		reportWarn("registry", "Registry", "external cache unusable", rerr.Error(),
			"run `paq registry update` to refresh the external registry", false)
	} else if meta != nil {
		value := fmt.Sprintf("external %s, %d recipes, fetched %s", meta.Version, meta.SpecCount, humanAge(meta.FetchedAt))
		if registryIsStale(meta) {
			reportWarn("registry", "Registry", value, fmt.Sprintf("stale: older than paq %s", Version),
				"run `paq registry update` to refresh the external registry", false)
		} else {
			reportOK("registry", "Registry", value)
		}
	} else {
		reportOK("registry", "Registry", "embedded only")
	}

	cfg, err := loadConfig()
	if err != nil {
		// Reported, not skipped: silently dropping the install-dir and PATH
		// rows leaves a report that looks healthy apart from a few absent lines.
		reportWarn("install_dirs", "Install dirs", "unknown", "configuration unusable", err.Error(), true)
	} else {
		binDir, optDir := config.DefaultDestRoots(cfg.Defaults)
		reportOK("bin_dir", "Bin dir", binDir)
		reportOK("opt_dir", "Opt dir", optDir)

		// Only looked up, never downloaded: cosign is fetched on demand by
		// the first install that needs a keyless signature check.
		var cosignWarnings []string
		if c, ok := install.FindCosign(cfg, func(m string) { cosignWarnings = append(cosignWarnings, m) }); ok {
			value := fmt.Sprintf("%s (%s)", c.Path, c.Origin)
			if c.Version != "" {
				value = fmt.Sprintf("%s %s (%s)", c.Path, c.Version, c.Origin)
			}
			reportOK("cosign", "Cosign", value)
		} else if len(cosignWarnings) == 0 {
			reportInfo("cosign", "Cosign", "not installed", "downloaded on demand for keyless signature checks")
		} else {
			reportWarn("cosign", "Cosign", "not installed", "downloaded on demand for keyless signature checks", "", false, cosignWarnings...)
		}

		// Check whether bin dir is in PATH. Not a "label: value" row in the
		// human report (a plain OK/Warn line instead), so it bypasses
		// reportOK/reportWarn to keep that wording exactly as before --json.
		resolvedBin, err := resolveBinDir(cfg.Defaults)
		if err != nil {
			return err
		}
		switch {
		case inPath(resolvedBin):
			if ui.Global.JSON {
				checks = append(checks, doctorCheck{Name: "path", Status: "ok", Value: "bin dir is in PATH"})
			} else {
				ui.OK("Bin dir is in PATH")
			}
		case doctorFix:
			added, err := pathenv.AddToUserPath(resolvedBin)
			if err != nil {
				return err
			}
			if ui.Global.JSON {
				value := fmt.Sprintf("bin dir %s is already in the user PATH", resolvedBin)
				if added {
					value = fmt.Sprintf("added %s to the user PATH", resolvedBin)
				}
				checks = append(checks, doctorCheck{Name: "path", Status: "ok", Value: value})
			} else {
				if added {
					ui.OK("Added %s to the user PATH", resolvedBin)
				} else {
					ui.OK("Bin dir %s is already in the user PATH", resolvedBin)
				}
				ui.Hint("restart your terminal to pick up the new PATH")
			}
		default:
			hint := addToPathHint(resolvedBin, true)
			// Advisory only: an app installed via `paq install` still runs by
			// full path, so a bin dir outside PATH is not counted as a problem.
			warnings++
			if ui.Global.JSON {
				checks = append(checks, doctorCheck{
					Name: "path", Status: "warn",
					Value: fmt.Sprintf("bin dir %s is NOT in PATH", resolvedBin), Hint: hint,
				})
			} else {
				ui.Warn("Bin dir %s is NOT in PATH", resolvedBin)
				ui.Hint("%s", hint)
			}
		}

		// Tools outside the bin dir may be off PATH on purpose (two JDKs side
		// by side, tools only run through paq exec): plain information.
		if off := toolsOffPath(resolvedBin); len(off) > 0 {
			note := "add the directory to PATH, or use `paq exec`"
			if ui.Global.JSON {
				checks = append(checks, doctorCheck{
					Name: "tools_path", Status: "info",
					Value: fmt.Sprintf("%d tool(s) not in PATH", len(off)), Note: note, Details: off,
				})
			} else {
				for _, t := range off {
					ui.InfoField("Not in PATH", t, "("+note+")")
				}
			}
		}
	}

	if ucSt, ucErr := updatecheck.Load(); ucErr == nil && ucSt.LastError != "" {
		// Not counted as a problem: the nag is non-essential and paq keeps
		// working without it — but a stuck failure (e.g. a read-only cache
		// dir) should not stay invisible forever.
		reportWarn("update_check", "Update check", "background lookup failing", ucSt.LastError,
			fmt.Sprintf("last attempted %s", humanAge(ucSt.LastAttempt)), false)
	}

	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		// Only a token GitHub rejects is a problem: an unverifiable one
		// (offline, a proxy) may well work for the installs themselves.
		code, remaining, err := checkGitHubToken(token)
		switch {
		case err != nil:
			reportWarn("github_token", "GITHUB_TOKEN", "set (not verified)", err.Error(), "", false)
		case code == http.StatusOK && remaining != "":
			reportOK("github_token", "GITHUB_TOKEN", fmt.Sprintf("set (valid, %s requests left)", remaining))
		case code == http.StatusOK:
			reportOK("github_token", "GITHUB_TOKEN", "set (valid)")
		case code == http.StatusUnauthorized:
			reportWarn("github_token", "GITHUB_TOKEN", "set, but rejected by GitHub", "expired or revoked",
				"replace the token in GITHUB_TOKEN (or in the variable named by `github_token_env`)", true)
		default:
			reportWarn("github_token", "GITHUB_TOKEN", "set (not verified)", fmt.Sprintf("GitHub answered HTTP %d", code),
				"a proxy or firewall may block api.github.com", false)
		}
	} else {
		reportWarn("github_token", "GITHUB_TOKEN", "not set", "GitHub API calls may be rate-limited",
			"set GITHUB_TOKEN to avoid rate-limiting when installing GitHub-backed tools", false)
	}

	if ui.Global.JSON {
		if err := ui.PrintJSON(doctorReport{Checks: checks, Problems: problems, Warnings: warnings}); err != nil {
			return err
		}
	}

	if problems > 0 {
		return fmt.Errorf("%d problem(s) found", problems)
	}
	if doctorStrict && warnings > 0 {
		return fmt.Errorf("%d warning(s) found (--strict)", warnings)
	}
	return nil
}

// resolveBinDir returns the absolute default bin directory.
func resolveBinDir(defaults config.Defaults) (string, error) {
	binDir, _ := config.DefaultDestRoots(defaults)
	binDir, err := expandHome(binDir)
	if err != nil {
		return "", fmt.Errorf("resolve bin dir: %w", err)
	}
	if binDir, err = config.AbsDest(binDir); err != nil {
		return "", fmt.Errorf("resolve bin dir: %w", err)
	}
	return binDir, nil
}

// githubRateLimitURL is the endpoint doctor checks the token against: it
// answers any valid token and does not count against the rate limit. A
// variable so tests can point it at a local server.
var githubRateLimitURL = "https://api.github.com/rate_limit"

// checkGitHubToken asks GitHub whether token is valid, within a few seconds
// so an offline doctor is not held up. It returns the HTTP status and the
// requests left in the current window ("" when GitHub does not say).
func checkGitHubToken(token string) (code int, remaining string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubRateLimitURL, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("X-RateLimit-Remaining"), nil
}

// expandHome expands a leading ~/ to the user's home directory, failing rather
// than returning the path unexpanded (a literal "~" would be reported as a
// real directory, and written into the user PATH by --fix).
// Duplicates the helper in internal/install to avoid a cross-package dependency.
func expandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot expand ~: %w", err)
	}
	return filepath.Join(home, path[2:]), nil
}
