package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/enr/paq/internal/state"
)

func TestToolPathDir(t *testing.T) {
	withBin, noBin := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(withBin, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	for name, c := range map[string]struct {
		rec  state.InstalledApp
		want string
	}{
		"file":            {state.InstalledApp{Kind: "file", Dest: filepath.Join(binDir, "rg")}, binDir},
		"binaries":        {state.InstalledApp{Kind: "binaries", Dest: binDir}, binDir},
		"dir with bin":    {state.InstalledApp{Kind: "dir", Dest: withBin}, filepath.Join(withBin, "bin")},
		"dir without bin": {state.InstalledApp{Kind: "dir", Dest: noBin}, ""},
		"path_dir":        {state.InstalledApp{Kind: "dir", Dest: withBin, PathDir: withBin}, withBin},
		"links":           {state.InstalledApp{Kind: "dir", Dest: withBin, PathDir: withBin, Links: []string{filepath.Join(binDir, "x")}}, binDir},
	} {
		if got := toolPathDir(c.rec); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestInPathIgnoresSpelling(t *testing.T) {
	dir := t.TempDir()
	set := func(entry string) {
		t.Setenv("PATH", strings.Join([]string{t.TempDir(), entry}, string(os.PathListSeparator)))
	}
	set(dir + string(filepath.Separator))
	if !inPath(dir) {
		t.Error("trailing slash: want a match")
	}
	if inPath(filepath.Join(dir, "other")) {
		t.Error("another directory: want no match")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		set(link)
		if !inPath(dir) {
			t.Error("symlink: want a match")
		}
	}
	t.Chdir(dir)
	set(".")
	if inPath(dir) {
		t.Error("a relative entry only matches from this directory: want no match")
	}
}

// A directory install warns about its own executables' directory, even when
// the bin dir is on PATH and other tools are installed already.
func TestInstallWarnsAboutDirectoryTool(t *testing.T) {
	archive := makeTarGz(t, map[string]string{"bin/one": "x", "cli/two": "x"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(archive) }))
	defer srv.Close()
	bin, opt := t.TempDir(), t.TempDir()
	manifest := fmt.Sprintf("[defaults]\nbin = %q\nopt = %q\n", bin, opt)
	spec := "[specs.%s]\nbackend = \"url\"\nsource = %q\narchive = \"tar.gz\"\ndefault_version = \"1\"\n%s"
	manifest += fmt.Sprintf(spec, "one", srv.URL, "")
	manifest += fmt.Sprintf(spec, "two", srv.URL, "path_dir = \"cli\"\n")
	manifest += fmt.Sprintf(spec, "gone", srv.URL, "path_dir = \"nope\"\n")
	doctorEnv(t, manifest)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	run := func(args ...string) string {
		t.Helper()
		out, err := paqCommand(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("paq %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if out, want := run("install", "one"), "one: "+filepath.Join(opt, "one", "bin")+" is NOT in PATH"; !strings.Contains(out, want) {
		t.Errorf("bin/ tool: output %q, want %q", out, want)
	}
	if out := run("install", "one", "--force"); strings.Contains(out, "NOT in PATH") {
		t.Errorf("reinstall: want no warning, got %q", out)
	}
	twoDir := filepath.Join(opt, "two", "cli")
	if out := run("install", "two"); !strings.Contains(out, twoDir+" is NOT in PATH") {
		t.Errorf("path_dir tool: output %q, want a warning about %s", out, twoDir)
	}
	if out := run("install", "gone"); !strings.Contains(out, `path_dir "nope" is not a directory`) {
		t.Errorf("missing path_dir: output %q, want a warning", out)
	}

	// doctor keeps listing them, as information that --strict lets pass.
	var report doctorReport
	out, _ := paqCommand("doctor", "--json").Output()
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range report.Checks {
		if c.Name == "tools_path" {
			found = c.Status == "info" && len(c.Details) == 3 && strings.Contains(strings.Join(c.Details, "\n"), "two → "+twoDir)
		}
	}
	if !found {
		t.Errorf("doctor checks = %+v, want an info row listing the 3 tools", report.Checks)
	}
}

// An upgrade to a versioned destination moves the executables elsewhere.
func TestWarnNewPathDirs(t *testing.T) {
	doctorEnv(t, "")
	record := func(version string) {
		dest := filepath.Join(t.TempDir(), "tool-"+version)
		if err := os.MkdirAll(filepath.Join(dest, "bin"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := state.Update(func(st *state.State) error {
			st.Set(state.InstalledApp{Name: "tool", Version: version, Kind: "dir", Dest: dest})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("1")
	if out := captureStderr(t, func() { _ = warnNewPathDirs(func() error { record("2"); return nil }) }); !strings.Contains(out, "tool-2") || strings.Contains(out, "tool-1") {
		t.Errorf("stderr = %q, want a warning about tool-2 only", out)
	}
}

// captureStderr returns what fn writes to stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	fn()
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
