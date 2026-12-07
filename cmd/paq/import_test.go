package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/pelletier/go-toml/v2"
)

func TestRenderAppEntryTOML(t *testing.T) {
	entry := config.AppEntry{Use: "ripgrep", Version: "latest", Dest: "~/.local/bin/rg{{ext}}"}
	block := renderAppEntryTOML("rg", entry)

	for _, want := range []string{"[apps.rg]", `use = "ripgrep"`, `version = "latest"`, `dest = "~/.local/bin/rg{{ext}}"`} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q; got:\n%s", want, block)
		}
	}

	// The generated block must be valid, re-parsable TOML.
	var raw struct {
		Apps map[string]config.AppEntry `toml:"apps"`
	}
	if err := toml.Unmarshal([]byte(block), &raw); err != nil {
		t.Fatalf("generated block is not valid TOML: %v", err)
	}
	got := raw.Apps["rg"]
	if got.Use != "ripgrep" || got.Version != "latest" || got.Dest != "~/.local/bin/rg{{ext}}" {
		t.Errorf("parsed entry = %+v", got)
	}

	// An empty field (no explicit dest here) is omitted rather than rendered
	// as `dest = ""`.
	empty := renderAppEntryTOML("x", config.AppEntry{Use: "x", Version: "latest"})
	if strings.Contains(empty, "dest") {
		t.Errorf("empty dest should be omitted; got:\n%s", empty)
	}
}

func TestValidAppKey(t *testing.T) {
	valid := []string{"rg", "ripgrep", "go-task", "tool_1", "JDK21"}
	invalid := []string{"", "with space", "dot.ted", "a/b", "quote\"d"}
	for _, k := range valid {
		if !validAppKey(k) {
			t.Errorf("validAppKey(%q) = false, want true", k)
		}
	}
	for _, k := range invalid {
		if validAppKey(k) {
			t.Errorf("validAppKey(%q) = true, want false", k)
		}
	}
}

// importEnv isolates config/state/cache with a manifest holding one recipe,
// "tool" (default_version 1.2.3, extracted to bin/tool), and resets the
// import flags. It returns the manifest path.
func importEnv(t *testing.T) string {
	t.Helper()
	doctorEnv(t, "[defaults]\nbin = \"/opt/test-bin\"\n\n[specs.tool]\nbackend = \"url\"\nsource = \"https://example.com/tool-{{version}}.tar.gz\"\narchive = \"tar.gz\"\nextract = \"tool\"\ndefault_version = \"1.2.3\"\n")
	withFlag(t, &flagImportAs, "")
	withFlag(t, &flagImportDest, "")
	withFlag(t, &flagImportVersion, "")
	withFlag(t, &flagImportWrite, false)
	withFlag(t, &flagImportForce, false)
	return filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "paq", "config.toml")
}

// TestRunImportPrintsEntryWithoutWriting: without --write, import prints the
// generated entry (default_version, derived dest) and leaves the manifest as is.
func TestRunImportPrintsEntryWithoutWriting(t *testing.T) {
	manifest := importEnv(t)
	before := readManifest(t, manifest)

	out := captureStdout(t, func() {
		if err := runImport(importCmd, []string{"tool"}); err != nil {
			t.Errorf("runImport: %v", err)
		}
	})
	for _, want := range []string{"[apps.tool]", `use = "tool"`, `version = "1.2.3"`, `dest = "/opt/test-bin/tool"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output = %q, want it to contain %q", out, want)
		}
	}
	if after := readManifest(t, manifest); after != before {
		t.Errorf("manifest changed without --write:\n%s", after)
	}
}

// TestRunImportFlagsOverrideDefaults: --as, --version and --dest end up in
// the printed entry.
func TestRunImportFlagsOverrideDefaults(t *testing.T) {
	importEnv(t)
	withFlag(t, &flagImportAs, "tool2")
	withFlag(t, &flagImportVersion, "9.9.9")
	withFlag(t, &flagImportDest, "/elsewhere/tool")

	out := withJSON(t, func() {
		if err := runImport(importCmd, []string{"tool"}); err != nil {
			t.Errorf("runImport: %v", err)
		}
	})
	var doc struct {
		App   string          `json:"app"`
		Entry config.AppEntry `json:"entry"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if doc.App != "tool2" || doc.Entry.Use != "tool" || doc.Entry.Version != "9.9.9" || doc.Entry.Dest != "/elsewhere/tool" {
		t.Errorf("import = %+v, want app tool2 using tool at 9.9.9 in /elsewhere/tool", doc)
	}
}

// TestRunImportWriteRefusesExistingEntryWithoutForce: --write adds the entry;
// a second --write for the same name fails without --force and replaces the
// entry with it.
func TestRunImportWriteRefusesExistingEntryWithoutForce(t *testing.T) {
	manifest := importEnv(t)
	withFlag(t, &flagImportWrite, true)

	if err := runImport(importCmd, []string{"tool"}); err != nil {
		t.Fatalf("first import --write: %v", err)
	}
	if m := readManifest(t, manifest); !strings.Contains(m, `version = "1.2.3"`) {
		t.Fatalf("manifest after --write has no tool entry:\n%s", m)
	}

	withFlag(t, &flagImportVersion, "2.0.0")
	err := runImport(importCmd, []string{"tool"})
	var he hintError
	if !errors.As(err, &he) || !strings.Contains(he.msg, "already exists") {
		t.Fatalf("second import without --force: err = %v, want an already-exists hintError", err)
	}
	if m := readManifest(t, manifest); strings.Contains(m, "2.0.0") {
		t.Errorf("entry overwritten without --force:\n%s", m)
	}

	withFlag(t, &flagImportForce, true)
	if err := runImport(importCmd, []string{"tool"}); err != nil {
		t.Fatalf("import --force: %v", err)
	}
	m := readManifest(t, manifest)
	if !strings.Contains(m, `version = "2.0.0"`) || strings.Count(m, "[apps.tool]") != 1 {
		t.Errorf("manifest after --force = \n%s\nwant a single [apps.tool] at 2.0.0", m)
	}
}

func TestRunImportRejectsUnknownSpecAndBadName(t *testing.T) {
	importEnv(t)

	var he hintError
	if err := runImport(importCmd, []string{"no-such-spec"}); !errors.As(err, &he) || !strings.Contains(he.msg, "not found") {
		t.Errorf("unknown spec: err = %v, want a not-found hintError", err)
	}

	withFlag(t, &flagImportAs, "bad.name")
	if err := runImport(importCmd, []string{"tool"}); err == nil || !strings.Contains(err.Error(), "invalid app name") {
		t.Errorf("--as bad.name: err = %v, want an invalid app name error", err)
	}
}
