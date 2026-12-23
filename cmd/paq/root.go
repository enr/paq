package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/ghtoken"
	"github.com/enr/paq/internal/httpretry"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
	"github.com/spf13/cobra"
)

// jsonCapableCommands lists the full command paths that honor --json.
// Any other runnable command rejects --json instead of silently ignoring it.
var jsonCapableCommands = map[string]bool{
	"paq ls":              true,
	"paq registry list":   true,
	"paq registry show":   true,
	"paq registry status": true,
	"paq info":            true,
	"paq config show":     true,
	"paq add":             true,
	"paq search":          true,
	"paq outdated":        true,
	"paq audit":           true,
	"paq which":           true,
	"paq doctor":          true,
	"paq install":         true,
	"paq upgrade":         true,
	"paq uninstall":       true,
}

var (
	flagNoColor bool
	flagJSON    bool
	flagQuiet   bool
	flagVerbose bool
	flagDebug   bool
	flagConfig  string
	flagLocal   bool
)

var rootCmd = &cobra.Command{
	Use:   "paq",
	Short: "paq — install CLI tools from GitHub releases and URLs",
	Long:  `paq installs and manages CLI tools defined in a registry, downloading from GitHub releases, direct URLs or the npm registry.`,
	// Error and usage printing is handled centrally in Execute, so that
	// colors and consistent hints can be added.
	SilenceErrors: true,
	SilenceUsage:  true,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		ui.Global = ui.Config{
			NoColor: flagNoColor || os.Getenv("NO_COLOR") != "",
			JSON:    flagJSON,
			Quiet:   flagQuiet,
			// --debug implies --verbose output.
			Verbose: flagVerbose || flagDebug,
			Debug:   flagDebug,
		}
		if flagJSON && cmd.Runnable() && !jsonCapableCommands[cmd.CommandPath()] {
			return usageError{fmt.Sprintf("--json is not supported by %q", cmd.CommandPath())}
		}
		if err := applyConfigPathOverride(); err != nil {
			return err
		}
		applyGitHubTokenEnv()
		return nil
	},
	// Runs only after a successful command: never delays the work and never
	// nags on failure.
	PersistentPostRunE: func(cmd *cobra.Command, args []string) error {
		maybeNotifyUpdate(cmd)
		return nil
	},
}

func Execute() {
	// Handle Ctrl-C (and SIGTERM) by cancelling the command's context instead
	// of letting the runtime kill the process: the commands then unwind their
	// defers, releasing the state lock and removing temp files and half-written
	// destinations. A second signal restores the default behaviour, so an
	// operation that does not observe the cancellation can still be killed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	var received atomic.Value // the signal that interrupted the command
	go func() {
		sig := <-signals
		received.Store(sig)
		signal.Stop(signals)
		cancel()
	}()

	requireCompletionShell(rootCmd)
	if err := rootCmd.ExecuteContext(ctx); err != nil {
		if sig, ok := received.Load().(syscall.Signal); ok && !errors.As(err, new(childExitError)) {
			err = interruptedError{err: err, signal: sig}
		}
		reportError(err)
		os.Exit(exitCodeFor(err))
	}
}

// environmentHelp lists, in the help of paq itself, the variables it reads.
const environmentHelp = `{{if not .HasParent}}
Environment Variables:
  GITHUB_TOKEN          Token for the GitHub API: higher rate limit, private repositories
  NO_COLOR              Disable color output, like --no-color
  PAQ_CONFIG            Path to the manifest file, like --config
  PAQ_DOWNLOAD_CACHE    Directory where downloaded archives are kept and reused (off by default)
  PAQ_LOCAL             Project-local mode when set to 1, like --local
  PAQ_NO_UPDATE_CHECK   Disable the daily check for a new paq release when set
  PAQ_REQUIRE_VERIFY    Refuse unverifiable downloads when set to 1, like install --require-verify
{{end}}`

// Groups of commands in the help.
const (
	groupDaily       = "daily"
	groupManifest    = "manifest"
	groupRegistry    = "registry"
	groupMaintenance = "maintenance"
)

func init() {
	rootCmd.AddGroup(
		&cobra.Group{ID: groupDaily, Title: "Everyday Commands:"},
		&cobra.Group{ID: groupManifest, Title: "Manifest and Lockfile Commands:"},
		&cobra.Group{ID: groupRegistry, Title: "Registry Commands:"},
		&cobra.Group{ID: groupMaintenance, Title: "Maintenance Commands:"},
	)
	rootCmd.SetUsageTemplate(rootCmd.UsageTemplate() + environmentHelp)
	rootCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return usageError{err.Error()}
	})
	rootCmd.SetHelpCommandGroupID(groupMaintenance)
	rootCmd.SetCompletionCommandGroupID(groupMaintenance)

	rootCmd.PersistentFlags().BoolVar(&flagNoColor, "no-color", false, "Disable color output")
	rootCmd.PersistentFlags().BoolVarP(&flagJSON, "json", "j", false, "Output as JSON")
	rootCmd.PersistentFlags().BoolVarP(&flagQuiet, "quiet", "q", false, "Suppress non-essential output")
	rootCmd.PersistentFlags().BoolVarP(&flagVerbose, "verbose", "v", false, "Verbose output")
	rootCmd.PersistentFlags().BoolVar(&flagDebug, "debug", false, "Print detailed debug output to stderr (implies --verbose)")
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "Path to the manifest file (default: $PAQ_CONFIG, or ~/.config/paq/config.toml; %APPDATA%\\paq\\config.toml on Windows)")
	rootCmd.PersistentFlags().BoolVar(&flagLocal, "local", false, "Project-local mode: use the nearest paq.toml and keep state and default install dirs under .paq/ next to it (also $PAQ_LOCAL)")

	// Surface httpretry's retries under --debug: reads ui.Global.Debug at call
	// time (set once here, evaluated on every retry), so a slow or flaky
	// network no longer looks like paq just going quiet for a while.
	httpretry.OnRetry = func(attempt int, resp *http.Response, err error, delay time.Duration) {
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests && os.Getenv("GITHUB_TOKEN") == "" {
			ui.Warn("rate-limited (attempt %d) — retrying in %s; set GITHUB_TOKEN to avoid this", attempt, delay)
		}
		if !ui.Global.Debug {
			return
		}
		if err != nil {
			ui.Debug("HTTP request failed (attempt %d): %v — retrying in %s", attempt, err, delay)
			return
		}
		ui.Debug("HTTP request got status %d (attempt %d) — retrying in %s", resp.StatusCode, attempt, delay)
	}
}

// applyConfigPathOverride sets config.PathOverride from --config, falling
// back to PAQ_CONFIG when the flag is not set, so a manifest can live outside
// the XDG-derived default (multiple profiles, CI, a dotfiles-managed path).
// Always assigns (clearing the override when neither is set) so the package
// global doesn't leak a stale value across commands within the same process.
//
// In local mode (--local, or PAQ_LOCAL set to any value but "", "0" or
// "false") the manifest is the nearest paq.toml instead, and the state DB and
// the default install dirs move under .paq/ next to it. PAQ_CONFIG is ignored
// there; an explicit --config conflicts with it.
func applyConfigPathOverride() error {
	config.ProjectRoot, state.PathOverride = "", ""
	if localMode() {
		if flagConfig != "" {
			return usageError{"--config cannot be combined with --local"}
		}
		root, err := findProjectRoot()
		if err != nil {
			return fmt.Errorf("resolve --local: %w", err)
		}
		config.ProjectRoot = root
		config.PathOverride = filepath.Join(root, localManifestName)
		state.PathOverride = filepath.Join(root, ".paq", "state.json")
		return nil
	}

	path := flagConfig
	if path == "" {
		path = os.Getenv("PAQ_CONFIG")
	}
	if path == "" {
		config.PathOverride = ""
		return nil
	}
	resolved, err := expandHome(path)
	if err != nil {
		return fmt.Errorf("resolve --config: %w", err)
	}
	config.PathOverride = resolved
	return nil
}

// applyGitHubTokenEnv copies the token from the variable named by
// `[defaults] github_token_env` into GITHUB_TOKEN, the fallback every GitHub
// request reads, and registers the token named by each spec's
// `github_token_env` for that spec's repo. A variable that is unset or empty
// is skipped. A manifest that fails to load is ignored here: the command
// reports it.
func applyGitHubTokenEnv() {
	cfg, err := config.LoadUserConfig()
	if err != nil {
		return
	}
	if cfg.Defaults.GitHubTokenEnv != "" {
		if token := os.Getenv(cfg.Defaults.GitHubTokenEnv); token != "" {
			os.Setenv("GITHUB_TOKEN", token)
		}
	}
	for _, spec := range cfg.Specs {
		if spec.GitHubTokenEnv == "" || spec.Repo == "" {
			continue
		}
		if token := os.Getenv(spec.GitHubTokenEnv); token != "" {
			ghtoken.Set(spec.Repo, token)
		}
	}
}

// localManifestName is the manifest file that marks a project root in local mode.
const localManifestName = "paq.toml"

// localMode reports whether local mode is on: --local, or PAQ_LOCAL set to
// any value but "", "0" or "false".
func localMode() bool {
	if flagLocal {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PAQ_LOCAL"))) {
	case "", "0", "false":
		return false
	}
	return true
}

// findProjectRoot returns the nearest directory, from the working directory
// upwards, that holds a paq.toml; the working directory itself when none does,
// so a first `paq --local install <tool>` creates the manifest there.
func findProjectRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if path := nearestProjectManifest(cwd); path != "" {
		return filepath.Dir(path), nil
	}
	return cwd, nil
}

// nearestProjectManifest returns the path of the nearest paq.toml from dir
// upwards, or "" when there is none.
func nearestProjectManifest(dir string) string {
	for ; ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, localManifestName)
		if _, err := os.Stat(path); err == nil {
			return path
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// localModeHint suggests --local when paq runs in global mode next to a
// project manifest, the likely reason a tool was not found. "" otherwise.
func localModeHint() string {
	if localMode() {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	path := nearestProjectManifest(cwd)
	if path == "" {
		return ""
	}
	return fmt.Sprintf("re-run with --local to use the project manifest %s", path)
}
