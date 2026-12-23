package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enr/paq/internal/ui"
)

// installServer serves "<name>-1.0.0.tar.gz" (holding a single file named
// after the tool) and its "SHA256SUMS" for each of names, so a recipe pointing
// at it installs fully offline. downloads counts archive requests; with
// broken set, every archive request answers 404.
type installServer struct {
	url       string
	downloads atomic.Int32
	broken    atomic.Bool
}

func newInstallServer(t *testing.T, names ...string) *installServer {
	t.Helper()
	s := &installServer{}
	archives := map[string][]byte{}
	var sums strings.Builder
	for _, name := range names {
		asset := name + "-1.0.0.tar.gz"
		archives["/"+asset] = makeTarGz(t, map[string]string{name: "binary of " + name})
		sum := sha256.Sum256(archives["/"+asset])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS" {
			w.Write([]byte(sums.String()))
			return
		}
		data, ok := archives[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		s.downloads.Add(1)
		if s.broken.Load() {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

// installEnv isolates config, state and cache, and writes a user manifest
// with no apps and one url-backend recipe per name, pointing at srv and
// installing into the returned bin dir. verified adds the SHA256SUMS check.
// It returns the bin dir and the manifest path.
func installEnv(t *testing.T, srv *installServer, verified bool, names ...string) (binDir, manifest string) {
	t.Helper()
	binDir = t.TempDir()
	var b strings.Builder
	fmt.Fprintf(&b, "[defaults]\nbin = %q\n", filepath.ToSlash(binDir))
	for _, name := range names {
		fmt.Fprintf(&b, "\n[specs.%s]\nbackend = \"url\"\nsource = %q\narchive = \"tar.gz\"\nextract = %q\ndefault_version = \"1.0.0\"\n",
			name, srv.url+"/"+name+"-{{version}}.tar.gz", name)
		if verified {
			fmt.Fprintf(&b, "[specs.%s.verify]\nsha256_url = %q\n", name, srv.url+"/SHA256SUMS")
		}
	}
	doctorEnv(t, b.String())
	withFlag(t, &flagInstallForce, false)
	withFlag(t, &flagInstallNoSave, false)
	withFlag(t, &flagInstallDryRun, false)
	withFlag(t, &flagInstallDest, "")
	withFlag(t, &flagInstallRequireVerify, false)
	t.Setenv("PAQ_REQUIRE_VERIFY", "")
	return binDir, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "paq", "config.toml")
}

// runInstallJSON runs `paq install --json args...` and decodes its results.
func runInstallJSON(t *testing.T, args ...string) ([]ui.ActionResult, error) {
	t.Helper()
	var runErr error
	out := withJSON(t, func() { runErr = runInstall(cmdWithContext(), args) })
	var results []ui.ActionResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("stdout is not a JSON results array: %v\n%s", err, out)
	}
	return results, runErr
}

func readManifest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	return string(data)
}

func assertInstalled(t *testing.T, binDir, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(binDir, name))
	if err != nil {
		t.Fatalf("%s not installed: %v", name, err)
	}
	if want := "binary of " + name; string(data) != want {
		t.Errorf("%s content = %q, want %q", name, data, want)
	}
}

// TestRunInstallSingleAppInstallsAndRecordsIt: `paq install tool` for a tool
// not yet in the manifest downloads it, reports it as installed, and records
// it in the manifest.
func TestRunInstallSingleAppInstallsAndRecordsIt(t *testing.T) {
	srv := newInstallServer(t, "tool")
	binDir, manifest := installEnv(t, srv, true, "tool")

	results, err := runInstallJSON(t, "tool")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(results) != 1 || results[0].Name != "tool" || results[0].Status != "installed" || results[0].Version != "1.0.0" {
		t.Errorf("results = %+v, want one installed tool at 1.0.0", results)
	}
	assertInstalled(t, binDir, "tool")
	if m := readManifest(t, manifest); !strings.Contains(m, "[apps.tool]") {
		t.Errorf("manifest has no [apps.tool] entry:\n%s", m)
	}
}

// TestRunInstallSecondRunReportsAlreadyInstalled: re-running the same install
// downloads nothing and reports the app as already installed.
func TestRunInstallSecondRunReportsAlreadyInstalled(t *testing.T) {
	srv := newInstallServer(t, "tool")
	installEnv(t, srv, true, "tool")

	if _, err := runInstallJSON(t, "tool"); err != nil {
		t.Fatalf("first install: %v", err)
	}
	results, err := runInstallJSON(t, "tool")
	if err != nil {
		t.Fatalf("second install: %v", err)
	}
	if len(results) != 1 || results[0].Status != "already_installed" {
		t.Errorf("results = %+v, want status already_installed", results)
	}
	if got := srv.downloads.Load(); got != 1 {
		t.Errorf("archive downloaded %d times, want 1", got)
	}
}

// TestRunInstallFailedInstallLeavesManifestUntouched: when the download
// fails, the error is reported in the JSON result and the tool is not added
// to the manifest.
func TestRunInstallFailedInstallLeavesManifestUntouched(t *testing.T) {
	srv := newInstallServer(t, "tool")
	srv.broken.Store(true)
	_, manifest := installEnv(t, srv, true, "tool")
	before := readManifest(t, manifest)

	results, err := runInstallJSON(t, "tool")
	if err == nil {
		t.Fatal("expected the install to fail")
	}
	if len(results) != 1 || results[0].Status != "failed" || results[0].Error == "" {
		t.Errorf("results = %+v, want one failed result with its error", results)
	}
	if after := readManifest(t, manifest); after != before {
		t.Errorf("manifest changed by a failed install:\n%s", after)
	}
}

// TestRunInstallNoSaveDoesNotRecordTheApp: --no-save installs the tool but
// leaves the manifest as it was.
func TestRunInstallNoSaveDoesNotRecordTheApp(t *testing.T) {
	srv := newInstallServer(t, "tool")
	binDir, manifest := installEnv(t, srv, true, "tool")
	withFlag(t, &flagInstallNoSave, true)
	before := readManifest(t, manifest)

	if _, err := runInstallJSON(t, "tool"); err != nil {
		t.Fatalf("install: %v", err)
	}
	assertInstalled(t, binDir, "tool")
	if after := readManifest(t, manifest); after != before {
		t.Errorf("manifest changed with --no-save:\n%s", after)
	}
}

// TestRunInstallMultipleAppsInstallsAndRecordsEach: several apps go through
// the parallel path; each is installed, reported (sorted by name) and
// recorded in the manifest.
func TestRunInstallMultipleAppsInstallsAndRecordsEach(t *testing.T) {
	srv := newInstallServer(t, "zeta", "alpha")
	binDir, manifest := installEnv(t, srv, true, "zeta", "alpha")

	results, err := runInstallJSON(t, "zeta", "alpha")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(results) != 2 || results[0].Name != "alpha" || results[1].Name != "zeta" {
		t.Fatalf("results = %+v, want alpha then zeta", results)
	}
	for _, r := range results {
		if r.Status != "installed" {
			t.Errorf("%s status = %q, want installed", r.Name, r.Status)
		}
		assertInstalled(t, binDir, r.Name)
	}
	m := readManifest(t, manifest)
	for _, entry := range []string{"[apps.alpha]", "[apps.zeta]"} {
		if !strings.Contains(m, entry) {
			t.Errorf("manifest has no %s entry:\n%s", entry, m)
		}
	}
}

// TestRunInstallMultipleAppsRecordsOnlySuccesses: in the parallel path a
// failing app does not stop the others, and only the apps that installed
// are recorded in the manifest.
func TestRunInstallMultipleAppsRecordsOnlySuccesses(t *testing.T) {
	good := newInstallServer(t, "good")
	bad := newInstallServer(t, "bad")
	bad.broken.Store(true)
	binDir, manifest := installEnv(t, good, true, "good")
	// Append a second recipe served by the broken server.
	f, err := os.OpenFile(manifest, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(f, "\n[specs.bad]\nbackend = \"url\"\nsource = %q\narchive = \"tar.gz\"\nextract = \"bad\"\ndefault_version = \"1.0.0\"\n", bad.url+"/bad-{{version}}.tar.gz")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	results, err := runInstallJSON(t, "good", "bad")
	if err == nil || !strings.Contains(err.Error(), "1 installed, 1 failed") {
		t.Fatalf("err = %v, want a summary of 1 installed, 1 failed", err)
	}
	if len(results) != 2 || results[0].Name != "bad" || results[0].Status != "failed" || results[1].Status != "installed" {
		t.Errorf("results = %+v, want bad failed and good installed", results)
	}
	assertInstalled(t, binDir, "good")
	m := readManifest(t, manifest)
	if !strings.Contains(m, "[apps.good]") || strings.Contains(m, "[apps.bad]") {
		t.Errorf("manifest = \n%s\nwant [apps.good] recorded and no [apps.bad]", m)
	}
}

// TestRunInstallRequireVerifyRejectsUnverifiedRecipe: --require-verify reaches
// the pipeline in both the single-app and the parallel path, so a recipe with
// no checksum or signature is refused before anything is downloaded.
func TestRunInstallRequireVerifyRejectsUnverifiedRecipe(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"single app", []string{"tool"}},
		{"parallel", []string{"tool", "other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newInstallServer(t, "tool", "other")
			binDir, _ := installEnv(t, srv, false, "tool", "other")
			withFlag(t, &flagInstallRequireVerify, true)

			results, err := runInstallJSON(t, tc.args...)
			if err == nil {
				t.Fatal("expected the unverified install to be refused")
			}
			for _, r := range results {
				if r.Status != "failed" {
					t.Errorf("%s status = %q, want failed", r.Name, r.Status)
				}
			}
			if got := srv.downloads.Load(); got != 0 {
				t.Errorf("archive downloaded %d times, want 0", got)
			}
			if _, statErr := os.Stat(filepath.Join(binDir, "tool")); !os.IsNotExist(statErr) {
				t.Error("tool installed despite --require-verify")
			}
		})
	}
}
