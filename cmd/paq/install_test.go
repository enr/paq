package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/ui"
)

// newTestConfig builds a minimal Config with a "ripgrep" spec in the
// registry and no app in the manifest.
func newTestConfig() *config.Config {
	return &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {Extract: "rg{{ext}}"},
		},
		Apps: map[string]config.AppEntry{},
	}
}

// TestRunParallelRunsEveryAppDespiteFailures verifies that one failing app
// does not abort the healthy ones: every action runs, and the returned error
// summarizes the batch instead of surfacing only the first failure.
func TestRunParallelRunsEveryAppDespiteFailures(t *testing.T) {
	var mu sync.Mutex
	var ran []string

	err := runParallel(context.Background(), []string{"ok-a", "broken", "ok-b"}, "installed",
		func(ctx context.Context, name string, hooks *install.Hooks, res *ui.ActionResult) error {
			mu.Lock()
			ran = append(ran, name)
			mu.Unlock()
			if name == "broken" {
				return errors.New("HTTP 404")
			}
			return nil
		})

	if err == nil {
		t.Fatal("expected an error reporting the failed app")
	}
	if !strings.Contains(err.Error(), "2 installed") || !strings.Contains(err.Error(), "broken (HTTP 404)") {
		t.Errorf("error = %q, want a summary naming the successes and the failure", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 3 {
		t.Errorf("%d apps ran (%v), want all 3: a failing app must not cancel the others", len(ran), ran)
	}
}

// TestRunParallelSortsFailuresAlphabetically verifies that the summary lists
// multiple failures in a deterministic (alphabetical) order rather than
// whatever order the goroutines happened to finish in.
func TestRunParallelSortsFailuresAlphabetically(t *testing.T) {
	err := runParallel(context.Background(), []string{"zeta", "alpha"}, "installed",
		func(ctx context.Context, name string, hooks *install.Hooks, res *ui.ActionResult) error {
			return errors.New("HTTP 404")
		})

	if err == nil {
		t.Fatal("expected an error reporting the failed apps")
	}
	wantAlpha := strings.Index(err.Error(), "alpha")
	wantZeta := strings.Index(err.Error(), "zeta")
	if wantAlpha == -1 || wantZeta == -1 || wantAlpha > wantZeta {
		t.Errorf("error = %q, want %q before %q", err, "alpha", "zeta")
	}
}

func TestEnsureManifestEntryAutoImportsAndWrites(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)

	cfg := newTestConfig()
	path, err := ensureManifestEntry(cfg, "ripgrep", "", "", true)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if path == "" {
		t.Fatal("expected a manifest path, got empty")
	}
	if _, ok := cfg.Apps["ripgrep"]; !ok {
		t.Fatal("expected cfg.Apps[ripgrep] to be set in memory")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(data), "[apps.ripgrep]") {
		t.Fatalf("manifest missing [apps.ripgrep], got:\n%s", data)
	}
}

// prepareManifestEntry makes the app installable in memory but writes nothing
// until persist is called: install calls it only after the tool is on disk,
// so a failed install leaves the manifest untouched.
func TestPrepareManifestEntryDefersTheWrite(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)
	manifest := filepath.Join(dir, "paq", "config.toml")

	cfg := newTestConfig()
	persist, err := prepareManifestEntry(cfg, "ripgrep", "14.1.1", "", true)
	if err != nil {
		t.Fatalf("prepareManifestEntry: %v", err)
	}
	if got := cfg.Apps["ripgrep"].Version; got != "14.1.1" {
		t.Fatalf("in-memory version = %q, want 14.1.1", got)
	}
	if _, err := os.Stat(manifest); !os.IsNotExist(err) {
		t.Fatalf("manifest written before persist (stat err = %v)", err)
	}

	path, err := persist()
	if err != nil {
		t.Fatalf("persist: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "[apps.ripgrep]") {
		t.Fatalf("manifest after persist = %q (err %v), want an [apps.ripgrep] entry", data, err)
	}
}

// --dest replaces the default destination of an auto-imported entry, both in
// memory and in the saved manifest block.
func TestEnsureManifestEntryDestForNewEntry(t *testing.T) {
	withConfigHome(t, t.TempDir())

	cfg := newTestConfig()
	dest := "/opt/paq/rg-{{version}}/rg"
	path, err := ensureManifestEntry(cfg, "ripgrep", "14.1.0", dest, true)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if got := cfg.Apps["ripgrep"].Dest; got != dest {
		t.Errorf("in-memory dest = %q, want %q", got, dest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(data), `dest = "/opt/paq/rg-{{version}}/rg"`) {
		t.Errorf("manifest does not record the --dest value:\n%s", data)
	}
}

// For an app already in the manifest, --dest applies to an unsaved run only:
// the manifest's own dest is never rewritten behind the user's back.
func TestEnsureManifestEntryDestForExistingEntry(t *testing.T) {
	withConfigHome(t, t.TempDir())

	cfg := newTestConfig()
	cfg.Apps["rg"] = config.AppEntry{Use: "ripgrep", Version: "14.1.0", Dest: "~/bin/rg"}
	if _, err := ensureManifestEntry(cfg, "rg", "", "/tmp/rg", true); err == nil {
		t.Error("expected an error for --dest on a saved, existing entry")
	}
	if _, err := ensureManifestEntry(cfg, "rg", "", "/tmp/rg", false); err != nil {
		t.Fatalf("ensureManifestEntry with --no-save: %v", err)
	}
	if got := cfg.Apps["rg"].Dest; got != "/tmp/rg" {
		t.Errorf("in-memory dest = %q, want %q", got, "/tmp/rg")
	}
}

func TestRunInstallDestNeedsOneApp(t *testing.T) {
	withConfigHome(t, t.TempDir())
	withFlag(t, &flagInstallDest, "/opt/x")
	if err := runInstall(installCmd, []string{"ripgrep", "bat"}); err == nil || !strings.Contains(err.Error(), "--dest") {
		t.Errorf("runInstall with two apps and --dest: err = %v, want a --dest error", err)
	}
}

func TestEnsureManifestEntryNoSave(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)

	cfg := newTestConfig()
	path, err := ensureManifestEntry(cfg, "ripgrep", "", "", false)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if path != "" {
		t.Fatalf("expected empty path with save=false, got %q", path)
	}
	if _, ok := cfg.Apps["ripgrep"]; !ok {
		t.Fatal("expected cfg.Apps[ripgrep] to be set in memory")
	}
	if _, err := os.Stat(filepath.Join(dir, "paq", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("expected no manifest file with save=false, stat err = %v", err)
	}
}

func TestEnsureManifestEntryExistingApp(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)

	cfg := newTestConfig()
	cfg.Apps["ripgrep"] = config.AppEntry{Use: "ripgrep", Version: "1.2.3"}
	path, err := ensureManifestEntry(cfg, "ripgrep", "", "", true)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if path != "" {
		t.Fatalf("expected empty path for existing app, got %q", path)
	}
	if cfg.Apps["ripgrep"].Version != "1.2.3" {
		t.Fatal("existing entry must not be overwritten")
	}
	if _, err := os.Stat(filepath.Join(dir, "paq", "config.toml")); !os.IsNotExist(err) {
		t.Fatal("existing app must not trigger a manifest write")
	}
}

func TestEnsureManifestEntryVersionAutoImport(t *testing.T) {
	withConfigHome(t, t.TempDir())

	cfg := newTestConfig()
	path, err := ensureManifestEntry(cfg, "ripgrep", "14.1.0", "", true)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if got := cfg.Apps["ripgrep"].Version; got != "14.1.0" {
		t.Errorf("in-memory version = %q, want 14.1.0", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if !strings.Contains(string(data), `version = "14.1.0"`) {
		t.Fatalf("manifest does not pin 14.1.0, got:\n%s", data)
	}
}

// An explicit version on an app already in the manifest rewrites only its
// version line, keeping the rest of the entry and the other lines.
func TestEnsureManifestEntryVersionUpdatesExistingApp(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)
	manifest := filepath.Join(dir, "paq", "config.toml")
	os.MkdirAll(filepath.Dir(manifest), 0755)
	orig := "# my tools\n[apps.rg]\nuse = \"ripgrep\"\nversion = \"latest\" # track upstream\ndest = \"~/bin/rg\"\n"
	if err := os.WriteFile(manifest, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := newTestConfig()
	cfg.Apps["rg"] = config.AppEntry{Use: "ripgrep", Version: "latest", Dest: "~/bin/rg"}
	path, err := ensureManifestEntry(cfg, "rg", "14.1.0", "", true)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if path != manifest {
		t.Errorf("path = %q, want %q", path, manifest)
	}
	if got := cfg.Apps["rg"]; got.Version != "14.1.0" || got.Dest != "~/bin/rg" {
		t.Errorf("in-memory entry = %+v, want version 14.1.0 and the original dest", got)
	}
	data, _ := os.ReadFile(manifest)
	want := "# my tools\n[apps.rg]\nuse = \"ripgrep\"\nversion = \"14.1.0\"\ndest = \"~/bin/rg\"\n"
	if string(data) != want {
		t.Errorf("manifest =\n%s\nwant\n%s", data, want)
	}
}

func TestEnsureManifestEntryVersionNoSaveKeepsManifest(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)

	cfg := newTestConfig()
	cfg.Apps["rg"] = config.AppEntry{Use: "ripgrep", Version: "latest"}
	path, err := ensureManifestEntry(cfg, "rg", "14.1.0", "", false)
	if err != nil {
		t.Fatalf("ensureManifestEntry: %v", err)
	}
	if path != "" {
		t.Errorf("path = %q, want empty with save=false", path)
	}
	if got := cfg.Apps["rg"].Version; got != "14.1.0" {
		t.Errorf("in-memory version = %q, want 14.1.0", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "paq", "config.toml")); !os.IsNotExist(err) {
		t.Fatal("save=false must not write the manifest")
	}
}

func TestParseInstallArg(t *testing.T) {
	for _, tc := range []struct{ arg, name, version string }{
		{"ripgrep", "ripgrep", ""},
		{"ripgrep@14.1.0", "ripgrep", "14.1.0"},
		{"jdk@latest", "jdk", "latest"},
	} {
		name, version, err := parseInstallArg(tc.arg)
		if err != nil || name != tc.name || version != tc.version {
			t.Errorf("parseInstallArg(%q) = %q, %q, %v; want %q, %q", tc.arg, name, version, err, tc.name, tc.version)
		}
	}
	if _, _, err := parseInstallArg("ripgrep@"); err == nil {
		t.Error("expected an error for an empty version")
	}
}

func TestEnsureManifestEntryUnknownSpec(t *testing.T) {
	cfg := newTestConfig()
	_, err := ensureManifestEntry(cfg, "rip", "", "", true) // substring of "ripgrep"
	if err == nil {
		t.Fatal("expected an error for unknown spec")
	}
	var he hintError
	if !errors.As(err, &he) {
		t.Fatalf("expected hintError, got %T: %v", err, err)
	}
	if !strings.Contains(he.hint, "did you mean") || !strings.Contains(he.hint, "ripgrep") {
		t.Fatalf("expected a did-you-mean hint naming ripgrep, got %q", he.hint)
	}
}

func TestEnsureManifestEntryUnknownNoSuggestion(t *testing.T) {
	cfg := newTestConfig()
	_, err := ensureManifestEntry(cfg, "zzz", "", "", true) // no substring match
	var he hintError
	if !errors.As(err, &he) {
		t.Fatalf("expected hintError, got %T: %v", err, err)
	}
	if !strings.Contains(he.hint, "paq search") {
		t.Fatalf("expected the registry fallback hint, got %q", he.hint)
	}
}

// TestEnsureManifestEntrySuggestsByExecutable verifies that the name of the
// executable a recipe installs ("rg") suggests the recipe ("ripgrep").
func TestEnsureManifestEntrySuggestsByExecutable(t *testing.T) {
	cfg := newTestConfig()
	_, err := ensureManifestEntry(cfg, "rg", "", "", true)
	var he hintError
	if !errors.As(err, &he) {
		t.Fatalf("expected hintError, got %T: %v", err, err)
	}
	if he.hint != "did you mean: ripgrep?" {
		t.Fatalf("hint = %q, want a did-you-mean naming ripgrep", he.hint)
	}
}

func TestValidateAppName(t *testing.T) {
	cfg := newTestConfig()
	cfg.Apps["existing"] = config.AppEntry{Use: "ripgrep"}

	if err := validateAppName(cfg, "existing"); err != nil {
		t.Errorf("existing manifest app should validate, got: %v", err)
	}
	if err := validateAppName(cfg, "ripgrep"); err != nil {
		t.Errorf("known registry spec should validate, got: %v", err)
	}
	if err := validateAppName(cfg, "typo-xyz"); err == nil {
		t.Error("expected an error for an unknown name")
	}
}

// TestRunInstallMultiArgFailsFastOnUnknownName verifies that when multiple
// app names are given, an invalid one at the end of the list prevents the
// manifest from being touched at all — including for the earlier, valid
// name that would otherwise have been auto-imported successfully.
func TestRunInstallMultiArgFailsFastOnUnknownName(t *testing.T) {
	dir := t.TempDir()
	withConfigHome(t, dir)
	withStateHome(t, t.TempDir())

	withFlag(t, &flagInstallForce, false)
	withFlag(t, &flagInstallNoSave, false)

	err := runInstall(installCmd, []string{"ripgrep", "typo-xyz-does-not-exist"})
	if err == nil {
		t.Fatal("expected an error for the unknown second argument")
	}

	if _, statErr := os.Stat(filepath.Join(dir, "paq", "config.toml")); !os.IsNotExist(statErr) {
		t.Fatal("manifest should not have been written when a later argument is invalid")
	}
}

func TestExpandMetaArgs(t *testing.T) {
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {Backend: "github"},
			"bat":     {Backend: "github"},
			"tools":   {Backend: "meta", Depends: []string{"ripgrep", "bat"}},
			"nested":  {Backend: "meta", Depends: []string{"tools"}},
			"broken":  {Backend: "meta", Depends: []string{"nope"}},
		},
		Apps: map[string]config.AppEntry{"pinned": {Use: "tools"}},
	}

	// An app is listed once, by name, and an explicit version wins over a
	// member whichever comes first.
	for args, want := range map[string]string{
		"bat@1.0 tools ripgrep pinned": "bat@1.0,ripgrep,pinned",
		"tools bat@1.0":                "ripgrep,bat@1.0",
		"tools tools ripgrep":          "ripgrep,bat",
		"bat bat":                      "bat",
	} {
		got, err := expandMetaArgs(cfg, strings.Fields(args))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("expandMetaArgs(%s) = %v, want %s", args, got, want)
		}
	}

	for _, arg := range []string{"tools@1.0", "nested", "broken"} {
		if _, err := expandMetaArgs(cfg, []string{arg}); err == nil {
			t.Errorf("expandMetaArgs(%q): expected an error", arg)
		}
	}
	var ue usageError
	if _, err := expandMetaArgs(cfg, []string{"tools@1.0"}); !errors.As(err, &ue) {
		t.Errorf("expandMetaArgs(tools@1.0): err = %#v, want a usageError", err)
	}

	withFlag(t, &flagInstallDest, "/opt/x")
	if _, err := expandMetaArgs(cfg, []string{"tools"}); err == nil || !strings.Contains(err.Error(), "--dest") {
		t.Errorf("expandMetaArgs with --dest: err = %v, want a --dest error", err)
	}
}

// The cosign prompt defaults to paq's private copy and aborts on "a".
func TestCosignPrompt(t *testing.T) {
	for input, want := range map[string]error{
		"\n":        nil,
		"p\n":       nil,
		"a\n":       install.ErrCosignDeclined,
		"abort\n":   install.ErrCosignDeclined,
		"garbage\n": nil,
	} {
		userInstalled, err := cosignPrompt(&config.Config{}, "tool", strings.NewReader(input))(context.Background())
		if userInstalled || !errors.Is(err, want) {
			t.Errorf("input %q: got (%v, %v), want (false, %v)", input, userInstalled, err, want)
		}
	}
}

func TestRequireVerify(t *testing.T) {
	withFlag(t, &flagInstallRequireVerify, false)
	for value, want := range map[string]bool{"": false, "0": false, "false": false, " FALSE ": false, "1": true, "true": true, "yes": true} {
		t.Setenv("PAQ_REQUIRE_VERIFY", value)
		if got := requireVerify(); got != want {
			t.Errorf("PAQ_REQUIRE_VERIFY=%q: requireVerify() = %v, want %v", value, got, want)
		}
	}

	withFlag(t, &flagInstallRequireVerify, true)
	t.Setenv("PAQ_REQUIRE_VERIFY", "0")
	if !requireVerify() {
		t.Error("--require-verify must win over PAQ_REQUIRE_VERIFY=0")
	}
}

// TestHooksCarryRequireVerify: every install.Run caller (install, the
// parallel install and upgrade, the cosign prompt) builds its Hooks through
// these two, so strict mode reaches all of them.
func TestHooksCarryRequireVerify(t *testing.T) {
	withFlag(t, &flagInstallRequireVerify, false)
	t.Setenv("PAQ_REQUIRE_VERIFY", "1")

	if !appHooks("tool", "").RequireVerify {
		t.Error("appHooks: RequireVerify = false with PAQ_REQUIRE_VERIFY=1")
	}
	if !lockedAppHooks("", &sync.Mutex{}).RequireVerify {
		t.Error("lockedAppHooks: RequireVerify = false with PAQ_REQUIRE_VERIFY=1")
	}
}
