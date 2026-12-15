package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

func TestConfirmYesNo(t *testing.T) {
	cases := []struct {
		input string
		want  bool
	}{
		{"y\n", true},
		{"Y\n", true},
		{"yes\n", true},
		{"YES\n", true},
		{"n\n", false},
		{"no\n", false},
		{"\n", false},
		{"", false},
		{"maybe\n", false},
	}

	for _, tc := range cases {
		got := confirmYesNo(strings.NewReader(tc.input), "Continue?")
		if got != tc.want {
			t.Errorf("confirmYesNo(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

// TestRunUninstallNonTTYRequiresYes verifies that in a non-interactive
// session (no TTY on stdout) runUninstall refuses to proceed without --yes,
// removing nothing, and proceeds once --yes is passed.
func TestRunUninstallNonTTYRequiresYes(t *testing.T) {
	prevIsTTY := uninstallIsTTY
	uninstallIsTTY = func() bool { return false }
	t.Cleanup(func() { uninstallIsTTY = prevIsTTY })

	dir := t.TempDir()
	withStateHome(t, dir)

	binPath := filepath.Join(t.TempDir(), "rg")
	if err := os.WriteFile(binPath, []byte("binary"), 0755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	st.Set(state.InstalledApp{Name: "rg", Version: "14.1.1", Kind: "file", Dest: binPath})
	if err := st.Save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	withFlag(t, &flagUninstallYes, false)
	withFlag(t, &flagUninstallDryRun, false)

	if err := runUninstall(uninstallCmd, []string{"rg"}); err == nil {
		t.Fatal("expected an error without --yes in a non-interactive session")
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Errorf("expected %s to survive without --yes, stat err = %v", binPath, err)
	}

	flagUninstallYes = true
	if err := runUninstall(uninstallCmd, []string{"rg"}); err != nil {
		t.Fatalf("runUninstall with --yes: %v", err)
	}
	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Errorf("expected %s to be removed, stat err = %v", binPath, err)
	}
}

// TestRunUninstallMultiApp verifies that uninstall accepts several app names
// in one invocation and removes all of them.
func TestRunUninstallMultiApp(t *testing.T) {
	dir := t.TempDir()
	withStateHome(t, dir)

	rgPath := filepath.Join(t.TempDir(), "rg")
	batPath := filepath.Join(t.TempDir(), "bat")
	for _, p := range []string{rgPath, batPath} {
		if err := os.WriteFile(p, []byte("binary"), 0755); err != nil {
			t.Fatalf("write fake binary: %v", err)
		}
	}

	st, err := state.Load()
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	st.Set(state.InstalledApp{Name: "rg", Version: "14.1.1", Kind: "file", Dest: rgPath})
	st.Set(state.InstalledApp{Name: "bat", Version: "0.24.0", Kind: "file", Dest: batPath})
	if err := st.Save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	// --yes: this test is about multi-app removal, not the confirmation flow.
	withFlag(t, &flagUninstallYes, true)
	withFlag(t, &flagUninstallDryRun, false)

	if err := runUninstall(uninstallCmd, []string{"rg", "bat"}); err != nil {
		t.Fatalf("runUninstall: %v", err)
	}

	for _, p := range []string{rgPath, batPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed, stat err = %v", p, err)
		}
	}
}

// TestRunUninstallMultiAppFailsFastOnUnknownName verifies that when one of
// several requested apps isn't installed, nothing is removed at all — not
// even the apps that were found and would have resolved successfully.
func TestRunUninstallMultiAppFailsFastOnUnknownName(t *testing.T) {
	dir := t.TempDir()
	withStateHome(t, dir)

	rgPath := filepath.Join(t.TempDir(), "rg")
	if err := os.WriteFile(rgPath, []byte("binary"), 0755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	st.Set(state.InstalledApp{Name: "rg", Version: "14.1.1", Kind: "file", Dest: rgPath})
	if err := st.Save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	withFlag(t, &flagUninstallYes, false)
	withFlag(t, &flagUninstallDryRun, false)

	err = runUninstall(uninstallCmd, []string{"rg", "not-installed-xyz"})
	if err == nil {
		t.Fatal("expected an error for the unknown second argument")
	}

	if _, statErr := os.Stat(rgPath); statErr != nil {
		t.Errorf("rg should not have been removed when a later argument is invalid, stat err = %v", statErr)
	}
}

// TestRunUninstallMetaPackageHints verifies that uninstalling a meta-package
// (never installed itself) fails with a hint naming its installed members.
func TestRunUninstallMetaPackageHints(t *testing.T) {
	withStateHome(t, t.TempDir())
	withConfigHome(t, t.TempDir())

	err := runUninstall(uninstallCmd, []string{"modern-unix"})
	var he hintError
	if !errors.As(err, &he) || !strings.Contains(he.msg, "meta-package") || !strings.Contains(he.hint, "none of its members") {
		t.Fatalf("err = %#v, want a meta-package hintError with no member installed", err)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	st.Set(state.InstalledApp{Name: "bat", Version: "0.24.0", Kind: "file", Dest: filepath.Join(t.TempDir(), "bat")})
	st.Set(state.InstalledApp{Name: "fd", Version: "10.2.0", Kind: "file", Dest: filepath.Join(t.TempDir(), "fd")})
	if err := st.Save(); err != nil {
		t.Fatalf("save state: %v", err)
	}

	err = runUninstall(uninstallCmd, []string{"modern-unix"})
	if !errors.As(err, &he) || !strings.Contains(he.hint, "`paq uninstall bat fd`") {
		t.Fatalf("err = %#v, want a hint naming only the installed members", err)
	}
}

// TestRemoveRecordFilesRefusesHomeDir verifies that a "dir" kind record whose
// Dest is the user's home directory is refused instead of being wiped out
// (e.g. a manifest typo like dest = "~").
func TestRemoveRecordFilesRefusesHomeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir reads this one on Windows
	marker := filepath.Join(home, "marker")
	if err := os.WriteFile(marker, []byte("keep me"), 0644); err != nil {
		t.Fatal(err)
	}

	rec := state.InstalledApp{Name: "oops", Version: "1.0.0", Kind: "dir", Dest: home}
	err := removeRecordFiles(rec, nil)
	if err == nil || !strings.Contains(err.Error(), "refusing to remove") {
		t.Fatalf("expected 'refusing to remove' error, got %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("home directory contents were removed: %v", err)
	}
}

// TestCheckRemovableDirRefusesRoot verifies the root-directory guard on its
// own, with a resolvable home: the two guards are independent, and folding
// them into a single case would let the root check pass by accident because
// the home lookup failed first.
func TestCheckRemovableDirRefusesRoot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := filepath.VolumeName(os.TempDir()) + string(os.PathSeparator)
	if err := checkRemovableDir(root); err == nil || !strings.Contains(err.Error(), "refusing to remove") {
		t.Fatalf("expected the root directory %q to be refused, got %v", root, err)
	}

	// A normal paq destination under the same resolvable home is accepted, so
	// the test above proves the root check and not a blanket refusal.
	if err := checkRemovableDir(filepath.Join(t.TempDir(), "opt", "jdk")); err != nil {
		t.Errorf("a regular destination should be removable, got %v", err)
	}
}

// TestCheckRemovableDirRefusesWithoutHome verifies that an unresolvable home
// directory is itself a refusal: with no HOME set (cron, systemd, `env -i`, a
// container without -e HOME) the destructive path must fail closed rather than
// skip its validation.
func TestCheckRemovableDirRefusesWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	if err := checkRemovableDir(filepath.Join(t.TempDir(), "app")); err == nil {
		t.Error("expected a refusal when the home directory cannot be resolved")
	}
}

// TestRunUninstallKeepsSharedDest reproduces a legacy inconsistent state where
// two dir records of the same app share one destination (as produced by older
// paq installing 3.9.9 then 3.9.16 into the same folder). Uninstalling one
// version must not delete the folder the surviving version still owns.
func TestRunUninstallKeepsSharedDest(t *testing.T) {
	prevIsTTY := uninstallIsTTY
	uninstallIsTTY = func() bool { return false }
	t.Cleanup(func() { uninstallIsTTY = prevIsTTY })
	withFlag(t, &flagUninstallYes, true)

	withStateHome(t, t.TempDir())

	destDir := filepath.Join(t.TempDir(), "maven")
	if err := os.MkdirAll(destDir, 0755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(destDir, "bin")
	if err := os.WriteFile(marker, []byte("mvn"), 0644); err != nil {
		t.Fatal(err)
	}

	st, _ := state.Load()
	st.Set(state.InstalledApp{Name: "maven", Version: "3.9.9", Kind: "dir", Dest: destDir})
	st.Set(state.InstalledApp{Name: "maven", Version: "3.9.16", Kind: "dir", Dest: destDir})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	if err := runUninstall(uninstallCmd, []string{"maven@3.9.9"}); err != nil {
		t.Fatalf("uninstall: %v", err)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("shared dest was deleted while 3.9.16 still owns it: %v", err)
	}
	st2, _ := state.Load()
	if _, ok := st2.Get("maven", "3.9.16"); !ok {
		t.Error("surviving version 3.9.16 should remain in state")
	}
	if _, ok := st2.Get("maven", "3.9.9"); ok {
		t.Error("uninstalled version 3.9.9 should be gone from state")
	}
}

func TestParseAppRef(t *testing.T) {
	cases := []struct {
		ref, name, version string
	}{
		{"rg", "rg", ""},
		{"rg@14.1.1", "rg", "14.1.1"},
		{"node18@20.11.0", "node18", "20.11.0"},
	}

	for _, tc := range cases {
		name, version := parseAppRef(tc.ref)
		if name != tc.name || version != tc.version {
			t.Errorf("parseAppRef(%q) = (%q, %q), want (%q, %q)", tc.ref, name, version, tc.name, tc.version)
		}
	}
}

// External dirs are reported, never removed, and only once no surviving
// installation declares them; a dir that is not on disk is not reported.
func TestRunUninstallReportsExternalDirs(t *testing.T) {
	withStateHome(t, t.TempDir())
	withFlag(t, &flagUninstallYes, true)
	withFlag(t, &flagUninstallDryRun, false)

	cache := filepath.Join(t.TempDir(), "cache")
	if err := os.MkdirAll(cache, 0755); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	st, _ := state.Load()
	for _, v := range []string{"1.0.0", "2.0.0"} {
		dest := filepath.Join(t.TempDir(), "tool-"+v)
		if err := os.MkdirAll(dest, 0755); err != nil {
			t.Fatal(err)
		}
		st.Set(state.InstalledApp{Name: "tool", Version: v, Kind: "dir", Dest: dest, ExternalDirs: []string{cache, missing}})
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	uninstall := func(arg string) ui.ActionResult {
		t.Helper()
		var err error
		out := withJSON(t, func() { err = runUninstall(uninstallCmd, []string{arg}) })
		if err != nil {
			t.Fatalf("uninstall %s: %v", arg, err)
		}
		var got []ui.ActionResult
		if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 1 {
			t.Fatalf("unexpected output %q: %v", out, err)
		}
		return got[0]
	}

	if got := uninstall("tool@1.0.0"); len(got.ExternalDirs) != 0 {
		t.Errorf("external dir still used by 2.0.0 reported as leftover: %v", got.ExternalDirs)
	}
	if got := uninstall("tool@2.0.0"); len(got.ExternalDirs) != 1 || got.ExternalDirs[0] != cache {
		t.Errorf("ExternalDirs = %v, want [%s]", got.ExternalDirs, cache)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Errorf("external dir was removed: %v", err)
	}
}

// Uninstall removes the links pointing inside the removed dest, and leaves a
// link since re-pointed to another installation.
func TestRunUninstallRemovesLinks(t *testing.T) {
	withStateHome(t, t.TempDir())
	withFlag(t, &flagUninstallYes, true)
	withFlag(t, &flagUninstallDryRun, false)
	withFlag(t, &uninstallIsTTY, func() bool { return false })

	binDir := t.TempDir()
	other := filepath.Join(t.TempDir(), "other")
	st, _ := state.Load()
	var links []string
	for _, v := range []string{"1.0.0", "2.0.0"} {
		dest := filepath.Join(t.TempDir(), "tool-"+v)
		if err := os.MkdirAll(dest, 0755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(binDir, "tool-"+v)
		target := filepath.Join(dest, "tool")
		if v == "2.0.0" {
			target = filepath.Join(other, "tool") // re-pointed since
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		links = append(links, link)
		st.Set(state.InstalledApp{Name: "tool", Version: v, Kind: "dir", Dest: dest, Links: []string{link}})
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	for _, arg := range []string{"tool@1.0.0", "tool@2.0.0"} {
		if err := runUninstall(uninstallCmd, []string{arg}); err != nil {
			t.Fatalf("uninstall %s: %v", arg, err)
		}
	}
	if _, err := os.Lstat(links[0]); !os.IsNotExist(err) {
		t.Errorf("link into the removed dest still there: %v", err)
	}
	if _, err := os.Lstat(links[1]); err != nil {
		t.Errorf("re-pointed link was removed: %v", err)
	}
}
