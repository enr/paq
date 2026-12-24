package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

// manifestInstall writes manifest and a lock entry for tool, and records the
// given versions of tool as installed. It returns the manifest's path.
func manifestInstall(t *testing.T, manifest string, versions ...string) string {
	t.Helper()
	doctorEnv(t, manifest)
	withFlag(t, &flagUninstallYes, true)
	withFlag(t, &flagUninstallDryRun, false)
	withFlag(t, &flagUninstallNoSave, false)
	if err := config.WriteLockEntry("tool", config.LockEntry{Version: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range versions {
		dest := filepath.Join(dir, "tool-"+v)
		if err := os.WriteFile(dest, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		st.Set(state.InstalledApp{Name: "tool", Version: v, Kind: "file", Dest: dest})
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	path, err := config.UserManifestPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

const toolManifest = "[apps.other]\nuse = \"jq\"\n\n[apps.tool]\nuse = \"jq\"\nversion = \"latest\"\n"

func isLocked(t *testing.T) bool {
	t.Helper()
	lock, err := config.LoadLock()
	if err != nil {
		t.Fatal(err)
	}
	_, ok := lock.Apps["tool"]
	return ok
}

func TestRunUninstallRemovesManifestAndLockEntries(t *testing.T) {
	path := manifestInstall(t, toolManifest, "2.0.0")
	if err := runUninstall(uninstallCmd, []string{"tool"}); err != nil {
		t.Fatal(err)
	}
	if got := readManifest(t, path); strings.Contains(got, "apps.tool") || !strings.Contains(got, "apps.other") {
		t.Errorf("manifest = %q, want only apps.other", got)
	}
	if isLocked(t) {
		t.Error("lock entry still there")
	}
}

func TestRunUninstallKeepsManifestEntry(t *testing.T) {
	cases := []struct {
		name     string
		versions []string
		arg      string
		flag     *bool
	}{
		{"--no-save", []string{"2.0.0"}, "tool", &flagUninstallNoSave},
		{"--dry-run", []string{"2.0.0"}, "tool", &flagUninstallDryRun},
		{"another version left", []string{"1.0.0", "2.0.0"}, "tool@1.0.0", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := manifestInstall(t, toolManifest, c.versions...)
			if c.flag != nil {
				withFlag(t, c.flag, true)
			}
			if err := runUninstall(uninstallCmd, []string{c.arg}); err != nil {
				t.Fatal(err)
			}
			if got := readManifest(t, path); got != toolManifest {
				t.Errorf("manifest changed: %q", got)
			}
			if !isLocked(t) {
				t.Error("lock entry removed")
			}
		})
	}
}

func TestRunUninstallBrokenManifestRemovesNothing(t *testing.T) {
	path := manifestInstall(t, toolManifest, "2.0.0")
	if err := os.WriteFile(path, []byte("[apps.tool\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runUninstall(uninstallCmd, []string{"tool"}); err == nil {
		t.Fatal("uninstall succeeded with an unreadable manifest")
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ByName("tool")) != 1 {
		t.Error("tool was uninstalled")
	}
}

// BUG-04: a tool that can't be removed must not leave the state claiming the
// ones already deleted, nor stop the others.
func TestRunUninstallRecordsEachRemoval(t *testing.T) {
	doctorEnv(t, "[apps.a]\nuse = \"jq\"\n\n[apps.b]\nuse = \"jq\"\n\n[apps.c]\nuse = \"jq\"\n")
	withFlag(t, &flagUninstallYes, true)
	dir := t.TempDir()
	if err := state.Update(func(st *state.State) error {
		for _, name := range []string{"a", "b", "c"} {
			dest := filepath.Join(dir, name)
			if name == "b" { // a non-empty directory: os.Remove fails on it
				if err := os.MkdirAll(filepath.Join(dest, "sub"), 0o755); err != nil {
					return err
				}
			} else if err := os.WriteFile(dest, nil, 0o755); err != nil {
				return err
			}
			st.Set(state.InstalledApp{Name: name, Version: "1.0.0", Kind: "file", Dest: dest})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	out := withJSON(t, func() {
		if err := runUninstall(uninstallCmd, []string{"a", "b", "c"}); err == nil || !strings.Contains(err.Error(), "uninstall b 1.0.0") {
			t.Errorf("err = %v, want the failure of b", err)
		}
	})

	var results []ui.ActionResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 || results[0].Status != "uninstalled" || results[1].Status != "failed" || results[1].Error == "" || results[2].Status != "uninstalled" {
		t.Errorf("results = %+v", results)
	}
	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Packages) != 1 || st.Packages[0].Name != "b" {
		t.Errorf("state = %+v, want only b left", st.Packages)
	}
	cfg, err := config.LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Apps["b"]; !ok || len(cfg.Apps) != 1 {
		t.Errorf("manifest apps = %v, want only b left", cfg.Apps)
	}
}
