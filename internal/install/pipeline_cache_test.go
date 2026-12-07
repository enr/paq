package install

// Pipeline tests for the download cache.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enr/paq/internal/config"
)

// TestPipelineDownloadCache checks PAQ_DOWNLOAD_CACHE: the first install
// stores the verified archive, a second one (another dest, a fresh state as
// on a new CI build) takes it from the cache instead of the network.
func TestPipelineDownloadCache(t *testing.T) {
	isolateState(t)
	t.Setenv("PAQ_DOWNLOAD_CACHE", filepath.Join(t.TempDir(), "cache"))

	zipData := makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload"))
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Write(zipData)
	}))
	defer srv.Close()

	spec := config.Spec{Backend: "url", Source: srv.URL + "/tool-{{version}}.zip", Archive: "zip", StripComponents: 1}
	spec.Verify.SHA256 = sha256hex(zipData)
	for i := 0; i < 2; i++ {
		isolateState(t) // a fresh state DB: otherwise the second run is skipped as installed
		dest := filepath.Join(t.TempDir(), "tool")
		cfg := &config.Config{
			Specs: map[string]config.Spec{"tool": spec},
			Apps:  map[string]config.AppEntry{"tool": {Use: "tool", Version: "1.0.0", Dest: dest}},
		}
		if err := Run(context.Background(), cfg, "tool", nil, nil); err != nil {
			t.Fatalf("install %d failed: %v", i+1, err)
		}
		if _, err := os.Stat(filepath.Join(dest, "bin", "tool")); err != nil {
			t.Fatalf("install %d: tool missing: %v", i+1, err)
		}
	}
	if got := downloads.Load(); got != 1 {
		t.Errorf("made %d downloads, want 1: the second install must use the cache", got)
	}
}

// TestPipelineDownloadCacheKeyedByChecksumDocument: the cache key comes from
// the recipe's checksum document, read before the download; a document that
// does not list the asset fails right there, before the archive is fetched.
func TestPipelineDownloadCacheKeyedByChecksumDocument(t *testing.T) {
	zipData := makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload"))
	cases := []struct {
		name          string
		sums          string
		wantErr       string
		wantDownloads int32
	}{
		{"listed", sha256hex(zipData) + "  tool-1.0.0.zip\n", "", 1},
		{"not listed", sha256hex(zipData) + "  other.zip\n", "read checksum", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PAQ_DOWNLOAD_CACHE", filepath.Join(t.TempDir(), "cache"))

			var downloads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
					w.Write([]byte(tc.sums))
					return
				}
				downloads.Add(1)
				w.Write(zipData)
			}))
			defer srv.Close()

			spec := config.Spec{Backend: "url", Source: srv.URL + "/tool-{{version}}.zip", Archive: "zip", StripComponents: 1}
			spec.Verify.SHA256URL = srv.URL + "/SHA256SUMS"
			for i := 0; i < 2; i++ {
				isolateState(t)
				cfg := &config.Config{
					Specs: map[string]config.Spec{"tool": spec},
					Apps:  map[string]config.AppEntry{"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")}},
				}
				err := Run(context.Background(), cfg, "tool", nil, nil)
				if tc.wantErr == "" && err != nil {
					t.Fatalf("install %d failed: %v", i+1, err)
				}
				if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
					t.Fatalf("install %d: error = %v, want one containing %q", i+1, err, tc.wantErr)
				}
			}
			if got := downloads.Load(); got != tc.wantDownloads {
				t.Errorf("made %d archive downloads, want %d", got, tc.wantDownloads)
			}
		})
	}
}
