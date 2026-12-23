package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/install"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

func TestRunInstallDryRunWritesNothing(t *testing.T) {
	for _, args := range [][]string{{"alpha"}, {"alpha", "beta"}} {
		t.Run(strings.Join(args, "+"), func(t *testing.T) {
			srv := newInstallServer(t, "alpha", "beta")
			binDir, manifest := installEnv(t, srv, true, "alpha", "beta")
			withFlag(t, &flagInstallDryRun, true)
			before := readManifest(t, manifest)

			results, err := runInstallJSON(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != len(args) {
				t.Fatalf("results = %+v", results)
			}
			got := results[0]
			if got.Status != "would_install" || got.Version != "1.0.0" || got.URL != srv.url+"/alpha-1.0.0.tar.gz" ||
				!slices.Equal(got.Verify, []string{"sha256"}) || got.Dest != filepath.Join(binDir, "alpha") {
				t.Errorf("result = %+v", got)
			}
			if n := srv.downloads.Load(); n != 0 {
				t.Errorf("%d downloads, want none", n)
			}
			if entries, _ := os.ReadDir(binDir); len(entries) != 0 {
				t.Errorf("bin dir not empty: %v", entries)
			}
			if after := readManifest(t, manifest); after != before {
				t.Errorf("manifest changed:\n%s", after)
			}
			if st, err := state.Load(); err != nil || len(st.Packages) != 0 {
				t.Errorf("state = %+v, %v", st, err)
			}
		})
	}
}

// TestUpgradeDryRunMatchesUpgrade checks a dry run against the upgrade it
// announces: it touches nothing, and the paths it lists as removed are those
// the real upgrade deletes.
func TestUpgradeDryRunMatchesUpgrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/latest.json") {
			w.Write([]byte(`{"version":"2.0.0"}`))
			return
		}
		w.Write([]byte("new"))
	}))
	defer srv.Close()

	doctorEnv(t, "")
	withFlag(t, &flagUpgradeDryRun, true)
	shared, side := t.TempDir(), filepath.Join(t.TempDir(), "old")
	cfg := &config.Config{
		Apps: map[string]config.AppEntry{"tool": {Use: "tool", Version: "latest", Dest: shared}},
		Specs: map[string]config.Spec{"tool": {
			Backend: "url", Source: srv.URL + "/tool-{{version}}", Binaries: []config.Binary{{To: "tool"}},
			LatestStrategy: "json", LatestURL: srv.URL + "/latest.json", LatestJSON: "version",
		}},
	}
	current := filepath.Join(shared, "tool")
	for _, p := range []string{current, side} {
		if err := os.WriteFile(p, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.Update(func(st *state.State) error {
		st.Set(state.InstalledApp{Name: "tool", Version: "1.0.0", Kind: "binaries", Dest: shared, Files: []string{current}})
		st.Set(state.InstalledApp{Name: "tool", Version: "0.9.0", Kind: "file", Dest: side})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var res ui.ActionResult
	if err := upgradeApp(context.Background(), cfg, "tool", &install.Hooks{}, nil, &res); err != nil {
		t.Fatal(err)
	}
	if res.Status != "would_upgrade" || res.Version != "2.0.0" || !slices.Equal(res.Replace, []string{current}) || !slices.Equal(res.Remove, []string{side}) {
		t.Errorf("result = %+v", res)
	}
	for _, p := range []string{current, side} {
		if data, _ := os.ReadFile(p); string(data) != "old" {
			t.Errorf("dry run touched %s", p)
		}
	}
	if st, _ := state.Load(); len(st.ByName("tool")) != 2 {
		t.Error("dry run changed the state")
	}

	flagUpgradeDryRun = false
	if err := upgradeApp(context.Background(), cfg, "tool", &install.Hooks{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(current); string(data) != "new" {
		t.Errorf("%s = %q after the upgrade", current, data)
	}
	if _, err := os.Stat(side); !os.IsNotExist(err) {
		t.Errorf("%s still there: %v", side, err)
	}
}
