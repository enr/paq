package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/version"
)

// makeFakeTarGz creates an in-memory .tar.gz with a single "rg" file containing content.
func makeFakeTarGz(content []byte) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "ripgrep-0.1.0-x86_64-unknown-linux-gnu/rg", Mode: 0755, Size: int64(len(content))})
	tw.Write(content)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func sha256hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func sha512hex(data []byte) string {
	h := sha512.Sum512(data)
	return hex.EncodeToString(h[:])
}

// makeFakeZip creates an in-memory zip with a single file nested under a
// top-level directory (like maven archives), to test strip_components.
func makeFakeZip(topDir, name string, content []byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create(topDir + "/" + name)
	w.Write(content)
	zw.Close()
	return buf.Bytes()
}

// mustRun installs app and fails the test if the install fails.
func mustRun(t *testing.T, cfg *config.Config, app string, hooks *Hooks) {
	t.Helper()
	if err := Run(context.Background(), cfg, app, nil, hooks); err != nil {
		t.Fatalf("install %s failed: %v", app, err)
	}
}

// assertFileContent fails the test unless path exists and holds want.
func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("installed file not found: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s content = %q, want %q", path, got, want)
	}
}

// route maps a URL path suffix to the body served for it.
type route struct {
	suffix string
	body   []byte
}

// serveBySuffix starts a server answering each request with the body of the
// first route whose suffix matches the path (so list ".zip.sha512" before
// ".zip"), and 404 otherwise. The server is closed when the test ends.
func serveBySuffix(t *testing.T, routes ...route) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, rt := range routes {
			if strings.HasSuffix(r.URL.Path, rt.suffix) {
				w.Write(rt.body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serveGitHubRelease starts a fake GitHub API and download host for one
// release: /releases/latest names tag (404 when tag is "", for tests that
// must not resolve "latest"), /releases/tags/... lists assets (in order) with
// download URLs on the same server, and any path ending in /<name> serves
// each asset's body. Use it with redirectTransport. The server is closed when
// the test ends.
func serveGitHubRelease(t *testing.T, tag string, assets ...route) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "releases/latest") && tag != "":
			json.NewEncoder(w).Encode(map[string]string{"tag_name": tag})
		case strings.Contains(r.URL.Path, "releases/tags"):
			list := make([]map[string]string, len(assets))
			for i, a := range assets {
				list[i] = map[string]string{"name": a.suffix, "url": "http://" + r.Host + "/download/" + a.suffix}
			}
			json.NewEncoder(w).Encode(map[string]any{"assets": list})
		default:
			for _, a := range assets {
				// Listed URL, or the public one paq builds without a token
				// (/<owner>/<repo>/releases/download/<tag>/<name>).
				if strings.HasSuffix(r.URL.Path, "/"+a.suffix) {
					w.Write(a.body)
					return
				}
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// isolateState redirects paq's state file and lockfile to a temp directory, so
// tests running Run() don't write to the user's real ones.
func isolateState(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", dir)
		t.Setenv("APPDATA", dir)
	}
}

// TestPipelineOmittedVersionUsesDefault verifies that an app with NO version
// installs the spec's default_version (stable channel, no network).
func TestPipelineOmittedVersionUsesDefault(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-mvn-binary")
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", fileContent)

	srv := serveBySuffix(t, route{".zip", zipData})

	dest := filepath.Join(t.TempDir(), "maven")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/maven-{{version_major}}/{{version}}/binaries/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
				DefaultVersion:  "1.0.0",
			},
		},
		Apps: map[string]config.AppEntry{
			"maven": {Use: "maven", Dest: dest}, // version omitted → default_version
		},
	}

	mustRun(t, cfg, "maven", nil)
	assertFileContent(t, filepath.Join(dest, "bin", "mvn"), fileContent)
}

// TestPipelineOmittedDestUsesDefaults verifies that an app with NO dest
// derives its destination from the base directories configured in [defaults].
func TestPipelineOmittedDestUsesDefaults(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-mvn-binary")
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", fileContent)

	srv := serveBySuffix(t, route{".zip", zipData})

	optDir := t.TempDir()
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/maven-{{version_major}}/{{version}}/binaries/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
				DefaultVersion:  "1.0.0",
			},
		},
		Defaults: config.Defaults{Opt: optDir},
		Apps: map[string]config.AppEntry{
			"maven": {Use: "maven"}, // neither version nor dest
		},
	}

	mustRun(t, cfg, "maven", nil)
	// derived dest = <opt>/maven (directory-style spec).
	assertFileContent(t, filepath.Join(optDir, "maven", "bin", "mvn"), fileContent)
}

// TestPipelineLatestNoStrategyErrors verifies that version="latest" on a
// spec with no real strategy (backend "url") fails, without falling back to
// a default_version.
func TestPipelineLatestNoStrategyErrors(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend: "url",
				Source:  "https://example.com/{{version}}.zip",
				Archive: "zip",
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "latest", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if !errors.Is(err, version.ErrLatestNotImplemented) {
		t.Fatalf("expected ErrLatestNotImplemented, got %v", err)
	}
}

// TestPipelineLatestWithDefaultVersionSuggestsOmittingIt verifies the other
// side of TestPipelineLatestNoStrategyErrors: when the spec DOES have a
// default_version, version="latest" on a no-strategy backend gets the
// friendlier, teaching error instead of the bare ErrLatestNotImplemented.
func TestPipelineLatestWithDefaultVersionSuggestsOmittingIt(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:        "url",
				Source:         "https://example.com/{{version}}.zip",
				Archive:        "zip",
				DefaultVersion: "1.2.3",
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "latest", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "1.2.3") {
		t.Fatalf("error = %v, want it to suggest the default version 1.2.3", err)
	}
	if !strings.Contains(err.Error(), "omit the version") {
		t.Errorf("error = %v, want it to suggest omitting the version", err)
	}
}

// TestPipelineAssetTemplateErrorSurfaces verifies that a spec.Asset template
// referencing an unknown placeholder fails the install instead of silently
// falling back to the URL's basename.
func TestPipelineAssetTemplateErrorSurfaces(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend: "url",
				Source:  "https://example.com/tool-{{version}}.tar.gz",
				Asset:   "tool-{{bogus}}.tar.gz",
				Archive: "tar.gz",
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "resolve asset name") {
		t.Fatalf("expected asset name resolution error, got %v", err)
	}
}

// TestPipelineRejectsExtractWithBinariesFromPlatformOverride verifies the
// same guard sees an [x.<os>] block that sets 'extract' on a spec whose base
// declares 'binaries', and that it fires before the live version resolution.
func TestPipelineRejectsExtractWithBinariesFromPlatformOverride(t *testing.T) {
	isolateState(t)
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Write([]byte(`{"version":"1.0.0"}`))
	}))
	defer srv.Close()

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:        "url",
				Source:         srv.URL + "/tool-{{version}}.tar.gz",
				LatestStrategy: "json",
				LatestURL:      srv.URL + "/latest.json",
				LatestJSON:     "version",
				Archive:        "tar.gz",
				Binaries:       []config.Binary{{From: "a"}, {From: "b"}},
				OSOverrides: map[string]config.PlatformOverride{
					runtime.GOOS: {Extract: "tool"},
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "latest", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("expected a mutually-exclusive error, got %v", err)
	}
	if got := atomic.LoadInt32(&requests); got != 0 {
		t.Errorf("extract+binaries conflict made %d requests, want 0", got)
	}
}

func TestPipelineInstallFile(t *testing.T) {
	isolateState(t)
	binaryContent := []byte("fake-rg-binary")
	tgzData := makeFakeTarGz(binaryContent)
	assetName := "ripgrep-0.1.0-x86_64-unknown-linux-gnu.tar.gz"
	checksum := sha256hex(tgzData)
	checksumFile := fmt.Sprintf("%s  %s\n", checksum, assetName)

	srv := serveGitHubRelease(t, "v0.1.0", route{assetName, tgzData}, route{assetName + ".sha256", []byte(checksumFile)})

	dest := filepath.Join(t.TempDir(), "rg")

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {
				Backend:           "github",
				Repo:              "test/ripgrep",
				Asset:             "ripgrep-{{version}}-x86_64-unknown-linux-gnu.tar.gz",
				Archive:           "tar.gz",
				Extract:           "rg",
				Chmod:             "0755",
				MinimumReleaseAge: "0h", // not what this test exercises
				Verify: config.VerifyConfig{
					SHA256Asset: "{{asset}}.sha256",
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"rg": {
				Use:     "ripgrep",
				Version: "latest",
				Dest:    dest,
			},
		},
	}

	// Redirect the GitHub API and asset requests to the test server without
	// touching any process-global state.
	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}

	err := Run(context.Background(), cfg, "rg", nil, &Hooks{HTTPClient: client})
	if err != nil {
		t.Fatalf("install failed: %v", err)
	}

	// Verify that the file was installed.
	assertFileContent(t, dest, binaryContent)
}

// TestPipelineAssetGlob verifies that a glob asset installs the one matching
// release asset, and that {{asset}} names that asset (not the pattern), so
// the sibling checksum file is found and matched.
func TestPipelineAssetGlob(t *testing.T) {
	isolateState(t)
	binaryContent := []byte("fake-rg-binary")
	tgzData := makeFakeTarGz(binaryContent)
	assetName := "ripgrep-0.1.0-x86_64-unknown-linux-gnu.tar.gz"
	checksumFile := fmt.Sprintf("%s  %s\n", sha256hex(tgzData), assetName)

	srv := serveGitHubRelease(t, "", route{assetName, tgzData}, route{assetName + ".sha256", []byte(checksumFile)})

	dest := filepath.Join(t.TempDir(), "rg")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"ripgrep": {
				Backend: "github",
				Repo:    "test/ripgrep",
				Asset:   "ripgrep-{{version}}-*-linux-gnu.tar.gz",
				Archive: "tar.gz",
				Extract: "rg",
				Verify:  config.VerifyConfig{SHA256Asset: "{{asset}}.sha256"},
			},
		},
		Apps: map[string]config.AppEntry{
			"rg": {Use: "ripgrep", Version: "0.1.0", Dest: dest},
		},
	}

	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}
	mustRun(t, cfg, "rg", &Hooks{HTTPClient: client})
	assertFileContent(t, dest, binaryContent)
}

// TestPipelineErrorShownOnceAndMarked verifies that, on error, the OnFail
// hook is invoked exactly once and the returned error is marked as
// "already shown" (so the caller doesn't reprint it).
func TestPipelineErrorShownOnceAndMarked(t *testing.T) {
	isolateState(t)
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", []byte("payload"))
	wrong := strings.Repeat("0", 128)

	srv := serveBySuffix(t, route{".zip.sha512", []byte(wrong + "\n")}, route{".zip", zipData})

	dest := filepath.Join(t.TempDir(), "maven")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/maven-{{version_major}}/{{version}}/binaries/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
				Verify:          config.VerifyConfig{SHA512Asset: "{{asset}}.sha512"},
			},
		},
		Apps: map[string]config.AppEntry{
			"maven": {Use: "maven", Version: "1.0.0", Dest: dest},
		},
	}

	var failCount int
	var failErr error
	hooks := &Hooks{OnFail: func(err error) { failCount++; failErr = err }}

	err := Run(context.Background(), cfg, "maven", nil, hooks)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if failCount != 1 {
		t.Errorf("OnFail called %d times, want 1", failCount)
	}
	if failErr == nil || !strings.Contains(failErr.Error(), "sha512 mismatch") {
		t.Errorf("OnFail received unexpected error: %v", failErr)
	}
	if !ErrAlreadyShown(err) {
		t.Error("returned error should be marked as already shown")
	}
}

// TestPipelineDebugHook verifies that the pipeline emits debug traces.
func TestPipelineDebugHook(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-mvn")
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", fileContent)
	checksum := sha512hex(zipData)

	srv := serveBySuffix(t, route{".zip.sha512", []byte(checksum + "\n")}, route{".zip", zipData})

	dest := filepath.Join(t.TempDir(), "maven")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/maven-{{version_major}}/{{version}}/binaries/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
				Verify:          config.VerifyConfig{SHA512Asset: "{{asset}}.sha512"},
			},
		},
		Apps: map[string]config.AppEntry{
			"maven": {Use: "maven", Version: "1.0.0", Dest: dest},
		},
	}

	var debugLines []string
	hooks := &Hooks{OnDebug: func(msg string) { debugLines = append(debugLines, msg) }}

	mustRun(t, cfg, "maven", hooks)
	if len(debugLines) == 0 {
		t.Fatal("expected debug output, got none")
	}
	joined := strings.Join(debugLines, "\n")
	for _, want := range []string{"asset name", "sha512 checksum URL", "artifact sha256"} {
		if !strings.Contains(joined, want) {
			t.Errorf("debug output missing %q; got:\n%s", want, joined)
		}
	}
}

type redirectTransport struct {
	base  string
	inner http.RoundTripper
}

func (rt *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req2 := req.Clone(req.Context())
	req2.URL.Scheme = "http"
	req2.URL.Host = strings.TrimPrefix(rt.base, "http://")
	return rt.inner.RoundTrip(req2)
}

// TestExpandHomeFailsWithoutHome verifies that a ~ which cannot be expanded is
// an error rather than a path passed through unchanged: the unexpanded form
// would make the installer create a directory literally named "~".
func TestExpandHomeFailsWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	if got, err := expandHome("~/bin/rg"); err == nil {
		t.Fatalf("expandHome = %q, want an error when the home directory is unknown", got)
	}

	const abs = "/opt/tools/rg"
	if got, err := expandHome(abs); err != nil || got != abs {
		t.Errorf("expandHome(%q) = (%q, %v), want it returned unchanged", abs, got, err)
	}
}

func TestBuildAuxURL(t *testing.T) {
	cases := []struct {
		name        string
		downloadURL string
		assetName   string
		auxName     string
		want        string
		wantErr     bool
	}{
		{
			name:        "happy path",
			downloadURL: "https://example.com/dl/tool-1.0.0.tar.gz",
			assetName:   "tool-1.0.0.tar.gz",
			auxName:     "tool-1.0.0.tar.gz.sha256",
			want:        "https://example.com/dl/tool-1.0.0.tar.gz.sha256",
		},
		{
			name:        "url with query string",
			downloadURL: "https://example.com/dl/tool-1.0.0.tar.gz?token=abc",
			assetName:   "tool-1.0.0.tar.gz",
			auxName:     "tool-1.0.0.tar.gz.sha256",
			wantErr:     true,
		},
		{
			name:        "mismatched asset name",
			downloadURL: "https://example.com/dl/other.tar.gz",
			assetName:   "tool-1.0.0.tar.gz",
			auxName:     "tool-1.0.0.tar.gz.sha256",
			wantErr:     true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := buildAuxURL(c.downloadURL, c.assetName, c.auxName)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Errorf("buildAuxURL() = %q, want %q", got, c.want)
			}
		})
	}
}

// TestPipelineUsesAppNameWhenUseOmitted verifies that an app entry with no
// `use` field resolves the spec by the app's own name — the fallback used by
// a hand-written manifest entry (auto-import always sets Use, but a
// hand-written [apps.ripgrep] with no `use` is a documented, real case).
func TestPipelineUsesAppNameWhenUseOmitted(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-mvn-binary")
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", fileContent)

	srv := serveBySuffix(t, route{".zip", zipData})

	dest := filepath.Join(t.TempDir(), "maven")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			// The spec is registered under the app's own name, "maven".
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
			},
		},
		Apps: map[string]config.AppEntry{
			"maven": {Version: "1.0.0", Dest: dest}, // no Use
		},
	}

	mustRun(t, cfg, "maven", nil)
	if _, err := os.Stat(filepath.Join(dest, "bin", "mvn")); err != nil {
		t.Errorf("installed file not found: %v", err)
	}
}

// TestPipelineUnknownSpecNamesIt verifies that an app whose (resolved) spec
// name isn't in the registry fails with an error naming that spec, rather
// than a generic lookup failure.
func TestPipelineUnknownSpecNamesIt(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "no-such-spec", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), `spec "no-such-spec" not found in registry`) {
		t.Fatalf("error = %v, want it to name the unknown spec", err)
	}
}

// TestPipelineMetaSpecErrors verifies that a manifest app pointing at a
// meta-package fails with an error telling the user to install it by name.
func TestPipelineMetaSpecErrors(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tools": {Backend: "meta", Depends: []string{"rg"}},
		},
		Apps: map[string]config.AppEntry{
			"x": {Use: "tools", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "x")},
		},
	}

	err := Run(context.Background(), cfg, "x", nil, nil)
	if err == nil || !strings.Contains(err.Error(), `meta-package "tools"`) {
		t.Fatalf("error = %v, want it to name the meta-package", err)
	}
}

// TestPipelineUnknownBackendErrors verifies that a spec with a typo'd
// `backend` (e.g. "gihub" instead of "github") fails with an error naming
// the unknown value, rather than a confusing failure further down the
// pipeline.
func TestPipelineUnknownBackendErrors(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {Backend: "gihub", Repo: "test/tool"},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), `unknown backend: "gihub"`) {
		t.Fatalf("error = %v, want it to name the unknown backend", err)
	}
}

// TestPipelineRejectsUnsupportedPlatformWithoutNetwork verifies the
// pre-flight platform check (pipeline.go, before any network access): a spec
// that does not list the running platform fails before any request is made,
// and the error names the supported list.
func TestPipelineRejectsUnsupportedPlatformWithoutNetwork(t *testing.T) {
	isolateState(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			// plan9/mips can never match the platform running this test.
			"tool": {
				Backend:   "url",
				Source:    srv.URL + "/tool-{{version}}.tar.gz",
				Archive:   "tar.gz",
				Platforms: []string{"plan9/mips"},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "is not available for") {
		t.Fatalf("error = %v, want it to name the unsupported platform", err)
	}
	if !strings.Contains(err.Error(), "plan9/mips") {
		t.Errorf("error = %v, want it to name the supported list", err)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("server received %d requests, want 0 (must fail before any network access)", n)
	}
}

// TestPipelineRejectsExtractWithBinaries verifies that a spec setting both
// 'extract' and 'binaries' is rejected: without this guard, len(Binaries) > 0
// loses to Extract != "" in the install-kind switch, so a spec setting both
// would silently install one file and ignore the binaries list.
func TestPipelineRejectsExtractWithBinaries(t *testing.T) {
	isolateState(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:  "url",
				Source:   srv.URL + "/tool-{{version}}.tar.gz",
				Archive:  "tar.gz",
				Extract:  "tool",
				Binaries: []config.Binary{{From: "bin/tool", To: "tool"}},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: t.TempDir()},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("error = %v, want it to mention extract/binaries being mutually exclusive", err)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("server received %d requests, want 0 (must fail before any network access)", n)
	}
}
