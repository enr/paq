package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

// binariesInstall records a "binaries" install of tool 1.0.0 with two files
// on disk, and returns their paths.
func binariesInstall(t *testing.T) []string {
	t.Helper()
	withStateHome(t, t.TempDir())
	dir := t.TempDir()
	files := []string{filepath.Join(dir, "tool"), filepath.Join(dir, "tool-helper")}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Set(state.InstalledApp{Name: "tool", Version: "1.0.0", Kind: "binaries", Dest: dir, Files: files})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	return files
}

// assertStillInstalled fails unless every file exists and tool 1.0.0 is
// still recorded in state.
func assertStillInstalled(t *testing.T, files []string) {
	t.Helper()
	for _, f := range files {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s removed: %v", f, err)
		}
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Get("tool", "1.0.0"); !ok {
		t.Error("tool 1.0.0 dropped from state")
	}
}

// withStdin makes os.Stdin read input for the rest of the test.
func withStdin(t *testing.T, input string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	w.Close()
	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = orig; r.Close() })
}

// TestRunUninstallDryRunListsTargetsAndRemovesNothing: --dry-run prints every
// record and file it would remove, and leaves files and state untouched.
func TestRunUninstallDryRunListsTargetsAndRemovesNothing(t *testing.T) {
	files := binariesInstall(t)
	withFlag(t, &flagUninstallDryRun, true)
	withFlag(t, &flagUninstallYes, false)

	out := captureStdout(t, func() {
		if err := runUninstall(uninstallCmd, []string{"tool"}); err != nil {
			t.Errorf("runUninstall --dry-run: %v", err)
		}
	})
	for _, want := range append([]string{"dry-run: would remove:", "tool 1.0.0"}, files...) {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want it to contain %q", out, want)
		}
	}
	assertStillInstalled(t, files)
}

// TestRunUninstallDryRunJSON: with --json, --dry-run reports each target as
// "would_uninstall" and still removes nothing.
func TestRunUninstallDryRunJSON(t *testing.T) {
	files := binariesInstall(t)
	withFlag(t, &flagUninstallDryRun, true)

	out := withJSON(t, func() {
		if err := runUninstall(uninstallCmd, []string{"tool"}); err != nil {
			t.Errorf("runUninstall --dry-run --json: %v", err)
		}
	})
	var results []ui.ActionResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("stdout is not a JSON results array: %v\n%s", err, out)
	}
	if len(results) != 1 || results[0].Name != "tool" || results[0].Status != "would_uninstall" || results[0].Version != "1.0.0" {
		t.Errorf("results = %+v, want tool 1.0.0 would_uninstall", results)
	}
	assertStillInstalled(t, files)
}

// TestRunUninstallInteractiveConfirmation: in a terminal without --yes, the
// targets are listed and only an explicit "y" removes them.
func TestRunUninstallInteractiveConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		answer      string
		wantRemoved bool
	}{
		{"no", "n\n", false},
		{"empty answer defaults to no", "\n", false},
		{"yes", "y\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := binariesInstall(t)
			withFlag(t, &flagUninstallDryRun, false)
			withFlag(t, &flagUninstallYes, false)
			withFlag(t, &uninstallIsTTY, func() bool { return true })
			withStdin(t, tc.answer)

			out := captureStdout(t, func() {
				if err := runUninstall(uninstallCmd, []string{"tool"}); err != nil {
					t.Errorf("runUninstall: %v", err)
				}
			})
			if !strings.Contains(out, "This will remove:") || !strings.Contains(out, files[0]) {
				t.Errorf("output = %q, want the targets listed before the prompt", out)
			}
			if !tc.wantRemoved {
				assertStillInstalled(t, files)
				return
			}
			for _, f := range files {
				if _, err := os.Stat(f); !os.IsNotExist(err) {
					t.Errorf("%s not removed after confirming (stat err = %v)", f, err)
				}
			}
		})
	}
}
