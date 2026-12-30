package install

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
)

func TestCheckLinks(t *testing.T) {
	if err := checkLinks(config.Spec{Links: []string{"bin/tool", "tool"}}); err != nil {
		t.Errorf("valid links: %v", err)
	}
	for name, spec := range map[string]config.Spec{
		"with extract":  {Extract: "tool", Links: []string{"tool"}},
		"with binaries": {Binaries: []config.Binary{{From: "tool"}}, Links: []string{"tool"}},
		"absolute":      {Links: []string{"/usr/bin/tool"}},
		"escaping":      {Links: []string{"../tool"}},
		"dest itself":   {Links: []string{"."}},
	} {
		if err := checkLinks(spec); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestCheckPathDir(t *testing.T) {
	for _, dir := range []string{"", ".", "bin", "Contents/Home/bin"} {
		if err := checkPathDir(config.Spec{PathDir: dir}); err != nil {
			t.Errorf("path_dir %q: %v", dir, err)
		}
	}
	for name, spec := range map[string]config.Spec{
		"with extract":  {Extract: "tool", PathDir: "bin"},
		"with binaries": {Binaries: []config.Binary{{From: "tool"}}, PathDir: "bin"},
		"absolute":      {PathDir: "/usr/bin"},
		"escaping":      {PathDir: "../bin"},
	} {
		if err := checkPathDir(spec); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// installLinked installs a directory app whose recipe links its "rg" into
// binDir, and returns the warnings emitted.
func installLinked(t *testing.T, binDir, dest string) []string {
	t.Helper()
	tgzData := makeFakeTarGz([]byte("fake-rg-binary"))
	assetName := "ripgrep-0.1.0-x86_64-unknown-linux-gnu.tar.gz"
	checksumFile := fmt.Sprintf("%s  %s\n", sha256hex(tgzData), assetName)
	srv := serveGitHubRelease(t, "v0.1.0", route{assetName, tgzData}, route{assetName + ".sha256", []byte(checksumFile)})
	cfg := &config.Config{
		Defaults: config.Defaults{Bin: binDir},
		Specs: map[string]config.Spec{
			"ripgrep": {
				Backend:           "github",
				Repo:              "test/ripgrep",
				Asset:             "ripgrep-{{version}}-x86_64-unknown-linux-gnu.tar.gz",
				Archive:           "tar.gz",
				StripComponents:   1,
				MinimumReleaseAge: "0h",
				Verify:            config.VerifyConfig{SHA256Asset: "{{asset}}.sha256"},
				Links:             []string{"rg"},
			},
		},
		Apps: map[string]config.AppEntry{
			"rg": {Use: "ripgrep", Version: "latest", Dest: dest},
		},
	}
	var warnings []string
	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}
	hooks := &Hooks{HTTPClient: client, Force: true, OnWarn: func(m string) { warnings = append(warnings, m) }}
	if err := Run(context.Background(), cfg, "rg", nil, hooks); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	return warnings
}

func TestPipelineCreatesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links are not created on Windows")
	}
	isolateState(t)
	binDir := filepath.Join(t.TempDir(), "bin")
	dest := filepath.Join(t.TempDir(), "rg")

	installLinked(t, binDir, dest)
	link := filepath.Join(binDir, "rg")
	if got, err := os.Readlink(link); err != nil || got != filepath.Join(dest, "rg") {
		t.Fatalf("link = %q, %v; want -> %s", got, err, filepath.Join(dest, "rg"))
	}
	st, _ := state.Load()
	if rec, _ := st.Get("rg", "0.1.0"); len(rec.Links) != 1 || rec.Links[0] != link {
		t.Errorf("recorded links = %v, want [%s]", rec.Links, link)
	}

	// A link paq created is re-pointed by the next install elsewhere.
	dest2 := filepath.Join(t.TempDir(), "rg")
	installLinked(t, binDir, dest2)
	if got, _ := os.Readlink(link); got != filepath.Join(dest2, "rg") {
		t.Errorf("managed link not re-pointed: -> %q", got)
	}
}

func TestPipelineKeepsForeignFileAtLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links are not created on Windows")
	}
	isolateState(t)
	binDir := t.TempDir()
	foreign := filepath.Join(binDir, "rg")
	if err := os.WriteFile(foreign, []byte("mine"), 0755); err != nil {
		t.Fatal(err)
	}

	warnings := installLinked(t, binDir, filepath.Join(t.TempDir(), "rg"))
	if data, _ := os.ReadFile(foreign); string(data) != "mine" {
		t.Errorf("foreign file overwritten: %q", data)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "not created by paq") {
		t.Errorf("no warning about the foreign file: %v", warnings)
	}
	st, _ := state.Load()
	if rec, _ := st.Get("rg", "0.1.0"); len(rec.Links) != 0 {
		t.Errorf("foreign file recorded as a link: %v", rec.Links)
	}
}
