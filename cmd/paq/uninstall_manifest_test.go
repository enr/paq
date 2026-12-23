package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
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
