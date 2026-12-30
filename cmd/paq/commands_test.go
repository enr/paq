package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

// A mistyped subcommand must not pass for a success in a script.
func TestUnknownSubcommandIsAUsageError(t *testing.T) {
	for _, args := range [][]string{{"registry", "nosuch"}, {"lock", "nosuch"}, {"config", "nosuch"}} {
		cmd := paqCommand(args...)
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != exitUsage || !strings.Contains(string(out), "unknown command") {
			t.Errorf("paq %v: exit code %d, want %d\n%s", args, got, exitUsage, out)
		}
	}
	if out, err := paqCommand("registry").Output(); err != nil || !strings.Contains(string(out), "Available Commands") {
		t.Errorf("paq registry: err %v, want its help\n%s", err, out)
	}
}

// Every visible command belongs to a group of the help.
func TestCommandsAreGrouped(t *testing.T) {
	for _, c := range rootCmd.Commands() {
		if !c.Hidden && c.GroupID == "" {
			t.Errorf("command %q has no help group", c.Name())
		}
	}
	if cmd, _, err := rootCmd.Find([]string{"import"}); err != nil || cmd != addCmd {
		t.Errorf("`paq import` = %v (err %v), want the alias of `paq add`", cmd, err)
	}
}

func TestBatchSummary(t *testing.T) {
	results := []ui.ActionResult{{Status: "up_to_date"}, {Status: "skipped"}, {Status: "failed"}}
	if got, want := batchSummary(results, "upgraded"), "0 upgraded, 1 up to date, 1 skipped"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	results = []ui.ActionResult{{Status: "installed"}, {Status: "already_installed"}}
	if got, want := batchSummary(results, "installed"), "1 installed, 1 already installed"; got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// Messages name the manifest actually in use, and --quiet silences them.
func TestEmptyManifestNotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other.toml")
	for _, name := range []string{"install", "upgrade", "outdated"} {
		out, err := paqCommand("--config", path, name).Output()
		if err != nil || !strings.Contains(string(out), path) {
			t.Errorf("paq %s: err %v, output %q, want the path %s", name, err, out, path)
		}
		if out, err := paqCommand("--config", path, "-q", name).CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("paq -q %s: err %v, output %q, want none", name, err, out)
		}
	}
}

// A failed check is part of the JSON document: an empty list means that
// everything is up to date.
func TestOutdatedJSONReportsErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	doctorEnv(t, fmt.Sprintf("[apps.tool]\nversion = \"latest\"\n[specs.tool]\nbackend = \"url\"\nsource = \"https://example.invalid/x\"\nlatest_strategy = \"json\"\nlatest_url = %q\nlatest_json = \"version\"\n", srv.URL))
	if err := state.Update(func(st *state.State) error {
		st.Set(state.InstalledApp{Name: "tool", Version: "1.0.0", Kind: "file", Dest: "/nonexistent"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	out := withJSON(t, func() {
		if err := runOutdated(cmdWithContext(), nil); err == nil {
			t.Error("runOutdated: nil error, want the failed check")
		}
	})
	var got []ui.OutdatedEntry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "tool" || got[0].Error == "" {
		t.Errorf("entries = %+v, want the error of tool", got)
	}

	out = captureStdout(t, func() { _ = runOutdated(cmdWithContext(), nil) })
	if strings.Contains(out, "up to date") {
		t.Errorf("output = %q, want no claim that everything is up to date", out)
	}
}

func TestSimilarSpecsSuggestsTypos(t *testing.T) {
	specs := map[string]config.Spec{"ripgrep": {}, "jq": {}, "gh": {}, "go": {}, "terraform": {}}
	for query, want := range map[string][]string{
		"ripgrpe":   {"ripgrep"}, // swapped letters
		"terrafrom": {"terraform"},
		"jqq":       {"jq"},
		"gg":        nil, // too short to tell gh from go
		"kubectl":   nil,
	} {
		if got := similarSpecs(specs, query); !slices.Equal(got, want) {
			t.Errorf("similarSpecs(%q) = %v, want %v", query, got, want)
		}
	}
}

// Only the first install into the bin dir warns that it is not on PATH.
func TestFirstInstallWarnsAboutPATH(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("bin")) }))
	defer srv.Close()
	bin := t.TempDir()
	spec := "[specs.%s]\nbackend = \"url\"\nsource = %q\nbinaries = [{ to = %q }]\ndefault_version = \"1\"\n"
	doctorEnv(t, fmt.Sprintf("[defaults]\nbin = %q\n", bin)+fmt.Sprintf(spec, "one", srv.URL, "one")+fmt.Sprintf(spec, "two", srv.URL, "two"))

	warned := func(args ...string) bool {
		out, err := paqCommand(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("paq %v: %v\n%s", args, err, out)
		}
		return strings.Contains(string(out), "NOT in PATH")
	}
	if warned("install", "one", "--dry-run") {
		t.Error("a dry run installs nothing: want no warning")
	}
	if !warned("install", "one") {
		t.Error("first install: want a warning")
	}
	if warned("install", "two") {
		t.Error("second install: want no warning")
	}
	warned("uninstall", "one", "two", "--yes")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if warned("install", "one") {
		t.Error("bin dir on PATH: want no warning")
	}
}

func TestConfigShowTellsWhatChoseTheManifest(t *testing.T) {
	doctorEnv(t, "")
	path := filepath.Join(t.TempDir(), "c.toml")
	t.Chdir(t.TempDir())
	source := func(args ...string) string {
		out, err := paqCommand(append(args, "config", "show", "--json")...).Output()
		if err != nil {
			t.Fatalf("paq %v config show: %v", args, err)
		}
		var doc struct {
			Source string `json:"path_source"`
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Source
	}
	if got := source(); got != "default" {
		t.Errorf("source = %q, want default", got)
	}
	if got := source("--local"); got != "--local" {
		t.Errorf("source = %q, want --local", got)
	}
	t.Setenv("PAQ_CONFIG", path)
	if got := source(); got != "PAQ_CONFIG" {
		t.Errorf("source = %q, want PAQ_CONFIG", got)
	}
	if got := source("--config", path); got != "--config" {
		t.Errorf("source = %q, want --config", got)
	}
}

// The variables are listed in the help of paq itself, not of every command.
func TestHelpListsEnvironmentVariables(t *testing.T) {
	out, err := paqCommand("--help").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"GITHUB_TOKEN", "NO_COLOR", "PAQ_CONFIG", "PAQ_DOWNLOAD_CACHE", "PAQ_LOCAL", updateCheckEnv, "PAQ_REQUIRE_VERIFY"} {
		if !strings.Contains(string(out), "  "+name+" ") {
			t.Errorf("paq --help does not list %s", name)
		}
	}
	if out, err = paqCommand("ls", "--help").Output(); err != nil || strings.Contains(string(out), "Environment Variables") {
		t.Errorf("paq ls --help: err %v, want no variables:\n%s", err, out)
	}
}

// What a fresh system lacks is not a warning.
func TestDoctorStrictOnAFreshSystem(t *testing.T) {
	bin := t.TempDir()
	doctorEnv(t, "")
	t.Setenv("PATH", bin)
	out := withJSON(t, func() { _ = runDoctor(doctorCmd, nil) })
	var doc doctorReport
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	infos := 0
	for _, c := range doc.Checks {
		switch c.Name {
		case "config", "state", "cosign":
			infos++
			if c.Status != "info" {
				t.Errorf("%s: status %q, want info", c.Name, c.Status)
			}
		}
	}
	// Left: the bin dir outside PATH and the missing GITHUB_TOKEN.
	if infos != 3 || doc.Warnings != 2 || doc.Problems != 0 {
		t.Errorf("report = %+v", doc)
	}
}
