package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// replaceFixture writes the running binary ("old") and the downloaded one
// ("new") in a temp dir and returns their paths.
func replaceFixture(t *testing.T) (dir, exePath, newBinary string) {
	t.Helper()
	dir = t.TempDir()
	exePath = filepath.Join(dir, "paq")
	newBinary = filepath.Join(t.TempDir(), "paq-new")
	if err := os.WriteFile(exePath, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBinary, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, exePath, newBinary
}

// assertNoLeftovers fails if replaceExecutable left its temp file or the
// ".old" backup next to the executable.
func assertNoLeftovers(t *testing.T, dir, exePath string) {
	t.Helper()
	temps, err := filepath.Glob(filepath.Join(dir, ".paq-update-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) > 0 {
		t.Errorf("temp files left behind: %v", temps)
	}
	if _, err := os.Stat(exePath + ".old"); !os.IsNotExist(err) {
		t.Errorf("backup %s.old left behind (stat err = %v)", exePath, err)
	}
}

func assertExeContent(t *testing.T, exePath, want string) {
	t.Helper()
	data, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read executable: %v", err)
	}
	if string(data) != want {
		t.Errorf("executable content = %q, want %q", data, want)
	}
}

func TestReplaceExecutableInstallsNewBinary(t *testing.T) {
	dir, exePath, newBinary := replaceFixture(t)

	if err := replaceExecutable(exePath, newBinary); err != nil {
		t.Fatalf("replaceExecutable: %v", err)
	}
	assertExeContent(t, exePath, "new")
	if runtime.GOOS != "windows" {
		info, err := os.Stat(exePath)
		if err != nil {
			t.Fatal(err)
		}
		// The download is 0644: without the chmod the updated paq could not run.
		if got := info.Mode().Perm(); got != 0o755 {
			t.Errorf("executable mode = %v, want 0755", got)
		}
	}
	assertNoLeftovers(t, dir, exePath)
}

// TestReplaceExecutableMissingDownloadKeepsOldBinary: a failure before the
// rename leaves the running binary untouched and cleans up after itself.
func TestReplaceExecutableMissingDownloadKeepsOldBinary(t *testing.T) {
	dir, exePath, _ := replaceFixture(t)

	if err := replaceExecutable(exePath, filepath.Join(dir, "does-not-exist")); err == nil {
		t.Fatal("expected an error for a missing downloaded binary")
	}
	assertExeContent(t, exePath, "old")
	assertNoLeftovers(t, dir, exePath)
}

// TestReplaceExecutableUnwritableDirFails: when no temp file can be created
// next to the executable, the error says so and nothing is written.
func TestReplaceExecutableUnwritableDirFails(t *testing.T) {
	_, _, newBinary := replaceFixture(t)
	exePath := filepath.Join(t.TempDir(), "missing-dir", "paq")

	if err := replaceExecutable(exePath, newBinary); err == nil {
		t.Fatal("expected an error when the executable's directory does not exist")
	}
	if _, err := os.Stat(exePath); !os.IsNotExist(err) {
		t.Errorf("executable created despite the failure (stat err = %v)", err)
	}
}

// TestReplaceExecutableFallsBackToMovingOldAside covers the path taken when
// the direct rename over the executable fails (a running binary on some
// platforms): the old one is moved to ".old", the new one put in place, and
// the backup removed. A directory at exePath makes the direct rename fail on
// Unix; Windows renames differ, so the case only runs elsewhere.
func TestReplaceExecutableFallsBackToMovingOldAside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rename-over-directory semantics differ on Windows")
	}
	dir := t.TempDir()
	exePath := filepath.Join(dir, "paq")
	if err := os.Mkdir(exePath, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, newBinary := replaceFixture(t)

	if err := replaceExecutable(exePath, newBinary); err != nil {
		t.Fatalf("replaceExecutable: %v", err)
	}
	assertExeContent(t, exePath, "new")
	assertNoLeftovers(t, dir, exePath)
}

// TestReplaceExecutableFailedReplaceCleansTempFile: when neither the direct
// rename nor moving the old binary aside works, the error is returned, the
// old binary is left where it was, and the temp copy of the new one does not
// pile up next to the executable. A directory at exePath plus a non-empty one
// at exePath.old makes both renames fail on Unix.
func TestReplaceExecutableFailedReplaceCleansTempFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rename-over-directory semantics differ on Windows")
	}
	dir := t.TempDir()
	exePath := filepath.Join(dir, "paq")
	if err := os.Mkdir(exePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(exePath+".old", "occupied"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, newBinary := replaceFixture(t)

	if err := replaceExecutable(exePath, newBinary); err == nil {
		t.Fatal("expected an error when the executable cannot be replaced")
	}
	if info, err := os.Stat(exePath); err != nil || !info.IsDir() {
		t.Errorf("original at %s was moved or removed (stat err = %v)", exePath, err)
	}
	temps, err := filepath.Glob(filepath.Join(dir, ".paq-update-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) > 0 {
		t.Errorf("temp files left behind: %v", temps)
	}
}
