package vhx

import (
	"context"
	"net/url"
	"strings"

	"sub_scribe/internal/domain"
	"sub_scribe/internal/ytdlp"
)

// Dispatch is a ytdlp.Runner that routes each operation by the target URL's
// host: URLs on a registered VHX site go to that site's runner, everything
// else goes to the fallback (the real yt-dlp runner). It is what lets the
// library service keep a single Runner dependency while supporting more than
// one provider (Open-Closed: a new provider is a new registration, not an
// edit to the service).
type Dispatch struct {
	byHost   map[string]ytdlp.Runner
	fallback ytdlp.Runner
}

var _ ytdlp.Runner = (*Dispatch)(nil)

// NewDispatch returns a Dispatch that sends unmatched URLs to fallback.
func NewDispatch(fallback ytdlp.Runner) *Dispatch {
	return &Dispatch{byHost: make(map[string]ytdlp.Runner), fallback: fallback}
}

// Register routes URLs whose host matches host (ignoring case and a leading
// "www.") to runner.
func (d *Dispatch) Register(host string, runner ytdlp.Runner) {
	d.byHost[normalizeHost(host)] = runner
}

// Index routes to the runner for the collection URL's host.
func (d *Dispatch) Index(ctx context.Context, url string, opts ytdlp.IndexOptions) ([]ytdlp.IndexEntry, error) {
	return d.route(url).Index(ctx, url, opts)
}

// Metadata routes to the runner for the item URL's host.
func (d *Dispatch) Metadata(ctx context.Context, url, cookiesPath string) (ytdlp.IndexEntry, error) {
	return d.route(url).Metadata(ctx, url, cookiesPath)
}

// Download routes to the runner for the item URL's host.
func (d *Dispatch) Download(ctx context.Context, url string, opts ytdlp.DownloadOptions, onProgress ytdlp.ProgressFunc) (ytdlp.DownloadResult, error) {
	return d.route(url).Download(ctx, url, opts, onProgress)
}

// Artwork routes to the runner for the collection URL's host.
func (d *Dispatch) Artwork(ctx context.Context, url, cookiesPath string) (domain.ChannelArtwork, error) {
	return d.route(url).Artwork(ctx, url, cookiesPath)
}

// route picks the registered runner for rawURL's host, or the fallback.
func (d *Dispatch) route(rawURL string) ytdlp.Runner {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return d.fallback
	}
	if runner, ok := d.byHost[normalizeHost(parsed.Hostname())]; ok {
		return runner
	}
	return d.fallback
}

// normalizeHost lower-cases a host and strips a leading "www." so users can
// write either form.
func normalizeHost(host string) string {
	return strings.TrimPrefix(strings.ToLower(host), "www.")
}
