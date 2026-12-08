package install

// Pipeline tests for artifact verification: checksums, minisign signatures
// and the require-verify policy.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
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
	"github.com/jedisct1/go-minisign"
)

// TestPipelineSHA512URLBackend verifies installation via the "url" backend
// with sha512 verification from a "bare hash" checksum file (Apache Maven layout).
func TestPipelineSHA512URLBackend(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-mvn-binary")
	zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", fileContent)
	checksum := sha512hex(zipData) // bare hash, no filename

	srv := serveBySuffix(t, route{".zip.sha512", []byte(checksum + "\n")}, route{".zip", zipData})

	dest := filepath.Join(t.TempDir(), "maven")

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"maven": {
				Backend:         "url",
				Source:          srv.URL + "/maven-{{version_major}}/{{version}}/binaries/apache-maven-{{version}}-bin.zip",
				Archive:         "zip",
				StripComponents: 1,
				Verify: config.VerifyConfig{
					SHA512Asset: "{{asset}}.sha512",
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"maven": {
				Use:     "maven",
				Version: "1.0.0",
				Dest:    dest,
			},
		},
	}

	mustRun(t, cfg, "maven", nil)

	assertFileContent(t, filepath.Join(dest, "bin", "mvn"), fileContent)
}

// TestPipelineSHA512Mismatch verifies that a wrong sha512 checksum makes the
// install fail without creating the destination.
func TestPipelineSHA512Mismatch(t *testing.T) {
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

	if err := Run(context.Background(), cfg, "maven", nil, nil); err == nil {
		t.Error("expected error for sha512 mismatch, got nil")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("dest should not exist after failed install")
	}
}

// TestPipelineWarnsWhenNoVerify verifies that the pipeline emits a warning
// (OnWarn hook) when the spec configures no verification.
// TestPipelineNoVerifyWarning covers both sides of the "no verification
// configured" warning: it must fire when the spec has no Verify block, and
// must not fire when one is configured.
func TestPipelineNoVerifyWarning(t *testing.T) {
	for _, tc := range []struct {
		name       string
		verify     config.VerifyConfig
		wantWarn   bool
		wantSuffix string
	}{
		{name: "no verify block configured", wantWarn: true},
		{name: "verify configured", verify: config.VerifyConfig{SHA512Asset: "{{asset}}.sha512"}, wantWarn: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateState(t)
			zipData := makeFakeZip("apache-maven-1.0.0", "bin/mvn", []byte("payload"))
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
						Verify:          tc.verify,
					},
				},
				Apps: map[string]config.AppEntry{
					"maven": {Use: "maven", Version: "1.0.0", Dest: dest},
				},
			}

			var warnings []string
			hooks := &Hooks{OnWarn: func(msg string) { warnings = append(warnings, msg) }}

			mustRun(t, cfg, "maven", hooks)
			if tc.wantWarn {
				if len(warnings) == 0 {
					t.Fatal("expected a warning when no verification is configured, got none")
				}
				if !strings.Contains(warnings[0], "no verification") {
					t.Errorf("unexpected warning message: %q", warnings[0])
				}
			} else if len(warnings) != 0 {
				t.Errorf("expected no warning when verification is configured, got: %v", warnings)
			}
		})
	}
}

func TestPipelineChecksumMismatch(t *testing.T) {
	isolateState(t)
	binaryContent := []byte("fake-rg-binary")
	tgzData := makeFakeTarGz(binaryContent)
	assetName := "ripgrep-0.1.0-x86_64-unknown-linux-gnu.tar.gz"
	// Deliberately wrong checksum.
	wrongChecksum := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	checksumFile := fmt.Sprintf("%s  %s\n", wrongChecksum, assetName)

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

	client := &http.Client{Transport: &redirectTransport{base: srv.URL, inner: http.DefaultTransport}}

	err := Run(context.Background(), cfg, "rg", nil, &Hooks{HTTPClient: client})
	if err == nil {
		t.Error("expected error for checksum mismatch, got nil")
	}

	// dest must NOT have been created.
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("dest should not exist after failed install")
	}
}

// TestPipelineMinisignWithoutSHA256AssetFails verifies that a spec configuring
// minisign without sha256_asset is rejected before any network access: the
// signature is verified against the checksum file, so without it the check
// would otherwise be silently skipped while looking enabled.
func TestPipelineMinisignWithoutSHA256AssetFails(t *testing.T) {
	isolateState(t)
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend: "url",
				Source:  "https://unreachable.invalid/tool-{{version}}.tar.gz",
				Archive: "tar.gz",
				Verify: config.VerifyConfig{
					Minisign: config.MinisignConfig{
						PublicKey:   "RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3",
						SignedAsset: "{{asset}}.minisig",
					},
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: t.TempDir()},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil {
		t.Fatal("expected error for minisign without sha256_asset, got nil")
	}
	if !strings.Contains(err.Error(), "sha256_asset") {
		t.Errorf("error = %q, want mention of sha256_asset", err)
	}
}

// TestPipelineHalfConfiguredMinisignFails verifies that setting only one of
// public_key/signed_asset is rejected instead of being silently ignored.
func TestPipelineHalfConfiguredMinisignFails(t *testing.T) {
	isolateState(t)
	for name, ms := range map[string]config.MinisignConfig{
		"only public_key":   {PublicKey: "RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"},
		"only signed_asset": {SignedAsset: "{{asset}}.minisig"},
	} {
		cfg := &config.Config{
			Specs: map[string]config.Spec{
				"tool": {
					Backend: "url",
					Source:  "https://unreachable.invalid/tool-{{version}}.tar.gz",
					Archive: "tar.gz",
					Verify: config.VerifyConfig{
						SHA256Asset: "{{asset}}.sha256",
						Minisign:    ms,
					},
				},
			},
			Apps: map[string]config.AppEntry{
				"tool": {Use: "tool", Version: "1.0.0", Dest: t.TempDir()},
			},
		}

		err := Run(context.Background(), cfg, "tool", nil, nil)
		if err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
		if !strings.Contains(err.Error(), "public_key and signed_asset") {
			t.Errorf("%s: error = %q, want mention of public_key and signed_asset", name, err)
		}
	}
}

func TestFilesha256(t *testing.T) {
	if _, err := filesha256(filepath.Join(t.TempDir(), "nonexistent")); err == nil {
		t.Error("expected error for nonexistent path, got nil")
	}

	content := []byte("hello paq")
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, content, 0644); err != nil {
		t.Fatal(err)
	}
	got, err := filesha256(f)
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256hex(content); got != want {
		t.Errorf("filesha256() = %q, want %q", got, want)
	}
}

// TestPipelineSHA256URLAndJSON verifies a checksum published only by an API:
// sha256_url points at a document that is not a sibling of the asset, and
// sha256_json selects the hash inside it.
func TestPipelineSHA256URLAndJSON(t *testing.T) {
	isolateState(t)
	fileContent := []byte("fake-tool-binary")
	tgzData := makeFakeTarGz(fileContent)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/checksums/" + runtime.GOOS:
			// The hash lives in a JSON API, under a path of its own: nothing
			// about this URL can be derived from the asset's.
			w.Write([]byte(`{"build":{"digest":"sha256:` + sha256hex(tgzData) + `"}}`))
		case "/dl/tool-1.0.0.tar.gz":
			w.Write(tgzData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "tool")
	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend:         "url",
				Source:          srv.URL + "/dl/tool-{{version}}.tar.gz",
				Archive:         "tar.gz",
				StripComponents: 1,
				Verify: config.VerifyConfig{
					SHA256URL:  srv.URL + "/api/checksums/{{os}}",
					SHA256JSON: "build.digest",
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	mustRun(t, cfg, "tool", nil)
	assertFileContent(t, filepath.Join(dest, "rg"), fileContent)
}

// TestPipelineSHA256JSONMismatch verifies that a hash read from JSON is
// actually enforced: a wrong one must fail the install, not be ignored.
func TestPipelineSHA256JSONMismatch(t *testing.T) {
	isolateState(t)
	tgzData := makeFakeTarGz([]byte("fake-tool-binary"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".json") {
			w.Write([]byte(`{"digest":"` + strings.Repeat("0", 64) + `"}`))
			return
		}
		w.Write(tgzData)
	}))
	defer srv.Close()

	cfg := &config.Config{
		Specs: map[string]config.Spec{
			"tool": {
				Backend: "url",
				Source:  srv.URL + "/tool-{{version}}.tar.gz",
				Archive: "tar.gz",
				Verify: config.VerifyConfig{
					SHA256URL:  srv.URL + "/checksums.json",
					SHA256JSON: "digest",
				},
			},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: t.TempDir()},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil {
		t.Fatal("expected a checksum mismatch, got nil")
	}
	if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("error = %q, want a sha256 mismatch", err)
	}
}

// TestPipelineRejectsIncoherentSHA256Config verifies the two configurations
// that cannot mean anything are rejected before any network access.
func TestPipelineRejectsIncoherentSHA256Config(t *testing.T) {
	isolateState(t)
	cases := map[string]struct {
		verify config.VerifyConfig
		want   string
	}{
		"both sources": {
			verify: config.VerifyConfig{
				SHA256Asset: "{{asset}}.sha256",
				SHA256URL:   "https://unreachable.invalid/checksums.json",
			},
			want: "mutually exclusive",
		},
		"selector without a document": {
			verify: config.VerifyConfig{SHA256JSON: "digest"},
			want:   "sha256_json requires",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{
				Specs: map[string]config.Spec{
					"tool": {
						Backend: "url",
						Source:  "https://unreachable.invalid/tool-{{version}}.tar.gz",
						Archive: "tar.gz",
						Verify:  tc.verify,
					},
				},
				Apps: map[string]config.AppEntry{
					"tool": {Use: "tool", Version: "1.0.0", Dest: t.TempDir()},
				},
			}
			err := Run(context.Background(), cfg, "tool", nil, nil)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want mention of %q", err, tc.want)
			}
		})
	}
}

// newTestMinisignKey generates a throwaway minisign keypair for signing test
// fixtures, and returns the private key plus the base64-encoded public key
// (the string form a [config.MinisignConfig.PublicKey] field holds).
func newTestMinisignKey(t *testing.T) (minisign.PrivateKey, string) {
	t.Helper()
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var sk minisign.PrivateKey
	sk.SignatureAlgorithm = [2]byte{'E', 'd'}
	copy(sk.SecretKey[:], edPriv)

	pk := sk.PublicKey()
	raw := make([]byte, 0, 42)
	raw = append(raw, pk.SignatureAlgorithm[:]...)
	raw = append(raw, pk.KeyId[:]...)
	raw = append(raw, pk.PublicKey[:]...)
	return sk, base64.StdEncoding.EncodeToString(raw)
}

// signMinisig signs data with sk and returns the encoded .minisig contents.
func signMinisig(t *testing.T, sk minisign.PrivateKey, data []byte) []byte {
	t.Helper()
	sig, err := sk.Sign(data, minisign.SignOptions{Hashed: true})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return sig.Encode()
}

// minisignFixtureSpec returns a "url"-backend spec configured with sha256 +
// minisign verification, for the TestPipelineVerifiesMinisignSignatureOfChecksum
// family of tests below. The served asset is named "tool-1.0.0.tar.gz".
func minisignFixtureSpec(srvURL, pubKey string) config.Spec {
	return config.Spec{
		Backend: "url",
		Source:  srvURL + "/tool-{{version}}.tar.gz",
		Archive: "tar.gz",
		Extract: "rg", // basename inside makeFakeTarGz's fixture entry
		Verify: config.VerifyConfig{
			SHA256Asset: "{{asset}}.sha256",
			Minisign: config.MinisignConfig{
				PublicKey:   pubKey,
				SignedAsset: "{{asset}}.sha256.minisig",
			},
		},
	}
}

// TestPipelineVerifiesMinisignSignatureOfChecksum verifies the end-to-end
// happy path: a correctly signed checksum file lets a minisign-configured
// install succeed. Before this test, no pipeline test ever configured a
// valid [verify.minisign] spec end-to-end (AUDIT-TESTS.md §4.1): the
// verify.CheckMinisign call at pipeline.go's signature-verification step was
// never exercised, so deleting it left the suite green.
func TestPipelineVerifiesMinisignSignatureOfChecksum(t *testing.T) {
	isolateState(t)
	sk, pubKey := newTestMinisignKey(t)

	binaryContent := []byte("fake-rg-binary")
	tgzData := makeFakeTarGz(binaryContent)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checksumFile := fmt.Sprintf("%s  tool-1.0.0.tar.gz\n", sha256hex(tgzData))
		switch {
		case strings.HasSuffix(r.URL.Path, ".sha256.minisig"):
			w.Write(signMinisig(t, sk, []byte(checksumFile)))
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			w.Write([]byte(checksumFile))
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			w.Write(tgzData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec := minisignFixtureSpec(srv.URL, pubKey)
	dest := filepath.Join(t.TempDir(), "rg")
	cfg := &config.Config{
		Specs: map[string]config.Spec{"tool": spec},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: dest},
		},
	}

	mustRun(t, cfg, "tool", nil)
	assertFileContent(t, dest, binaryContent)
}

// TestPipelineRejectsBadMinisignSignature verifies that a checksum file
// signed by a different key fails the install, names the signature in the
// error, and never reaches the artifact endpoint: the signature is checked
// before the artifact is downloaded (pipeline.go step 8, before step 9).
func TestPipelineRejectsBadMinisignSignature(t *testing.T) {
	isolateState(t)
	_, pubKey := newTestMinisignKey(t)
	other, _ := newTestMinisignKey(t)

	tgzData := makeFakeTarGz([]byte("fake-rg-binary"))
	var artifactRequests atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checksumFile := fmt.Sprintf("%s  tool-1.0.0.tar.gz\n", sha256hex(tgzData))
		switch {
		case strings.HasSuffix(r.URL.Path, ".sha256.minisig"):
			w.Write(signMinisig(t, other, []byte(checksumFile))) // signed by a different key
		case strings.HasSuffix(r.URL.Path, ".sha256"):
			w.Write([]byte(checksumFile))
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			artifactRequests.Add(1)
			w.Write(tgzData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec := minisignFixtureSpec(srv.URL, pubKey)
	cfg := &config.Config{
		Specs: map[string]config.Spec{"tool": spec},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "rg")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil {
		t.Fatal("expected an error for a signature made by a different key")
	}
	if !strings.Contains(err.Error(), "signature") {
		t.Errorf("error = %q, want it to mention the signature", err)
	}
	if n := artifactRequests.Load(); n != 0 {
		t.Errorf("artifact endpoint was requested %d times, want 0 (signature must be checked before download)", n)
	}
}

// TestPipelineRejectsTamperedChecksumWithValidSignature verifies that a
// signature valid for the original checksum body does not validate a
// checksum file whose content has since been altered: the install must fail
// at the signature step, not treat the tampered checksum as trusted.
func TestPipelineRejectsTamperedChecksumWithValidSignature(t *testing.T) {
	isolateState(t)
	sk, pubKey := newTestMinisignKey(t)

	tgzData := makeFakeTarGz([]byte("fake-rg-binary"))
	originalChecksum := fmt.Sprintf("%s  tool-1.0.0.tar.gz\n", sha256hex(tgzData))
	signature := signMinisig(t, sk, []byte(originalChecksum))
	// Tampered: a different (still well-formed) checksum line, e.g. pointing
	// at an attacker-controlled hash, served in place of the signed one.
	tamperedChecksum := "0000000000000000000000000000000000000000000000000000000000000000  tool-1.0.0.tar.gz\n"

	srv := serveBySuffix(t, route{".sha256.minisig", signature}, route{".sha256", []byte(tamperedChecksum)}, route{".tar.gz", tgzData})

	spec := minisignFixtureSpec(srv.URL, pubKey)
	cfg := &config.Config{
		Specs: map[string]config.Spec{"tool": spec},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "rg")},
		},
	}

	err := Run(context.Background(), cfg, "tool", nil, nil)
	if err == nil {
		t.Fatal("expected an error for a tampered checksum file")
	}
	if !strings.Contains(err.Error(), "signature") {
		t.Errorf("error = %q, want it to mention the signature", err)
	}
}

// TestPipelineRequireVerifyRejectsUnverifiedRecipe checks strict mode: a
// recipe with no checksum or signature must fail before anything is
// downloaded.
func TestPipelineRequireVerifyRejectsUnverifiedRecipe(t *testing.T) {
	isolateState(t)

	var downloads atomic.Int32
	cfg := unverifiedToolConfig(t, &downloads)
	err := Run(context.Background(), cfg, "tool", nil, &Hooks{RequireVerify: true})
	if err == nil || !strings.Contains(err.Error(), "no verification configured") {
		t.Fatalf("Run() error = %v, want a strict-verification failure", err)
	}
	if got := downloads.Load(); got != 0 {
		t.Errorf("made %d downloads, want 0", got)
	}
}

// TestPipelineIgnoresRequireVerifyEnv: cmd/paq resolves PAQ_REQUIRE_VERIFY
// into Hooks.RequireVerify, so strict mode has one source in the pipeline.
func TestPipelineIgnoresRequireVerifyEnv(t *testing.T) {
	isolateState(t)
	t.Setenv("PAQ_REQUIRE_VERIFY", "1")

	var downloads atomic.Int32
	cfg := unverifiedToolConfig(t, &downloads)
	if err := Run(context.Background(), cfg, "tool", nil, &Hooks{}); err != nil {
		t.Fatalf("Run() error = %v, want the install to go ahead with only a warning", err)
	}
}

// unverifiedToolConfig serves tool 1.0.0 from a recipe with no checksum or
// signature, counting the downloads.
func unverifiedToolConfig(t *testing.T, downloads *atomic.Int32) *config.Config {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Write(makeFakeZip("tool-1.0.0", "bin/tool", []byte("payload")))
	}))
	t.Cleanup(srv.Close)
	return &config.Config{
		Specs: map[string]config.Spec{
			"tool": {Backend: "url", Source: srv.URL + "/tool-{{version}}.zip", Archive: "zip"},
		},
		Apps: map[string]config.AppEntry{
			"tool": {Use: "tool", Version: "1.0.0", Dest: filepath.Join(t.TempDir(), "tool")},
		},
	}
}
