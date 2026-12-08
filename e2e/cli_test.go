//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// paqBin is the paq binary built once by TestMain from ./cmd/paq, so these
// tests exercise the real CLI: flag parsing, exit codes and --json output.
var paqBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "paq-e2e-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create bin dir:", err)
		os.Exit(1)
	}
	paqBin = filepath.Join(dir, "paq"+exeSuffix())
	build := exec.Command("go", "build", "-o", paqBin, "../cmd/paq")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build paq:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// paqEnv is an isolated paq home: config, state and cache in temp dirs, the
// daily update check off. GITHUB_TOKEN and PATH are inherited.
type paqEnv struct {
	t         *testing.T
	configDir string
	env       []string
}

func newPaqEnv(t *testing.T) *paqEnv {
	t.Helper()
	cfg, st, cache := t.TempDir(), t.TempDir(), t.TempDir()
	env := []string{
		"XDG_CONFIG_HOME=" + cfg,
		"XDG_STATE_HOME=" + st,
		"XDG_CACHE_HOME=" + cache,
		"PAQ_NO_UPDATE_CHECK=1",
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GITHUB_TOKEN=" + os.Getenv("GITHUB_TOKEN"),
	}
	if runtime.GOOS == "windows" {
		env = append(env, "APPDATA="+cfg, "LOCALAPPDATA="+st, "USERPROFILE="+os.Getenv("USERPROFILE"), "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return &paqEnv{t: t, configDir: filepath.Join(cfg, "paq"), env: env}
}

// run executes paq with args and returns stdout, stderr and the exit code.
func (e *paqEnv) run(args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	cmd := exec.Command(paqBin, args...)
	cmd.Env = e.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		e.t.Fatalf("run paq %v: %v", args, err)
	}
	return out.String(), errOut.String(), code
}

// runJSON runs paq with --json appended, requires exit code wantCode, and
// decodes stdout into out.
func (e *paqEnv) runJSON(out any, wantCode int, args ...string) {
	e.t.Helper()
	stdout, stderr, code := e.run(append(args, "--json")...)
	if code != wantCode {
		e.t.Fatalf("paq %v: exit code %d, want %d\nstdout: %s\nstderr: %s", args, code, wantCode, stdout, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), out); err != nil {
		e.t.Fatalf("paq %v: stdout is not JSON: %v\n%s", args, err, stdout)
	}
}

type actionResult struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Version string `json:"version"`
	Dest    string `json:"dest"`
}

type errorDoc struct {
	Error struct {
		Code     string `json:"code"`
		ExitCode int    `json:"exit_code"`
		Message  string `json:"message"`
	} `json:"error"`
}

// TestCLIInstallLsUninstallRipgrep drives a whole lifecycle through the
// binary against the real GitHub release: install (recorded in the manifest),
// a second install that is a no-op, ls, and uninstall.
func TestCLIInstallLsUninstallRipgrep(t *testing.T) {
	e := newPaqEnv(t)
	dest := filepath.Join(t.TempDir(), "rg"+exeSuffix())

	var installed []actionResult
	e.runJSON(&installed, 0, "install", "ripgrep", "--dest", dest)
	if len(installed) != 1 || installed[0].Name != "ripgrep" || installed[0].Status != "installed" || installed[0].Version == "" {
		t.Fatalf("install results = %+v, want ripgrep installed", installed)
	}
	out, err := exec.Command(dest, "--version").Output()
	if err != nil {
		t.Fatalf("installed rg does not run: %v", err)
	}
	if !strings.HasPrefix(string(out), "ripgrep "+installed[0].Version) {
		t.Errorf("rg --version = %q, want ripgrep %s", out, installed[0].Version)
	}
	manifest, err := os.ReadFile(filepath.Join(e.configDir, "config.toml"))
	if err != nil || !strings.Contains(string(manifest), "[apps.ripgrep]") {
		t.Errorf("manifest = %q (err %v), want an [apps.ripgrep] entry", manifest, err)
	}

	var again []actionResult
	e.runJSON(&again, 0, "install", "ripgrep")
	if len(again) != 1 || again[0].Status != "already_installed" {
		t.Errorf("second install results = %+v, want already_installed", again)
	}

	var listed []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	e.runJSON(&listed, 0, "ls")
	if len(listed) != 1 || listed[0].Name != "ripgrep" || listed[0].Version != installed[0].Version {
		t.Errorf("ls = %+v, want ripgrep %s", listed, installed[0].Version)
	}

	var removed []actionResult
	e.runJSON(&removed, 0, "uninstall", "ripgrep", "--yes")
	if len(removed) != 1 || removed[0].Status != "uninstalled" {
		t.Errorf("uninstall results = %+v, want ripgrep uninstalled", removed)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("%s still exists after uninstall (stat err = %v)", dest, err)
	}
}

// The following cases need no network: they pin the CLI's error contract
// (exit code and JSON error document) for scripts.

func TestCLIUnknownAppFailsWithErrorCode(t *testing.T) {
	var doc errorDoc
	newPaqEnv(t).runJSON(&doc, 1, "install", "no-such-tool-e2e")
	if doc.Error.Code != "error" || doc.Error.ExitCode != 1 || !strings.Contains(doc.Error.Message, "no-such-tool-e2e") {
		t.Errorf("error doc = %+v, want code error / exit 1 naming the app", doc.Error)
	}
}

func TestCLIDestWithSeveralAppsIsUsageError(t *testing.T) {
	var doc errorDoc
	newPaqEnv(t).runJSON(&doc, 2, "install", "ripgrep", "fd", "--dest", "/tmp/x")
	if doc.Error.Code != "usage" || doc.Error.ExitCode != 2 {
		t.Errorf("error doc = %+v, want code usage / exit 2", doc.Error)
	}
}

func TestCLIUnknownFlagIsUsageError(t *testing.T) {
	_, stderr, code := newPaqEnv(t).run("install", "--no-such-flag")
	if code != 2 {
		t.Errorf("exit code = %d, want 2 (usage)\nstderr: %s", code, stderr)
	}
}

func TestCLIUninstallNotInstalledFails(t *testing.T) {
	var doc errorDoc
	newPaqEnv(t).runJSON(&doc, 1, "uninstall", "ripgrep", "--yes")
	if !strings.Contains(doc.Error.Message, "not installed") {
		t.Errorf("error doc = %+v, want a not-installed error", doc.Error)
	}
}
