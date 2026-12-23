package state

import (
	"fmt"
	"github.com/enr/paq/internal/filelock"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStateLoadSaveRoundtrip(t *testing.T) {
	// Override the path using XDG_STATE_HOME
	dir := t.TempDir()
	setStateHome(t, dir)

	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Packages) != 0 {
		t.Error("expected empty state on first load")
	}

	s.Set(InstalledApp{
		Name:        "rg",
		Version:     "14.1.1",
		Kind:        "file",
		Dest:        "/home/u/bin/rg",
		Source:      "https://example.com/rg.tar.gz",
		SHA256:      "abc123",
		InstalledAt: time.Now().UTC().Truncate(time.Second),
	})

	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	// Verify that the file exists.
	path := filepath.Join(dir, "paq", "state.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file not found: %v", err)
	}

	// Reload and verify.
	s2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := s2.Get("rg", "14.1.1")
	if !ok {
		t.Fatal("rg not found after reload")
	}
	if rec.Kind != "file" {
		t.Errorf("kind = %q, want file", rec.Kind)
	}

	// Delete (versione specifica)
	if n := s2.Delete("rg", "14.1.1"); n != 1 {
		t.Errorf("Delete removed %d, want 1", n)
	}
	if err := s2.Save(); err != nil {
		t.Fatal(err)
	}

	s3, _ := Load()
	if _, ok := s3.Get("rg", "14.1.1"); ok {
		t.Error("rg should have been deleted")
	}
}

// TestSaveOrdersRecordsDeterministically verifies that Save writes the records
// sorted by name then version, whatever order they were added in: the state
// file is diffed and inspected by hand, so a stable order is part of its
// contract rather than an implementation detail.
func TestSaveOrdersRecordsDeterministically(t *testing.T) {
	setStateHome(t, t.TempDir())

	s := emptyState()
	for _, rec := range []InstalledApp{
		{Name: "rg", Version: "14.1.1", Kind: "file", Dest: "/bin/rg"},
		{Name: "bat", Version: "0.24.0", Kind: "file", Dest: "/bin/bat"},
		{Name: "jdk", Version: "21.0.2", Kind: "dir", Dest: "/opt/jdk-21"},
		{Name: "jdk", Version: "8.0.1", Kind: "dir", Dest: "/opt/jdk-8"},
	} {
		s.Set(rec)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, rec := range got.Packages {
		order = append(order, rec.Name+"@"+rec.Version)
	}
	want := []string{"bat@0.24.0", "jdk@21.0.2", "jdk@8.0.1", "rg@14.1.1"}
	if !slices.Equal(order, want) {
		t.Errorf("saved order = %v, want %v", order, want)
	}

	if got.Schema != schemaVersion {
		t.Errorf("Schema = %d, want %d: Save must stamp the current schema version", got.Schema, schemaVersion)
	}
}

// TestConcurrentUpdate verifies that parallel Update calls do not lose records.
func TestConcurrentUpdate(t *testing.T) {
	dir := t.TempDir()
	setStateHome(t, dir)

	const n = 10
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		i := i
		go func() {
			defer wg.Done()
			err := Update(func(st *State) error {
				st.Set(InstalledApp{
					Name:    fmt.Sprintf("app%d", i),
					Version: "1.0.0",
					Kind:    "file",
					Dest:    fmt.Sprintf("/usr/bin/app%d", i),
				})
				return nil
			})
			if err != nil {
				t.Errorf("Update error: %v", err)
			}
		}()
	}
	wg.Wait()

	st, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Packages) != n {
		t.Errorf("got %d packages, want %d — concurrent Update lost records", len(st.Packages), n)
	}
}

// TestLoadFailsWhenStatePathIsUnknown verifies that Load reports the error
// instead of returning an empty state: a silent empty state makes the install
// run to completion and only fail at the final Save, leaving files on disk
// that no record tracks.
func TestLoadFailsWhenStatePathIsUnknown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("LOCALAPPDATA", "")

	if _, err := Load(); err == nil {
		t.Fatal("expected an error when the state path cannot be resolved")
	}
}

// TestUpdateFailsWhenLockedByAnotherProcess verifies that a pre-existing lock
// file owned by a live process (simulating another paq process holding it)
// makes Update fail after the timeout with a message naming the lock file.
func TestUpdateFailsWhenLockedByAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	setStateHome(t, dir)

	prevInterval, prevTimeout := filelock.RetryInterval, filelock.Timeout
	filelock.RetryInterval = 5 * time.Millisecond
	filelock.Timeout = 50 * time.Millisecond
	t.Cleanup(func() { filelock.RetryInterval, filelock.Timeout = prevInterval, prevTimeout })

	path, err := StatePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	// A PID that is certainly alive: this very test process.
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0644); err != nil {
		t.Fatal(err)
	}

	err = Update(func(st *State) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "locked by another paq process") {
		t.Fatalf("expected lock error, got %v", err)
	}
	if !strings.Contains(err.Error(), lockPath) {
		t.Errorf("error = %q, want it to name the lock file %q", err, lockPath)
	}
}

// TestUpdateReclaimsStaleLock verifies that a lock file left behind by a
// process that no longer exists (killed before its cleanup could run) is
// removed instead of blocking every later state-mutating command.
func TestUpdateReclaimsStaleLock(t *testing.T) {
	dir := t.TempDir()
	setStateHome(t, dir)

	path, err := StatePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	if err := os.WriteFile(lockPath, []byte(fmt.Sprintf("%d\n", exitedPID(t))), 0644); err != nil {
		t.Fatal(err)
	}

	if err := Update(func(st *State) error {
		st.Set(InstalledApp{Name: "rg", Version: "1.0.0", Kind: "file", Dest: "/bin/rg"})
		return nil
	}); err != nil {
		t.Fatalf("Update should have reclaimed the stale lock, got %v", err)
	}

	st, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Get("rg", "1.0.0"); !ok {
		t.Error("the record was not saved after reclaiming the stale lock")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("lock file should have been removed, stat err = %v", err)
	}
}

// exitedPID returns the PID of a process that has already exited (and been
// reaped), so it is guaranteed not to belong to a live process.
func exitedPID(t *testing.T) int {
	t.Helper()
	// Re-run the test binary with a filter that matches no test: it exits
	// immediately, and Run waits for it, so the PID is free afterwards.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run helper process: %v", err)
	}
	return cmd.Process.Pid
}

// TestUpdateLeavesNoLockFileOnSuccess verifies the happy path removes the
// lock file it created.
func TestUpdateLeavesNoLockFileOnSuccess(t *testing.T) {
	dir := t.TempDir()
	setStateHome(t, dir)

	if err := Update(func(st *State) error {
		st.Set(InstalledApp{Name: "rg", Version: "1.0.0", Kind: "file", Dest: "/bin/rg"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	path, err := StatePath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".lock"); !os.IsNotExist(err) {
		t.Errorf("lock file should have been removed, stat err = %v", err)
	}
}

func TestMultipleVersionsCoexist(t *testing.T) {
	dir := t.TempDir()
	setStateHome(t, dir)

	s, _ := Load()
	s.Set(InstalledApp{Name: "jdk", Version: "21.0.2", Kind: "dir", Dest: "/opt/jdk-21.0.2"})
	s.Set(InstalledApp{Name: "jdk", Version: "26", Kind: "dir", Dest: "/opt/jdk-26"})

	if len(s.Packages) != 2 {
		t.Fatalf("expected 2 packages, got %d", len(s.Packages))
	}

	byName := s.ByName("jdk")
	if len(byName) != 2 {
		t.Errorf("ByName(jdk) = %d, want 2", len(byName))
	}

	// Upsert: reinstalling the same version does not duplicate
	s.Set(InstalledApp{Name: "jdk", Version: "21.0.2", Kind: "dir", Dest: "/opt/jdk-21.0.2", SHA256: "new"})
	if len(s.Packages) != 2 {
		t.Errorf("after upsert: expected 2 packages, got %d", len(s.Packages))
	}
	if rec, _ := s.Get("jdk", "21.0.2"); rec.SHA256 != "new" {
		t.Errorf("upsert did not replace record")
	}

	// Delete with no version removes all versions.
	if n := s.Delete("jdk", ""); n != 2 {
		t.Errorf("Delete all removed %d, want 2", n)
	}
	if len(s.Packages) != 0 {
		t.Errorf("expected 0 packages after delete-all, got %d", len(s.Packages))
	}
}

// TestRecordSupersedesSameDest verifies that installing a new version of a
// dir/file app to the same (version-independent) destination replaces the
// previous version's record instead of leaving a phantom duplicate.
func TestRecordSupersedesSameDest(t *testing.T) {
	s := &State{Packages: []InstalledApp{}}

	s.Record(InstalledApp{Name: "maven", Version: "3.9.9", Kind: "dir", Dest: "C:/opt/maven"})
	s.Record(InstalledApp{Name: "maven", Version: "3.9.16", Kind: "dir", Dest: "C:/opt/maven"})

	if len(s.Packages) != 1 {
		t.Fatalf("expected 1 package after re-install to same dest, got %d: %+v", len(s.Packages), s.Packages)
	}
	if rec := s.Packages[0]; rec.Version != "3.9.16" {
		t.Errorf("kept version = %q, want 3.9.16 (the new install)", rec.Version)
	}
}

// TestRecordKeepsVersionSpecificDests verifies that side-by-side versions
// installed to different destinations both survive.
func TestRecordKeepsVersionSpecificDests(t *testing.T) {
	s := &State{Packages: []InstalledApp{}}

	s.Record(InstalledApp{Name: "jdk", Version: "21", Kind: "dir", Dest: "/opt/jdk-21"})
	s.Record(InstalledApp{Name: "jdk", Version: "26", Kind: "dir", Dest: "/opt/jdk-26"})

	if len(s.Packages) != 2 {
		t.Fatalf("expected 2 packages (distinct dests), got %d", len(s.Packages))
	}
}

// TestRecordSupersedesSharedBinaries verifies that for a "binaries" install
// (whose Dest is a shared bin dir) supersession is decided by the installed
// files, so a new version replaces the old one but unrelated apps in the same
// bin dir are untouched.
func TestRecordSupersedesSharedBinaries(t *testing.T) {
	s := &State{Packages: []InstalledApp{}}

	s.Record(InstalledApp{Name: "bat", Version: "0.24.0", Kind: "binaries", Dest: "/bin", Files: []string{"/bin/bat"}})
	s.Record(InstalledApp{Name: "rg", Version: "14.0.0", Kind: "binaries", Dest: "/bin", Files: []string{"/bin/rg"}})
	s.Record(InstalledApp{Name: "rg", Version: "14.1.0", Kind: "binaries", Dest: "/bin", Files: []string{"/bin/rg"}})

	if len(s.Packages) != 2 {
		t.Fatalf("expected 2 packages (bat + newest rg), got %d: %+v", len(s.Packages), s.Packages)
	}
	if _, ok := s.Get("bat", "0.24.0"); !ok {
		t.Error("bat should be untouched by rg re-install in the same bin dir")
	}
	if _, ok := s.Get("rg", "14.1.0"); !ok {
		t.Error("newest rg should be present")
	}
	if _, ok := s.Get("rg", "14.0.0"); ok {
		t.Error("old rg version should have been superseded")
	}
}

func TestMissingPaths(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "present")
	if err := os.WriteFile(present, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(dir, "absent")

	t.Run("file kind present", func(t *testing.T) {
		rec := InstalledApp{Name: "a", Kind: "file", Dest: present}
		if got := rec.MissingPaths(); len(got) != 0 {
			t.Errorf("MissingPaths = %v, want none", got)
		}
	})

	t.Run("file kind gone", func(t *testing.T) {
		rec := InstalledApp{Name: "a", Kind: "file", Dest: absent}
		if got := rec.MissingPaths(); len(got) != 1 || got[0] != absent {
			t.Errorf("MissingPaths = %v, want [%s]", got, absent)
		}
	})

	t.Run("dir kind uses dest", func(t *testing.T) {
		rec := InstalledApp{Name: "a", Kind: "dir", Dest: dir}
		if got := rec.MissingPaths(); len(got) != 0 {
			t.Errorf("MissingPaths = %v, want none for an existing directory", got)
		}
	})

	// A "binaries" record owns every file it installed, not its (shared) dest,
	// so losing one of them is drift even though the bin dir still exists.
	t.Run("binaries kind reports each missing file", func(t *testing.T) {
		rec := InstalledApp{Name: "a", Kind: "binaries", Dest: dir, Files: []string{present, absent}}
		got := rec.MissingPaths()
		if len(got) != 1 || got[0] != absent {
			t.Errorf("MissingPaths = %v, want [%s]", got, absent)
		}
	})
}

// setStateHome points StatePath at dir on every OS: XDG_STATE_HOME is ignored
// on Windows, where paq reads %LOCALAPPDATA% instead.
func setStateHome(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
}

// TestStatePathOverride verifies local mode's override wins over the
// XDG/LOCALAPPDATA-derived path.
func TestStatePathOverride(t *testing.T) {
	saved := PathOverride
	t.Cleanup(func() { PathOverride = saved })
	setStateHome(t, t.TempDir())

	PathOverride = filepath.Join(t.TempDir(), ".paq", "state.json")
	if got, err := StatePath(); err != nil || got != PathOverride {
		t.Errorf("StatePath() = %q, %v, want %q", got, err, PathOverride)
	}
}
