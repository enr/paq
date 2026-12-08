package version

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGitHubReleaseProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/test/repo/releases/latest" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"tag_name": "v14.1.1"})
	}))
	defer srv.Close()

	client := &http.Client{
		Transport: &prefixRoundTripper{base: srv.URL, inner: http.DefaultTransport},
	}

	p := GitHubReleaseProvider{Repo: "test/repo", HTTPClient: client}
	ver, tag, err := p.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ver != "14.1.1" {
		t.Errorf("version = %q, want 14.1.1", ver)
	}
	if tag != "v14.1.1" {
		t.Errorf("tag = %q, want v14.1.1", tag)
	}
}

func TestGitHubReleaseProviderMinimumAge(t *testing.T) {
	now := time.Now()
	releases := []map[string]any{
		{"tag_name": "v3.1.0", "published_at": now.Add(-30 * time.Minute), "draft": false, "prerelease": false}, // too new, the newest: pending
		{"tag_name": "v3.0.0", "published_at": now.Add(-1 * time.Hour), "draft": false, "prerelease": false},    // too new, not the newest
		{"tag_name": "v2.9.0", "published_at": now.Add(-48 * time.Hour), "draft": false, "prerelease": true},    // old enough but a prerelease
		{"tag_name": "v2.8.0", "published_at": now.Add(-48 * time.Hour), "draft": true, "prerelease": false},    // old enough but a draft
		{"tag_name": "v2.7.0", "published_at": now.Add(-48 * time.Hour), "draft": false, "prerelease": false},   // first eligible
		{"tag_name": "v2.6.0", "published_at": now.Add(-72 * time.Hour), "draft": false, "prerelease": false},   // also eligible, but older
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/test/repo/releases" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		json.NewEncoder(w).Encode(releases)
	}))
	defer srv.Close()

	client := &http.Client{Transport: &prefixRoundTripper{base: srv.URL, inner: http.DefaultTransport}}
	p := GitHubReleaseProvider{Repo: "test/repo", MinimumAge: 24 * time.Hour, HTTPClient: client}

	ver, tag, err := p.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ver != "2.7.0" || tag != "v2.7.0" {
		t.Errorf("Resolve() = (%q, %q), want (2.7.0, v2.7.0)", ver, tag)
	}

	// The newest release skipped for its age is reported as pending, not a
	// later (older) one also skipped for its age.
	_, _, pending, err := p.ResolveWithPending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pending == nil || pending.Version != "3.1.0" {
		t.Fatalf("pending = %+v, want version 3.1.0", pending)
	}
	if want := pending.PublishedAt.Add(24 * time.Hour); !pending.EligibleAt.Equal(want) {
		t.Errorf("pending.EligibleAt = %v, want %v", pending.EligibleAt, want)
	}
}

func TestGitHubReleaseProviderMinimumAgePaginates(t *testing.T) {
	now := time.Now()
	old := []map[string]any{{"tag_name": "v1.5.0", "published_at": now.Add(-72 * time.Hour)}}

	// Page 1 is a full page (githubReleasesPerPage) of too-new releases;
	// the eligible release only shows up on page 2.
	page1 := make([]map[string]any, githubReleasesPerPage)
	for i := range page1 {
		page1[i] = map[string]any{
			"tag_name":     fmt.Sprintf("v9.9.%d", i),
			"published_at": now,
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/test/repo/releases" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			json.NewEncoder(w).Encode(page1)
		case "2":
			json.NewEncoder(w).Encode(old)
		default:
			json.NewEncoder(w).Encode([]any{})
		}
	}))
	defer srv.Close()

	client := &http.Client{Transport: &prefixRoundTripper{base: srv.URL, inner: http.DefaultTransport}}
	p := GitHubReleaseProvider{Repo: "test/repo", MinimumAge: 24 * time.Hour, HTTPClient: client}

	ver, _, err := p.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ver != "1.5.0" {
		t.Errorf("Resolve() version = %q, want 1.5.0", ver)
	}
}

func TestGitHubReleaseProviderMinimumAgeNoneEligible(t *testing.T) {
	now := time.Now()
	releases := []map[string]any{{"tag_name": "v3.0.0", "published_at": now}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(releases)
	}))
	defer srv.Close()

	client := &http.Client{Transport: &prefixRoundTripper{base: srv.URL, inner: http.DefaultTransport}}
	p := GitHubReleaseProvider{Repo: "test/repo", MinimumAge: 24 * time.Hour, HTTPClient: client}

	if _, _, err := p.Resolve(context.Background()); err == nil {
		t.Error("expected an error when no release satisfies minimum_release_age, got nil")
	}
}

// TestGitHubReleaseProviderMinimumAgeCutoffIsInclusive pins the clock to
// verify the exact boundary: a release published exactly MinimumAge ago is
// eligible, one published a second later is held back as pending.
func TestGitHubReleaseProviderMinimumAgeCutoffIsInclusive(t *testing.T) {
	fixed := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	pinClock(t, fixed)
	releases := []map[string]any{
		{"tag_name": "v2.0.0", "published_at": fixed.Add(-24*time.Hour + time.Second)}, // 1s short of the minimum age
		{"tag_name": "v1.0.0", "published_at": fixed.Add(-24 * time.Hour)},             // exactly the minimum age
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			json.NewEncoder(w).Encode([]any{})
			return
		}
		json.NewEncoder(w).Encode(releases)
	}))
	defer srv.Close()

	client := &http.Client{Transport: &prefixRoundTripper{base: srv.URL, inner: http.DefaultTransport}}
	p := GitHubReleaseProvider{Repo: "test/repo", MinimumAge: 24 * time.Hour, HTTPClient: client}
	ver, _, pending, err := p.ResolveWithPending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ver != "1.0.0" {
		t.Errorf("version = %q, want 1.0.0 (published exactly 24h ago)", ver)
	}
	if pending == nil || pending.Version != "2.0.0" {
		t.Fatalf("pending = %+v, want 2.0.0 (1s short of 24h)", pending)
	}
	if want := fixed.Add(time.Second); !pending.EligibleAt.Equal(want) {
		t.Errorf("pending.EligibleAt = %v, want %v", pending.EligibleAt, want)
	}
}

// pinClock makes the package clock return fixed for the rest of the test.
func pinClock(t *testing.T, fixed time.Time) {
	t.Helper()
	prev := now
	now = func() time.Time { return fixed }
	t.Cleanup(func() { now = prev })
}

// prefixRoundTripper redirects every request to a test server.
type prefixRoundTripper struct {
	base  string
	inner http.RoundTripper
}

func (rt *prefixRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	// Replace the host with the test server, keeping the path and query.
	req2 := req.Clone(req.Context())
	req2.URL.Scheme = "http"
	req2.URL.Host = rt.base[len("http://"):]
	return rt.inner.RoundTrip(req2)
}
