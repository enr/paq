package install

// Pipeline tests for install state: dest ownership, recorded installs,
// skip/reinstall decisions and lockfile writes.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
)

// TestPipelineRefusesToReplaceUnownedDest verifies that installing a "dir"
// kind spec over a pre-existing, non-empty directory that paq didn't create
// fails instead of silently wiping it out, and that Force overrides the guard.
func TestPipelineRefusesToReplaceUnownedDest(t *testing.T) {
	isolateState(t)
	fileContent := []byte("payload")
	zipData := makeFakeZip("tool-1.0.0", "bin/tool", fileContent)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(zipData)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "unrelated-file"), []byte("pre-existing"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:         "url",
				Source:          srv.URL + "/tool-{{version}}.zip",
				Archive:         "zip",
				StripComponents: 1,
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "not created by paq") {
		t.Fatalf("expected 'not created by paq' error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "unrelated-file")); err != nil {
		t.Errorf("pre-existing file was removed: %v", err)
	}

	// Force overrides the guard.
	if err := Run(context.Background(), cfg, "tool", nil, &Hooks{Force: true}); err != nil {
		t.Fatalf("install with Force failed: %v", err)
	}
	assertFileContent(t, filepath.Join(dest, "bin", "tool"), fileContent)
}

// TestPipelineReinstallOwnedDestSucceedsWithoutForce verifies that a dest
// already recorded in state from a previous install (a different version)
// can be reinstalled into without --force: the upgrade/reinstall flow is
// unaffected by the "not created by paq" guard.
func TestPipelineReinstallOwnedDestSucceedsWithoutForce(t *testing.T) {
	isolateState(t)
	zipDataV1 := makeFakeZip("tool-1.0.0", "bin/tool", []byte("v1"))
	zipDataV2 := makeFakeZip("tool-2.0.0", "bin/tool", []byte("v2"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "2.0.0") {
			w.Write(zipDataV2)
			return
		}
		w.Write(zipDataV1)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:         "url",
				Source:          srv.URL + "/tool-{{version}}.zip",
				Archive:         "zip",
				StripComponents: 1,
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	if err := Run(context.Background(), cfg, "tool", nil, nil); err != nil {
		t.Fatalf("first install failed: %v", err)
	}

	cfg.Apps["tool"] = config.AppEntry{Use: "tool", Version: "2.0.0", Dest: dest}
	if err := Run(context.Background(), cfg, "tool", nil, nil); err != nil {
		t.Fatalf("reinstall over owned dest failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dest, "bin", "tool"))
	if err != nil {
		t.Fatalf("installed file not found: %v", err)
	}
	if string(data) != "v2" {
		t.Errorf("content = %q, want v2", data)
	}
}

// TestPipelineRecordsInstalledState verifies the state record written by the
// last step of the pipeline. These are the fields uninstall relies on to find
// what was installed: nothing asserted them, so a wrong Kind or an empty Files
// list produced an install that uninstall could no longer clean up.
func TestPipelineRecordsInstalledState(t *testing.T) {
	isolateState(t)
	zipData := makeMultiBinZip("zipp-0.8.1_linux_amd64", map[string][]byte{
		"zipts": []byte("ts"),
		"zipls": []byte("ls"),
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(zipData)
	}))
	defer srv.Close()

	binDir := t.TempDir()
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"zipp": {
				Backend:         "url",
				Source:          srv.URL + "/zipp-{{version}}.zip",
				Archive:         "zip",
				StripComponents: 1,
				Binaries:        []config.Binary{{From: "zipts"}, {From: "zipls"}},
			},
		},
		Apps: map[string]config.AppEntry{
			"zipp": {Use: "zipp", Version: "0.8.1", Dest: binDir},
		},
	}

	mustRun(t, cfg, "zipp", nil)

	st, err := state.Load()
	if err != nil {
		t.Fatalf("load state: %v", err)
	}
	rec, ok := st.Get("zipp", "0.8.1")
	if !ok {
		t.Fatalf("no state record for zipp 0.8.1; state = %+v", st.Packages)
	}
	if rec.Kind != "binaries" {
		t.Errorf("Kind = %q, want binaries", rec.Kind)
	}
	if rec.Dest != binDir {
		t.Errorf("Dest = %q, want %q", rec.Dest, binDir)
	}
	wantFiles := []string{filepath.Join(binDir, "zipts"), filepath.Join(binDir, "zipls")}
	if !slices.Equal(rec.Files, wantFiles) {
		t.Errorf("Files = %v, want %v", rec.Files, wantFiles)
	}
	if want := srv.URL + "/zipp-0.8.1.zip"; rec.Source != want {
		t.Errorf("Source = %q, want %q", rec.Source, want)
	}
	if want := sha256hex(zipData); rec.SHA256 != want {
		t.Errorf("SHA256 = %q, want the hash of the downloaded artifact %q", rec.SHA256, want)
	}
	if rec.InstalledAt.IsZero() {
		t.Error("InstalledAt was not set")
	}

	// The recorded paths must be the ones actually on disk: this is what makes
	// the record usable by uninstall.
	for _, p := range rec.Files {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("recorded file %s is not on disk: %v", p, err)
		}
	}
}

// TestPipelineDoesNotAnnounceSuccessBeforeStateSaveSucceeds is a regression
// test for AUDIT-OBSERVABILITY.md M3: "Installed ✓" must not be reported
// before the state record is actually saved. Before the fix, a failing state
// save (disk full, contended lock, ...) produced the contradictory sequence
// "✓ Installed rg ... → /path" immediately followed by "✗ save state: ...",
// while the tool was on disk but untracked by ls/upgrade/uninstall.
func TestPipelineDoesNotAnnounceSuccessBeforeStateSaveSucceeds(t *testing.T) {
	// Point the state home (XDG_STATE_HOME, or LOCALAPPDATA on Windows) at a
	// path that already exists as a regular file:
	// state.Update's directory creation then fails deterministically.
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", blocker)
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", blocker)
	}

	zipData := makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(zipData)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {Backend: "url", Source: srv.URL + "/tool-{{version}}.zip", Archive: "zip", StripComponents: 1},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	var oks []string
	hooks := &Hooks{OnOK: func(msg string) { oks = append(oks, msg) }}
	err := Run(context.Background(), cfg, "tool", nil, hooks)

	if err == nil {
		t.Fatal("Run succeeded despite an unwritable state directory")
	}
	if !strings.Contains(err.Error(), "save state") {
		t.Errorf("error = %v, want it to mention the state save failure", err)
	}
	for _, msg := range oks {
		if strings.Contains(msg, "Installed") {
			t.Errorf("OnOK reported %q before the state save that failed", msg)
		}
	}
}

// TestPipelineLockWriteFailureOnlyWarns verifies that a paq.lock.toml write
// failure only warns: the install has already succeeded and the state is
// recorded, so a read-only config directory must not turn that into a failed
// install. (The mirror bug — changing warn to a hard failure — would mean a
// user with a root-owned ~/.config/paq can no longer install anything.)
func TestPipelineLockWriteFailureOnlyWarns(t *testing.T) {
	isolateState(t)

	// Point the manifest (and thus paq.lock.toml, which lives next to it) at
	// a path whose directory is a regular file: MkdirAll then fails
	// deterministically, mirroring the state-save-failure trick above.
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	savedPathOverride := config.PathOverride
	config.PathOverride = filepath.Join(blocker, "config.toml")
	t.Cleanup(func() { config.PathOverride = savedPathOverride })

	tgzData := makeFakeTarGz([]byte("fake-rg-binary"))
	assetName := "ripgrep-1.0.0-x86_64-unknown-linux-gnu.tar.gz"
	srv := serveGitHubRelease(t, "v1.0.0", route{assetName, tgzData})

	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}
	dest := filepath.Join(t.TempDir(), "rg")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {
				Backend:           "github",
				Repo:              "test/ripgrep",
				Asset:             assetName,
				Archive:           "tar.gz",
				Extract:           "rg",
				MinimumReleaseAge: "0h", // take the fast /releases/latest path
			},
		},
		Apps: map[string]config.AppEntry{
			"rg": {Use: "ripgrep", Version: "latest", Dest: dest},
		},
	}

	var warnings []string
	hooks := &Hooks{HTTPClient: client, OnWarn: func(msg string) { warnings = append(warnings, msg) }}
	if err := Run(context.Background(), cfg, "rg", nil, hooks); err != nil {
		t.Fatalf("Run failed despite a lock-write-only failure: %v", err)
	}

	if _, err := os.Stat(dest); err != nil {
		t.Errorf("install did not complete: %v", err)
	}

	found := false
	for _, w := range warnings {
		if strings.Contains(w, "paq.lock.toml") {
			found = true
		}
	}
	if !found {
		t.Errorf("no warning mentioned paq.lock.toml, got: %v", warnings)
	}
}

// TestPipelineSkipsWhenAlreadyInstalled verifies that a second install of the
// same version does no work at all, and that Force overrides the skip. Without
// this, a broken skip check makes every `paq install` re-download and
// re-extract everything, which no other test would notice.
func TestPipelineSkipsWhenAlreadyInstalled(t *testing.T) {
	isolateState(t)
	zipData := makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload"))

	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Write(zipData)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:         "url",
				Source:          srv.URL + "/tool-{{version}}.zip",
				Archive:         "zip",
				StripComponents: 1,
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	if err := Run(context.Background(), cfg, "tool", nil, nil); err != nil {
		t.Fatalf("first install failed: %v", err)
	}
	if got := downloads.Load(); got != 1 {
		t.Fatalf("first install made %d downloads, want 1", got)
	}

	var messages []string
	hooks := &Hooks{OnOK: func(msg string) { messages = append(messages, msg) }}
	if err := Run(context.Background(), cfg, "tool", nil, hooks); err != nil {
		t.Fatalf("second install failed: %v", err)
	}
	if got := downloads.Load(); got != 1 {
		t.Errorf("second install made %d downloads in total, want 1: an already installed version must not be re-downloaded", got)
	}
	if len(messages) == 0 || !strings.Contains(messages[len(messages)-1], "already installed") {
		t.Errorf("messages = %v, want the last one to report the app as already installed", messages)
	}

	if err := Run(context.Background(), cfg, "tool", nil, &Hooks{Force: true}); err != nil {
		t.Fatalf("forced reinstall failed: %v", err)
	}
	if got := downloads.Load(); got != 2 {
		t.Errorf("forced reinstall made %d downloads in total, want 2: --force must bypass the skip", got)
	}
}

// TestPipelineReinstallsWhenRecordedDestIsMissing covers a CI cache that
// restores the state DB but not the install directory: the record alone must
// not make paq skip the install.
func TestPipelineReinstallsWhenRecordedDestIsMissing(t *testing.T) {
	isolateState(t)
	zipData := makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload"))

	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Write(zipData)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {Backend: "url", Source: srv.URL + "/tool-{{version}}.zip", Archive: "zip", StripComponents: 1},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	if err := Run(context.Background(), cfg, "tool", nil, nil); err != nil {
		t.Fatalf("first install failed: %v", err)
	}
	if err := os.RemoveAll(dest); err != nil {
		t.Fatal(err)
	}

	var warnings []string
	hooks := &Hooks{OnWarn: func(msg string) { warnings = append(warnings, msg) }}
	if err := Run(context.Background(), cfg, "tool", nil, hooks); err != nil {
		t.Fatalf("second install failed: %v", err)
	}
	if got := downloads.Load(); got != 2 {
		t.Errorf("made %d downloads in total, want 2: a missing dest must be reinstalled", got)
	}
	if _, err := os.Stat(filepath.Join(dest, "bin", "tool")); err != nil {
		t.Errorf("tool not reinstalled: %v", err)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "missing on disk") {
		t.Errorf("warnings = %v, want one reporting the missing dest", warnings)
	}
}
