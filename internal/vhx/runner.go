package vhx

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strings"

	"sub_scribe/internal/domain"
	"sub_scribe/internal/ytdlp"
)

// dateAfterLayout is the YYYYMMDD format IndexOptions.DateAfter arrives in.
const dateAfterLayout = "20060102"

// Meta-tag patterns for a video watch page, which VHX renders server-side even
// for anonymous requests.
var (
	ogTitlePattern       = regexp.MustCompile(`<meta property="og:title" content="([^"]*)"`)
	ogDescriptionPattern = regexp.MustCompile(`<meta property="og:description" content="([^"]*)"`)
	ogImagePattern       = regexp.MustCompile(`<meta property="og:image" content="([^"]*)"`)
)

// Runner adapts a VHX site to the ytdlp.Runner contract. Indexing scrapes the
// site's collection pages; downloading refreshes the signed-in session and
// delegates to the real yt-dlp runner with the session's cookies, letting
// yt-dlp's vhx:embed extractor do the actual fetching.
type Runner struct {
	session  *Session
	catalog  *Catalog
	delegate ytdlp.Runner
}

var _ ytdlp.Runner = (*Runner)(nil)

// NewRunner wires a site's session and catalog in front of the delegate
// yt-dlp runner that performs real downloads.
func NewRunner(session *Session, catalog *Catalog, delegate ytdlp.Runner) *Runner {
	return &Runner{session: session, catalog: catalog, delegate: delegate}
}

// Index enumerates the collection at url by walking its pages. DateAfter
// filters the result but never stops the walk: VHX collections are curated
// lists whose order the site owner controls, so unlike a YouTube channel there
// is no newest-first guarantee to stop early on. Items whose slug carries no
// date are kept, mirroring the service's rule that an unknown date must never
// cause a silent skip.
func (r *Runner) Index(ctx context.Context, url string, opts ytdlp.IndexOptions) ([]ytdlp.IndexEntry, error) {
	items, siteName, err := r.catalog.List(ctx, url)
	if err != nil {
		return nil, err
	}
	entries := make([]ytdlp.IndexEntry, 0, len(items))
	for _, item := range items {
		entry := indexEntryFor(item, siteName)
		if isBeforeDateAfter(entry, opts.DateAfter) {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Metadata fetches one watch page and reads its server-rendered meta tags.
// VHX pages expose no richer machine-readable record (no JSON-LD, no dates),
// so the slug date stands in for the upload date exactly as it does during
// indexing.
func (r *Runner) Metadata(ctx context.Context, url, _ string) (ytdlp.IndexEntry, error) {
	body, err := r.session.FetchPage(ctx, url)
	if err != nil {
		return ytdlp.IndexEntry{}, fmt.Errorf("vhx: fetching watch page: %w", err)
	}
	entry := ytdlp.IndexEntry{
		ExternalID:  url,
		Title:       html.UnescapeString(matchFirst(ogTitlePattern, body)),
		Description: html.UnescapeString(matchFirst(ogDescriptionPattern, body)),
		Uploader:    matchFirst(siteNamePattern, body),
	}
	if date, ok := ParseSlugDate(slugOf(url)); ok {
		entry.UploadDate = date
	}
	return entry, nil
}

// Download refreshes the signed-in session, then delegates to yt-dlp with the
// session's cookies in place of whatever (YouTube) cookies the caller resolved.
// The url is the item's watch page; yt-dlp's generic extractor finds the
// embedded player there and its vhx:embed extractor fetches the stream.
func (r *Runner) Download(ctx context.Context, url string, opts ytdlp.DownloadOptions, onProgress ytdlp.ProgressFunc) (ytdlp.DownloadResult, error) {
	if err := r.session.EnsureFresh(ctx); err != nil {
		return ytdlp.DownloadResult{}, err
	}
	opts.CookiesPath = r.session.CookieFile()
	return r.delegate.Download(ctx, url, opts, onProgress)
}

// Artwork reports the collection page's og:image as both poster and backdrop.
// VHX collections publish a single 16:9 key art image; offering it for both
// slots lets the media server show branded art instead of none.
func (r *Runner) Artwork(ctx context.Context, url, _ string) (domain.ChannelArtwork, error) {
	body, err := r.session.FetchPage(ctx, url)
	if err != nil {
		return domain.ChannelArtwork{}, fmt.Errorf("vhx: fetching collection page: %w", err)
	}
	image := html.UnescapeString(matchFirst(ogImagePattern, body))
	return domain.ChannelArtwork{PosterURL: image, BackgroundURL: image}, nil
}

// indexEntryFor converts a scraped item into the runner contract's DTO.
func indexEntryFor(item Item, siteName string) ytdlp.IndexEntry {
	entry := ytdlp.IndexEntry{
		ExternalID:  item.PageURL,
		Title:       item.Title,
		Description: item.Description,
		Uploader:    siteName,
		Duration:    item.Duration,
	}
	if date, ok := ParseSlugDate(item.Slug); ok {
		entry.UploadDate = date
	}
	return entry
}

// isBeforeDateAfter reports whether an entry's known date falls before the
// YYYYMMDD cutoff. Zero dates never match, so undated items are kept.
func isBeforeDateAfter(entry ytdlp.IndexEntry, dateAfter string) bool {
	if dateAfter == "" || entry.UploadDate.IsZero() {
		return false
	}
	return entry.UploadDate.Format(dateAfterLayout) < dateAfter
}

// slugOf extracts the trailing slug from a watch-page URL.
func slugOf(url string) string {
	trimmed := strings.TrimRight(url, "/")
	if i := strings.LastIndex(trimmed, "/"); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}
