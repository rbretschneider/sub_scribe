package vhx

import (
	"context"
	"testing"

	"sub_scribe/internal/ytdlp"
)

// recordingRunner notes which runner served a call.
func recordingRunner(name string, served *string) *ytdlp.FakeRunner {
	return &ytdlp.FakeRunner{
		IndexFunc: func(context.Context, string, ytdlp.IndexOptions) ([]ytdlp.IndexEntry, error) {
			*served = name
			return nil, nil
		},
		DownloadFunc: func(context.Context, string, ytdlp.DownloadOptions, ytdlp.ProgressFunc) (ytdlp.DownloadResult, error) {
			*served = name
			return ytdlp.DownloadResult{}, nil
		},
	}
}

func TestDispatchRoutesRegisteredHostsAndFallsBack(t *testing.T) {
	var served string
	dispatch := NewDispatch(recordingRunner("fallback", &served))
	dispatch.Register("www.ewuplus.com", recordingRunner("vhx", &served))

	tests := []struct {
		url  string
		want string
	}{
		{"https://www.ewuplus.com/ewu-plus-exclusive", "vhx"},
		// A registered "www." host also matches the bare domain, and vice versa.
		{"https://ewuplus.com/videos/some-slug", "vhx"},
		{"https://EWUPLUS.COM/videos/case-insensitive", "vhx"},
		{"https://www.youtube.com/watch?v=abc12345678", "fallback"},
		{"not a url at all", "fallback"},
	}
	for _, tt := range tests {
		served = ""
		if _, err := dispatch.Index(context.Background(), tt.url, ytdlp.IndexOptions{}); err != nil {
			t.Fatalf("Index(%q) error = %v", tt.url, err)
		}
		if served != tt.want {
			t.Errorf("Index(%q) served by %q, want %q", tt.url, served, tt.want)
		}
	}
}

func TestDispatchRoutesDownloads(t *testing.T) {
	var served string
	dispatch := NewDispatch(recordingRunner("fallback", &served))
	dispatch.Register("ewuplus.com", recordingRunner("vhx", &served))

	if _, err := dispatch.Download(context.Background(), "https://www.ewuplus.com/videos/x", ytdlp.DownloadOptions{}, nil); err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if served != "vhx" {
		t.Errorf("Download served by %q, want vhx", served)
	}
}
