package vhx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sub_scribe/internal/ytdlp"
)

// newRunnerSite serves a one-page collection plus the fakeSite login flow, and
// returns a Runner over it whose delegate is the given fake.
func newRunnerSite(t *testing.T, delegate ytdlp.Runner) (*Runner, *fakeSite, *httptest.Server) {
	t.Helper()
	site := &fakeSite{t: t, csrfToken: "csrf-123", email: "user@example.com", password: "hunter2", sessionID: "sess-abc"}
	mux := http.NewServeMux()
	mux.Handle("/login", site.handler())
	mux.Handle("/browse", site.handler())
	fixture := loadFixture(t, "collection_last_page.html")
	mux.HandleFunc("/collection", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, fixture)
	})
	mux.HandleFunc("/videos/110326-vimeo-sandra-lemke", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `<meta property="og:site_name" content="EWU Plus">`+
			`<meta property="og:title" content="Cops Catch Parents &amp; More">`+
			`<meta property="og:description" content="A case.">`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	session, err := NewSession(server.URL,
		Credentials{Email: "user@example.com", Password: "hunter2"},
		filepath.Join(t.TempDir(), "cookies.txt"), server.Client())
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	return NewRunner(session, NewCatalog(server.Client()), delegate), site, server
}

func TestIndexConvertsItemsToEntries(t *testing.T) {
	runner, _, server := newRunnerSite(t, &ytdlp.FakeRunner{})

	entries, err := runner.Index(context.Background(), server.URL+"/collection", ytdlp.IndexOptions{})
	if err != nil {
		t.Fatalf("Index() error = %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}
	first := entries[0]
	if !strings.HasSuffix(first.ExternalID, "/videos/121125-vimeo-archuleta") {
		t.Errorf("external id = %q, want the watch-page URL", first.ExternalID)
	}
	if first.Uploader != "EWU Plus" {
		t.Errorf("uploader = %q, want site name", first.Uploader)
	}
	want := time.Date(2025, 12, 11, 0, 0, 0, 0, time.UTC)
	if !first.UploadDate.Equal(want) {
		t.Errorf("upload date = %v, want %v (from slug)", first.UploadDate, want)
	}
}

func TestIndexFiltersByDateAfterWithoutStoppingTheWalk(t *testing.T) {
	runner, _, server := newRunnerSite(t, &ytdlp.FakeRunner{})

	// The fixture's items are dated 2025-12-11, 2026-02-06 and 2025-12-10, in
	// that page order — deliberately not newest-first. A cutoff between them
	// must keep the newer middle item even though an older one precedes it.
	entries, err := runner.Index(context.Background(), server.URL+"/collection", ytdlp.IndexOptions{DateAfter: "20260101"})
	if err != nil {
		t.Fatalf("Index() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry after cutoff, got %d", len(entries))
	}
	if !strings.Contains(entries[0].ExternalID, "020626") {
		t.Errorf("surviving entry = %q, want the 2026-02-06 item", entries[0].ExternalID)
	}
}

func TestDownloadSignsInAndHandsSessionCookiesToDelegate(t *testing.T) {
	var gotURL, gotCookies string
	delegate := &ytdlp.FakeRunner{
		DownloadFunc: func(_ context.Context, url string, opts ytdlp.DownloadOptions, _ ytdlp.ProgressFunc) (ytdlp.DownloadResult, error) {
			gotURL, gotCookies = url, opts.CookiesPath
			return ytdlp.DownloadResult{FilePath: "/out/file.mp4"}, nil
		},
	}
	runner, site, server := newRunnerSite(t, delegate)

	watchURL := server.URL + "/videos/110326-vimeo-sandra-lemke"
	// The caller resolves YouTube cookies; the runner must replace them.
	_, err := runner.Download(context.Background(), watchURL, ytdlp.DownloadOptions{CookiesPath: "/config/cookies.txt"}, nil)
	if err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if site.loginPosts != 1 {
		t.Errorf("login posts = %d, want 1", site.loginPosts)
	}
	if gotURL != watchURL {
		t.Errorf("delegate url = %q, want %q", gotURL, watchURL)
	}
	if !strings.HasSuffix(gotCookies, "cookies.txt") || gotCookies == "/config/cookies.txt" {
		t.Errorf("delegate cookies = %q, want the session's own cookie file", gotCookies)
	}
}

func TestDownloadFailsWhenLoginFails(t *testing.T) {
	delegate := &ytdlp.FakeRunner{
		DownloadFunc: func(_ context.Context, _ string, _ ytdlp.DownloadOptions, _ ytdlp.ProgressFunc) (ytdlp.DownloadResult, error) {
			t.Fatal("delegate must not be called when login fails")
			return ytdlp.DownloadResult{}, nil
		},
	}
	runner, site, server := newRunnerSite(t, delegate)
	site.password = "changed-at-the-site"

	if _, err := runner.Download(context.Background(), server.URL+"/videos/x", ytdlp.DownloadOptions{}, nil); err == nil {
		t.Fatal("expected error when login fails, got nil")
	}
}

func TestMetadataReadsPageTagsAndSlugDate(t *testing.T) {
	runner, _, server := newRunnerSite(t, &ytdlp.FakeRunner{})

	watchURL := server.URL + "/videos/110326-vimeo-sandra-lemke"
	entry, err := runner.Metadata(context.Background(), watchURL, "")
	if err != nil {
		t.Fatalf("Metadata() error = %v", err)
	}
	if entry.Title != "Cops Catch Parents & More" {
		t.Errorf("title = %q", entry.Title)
	}
	if entry.Uploader != "EWU Plus" {
		t.Errorf("uploader = %q", entry.Uploader)
	}
	want := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	if !entry.UploadDate.Equal(want) {
		t.Errorf("upload date = %v, want %v", entry.UploadDate, want)
	}
	if entry.ExternalID != watchURL {
		t.Errorf("external id = %q, want the watch URL", entry.ExternalID)
	}
}

func TestArtworkUsesCollectionKeyArt(t *testing.T) {
	runner, _, server := newRunnerSite(t, &ytdlp.FakeRunner{})

	art, err := runner.Artwork(context.Background(), server.URL+"/collection", "")
	if err != nil {
		t.Fatalf("Artwork() error = %v", err)
	}
	if art.PosterURL == "" || art.PosterURL != art.BackgroundURL {
		t.Errorf("artwork = %+v, want og:image as both poster and backdrop", art)
	}
	if !strings.Contains(art.PosterURL, "vimeocdn.com") {
		t.Errorf("poster url = %q, want the fixture's og:image", art.PosterURL)
	}
}
