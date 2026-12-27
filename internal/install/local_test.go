package install

// Pipeline tests for file:// sources.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/enr/paq/internal/config"
)

// fileURL returns the file:// URL of an absolute path.
func fileURL(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // Windows drive letter
	}
	return fileScheme + path
}

func localConfig(source, dest string) *config.Config {
	return &config.Config{
		Specs: map[string]config.Spec{
			"mytool": {Backend: "url", Source: source, Binaries: []config.Binary{{To: "mytool"}}, Origin: config.OriginUser},
		},
		Apps: map[string]config.AppEntry{"mytool": {Version: "dev", Dest: dest}},
	}
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
}

// TestPipelineLocalSource verifies the rebuild cycle of a file:// source: it
// installs without a verification warning, is skipped while unchanged, is
// reinstalled once changed, and stays installed when the source goes away.
func TestPipelineLocalSource(t *testing.T) {
	isolateState(t)
	cache := filepath.Join(t.TempDir(), "cache")
	t.Setenv("PAQ_DOWNLOAD_CACHE", cache)
	src := filepath.Join(t.TempDir(), "mytool-build")
	dest := t.TempDir()
	installed := filepath.Join(dest, "mytool")
	cfg := localConfig(fileURL(src), dest)

	var warnings []string
	var last Result
	run := func() {
		t.Helper()
		warnings = nil
		mustRun(t, cfg, "mytool", &Hooks{
			OnWarn:   func(msg string) { warnings = append(warnings, msg) },
			OnResult: func(r Result) { last = r },
		})
	}

	writeFile(t, src, []byte("one"))
	run()
	assertFileContent(t, installed, []byte("one"))
	if len(warnings) > 0 {
		t.Errorf("unexpected warnings: %q", warnings)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(installed); err != nil || info.Mode().Perm()&0100 == 0 {
			t.Errorf("installed file is not executable: %v, %v", info, err)
		}
	}

	run()
	if !last.AlreadyInstalled {
		t.Error("an unchanged source should be skipped")
	}

	writeFile(t, src, []byte("two"))
	run()
	if last.AlreadyInstalled {
		t.Error("a changed source should be reinstalled")
	}
	assertFileContent(t, installed, []byte("two"))

	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	run()
	if !last.AlreadyInstalled || len(warnings) != 1 {
		t.Errorf("a missing source should keep the installed copy with one warning: %+v, %q", last, warnings)
	}
	assertFileContent(t, installed, []byte("two"))

	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("local files should not enter the download cache: %v", err)
	}
}

// TestPipelineLocalArchiveChecksum verifies a local archive checked against a
// checksum file next to it, and refused once the two disagree.
func TestPipelineLocalArchiveChecksum(t *testing.T) {
	isolateState(t)
	dir, dest := t.TempDir(), t.TempDir()
	zip := makeFakeZip("top", "mytool", []byte("zipped"))
	src := filepath.Join(dir, "mytool.zip")
	writeFile(t, src, zip)
	writeFile(t, src+".sha256", []byte(sha256hex(zip)))

	cfg := localConfig(fileURL(src), dest)
	spec := cfg.Specs["mytool"]
	spec.Archive = "zip"
	spec.Binaries = []config.Binary{{From: "mytool"}}
	spec.Verify.SHA256Asset = "{{asset}}.sha256"
	cfg.Specs["mytool"] = spec
	mustRun(t, cfg, "mytool", &Hooks{RequireVerify: true})
	assertFileContent(t, filepath.Join(dest, "mytool"), []byte("zipped"))

	writeFile(t, src, makeFakeZip("top", "mytool", []byte("tampered")))
	if err := Run(t.Context(), cfg, "mytool", nil, &Hooks{}); err == nil {
		t.Error("expected a checksum mismatch")
	}
	assertFileContent(t, filepath.Join(dest, "mytool"), []byte("zipped"))
}

func TestPipelineLocalSourceErrors(t *testing.T) {
	isolateState(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "mytool")
	writeFile(t, src, []byte("x"))

	for name, tc := range map[string]struct {
		source, origin string
		hooks          Hooks
		want           string
	}{
		"registry recipe": {fileURL(src), config.OriginRegistry, Hooks{}, "only allowed in the manifest"},
		"embedded recipe": {fileURL(src), config.OriginEmbedded, Hooks{}, "only allowed in the manifest"},
		"strict mode":     {fileURL(src), config.OriginUser, Hooks{RequireVerify: true}, "strict verification"},
		"directory":       {fileURL(dir), config.OriginUser, Hooks{}, "is a directory"},
		"relative path":   {"file://build/mytool", config.OriginUser, Hooks{}, "invalid file URL"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := localConfig(tc.source, t.TempDir())
			spec := cfg.Specs["mytool"]
			spec.Origin = tc.origin
			cfg.Specs["mytool"] = spec
			err := Run(t.Context(), cfg, "mytool", nil, &tc.hooks)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestLocalPathHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	got, err := localPath("file://~/dev/mytool")
	if want := filepath.Join(home, "dev", "mytool"); err != nil || got != want {
		t.Errorf("localPath = %q, %v, want %q", got, err, want)
	}
}
