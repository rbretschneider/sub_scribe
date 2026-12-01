package library

import (
	"context"
	"testing"

	"sub_scribe/internal/domain"
	"sub_scribe/internal/ytdlp"
)

// fakeDuplicateIndex answers the cross-source claim check from a fixed set.
type fakeDuplicateIndex struct {
	claimed map[string]bool
}

func (f *fakeDuplicateIndex) ExistsByExternalID(_ context.Context, externalID string) (bool, error) {
	return f.claimed[externalID], nil
}

const crossListedURL = "https://www.ewuplus.com/videos/110326-cross-listed"

// addVHXSource seeds a VHX collection source for dedupe tests.
func addVHXSource(t *testing.T, h *harness, url string) domain.Source {
	t.Helper()
	src, err := h.svc.AddSource(context.Background(), AddSourceInput{
		Name:           "EWU Plus Exclusive",
		URL:            url,
		CollectionType: domain.CollectionVHX,
		MediaProfileID: h.seedProfile(t),
		CookieBehavior: domain.CookieDisabled,
	})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	return src
}

func TestIndexVHXSourceSkipsItemsClaimedByAnotherSource(t *testing.T) {
	h := newHarness(t)
	h.duplicates = &fakeDuplicateIndex{claimed: map[string]bool{crossListedURL: true}}
	h.rebuildService()
	src := addVHXSource(t, h, "https://www.ewuplus.com/ewu-plus-exclusive")

	h.runner.entries = []ytdlp.IndexEntry{
		{ExternalID: crossListedURL, Title: "Cross-listed elsewhere"},
		{ExternalID: "https://www.ewuplus.com/videos/110426-fresh", Title: "New here"},
	}
	if err := h.svc.IndexSource(context.Background(), src.ID); err != nil {
		t.Fatalf("IndexSource: %v", err)
	}

	if exists, _ := h.media.ExistsBySource(context.Background(), src.ID, crossListedURL); exists {
		t.Errorf("cross-listed item should not have been recorded for this source")
	}
	if exists, _ := h.media.ExistsBySource(context.Background(), src.ID, "https://www.ewuplus.com/videos/110426-fresh"); !exists {
		t.Errorf("unclaimed item should have been recorded")
	}
}

func TestIndexVHXSourceKeepsItsOwnItemsOnRescan(t *testing.T) {
	h := newHarness(t)
	// The duplicate index sees every recorded id, this source's included; a
	// rescan must read its own items as known, never as another source's claim.
	h.duplicates = &fakeDuplicateIndex{claimed: map[string]bool{crossListedURL: true}}
	h.rebuildService()
	src := addVHXSource(t, h, "https://www.ewuplus.com/ewu-plus-exclusive")

	if _, err := h.media.Upsert(context.Background(), domain.Media{
		SourceID:   src.ID,
		ExternalID: crossListedURL,
		Status:     domain.MediaDownloaded,
	}); err != nil {
		t.Fatalf("seed media: %v", err)
	}

	h.runner.entries = []ytdlp.IndexEntry{{ExternalID: crossListedURL, Title: "Already mine"}}
	if err := h.svc.IndexSource(context.Background(), src.ID); err != nil {
		t.Fatalf("IndexSource: %v", err)
	}
	if exists, _ := h.media.ExistsBySource(context.Background(), src.ID, crossListedURL); !exists {
		t.Errorf("the source's own item must survive a rescan")
	}
}

func TestIndexYouTubeSourceIgnoresDuplicateIndex(t *testing.T) {
	h := newHarness(t)
	h.duplicates = &fakeDuplicateIndex{claimed: map[string]bool{"sharedvid1234": true}}
	h.rebuildService()
	profileID := h.seedProfile(t)

	src, err := h.svc.AddSource(context.Background(), AddSourceInput{
		Name:           "Chan",
		URL:            "https://youtube.com/@chan",
		CollectionType: domain.CollectionChannel,
		MediaProfileID: profileID,
		CookieBehavior: domain.CookieDisabled,
	})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}

	// A channel and a playlist of that channel deliberately archive the same
	// video twice; the cross-source check must not apply to YouTube sources.
	h.runner.entries = []ytdlp.IndexEntry{{ExternalID: "sharedvid1234", Title: "Shared"}}
	if err := h.svc.IndexSource(context.Background(), src.ID); err != nil {
		t.Fatalf("IndexSource: %v", err)
	}
	if exists, _ := h.media.ExistsBySource(context.Background(), src.ID, "sharedvid1234"); !exists {
		t.Errorf("YouTube source should record the entry regardless of other sources")
	}
}

func TestIndexVHXSourceWithoutDuplicateIndexRecordsEverything(t *testing.T) {
	h := newHarness(t)
	src := addVHXSource(t, h, "https://www.ewuplus.com/ewu-plus-exclusive")

	h.runner.entries = []ytdlp.IndexEntry{{ExternalID: crossListedURL, Title: "No index wired"}}
	if err := h.svc.IndexSource(context.Background(), src.ID); err != nil {
		t.Fatalf("IndexSource: %v", err)
	}
	if exists, _ := h.media.ExistsBySource(context.Background(), src.ID, crossListedURL); !exists {
		t.Errorf("with no duplicate index configured the entry should be recorded")
	}
}
