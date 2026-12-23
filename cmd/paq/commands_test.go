package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
