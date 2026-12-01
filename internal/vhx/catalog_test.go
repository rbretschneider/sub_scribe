package vhx

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// loadFixture reads a captured real-world page from testdata.
func loadFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", name, err)
	}
	return string(data)
}

const fixturePageURL = "https://www.ewuplus.com/bodycam-real-encounters-1"

func TestParsePageReadsItemsFromRealMarkup(t *testing.T) {
	page, err := ParsePage(loadFixture(t, "collection_with_more.html"), fixturePageURL)
	if err != nil {
		t.Fatalf("ParsePage() error = %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(page.Items))
	}

	first := page.Items[0]
	if first.ID != 3899075 {
		t.Errorf("first item id = %d, want 3899075", first.ID)
	}
	if first.Slug != "121125-vimeo-archuleta" {
		t.Errorf("first item slug = %q", first.Slug)
	}
	if first.PageURL != "https://www.ewuplus.com/videos/121125-vimeo-archuleta" {
		t.Errorf("first item page url = %q", first.PageURL)
	}
	if first.Title != "Boyfriend Calls 911 on Girlfriend, Instantly Regrets It" {
		t.Errorf("first item title = %q", first.Title)
	}
	if first.Duration != 19*time.Minute+47*time.Second {
		t.Errorf("first item duration = %v", first.Duration)
	}
	if !strings.Contains(first.Description, "A man calls 911 during an argument") {
		t.Errorf("first item description = %q", first.Description)
	}
	if strings.Contains(first.Description, "<p>") {
		t.Errorf("description retains markup: %q", first.Description)
	}
}

func TestParsePageReadsSiteName(t *testing.T) {
	page, err := ParsePage(loadFixture(t, "collection_with_more.html"), fixturePageURL)
	if err != nil {
		t.Fatalf("ParsePage() error = %v", err)
	}
	if page.SiteName != "EWU Plus" {
		t.Errorf("site name = %q, want EWU Plus", page.SiteName)
	}
}

func TestParsePageResolvesLoadMoreLink(t *testing.T) {
	page, err := ParsePage(loadFixture(t, "collection_with_more.html"), fixturePageURL)
	if err != nil {
		t.Fatalf("ParsePage() error = %v", err)
	}
	want := "https://www.ewuplus.com/bodycam-real-encounters-1?html=1&page=3"
	if page.NextURL != want {
		t.Errorf("next url = %q, want %q", page.NextURL, want)
	}
}

func TestParsePageLastPageHasNoNextURL(t *testing.T) {
	page, err := ParsePage(loadFixture(t, "collection_last_page.html"), fixturePageURL)
	if err != nil {
		t.Fatalf("ParsePage() error = %v", err)
	}
	if page.NextURL != "" {
		t.Errorf("next url = %q, want empty on last page", page.NextURL)
	}
	if len(page.Items) != 3 {
		t.Errorf("expected 3 items, got %d", len(page.Items))
	}
}

func TestListWalksPagination(t *testing.T) {
	withMore := loadFixture(t, "collection_with_more.html")
	lastPage := loadFixture(t, "collection_last_page.html")

	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())
		if r.URL.Query().Get("page") == "" {
			// Point the fixture's load-more link at this test server.
			_, _ = fmt.Fprint(w, strings.ReplaceAll(withMore,
				"/bodycam-real-encounters-1?html=1&amp;page=3", "/collection?html=1&amp;page=2"))
			return
		}
		_, _ = fmt.Fprint(w, lastPage)
	}))
	defer server.Close()

	items, siteName, err := NewCatalog(server.Client()).List(context.Background(), server.URL+"/collection")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(items) != 6 {
		t.Fatalf("expected 6 items across 2 pages, got %d", len(items))
	}
	if siteName != "EWU Plus" {
		t.Errorf("site name = %q", siteName)
	}
	if len(requests) != 2 {
		t.Fatalf("expected 2 page requests, got %d: %v", len(requests), requests)
	}
	if requests[1] != "/collection?html=1&page=2" {
		t.Errorf("second request = %q", requests[1])
	}
}

func TestListFailsOnErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	if _, _, err := NewCatalog(server.Client()).List(context.Background(), server.URL); err == nil {
		t.Fatal("expected error for status 500, got nil")
	}
}

func TestParseDurationFormats(t *testing.T) {
	tests := []struct {
		text string
		want time.Duration
	}{
		{"19:47", 19*time.Minute + 47*time.Second},
		{"1:02:33", time.Hour + 2*time.Minute + 33*time.Second},
		{"", 0},
		{"abc", 0},
	}
	for _, tt := range tests {
		if got := parseDuration(tt.text); got != tt.want {
			t.Errorf("parseDuration(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}
