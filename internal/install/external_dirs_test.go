package install

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
)

func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestResolveExternalDirs(t *testing.T) {
	home := setHome(t)
	got, err := resolveExternalDirs([]string{"~/.cache/perry", "~/a/./b/"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, ".cache", "perry"), filepath.Join(home, "a", "b")}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}

	for _, bad := range []string{"/tmp/x", ".cache/perry", "~", "~/", "~/.", "~/..", "~/../x", "~/a/../../x"} {
		if _, err := resolveExternalDirs([]string{bad}); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}

// An invalid external_dirs entry fails the install before any download.
func TestPipelineRejectsInvalidExternalDirs(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {Backend: "url", Source: "http://127.0.0.1:1/tool", ExternalDirs: []string{"/etc"}},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}
	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "external_dirs") {
		t.Fatalf("expected an external_dirs error, got %v", err)
	}
}

// The resolved external dirs are recorded in the state entry.
func TestPipelineRecordsExternalDirs(t *testing.T) {
	isolateState(t)
	home := setHome(t)
	tgzData := makeFakeTarGz([]byte("fake-rg-binary"))
	assetName := "ripgrep-0.1.0-x86_64-unknown-linux-gnu.tar.gz"
	checksumFile := fmt.Sprintf("%s  %s\n", sha256hex(tgzData), assetName)
	srv := serveGitHubRelease(t, "v0.1.0", route{assetName, tgzData}, route{assetName + ".sha256", []byte(checksumFile)})

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {
				Backend:           "github",
				Repo:              "test/ripgrep",
				Asset:             "ripgrep-{{version}}-x86_64-unknown-linux-gnu.tar.gz",
				Archive:           "tar.gz",
				Extract:           "rg",
				MinimumReleaseAge: "0h",
				Verify:            config.VerifyConfig{SHA256Asset: "{{asset}}.sha256"},
				ExternalDirs:      []string{"~/.cache/rg"},
			},
		},
		Apps: map[string]config.AppEntry{
			"rg": {Use: "ripgrep", Version: "latest", Dest: filepath.Join(t.TempDir(), "rg")},
		},
	}
	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}
	if err := Run(context.Background(), cfg, "rg", nil, &Hooks{HTTPClient: client}); err != nil {
		t.Fatalf("install failed: %v", err)
	}

	st, err := state.Load()
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Get("rg", "0.1.0")
	if !ok {
		t.Fatal("rg 0.1.0 not recorded")
	}
	want := filepath.Join(home, ".cache", "rg")
	if len(rec.ExternalDirs) != 1 || rec.ExternalDirs[0] != want {
		t.Errorf("ExternalDirs = %v, want [%s]", rec.ExternalDirs, want)
	}
}
